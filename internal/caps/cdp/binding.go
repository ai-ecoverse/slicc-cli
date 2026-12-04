package cdp

import "encoding/json"

type bindingChild struct {
	root             documentStamp
	frame            confirmFrame
	generation       uint64
	parentGeneration uint64
}

type bindingPlace struct {
	root  documentStamp
	child *bindingChild
}

func (c *bindingChild) corroborated(m *message, report bindingChild) bool {
	var p struct{ Type string }
	return c != nil && c.root == report.root && c.frame == report.frame && c.parentGeneration == report.parentGeneration && m.Method == "Page.frameNavigated" && json.Unmarshal(m.Params, &p) == nil && p.Type != "BackForwardCacheRestore"
}

func (g *guard) noteBindingChildLocked(t *target, m *message, f confirmFrame) {
	if t == nil || t.gone || f.ID == "" || f.ID == t.id {
		return
	}
	nt := g.navTargets[t.id]
	if f.ParentID == "" || f.LoaderID == "" || f.URL == "" || chromeErrorDocument(f.URL) || f.UnreachableURL != "" || !g.ordinaryOwnOrigin(f.SecurityOrigin) || g.o.Loaded(f.URL) || !t.ordinaryDocument.current(nt) {
		delete(t.bindingChildren, f.ID)
		return
	}
	child := bindingChild{root: t.ordinaryDocument, frame: f, generation: g.docIdentitySeq}
	if f.ParentID != t.id {
		parent := t.bindingChildren[f.ParentID]
		if parent == nil || parent.root != child.root {
			delete(t.bindingChildren, f.ID)
			return
		}
		child.parentGeneration = parent.generation
	}
	if nt.session != m.SessionID {
		if t.bindingChildren[f.ID].corroborated(m, child) {
			return
		}
		delete(t.bindingChildren, f.ID)
		return
	}
	delete(t.bindingChildren, f.ID)
	if len(t.bindingChildren) >= g.maxWorlds {
		return
	}
	if t.bindingChildren == nil {
		t.bindingChildren = map[string]*bindingChild{}
	}
	t.bindingChildren[f.ID] = &child
}

func (g *guard) bindingPlaceLocked(t *target, frame string) bindingPlace {
	if t == nil || frame == "" || t.protected || t.executingProtected || t.frameRemoved || !g.verifiedOwnOrdinaryLocked(t) {
		return bindingPlace{}
	}
	nt := g.navTargets[t.id]
	if nt == nil || !nt.done || nt.failed || g.targetUnconfirmedLocked(t.id) || !t.ordinaryDocument.current(nt) {
		return bindingPlace{}
	}
	place := bindingPlace{root: t.ordinaryDocument, child: t.bindingChildren[frame]}
	for id, child, depth := frame, place.child, 0; id != t.id; depth++ {
		if depth >= maxFrameAncestors || child == nil || child.root != place.root || t.bindingChildren[id] != child || g.eventFrames[id] != t || !g.frames[t.id][id] || g.frameUnderProtectedLocked(id) || g.frameParentOfLocked(id) != child.frame.ParentID {
			return bindingPlace{}
		}
		id = child.frame.ParentID
		if id != t.id {
			parent := t.bindingChildren[id]
			if parent == nil || parent.generation != child.parentGeneration {
				return bindingPlace{}
			}
			child = parent
		}
	}
	return place
}

func (g *guard) noteBindingContextLocked(sc *worldCtx, target, sid string, c execContext) {
	place := g.bindingPlaceLocked(g.targets[target], c.AuxData.FrameID)
	if c.UniqueID == "" || place.root.target == nil || (c.AuxData.IsDefault && !g.ordinaryOwnOrigin(c.Origin)) {
		delete(sc.bindings, sid)
		return
	}
	if sc.bindings == nil {
		sc.bindings = map[string]bindingPlace{}
	}
	sc.bindings[sid] = place
}

func (g *guard) bindingPublishableLocked(sid string, id int64) bool {
	t := g.sessionTargetLocked(sid)
	if id <= 0 || t == nil || g.lost || g.gone[sid] || g.sessionRefusedLocked(sid) || g.sealedSessionLocked(sid) != nil || g.lockedContentEventsLocked(sid) {
		return false
	}
	s := g.shown[t.id]
	if s == nil || s.full {
		return false
	}
	c := s.contexts[id]
	if c == nil {
		return false
	}
	bound, ok := c.bindings[sid]
	return ok && bound == g.bindingPlaceLocked(t, c.frame)
}
