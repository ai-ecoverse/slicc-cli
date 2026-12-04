package cdp

import (
	"encoding/json"

	"github.com/ai-ecoverse/slicc-cli/internal/protect"
)

var framePaintMethods = map[string]bool{
	"Page.printToPDF":                 true,
	"Page.captureScreenshot":          true,
	"Page.startScreencast":            true,
	"HeadlessExperimental.beginFrame": true,
	"Cast.startTabMirroring":          true,
	"LayerTree.makeSnapshot":          true,
	"LayerTree.loadSnapshot":          true,
	"LayerTree.replaySnapshot":        true,
	"LayerTree.profileSnapshot":       true,
	"LayerTree.snapshotCommandLog":    true,
}

const refusedSealedChild = "a child frame on this page is sealed or still being read because its own origin isn't verified yet, so the guard doesn't capture the page's pixels while it is present"

func (g *guard) framesProtectedLocked(target string) bool {
	return g.frameLockLocked(target, false)
}

func (g *guard) paintLockedLocked(target string) bool {
	return g.framesProtectedLocked(target) || g.sealedChildPresentLocked(target)
}

func targetContentLocked(t *target, tree, own bool) bool {
	return t != nil && !t.gone && (t.childDocDOMBlocked || own && !tree && iframeOriginRestricted(t))
}

func (g *guard) frameLockLocked(target string, tree bool) bool {
	return g.frameLockFromLocked(target, tree, true)
}

func (g *guard) childLocksPageLocked(t *target) bool {
	return t.protected || g.targetLoadedLocked(t) || g.frameLockFromLocked(t.id, false, false)
}

func (g *guard) frameLockFromLocked(target string, tree, own bool) bool {
	if g.leaseFrameReads {
		tree = false
		if g.hasBlockedChildLocked(target) {
			return true
		}
	}
	if targetContentLocked(g.targets[target], tree, own) {
		return true
	}
	for frame := range g.frames[target] {
		if raw := g.childFrames[frame]; g.targets[frame] == nil && g.o.Loaded(raw) && !g.o.ExtensionFrame(raw) && (!tree || !g.failedFrameURLs[frame]) {
			return true
		}
	}
	if g.localFrameProtectsPageLocked(target) || g.iframeProtectedLocked(target) {
		return true
	}
	if g.unknownNonDefaultWorldProtectsLocked(target) {
		return true
	}
	w := g.worlds[target]
	if w == nil {
		return false
	}
	if w.full {
		return true
	}
	for _, context := range w.contexts {
		if tree && context.defaultWorld && !context.markLatch && g.failedFrameURLs[context.protectedFrame] && !g.stickyFrameLocked(context.protectedFrame) {
			continue
		}
		if context.protectedFrame != "" && !g.extensionFrameIDLocked(context.protectedFrame) {
			return true
		}
	}
	return false
}

func (g *guard) hasBlockedChildLocked(target string) bool {
	for _, owner := range g.blockedChildren {
		if owner == target {
			return true
		}
	}
	return false
}

var frameContentEventMethods = map[string]bool{
	"DOM.setChildNodes":          true,
	"DOM.characterDataModified":  true,
	"DOM.childNodeInserted":      true,
	"DOM.documentUpdated":        true,
	"Accessibility.nodesUpdated": true,
	"Accessibility.loadComplete": true,
}

var frameContentChildDocMarkMethods = map[string]bool{
	"DOM.childNodeRemoved":        true,
	"DOM.childNodeCountUpdated":   true,
	"DOM.attributeModified":       true,
	"DOM.attributeRemoved":        true,
	"DOM.pseudoElementAdded":      true,
	"DOM.pseudoElementRemoved":    true,
	"DOM.shadowRootPushed":        true,
	"DOM.shadowRootPopped":        true,
	"DOM.distributedNodesUpdated": true,
	"DOM.inlineStyleInvalidated":  true,
}

func (g *guard) frameContentEventsBlockedLocked(session string) bool {
	target := g.worldTargetLocked(session)
	if target == "" {
		return false
	}
	if nt := g.navTargets[target]; nt != nil && g.historyLockActive(nt) && !g.blockedRecoveryEventsLocked(g.targets[target], nt) {
		return true
	}
	if g.framesProtectedLocked(target) {
		return true
	}
	t := g.targets[target]
	if t == nil || t.gone {
		return g.frameUnderProtectedLocked(target)
	}
	if g.extensionFrameTargetLocked(t) {
		return false
	}
	if t.protected || g.targetLoadedLocked(t) || g.frameUnderProtectedLocked(target) {
		return true
	}
	return false
}

func (g *guard) childDocMarkBlocksEventsLocked(session string) bool {
	target := g.worldTargetLocked(session)
	if target == "" {
		return false
	}
	page := g.targets[target]
	if page != nil && !page.gone && page.childDocDOMBlocked {
		return true
	}
	if w := g.worlds[target]; w != nil {
		for _, context := range w.contexts {
			if context != nil && context.protectedFrame != "" && !g.extensionFrameIDLocked(context.protectedFrame) {
				return true
			}
		}
	}
	if page == nil || page.gone || page.typ != "page" {
		return false
	}
	for _, t := range g.targets {
		if t == nil || t.gone || t.typ != "iframe" || t.ctx != page.ctx || !t.protected || g.extensionFrameTargetLocked(t) {
			continue
		}
		parent := g.iframePageLocked(t)
		if parent == nil && t.framePage != nil && !t.framePage.gone {
			parent = t.framePage
		}
		if parent == nil || parent == page {
			return true
		}
	}
	return false
}

func (g *guard) frameContentEventDropped(m *message) bool {
	if m == nil {
		return false
	}
	if frameContentEventMethods[m.Method] {
		return g.frameContentEventsBlockedLocked(m.SessionID) && !g.confirmedRecoveryEventLocked(m.SessionID, m.Method)
	}
	if frameContentChildDocMarkMethods[m.Method] {
		return g.childDocMarkBlocksEventsLocked(m.SessionID)
	}
	return false
}

func (g *guard) noteDomainEnableLocked(c *command) {
	if c == nil || c.session == "" {
		return
	}
	switch c.method {
	case "DOM.enable":
		g.domEnabled[c.session] = true
	case "DOM.disable":
		delete(g.domEnabled, c.session)
	case "Accessibility.enable":
		g.axEnabled[c.session] = true
	case "Accessibility.disable":
		delete(g.axEnabled, c.session)
	}
}

func (g *guard) frameContentRebuildEventsLocked(target string) [][]byte {
	if target == "" {
		return nil
	}
	var page [][]byte
	for sid, s := range g.sessions {
		if s == nil || s.target != target {
			continue
		}
		if g.domEnabled[sid] {
			page = append(page, encode(map[string]any{"method": "DOM.documentUpdated", "sessionId": sid, "params": map[string]any{}}))
		}
		if g.axEnabled[sid] {
			page = append(page, encode(map[string]any{"method": "Accessibility.loadComplete", "sessionId": sid, "params": map[string]any{"root": map[string]any{"nodeId": "0"}}}))
		}
	}
	return page
}

func (g *guard) trackSoftLatchPageLocked(target string) {
	if target == "" {
		return
	}
	soft := g.unknownNonDefaultWorldProtectsLocked(target)
	was := g.softLatched[target]
	if soft {
		g.softLatched[target] = true
		return
	}
	if !was {
		return
	}
	delete(g.softLatched, target)
	if g.framesProtectedLocked(target) {
		return
	}
	g.contextSettlePage = append(g.contextSettlePage, g.frameContentRebuildEventsLocked(target)...)
}

func (g *guard) noteCastLocked(c *command) {
	switch c.method {
	case "Page.startScreencast":
		g.casting[c.session] = true
		delete(g.castCut, c.session)
	case "Page.stopScreencast":
		delete(g.casting, c.session)
	}
}

func (g *guard) cutCastsLocked(target string) [][]byte {
	if len(g.casting) == 0 || (!g.framesProtectedLocked(target) && !g.extensionFramesPresentLocked(target)) {
		return nil
	}
	var send [][]byte
	for id := range g.casting {
		if g.worldTargetLocked(id) != target {
			continue
		}
		delete(g.casting, id)
		g.castCut[id] = true
		g.logf("cdp: stopped a screencast on a target that now holds a protected or extension frame")
		msg, _ := g.newCallLocked(id, "Page.stopScreencast", nil, false)
		send = append(send, msg)
	}
	return send
}

func (g *guard) forgetCastLocked(id string) {
	delete(g.casting, id)
	delete(g.castCut, id)
}

func (g *guard) screencastFrameEvent(m *message, data []byte) browserVerdict {
	target := g.worldTargetLocked(m.SessionID)
	if g.castCut[m.SessionID] || g.paintLockedLocked(target) || g.extensionFramesPresentLocked(target) {
		var p struct{ SessionID *int }
		if g.casting[m.SessionID] && json.Unmarshal(m.Params, &p) == nil && p.SessionID != nil {
			raw, _ := g.newCallLocked(m.SessionID, "Page.screencastFrameAck", map[string]any{"sessionId": *p.SessionID}, false)
			return browserVerdict{send: [][]byte{raw}}
		}
		return browserVerdict{}
	}
	return browserVerdict{forward: data}
}

func (g *guard) answerPaintGateLocked(k callKey, m *message, method, target string, paint, stream bool, v browserVerdict) (browserVerdict, bool) {
	if method == "" {
		return v, false
	}
	if paint && (g.paintOverlap[k] || g.paintLockedLocked(target)) {
		g.logf("cdp: dropped a rendering that finished after a protected frame appeared")
		v.forward = refusal(*m.ID, m.SessionID, refusedTarget)
		if stream {
			v.send = append(v.send, g.dropProtectedPrintLocked(m)...)
		}
		g.dropDocIdentityCallLocked(k)
		return v, true
	}
	if !g.extensionFramesPresentLocked(target) {
		delete(g.extensionCaptureDirty, k)
		return v, false
	}
	if g.extensionPresentPaintMethod(method) || protect.ExtensionPresentMethod(method) {
		g.logf("cdp: dropped a rendering that finished while an extension frame was present")
		v.forward = refusal(*m.ID, m.SessionID, protect.PresentReason())
		g.dropDocIdentityCallLocked(k)
		return v, true
	}
	if protect.ExtensionShownMethod(method) {
		if g.extensionCaptureDirty[k] {
			delete(g.extensionCaptureDirty, k)
			g.logf("cdp: dropped a rendering that sampled an extension frame as shown during capture")
			v.forward = refusal(*m.ID, m.SessionID, protect.ShownReason())
			g.dropDocIdentityCallLocked(k)
			return v, true
		}
		return v, false
	}
	if framePaintMethods[method] || stream && protect.ExtensionPresentMethod(method) {
		g.logf("cdp: dropped a rendering that finished while an extension frame was present")
		v.forward = refusal(*m.ID, m.SessionID, protect.PresentReason())
		g.dropDocIdentityCallLocked(k)
		return v, true
	}
	return v, false
}

func (g *guard) dropProtectedPrintLocked(m *message) [][]byte {
	var res struct {
		Stream string `json:"stream"`
	}
	if json.Unmarshal(m.Result, &res) != nil || res.Stream == "" {
		return nil
	}
	delete(g.streams, res.Stream)
	return g.closeStreamLocked(bodyCall{stream: true}, m)
}

func (g *guard) answerIdentityOrExtensionLocked(k callKey, m *message, method, target string, v browserVerdict) browserVerdict {
	if v.forward == nil {
		g.dropDocIdentityCallLocked(k)
		return v
	}
	if send, page, held := g.holdDocIdentityReplyLocked(k, m, v.forward); held {
		if h := g.docIdentityHolds[k]; h != nil {
			h.method = method
		}
		if method != "" && protect.ExtensionShownMethod(method) && g.extensionFramesPresentLocked(target) {
			if h := g.docIdentityHolds[k]; h != nil {
				h.extensionAfter = true
				h.extensionFrames = g.extensionFrameIDsLocked(target)
				armed := g.armExtensionPaintLocked(m, v.forward, target, h.extensionFrames, true)
				v.extensionPaints = append(v.extensionPaints, armed.extensionPaints...)
				if armed.forward != nil {
					g.dropDeferredExtensionPaintLocked(k)
					g.dropDocIdentityHoldLocked(k)
					v.forward = nil
					v.send = append(v.send, send...)
					v.page = append(v.page, page...)
					v.page = append(v.page, armed.forward)
					return v
				}
			}
		}
		v.forward = nil
		v.send = append(v.send, send...)
		v.page = append(v.page, page...)
		return v
	}
	if method != "" && protect.ExtensionShownMethod(method) && g.extensionFramesPresentLocked(target) {
		g.dropDocIdentityCallLocked(k)
		return g.holdExtensionPaintLocked(m, v.forward, target, g.extensionFrameIDsLocked(target))
	}
	g.dropDocIdentityCallLocked(k)
	return v
}

func (g *guard) answerLocked(m *message, data []byte) browserVerdict {
	k := callKey{m.SessionID, *m.ID}
	defer delete(g.paintOverlap, k)
	kind := g.pending[k]
	method := g.frameReplyMethods[k]
	paint := kind == kindPaint || framePaintMethods[method]
	stream := kind == kindStreams
	if kind == kindPaint {
		g.pending[k] = kindPlain
	}
	v := g.responseLocked(m, data)
	delete(g.frameReplyMethods, k)
	if v.forward == nil || m.Error != nil {
		g.dropDocIdentityCallLocked(k)
		return v
	}
	target := g.worldTargetLocked(m.SessionID)
	if frameLockedDOMMethod(method) && g.framesProtectedLocked(target) {
		g.dropDocIdentityCallLocked(k)
		v.forward = refusal(*m.ID, m.SessionID, refusedTarget)
		return v
	}
	gated, done := g.answerPaintGateLocked(k, m, method, target, paint, stream, v)
	if done {
		return gated
	}
	return g.answerIdentityOrExtensionLocked(k, m, method, target, gated)
}
