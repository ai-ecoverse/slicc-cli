package cdp

import "encoding/json"

type bindingDocument struct {
	target     *navTarget
	loader     string
	url        string
	origin     string
	navGen     int
	generation uint64
}

func (t *target) bindingDocument() bindingDocument {
	d, origin := t.ordinaryDocument, ""
	if d.target == nil && t.attachedRoot.target != nil {
		d, origin = t.attachedRoot.documentStamp, t.attachedRoot.origin
	}
	return bindingDocument{d.target, d.loader, d.url, origin, d.navGen, t.bindingGeneration}
}

func (t *target) noteBindingCommit(m *message, f confirmFrame) {
	var p struct{ Type string }
	if m.Method == "Page.documentOpened" || f.LoaderID == "" || t.ordinaryDocument.loader != f.LoaderID || t.ordinaryDocument.url != f.URL || (json.Unmarshal(m.Params, &p) == nil && p.Type == "BackForwardCacheRestore") {
		t.bindingGeneration++
		clear(t.bindingChildren)
	}
}

type bindingChild struct {
	root             bindingDocument
	pending          map[string]bool
	frame            confirmFrame
	generation       uint64
	parentGeneration uint64
}

type bindingPlace struct {
	root  bindingDocument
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
	child := bindingChild{root: t.bindingDocument(), frame: f, generation: g.docIdentitySeq}
	if f.ParentID != t.id {
		parent := t.bindingChildren[f.ParentID]
		if parent == nil || parent.root != child.root {
			delete(t.bindingChildren, f.ID)
			return
		}
		child.parentGeneration = parent.generation
	}
	if prior := t.bindingChildren[f.ID]; prior.corroborated(m, child) {
		if nt.session == m.SessionID {
			prior.pending = nil
		} else if prior.pending != nil && len(prior.pending) < g.maxWorlds {
			prior.pending[m.SessionID] = true
		}
		return
	}
	delete(t.bindingChildren, f.ID)
	if nt.session != m.SessionID {
		child.pending = map[string]bool{m.SessionID: true}
	}
	if len(t.bindingChildren) >= g.maxWorlds {
		return
	}
	if t.bindingChildren == nil {
		t.bindingChildren = map[string]*bindingChild{}
	}
	t.bindingChildren[f.ID] = &child
}

func (g *guard) bindingPlaceLocked(t *target, frame string) bindingPlace {
	return g.bindingCandidateLocked(t, frame, "")
}

func (g *guard) bindingRootReadyLocked(t *target) bool {
	nt := g.navTargets[t.id]
	if nt == nil || !nt.done || nt.failed || g.targetUnconfirmedLocked(t.id) {
		return false
	}
	return t.ordinaryDocument.current(nt) && g.verifiedOwnOrdinaryLocked(t) || g.attachedRootLocked(t)
}

func (g *guard) bindingCandidateLocked(t *target, frame, sid string) bindingPlace {
	if t == nil || frame == "" || t.protected || t.executingProtected || t.frameRemoved || !g.bindingRootReadyLocked(t) {
		return bindingPlace{}
	}
	place := bindingPlace{root: t.bindingDocument(), child: t.bindingChildren[frame]}
	for id, child, depth := frame, place.child, 0; id != t.id; depth++ {
		if depth >= maxFrameAncestors || child == nil || child.root != place.root || t.bindingChildren[id] != child || g.eventFrames[id] != t || !g.frames[t.id][id] || g.frameUnderProtectedLocked(id) || g.frameParentOfLocked(id) != child.frame.ParentID {
			return bindingPlace{}
		}
		if child.pending != nil && (sid == "" || !child.pending[sid]) {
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
	place := g.bindingCandidateLocked(g.targets[target], c.AuxData.FrameID, sid)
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
	if id <= 0 || t == nil || g.lost || g.gone[sid] || g.sessionRefusedLocked(sid) || g.sealedSessionLocked(sid) != nil || g.lockedContentEventsLocked(sid) && !g.rootBindingAdmittedLocked(sid, id) {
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

func (g *guard) rootBindingAdmittedLocked(sid string, id int64) bool {
	t := g.sessionTargetLocked(sid)
	if t == nil || t.typ != "page" || g.lockedDocumentEventsLocked(sid) {
		return false
	}
	s := g.shown[t.id]
	if s == nil {
		return false
	}
	c := s.contexts[id]
	return c != nil && c.defaultWorld && !c.isolated && c.frame == t.id
}

func (g *guard) carryBindingsLocked(t *target, from bindingDocument) {
	to := t.bindingDocument()
	for _, child := range t.bindingChildren {
		if child.root == from {
			child.root = to
		}
	}
	s := g.shown[t.id]
	if s == nil {
		return
	}
	for _, c := range s.contexts {
		for sid, place := range c.bindings {
			if place.root == from {
				place.root = to
				c.bindings[sid] = place
			}
		}
	}
}

func (d bindingDocument) securityOrigin() string {
	if d.origin != "" {
		return d.origin
	}
	return d.target.securityOrigin
}
