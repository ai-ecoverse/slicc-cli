package cdp

import (
	"strings"

	"github.com/ai-ecoverse/slicc-cli/internal/protect"
	"golang.org/x/net/http/httpguts"
)

func redactURL(raw string) string {
	return protect.Redact(raw)
}

func (g *guard) siteProtected(site string) bool {
	return g.o.Site(site)
}

func (g *guard) sevenCookie(c map[string]any) bool {
	if c == nil {
		return false
	}
	if d, _ := c["domain"].(string); g.o.CookieDomain(d) {
		return true
	}
	return g.sevenPartition(c)
}

func (g *guard) sevenPartition(c map[string]any) bool {
	switch pk := c["partitionKey"].(type) {
	case string:
		return g.siteProtected(pk)
	case map[string]any:
		site, _ := pk["topLevelSite"].(string)
		return g.siteProtected(site)
	}
	return false
}

func partitionSite(pk any) (string, bool) {
	if m, ok := pk.(map[string]any); ok {
		pk = m["topLevelSite"]
	}
	site, _ := pk.(string)
	s := protect.Scheme(site)
	return site, s == "http" || s == "https"
}

func partitionUnclassified(m map[string]any, opaqueKey, key string) bool {
	if opaque, has := m[opaqueKey]; has && opaque != false {
		return true
	}
	pk := m[key]
	if pk == nil {
		return false
	}
	_, ok := partitionSite(pk)
	return !ok
}

func (g *guard) readCookieScope(c map[string]any) (protected, unclassified bool) {
	d, _ := c["domain"].(string)
	host, ok := cookieHost(d)
	return ok && g.o.CookieDomain(host) || g.sevenPartition(c), !ok || partitionUnclassified(c, "partitionKeyOpaque", "partitionKey")
}

func (g *guard) filterCookies(v any) any {

	list, ok := v.([]any)
	if !ok {
		return []any{}
	}
	kept := make([]any, 0, len(list))
	for _, item := range list {
		c, ok := item.(map[string]any)
		protected, unknown := g.readCookieScope(c)
		if !ok || protected || unknown {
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
		if u != "" && id != "" {
			k := requestKey{m.SessionID, id}
			g.noteURLLocked(k)
			if m.Method == "Network.webSocketCreated" {
				g.urlSeen[k].source = observedWebSocket
				if g.o.HostOnlyCookie(protect.Host(u)) {
					g.urlSeen[k].source = observedCookieSocket
				}
			}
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
		e := g.observedRequestLocked(requestKey{m.SessionID, id})
		blind := e.source < observedWebSocket
		if req, _ := p["request"].(map[string]any); req != nil {
			if blind {
				changed = stripHeaders(req, "headers", requestCredentials...)
			} else if e.withholdCookie() || setCookieAmbiguous(req["headers"]) {
				changed = stripHeaders(req, "headers", requestCookies...)
			}
		}
		if r, _ := p["response"].(map[string]any); r != nil {
			if !blind {
				changed = g.stripRecordedCookie(r, e) || changed
			}
			if blind {
				changed = stripResponse(r) || changed
			} else if g.responseGuarded(r) {
				changed = stripCookieResponse(r) || changed
			}
		}
		return true, changed, nil
	})
}

var (
	requestCookies  = []string{"cookie"}
	responseCookies = []string{"set-cookie", "set-cookie2"}
)

func (g *guard) stripRecordedCookie(r map[string]any, e requestEvidence) bool {
	_, headers := r["requestHeaders"]
	_, text := r["requestHeadersText"]
	if !headers && !text {
		return false
	}
	url, _ := r["url"].(string)
	if !e.withholdCookie() && !g.o.HostOnlyCookie(protect.Host(url)) {
		return false
	}
	changed := stripHeaders(r, "requestHeaders", requestCookies...)
	return stripHeaderLines(r, "requestHeadersText", requestCookies...) || changed
}

func stripCookieResponse(r map[string]any) bool {
	if responseCookiesMatch(r, cookieLineAmbiguous) {
		return stripResponseFields(r, requestCookies...)
	}
	return stripResponseFields(r)
}

func setCookieValueMatch(value string, bad func(string) bool) bool {
	for _, line := range strings.Split(value, "\n") {
		if bad(line) {
			return true
		}
	}
	return false
}

func setCookieMatch(headers any, bad func(string) bool) bool {
	switch h := headers.(type) {
	case map[string]any:
		for k, v := range h {
			s, ok := v.(string)
			for _, n := range responseCookies {
				if strings.EqualFold(k, n) && (!ok || setCookieValueMatch(s, bad)) {
					return true
				}
			}
		}
	case []any:
		for _, item := range h {
			e, _ := item.(map[string]any)
			n, _ := e["name"].(string)
			s, ok := e["value"].(string)
			if !httpguts.ValidHeaderFieldName(n) {
				return true
			}
			for _, want := range responseCookies {
				if strings.EqualFold(n, want) && (!ok || setCookieValueMatch(s, bad)) {
					return true
				}
			}
		}
	default:
		return headers != nil
	}
	return false
}

func setCookieAmbiguous(headers any) bool {
	return setCookieMatch(headers, cookieLineAmbiguous)
}

func setCookieLinesMatch(p map[string]any, field string, bad func(string) bool) bool {
	text, ok := p[field].(string)
	if !ok {
		return p[field] != nil
	}
	lines := headerTextLines(text)
	for i, l := range lines {
		if !headerLineNamed(l.text, responseCookies) {
			continue
		}
		if headerFolded(l.text) || i+1 < len(lines) && headerFolded(lines[i+1].text) {
			return true
		}
		_, v, _ := strings.Cut(l.text, ":")
		if setCookieValueMatch(v, bad) {
			return true
		}
	}
	return false
}

func responseCookiesMatch(r map[string]any, bad func(string) bool) bool {
	return r != nil && (setCookieMatch(r["headers"], bad) || setCookieLinesMatch(r, "headersText", bad))
}

func (g *guard) cookieLineGuarded(line string) bool {
	return cookieLineAmbiguous(line) || g.sevenCookieLine(line)
}

func (g *guard) setCookieGuarded(headers any) bool {
	return setCookieMatch(headers, g.cookieLineGuarded)
}

func (g *guard) responseGuarded(r map[string]any) bool {
	return responseCookiesMatch(r, g.cookieLineGuarded)
}

var requestCredentials = []string{"cookie", "authorization", "proxy-authorization"}

func stripHeaders(p map[string]any, field string, names ...string) bool {
	if h, ok := p[field].(map[string]any); ok {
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

	list, ok := p[field].([]any)
	if !ok {
		_, present := p[field]
		delete(p, field)
		return present
	}
	kept := make([]any, 0, len(list))
	for _, item := range list {
		e, _ := item.(map[string]any)
		n, _ := e["name"].(string)
		drop := !httpguts.ValidHeaderFieldName(n)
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
	return stripResponseFields(r, requestCredentials...)
}

func stripResponseFields(r map[string]any, requestNames ...string) bool {
	changed := stripHeaders(r, "headers", responseCookies...)
	changed = stripHeaderLines(r, "headersText", responseCookies...) || changed
	if len(requestNames) != 0 {
		changed = stripHeaders(r, "requestHeaders", requestNames...) || changed
		changed = stripHeaderLines(r, "requestHeadersText", requestNames...) || changed
	}
	return changed
}

type headerTextLine struct {
	text, end string
}

func headerTextLines(text string) []headerTextLine {
	var out []headerTextLine
	start := 0
	for i := 0; i < len(text); i++ {
		c := text[i]
		if c != '\r' && c != '\n' {
			continue
		}
		end := text[i : i+1]
		if c == '\r' && i+1 < len(text) && text[i+1] == '\n' {
			end = "\r\n"
		}
		out = append(out, headerTextLine{text[start:i], end})
		i += len(end) - 1
		start = i + 1
	}
	return append(out, headerTextLine{text[start:], ""})
}

func headerFolded(line string) bool {
	return line != "" && (line[0] == ' ' || line[0] == '\t')
}

func headerLineNamed(line string, names []string) bool {
	name, _, found := strings.Cut(line, ":")
	if !found {
		return false
	}
	for _, n := range names {
		if strings.EqualFold(strings.TrimSpace(name), n) {
			return true
		}
	}
	return false
}

func stripHeaderLines(p map[string]any, field string, names ...string) bool {
	text, ok := p[field].(string)
	if !ok {
		_, present := p[field]
		delete(p, field)
		return present
	}
	lines := headerTextLines(text)
	var kept []headerTextLine
	dropping := false
	for _, l := range lines {
		dropping = headerLineNamed(l.text, names) || dropping && headerFolded(l.text)
		if !dropping {
			kept = append(kept, l)
		}
	}
	if len(kept) == len(lines) {
		return false
	}
	var b strings.Builder
	for i, l := range kept {
		if i > 0 {
			b.WriteString(kept[i-1].end)
		}
		b.WriteString(l.text)
	}
	p[field] = b.String()
	return true
}

func (g *guard) requestEvent(m *message, data []byte) browserVerdict {
	return g.withRecordedParams(m, data, func(p map[string]any, wait *int) (bool, bool, [][]byte) {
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
		if u != "" {
			g.noteURLLocked(requestKey{m.SessionID, id})
		}
		if !g.requestMarkedLocked(m.SessionID, id) {
			k := requestKey{m.SessionID, id}
			e := g.redirectEvidenceLocked(k, p, redirect, wait)
			changed := g.stripRecordedCookie(redirect, e) || world
			if !g.responseGuarded(redirect) {
				return true, changed, nil
			}
			if responseCookiesMatch(redirect, cookieLineAmbiguous) {
				changed = stripHeaders(req, "headers", requestCookies...) || changed
			}
			return true, stripCookieResponse(redirect) || changed, nil
		}
		changed := stripHeaders(req, "headers", requestCredentials...) || world
		return true, stripResponse(redirect) || changed, nil
	})
}

func (g *guard) redirectEvidenceLocked(k requestKey, p, redirect map[string]any, wait *int) requestEvidence {
	e := g.observedRequestLocked(k)
	promised := e.exchange || p["redirectHasExtraInfo"] == true
	if !promised && p["redirectHasExtraInfo"] == false {
		e.sent, e.overflow = 0, false
	}
	if redirect != nil && promised {
		*wait = e.missing(true)
		if k.request != "" {
			g.trackEvidenceLocked(k).nextHop()
		}
	}
	return e
}

func stripRequestExtra(p map[string]any, marked bool, d associatedDrop) bool {
	changed := d.seven || d.ambiguous
	switch {
	case d.sentSeven || marked:
		changed = stripHeaders(p, "headers", requestCredentials...) || changed
	case d.sentAmbiguous:
		changed = stripHeaders(p, "headers", requestCookies...) || changed
	}
	return changed
}

type associatedDrop struct {
	seven, sentSeven, ambiguous, sentAmbiguous bool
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
	return d.seven, d.ambiguous
}

func (g *guard) dropAssociated(p map[string]any, field string) associatedDrop {
	var d associatedDrop
	raw, present := p[field]
	if !present {
		return d
	}
	list, ok := raw.([]any)
	if !ok {
		p[field] = []any{}
		return associatedDrop{ambiguous: true, sentAmbiguous: true}
	}
	kept := make([]any, 0, len(list))
	for _, item := range list {
		e, _ := item.(map[string]any)
		rawCookie, hasCookie := e["cookie"]
		c, isCookie := rawCookie.(map[string]any)
		raw, hasLine := e["cookieLine"]
		line, isString := raw.(string)
		sent := associatedSent(e)
		protected, unknown := g.readCookieScope(c)
		if protected || isString && g.sevenCookieLine(line) {
			d.seven = true
			d.sentSeven = d.sentSeven || sent
			continue
		}
		if hasLine && (!isString || cookieLineAmbiguous(line)) {
			d.ambiguous = true
			d.sentAmbiguous = true
			continue
		}
		if !hasCookie && !hasLine || hasCookie && (!isCookie || unknown) {
			d.ambiguous = true
			d.sentAmbiguous = d.sentAmbiguous || sent
			continue
		}
		kept = append(kept, item)
	}
	p[field] = kept
	return d
}

func (g *guard) responseEvent(m *message, data []byte) browserVerdict {
	return g.withRecordedParams(m, data, func(p map[string]any, wait *int) (bool, bool, [][]byte) {
		id, _ := p["requestId"].(string)
		r, _ := p["response"].(map[string]any)
		u, _ := r["url"].(string)
		if g.o.Loaded(u) {
			g.markRequestLocked(m.SessionID, id)
		}
		if u != "" {
			g.noteURLLocked(requestKey{m.SessionID, id})
		}
		if !g.requestMarkedLocked(m.SessionID, id) {
			k := requestKey{m.SessionID, id}
			if e := g.urlSeen[k]; e != nil {
				if e.exchange {
					e.nextHop()
				}
				e.promised = p["hasExtraInfo"] == true
			}
			e := g.observedRequestLocked(k)
			*wait = e.missing(p["hasExtraInfo"] == true)
			changed := g.stripRecordedCookie(r, e)
			if g.responseGuarded(r) {
				return true, stripCookieResponse(r) || changed, nil
			}
			return true, changed, nil
		}
		return true, stripResponse(r), nil
	})
}

func (g *guard) responseExtra(p map[string]any, marked bool) bool {
	guardedPartition := g.partitionGuarded(p)
	s1, a1 := g.filterAssociated(p, "blockedCookies")
	s2, a2 := g.filterAssociated(p, "exemptedCookies")
	changed := s1 || a1 || s2 || a2
	if !marked && !g.responseGuarded(p) && !guardedPartition {
		return changed
	}
	changed = stripHeaders(p, "headers", "set-cookie", "set-cookie2") || changed
	changed = stripHeaderLines(p, "headersText", "set-cookie", "set-cookie2") || changed
	for _, k := range []string{"blockedCookies", "exemptedCookies"} {
		if _, ok := p[k]; ok {
			delete(p, k)
			changed = true
		}
	}
	return changed
}

func (g *guard) partitionGuarded(p map[string]any) bool {
	if partitionUnclassified(p, "cookiePartitionKeyOpaque", "cookiePartitionKey") {
		return true
	}
	site, _ := partitionSite(p["cookiePartitionKey"])
	if !g.siteProtected(site) {
		return false
	}
	key, _ := p["cookiePartitionKey"].(map[string]any)
	if key["hasCrossSiteAncestor"] != false {
		return true
	}
	for _, field := range []string{"blockedCookies", "exemptedCookies"} {
		if raw, present := p[field]; present {
			if list, ok := raw.([]any); !ok || len(list) != 0 {
				return true
			}
		}
	}
	return responseCookiesMatch(p, cookieLinePartitioned)
}

func (g *guard) earlyHintsEvent(m *message, data []byte) browserVerdict {
	return g.withParams(m, data, func(p map[string]any) (bool, bool, [][]byte) {
		id, _ := p["requestId"].(string)
		k := requestKey{m.SessionID, id}
		if g.requestMarkedLocked(k.session, k.request) || g.observedRequestLocked(k).source == 0 || g.setCookieGuarded(p["headers"]) {
			return true, stripHeaders(p, "headers", responseCookies...), nil
		}
		return true, false, nil
	})
}

func (g *guard) signedExchangeEvent(m *message, data []byte) browserVerdict {
	return g.withRecordedParams(m, data, func(p map[string]any, wait *int) (bool, bool, [][]byte) {
		id, _ := p["requestId"].(string)
		k := requestKey{m.SessionID, id}
		info, _ := p["info"].(map[string]any)
		outer, _ := info["outerResponse"].(map[string]any)
		header, _ := info["header"].(map[string]any)
		u, _ := outer["url"].(string)
		inner, _ := header["requestUrl"].(string)
		if g.o.Loaded(u) || g.o.Loaded(inner) {
			g.markRequestLocked(k.session, k.request)
		}
		if u != "" {
			g.noteURLLocked(k)
		}
		if g.requestMarkedLocked(k.session, k.request) {
			changed := stripResponse(outer)
			return true, stripHeaders(header, "responseHeaders", responseCookies...) || changed, nil
		}
		if id != "" && info["hasExtraInfo"] == true {
			g.trackEvidenceLocked(k).exchange = true
			*wait = g.observedRequestLocked(k).missing(true)
		}
		changed := g.stripRecordedCookie(outer, g.observedRequestLocked(k))
		if g.observedRequestLocked(k).source == 0 {
			changed = stripResponse(outer) || changed
		} else if g.responseGuarded(outer) {
			changed = stripCookieResponse(outer) || changed
		}
		if g.observedRequestLocked(k).source == 0 || g.setCookieGuarded(header["responseHeaders"]) {
			changed = stripHeaders(header, "responseHeaders", responseCookies...) || changed
		}
		return true, changed, nil
	})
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
	return g.withRecordedParams(m, data, func(p map[string]any, wait *int) (bool, bool, [][]byte) {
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
		g.noteDocumentPauseLocked(m.SessionID, id, p)
		if u != "" {
			g.noteURLLocked(requestKey{m.SessionID, other})
		}
		if g.requestMarkedLocked(m.SessionID, other) || g.namesProtectedLocked(p["responseHeaders"]) {
			g.markRequestLocked(m.SessionID, id)
			g.markRequestLocked(m.SessionID, other)
		}
		if !g.requestMarkedLocked(m.SessionID, id) {
			changed := g.stripPausedCookie(m, p, req, other, u, wait)
			if !g.setCookieGuarded(p["responseHeaders"]) {
				return true, changed, nil
			}
			if setCookieAmbiguous(p["responseHeaders"]) {
				changed = stripHeaders(req, "headers", requestCookies...) || changed
			}
			changed = stripHeaders(p, "responseHeaders", responseCookies...) || changed
			return true, changed, nil
		}
		changed := stripHeaders(p, "responseHeaders", responseCookies...)
		changed = stripHeaders(req, "headers", requestCredentials...) || changed
		return true, changed, nil
	})
}

func (g *guard) stripPausedCookie(m *message, p, req map[string]any, other, u string, wait *int) bool {
	_, status := p["responseStatusCode"]
	_, failed := p["responseErrorReason"]
	if m.Method == "Fetch.requestPaused" && (status || failed) {
		e := g.observedRequestLocked(requestKey{m.SessionID, other})
		*wait = e.missing(e.promised || e.exchange)
		if e.withholdCookie() || g.o.HostOnlyCookie(protect.Host(u)) {
			return stripHeaders(req, "headers", requestCookies...)
		}
	}
	return false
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
	if !failed {
		delete(g.recoveryPauses, h.req)
	}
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
	resourceType, _ := p["resourceType"].(string)
	fulfilled := m.Method == "Fetch.requestPaused" && g.fulfilledDocumentLocked(targetID, frameID, resourceType)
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
		if fulfilled {
			g.logf("cdp: failed a request into a protected origin from a document the client fulfilled target=%s session=%s frame=%s", targetID, m.SessionID, frameID)
			method = "Fetch.failRequest"
			params["errorReason"] = "BlockedByClient"
		} else if document || owned {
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
