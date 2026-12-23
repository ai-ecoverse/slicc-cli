package cdp

import (
	"bytes"
	"encoding/json"
	"strings"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/protect"

	"github.com/ai-ecoverse/slicc-cli/internal/link"
)

type extensionPaintDeadline struct {
	key        callKey
	generation uint64
	deadline   time.Time
}

type browserVerdict struct {
	window            *windowAnswer
	releases          []*link.Reservation
	forward           []byte
	page              [][]byte
	send              [][]byte
	hold              []string
	extra             []requestKey
	answers           []callKey
	pauses            []requestKey
	extensionPaints   []extensionPaintDeadline
	lost              bool
	debuggerReads     []*debuggerPause
	debuggerDeadlines []*debuggerPause
	ingress           *ingressStamp
}

func (g *guard) childDocWalkOutsideMu(data []byte, m *message) (method string, out []byte, drop bool, st *childDocStripState, event bool) {
	if m.ID != nil {
		g.mu.Lock()
		method, snap, _ := g.peekChildDocReplyLocked(m)
		g.mu.Unlock()
		if method != "" {
			out, drop, st = applyChildDocOnSnapshot(data, method, snap, m.ID)
		}
		return method, out, drop, st, false
	}
	if !childDocEventWalkMethods[m.Method] || !childDocEventsStrip() || (m.Method == "DOM.childNodeInserted" && !childDocChildInsertedStrip()) {
		return "", nil, false, nil, false
	}
	g.mu.Lock()
	snap := g.snapshotChildDocLocked(m.SessionID)
	g.mu.Unlock()
	out, drop, st = applyChildDocOnSnapshot(data, m.Method, snap, nil)
	return "", out, drop, st, true
}

func (g *guard) settleHoldsLocked() browserVerdict {
	var v browserVerdict
	for _, part := range []func() browserVerdict{g.settleHeldWorkersLocked, g.settleUnresolvedHistoryHoldsLocked, g.releaseSealedTreeHoldsLocked} {
		got := part()
		v.send = append(v.send, got.send...)
		v.page = append(v.page, got.page...)
	}
	return v
}

func (g *guard) fromBrowser(data []byte) (verdict browserVerdict) {
	raw := data
	var m message
	if err := json.Unmarshal(data, &m); err != nil {
		g.logf("cdp: dropped a browser message that isn't JSON")
		return browserVerdict{}
	}
	data = g.scrubFramedCookies(&m, data)
	childMethod, childOut, childDrop, childSt, childEvent := g.childDocWalkOutsideMu(data, &m)
	g.mu.Lock()
	defer g.mu.Unlock()
	defer g.endIngressLocked(&m)
	gen := g.notePlacementLocked()
	g.noteRootEnvelopeLocked(&m, data)
	g.docIdentitySeq++
	g.noteCacheNamesEventLocked(&m)
	defer func() { verdict.releases = g.takeReleasesLocked() }()
	defer func() { verdict.page = append(verdict.page, g.takeAnsweredHeldLocked()...) }()
	defer g.resolveUnknownLocked()
	subject := g.frameEventSubjectLocked(&m)
	prior := g.frameEventStateLocked(subject)
	status := g.ingressStatusLocked(&m, subject, prior)
	g.beginPassLocked(raw, gen, status)
	defer g.completeIframeDeliveryLocked(&m, subject, prior, &verdict)
	frameSend := g.frameEventLocked(&m)
	frameSend = append(frameSend, g.observeWorkerOriginLocked(&m)...)
	defer func() {
		verdict.send = append(verdict.send, g.futureBindingsLocked(&m)...)
		verdict.send = append(verdict.send, g.startupRetryLocked(&m)...)
		verdict.send = append(verdict.send, g.resetFrameSettingsLocked()...)
		verdict.send = append(verdict.send, g.recheckDebuggersLocked()...)
		recheck := m.ID != nil
		switch m.Method {
		case "Target.targetCreated", "Target.targetInfoChanged", "Target.targetDestroyed", "Target.attachedToTarget", "Runtime.executionContextCreated", "Runtime.executionContextDestroyed", "Runtime.executionContextsCleared", "Page.frameAttached", "Page.frameDetached", "Page.frameNavigated", "Page.documentOpened":
			recheck = true
		}
		if recheck {
			verdict.send = append(verdict.send, g.refreshFrameParentsLocked()...)
			verdict.send = append(verdict.send, g.probeIframeOwnersLocked()...)
			verdict.send = append(verdict.send, g.cutFrameCastsLocked()...)
		}
	}()
	defer func() {
		settled := g.settleHoldsLocked()
		verdict.send = append(verdict.send, settled.send...)
		verdict.page = append(verdict.page, settled.page...)
		verdict.page = append(verdict.page, g.releaseArmRepliesLocked()...)
		verdict.page = append(verdict.page, g.takeContextSettlePageLocked()...)
		verdict.send = append(verdict.send, g.takeContextSettleSendLocked()...)
		verdict.send = append(verdict.send, frameSend...)
	}()
	defer func() { verdict.ingress = g.ingressStampLocked(raw, verdict.forward, gen, status) }()
	g.progressLocked(&m)
	if m.ID != nil {
		if childMethod != "" {
			return g.finishChildDocReplyLocked(&m, data, childMethod, childOut, childDrop, childSt)
		}
		return g.answerLocked(&m, data)
	}
	if v, handled := g.privateEventLocked(&m, data); handled {
		return v
	}
	if g.unownedEnvelopeLocked(&m) {
		return browserVerdict{}
	}
	if v, handled := g.subscriptionEventLocked(&m, data); handled {
		return v
	}
	if m.SessionID != "" && m.SessionID == g.relaySession {
		return g.relayEventLocked(&m)
	}
	if nt, ok := g.navSessions[m.SessionID]; ok && m.SessionID != "" {
		v := g.navRequestLocked(nt, &m)
		g.coverageNetworkLocked(nt, &m)
		v.send = append(v.send, g.navEventLocked(nt, &m)...)
		return g.withPendingPageLocked(v)
	}
	return g.clientEventLocked(&m, data, iframeWalk{event: childEvent, out: childOut, drop: childDrop, st: childSt, prior: g.removalStateLocked(&m, subject, prior)})
}

func (g *guard) clientEventLocked(m *message, data []byte, walk iframeWalk) browserVerdict {
	if m.SessionID != "" && g.gone[m.SessionID] {
		return browserVerdict{}
	}
	if v, handled := g.restrictedIframeEventLocked(m, data, walk.prior); handled {
		return v
	}
	if g.sessionRefusedLocked(m.SessionID) {
		return g.refusedSessionEventLocked(m, data)
	}
	if g.unverifiedEventLocked(m) {
		switch m.Method {
		case "Debugger.scriptParsed", "Debugger.scriptFailedToParse":
			g.scriptEvent(m, data)
		case "Debugger.paused":
			msg, _ := g.newCallLocked(m.SessionID, "Debugger.resume", nil, false)
			return browserVerdict{send: [][]byte{msg}}
		}
		return browserVerdict{}
	}
	if walk.event {
		return g.finishChildDocEventLocked(m, data, walk.out, walk.drop, walk.st)
	}
	return g.pageBrowserEventLocked(m, data)
}

func (g *guard) privateEventLocked(m *message, data []byte) (browserVerdict, bool) {
	if v, ok := g.sealedTabEventLocked(m, data); ok {
		return v, true
	}
	return g.originReaderEventLocked(m)
}

func (g *guard) unverifiedEventLocked(m *message) bool {
	return !errorPageEvent(m.Method) && (g.errorPageSessionLocked(m.SessionID) || g.sessionUnconfirmedLocked(m.SessionID) && !g.confirmedRecoveryEventLocked(m.SessionID, m.Method))
}

func (g *guard) refusedSessionEventLocked(m *message, data []byte) browserVerdict {
	if h := g.held[m.SessionID]; h != nil {
		if t := g.targets[h.target]; t != nil && g.pendingRootProtectedLocked(t, m) {
			return browserVerdict{send: g.markExecutingFrameLocked(t)}
		}
	}
	if owner := g.sessionOwnerLocked(m.SessionID); owner != nil && !owner.gone && owner.protected {
		if send := g.noteRefusedChildOriginLocked(owner, m); len(send) > 0 {
			return browserVerdict{send: send}
		}
	}
	if m.Method == "Target.attachedToTarget" && (g.attachedWorkerLocked(m) || g.attachedIframeLocked(m) || g.held[m.SessionID] != nil) {
		return g.attachedUnderHeldLocked(m, data)
	}
	return browserVerdict{}
}

func (g *guard) pendingRootProtectedLocked(t *target, m *message) bool {
	return !t.gone && !t.protected && g.heldRootProtectedLocked(t, m)
}

func (g *guard) heldRootProtectedLocked(t *target, m *message) bool {
	switch m.Method {
	case "Runtime.executionContextCreated":
		var p struct {
			Context execContext `json:"context"`
		}
		return json.Unmarshal(m.Params, &p) == nil && defaultContextProtected(g.o, p.Context, t)
	case "Page.frameNavigated", "Page.documentOpened":
		var p struct {
			Frame confirmFrame `json:"frame"`
		}
		return json.Unmarshal(m.Params, &p) == nil && p.Frame.ID == t.id && (p.Frame.ParentID == "" || t.typ == "iframe") && g.mainFrameLoaded(p.Frame.URL, p.Frame.SecurityOrigin)
	}
	return false
}

func (g *guard) noteRefusedChildOriginLocked(owner *target, m *message) [][]byte {
	switch m.Method {
	case "Page.frameNavigated", "Page.documentOpened":
		var p struct {
			Frame confirmFrame `json:"frame"`
		}
		if json.Unmarshal(m.Params, &p) == nil && p.Frame.ID != "" && p.Frame.ID != owner.id && p.Frame.ParentID != "" && (g.ownFrameOriginProtected(p.Frame.SecurityOrigin) || g.ownFrameOriginProtected(p.Frame.URL)) {
			return g.observeOwnFrameLocked(owner.id, p.Frame.ID, p.Frame.URL, p.Frame.SecurityOrigin, "")
		}
	case "Runtime.executionContextCreated":
		var p struct {
			Context execContext `json:"context"`
		}
		if json.Unmarshal(m.Params, &p) == nil && p.Context.AuxData.IsDefault && p.Context.AuxData.FrameID != "" && p.Context.AuxData.FrameID != owner.id && g.ownFrameOriginProtected(p.Context.Origin) {
			return g.observeOwnFrameLocked(owner.id, p.Context.AuxData.FrameID, "", p.Context.Origin, "")
		}
	}
	return nil
}

func (g *guard) finishChildDocEventLocked(m *message, raw, out []byte, drop bool, st *childDocStripState) browserVerdict {
	rebuild := g.applyChildDocMarksLocked(m.SessionID, st)
	if drop {
		return browserVerdict{page: rebuild}
	}
	if out == nil {
		out = raw
	}
	if childDocBytesReplaced(raw, out) {
		if err := json.Unmarshal(out, m); err != nil {
			return browserVerdict{page: rebuild}
		}
	}
	v := g.pageBrowserEventAfterChildDocLocked(m, out)
	v.page = append(rebuild, v.page...)
	return v
}

func (g *guard) finishChildDocReplyLocked(m *message, raw []byte, method string, out []byte, drop bool, st *childDocStripState) browserVerdict {
	k := callKey{m.SessionID, *m.ID}
	if _, ok := g.pending[k]; !ok {
		return browserVerdict{}
	}
	if g.pendingMethods[k] != method {
		if _, ok := g.takeResponseMetaLocked(m); !ok {
			return browserVerdict{}
		}
		rebuild := g.applyChildDocMarksLocked(m.SessionID, st)
		return browserVerdict{forward: refusal(*m.ID, m.SessionID, refusedTarget), page: rebuild}
	}
	delete(g.pendingMethods, k)
	rebuild := g.applyChildDocMarksLocked(m.SessionID, st)
	if drop {
		return browserVerdict{page: rebuild}
	}
	if out == nil {
		if st != nil && st.hitProtected {
			out = refusal(*m.ID, m.SessionID, refusedTarget)
		} else {
			out = raw
		}
	}
	if childDocBytesReplaced(raw, out) {
		g.refreshChildDocMessage(m, out)
	}
	v := g.answerLocked(m, out)
	v.page = append(rebuild, v.page...)
	return v
}

func (g *guard) pageBrowserEventAfterChildDocLocked(m *message, data []byte) browserVerdict {
	if consoleMethod(m.Method) {
		p, _ := decodeObject(m.Params)
		if !g.consoleEventAllowedLocked(m.SessionID, m.Method, p) {
			g.logConsoleWithheldLocked(m.Method)
			g.retainConsoleRecoveryLocked(m, data)
			return browserVerdict{}
		}
	}
	if h, ok := eventHandlers[m.Method]; ok {
		return h(g, m, data)
	}
	if g.storageEventDropped(m) {
		return browserVerdict{}
	}
	if g.frameContentEventDropped(m) {
		return browserVerdict{}
	}
	return browserVerdict{forward: data}
}

func (g *guard) pageBrowserEventLocked(m *message, data []byte) browserVerdict {
	return g.orderRecordedForwardLocked(g.pageBrowserEventAfterChildDocLocked(m, data), m)
}

func (g *guard) storageEventDropped(m *message) bool {
	if !strings.HasPrefix(m.Method, "Storage.") && !strings.HasPrefix(m.Method, "BackgroundService.") && !strings.HasPrefix(m.Method, "DOMStorage.") {
		return false
	}
	p, ok := decodeObject(m.Params)
	return ok && (g.eventProtected(p, 0) || tooDeep(p, 0))
}

func (g *guard) ownsClientAnswerLocked(k callKey) bool {
	g.expireRetiredLocked(time.Now())
	if _, retired := g.retiredCalls[k]; retired {
		delete(g.retiredCalls, k)
		return false
	}
	_, ok := g.pending[k]
	return ok
}

func (g *guard) relayAnswerLocked(k callKey, m *message) (browserVerdict, bool) {
	rc, ok := g.relayCalls[k]
	if !ok {
		if k.session != "" && k.session == g.relaySession && k.id >= relayIDBase {
			var r struct{ SessionID string }
			if json.Unmarshal(m.Result, &r) == nil && r.SessionID != "" && g.sessions[r.SessionID] == nil && !g.sessionRefusedLocked(r.SessionID) {
				g.addRefusedLocked(r.SessionID)
				return browserVerdict{send: [][]byte{g.closeIframeProbeLocked(r.SessionID)}}, true
			}
		}
		return browserVerdict{}, false
	}
	delete(g.relayCalls, k)
	if rc.window != nil {
		return browserVerdict{window: &windowAnswer{rc.window, *m}, page: g.takePendingPageLocked()}, true
	}
	if rc.ch != nil {
		rc.ch <- *m
	}
	if rc.fn != nil {
		return browserVerdict{send: rc.fn(*m), page: g.takePendingPageLocked()}, true
	}
	return browserVerdict{page: g.takePendingPageLocked()}, true
}

type responseMeta struct {
	k           callKey
	kind        callKind
	childMethod string
	ownerFrame  string
	ownerCall   bool
	versionCall bool
	markMethod  string
	treeCall    bool
	framedTree  bool
	sealedTree  *sealedTreeCall
	lockedTree  *lockedTreeCall
	cacheNames  *cacheNamesCall
	attached    string
	bc          bodyCall
	body        bool
	sealedAck   bool
	outlived    bool
	netReply    int
	netCheck    bool
}

func (g *guard) takeResponseMetaLocked(m *message) (responseMeta, bool) {
	k := callKey{m.SessionID, *m.ID}
	owned := g.ownsClientAnswerLocked(k)
	g.noteWorldReplyLocked(m, owned)
	if !owned {
		g.dropChildDocMethodLocked(k)
		return responseMeta{}, false
	}
	meta := responseMeta{k: k}
	meta.ownerFrame, meta.ownerCall = g.extensionOwnerCalls[k]
	delete(g.extensionOwnerCalls, k)
	meta.versionCall = g.versionCalls[k]
	delete(g.versionCalls, k)
	meta.markMethod = g.extensionMarkCalls[k]
	delete(g.extensionMarkCalls, k)
	meta.sealedAck = g.sealedAcks[k]
	delete(g.sealedAcks, k)
	meta.netReply, meta.netCheck = g.recoveryReplies[k]
	delete(g.recoveryReplies, k)
	meta.kind = g.pending[k]
	if meta.kind == kindNavigate {
		meta.kind = kindPlain
		g.noteNavigateReplyLocked(m)
	}
	g.startupAnsweredLocked(k, m)
	meta.cacheNames = g.cacheNamesCalls[k]
	if meta.cacheNames != nil {
		g.pendingRelease = append(g.pendingRelease, meta.cacheNames.reservation)
		delete(g.cacheNamesCalls, k)
	}
	meta.childMethod = g.pendingMethods[k]
	delete(g.pending, k)
	delete(g.pendingMethods, k)
	meta.treeCall = g.treeCalls[k]
	delete(g.treeCalls, k)
	meta.framedTree = g.framedTrees[k]
	delete(g.framedTrees, k)
	if call, ok := g.sealedTrees[k]; ok {
		meta.sealedTree = &call
		delete(g.sealedTrees, k)
	}
	if call, ok := g.lockedTrees[k]; ok {
		meta.lockedTree = &call
		delete(g.lockedTrees, k)
	}
	g.clientRequestAnsweredLocked(k, m.Error != nil)
	g.continuedLocked(k, m.Error != nil)
	g.fulfilledReplyLocked(k, m.Error != nil)
	g.fetchDisabledLocked(k, m.Error != nil)
	meta.attached = g.attachCalls[k]
	g.attachDoneLocked(k)
	meta.bc, meta.body = g.bodyCalls[k]
	delete(g.bodyCalls, k)
	meta.outlived = g.outlivedLocked(k)
	return meta, true
}

func (g *guard) staleResponseLocked(m *message, meta responseMeta) (browserVerdict, bool) {
	if v, refused := g.browserReplyLocked(meta.kind, meta.k, meta.attached, m); refused {
		return v, true
	}
	if !g.debuggerReplyLocked(meta.k, m) {
		return browserVerdict{forward: refusal(*m.ID, m.SessionID, refusedTarget)}, true
	}
	if g.sessionRefusedLocked(m.SessionID) {
		return browserVerdict{forward: refusal(*m.ID, m.SessionID, refusedTarget), send: g.closeStreamLocked(meta.bc, m)}, true
	}
	if meta.sealedTree != nil {
		return g.sealedTreeReplyLocked(m, *meta.sealedTree), true
	}
	if meta.treeCall && m.Error == nil && g.lockedTreeOriginKnownLocked(m) {
		if meta.lockedTree != nil {
			return g.lockedTreeReplyLocked(m, *meta.lockedTree), true
		}
		if g.lockedTreeStampLocked(m.SessionID).target != nil {
			return browserVerdict{forward: refusal(*m.ID, m.SessionID, refusedTarget)}, true
		}
	}
	if meta.treeCall && g.sealedSessionLocked(m.SessionID) != nil {
		reason := refusedOutlived
		if g.leaseFrameReads || g.frameLockLocked(g.worldTargetLocked(m.SessionID), true) {
			reason = refusedTarget
		}
		return browserVerdict{forward: refusal(*m.ID, m.SessionID, sealedRefusal(g.sessionTargetLocked(m.SessionID), reason))}, true
	}
	if meta.sealedAck && !safeSetupReply(meta.kind, m) {
		return browserVerdict{forward: refusal(*m.ID, m.SessionID, refusedOutlived)}, true
	}
	if meta.netCheck && !recoveryReplyValid(meta.netReply, m) {
		return browserVerdict{forward: refusal(*m.ID, m.SessionID, refusedNetworkReply)}, true
	}
	if meta.outlived {
		g.logf("cdp: dropped an answer from a previous document")
		return browserVerdict{forward: refusal(*m.ID, m.SessionID, sealedRefusal(g.sessionTargetLocked(m.SessionID), refusedOutlived)), send: g.closeStreamLocked(meta.bc, m)}, true
	}
	return browserVerdict{}, false
}

func (g *guard) responseLocked(m *message, data []byte) browserVerdict {
	k := callKey{m.SessionID, *m.ID}
	if v, handled := g.relayAnswerLocked(k, m); handled {
		return v
	}
	if r := g.sealedTabs[m.SessionID]; r != nil {
		return g.sealedTabReplyLocked(r, m)
	}
	meta, ok := g.takeResponseMetaLocked(m)
	if !ok {
		return browserVerdict{}
	}
	cookieReason := g.cookieReadAnswerLocked(meta.k, m)
	acceptedAttach := false
	defer func() {
		if meta.kind == kindAttach && !acceptedAttach {
			g.dropPendingTouchLocked(meta.k)
		}
	}()
	if v, stop := g.staleResponseLocked(m, meta); stop {
		return v
	}
	if out := g.scopedAnswerLocked(meta, m, cookieReason); out != nil {
		return browserVerdict{forward: out}
	}
	data = g.plainErrorLocked(m, data)
	if stripped, drop, handled := g.stripChildDocReplyBeforeHoldLocked(m, data, meta.childMethod); handled {
		if drop {
			return browserVerdict{}
		}
		data = stripped
	}
	if meta.body {
		return g.bodyAnswerLocked(meta.k, meta.bc, m, data)
	}
	if meta.ownerCall {
		return g.extensionOwnerAnswerLocked(meta.ownerFrame, m, data)
	}
	g.noteVersionReplyLocked(meta.k, !meta.versionCall || m.Error != nil)
	g.noteExtensionMarkReplyLocked(meta.k, meta.markMethod, m.Error != nil)
	tree, done := g.clientTreeResponseLocked(meta, m)
	if done {
		return tree
	}
	treePage, treeSend := tree.page, tree.send
	if meta.kind == kindHistory && m.Error == nil {
		return g.historyReplyLocked(m, data)
	}
	if m.Error != nil || meta.kind == kindPlain {
		return browserVerdict{forward: data, send: treeSend, page: treePage}
	}
	res, refused := g.decodedAnswerLocked(meta.kind, m, data)
	if refused != nil {
		return browserVerdict{forward: refused, send: treeSend, page: treePage}
	}
	if meta.kind == kindAttach {
		if v, handled, accepted := g.attachReplyHoldLocked(meta.attached, m, res, treeSend, treePage); handled {
			acceptedAttach = accepted
			return v
		}
	}
	sid, _ := res["sessionId"].(string)
	newAttach := meta.kind == kindAttach && g.sessions[sid] == nil
	send, hide := g.applyResultKindLocked(meta.kind, meta.attached, m.SessionID, res)
	send = append(treeSend, send...)
	acceptedAttach = meta.kind != kindAttach || !hide
	if hide {
		return g.hiddenResultLocked(meta.kind, m, res, browserVerdict{send: send, page: treePage})
	}
	m.Result = encode(res)
	out := encode(m)
	if newAttach {
		g.sessions[sid].issueAnnouncement(out, true)
	}
	return browserVerdict{forward: out, send: send, page: treePage}
}

func (g *guard) storageKeyReplyLocked(res map[string]any, ok bool) bool {
	key, isString := res["storageKey"].(string)
	return ok && isString && !g.o.StorageKey(key)
}

func (g *guard) decodedAnswerLocked(kind callKind, m *message, data []byte) (map[string]any, []byte) {
	res, ok := decodeObject(m.Result)
	if kind == kindStorageKey && !g.storageKeyReplyLocked(res, ok) {
		return nil, refusal(*m.ID, m.SessionID, refusedTarget)
	}
	if !ok {
		return nil, undecodedAnswer(kind, m, data)
	}
	return res, nil
}

func (g *guard) treeResponseLocked(treeCall bool, m *message) browserVerdict {
	if !treeCall || m.Error != nil {
		return browserVerdict{}
	}
	t := g.sessionTargetLocked(m.SessionID)
	if t == nil {
		return browserVerdict{}
	}
	if _, ok := treeRootOf(t, m.Result); !ok {
		return browserVerdict{forward: refusal(*m.ID, m.SessionID, refusedTarget)}
	}
	protected, failed := g.treeRootVerdictLocked(t, m.Result)
	if protected {
		return browserVerdict{forward: refusal(*m.ID, m.SessionID, refusedTarget), send: g.markExecutingFrameLocked(t)}
	}
	if g.treeRootSealedLocked(t, m.Result) {
		return browserVerdict{forward: refusal(*m.ID, m.SessionID, sealedRefusal(t, refusedOutlived))}
	}
	g.noteFrameTreeResultLocked(t.id, m.Result)
	v := browserVerdict{page: g.takeContextSettlePageLocked(), send: g.takeContextSettleSendLocked()}
	if g.leaseFrameReads && (failed || g.framesProtectedLocked(t.id)) {
		v.forward = refusal(*m.ID, m.SessionID, refusedTarget)
	}
	return v
}

func (g *guard) attachReplyHoldLocked(attached string, m *message, res map[string]any, treeSend, treePage [][]byte) (browserVerdict, bool, bool) {
	if refused, cutSend := g.attachReplyCutLocked(attached, m, res); refused {
		return browserVerdict{forward: refusal(*m.ID, m.SessionID, refusedTarget), send: append(treeSend, cutSend...), page: append(treePage, g.takePendingPageLocked()...)}, true, false
	}
	if held, holdSend, holdPage := g.holdHistoryAttachReplyLocked(attached, m, res); held {
		sid, _ := res["sessionId"].(string)
		return browserVerdict{send: append(treeSend, holdSend...), page: append(treePage, holdPage...), hold: []string{sid}}, true, true
	}
	if held, holdSend, holdPage := g.holdDocConfirmReplyLocked(attached, m, res); held {
		holdSend = append(holdSend, g.noteExplicitDocConfirmObserveLocked(attached)...)
		return browserVerdict{send: append(treeSend, holdSend...), page: append(treePage, holdPage...)}, true, true
	}
	return browserVerdict{}, false, false
}

func (g *guard) applyResultKindLocked(kind callKind, attached, session string, res map[string]any) ([][]byte, bool) {
	switch kind {
	case kindTargets:
		return g.applyTargetsResultLocked(res), false
	case kindTargetInfo:
		info, _ := toInfo(res["targetInfo"])
		send := g.infoLocked(res["targetInfo"])
		hide := g.listingHiddenLocked(info) || !g.browserInfoShownLocked(info)
		if !hide {
			g.noteWorkerShownLocked(info)
		}
		return send, hide
	case kindCookies:
		if cookies, present := res["cookies"]; present {
			res["cookies"] = g.filterCookies(cookies)
		}
	case kindTrustTokens:
		res["tokens"] = g.filterTrustTokens(res["tokens"])
	case kindAffectedURLs:
		res["matchedUrls"] = filterStrings(res["matchedUrls"], g.o.Loaded)
	case kindStreams:
		g.recordStreamsLocked(res)
	case kindBrowserSession:
		if s, _ := res["sessionId"].(string); s != "" && !g.gone[s] {
			g.browserSessions[s] = true
			g.invalidatePlacement()
			g.noteBrowserParentLocked(s, session)
		}
	case kindCreate:
		id, _ := res["targetId"].(string)
		return g.touchLocked(id, "page"), false
	case kindAttach:
		return g.applyAttachResultLocked(attached, session, res)
	case kindScript:
		if id, _ := res["identifier"].(string); id != "" {
			g.scripts[admittedScriptKey(session, id)] = true
		}
	}
	return nil, false
}

func (g *guard) applyTargetsResultLocked(res map[string]any) [][]byte {
	list, _ := res["targetInfos"].([]any)
	kept := make([]any, 0, len(list))
	var send [][]byte
	for _, item := range list {
		info, _ := toInfo(item)
		if info.TargetID != "" && !g.opened[info.TargetID] {
			g.listed[info.TargetID] = true
			if !g.preserveOpenedSeenLocked(info.TargetID) {
				g.forgetOpenedSeenLocked(info.TargetID)
			}
		}
		send = append(send, g.infoLocked(item)...)
		if g.listedLocked(info) && !g.listingHiddenLocked(info) && g.browserInfoShownLocked(info) {
			kept = append(kept, item)
			g.noteWorkerShownLocked(info)
		}
	}
	res["targetInfos"] = kept
	return send
}

func (g *guard) attachReplyCutLocked(attached string, m *message, res map[string]any) (bool, [][]byte) {
	if !attachReplyRefuseProtected() {
		return false, nil
	}
	sid, _ := res["sessionId"].(string)
	t := g.targets[attached]
	if sid == "" || sid == g.relaySession || t == nil || t.typ == "browser" || t.typ == "iframe" || workerTypes[t.typ] {
		return false, nil
	}
	s := g.sessions[sid]
	cut := g.hidden[sid] || g.refused[sid] || g.docFailed[sid] || (s != nil && s.refused)
	if !cut && !t.protected {
		return false, nil
	}
	g.logf("cdp: refused an attach answered after its target moved onto a protected origin target=%s session=%s", t.id, sid)
	g.noteAttachCutLocked(sid)
	if dc := g.docInflight[attached]; dc != nil && !dc.done && dc.holds[sid] != nil {
		return true, g.failDocConfirmLocked(dc)
	}
	if cut || g.gone[sid] {
		return true, nil
	}
	g.noteHiddenLocked(sid, t.id)
	g.addRefusedLocked(sid)
	if g.docFailed == nil {
		g.docFailed = map[string]bool{}
	}
	g.docFailed[sid] = true
	g.invalidatePlacement()
	msg, _ := g.newCallLocked(m.SessionID, "Target.detachFromTarget", map[string]any{"sessionId": sid}, false)
	return true, [][]byte{msg}
}

func (g *guard) applyAttachResultLocked(attached, session string, res map[string]any) ([][]byte, bool) {
	if g.workerConcealedLocked(attached) || g.protectedWorkerIDLocked(attached) || g.iframeConcealedLocked(attached) || g.protectedIframeIDLocked(attached) {
		return nil, true
	}
	g.markTouchedLocked(attached)
	if t, ok := g.targets[attached]; ok {
		if workerTypes[t.typ] || t.typ == "iframe" {
			t.shown = true
		}
		g.attachAnsweredLocked(session, res, t)
		send := g.touchLocked(attached, t.typ)
		send = append(send, g.noteExplicitDocConfirmObserveLocked(attached)...)
		return send, false
	}
	g.logf("cdp: attach counted as touch without a known target target=%s", attached)
	return nil, false
}

func toInfo(v any) (targetInfo, map[string]any) {
	obj, _ := v.(map[string]any)
	var info targetInfo
	if obj == nil {
		return info, nil
	}
	_ = json.Unmarshal(encode(obj), &info)
	return info, obj
}

func (g *guard) infoLocked(v any) [][]byte {
	info, obj := toInfo(v)
	if obj == nil || info.TargetID == "" {
		return nil
	}
	send := g.observeLocked(info)
	send = append(send, g.probeInheritedFrameLocked(g.targets[info.TargetID])...)
	if g.blankFailedLoadInfoLocked(obj, info) {
		return send
	}
	g.redactInfoLocked(obj, info)
	return send
}

func (g *guard) redactInfoLocked(obj map[string]any, info targetInfo) bool {
	if obj == nil {
		return false
	}
	if g.blankFailedLoadInfoLocked(obj, info) {
		return true
	}
	if !g.targetProtectedLocked(info.TargetID) && !g.infoVerdictLocked(info).protected {
		return false
	}
	if frameCarrierListingRedactEnabled() {
		redacted := redactURL(info.URL)
		obj["url"] = redacted
		obj["title"] = redacted
	}
	return true
}

func (g *guard) relayEventLocked(m *message) browserVerdict {
	var p struct {
		TargetInfo targetInfo `json:"targetInfo"`
		TargetID   string     `json:"targetId"`
		SessionID  string     `json:"sessionId"`
	}
	_ = json.Unmarshal(m.Params, &p)
	switch m.Method {
	case "Target.targetCreated", "Target.targetInfoChanged":
		g.noteStreamOpenedLocked(p.TargetInfo)
		send := g.observeLocked(p.TargetInfo)
		send = append(send, g.probeInheritedFrameLocked(g.targets[p.TargetInfo.TargetID])...)
		if p.TargetInfo.URL == "" || len(g.held) == 0 {
			return browserVerdict{send: send}
		}
		v := g.releaseLocked(p.TargetInfo.TargetID, decodeParams(m.Params)["targetInfo"])
		v.send = append(send, v.send...)
		return v
	case "Target.targetDestroyed":
		page, goneSend := g.destroyedLocked(p.TargetID)
		return browserVerdict{send: goneSend, page: page}
	case "Target.targetCrashed":
		g.retireRootLocked(p.TargetID, "crashed")
	case "Target.detachedFromTarget":
		g.iframeReaderLostLocked(p.SessionID)
		g.navDetachedLocked(p.SessionID)
	}
	return browserVerdict{}
}

type eventHandler func(g *guard, m *message, data []byte) browserVerdict

var eventHandlers = map[string]eventHandler{
	"Target.targetCreated":                       (*guard).targetEvent,
	"Target.targetInfoChanged":                   (*guard).targetEvent,
	"Target.targetDestroyed":                     (*guard).targetGoneEvent,
	"Target.targetCrashed":                       (*guard).targetGoneEvent,
	"Inspector.targetCrashed":                    (*guard).workerEndedEvent,
	"Target.attachedToTarget":                    (*guard).attachedEvent,
	"Target.detachedFromTarget":                  (*guard).detachedEvent,
	"Target.receivedMessageFromTarget":           (*guard).innerMessageEvent,
	"Page.frameNavigated":                        (*guard).frameNavigatedEvent,
	"Page.frameStartedNavigating":                (*guard).frameStartedNavigatingEvent,
	"Page.documentOpened":                        forwardEvent,
	"Page.screencastFrame":                       (*guard).screencastFrameEvent,
	"Runtime.executionContextCreated":            (*guard).contextCreatedEvent,
	"Runtime.executionContextDestroyed":          (*guard).contextGoneEvent,
	"Runtime.executionContextsCleared":           (*guard).contextsClearedEvent,
	"Runtime.consoleAPICalled":                   (*guard).contextEvent,
	"Runtime.exceptionThrown":                    (*guard).contextEvent,
	"Runtime.bindingCalled":                      (*guard).contextEvent,
	"Debugger.scriptParsed":                      (*guard).scriptEvent,
	"CSS.styleSheetAdded":                        (*guard).styleSheetEvent,
	"CSS.styleSheetChanged":                      (*guard).sheetIdentityEvent,
	"CSS.styleSheetRemoved":                      (*guard).sheetIdentityEvent,
	"Debugger.scriptFailedToParse":               (*guard).scriptEvent,
	"Debugger.breakpointResolved":                (*guard).breakpointEvent,
	"Debugger.paused":                            (*guard).debuggerPausedEvent,
	"Profiler.consoleProfileStarted":             (*guard).consoleProfileEvent,
	"Profiler.consoleProfileFinished":            (*guard).consoleProfileEvent,
	"Console.messageAdded":                       (*guard).consoleMessageEvent,
	"Log.entryAdded":                             (*guard).logEntryEvent,
	"Audits.issueAdded":                          (*guard).auditIssueEvent,
	"Network.requestWillBeSent":                  afterRequest((*guard).requestEvent, levelKnown),
	"Network.requestWillBeSentExtraInfo":         (*guard).extraEvent,
	"Network.responseReceived":                   afterRequest((*guard).responseEvent, levelSettled),
	"Network.responseReceivedExtraInfo":          (*guard).extraEvent,
	"Network.responseReceivedEarlyHints":         (*guard).earlyHintsEvent,
	"Network.signedExchangeReceived":             (*guard).signedExchangeEvent,
	"Network.loadingFinished":                    afterRequest(forwardEvent, levelSettled),
	"Network.loadingFailed":                      afterRequest(forwardEvent, levelSettled),
	"Network.requestIntercepted":                 (*guard).pauseGateEvent,
	"Network.webSocketCreated":                   afterRequest((*guard).socketCreatedEvent, levelSettled),
	"Network.webTransportCreated":                afterRequest((*guard).socketCreatedEvent, levelSettled),
	"Network.webSocketWillSendHandshakeRequest":  (*guard).markedDropEvent,
	"Network.webSocketHandshakeResponseReceived": (*guard).markedDropEvent,
	"Network.webSocketFrameError":                (*guard).markedDropEvent,
	"Network.eventSourceMessageReceived":         (*guard).markedDropEvent,
	"Network.dataReceived":                       (*guard).markedDropEvent,
	"Fetch.requestPaused":                        (*guard).pauseGateEvent,
	"Fetch.authRequired":                         (*guard).pauseGateEvent,
	"ServiceWorker.workerRegistrationUpdated":    (*guard).swRegistrationsEvent,
	"ServiceWorker.workerVersionUpdated":         (*guard).swVersionsEvent,
	"ServiceWorker.workerErrorReported":          (*guard).swErrorEvent,
}

func (g *guard) withParams(m *message, data []byte, fn func(p map[string]any) (keep, changed bool, send [][]byte)) browserVerdict {
	p, ok := decodeObject(m.Params)
	if !ok {
		return browserVerdict{forward: data}
	}
	keep, changed, send := fn(p)
	var v browserVerdict
	switch {
	case !keep:
		v = browserVerdict{send: send}
	case changed:
		m.Params = encode(p)
		v = browserVerdict{forward: encode(m), send: send}
	default:
		v = browserVerdict{forward: data, send: send}
	}
	return g.withPendingPageLocked(v)
}

func (g *guard) targetEvent(m *message, data []byte) browserVerdict {
	var released browserVerdict
	v := g.withParams(m, data, func(p map[string]any) (bool, bool, [][]byte) {
		info, obj := toInfo(p["targetInfo"])
		g.noteStreamOpenedLocked(info)
		send := g.infoLocked(p["targetInfo"])
		released = g.releaseOnTargetEventLocked(m, info)
		if t := g.targets[info.TargetID]; t != nil && t.originProbe != nil {
			g.retainIframeDiscoveryLocked(t, m, data)
		}
		if g.listingHiddenLocked(info) || !g.browserInfoShownLocked(info) {
			return false, false, send
		}
		keep := g.listedLocked(info)
		if keep {
			g.noteWorkerShownLocked(info)
		}
		st := g.errorProofOfLocked(info.TargetID)
		blanked := obj != nil && (st == errorProofPending || st == errorProofFailed || st == errorProofProtected || g.failedLoadNeedsProofLocked(g.targets[info.TargetID]))
		changed := obj != nil && (g.targetProtectedLocked(info.TargetID) || g.infoVerdictLocked(info).protected || blanked)
		return keep, changed, send
	})
	v.send = append(v.send, released.send...)
	v.page = append(v.page, released.page...)
	return v
}

func (g *guard) releaseOnTargetEventLocked(m *message, info targetInfo) browserVerdict {
	if info.URL == "" || info.TargetID == "" || len(g.held) == 0 {
		return browserVerdict{}
	}
	if !g.targetProtectedLocked(info.TargetID) && g.infoVerdictLocked(info).protected {
		return browserVerdict{}
	}
	return g.releaseLocked(info.TargetID, decodeParams(m.Params)["targetInfo"])
}

func (g *guard) protectedWorkerLocked(info targetInfo) bool {
	return workerTypes[info.Type] && (g.targetProtectedLocked(info.TargetID) || g.infoVerdictLocked(info).loaded() || g.workerConcealedLocked(info.TargetID))
}

func (g *guard) protectedIframeLocked(info targetInfo) bool {
	if info.Type != "iframe" {
		return false
	}
	t := g.targets[info.TargetID]
	v := g.infoVerdictLocked(info)
	if g.extensionFrameTargetLocked(t) || v.extensionFrame {
		return false
	}
	return g.targetProtectedLocked(info.TargetID) || v.loaded() || g.iframeConcealedLocked(info.TargetID)
}

func (g *guard) listingHiddenLocked(info targetInfo) bool {
	return g.protectedWorkerLocked(info) || g.protectedIframeLocked(info)
}

func (g *guard) protectedWorkerIDLocked(id string) bool {
	t := g.targets[id]
	return t != nil && workerTypes[t.typ] && t.protected
}

func (g *guard) protectedIframeIDLocked(id string) bool {
	t := g.targets[id]
	if t == nil || t.typ != "iframe" {
		return false
	}
	if g.extensionFrameTargetLocked(t) {
		return false
	}
	return t.protected
}

func (g *guard) listedLocked(info targetInfo) bool {
	return !protect.HiddenType(info.Type) && (g.sealedLocked(info.TargetID) || !g.infoVerdictLocked(info).unparseable)
}

func (g *guard) targetGoneEvent(m *message, data []byte) browserVerdict {
	var p struct {
		TargetID string `json:"targetId"`
	}
	_ = json.Unmarshal(m.Params, &p)
	var send [][]byte
	var page [][]byte
	if m.Method == "Target.targetDestroyed" {
		page, send = g.destroyedLocked(p.TargetID)
	} else {
		g.retireRootLocked(p.TargetID, "crashed")
	}
	if !g.browserGoneShownLocked(p.TargetID) || g.hiddenTargetLocked(p.TargetID) || (m.Method == "Target.targetDestroyed" && (g.protectedWorkerIDLocked(p.TargetID) || g.workerConcealedLocked(p.TargetID) || g.workerUnshownLocked(p.TargetID) || g.protectedIframeIDLocked(p.TargetID) || g.iframeConcealedLocked(p.TargetID) || g.iframeUnshownLocked(p.TargetID))) {
		return browserVerdict{send: send, page: page}
	}
	return browserVerdict{forward: data, send: send, page: page}
}

func (g *guard) hiddenTargetLocked(id string) bool {
	t, ok := g.targets[id]
	return ok && protect.HiddenType(t.typ)
}

func (g *guard) attachedWorkerLocked(m *message) bool {
	var p struct {
		TargetInfo targetInfo `json:"targetInfo"`
	}
	_ = json.Unmarshal(m.Params, &p)
	return workerTypes[p.TargetInfo.Type]
}

func (g *guard) attachedIframeLocked(m *message) bool {
	var p struct {
		TargetInfo targetInfo `json:"targetInfo"`
	}
	_ = json.Unmarshal(m.Params, &p)
	return p.TargetInfo.Type == "iframe"
}

func (g *guard) attachedShouldHideLocked(info targetInfo, parentSession string) bool {
	if info.URL == "" && g.blockedChildren[info.TargetID] != "" {
		return true
	}
	if workerTypes[info.Type] && g.sessionRefusedLocked(parentSession) {
		return true
	}
	return g.targetProtectedLocked(info.TargetID) || info.URL != "" && g.targets[info.TargetID] != nil && g.targets[info.TargetID].originUnreadable && g.targets[info.TargetID].originProbe == nil
}

func (g *guard) attachedHoldParams(m *message, pSession string, waiting bool, info targetInfo) map[string]any {
	params := decodeParams(m.Params)
	if params != nil {
		return params
	}
	return map[string]any{"sessionId": pSession, "waitingForDebugger": waiting, "targetInfo": map[string]any{"targetId": info.TargetID, "type": info.Type, "url": info.URL, "openerId": info.OpenerID, "openerFrameId": info.OpenerFrameID, "parentFrameId": info.ParentFrameID, "parentId": info.ParentID}}
}

func (g *guard) attachedUnderHeldLocked(m *message, data []byte) browserVerdict {
	v := g.attachedEvent(m, data)
	v.forward = nil
	v.page = nil
	return v
}

func (g *guard) attachedHideOrHoldLocked(m *message, pSession string, waiting bool, info targetInfo, send [][]byte) (browserVerdict, bool) {
	return g.attachedHideOrHoldDecisionLocked(m, pSession, waiting, info, send, true)
}

func (g *guard) attachedHideOrHoldDecisionLocked(m *message, pSession string, waiting bool, info targetInfo, send [][]byte, allowHistory bool) (browserVerdict, bool) {
	if workerTypes[info.Type] && g.sessionRefusedLocked(m.SessionID) {
		if t := g.targets[info.TargetID]; t != nil && !g.verifiedOwnOrdinaryLocked(t) {
			t.protected = true
			g.invalidatePlacement()
		}
	}
	if g.attachedShouldHideLocked(info, m.SessionID) {
		if probe, ok := g.trySealedTabLocked(m, pSession, info, waiting); ok {
			return browserVerdict{send: append(send, probe)}, true
		}
		h := &heldSession{id: pSession, parent: m.SessionID, target: info.TargetID, typ: info.Type, waiting: waiting, at: time.Now()}
		send = append(send, g.hideLocked(h)...)
		var page [][]byte
		if info.Type == "page" {
			var part browserVerdict
			if !g.browserRootSessionLocked(m.SessionID) {
				part = g.detachAnnouncedTabSessionLocked(m.SessionID, true)
			} else {
				part = g.detachUnmatchedEmptyTabsAroundLocked(time.Now(), true, "immediate hide", info.TargetID)
			}
			send = append(send, part.send...)
			page = append(page, part.page...)
		}
		return browserVerdict{send: send, page: page}, true
	}
	if v, handled := g.holdFailedLoadAttachLocked(m, pSession, waiting, info, send); handled {
		return v, true
	}
	if allowHistory {
		if v, handled := g.historyHoldAttachLocked(m, pSession, waiting, info, send); handled {
			return v, true
		}
	}
	if t := g.targets[info.TargetID]; g.workerUnresolvedLocked(t) || g.inheritedOriginNeededLocked(t) || t != nil && t.originProbe != nil {
		return browserVerdict{send: append(send, g.holdLocked(m.SessionID, g.attachedHoldParams(m, pSession, waiting, info), info, waiting)...), hold: []string{pSession}}, true
	}
	return g.holdEmptyAttachLocked(m, pSession, waiting, info, send)
}

func (g *guard) holdEmptyAttachLocked(m *message, session string, waiting bool, info targetInfo, send [][]byte) (browserVerdict, bool) {
	t := g.targets[info.TargetID]
	pausedRead := waiting && inheritingPopup(t) && t.popupVerdict == popupUnknown
	if params := decodeParams(m.Params); (info.URL == "" || pausedRead) && (info.Type == "page" || info.Type == "iframe") && g.explicit[info.TargetID] == 0 && params != nil {
		if waiting || !inheritingPopup(t) || t.popupVerdict == popupUnknown {
			send = append(send, g.holdLocked(m.SessionID, params, info, waiting)...)
			_, ask := g.popupOriginLocked(t)
			send = append(send, ask...)
			if !waiting && popupSealed(t) && t.popupRead == nil {
				v := g.releaseLocked(t.id, nil)
				v.send = append(send, v.send...)
				return v, true
			}
			return browserVerdict{send: send, hold: []string{session}}, true
		}
	}
	return browserVerdict{}, false
}

func (g *guard) attachedEvent(m *message, data []byte) browserVerdict {
	var p struct {
		SessionID          string     `json:"sessionId"`
		TargetInfo         targetInfo `json:"targetInfo"`
		WaitingForDebugger bool       `json:"waitingForDebugger"`
	}
	_ = json.Unmarshal(m.Params, &p)
	if p.SessionID == "" || p.SessionID == g.relaySession {
		return browserVerdict{}
	}
	info := p.TargetInfo
	if t, ok := g.targets[info.TargetID]; ok && info.URL == "" && t.url != "" {
		info.URL = t.url
	}
	g.noteStreamOpenedLocked(info)
	g.attachParent = m.SessionID
	var send [][]byte
	if info.Type == "iframe" {
		send = append(send, g.noteIframeAttachParentLocked(info)...)
	}
	send = append(send, g.observeLocked(info)...)
	if info.Type == "browser" {
		g.attachParent = ""
		return g.browserAnnouncementLocked(m, p.SessionID, p.WaitingForDebugger, info, data, send)
	}
	if g.bindingLocked(p.SessionID, m.SessionID, info.TargetID, info.Type) == bindConflict {
		g.attachParent = ""
		g.logf("cdp: dropped an announcement whose session is bound to another target session=%s", p.SessionID)
		return browserVerdict{send: send}
	}
	resumed, workerSend := g.resumeDedicatedLocked(g.targets[info.TargetID], m, p.SessionID, p.WaitingForDebugger)
	send = append(send, workerSend...)
	if resumed != nil {
		data, p.WaitingForDebugger = resumed, false
	}
	send = append(send, g.rereadBlankLocked(g.targets[info.TargetID])...)
	send = append(send, g.probeInheritedFrameLocked(g.targets[info.TargetID])...)
	if s := g.sessions[p.SessionID]; attachAnnounceDropCut() && (g.docFailed[p.SessionID] || g.attachCut[p.SessionID] || (s != nil && s.refused)) {
		g.attachParent = ""
		return browserVerdict{send: send}
	}
	if v, handled := g.attachedHideOrHoldLocked(m, p.SessionID, p.WaitingForDebugger, info, send); handled {
		g.attachParent = ""
		return v
	}
	if v, handled := g.docConfirmAttachEventLocked(m, data, p.SessionID, p.WaitingForDebugger, info, send); handled {
		g.attachParent = ""
		return v
	}
	g.attachParent = ""
	g.noteWorkerShownLocked(info)
	g.sessions[p.SessionID] = &session{id: p.SessionID, target: info.TargetID, parent: m.SessionID, typ: info.Type, waiting: p.WaitingForDebugger, emptyAtAnnounce: info.Type == "tab" && info.URL == "", at: time.Now()}
	g.invalidatePlacement()
	if info.Type == "tab" {
		g.adoptHeldFlatPageLocked(p.SessionID, info.OpenerID)
	}
	send = append(send, g.touchLocked(info.TargetID, info.Type)...)
	if info.Type == "page" {
		send = append(send, g.scheduleDocConfirmObserveLocked(info.TargetID, g.docConfirmObservePathLocked(info.TargetID, info.Type))...)
	}
	if params := decodeParams(m.Params); params != nil {
		if obj, _ := params["targetInfo"].(map[string]any); g.redactInfoLocked(obj, info) {
			m.Params = encode(params)
			data = encode(m)
		}
	}
	if info.Type == "page" {
		data = bytes.Clone(data)
		g.sessions[p.SessionID].issueAnnouncement(data, false)
	}
	return browserVerdict{forward: data, send: send}
}

func (g *guard) workerEndedEvent(m *message, data []byte) browserVerdict {
	s, ok := g.sessions[m.SessionID]
	if !ok || s.typ != "shared_worker" {
		return browserVerdict{forward: data}
	}
	g.logf("cdp: detached a session on a shared worker that ended target=%s session=%s parent=%s", s.target, s.id, s.parent)
	var send [][]byte
	if s.waiting {
		send = append(send, g.resumeLocked(s.id, s.target))
	}
	msg, _ := g.newCallLocked(s.parent, "Target.detachFromTarget", map[string]any{"sessionId": s.id}, false)
	return browserVerdict{forward: data, send: append(send, msg)}
}

func (g *guard) attachAnsweredLocked(parent string, res map[string]any, t *target) {
	sid, _ := res["sessionId"].(string)
	if sid == "" || sid == g.relaySession || g.sessions[sid] != nil || g.held[sid] != nil || g.hidden[sid] || g.gone[sid] {
		return
	}
	g.sessions[sid] = &session{id: sid, target: t.id, parent: parent, typ: t.typ}
	g.invalidatePlacement()
	if t.typ == "browser" && g.browserGrantLocked(t.id, parent) {
		g.grantRootSessionLocked(sid)
	}
}

func (g *guard) detachedEvent(m *message, data []byte) browserVerdict {
	var p struct {
		SessionID string `json:"sessionId"`
	}
	_ = json.Unmarshal(m.Params, &p)
	issued := g.issuedSessionLocked(p.SessionID)
	if r := g.sealedTabs[p.SessionID]; r != nil && !r.live {
		g.forgetSessionLocked(p.SessionID)
		return browserVerdict{}
	}
	if p.SessionID != "" && p.SessionID == g.relaySession {
		g.lost = true
		return browserVerdict{lost: true, page: g.lostContextCallsLocked()}
	}
	if p.SessionID != "" && g.gone[p.SessionID] {
		return browserVerdict{}
	}
	settled := g.missingContextCallsLocked(p.SessionID)
	page, send := g.cascadeOrphansLocked(p.SessionID)
	page = append(append(settled, page...), g.takePendingMissingLocked(p.SessionID)...)
	g.navDetachedLocked(p.SessionID)
	if h, ok := g.held[p.SessionID]; ok {
		g.logf("cdp: Chrome detached a held auto-attached session target=%s session=%s parent=%s waiting=%t", h.target, h.id, h.parent, h.waiting)
		delete(g.held, p.SessionID)
		g.invalidatePlacement()
		g.refuseHeldWaitLocked(h.target)
		if h.historyParent != "" || h.historyUnresolved {
			g.answerHistoryHeldReplyLocked(h)
		}
		part := g.detachAnnouncedTabsForPageLocked(h, true, "destroy-while-held")
		g.forgetSessionLocked(p.SessionID)
		return browserVerdict{send: append(send, part.send...), page: append(append(append(page, part.page...), g.takeAnsweredHeldLocked()...), g.takePendingPageLocked()...)}
	}
	if g.hidden[p.SessionID] {
		delete(g.hidden, p.SessionID)
		g.invalidatePlacement()
		delete(g.hiddenOwner, p.SessionID)
		g.invalidatePlacement()
		g.forgetSessionLocked(p.SessionID)
		return browserVerdict{send: send, page: append(page, g.takePendingPageLocked()...)}
	}
	g.forgetSessionLocked(p.SessionID)
	if issued {
		page = append(page, data)
	}
	return browserVerdict{send: send, page: append(page, g.takePendingPageLocked()...)}
}

func (g *guard) innerMessageEvent(m *message, data []byte) browserVerdict {
	var p struct {
		SessionID string `json:"sessionId"`
	}
	_ = json.Unmarshal(m.Params, &p)
	if g.sessionRefusedLocked(p.SessionID) || !g.issuedSessionLocked(p.SessionID) {
		return browserVerdict{}
	}
	return browserVerdict{forward: data}
}

func (g *guard) frameStartedNavigatingEvent(m *message, data []byte) browserVerdict {
	var p struct {
		FrameID string `json:"frameId"`
		URL     string `json:"url"`
	}
	_ = json.Unmarshal(m.Params, &p)
	t := g.sessionTargetLocked(m.SessionID)
	if t != nil && p.FrameID == t.id && g.errorProofOfLocked(t.id) != errorProofNone {
		if chromeErrorDocument(t.url) || chromeErrorDocument(p.URL) || p.URL == "" {
			g.resetFailedLoadProofLocked(t.id)
		}
	}
	if nt, ok := g.navSessions[m.SessionID]; ok {
		return browserVerdict{forward: data, send: g.navEventLocked(nt, m)}
	}
	return browserVerdict{forward: data}
}

func (g *guard) frameNavigatedEvent(m *message, data []byte) browserVerdict {
	var p struct {
		Type  string `json:"type"`
		Frame struct {
			LoaderID       string `json:"loaderId"`
			ID             string `json:"id"`
			ParentID       string `json:"parentId"`
			SecurityOrigin string `json:"securityOrigin"`
			URL            string `json:"url"`
			UnreachableURL string `json:"unreachableUrl"`
		} `json:"frame"`
	}
	_ = json.Unmarshal(m.Params, &p)
	var cut [][]byte
	if page := g.worldTargetLocked(m.SessionID); page != "" && p.Frame.ID != "" && p.Frame.ParentID != "" {
		raw := p.Frame.URL
		if g.extensionFrameURLLocked(p.Frame.UnreachableURL) {
			raw = p.Frame.UnreachableURL
		}
		if g.extensionFrameURLLocked(raw) {
			g.noteExtensionFrameURLLocked(page, p.Frame.ID, raw)
			cut = append(cut, g.cutCastsLocked(page)...)
		} else {
			g.forgetExtensionFrameURLLocked(page, p.Frame.ID)
		}
	}
	t := g.sessionTargetLocked(m.SessionID)
	settle := g.takeContextSettlePageLocked()
	settleSend := g.takeContextSettleSendLocked()
	if t == nil || (p.Frame.ParentID != "" && t.typ != "iframe") || p.Frame.ID != t.id {
		return browserVerdict{forward: data, send: append(cut, settleSend...), page: settle}
	}
	send := append(cut, settleSend...)
	send = append(send, g.failedLoadFrameNavigatedLocked(t, m, p.Type, p.Frame.URL, p.Frame.UnreachableURL)...)
	if s := g.sessions[m.SessionID]; s != nil && s.eventLoader != p.Frame.LoaderID {
		s.eventUnique = ""
		s.eventLoader = p.Frame.LoaderID
	}
	return browserVerdict{forward: data, send: send, page: settle}
}

func (g *guard) failedLoadFrameNavigatedLocked(t *target, m *message, navType, frameURL, unreachable string) [][]byte {
	if t == nil {
		return nil
	}
	if chromeErrorDocument(frameURL) || unreachable != "" || navType == "BackForwardCacheRestore" || strings.HasPrefix(frameURL, "chrome-error:") {
		if g.errorProofOfLocked(t.id) != errorProofNone {
			g.resetFailedLoadProofLocked(t.id)
		}
	}
	nt := g.navTargets[t.id]
	if nt == nil {
		return nil
	}
	if (nt.confirm != nil && nt.confirm.done && nt.confirm.failed) || navType == "BackForwardCacheRestore" || unreachable != "" || strings.HasPrefix(frameURL, "chrome-error:") || protect.Inheriting(frameURL) || protect.Unparseable(frameURL) {
		g.beginConfirmLocked(nt)
	}
	return g.navEventLocked(nt, m)
}

func (g *guard) contextCreatedEvent(m *message, data []byte) (verdict browserVerdict) {
	var p struct {
		Context execContext `json:"context"`
	}
	_ = json.Unmarshal(m.Params, &p)
	var decided [][]byte
	if p.Context.AuxData.IsDefault {
		decided = g.observeFrameDefaultLocked(g.worldTargetLocked(m.SessionID), p.Context)
		g.queueContextSettleLocked()
	}
	t := g.sessionTargetLocked(m.SessionID)
	settle := g.takeContextSettlePageLocked()
	settleSend := g.takeContextSettleSendLocked()
	defer func() {
		if t != nil {
			g.trackSoftLatchPageLocked(t.id)
		}
	}()
	switch {
	case t == nil:
		verdict = browserVerdict{forward: data, send: append(decided, settleSend...), page: settle}
		return
	case defaultContextProtected(g.o, p.Context, t):
		g.bindOwnFrameLocked(t.id, t.id, !g.o.ExtensionFrame(p.Context.Origin))
		verdict = browserVerdict{send: append(append(decided, g.markContextLocked(t)...), settleSend...), page: settle}
		return
	case g.frameUnderProtectedLocked(p.Context.AuxData.FrameID):
		g.hideContextLocked(t.id, m.SessionID, p.Context)
		verdict = browserVerdict{send: append(append(decided, g.cutCastsLocked(t.id)...), settleSend...), page: settle}
		return
	case g.worldContextLocked(t.id, m.SessionID, p.Context):
		verdict = browserVerdict{send: append(append(decided, g.cutCastsLocked(t.id)...), settleSend...), page: settle}
		return
	}
	g.noteConsoleContextLocked(m.SessionID, p.Context)
	verdict = browserVerdict{forward: data, send: append(decided, settleSend...), page: settle}
	return
}

func (g *guard) eventProtected(v any, depth int) bool {
	if depth > maxScanDepth {
		return false
	}
	switch t := v.(type) {
	case map[string]any:
		for k, val := range t {
			s, isString := val.(string)
			switch {
			case isString && (urlKeys[k] || k == "scriptURL") && g.o.URL(s):
				return true
			case isString && k == "storageKey" && g.o.StorageKey(s):
				return true
			case !isString && g.eventProtected(val, depth+1):
				return true
			}
		}
	case []any:
		for _, val := range t {
			if g.eventProtected(val, depth+1) {
				return true
			}
		}
	}
	return false
}

func (g *guard) swRegistrationsEvent(m *message, data []byte) browserVerdict {
	return g.withParams(m, data, func(p map[string]any) (bool, bool, [][]byte) {
		return true, g.filterWorkers(p, "registrations", "scopeURL", "registrationId"), nil
	})
}

func (g *guard) swVersionsEvent(m *message, data []byte) browserVerdict {
	return g.withParams(m, data, func(p map[string]any) (bool, bool, [][]byte) {
		return true, g.filterWorkers(p, "versions", "scriptURL", "versionId"), nil
	})
}

func (g *guard) swErrorEvent(m *message, data []byte) browserVerdict {
	return g.withParams(m, data, func(p map[string]any) (bool, bool, [][]byte) {
		e, _ := p["errorMessage"].(map[string]any)
		reg, _ := e["registrationId"].(string)
		return !g.swProtected[reg] && !g.eventProtected(e, 0), false, nil
	})
}

func (g *guard) filterWorkers(p map[string]any, field, urlKey, idKey string) bool {
	list, _ := p[field].([]any)
	kept := make([]any, 0, len(list))
	for _, item := range list {
		w, _ := item.(map[string]any)
		u, _ := w[urlKey].(string)
		id, _ := w[idKey].(string)
		reg, _ := w["registrationId"].(string)
		if g.o.Loaded(u) || g.swProtected[reg] {
			if len(g.swProtected) < maxMarked {
				g.swProtected[id] = true
			}
			continue
		}
		kept = append(kept, item)
	}
	if len(kept) == len(list) {
		return false
	}
	p[field] = kept
	return true
}
