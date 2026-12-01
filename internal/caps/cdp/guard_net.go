package cdp

import (
	"strings"

	"github.com/ai-ecoverse/slicc-cli/internal/protect"
)

func redactURL(raw string) string {
	return protect.Redact(raw)
}

func (g *guard) siteProtected(site string) bool {
	return site != "" && (g.o.URL(site) || g.o.CookieDomain(protect.Host(site)))
}

func (g *guard) cookieProtected(c map[string]any) bool {
	return g.sevenCookie(c) || credentialCookie(c)
}

func credentialCookie(c map[string]any) bool {
	if c == nil {
		return false
	}
	if d, _ := c["domain"].(string); protect.CredentialCookieDomain(d) {
		return true
	}
	switch pk := c["partitionKey"].(type) {
	case string:
		return protect.CredentialSite(pk)
	case map[string]any:
		site, _ := pk["topLevelSite"].(string)
		return protect.CredentialSite(site)
	}
	return false
}

func (g *guard) sevenCookie(c map[string]any) bool {
	if c == nil {
		return false
	}
	if d, _ := c["domain"].(string); g.o.CookieDomain(d) {
		return true
	}
	switch pk := c["partitionKey"].(type) {
	case string:
		return g.siteProtected(pk)
	case map[string]any:
		site, _ := pk["topLevelSite"].(string)
		return g.siteProtected(site)
	}
	return false
}

func (g *guard) filterCookies(v any) any {
	list, ok := v.([]any)
	if !ok {
		return v
	}
	kept := make([]any, 0, len(list))
	for _, item := range list {
		if c, _ := item.(map[string]any); g.cookieProtected(c) {
			continue
		}
		kept = append(kept, item)
	}
	return kept
}

func socketURL(raw string) string {
	for from, to := range map[string]string{"ws:": "http:", "wss:": "https:"} {
		if len(raw) >= len(from) && strings.EqualFold(raw[:len(from)], from) {
			return to + raw[len(from):]
		}
	}
	return raw
}

func (g *guard) socketCreatedEvent(m *message, data []byte) browserVerdict {
	return g.withParams(m, data, func(p map[string]any) (bool, bool, [][]byte) {
		id := requestIDIn(p)
		u, _ := p["url"].(string)
		world := g.initiatorLocked(m.SessionID, p)
		if world {
			g.worldRequestLocked(g.worldTargetLocked(m.SessionID), id)
		}
		if g.o.Loaded(socketURL(strings.TrimSpace(u))) || world {
			g.markRequestLocked(m.SessionID, id)
		}
		if protect.CredentialURL(socketURL(u)) {
			g.credMarkLocked(m.SessionID, id)
		}
		return true, false, nil
	})
}

func (g *guard) markedDropEvent(m *message, data []byte) browserVerdict {
	return g.withParams(m, data, func(p map[string]any) (bool, bool, [][]byte) {
		id, _ := p["requestId"].(string)
		if g.requestMarkedLocked(m.SessionID, id) {
			return false, false, nil
		}
		changed := false
		if req, _ := p["request"].(map[string]any); req != nil && (g.credMarkedLocked(m.SessionID, id) || g.credentialSetCookie(req["headers"])) {
			changed = stripHeaders(req["headers"], requestCookies...)
		}
		if r, _ := p["response"].(map[string]any); r != nil && (g.credMarkedLocked(m.SessionID, id) || g.credentialSetCookie(r["headers"])) {
			changed = stripCookieResponse(r) || changed
		}
		return true, changed, nil
	})
}

var (
	requestCookies  = []string{"cookie"}
	responseCookies = []string{"set-cookie", "set-cookie2"}
)

func stripCookieResponse(r map[string]any) bool {
	if r == nil {
		return false
	}
	changed := stripHeaders(r["headers"], responseCookies...)
	changed = stripHeaders(r["requestHeaders"], requestCookies...) || changed
	changed = stripHeaderLines(r, "headersText", responseCookies...) || changed
	return stripHeaderLines(r, "requestHeadersText", requestCookies...) || changed
}

func setCookieCredential(value string) bool {
	for _, line := range strings.Split(value, "\n") {
		if credentialCookieLine(line) {
			return true
		}
	}
	return false
}

func (g *guard) credentialSetCookie(headers any) bool {
	switch h := headers.(type) {
	case map[string]any:
		for k, v := range h {
			s, _ := v.(string)
			for _, n := range responseCookies {
				if strings.EqualFold(k, n) && setCookieCredential(s) {
					return true
				}
			}
		}
	case []any:
		for _, item := range h {
			e, _ := item.(map[string]any)
			n, _ := e["name"].(string)
			s, _ := e["value"].(string)
			for _, want := range responseCookies {
				if strings.EqualFold(n, want) && setCookieCredential(s) {
					return true
				}
			}
		}
	}
	return false
}

func credentialSetCookieLines(p map[string]any, field string) bool {
	text, _ := p[field].(string)
	for _, line := range strings.Split(text, "\r\n") {
		name, v, found := strings.Cut(line, ":")
		if !found {
			continue
		}
		for _, n := range responseCookies {
			if strings.EqualFold(strings.TrimSpace(name), n) && setCookieCredential(v) {
				return true
			}
		}
	}
	return false
}

func (g *guard) credentialResponse(r map[string]any) bool {
	return r != nil && (g.credentialSetCookie(r["headers"]) || credentialSetCookieLines(r, "headersText"))
}

var requestCredentials = []string{"cookie", "authorization", "proxy-authorization"}

func stripHeaders(v any, names ...string) bool {
	h, ok := v.(map[string]any)
	if !ok {
		return false
	}
	changed := false
	for k := range h {
		for _, n := range names {
			if strings.EqualFold(k, n) {
				delete(h, k)
				changed = true
			}
		}
	}
	return changed
}

func stripHeaderList(p map[string]any, field string, names ...string) bool {
	list, ok := p[field].([]any)
	if !ok {
		return false
	}
	kept := make([]any, 0, len(list))
	for _, item := range list {
		e, _ := item.(map[string]any)
		n, _ := e["name"].(string)
		drop := false
		for _, want := range names {
			drop = drop || strings.EqualFold(n, want)
		}
		if !drop {
			kept = append(kept, item)
		}
	}
	p[field] = kept
	return len(kept) != len(list)
}

func stripResponse(r map[string]any) bool {
	if r == nil {
		return false
	}
	changed := stripHeaders(r["headers"], "set-cookie", "set-cookie2")
	changed = stripHeaders(r["requestHeaders"], requestCredentials...) || changed
	changed = stripHeaderLines(r, "headersText", "set-cookie", "set-cookie2") || changed
	return stripHeaderLines(r, "requestHeadersText", requestCredentials...) || changed
}

func stripHeaderLines(p map[string]any, field string, names ...string) bool {
	text, ok := p[field].(string)
	if !ok {
		return false
	}
	lines := strings.Split(text, "\r\n")
	kept := make([]string, 0, len(lines))
	for _, line := range lines {
		name, _, found := strings.Cut(line, ":")
		drop := false
		for _, n := range names {
			drop = drop || found && strings.EqualFold(strings.TrimSpace(name), n)
		}
		if !drop {
			kept = append(kept, line)
		}
	}
	if len(kept) == len(lines) {
		return false
	}
	p[field] = strings.Join(kept, "\r\n")
	return true
}

func (g *guard) requestEvent(m *message, data []byte) browserVerdict {
	return g.withParams(m, data, func(p map[string]any) (bool, bool, [][]byte) {
		id, _ := p["requestId"].(string)
		req, _ := p["request"].(map[string]any)
		u, _ := req["url"].(string)
		redirect, _ := p["redirectResponse"].(map[string]any)
		ru, _ := redirect["url"].(string)
		world := g.initiatorLocked(m.SessionID, p)
		if world {
			g.worldRequestLocked(g.worldTargetLocked(m.SessionID), id)
		}
		if g.o.Loaded(u) || g.o.Loaded(ru) || world {
			g.markRequestLocked(m.SessionID, id)
		}
		if protect.CredentialURL(u) || protect.CredentialURL(ru) {
			g.credMarkLocked(m.SessionID, id)
		}
		if !g.requestMarkedLocked(m.SessionID, id) {
			if !g.credMarkedLocked(m.SessionID, id) && !g.credentialResponse(redirect) {
				return true, world, nil
			}
			changed := stripHeaders(req["headers"], requestCookies...) || world
			return true, stripCookieResponse(redirect) || changed, nil
		}
		changed := stripHeaders(req["headers"], requestCredentials...) || world
		return true, stripResponse(redirect) || changed, nil
	})
}

func (g *guard) requestExtra(p map[string]any, marked, cred bool) bool {
	d := g.dropAssociated(p, "associatedCookies")
	changed := d.seven || d.credential
	switch {
	case d.sentSeven || marked:
		changed = stripHeaders(p["headers"], requestCredentials...) || changed
	case d.sentCredential || cred:
		changed = stripHeaders(p["headers"], requestCookies...) || changed
	}
	return changed
}

type associatedDrop struct {
	seven, credential         bool
	sentSeven, sentCredential bool
}

func associatedSent(e map[string]any) bool {
	if _, hasLine := e["cookieLine"]; hasLine {
		return true
	}
	reasons, _ := e["blockedReasons"].([]any)
	for _, r := range reasons {
		if s, _ := r.(string); s == "" {
			return true
		}
	}
	return len(reasons) == 0
}

func (g *guard) filterAssociated(p map[string]any, field string) (bool, bool) {
	d := g.dropAssociated(p, field)
	return d.seven, d.credential
}

func (g *guard) dropAssociated(p map[string]any, field string) associatedDrop {
	var d associatedDrop
	list, ok := p[field].([]any)
	if !ok {
		return d
	}
	kept := make([]any, 0, len(list))
	for _, item := range list {
		e, _ := item.(map[string]any)
		c, _ := e["cookie"].(map[string]any)
		raw, hasLine := e["cookieLine"]
		line, isString := raw.(string)
		sent := associatedSent(e)
		if g.sevenCookie(c) || isString && g.sevenCookieLine(line) {
			d.seven = true
			d.sentSeven = d.sentSeven || sent
			continue
		}
		if credentialCookie(c) || hasLine && (!isString || credentialCookieLine(line)) {
			d.credential = true
			d.sentCredential = d.sentCredential || sent
			continue
		}
		kept = append(kept, item)
	}
	p[field] = kept
	return d
}

func (g *guard) responseEvent(m *message, data []byte) browserVerdict {
	return g.withParams(m, data, func(p map[string]any) (bool, bool, [][]byte) {
		id, _ := p["requestId"].(string)
		r, _ := p["response"].(map[string]any)
		u, _ := r["url"].(string)
		if g.o.Loaded(u) {
			g.markRequestLocked(m.SessionID, id)
		}
		if protect.CredentialURL(u) {
			g.credMarkLocked(m.SessionID, id)
		}
		if !g.requestMarkedLocked(m.SessionID, id) {
			if g.credMarkedLocked(m.SessionID, id) || g.credentialResponse(r) {
				return true, stripCookieResponse(r), nil
			}
			return true, false, nil
		}
		return true, stripResponse(r), nil
	})
}

func (g *guard) responseExtra(p map[string]any, marked, cred bool) bool {
	s1, c1 := g.filterAssociated(p, "blockedCookies")
	s2, c2 := g.filterAssociated(p, "exemptedCookies")
	changed := s1 || c1 || s2 || c2
	if !marked && !cred && !g.credentialResponse(p) {
		return changed
	}
	changed = stripHeaders(p["headers"], "set-cookie", "set-cookie2") || changed
	changed = stripHeaderLines(p, "headersText", "set-cookie", "set-cookie2") || changed
	for _, k := range []string{"blockedCookies", "exemptedCookies"} {
		if _, ok := p[k]; ok {
			delete(p, k)
			changed = true
		}
	}
	return changed
}

func pausedIDs(method string, p map[string]any) (string, string) {
	rid, _ := p["requestId"].(string)
	if method == "Network.requestIntercepted" {
		iid, _ := p["interceptionId"].(string)
		return iid, rid
	}
	nid, _ := p["networkId"].(string)
	return rid, nid
}

func (g *guard) pausedEvent(m *message, data []byte) browserVerdict {
	return g.withParams(m, data, func(p map[string]any) (bool, bool, [][]byte) {
		id, other := pausedIDs(m.Method, p)
		g.linkPauseLocked(m.SessionID, id, other)
		req, _ := p["request"].(map[string]any)
		u, _ := req["url"].(string)
		if msg, ok := g.worldPauseLocked(m, p); ok {
			return false, false, [][]byte{msg}
		}
		if g.o.Loaded(u) {
			g.dropHandedLocked(requestKey{m.SessionID, id})
			g.markRequestLocked(m.SessionID, id)
			g.markRequestLocked(m.SessionID, other)
			return false, false, g.settlePausedLocked(m, p, id)
		}
		g.handOutLocked(requestKey{m.SessionID, id}, u)
		if g.requestMarkedLocked(m.SessionID, other) || g.namesProtectedLocked(p["responseHeaders"]) {
			g.markRequestLocked(m.SessionID, id)
			g.markRequestLocked(m.SessionID, other)
		}
		if protect.CredentialURL(u) || g.credMarkedLocked(m.SessionID, other) {
			g.credMarkLocked(m.SessionID, id)
			g.credMarkLocked(m.SessionID, other)
		}
		if !g.requestMarkedLocked(m.SessionID, id) {
			if !g.credMarkedLocked(m.SessionID, id) && !g.credentialSetCookie(p["responseHeaders"]) {
				return true, false, nil
			}
			changed := stripHeaderList(p, "responseHeaders", responseCookies...)
			changed = stripHeaders(p["responseHeaders"], responseCookies...) || changed
			changed = stripHeaders(req["headers"], requestCookies...) || changed
			return true, changed, nil
		}
		changed := stripHeaderList(p, "responseHeaders", "set-cookie", "set-cookie2")
		changed = stripHeaders(p["responseHeaders"], "set-cookie", "set-cookie2") || changed
		changed = stripHeaders(req["headers"], requestCredentials...) || changed
		return true, changed, nil
	})
}

func (g *guard) noteContinueLocked(k callKey, c *command) {
	if !continueOK[c.method] {
		return
	}
	for key := range requestKeys {
		if id := c.str(key); id != "" {
			req := requestKey{c.session, id}
			g.continues[k] = handedPause{req, g.handed[req]}
		}
	}
}

func (g *guard) continuedLocked(k callKey, failed bool) {
	h, ok := g.continues[k]
	if !ok {
		return
	}
	delete(g.continues, k)
	if !failed && g.handed[h.req] == h.pause {
		g.dropHandedLocked(h.req)
	}
}

func (g *guard) settlePausedLocked(m *message, p map[string]any, id string) [][]byte {
	defaultAuth := map[string]any{"response": "Default"}
	document := p["resourceType"] == "Document"
	idKey := g.pauseLinks[requestKey{m.SessionID, id}]
	owned := g.clientOwnedLocked(idKey.session, idKey.request)
	if owned {
		defaultAuth = map[string]any{"response": "CancelAuth"}
	}
	var method string
	frameID, _ := p["frameId"].(string)
	targetID := g.worldTargetLocked(m.SessionID)
	params := map[string]any{"requestId": id}
	switch m.Method {
	case "Network.requestIntercepted":
		g.logf("cdp: settled an intercepted request into a protected origin without showing it to the page target=%s session=%s frame=%s", targetID, m.SessionID, frameID)
		method = "Network.continueInterceptedRequest"
		params = map[string]any{"interceptionId": id}
		if _, ok := p["authChallenge"]; ok {
			params["authChallengeResponse"] = defaultAuth
		} else if document || owned {
			params["errorReason"] = "BlockedByClient"
		}
	case "Fetch.authRequired":
		g.logf("cdp: answered an auth challenge from a protected origin without showing it to the page target=%s session=%s frame=%s", targetID, m.SessionID, frameID)
		method = "Fetch.continueWithAuth"
		params["authChallengeResponse"] = defaultAuth
	default:
		if document || owned {
			g.logf("cdp: failed a document request into a protected origin that a page session paused target=%s session=%s frame=%s", targetID, m.SessionID, frameID)
			method = "Fetch.failRequest"
			params["errorReason"] = "BlockedByClient"
		} else {
			g.logf("cdp: continued a request into a protected origin without showing it to the page target=%s session=%s frame=%s", targetID, m.SessionID, frameID)
			method = "Fetch.continueRequest"
		}
	}
	var send [][]byte
	if document && params["errorReason"] == "BlockedByClient" {
		send = g.blockChildLocked(targetID, frameID)
	}
	msg, _ := g.newCallLocked(m.SessionID, method, params, false)
	return append(send, msg)
}

type handedPause struct {
	req   requestKey
	pause int
}

func (g *guard) dropHandedLocked(k requestKey) {
	delete(g.handed, k)
	delete(g.pauseURLs, k)
}

func (g *guard) handOutLocked(k requestKey, url string) {
	if k.request == "" {
		return
	}
	g.pauses++
	g.handed[k] = g.pauses
	g.pauseURLs[k] = url
	g.handedOrder = append(g.handedOrder, handedPause{k, g.pauses})
	for len(g.handedOrder) > maxSettled {
		if old := g.handedOrder[0]; g.handed[old.req] == old.pause {
			g.dropHandedLocked(old.req)
		}
		g.handedOrder = g.handedOrder[1:]
	}
}

func (g *guard) namesProtectedLocked(headers any) bool {
	var values []string
	switch h := headers.(type) {
	case []any:
		for _, item := range h {
			e, _ := item.(map[string]any)
			if v, ok := e["value"].(string); ok {
				values = append(values, v)
			}
		}
	case map[string]any:
		for _, v := range h {
			if s, ok := v.(string); ok {
				values = append(values, s)
			}
		}
	}
	for _, v := range values {
		if _, cut := g.cutEmbedded(v); cut || g.cutWhole(v) {
			return true
		}
	}
	return false
}

func (g *guard) cutWhole(v string) bool {
	_, ok := g.cut(v)
	return ok
}
