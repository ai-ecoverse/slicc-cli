package cdp

import "github.com/ai-ecoverse/slicc-cli/internal/protect"

type inlineDocument struct {
	nav                             *navTarget
	owner                           coverageOwner
	loader, url, canonical          string
	response, invalid, resourceSeen bool
}

func (g *guard) observeInlineRequestLocked(t *target, nt *navTarget, method string, p coverageRequest) {
	if !nt.done {
		return
	}
	if p.Type == "Document" && p.FrameID != "" && p.LoaderID != "" && p.RequestID == p.LoaderID {
		g.observeInlineNavigationLocked(t, nt, method, p)
		return
	}
	if p.FrameID != "" && p.LoaderID != "" {
		if d := t.inlineDocs[p.FrameID]; d != nil && d.loader == p.LoaderID {
			d.noteResource(t, method, p)
		}
		return
	}
	if p.Type == "Script" || p.Type == "Other" || p.Type == "" {
		clear(t.inlineDocs)
	}
}

func (g *guard) observeInlineNavigationLocked(t *target, nt *navTarget, method string, p coverageRequest) {
	d := t.inlineDocs[p.FrameID]
	if method == "Network.responseReceived" {
		if d != nil && d.loader == p.LoaderID {
			d.invalid = d.invalid || d.response || !p.publicStatus() || d.url != consoleURL(p.Response.URL)
			d.response = true
		}
		return
	}
	if p.RedirectResponse == nil {
		d = g.startInlineDocumentLocked(t, nt, p)
		if d == nil {
			return
		}
	} else if d == nil || d.loader != p.LoaderID {
		return
	} else if d.owner.frame != nil || d.resourceSeen || d.response || d.url != consoleURL(p.RedirectResponse.URL) {
		d.invalid = true
	}
	if d.invalid || len(p.Request.URL) > maxCoverageText || !g.ordinaryOwnOrigin(p.Request.URL) {
		d.invalid = true
		return
	}
	d.url = consoleURL(p.Request.URL)
	d.canonical, _ = protect.Canonical(d.url)
}

func (g *guard) startInlineDocumentLocked(t *target, nt *navTarget, p coverageRequest) *inlineDocument {
	d := t.inlineDocs[p.FrameID]
	f := t.console.frames[p.FrameID]
	if (d != nil && d.loader == p.LoaderID) || (f != nil && f.frame.LoaderID == p.LoaderID) {
		if d != nil {
			d.invalid = true
		}
		return nil
	}
	if p.FrameID == t.id {
		clear(t.inlineDocs)
	} else {
		delete(t.inlineDocs, p.FrameID)
	}
	if len(t.inlineDocs) >= maxWorlds || len(p.FrameID) > maxCoverageText || len(p.LoaderID) > maxCoverageText {
		return nil
	}
	if t.inlineDocs == nil {
		t.inlineDocs = map[string]*inlineDocument{}
	}
	d = &inlineDocument{nav: nt, loader: p.LoaderID}
	t.inlineDocs[p.FrameID] = d
	return d
}

func (d *inlineDocument) matches(url string) bool {
	if url == "" || len(url) > maxCoverageText {
		return true
	}
	if consoleURL(url) == d.url {
		return true
	}
	canon, ok := protect.Canonical(url)
	return !ok || canon == d.canonical
}

func (d *inlineDocument) noteResource(t *target, method string, p coverageRequest) {
	if d.invalid {
		return
	}
	d.resourceSeen = true
	r := t.coverage.requests[p.RequestID]
	unplaced := r == nil || r.name.owner != d.owner || r.name.kind != "Script"
	if method == "Network.responseReceived" {
		d.invalid = p.Type == "Script" && (unplaced || d.matches(p.Response.URL))
		return
	}
	d.invalid = d.matches(p.Request.URL) || p.RedirectResponse != nil && (d.matches(p.RedirectResponse.URL) || p.Type == "Script" && unplaced)
}

func (g *guard) commitInlineDocumentLocked(t *target, m *message, f confirmFrame, kind string) {
	if t == nil {
		return
	}
	d := t.inlineDocs[f.ID]
	if d == nil {
		return
	}
	if m.Method == "Page.documentOpened" || kind == "BackForwardCacheRestore" {
		delete(t.inlineDocs, f.ID)
		return
	}
	if g.navSessions[m.SessionID] != d.nav || d.nav.session != m.SessionID {
		return
	}
	owner := frameOwner(t.console.frames[f.ID])
	if owner.frame == nil || d.loader != f.LoaderID || d.url != consoleURL(f.URL) || d.owner.frame != nil && d.owner != owner {
		delete(t.inlineDocs, f.ID)
		return
	}
	d.owner = owner
}

func (g *guard) currentInlineLocked(target string, owner coverageOwner, d *inlineDocument) bool {
	t := g.targets[target]
	if t == nil || d == nil || d.invalid || !d.response || d.owner != owner || d.nav != g.navTargets[target] || t.inlineDocs[owner.frame.frame.ID] != d || t.coverage.full {
		return false
	}
	_, seen := t.coverage.names[coverageName{owner, "Script", d.url}]
	return !seen
}

func (g *guard) placeNamedScriptLocked(session string, t *target, a *coverageAsset, embedder string) bool {
	if g.assetURLLocked(session, embedder) {
		return false
	}
	if g.fetchedAssetLocked(a, "Script", embedder) {
		return true
	}
	d := t.inlineDocs[a.owner.frame.frame.ID]
	if d == nil || embedder != d.url || !g.currentInlineLocked(t.id, a.owner, d) {
		return false
	}
	a.inline = d
	return true
}
