package cdp

import (
	"encoding/json"
	"strings"

	"github.com/ai-ecoverse/slicc-cli/internal/protect"
)

func sealedSetup(c *command) bool {
	return protect.SealedPreload(c.method, c.params) || protect.SealedCommandAllowed(c.method) && (strings.HasSuffix(c.method, ".enable") || strings.HasPrefix(c.method, "Emulation.set") || c.method == "Page.setLifecycleEventsEnabled" || c.method == "Target.setDiscoverTargets" || c.method == "Target.setAutoAttach" || c.method == "Runtime.runIfWaitingForDebugger")
}

func (g *guard) lockedContentEventsLocked(sid string) bool {
	t := g.sessionTargetLocked(sid)
	return g.lockedDocumentEventsLocked(sid) || t != nil && !t.gone && g.framesProtectedLocked(t.id)
}

func (g *guard) lockedDocumentEventsLocked(sid string) bool {
	t := g.sessionTargetLocked(sid)
	if t == nil || t.gone {
		return false
	}
	nt := g.navTargets[t.id]
	return nt != nil && (g.historyLockActive(nt) && !g.blockedRecoveryEventsLocked(t, nt) || nt.documentsOnly) || g.errorPageSessionLocked(sid)
}

func (g *guard) blockedRecoveryEventsLocked(t *target, nt *navTarget) bool {
	return nt.blockedSealed && !nt.window.traversal && nt.blockConfirmed && nt.blockedHistoryURL != "" && !nt.failed && !t.protected && !g.targetUnconfirmedLocked(t.id) && g.verifiedOwnOrdinaryLocked(t)
}

func stockHistorySubscription(c *command) bool {
	if strings.HasSuffix(c.method, ".enable") || admittedEmulation[c.method] {
		return protect.SealedCommandAllowed(c.method)
	}
	switch c.method {
	case "Page.setLifecycleEventsEnabled", "Runtime.runIfWaitingForDebugger":
		return true
	case "Target.setAutoAttach":
		filter, _ := c.params["filter"].([]any)
		if len(c.params) != 4 || len(filter) != 1 || c.params["autoAttach"] != true || c.params["flatten"] != true || c.params["waitForDebuggerOnStart"] != true {
			return false
		}
		f, ok := filter[0].(map[string]any)
		return ok && len(f) == 0
	}
	return protect.SealedPreload(c.method, c.params)
}

func (g *guard) noteSealedAckLocked(k callKey, c *command) {
	if sealedSetup(c) && g.lockedContentEventsLocked(c.session) {
		if g.sealedAcks == nil {
			g.sealedAcks = map[callKey]bool{}
		}
		g.sealedAcks[k] = true
	}
}

type sealedPreloadDocument struct {
	session   *session
	target    *target
	document  documentStamp
	revision  uint64
	failedURL string
	popup     popupVerdict
}

func (g *guard) sealedPreloadDocumentLocked(sid string) sealedPreloadDocument {
	t := g.sealedSessionLocked(sid)
	if g.lost || t == nil || t.gone || g.gone[sid] || g.sessionRefusedLocked(sid) {
		return sealedPreloadDocument{}
	}
	nt := g.navTargets[t.id]
	if nt == nil || !nt.done || nt.failed || nt.session == "" || nt.navigationURL != "" || nt.unsure || len(nt.loading) != 0 {
		return sealedPreloadDocument{}
	}
	return sealedPreloadDocument{session: g.sessions[sid], target: t, document: documentStamp{nt, nt.loaderID, nt.documentURL, nt.commits, nt.navGen}, revision: t.documentRevision, failedURL: t.sealedURL, popup: t.popupVerdict}
}

func (g *guard) sealChangedLocked(sid string, m commitMark) bool {
	if m.preload != nil {
		return m.preload.target == nil || *m.preload != g.sealedPreloadDocumentLocked(sid)
	}
	return m.sealedSensitive && g.sealedSessionLocked(sid) != nil
}

func safeSetupReply(kind callKind, m *message) bool {
	r, ok := decodeObject(m.Result)
	if m.Error != nil || !ok {
		return false
	}
	if kind == kindScript {
		id, _ := r["identifier"].(string)
		return len(r) == 1 && id != ""
	}
	return len(r) == 0
}

func (g *guard) sealedReceiptLocked(k requestKey) bool {
	return k.request != "" && (g.sealedFull || g.sealedRequests[k])
}

func (g *guard) noteSealedRequestLocked(m *message) {
	p, ok := decodeObject(m.Params)
	if !ok {
		return
	}
	for _, key := range []string{"requestId", "interceptionId", "networkId"} {
		id, _ := p[key].(string)
		k := requestKey{m.SessionID, id}
		if id == "" || g.sealedReceiptLocked(k) {
			continue
		}
		if len(g.sealedRequests) >= maxMarked {
			g.sealedFull = true
			return
		}
		if g.sealedRequests == nil {
			g.sealedRequests = map[requestKey]bool{}
		}
		g.sealedRequests[k] = true
	}
}

func (g *guard) sealedBodyLocked(c *command) bool {
	b, ok := bodyMethods[c.method]
	if c.method == "Network.replayXHR" {
		b.key = "requestId"
	} else if !ok {
		return false
	}
	return g.sealedReceiptLocked(requestKey{c.session, c.str(b.key)})
}

func originOnlyPageFields(root map[string]any) bool {
	var changed bool
	stack := []any{root}
	for len(stack) > 0 {
		i := len(stack) - 1
		v := stack[i]
		stack = stack[:i]
		switch v := v.(type) {
		case map[string]any:
			for k, x := range v {
				switch x := x.(type) {
				case string:
					if (urlKey(k) || k == "urlFragment") && x != "" && x != "chrome-error://chromewebdata/" {
						safe := ""
						if k != "urlFragment" {
							safe = redactURL(x)
						}
						if safe != x {
							v[k] = safe
							changed = true
						}
					}
				case map[string]any, []any:
					stack = append(stack, x)
				}
			}
		case []any:
			stack = append(stack, v...)
		}
	}
	return changed
}

func (g *guard) sealedPauseLocked(m *message, data []byte) browserVerdict {
	p, _ := decodeObject(m.Params)
	req, _ := p["request"].(map[string]any)
	u, _ := req["url"].(string)
	if g.o.Loaded(u) {
		id, _ := pausedIDs(m.Method, p)
		if !recoveryPausesPrivate() && m.Method == recoveryPauseMethod {
			g.handOutLocked(requestKey{m.SessionID, id}, u)
			return browserVerdict{forward: data}
		}
		return browserVerdict{send: g.settlePausedLocked(m, p, id)}
	}
	if v, ok := g.deliverRecoveryPauseLocked(m, p, u); ok {
		return v
	}
	return g.continuePauseLocked(m)
}

func (g *guard) scrubSealedEvent(m map[string]any) (changed, drop bool) {
	method, _ := m["method"].(string)
	content := protect.SealedContentEvent(method)
	network := strings.HasPrefix(method, "Network.")
	dialog := method == "Page.javascriptDialogOpening" || method == "Page.javascriptDialogClosed"
	pageURL := strings.HasPrefix(method, "Page.")
	if !content && !network && !dialog && !pageURL {
		return false, false
	}
	sid, _ := m["sessionId"].(string)
	p, _ := m["params"].(map[string]any)
	g.mu.Lock()
	if g.sealedEventDroppedLocked(sid, method, p) {
		g.mu.Unlock()
		return false, true
	}
	if g.recoveryNoticeExemptLocked(sid, method, p) {
		g.mu.Unlock()
		return false, false
	}
	sealed := g.errorPageSessionLocked(sid) || iframeOriginRestricted(g.sessionTargetLocked(sid))
	locked := content && g.recoveryEventLocked(sid, method) && method != "Runtime.bindingCalled"
	rid, _ := p["requestId"].(string)
	iid, _ := p["interceptionId"].(string)
	retained := network && (g.sealedReceiptLocked(requestKey{sid, rid}) || g.sealedReceiptLocked(requestKey{sid, iid}))
	g.mu.Unlock()
	if !sealed && !retained && !locked {
		return false, false
	}
	if content {
		return false, true
	}
	if pageURL && !dialog {
		return originOnlyPageFields(p), false
	}
	r, ok := g.o.SealedPayload(method, encode(p))
	if !ok {
		return false, true
	}
	params, ok := decodeObject(r)
	if !ok {
		return false, true
	}
	m["params"] = params
	return true, false
}

func (g *guard) sealedEventDroppedLocked(sid, method string, p map[string]any) bool {
	if consoleMethod(method) && !g.consoleEventAllowedLocked(sid, method, p) {
		g.logConsoleWithheldLocked(method)
		return true
	}
	if method == "Runtime.bindingCalled" {
		n, _ := p["executionContextId"].(json.Number)
		id, err := n.Int64()
		name, _ := p["name"].(string)
		if err != nil || !g.installedBindingLocked(sid, id, name) {
			return true
		}
	}
	return g.protectedRestoreEventLocked(sid, method, p)
}
