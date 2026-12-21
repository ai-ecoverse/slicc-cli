package cdp

import "encoding/json"

func (g *guard) frameOwnerLocked(frame, context string) *target {
	if frame == "" {
		return nil
	}
	if t := g.targets[frame]; t != nil && !t.gone && t.ctx == context && (t.typ == "page" || t.typ == "iframe") {
		return t
	}
	var owner *target
	for _, t := range g.targets {
		if t.gone || t.ctx != context || (t.typ != "page" && t.typ != "iframe") {
			continue
		}
		known := g.frames[t.id][frame]
		if s := g.shown[t.id]; s != nil {
			for _, c := range s.contexts {
				known = known || c.frame == frame
			}
		}
		if w := g.worlds[t.id]; w != nil {
			for _, c := range w.contexts {
				known = known || c.frame == frame
			}
		}
		if known {
			if owner != nil && owner != t {
				return nil
			}
			owner = t
		}
	}
	return owner
}

func (g *guard) iframePageLocked(t *target) *target {
	seen := map[string]bool{t.id: true}
	for t.typ == "iframe" {
		t = g.frameOwnerLocked(t.parentFrame, t.ctx)
		if t == nil || seen[t.id] {
			return nil
		}
		seen[t.id] = true
	}
	return t
}

func (g *guard) iframeProtectedLocked(id string) bool {
	page := g.targets[id]
	if page == nil || page.gone || page.typ != "page" {
		return false
	}
	for _, t := range g.targets {
		if t.gone || t.typ != "iframe" || t.ctx != page.ctx || !g.childLocksPageLocked(t) {
			continue
		}
		if g.childOnPageLocked(t, page) {
			return true
		}
	}
	return false
}

func (g *guard) childOnPageLocked(t, page *target) bool {
	if t.frameRemoved || g.extensionFrameTargetLocked(t) {
		return false
	}
	g.bindIframeDocumentLocked(t)
	if g.iframeDocumentInactiveLocked(t) {
		return false
	}
	parent := g.iframePageLocked(t)
	if parent == nil && t.framePage != nil && !t.framePage.gone {
		parent = t.framePage
	}
	return parent == nil || parent == page
}

func (g *guard) sealedChildPresentLocked(id string) bool {
	target := g.targets[id]
	if target == nil || target.gone {
		return false
	}
	page := target
	switch target.typ {
	case "iframe":
		page = g.iframePageLocked(target)
	case "tab":
		page = g.pageUnderTabLocked(target)
	case "page":
	default:
		return false
	}
	for _, t := range g.targets {
		if t.gone || t.typ != "iframe" || target.ctx != "" && t.ctx != target.ctx || t.protected || !iframeOriginRestricted(t) {
			continue
		}
		if page == nil || g.childOnPageLocked(t, page) {
			return true
		}
	}
	return false
}

func (g *guard) rememberFrameLocked(owner, frame string) {
	if w, ok := g.ownFrames[frame]; ok && w.owner == nil && owner != frame {
		g.bindOwnFrameLocked(owner, frame, false)
	}
	if g.frames[owner] == nil {
		g.frames[owner] = map[string]bool{}
	}
	if len(g.frames[owner]) < g.maxWorlds {
		g.frames[owner][frame] = true
	}
}

func (g *guard) noteObservedFrameLocked(m *message, owner string, f confirmFrame) [][]byte {
	if f.ID == "" {
		return nil
	}
	if f.ID == owner {
		t := g.targets[owner]
		iframe := t != nil && t.typ == "iframe"
		clientCommit := g.navSessions[m.SessionID] == nil && m.Method == "Page.frameNavigated"
		if !iframe && !clientCommit {
			return nil
		}
	}
	return g.observeOwnFrameLocked(owner, f.ID, f.URL, f.SecurityOrigin, f.UnreachableURL)
}

func (g *guard) replaceIframeDocumentLocked(m *message, t *target, f confirmFrame) {
	replaced := m.Method == "Page.documentOpened" || f.LoaderID == "" || t.document != f.LoaderID || t.committedFrameURL != f.URL
	if t.typ == "iframe" {
		t.frameRemoved = false
		g.invalidatePlacement()
		t.committedFrameURL = f.URL
	}
	if t.typ != "iframe" || !replaced {
		return
	}
	needs := g.sensitiveInheritedIframeLocked(t) || iframeOriginRestricted(t)
	if !needs && t.originWitness == nil {
		return
	}
	t.document = f.LoaderID
	g.invalidatePlacement()
	t.documentRevision++
	g.invalidatePlacement()
	g.finishIframeOriginLocked(t, false)
	t.originUnreadable = needs
	g.invalidatePlacement()
}

func (g *guard) documentFrameEventLocked(m *message, owner string, f confirmFrame) [][]byte {
	t := g.targets[owner]
	var kind struct{ Type string }
	_ = json.Unmarshal(m.Params, &kind)
	g.consoleDocumentEventLocked(t, m, f, kind.Type)
	g.commitInlineDocumentLocked(t, m, f, kind.Type)
	if t == nil || t.gone || f.ID != owner || f.ParentID != "" && t.typ != "iframe" {
		g.noteBindingChildLocked(t, m, f)
		return g.noteObservedFrameLocked(m, owner, f)
	}
	var send [][]byte
	t.noteBindingCommit(m, f)
	g.replaceIframeDocumentLocked(m, t, f)
	send = append(send, g.noteObservedFrameLocked(m, owner, f)...)
	if sealReplacement(m) && g.noteOpenedReportLocked(t, m.SessionID) {
		t.sealGen++
	}
	g.observeSealedLocked(t, g.navTargets[t.id], f)
	t.noteSealEpoch(m.Method, f, g.navSessions[m.SessionID] != nil)
	if m.Method == "Page.documentOpened" {
		t.eventConfirm = nil
		g.invalidatePopupReadLocked(t)
		g.replacedRootLocked(t, f)
	} else if t.typ == "page" {
		g.commitRootDocumentLocked(t, f.LoaderID)
	}
	delete(g.frames, owner)
	g.invalidatePlacement()
	t.ordinaryDocument, t.opaqueDocument, t.attachedRoot = documentStamp{}, documentStamp{}, attachedRoot{}
	send = append(send, g.probeInheritedFrameLocked(t)...)
	if t.typ != "iframe" && g.mainFrameLoaded(f.URL, f.SecurityOrigin) {
		if nt := g.navTargets[t.id]; nt != nil {
			nt.blockedHistoryURL = ""
			nt.blockedSealed = false
		}
		return append(send, g.markExecutingFrameLocked(t)...)
	}
	if t.executingProtected && f.LoaderID != "" && !chromeErrorDocument(f.URL) && g.ordinaryOwnOrigin(f.SecurityOrigin) {
		t.executingProtected = false
		t.protected = g.decide(t, false)
		g.invalidatePlacement()
	}
	if m.Method == "Page.documentOpened" {
		if nt := g.navTargets[t.id]; nt != nil && !nt.failed {
			g.recordCommittedOriginLocked(nt, m)
		}
	}
	return send
}

func (g *guard) replacedRootLocked(t *target, f confirmFrame) {
	g.rootDocumentLocked(t, f.LoaderID)
	t.childDocDOMBlocked = false
	delete(g.childDocMeasureLogged, t.id)
	g.clearChildDocWorldLatchesLocked(t.id)
	g.bumpDocIdentityTaintLocked(t.id)
	if s := g.shown[t.id]; s != nil {
		for id := range s.contexts {
			g.unshowLocked(t.id, id)
		}
	}
	nt := g.navTargets[t.id]
	if nt == nil {
		return
	}
	nt.revision++
	g.invalidatePlacement()
	nt.commits++
	nt.documentURL, nt.loaderID, nt.securityOrigin = f.URL, f.LoaderID, f.SecurityOrigin
	g.invalidatePlacement()
	forgetDefaultOrigin(nt)
	if !chromeErrorDocument(f.URL) || f.UnreachableURL != "" {
		nt.errorURL = f.UnreachableURL
		g.invalidatePlacement()
	}
	g.noteErrorPageSnapshotLocked(nt, f.URL, f.SecurityOrigin, f.UnreachableURL)
}

func (g *guard) frameObservationOwnerLocked(session string) string {
	if nt := g.navSessions[session]; nt != nil {
		if nt == g.navTargets[nt.target] && nt.session == session && !nt.failed {
			return nt.target
		}
		return ""
	}
	if t := g.sessionTargetLocked(session); iframeOriginRestricted(t) && !g.gone[session] {
		return t.id
	}
	if g.gone[session] || g.sessionRefusedLocked(session) {
		return ""
	}
	return g.worldTargetLocked(session)
}

func (g *guard) removeIframeDocumentLocked(t *target) {
	if t != nil && (iframeOriginRestricted(t) || t.originWitness != nil) {
		t.frameRemoved = true
		g.invalidatePlacement()
		g.sealIframeOriginLocked(t)
		g.flushIframeDiscoveryLocked(t)
	}
}

func (g *guard) frameEventLocked(m *message) [][]byte {
	g.consoleFrameStartLocked(m)
	g.historyWindowEventLocked(m)
	if m.Method != "Page.frameAttached" && m.Method != "Page.frameDetached" && m.Method != "Page.frameNavigated" && m.Method != "Page.documentOpened" {
		return nil
	}
	id := g.frameObservationOwnerLocked(m.SessionID)
	t := g.targets[id]
	if t == nil {
		return nil
	}
	var p struct {
		FrameID       string       `json:"frameId"`
		ParentFrameID string       `json:"parentFrameId"`
		Reason        string       `json:"reason"`
		Frame         confirmFrame `json:"frame"`
	}
	if json.Unmarshal(m.Params, &p) != nil {
		return nil
	}
	t.noteConsoleRevision(p.FrameID, p.Frame.ID)
	var send [][]byte
	switch m.Method {
	case "Page.documentOpened":
		send = g.documentFrameEventLocked(m, id, p.Frame)
		if g.leaseFrameReads && p.Frame.ID != "" && !chromeErrorDocument(p.Frame.URL) {
			g.clearBlockedChildrenLocked(p.Frame.ID)
		}
	case "Page.frameAttached":
		if p.FrameID == "" {
			return nil
		}
		g.recordConsoleFrameLocked(t, confirmFrame{ID: p.FrameID, ParentID: p.ParentFrameID, URL: "about:blank"}, g.navSessions[m.SessionID] != nil, false, true)
		g.rememberFrameLocked(id, p.FrameID)
		parent := p.ParentFrameID
		if parent == "" {
			parent = id
		}
		part := g.noteFrameParentLocked(p.FrameID, parent)
		send = append(send, part...)
		if t := g.targets[p.FrameID]; t != nil {
			t.frameOwner = nil
			t.frameRemoved = false
			g.invalidatePlacement()
			t.frameDocument = ""
		}
	case "Page.frameDetached":
		delete(t.inlineDocs, p.FrameID)
		delete(t.console.frames, p.FrameID)
		delete(g.frames[id], p.FrameID)
		g.invalidatePlacement()
		g.forgetExtensionFrameURLLocked(id, p.FrameID)
		if p.Reason == "remove" {
			g.noteFrameRemovalLocked(p.FrameID)
			g.removeIframeDocumentLocked(g.targets[p.FrameID])
			delete(g.ownFrames, p.FrameID)
			g.frameEdit()
			g.forgetChildFrameLocked(p.FrameID)
			g.forgetFrameParentLocked(p.FrameID)
			g.clearBlockedChildrenLocked(p.FrameID)
		}
	case "Page.frameNavigated":
		send = g.documentFrameEventLocked(m, id, p.Frame)
		if !g.leaseFrameReads || !chromeErrorDocument(p.Frame.URL) {
			g.clearBlockedChildrenLocked(p.Frame.ID)
		}
		if p.Frame.ID != "" && p.Frame.ID != id && p.Frame.ParentID != "" {
			g.rememberFrameLocked(id, p.Frame.ID)
		}
		if p.Frame.ParentID != "" {
			part := g.noteFrameParentLocked(p.Frame.ID, p.Frame.ParentID)
			send = append(send, part...)
		}
	}
	g.queueContextSettleLocked()
	return send
}

func (g *guard) cutFrameCastsLocked() [][]byte {
	var send [][]byte
	for session := range g.casting {
		send = append(send, g.cutCastsLocked(g.worldTargetLocked(session))...)
	}
	return send
}
