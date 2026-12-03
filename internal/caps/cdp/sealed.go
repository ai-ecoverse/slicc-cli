package cdp

import (
	"encoding/json"
	"strings"

	"github.com/ai-ecoverse/slicc-cli/internal/protect"
)

const refusedSealed = "this document is sealed because its origin or failed destination could not be verified; content and capture are unavailable"

func sealedRefusal(t *target, fallback string) string {
	if t != nil && !t.protected && (popupSealed(t) || t.sealedURL != "" && protect.Unparseable(t.sealedURL)) {
		return refusedSealed
	}
	return fallback
}

func (g *guard) observeSealedLocked(t *target, nt *navTarget, f confirmFrame) {
	if t == nil || nt == nil || t.gone || t.typ != "page" && t.typ != "tab" || nt.target != t.id || f.ID != t.id || f.ParentID != "" {
		return
	}
	if f.URL != "chrome-error://chromewebdata/" || g.mainFrameLoaded(f.URL, f.SecurityOrigin) || f.SecurityOrigin == "" && (t.executingProtected || t.contextMark != nil) {
		t.sealedURL = ""
		return
	}
	if f.UnreachableURL == "" || !g.o.SealedErrorDocument(f.URL, f.UnreachableURL, f.SecurityOrigin) {
		t.sealedURL = ""
		return
	}
	nt.blockedSealed = nt.blockedHistoryURL != "" && nt.blockedHistoryURL == f.UnreachableURL
	t.sealedURL = f.UnreachableURL
	t.executingProtected = false
	t.ownMarked = false
	t.ownMarkedContext = nil
	forgetContextMark(t)
	forgetDefaultOrigin(nt)
	t.protected = false
	nt.documentURL = f.URL
	nt.errorURL = f.UnreachableURL
	nt.securityOrigin = f.SecurityOrigin
	nt.errorRecorded = true
	nt.errorNavGen = nt.navGen
	g.setErrorProofLocked(t.id, errorProofProtected)
}

func (g *guard) sealedLocked(id string) bool {
	nt := g.navTargets[id]
	if nt == nil || nt.confirm != nil && nt.confirm.targetHint && (!nt.confirm.done || nt.confirm.failed) {
		return false
	}
	return g.hasSealedFrameLocked(id)
}

func (g *guard) hasSealedFrameLocked(id string) bool {
	t := g.targets[id]
	nt := g.navTargets[id]
	return t != nil && !t.gone && !t.executingProtected && t.contextMark == nil && t.sealedURL != "" && nt != nil && !nt.failed && nt.documentURL == "chrome-error://chromewebdata/" && nt.errorURL == t.sealedURL && nt.errorNavGen == nt.navGen && !contextOriginProtected(g.o, nt.defaultOrigin) && !contextOriginProtected(g.o, nt.securityOrigin)
}

func (g *guard) sealedSessionLocked(sid string) *target {
	t := g.sessionTargetLocked(sid)
	if t != nil && (g.sealedLocked(t.id) || popupSealed(t)) {
		return t
	}
	return nil
}

func (g *guard) historyReplyLocked(m *message, data []byte) browserVerdict {
	t := g.sealedSessionLocked(m.SessionID)
	if t == nil {
		return browserVerdict{forward: data}
	}
	if g.framesProtectedLocked(t.id) {
		return browserVerdict{forward: refusal(*m.ID, m.SessionID, sealedRefusal(t, refusedErrorPage))}
	}
	url, read := "chrome-error://chromewebdata/", ""
	if t.sealedURL == "" {
		url, read = "about:blank", "failed"
	}
	result, ok := g.o.SealedHistory(t.id, url, t.sealedURL, read, m.Result)
	if !ok {
		return browserVerdict{forward: refusal(*m.ID, m.SessionID, sealedRefusal(t, refusedErrorPage))}
	}
	m.Result = result
	return browserVerdict{forward: encode(m)}
}

func (g *guard) subscriptionEventLocked(m *message, data []byte) (browserVerdict, bool) {
	g.noteRecoveryContextLocked(m)
	if v, handled := g.sealedEventLocked(m, data); handled {
		return v, true
	}
	return g.debuggerEventLocked(m, data)
}

func (g *guard) sealedEventLocked(m *message, data []byte) (browserVerdict, bool) {
	t := g.sealedSessionLocked(m.SessionID)
	if g.sessionRefusedLocked(m.SessionID) {
		return browserVerdict{}, false
	}
	if !g.errorPageSessionLocked(m.SessionID) {
		if protect.SealedContentEvent(m.Method) && g.recoveryEventLocked(m.SessionID, m.Method) {
			return g.withholdContentEventLocked(m, data), true
		}
		return browserVerdict{}, false
	}
	if strings.HasPrefix(m.Method, "Network.") || strings.HasPrefix(m.Method, "Fetch.") {
		g.noteSealedRequestLocked(m)
		if m.Method == "Fetch.requestPaused" || m.Method == "Fetch.authRequired" || m.Method == "Network.requestIntercepted" {
			return g.sealedPauseLocked(m), true
		}
	}
	if m.Method == "Page.javascriptDialogOpening" || m.Method == "Page.javascriptDialogClosed" {
		return browserVerdict{forward: data}, true
	}
	if t != nil && (m.Method == "Target.targetCreated" || m.Method == "Target.targetInfoChanged") {
		var p struct{ TargetInfo targetInfo }
		if json.Unmarshal(m.Params, &p) != nil || p.TargetInfo.TargetID != t.id {
			return browserVerdict{}, true
		}
	}
	if m.Method == "Target.attachedToTarget" {
		return g.hideSealedChildAttachLocked(m), true
	}
	if !protect.SealedContentEvent(m.Method) {
		return browserVerdict{}, false
	}
	return g.withholdContentEventLocked(m, data), true
}

func (g *guard) withholdContentEventLocked(m *message, data []byte) browserVerdict {
	switch m.Method {
	case "Runtime.executionContextCreated", "Runtime.executionContextDestroyed", "Runtime.executionContextsCleared":
		v := eventHandlers[m.Method](g, m, data)
		if m.Method == "Runtime.executionContextCreated" && v.forward != nil {
			g.holdRecoverySignalLocked(m, v.forward)
		}
		v.forward = nil
		return v
	case "DOM.documentUpdated":
		g.holdRecoverySignalLocked(m, data)
	case "CSS.styleSheetAdded", "Log.entryAdded", "Audits.issueAdded":
		t := g.sessionTargetLocked(m.SessionID)
		if t != nil && g.recoverySignalCandidate(t, g.navTargets[t.id]) {
			v := eventHandlers[m.Method](g, m, data)
			if v.forward != nil {
				g.holdRecoverySignalLocked(m, v.forward)
			}
			v.forward = nil
			return v
		}
	case "Debugger.paused", "Debugger.resumed", "Debugger.scriptParsed", "Debugger.scriptFailedToParse":
		v, _ := g.debuggerEventLocked(m, data)
		v.forward = nil
		return v
	}
	return browserVerdict{}
}

func (g *guard) sealedMetadataLocked(c *command) []byte {
	t := g.sealedSessionLocked(c.session)
	if t == nil || c.method != "Page.getFrameTree" {
		return nil
	}
	if g.leaseFrameReads || g.frameLockLocked(t.id, true) {
		return refusal(c.id, c.session, sealedRefusal(t, refusedTarget))
	}
	frame := map[string]any{"id": t.id}
	if popupSealed(t) {
		frame["url"] = "about:blank"
	} else {
		frame["url"] = "chrome-error://chromewebdata/"
		frame["unreachableUrl"] = redactURL(t.sealedURL)
	}
	return encode(map[string]any{"id": c.id, "sessionId": c.session, "result": map[string]any{"frameTree": map[string]any{"frame": frame}}})
}
