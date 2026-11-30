package cdp

type childDocument struct {
	loader   string
	ordinary bool
	marked   bool
}

func (g *guard) setChildDocumentLocked(page *target, id string, doc *childDocument) bool {
	if page.childDocuments == nil {
		page.childDocuments = map[string]*childDocument{}
	}
	if page.childDocuments[id] == nil && len(page.childDocuments) >= maxFrameTreeNodes {
		if !doc.marked {
			return false
		}
		for candidate, prior := range page.childDocuments {
			if !prior.marked {
				delete(page.childDocuments, candidate)
				break
			}
		}
		if len(page.childDocuments) >= maxFrameTreeNodes {
			page.childEvidenceFull = true
			return false
		}
	}
	page.childDocuments[id] = doc
	return true
}

func (g *guard) observeChildDocumentLocked(owner string, f confirmFrame, opened bool) {
	page := g.targets[owner]
	if page == nil || f.ID == "" {
		return
	}
	if f.ID == owner {
		if page.typ != "iframe" {
			return
		}
		page = g.iframePageLocked(page)
	}
	for _, scope := range g.targets {
		if scope != page && scope.childDocuments[f.ID] != nil {
			g.replaceChildDocumentLocked(scope, f, opened, false)
		}
	}
	if page != nil {
		g.replaceChildDocumentLocked(page, f, opened, true)
	}
}

func (g *guard) replaceChildDocumentLocked(page *target, f confirmFrame, opened, owned bool) {
	page.childGeneration++
	old := page.childDocuments[f.ID]
	positive := g.carrierLoaded(f.URL) || g.carrierLoaded(f.SecurityOrigin) || g.carrierLoaded(f.UnreachableURL)
	doc := &childDocument{loader: f.LoaderID, ordinary: owned && f.LoaderID != "" && g.ordinaryOwnOrigin(f.SecurityOrigin) && !g.frameProtected(f.URL, f.SecurityOrigin, f.UnreachableURL), marked: positive}
	if old != nil && old.marked && !opened && (old.loader == "" || f.LoaderID == "" || old.loader == f.LoaderID) {
		doc.marked = true
	}
	g.setChildDocumentLocked(page, f.ID, doc)
}

func (g *guard) markChildDocumentLocked(page *target, frame string) bool {
	if frame == "" {
		return false
	}
	doc := page.childDocuments[frame]
	if doc == nil {
		return g.setChildDocumentLocked(page, frame, &childDocument{marked: true})
	}
	if !doc.marked {
		next := *doc
		next.marked = true
		g.setChildDocumentLocked(page, frame, &next)
	}
	return true
}

func (g *guard) forgetChildDocumentLocked(page *target, id string) {
	if page == nil || id == "" {
		return
	}
	delete(page.childDocuments, id)
	page.childGeneration++
	if w := g.worlds[page.id]; w != nil {
		for _, wc := range w.contexts {
			if wc.frame == id {
				wc.frame = ""
			}
			if wc.protectedFrame == id {
				wc.protectedFrame = ""
				wc.markLatch = false
			}
		}
	}
}

func (g *guard) visitScopeFramesLocked(owner string, visit func(string) bool) bool {
	if page := g.targets[owner]; page != nil {
		for id, doc := range page.childDocuments {
			if doc.marked && visit(id) {
				return true
			}
		}
	}
	for id := range g.frames[owner] {
		if raw := g.childFrames[id]; g.targets[id] == nil && g.o.Loaded(raw) && !g.o.ExtensionFrame(raw) && visit(id) {
			return true
		}
	}
	if w := g.worlds[owner]; w != nil {
		for _, wc := range w.contexts {
			if wc != nil && wc.protectedFrame != "" && !g.extensionFrameIDLocked(wc.protectedFrame) && visit(wc.protectedFrame) {
				return true
			}
		}
	}
	return false
}

func (g *guard) visitProtectedFramesLocked(owner string, visit func(string) bool) bool {
	if g.visitScopeFramesLocked(owner, visit) {
		return true
	}
	page := g.targets[owner]
	if page == nil || page.gone || page.typ != "page" {
		return false
	}
	return g.visitActiveIframesLocked(page, func(t *target) bool {
		return (t.protected || g.targetLoadedLocked(t)) && visit(t.id) || g.visitScopeFramesLocked(t.id, visit)
	})
}

func (g *guard) visitActiveIframesLocked(page *target, visit func(*target) bool) bool {
	for _, t := range g.targets {
		if t.typ != "iframe" || t.gone || t.ctx != page.ctx || g.extensionFrameTargetLocked(t) {
			continue
		}
		g.bindIframeDocumentLocked(t)
		if g.iframeDocumentInactiveLocked(t) || t.removedOwner == page && t.removedEpoch == page.childRootEpoch {
			continue
		}
		parent := g.iframePageLocked(t)
		if parent == nil && t.framePage != nil && !t.framePage.gone {
			parent = t.framePage
		}
		if parent != nil && parent != page {
			continue
		}
		if visit(t) {
			return true
		}
	}
	return false
}

func (g *guard) protectedFrameIDsLocked(owner string) map[string]bool {
	ids := map[string]bool{}
	g.visitProtectedFramesLocked(owner, func(id string) bool { ids[id] = true; return false })
	return ids
}

func (g *guard) resetChildDocumentsLocked(page *target) {
	page.childDocuments = nil
	page.childRootEpoch++
	page.childGeneration++
	page.childDocDOMBlocked, page.childEvidenceFull = false, false
	delete(g.childDocMeasureLogged, page.id)
	g.clearChildDocWorldLatchesLocked(page.id)
}
