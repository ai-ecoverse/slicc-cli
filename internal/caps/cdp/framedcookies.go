package cdp

import (
	"github.com/ai-ecoverse/slicc-cli/internal/framebuster"
)

var framedCookieEvents = map[string]bool{
	"Network.requestWillBeSent":          true,
	"Network.requestWillBeSentExtraInfo": true,
	"Network.responseReceived":           true,
	"Network.responseReceivedExtraInfo":  true,
	"Network.responseReceivedEarlyHints": true,
	"Network.signedExchangeReceived":     true,
	"Fetch.requestPaused":                true,
	"Fetch.authRequired":                 true,
	"Audits.issueAdded":                  true,
}

var framedCookieUnclear = map[string]bool{
	"Network.requestWillBeSentExtraInfo": true,
	"Network.responseReceivedExtraInfo":  true,
	"Audits.issueAdded":                  true,
}

func framedRequestID(method string, p map[string]any) string {
	switch method {
	case "Fetch.requestPaused", "Fetch.authRequired":
		id, _ := p["networkId"].(string)
		return id
	case "Audits.issueAdded":
		issue, _ := p["issue"].(map[string]any)
		details, _ := issue["details"].(map[string]any)
		cookie, _ := details["cookieIssueDetails"].(map[string]any)
		req, _ := cookie["request"].(map[string]any)
		id, _ := req["requestId"].(string)
		return id
	}
	id, _ := p["requestId"].(string)
	return id
}

func (g *guard) scrubFramedCookies(m *message, data []byte) []byte {
	if m.ID != nil || !framedCookieEvents[m.Method] {
		return data
	}
	p, ok := decodeObject(m.Params)
	if !ok {
		return data
	}
	g.mu.Lock()
	target := g.worldTargetLocked(m.SessionID)
	g.mu.Unlock()
	id := framedRequestID(m.Method, p)
	unknown := (target == "" || id == "") && framedCookieUnclear[m.Method] && framebuster.AnyFramed()
	if !unknown && !framebuster.Framed(target) && !framebuster.Credentialed(id) {
		return data
	}
	if m.Method == "Audits.issueAdded" && !rawCookieLine(p) {
		return data
	}
	stripFramedCookies(m.Method, p)
	m.Params = encode(p)
	return encode(m)
}

func stripFramedCookies(method string, p map[string]any) {
	response := func(r map[string]any) {
		if r != nil {
			stripResponseFields(r, requestCookies...)
		}
	}
	switch method {
	case "Network.requestWillBeSent":
		if req, _ := p["request"].(map[string]any); req != nil {
			stripHeaders(req, "headers", requestCookies...)
		}
		redirect, _ := p["redirectResponse"].(map[string]any)
		response(redirect)
	case "Network.requestWillBeSentExtraInfo":
		stripHeaders(p, "headers", requestCookies...)
		stripHeaderLines(p, "headersText", requestCookies...)
		p["associatedCookies"] = []any{}
	case "Network.responseReceived":
		r, _ := p["response"].(map[string]any)
		response(r)
	case "Network.responseReceivedExtraInfo":
		stripHeaders(p, "headers", responseCookies...)
		stripHeaderLines(p, "headersText", responseCookies...)
		p["blockedCookies"] = []any{}
		if _, ok := p["exemptedCookies"]; ok {
			p["exemptedCookies"] = []any{}
		}
	case "Network.responseReceivedEarlyHints":
		stripHeaders(p, "headers", responseCookies...)
	case "Network.signedExchangeReceived":
		info, _ := p["info"].(map[string]any)
		outer, _ := info["outerResponse"].(map[string]any)
		response(outer)
	case "Fetch.requestPaused", "Fetch.authRequired":
		if req, _ := p["request"].(map[string]any); req != nil {
			stripHeaders(req, "headers", requestCookies...)
		}
		stripHeaders(p, "responseHeaders", responseCookies...)
	case "Audits.issueAdded":
		issue, _ := p["issue"].(map[string]any)
		details, _ := issue["details"].(map[string]any)
		if cookie, _ := details["cookieIssueDetails"].(map[string]any); cookie != nil {
			delete(cookie, "rawCookieLine")
		}
	}
}

func rawCookieLine(p map[string]any) bool {
	issue, _ := p["issue"].(map[string]any)
	details, _ := issue["details"].(map[string]any)
	cookie, _ := details["cookieIssueDetails"].(map[string]any)
	_, ok := cookie["rawCookieLine"]
	return ok
}
