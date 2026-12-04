package cdp

import "strings"

const maxRestoreRequests = 16384

func (h *historyWindow) rememberRestore(id string) {
	if id == "" || h.restoreFull || h.restores[id] {
		return
	}
	if len(h.restores) >= maxRestoreRequests {
		h.restoreFull = true
		return
	}
	if h.restores == nil {
		h.restores = make(map[string]bool)
	}
	h.restores[id] = true
}

func (g *guard) observeRestoreRequestLocked(m *message) {
	nt := g.navTargets[g.frameObservationOwnerLocked(m.SessionID)]
	if nt == nil || !nt.historyLocked {
		return
	}
	if !nt.window.traversal && (len(nt.protectedHistory) == 0 || g.o.Loaded(nt.errorURL) || popupSealed(g.targets[nt.target])) {
		return
	}
	if p, ok := decodeObject(m.Params); ok && g.protectedRestoreMetadata(nt.target, m.Method, p) {
		id, _ := p["requestId"].(string)
		nt.window.rememberRestore(id)
	}
}

func (g *guard) protectedRestoreEventLocked(sid, method string, p map[string]any) bool {
	s := g.sessions[sid]
	if s == nil || s.typ != "page" {
		return false
	}
	nt := g.navTargets[s.target]
	if nt == nil || !nt.historyLocked {
		return false
	}
	rid, _ := p["requestId"].(string)
	if strings.HasPrefix(method, "Network.") && rid != "" && (nt.window.restoreFull || nt.window.restores[rid]) {
		return true
	}
	if nt.window.traversal && nt.window.waiting && (method == "Network.requestWillBeSentExtraInfo" || method == "Network.responseReceivedExtraInfo") {
		for _, i := range []historyIntent{nt.window.private, nt.window.client} {
			if i.seen && i.loader == "" && g.o.Loaded(i.url) {
				return true
			}
		}
	}
	if !nt.window.traversal && (len(nt.protectedHistory) == 0 || g.errorPageSessionLocked(sid)) {
		return false
	}
	if !g.protectedRestoreMetadata(nt.target, method, p) {
		return false
	}
	nt.window.rememberRestore(rid)
	return true
}

func (g *guard) protectedRestoreMetadata(target, method string, p map[string]any) bool {
	frame, _ := p["frameId"].(string)
	kind, _ := p["type"].(string)
	untyped := method == "Network.requestWillBeSent" && kind == ""
	if frame != target && (!untyped || frame != "") {
		return false
	}
	var url string
	switch method {
	case "Page.frameStartedNavigating", "Page.frameRequestedNavigation":
		url, _ = p["url"].(string)
	case "Network.requestWillBeSent", "Network.responseReceived":
		if kind != "Document" && !untyped {
			return false
		}
		key := "request"
		if method == "Network.responseReceived" {
			key = "response"
		}
		obj, _ := p[key].(map[string]any)
		url, _ = obj["url"].(string)
	default:
		return false
	}
	return g.o.Loaded(url)
}
