package cdp

import "encoding/json"

func (g *guard) historySameOriginLocked(nt *navTarget, url string) bool {
	return nt != nil && nt.historyLocked && nt.window.loader != "" && !nt.window.waiting && nt.loaderID == nt.window.loader && nt.securityOrigin == nt.window.origin && g.ordinaryOwnOrigin(url) && redactURL(url) == nt.window.origin
}

func (g *guard) keepHistoryFramesLocked(t *target, info targetInfo) bool {
	nt := g.navTargets[t.id]
	if nt == nil {
		return false
	}
	nt.window.displaced = documentStamp{}
	if t.typ != info.Type || t.ctx != info.BrowserContextID || !g.historySameOriginLocked(nt, info.URL) {
		return false
	}
	nt.window.displaced = t.ordinaryDocument
	return true
}

func (g *guard) historySameDocumentLocked(nt *navTarget, m *message) {
	h := &nt.window
	t := g.targets[nt.target]
	if h.loader == "" || t == nil || nt.failed || !nt.done || t.gone || t.protected || t.contextMark != nil {
		return
	}
	var p struct{ FrameID, URL string }
	if json.Unmarshal(m.Params, &p) != nil || p.FrameID != nt.target || !g.historySameOriginLocked(nt, p.URL) || t.url != h.url && t.url != p.URL {
		return
	}
	d := t.ordinaryDocument
	if !d.current(nt) {
		d = h.displaced
	}
	if !d.current(nt) {
		return
	}
	from := bindingDocument{d.target, d.loader, d.url, "", d.navGen, t.bindingGeneration}
	prior := h.displaced
	prior.url = d.url
	if prior == d && h.displaced.url == h.url {
		from.url = h.displaced.url
	}
	if f := t.console.frames[t.id]; f != nil && f.guard == nt && f.frame.LoaderID == d.loader && f.frame.URL == h.url {
		f.frame.URL = p.URL
	}
	d.url = p.URL
	nt.documentURL, h.url, t.ordinaryDocument = p.URL, p.URL, d
	h.displaced = documentStamp{}
	g.carryBindingsLocked(t, from)
}
