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

func sealReplacement(m *message) bool {
	if m.Method == "Page.documentOpened" {
		return true
	}
	var p struct {
		Type string `json:"type"`
	}
	return m.Method == "Page.frameNavigated" && json.Unmarshal(m.Params, &p) == nil && p.Type == "BackForwardCacheRestore"
}

func (g *guard) observeSealedLocked(t *target, nt *navTarget, f confirmFrame) {
	if t == nil || nt == nil || t.gone || t.typ != "page" && t.typ != "tab" || nt.target != t.id || f.ID != t.id || f.ParentID != "" {
		return
	}
	if id := (confirmFrame{ID: f.ID, LoaderID: f.LoaderID, URL: f.URL, UnreachableURL: f.UnreachableURL}); id != t.sealIdentity {
		t.sealIdentity = id
		t.sealGen++
		t.sealReports = t.reports
	}
	if f.URL != "chrome-error://chromewebdata/" || g.mainFrameLoaded(f.URL, f.SecurityOrigin) || f.SecurityOrigin == "" && (t.executingProtected || t.contextMark != nil) {
		t.sealedURL = ""
		g.invalidatePlacement()
		return
	}
	if f.UnreachableURL == "" || !g.o.SealedErrorDocument(f.URL, f.UnreachableURL, f.SecurityOrigin) {
		t.sealedURL = ""
		g.invalidatePlacement()
		return
	}
	nt.blockedSealed = nt.blockedHistoryURL != "" && nt.blockedHistoryURL == f.UnreachableURL
	t.sealedURL = f.UnreachableURL
	g.invalidatePlacement()
	t.executingProtected = false
	t.ownMarked = false
	t.ownMarkedContext = nil
	forgetContextMark(t)
	forgetDefaultOrigin(nt)
	t.protected = false
	g.invalidatePlacement()
	nt.documentURL = f.URL
	nt.errorURL = f.UnreachableURL
	g.invalidatePlacement()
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
		if v, held := g.holdRecoveryRequestLocked(m); held {
			return v, true
		}
		g.noteSealedRequestLocked(m)
		if m.Method == "Fetch.requestPaused" || m.Method == "Fetch.authRequired" || m.Method == "Network.requestIntercepted" {
			return g.sealedPauseLocked(m, data), true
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
	case "Runtime.bindingCalled":
		return eventHandlers[m.Method](g, m, data)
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

func (g *guard) noteOpenedReportLocked(t *target, session string) bool {
	prev, known := g.openedReports[session]
	if !known && len(g.openedReports) >= maxMarked {
		t.replaced++
		return true
	}
	n := prev + 1
	g.openedReports[session] = n
	if n <= t.replaced {
		return false
	}
	t.replaced = n
	return true
}

func (g *guard) sealedMetadataLocked(c *command) []byte {
	t := g.sealedSessionLocked(c.session)
	if t == nil || !protect.SealedTreeRead(c.method) {
		return nil
	}
	if g.leaseFrameReads || g.frameLockLocked(t.id, false) || len(c.params) != 0 || len(g.sealedTrees)+len(g.sealedTreeHolds) >= maxSealedTrees {
		return refusal(c.id, c.session, sealedRefusal(t, refusedTarget))
	}
	if doc := g.sealedTreeDocLocked(c.session); doc.target != t {
		return refusal(c.id, c.session, sealedRefusal(t, refusedTarget))
	}
	return nil
}

const maxSealedTrees = 256

type sealedTreeDoc struct {
	target   *target
	nav      *navTarget
	loader   string
	document string
	failed   string
	navGen   int
	gen      uint64
	popup    popupVerdict
}

type sealedTreeCall struct {
	method   string
	doc      sealedTreeDoc
	replaced uint64
}

func (g *guard) sealedTreeDocLocked(sid string) sealedTreeDoc {
	t := g.sealedSessionLocked(sid)
	if g.lost || t == nil || t.gone || g.gone[sid] || g.sessionRefusedLocked(sid) {
		return sealedTreeDoc{}
	}
	nt := g.navTargets[t.id]
	if nt == nil || nt.loaderID == "" {
		return sealedTreeDoc{}
	}
	return sealedTreeDoc{t, nt, nt.loaderID, nt.documentURL, t.sealedURL, nt.navGen, t.sealGen, t.popupVerdict}
}

func (g *guard) noteSealedTreeLocked(k callKey, c *command) {
	if !protect.SealedTreeRead(c.method) || g.sealedSessionLocked(c.session) == nil {
		return
	}
	call := sealedTreeCall{method: c.method, doc: g.sealedTreeDocLocked(c.session)}
	if call.doc.target != nil {
		call.replaced = call.doc.target.replaced
	}
	g.sealedTrees[k] = call
}

type heldSealedTree struct {
	call sealedTreeCall
	m    message
}

func treeRootOf(t *target, raw json.RawMessage) (confirmFrame, bool) {
	var tree struct {
		FrameTree *frameTreeNode `json:"frameTree"`
	}
	var root struct {
		FrameTree *struct {
			Frame confirmFrame `json:"frame"`
		} `json:"frameTree"`
	}
	if t == nil || json.Unmarshal(raw, &tree) != nil || json.Unmarshal(raw, &root) != nil || tree.FrameTree == nil || root.FrameTree == nil || root.FrameTree.Frame.ID != t.id {
		return confirmFrame{}, false
	}
	f := root.FrameTree.Frame
	if f.ParentID != "" && (t.typ != "iframe" || f.ParentID != t.parentFrame) {
		return confirmFrame{}, false
	}
	return f, true
}

func (g *guard) sealedTreeAwaitingLocked(sid string, doc sealedTreeDoc) bool {
	t, nt := doc.target, doc.nav
	return t != nil && nt != nil && g.navTargets[t.id] == nt && nt.confirm != nil && !nt.confirm.done && !nt.failed && !t.gone && !t.protected && !t.executingProtected && t.contextMark == nil && t.sealGen == doc.gen && nt.navGen == doc.navGen && nt.loaderID == doc.loader && nt.documentURL == doc.document && !g.gone[sid] && !g.sessionRefusedLocked(sid)
}

func (g *guard) supersededTreeLocked(sid string, doc sealedTreeDoc) bool {
	t := g.sessionTargetLocked(sid)
	if t == nil || t != doc.target {
		return false
	}
	nt := g.navTargets[t.id]
	return nt != nil && (nt != doc.nav || nt.navGen != doc.navGen || t.sealGen != doc.gen || nt.loaderID != doc.loader)
}

func (g *guard) changedSealedTreeReply(m *message, t *target) browserVerdict {
	if reason, ok := g.o.SessionChangedReason(); ok {
		return browserVerdict{forward: refusal(*m.ID, m.SessionID, reason)}
	}
	return browserVerdict{forward: refusal(*m.ID, m.SessionID, sealedRefusal(t, refusedOutlived))}
}

func (g *guard) sealedTreeReplyLocked(m *message, call sealedTreeCall) browserVerdict {
	doc := call.doc
	t := doc.target
	refuse := func(why string) browserVerdict {
		g.logf("cdp: refused a sealed %s answer: %s", call.method, why)
		return browserVerdict{forward: refusal(*m.ID, m.SessionID, sealedRefusal(t, refusedOutlived))}
	}
	now := g.sealedTreeDocLocked(m.SessionID)
	switch {
	case t == nil:
		return refuse("no pinned document")
	case m.Error != nil || len(m.Result) == 0:
		return refuse("browser error")
	case g.sealedSessionLocked(m.SessionID) != t && g.sealedTreeAwaitingLocked(m.SessionID, doc) && len(g.sealedTrees)+len(g.sealedTreeHolds) < maxSealedTrees:
		g.sealedTreeHolds[callKey{m.SessionID, *m.ID}] = heldSealedTree{call, *m}
		return browserVerdict{}
	case g.sealedSessionLocked(m.SessionID) != t:
		if g.supersededTreeLocked(m.SessionID, doc) {
			return g.changedSealedTreeReply(m, t)
		}
		return refuse("no longer sealed")
	case now != doc:
		g.logf("cdp: sealed tree stamp: target=%s current=%t navChanged=%t loaderChanged=%t documentURLChanged=%t failedURLChanged=%t popupChanged=%t navGen=%d/%d generation=%d/%d replacements=%d/%d", t.id, now.target == t, now.nav != doc.nav, now.loader != doc.loader, now.document != doc.document, now.failed != doc.failed, now.popup != doc.popup, doc.navGen, now.navGen, doc.gen, now.gen, call.replaced, t.replaced)
		if now.target == nil {
			return refuse("no current document")
		}
		return g.changedSealedTreeReply(m, t)
	case g.leaseFrameReads || g.frameLockLocked(t.id, false):
		return refuse("frame lock")
	}
	root, ok := treeRootOf(t, m.Result)
	if !ok || root.ParentID != "" {
		return refuse("unplaceable root")
	}
	if protected, _ := g.treeRootVerdictLocked(t, m.Result); protected {
		return browserVerdict{forward: refusal(*m.ID, m.SessionID, refusedTarget), send: g.markExecutingFrameLocked(t)}
	}
	url, read := "chrome-error://chromewebdata/", ""
	if doc.failed == "" {
		url, read = "about:blank", "failed"
	}
	if root.LoaderID != doc.loader || doc.failed != "" && (root.URL != url || root.UnreachableURL != doc.failed) || doc.failed == "" && (!protect.Inheriting(root.URL) || root.UnreachableURL != "") {
		return refuse("answer contradicts the pinned document")
	}
	result, ok := g.o.SealedTree(call.method, t.id, doc.loader, url, doc.failed, read, m.Result)
	if !ok {
		return refuse("not projectable")
	}
	return browserVerdict{forward: encode(message{ID: m.ID, SessionID: m.SessionID, Result: result})}
}

func (g *guard) releaseSealedTreeHoldsLocked() browserVerdict {
	var out browserVerdict
	for k, h := range g.sealedTreeHolds {
		if g.sealedTreeAwaitingLocked(k.session, h.call.doc) {
			continue
		}
		delete(g.sealedTreeHolds, k)
		m := h.m
		v := g.sealedTreeReplyLocked(&m, h.call)
		if v.forward != nil {
			out.page = append(out.page, v.forward)
		}
		out.send = append(out.send, v.send...)
	}
	return out
}
