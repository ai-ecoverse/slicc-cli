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
		if t.gone || t.typ != "iframe" || t.ctx != page.ctx || (!t.protected && !g.targetLoadedLocked(t) && !g.framesProtectedLocked(t.id)) {
			continue
		}
		if g.extensionFrameTargetLocked(t) {
			continue
		}
		g.bindIframeDocumentLocked(t)
		if g.iframeDocumentInactiveLocked(t) {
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

func (g *guard) rememberFrameLocked(owner, frame string) {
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
	return g.noteChildFrameLocked(f.ID, g.frameEvidenceURL(f.URL, f.SecurityOrigin, f.UnreachableURL))
}

func (g *guard) frameEventLocked(m *message) [][]byte {
	if m.Method != "Page.frameAttached" && m.Method != "Page.frameDetached" && m.Method != "Page.frameNavigated" && m.Method != "Page.documentOpened" {
		return nil
	}
	id := g.worldTargetLocked(m.SessionID)
	if nt := g.navSessions[m.SessionID]; nt != nil {
		id = nt.target
	}
	if id == "" {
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
	var send [][]byte
	switch m.Method {
	case "Page.documentOpened":
		send = g.noteObservedFrameLocked(m, id, p.Frame)
	case "Page.frameAttached":
		if p.FrameID == "" {
			return nil
		}
		g.rememberFrameLocked(id, p.FrameID)
		parent := p.ParentFrameID
		if parent == "" {
			parent = id
		}
		part := g.noteFrameParentLocked(p.FrameID, parent)
		send = append(send, part...)
		if t := g.targets[p.FrameID]; t != nil {
			t.frameOwner = nil
			t.frameDocument = ""
		}
	case "Page.frameDetached":
		delete(g.frames[id], p.FrameID)
		g.forgetExtensionFrameURLLocked(id, p.FrameID)
		if p.Reason == "remove" {
			g.forgetChildFrameLocked(p.FrameID)
			g.forgetFrameParentLocked(p.FrameID)
			g.clearBlockedChildrenLocked(p.FrameID)
		}
	case "Page.frameNavigated":
		send = g.noteObservedFrameLocked(m, id, p.Frame)
		g.clearBlockedChildrenLocked(p.Frame.ID)
		if p.Frame.ID != "" && p.Frame.ID != id && p.Frame.ParentID != "" {
			g.rememberFrameLocked(id, p.Frame.ID)
		}
		if p.Frame.ParentID != "" {
			part := g.noteFrameParentLocked(p.Frame.ID, p.Frame.ParentID)
			send = append(send, part...)
		}
		if p.Frame.ID == id && p.Frame.ParentID == "" {
			if page := g.targets[id]; page != nil && page.typ == "page" {
				g.commitRootDocumentLocked(page, p.Frame.LoaderID)
			}
			delete(g.frames, id)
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
