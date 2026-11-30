package cdp

type frameOrigin struct {
	owner    *target
	document string
}

func (g *guard) stickyFrameLocked(id string) bool {
	_, ok := g.ownFrames[id]
	return ok && !g.extensionFrameTargetLocked(g.targets[id])
}

func (g *guard) rememberFrameOriginLocked(owner, id, url, origin string) {
	if id == "" {
		return
	}
	scope := g.targets[owner]
	if owner == id {
		if scope == nil || scope.typ != "iframe" {
			return
		}
		scope = g.iframePageLocked(scope)
	}
	if scope == nil || scope.gone {
		return
	}
	_, sticky := g.ownFrames[id]
	if !sticky && !g.ownFrameOriginProtected(url) && !g.ownFrameOriginProtected(origin) {
		return
	}
	if g.ownFrames == nil {
		g.ownFrames = map[string]frameOrigin{}
	}
	g.ownFrames[id] = frameOrigin{scope, scope.document}
}

func (g *guard) ownFrameOriginProtected(raw string) bool {
	return raw != "" && g.o.Loaded(raw) && !g.o.ExtensionFrame(raw)
}

func (g *guard) observeOwnFrameLocked(owner, id, url, origin, failed string) [][]byte {
	g.rememberFrameOriginLocked(owner, id, url, origin)
	return g.noteChildFrameLocked(id, g.frameEvidenceURL(url, origin, failed))
}

func (g *guard) localFrameProtectsPageLocked(owner string) bool {
	page := g.targets[owner]
	if page == nil || page.gone {
		return false
	}
	for id, w := range g.ownFrames {
		if t := g.targets[id]; t != nil && !t.gone {
			continue
		}
		if w.owner == page && (w.document == "" || page.document == "" || w.document == page.document || g.frames[owner][id]) {
			return true
		}
	}
	return false
}

func (g *guard) retireFrameOwnerLocked(t *target) {
	for id, w := range g.ownFrames {
		if w.owner == t {
			delete(g.ownFrames, id)
			g.forgetChildFrameLocked(id)
		}
	}
}
