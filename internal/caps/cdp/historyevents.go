package cdp

func (g *guard) protectedRestoreEventLocked(sid, method string, p map[string]any) bool {
	s := g.sessions[sid]
	if s == nil || s.typ != "page" {
		return false
	}
	nt := g.navTargets[s.target]
	if nt == nil || !nt.historyLocked || len(nt.protectedHistory) == 0 && !nt.window.traversal || g.errorPageSessionLocked(sid) && !nt.window.traversal {
		return false
	}
	frame, _ := p["frameId"].(string)
	if frame != s.target {
		return false
	}
	var url string
	switch method {
	case "Page.frameStartedNavigating", "Page.frameRequestedNavigation":
		url, _ = p["url"].(string)
	case "Network.requestWillBeSent", "Network.responseReceived":
		if p["type"] != "Document" {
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
