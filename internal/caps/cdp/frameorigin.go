package cdp

import "github.com/ai-ecoverse/slicc-cli/internal/protect"

type frameOrigin struct {
	owner    *target
	document string
	context  string
	origin   string
}

func (g *guard) stickyFrameLocked(id string) bool {
	_, ok := g.ownFrames[id]
	return ok && !g.extensionFrameTargetLocked(g.targets[id])
}

func (g *guard) rememberFrameOriginLocked(owner, id, url, origin string) {
	positive := g.ownFrameOriginProtected(origin) || g.ownFrameOriginProtected(url)
	g.bindOwnFrameLocked(owner, id, positive)
	g.noteEventFrameLocked(g.targets[owner], id, url, origin)
	if w, ok := g.ownFrames[id]; positive && ok {
		raw := origin
		if !g.ownFrameOriginProtected(raw) {
			raw = url
		}
		w.origin = redactURL(raw)
		g.ownFrames[id] = w
	}
}

func (g *guard) bindOwnFrameLocked(owner, id string, positive bool) {
	scope := g.targets[owner]
	if id == "" || scope == nil || owner == id && scope.typ != "iframe" {
		return
	}
	_, sticky := g.ownFrames[id]
	if !sticky && !positive {
		return
	}
	if g.ownFrames == nil {
		g.ownFrames = map[string]frameOrigin{}
	}
	w := frameOrigin{owner: scope, document: scope.document, context: scope.ctx, origin: g.ownFrames[id].origin}
	if owner == id {
		g.bindIframeDocumentLocked(scope)
		w.owner, w.document = scope.framePage, scope.frameDocument
		if w.owner == nil && sticky {
			return
		}
	}
	g.ownFrames[id] = w
}

func (g *guard) noteTargetFrameOriginLocked(t *target) {
	if t.typ == "iframe" && !protect.ErrorPage(t.url, g.evidenceLocked(t)) {
		g.rememberFrameOriginLocked(t.id, t.id, t.url, "")
	}
}

func (g *guard) ownFrameOriginProtected(raw string) bool {
	return raw != "" && g.o.Loaded(raw) && !g.o.ExtensionFrame(raw)
}

func (g *guard) observeOwnFrameLocked(owner, id, url, origin, failed string) [][]byte {
	g.rememberFrameOriginLocked(owner, id, url, origin)
	send := g.noteChildFrameLocked(id, g.frameEvidenceURL(url, origin, failed))
	if chromeErrorDocument(url) && g.o.Loaded(failed) && !g.o.Loaded(origin) && g.childFrames[id] == failed {
		if g.failedFrameURLs == nil {
			g.failedFrameURLs = map[string]bool{}
		}
		g.failedFrameURLs[id] = true
	} else if url != "" || g.ownFrameOriginProtected(origin) {
		delete(g.failedFrameURLs, id)
	}
	if t := g.targets[id]; iframeOriginRestricted(t) && t.protected {
		t.originUnreadable = false
		g.finishIframeOriginLocked(t, true)
	}
	return send
}

func (g *guard) observeFrameDefaultLocked(owner string, c execContext) [][]byte {
	id := c.AuxData.FrameID
	send := g.observeOwnFrameLocked(owner, id, "", c.Origin, "")
	if t := g.targets[id]; iframeOriginRestricted(t) && g.ordinaryOwnOrigin(c.Origin) {
		t.originUnreadable = false
		g.finishIframeOriginLocked(t, true)
	}
	return send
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
		if w.owner == nil && w.context == page.ctx && page.typ == "page" {
			return true
		}
		if w.owner == page && (w.document == "" || page.document == "" || w.document == page.document || g.frames[owner][id]) {
			return true
		}
	}
	return false
}

func (g *guard) retireFrameOwnerLocked(t *target) {
	for s := range g.frameCompletions {
		if g.sessionTargetLocked(s) == t {
			g.finishRootCompletionLocked(s, false)
		}
	}
	g.forgetFrameEventOwnerLocked(t)
	for id, w := range g.ownFrames {
		if w.owner == t || t.typ == "page" && w.owner != nil && w.owner.framePage == t {
			if t.typ == "iframe" && (t.framePage == nil || !t.framePage.gone) {
				w.owner, w.document = t.framePage, t.frameDocument
				g.ownFrames[id] = w
				continue
			}
			delete(g.ownFrames, id)
			g.forgetChildFrameLocked(id)
		}
	}
}
