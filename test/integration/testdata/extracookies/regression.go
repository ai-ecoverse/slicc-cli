package cdp

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/ai-ecoverse/slicc-cli/internal/protect"
)

const (
	extraCookiesBase  = "http://ordinary.guard.test:7002"
	extraCookiesSeven = "http://seven.guard.test:7002"
	extraCookiesAuth  = "Bearer ordinary"
	extraCookiesProxy = "Basic b3JkaW5hcnk="
)

func extraCookiesGuard(t *testing.T) *guard {
	t.Helper()
	g := newGuard(protect.MustNew([]string{"http://127.0.0.1:7001", extraCookiesSeven, "http://seven.oopif.test:7002"}), t.Logf)
	page := map[string]any{"targetId": "P", "type": "page", "url": extraCookiesBase + "/blank?n=t", "attached": true}
	g.fromBrowser(encode(map[string]any{"method": "Target.targetCreated", "params": map[string]any{"targetInfo": page}}))
	g.fromBrowser(encode(map[string]any{"method": "Target.attachedToTarget", "params": map[string]any{"sessionId": "S", "waitingForDebugger": false, "targetInfo": page}}))
	g.mu.Lock()
	defer g.mu.Unlock()
	g.navTargets["P"] = &navTarget{target: "P", session: "NAV", done: true, fetchArmed: true}
	if tg := g.targets["P"]; tg == nil || tg.protected {
		t.Fatal("setup: the ordinary page is missing or protected")
	}
	if s := g.sessions["S"]; s == nil || s.refused {
		t.Fatal("setup: the ordinary page's session is missing or refused")
	}
	return g
}

func extraCookiesKey(name, domain, site string) string {
	if site == "" {
		return name + "@" + domain
	}
	return name + "@" + domain + "#" + site
}

func extraCookiesOrdinaryKey(name string) string {
	return extraCookiesKey(name, "ordinary.guard.test", "")
}

func extraCookiesMarker(key string) string {
	return "m-" + key
}

func extraCookiesEntryIn(name, domain, site string, reasons []any) map[string]any {
	if reasons == nil {
		reasons = []any{}
	}
	c := map[string]any{"name": name, "value": extraCookiesMarker(extraCookiesKey(name, domain, site)), "domain": domain, "path": "/", "httpOnly": true, "secure": false, "session": true, "sameSite": "Lax", "priority": "Medium", "sourceScheme": "NonSecure", "sourcePort": 7002}
	if site != "" {
		c["partitionKey"] = map[string]any{"topLevelSite": site, "hasCrossSiteAncestor": false}
	}
	return map[string]any{"cookie": c, "blockedReasons": reasons}
}

func extraCookiesEntry(name, domain string, reasons ...any) map[string]any {
	return extraCookiesEntryIn(name, domain, "", reasons)
}

func extraCookiesPartitioned(name, domain, site string, reasons ...any) map[string]any {
	return extraCookiesEntryIn(name, domain, site, reasons)
}

func extraCookiesOrdinary() map[string]any {
	return extraCookiesEntry("response-t", "ordinary.guard.test")
}

func extraCookiesEntryKey(e map[string]any) (string, string) {
	c, _ := e["cookie"].(map[string]any)
	if c == nil {
		return "", ""
	}
	name, _ := c["name"].(string)
	domain, _ := c["domain"].(string)
	value, _ := c["value"].(string)
	site := ""
	switch pk := c["partitionKey"].(type) {
	case string:
		site = pk
	case map[string]any:
		site, _ = pk["topLevelSite"].(string)
	}
	return extraCookiesKey(name, domain, site), value
}

func extraCookiesLine(entries []any) string {
	var pairs []string
	for _, item := range entries {
		e, _ := item.(map[string]any)
		reasons, isList := e["blockedReasons"].([]any)
		c, _ := e["cookie"].(map[string]any)
		if c == nil || !isList || len(reasons) != 0 {
			continue
		}
		name, _ := c["name"].(string)
		value, _ := c["value"].(string)
		pairs = append(pairs, name+"="+value)
	}
	return strings.Join(pairs, "; ")
}

type extraCookiesSeen struct {
	found  bool
	line   string
	header map[string]any
	names  []string
	values []string
}

func extraCookiesCollect(t *testing.T, seen *extraCookiesSeen, out ...[]byte) {
	t.Helper()
	for _, raw := range out {
		if raw == nil {
			continue
		}
		var m struct {
			Method string `json:"method"`
			Params struct {
				Headers    map[string]any   `json:"headers"`
				Associated []map[string]any `json:"associatedCookies"`
			} `json:"params"`
		}
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatalf("the guard sent bytes that aren't JSON: %v", err)
		}
		if m.Method != requestExtraInfo {
			continue
		}
		if seen.found {
			t.Fatal("the page got the request extra-info twice")
		}
		seen.found = true
		seen.header = m.Params.Headers
		for _, e := range m.Params.Associated {
			key, value := extraCookiesEntryKey(e)
			seen.names = append(seen.names, key)
			seen.values = append(seen.values, value)
		}
	}
}

func extraCookiesSend(t *testing.T, g *guard, seen *extraCookiesSeen, m map[string]any) browserVerdict {
	t.Helper()
	v := g.fromBrowser(encode(m))
	extraCookiesCollect(t, seen, v.forward)
	extraCookiesCollect(t, seen, v.page...)
	return v
}

func extraCookiesRequest(url string) map[string]any {
	return map[string]any{"method": "Network.requestWillBeSent", "sessionId": "S", "params": map[string]any{
		"requestId": "R1", "loaderId": "L", "documentURL": extraCookiesBase + "/blank?n=t", "frameId": "P", "type": "Fetch",
		"request":   map[string]any{"url": url, "method": "GET", "headers": map[string]any{"Accept": "*/*"}},
		"initiator": map[string]any{"type": "script", "stack": map[string]any{"callFrames": []any{map[string]any{"functionName": "", "scriptId": "5", "url": "", "lineNumber": 0, "columnNumber": 0}}}},
	}}
}

func extraCookiesExtra(seen *extraCookiesSeen, id any, entries []any, lower bool) map[string]any {
	seen.line = extraCookiesLine(entries)
	names := []string{"Cookie", "Authorization", "Proxy-Authorization"}
	if lower {
		names = []string{"cookie", "authorization", "proxy-authorization"}
	}
	p := map[string]any{
		"headers":             map[string]any{"Accept": "*/*", names[0]: seen.line, names[1]: extraCookiesAuth, names[2]: extraCookiesProxy, "Host": "ordinary.guard.test:7002"},
		"connectTiming":       map[string]any{"requestTime": 1.5},
		"clientSecurityState": map[string]any{"initiatorIsSecureContext": true, "initiatorIPAddressSpace": "Local", "privateNetworkRequestPolicy": "PermissionWarn"},
	}
	if id != nil {
		p["requestId"] = id
	}
	if entries != nil {
		p["associatedCookies"] = entries
	}
	return map[string]any{"method": requestExtraInfo, "sessionId": "S", "params": p}
}

func extraCookiesSettle(t *testing.T, g *guard, seen *extraCookiesSeen, url string) {
	t.Helper()
	extraCookiesSend(t, g, seen, map[string]any{"method": "Network.responseReceivedExtraInfo", "sessionId": "S", "params": map[string]any{"requestId": "R1", "statusCode": 200, "headers": map[string]any{"content-type": "application/json"}, "blockedCookies": []any{}}})
	extraCookiesSend(t, g, seen, map[string]any{"method": "Network.responseReceived", "sessionId": "S", "params": map[string]any{"requestId": "R1", "loaderId": "L", "frameId": "P", "type": "Fetch", "response": map[string]any{"url": url, "status": 200, "headers": map[string]any{"content-type": "application/json"}}}})
	extraCookiesSend(t, g, seen, map[string]any{"method": "Network.loadingFinished", "sessionId": "S", "params": map[string]any{"requestId": "R1", "encodedDataLength": 10}})
}

func extraCookiesFlow(t *testing.T, g *guard, url string, entries []any, extraFirst bool) extraCookiesSeen {
	t.Helper()
	var seen extraCookiesSeen
	if extraFirst {
		extraCookiesSend(t, g, &seen, extraCookiesExtra(&seen, "R1", entries, true))
		extraCookiesSend(t, g, &seen, extraCookiesRequest(url))
	} else {
		extraCookiesSend(t, g, &seen, extraCookiesRequest(url))
		extraCookiesSend(t, g, &seen, extraCookiesExtra(&seen, "R1", entries, false))
	}
	extraCookiesSettle(t, g, &seen, url)
	if !seen.found {
		t.Fatal("the page never got the request extra-info")
	}
	return seen
}

func extraCookiesHeader(t *testing.T, h map[string]any, name string, want bool, value string) {
	t.Helper()
	var found []any
	for k, v := range h {
		if strings.EqualFold(k, name) {
			found = append(found, v)
		}
	}
	switch {
	case !want && len(found) != 0:
		t.Errorf("%s header: %d left (%v), want none", name, len(found), found)
	case want && (len(found) != 1 || found[0] != value):
		t.Errorf("%s header: %v, want exactly %q", name, found, value)
	}
}

func extraCookiesWant(t *testing.T, seen extraCookiesSeen, cookie, auth bool, names []string) {
	t.Helper()
	if seen.line == "" {
		t.Fatal("setup: the request extra-info carried an empty Cookie header")
	}
	extraCookiesHeader(t, seen.header, "Cookie", cookie, seen.line)
	extraCookiesHeader(t, seen.header, "Authorization", auth, extraCookiesAuth)
	extraCookiesHeader(t, seen.header, "Proxy-Authorization", auth, extraCookiesProxy)
	extraCookiesHeader(t, seen.header, "Host", true, "ordinary.guard.test:7002")
	if !slices.Equal(seen.names, names) {
		t.Errorf("associatedCookies: %q, want %q", seen.names, names)
	}
	for i, key := range seen.names {
		if seen.values[i] != extraCookiesMarker(key) {
			t.Errorf("associatedCookies entry %q carries the value of another cookie: %q", key, seen.values[i])
		}
	}
}

type extraCookiesRow struct {
	name         string
	url          string
	entries      []any
	cookie, auth bool
	names        []string
}

func extraCookiesRows() []extraCookiesRow {
	ord := extraCookiesOrdinary
	e := extraCookiesEntry
	ok := extraCookiesOrdinaryKey
	k := extraCookiesKey
	return []extraCookiesRow{
		{"protected-first/seven-host-sent", extraCookiesBase + "/ordinary-cookie?n=t", []any{ord(), e("canary-t", "seven.guard.test")}, false, false, []string{ok("response-t")}},
		{"protected-first/seven-parent-sent", extraCookiesBase + "/ordinary-cookie?n=t", []any{ord(), e("shared", ".guard.test")}, false, false, []string{ok("response-t")}},
		{"protected-first/seven-bare-parent-sent", extraCookiesBase + "/ordinary-cookie?n=t", []any{ord(), e("shared", "guard.test")}, false, false, []string{ok("response-t")}},
		{"protected-first/vault-sent", extraCookiesBase + "/ordinary-cookie?n=t", []any{ord(), e("v", "vault.sliccy.ai")}, false, false, []string{ok("response-t")}},
		{"protected-first/sliccy-apex-sent", extraCookiesBase + "/ordinary-cookie?n=t", []any{ord(), e("b", ".sliccy.ai")}, false, false, []string{ok("response-t")}},
		{"protected-first/seven-exempted-sent", extraCookiesBase + "/ordinary-cookie?n=t", []any{ord(), func() map[string]any { x := e("x", ".guard.test"); x["exemptionReason"] = "TPCDHeuristics"; return x }()}, false, false, []string{ok("response-t")}},
		{"protected-first/seven-sent-then-blocked", extraCookiesBase + "/ordinary-cookie?n=t", []any{ord(), e("a", ".guard.test"), e("b", "seven.guard.test", "DomainMismatch")}, false, false, []string{ok("response-t")}},
		{"protected-first/seven-blocked-then-sent", extraCookiesBase + "/ordinary-cookie?n=t", []any{ord(), e("b", "seven.guard.test", "DomainMismatch"), e("a", ".guard.test")}, false, false, []string{ok("response-t")}},
		{"protected-first/seven-missing-reasons", extraCookiesBase + "/ordinary-cookie?n=t", []any{ord(), func() map[string]any { x := e("x", "seven.guard.test"); delete(x, "blockedReasons"); return x }()}, false, false, []string{ok("response-t")}},
		{"protected-first/seven-reasons-not-a-list", extraCookiesBase + "/ordinary-cookie?n=t", []any{ord(), func() map[string]any {
			x := e("x", "seven.guard.test")
			x["blockedReasons"] = "DomainMismatch"
			return x
		}()}, false, false, []string{ok("response-t")}},
		{"protected-first/seven-empty-reason", extraCookiesBase + "/ordinary-cookie?n=t", []any{ord(), e("x", "seven.guard.test", "")}, false, false, []string{ok("response-t")}},
		{"protected-first/seven-non-string-reason", extraCookiesBase + "/ordinary-cookie?n=t", []any{ord(), e("x", "seven.guard.test", "DomainMismatch", 7)}, false, false, []string{ok("response-t")}},
		{"protected-first/seven-line-blocked", extraCookiesBase + "/ordinary-cookie?n=t", []any{ord(), map[string]any{"cookieLine": "x=1; Domain=seven.guard.test", "blockedReasons": []any{"DomainMismatch"}}}, false, false, []string{ok("response-t")}},
		{"protected-first/ambiguous-line-blocked", extraCookiesBase + "/ordinary-cookie?n=t", []any{ord(), map[string]any{"cookieLine": 5, "blockedReasons": []any{"DomainMismatch"}}}, false, true, []string{ok("response-t")}},
		{"protected-first/seven-url", extraCookiesSeven + "/x", []any{ord()}, false, false, []string{ok("response-t")}},
		{"protected-first/seven-url-blocked-seven", extraCookiesSeven + "/x", []any{ord(), e("b", "seven.guard.test", "DomainMismatch")}, false, false, []string{ok("response-t")}},
		{"ordinary/seven-host-blocked", extraCookiesBase + "/ordinary-cookie?n=t", []any{ord(), e("canary-t", "seven.guard.test", "DomainMismatch"), e("del", "seven.guard.test", "DomainMismatch")}, true, true, []string{ok("response-t")}},
		{"ordinary/seven-parent-blocked", extraCookiesBase + "/ordinary-cookie?n=t", []any{ord(), e("shared", ".guard.test", "SameSiteStrict")}, true, true, []string{ok("response-t")}},
		{"ordinary/vault-blocked", extraCookiesBase + "/ordinary-cookie?n=t", []any{ord(), e("v", ".sliccy.ai", "SameSiteLax", "SecureOnly")}, true, true, []string{ok("response-t")}},
		{"ordinary/idp-host-sent", extraCookiesBase + "/ordinary-cookie?n=t", []any{ord(), e("ims", "ims-na1.adobelogin.com")}, true, true, []string{ok("response-t"), k("ims", "ims-na1.adobelogin.com", "")}},
		{"ordinary/idp-parent-sent", extraCookiesBase + "/ordinary-cookie?n=t", []any{ord(), e("ims", ".adobelogin.com")}, true, true, []string{ok("response-t"), k("ims", ".adobelogin.com", "")}},
		{"ordinary/idp-sent-then-blocked", extraCookiesBase + "/ordinary-cookie?n=t", []any{ord(), e("a", ".adobelogin.com"), e("b", "ims-na1.adobelogin.com", "DomainMismatch")}, true, true, []string{ok("response-t"), k("a", ".adobelogin.com", ""), k("b", "ims-na1.adobelogin.com", "")}},
		{"ordinary/idp-host-blocked", extraCookiesBase + "/ordinary-cookie?n=t", []any{ord(), e("ims", "ims-na1.adobelogin.com", "DomainMismatch")}, true, true, []string{ok("response-t"), k("ims", "ims-na1.adobelogin.com", "")}},
		{"ordinary/no-protected-cookie", extraCookiesBase + "/ordinary-cookie?n=t", []any{ord(), e("keep-t", "ordinary.guard.test")}, true, true, []string{ok("response-t"), ok("keep-t")}},
	}
}

func TestExtraCookiesUnknown(t *testing.T) {
	blocked := func() []any {
		return []any{extraCookiesOrdinary(), extraCookiesEntry("b", "seven.guard.test", "DomainMismatch")}
	}
	ok := extraCookiesOrdinaryKey("response-t")
	t.Run("protected-first/no-request-id", func(t *testing.T) {
		g := extraCookiesGuard(t)
		var seen extraCookiesSeen
		extraCookiesSend(t, g, &seen, extraCookiesExtra(&seen, nil, blocked(), false))
		if !seen.found {
			t.Fatal("the page never got the request extra-info")
		}
		extraCookiesWant(t, seen, false, false, []string{ok})
	})
	t.Run("protected-first/expired", func(t *testing.T) {
		g := extraCookiesGuard(t)
		var seen extraCookiesSeen
		v := extraCookiesSend(t, g, &seen, extraCookiesExtra(&seen, "R9", blocked(), true))
		if seen.found || len(v.extra) != 1 {
			t.Fatalf("an extra-info without its request was not held: found=%v held=%d", seen.found, len(v.extra))
		}
		page, _ := g.expireExtras(v.extra[0])
		extraCookiesCollect(t, &seen, page...)
		if !seen.found {
			t.Fatal("the page never got the expired extra-info")
		}
		extraCookiesWant(t, seen, false, false, []string{ok})
	})
}

func TestExtraCookies(t *testing.T) {
	for _, r := range extraCookiesRows() {
		for _, order := range []string{"request-first", "extra-first"} {
			t.Run(r.name+"/"+order, func(t *testing.T) {
				var entries []any
				raw, _ := json.Marshal(r.entries)
				_ = json.Unmarshal(raw, &entries)
				g := extraCookiesGuard(t)
				seen := extraCookiesFlow(t, g, r.url, entries, order == "extra-first")
				extraCookiesWant(t, seen, r.cookie, r.auth, r.names)
			})
		}
	}
}

func extraCookiesCommand(t *testing.T, g *guard, seen *extraCookiesSeen, id int64, method string, params map[string]any, result func() map[string]any) {
	t.Helper()
	c, n, ok := parseCommand(encode(map[string]any{"id": id, "sessionId": "S", "method": method, "params": params}))
	v := g.fromCommand(c, n, ok)
	if v.reply != nil {
		t.Fatalf("%s was answered by the guard: %s", method, v.reply)
	}
	if v.forward == nil {
		t.Fatalf("%s was not forwarded: %+v", method, v)
	}
	var sent struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(v.forward, &sent); err != nil {
		t.Fatal(err)
	}
	r := extraCookiesSend(t, g, seen, map[string]any{"id": sent.ID, "sessionId": "S", "result": result()})
	if r.forward == nil && len(r.page) == 0 {
		t.Fatalf("the answer to %s never reached the page", method)
	}
}

func TestExtraCookiesHarnessSequence(t *testing.T) {
	seeded := func() []any {
		return []any{
			extraCookiesEntry("canary-t", "ordinary.guard.test"), extraCookiesEntry("del", "ordinary.guard.test"),
			extraCookiesEntry("ordinary-t", "ordinary.guard.test"), extraCookiesEntry("batch-t", "ordinary.guard.test"),
			extraCookiesOrdinary(), extraCookiesEntry("keep-t", "ordinary.guard.test"),
			extraCookiesPartitioned("part-t", "ordinary.guard.test", "http://cross.test"),
			extraCookiesEntry("canary-t", "seven.guard.test", "DomainMismatch"), extraCookiesEntry("del", "seven.guard.test", "DomainMismatch"),
			extraCookiesPartitioned("part-t", "ordinary.guard.test", "http://guard.test", "ThirdPartyPhaseout"),
		}
	}
	jar := func() map[string]any {
		return map[string]any{"cookies": []any{
			map[string]any{"name": "response-t", "value": "t", "domain": "ordinary.guard.test", "path": "/", "httpOnly": true},
			map[string]any{"name": "canary-t", "value": "t", "domain": "seven.guard.test", "path": "/"},
		}}
	}
	empty := func() map[string]any { return map[string]any{} }
	for _, order := range []string{"request-first", "extra-first"} {
		t.Run("ordinary/"+order, func(t *testing.T) {
			g := extraCookiesGuard(t)
			var seen extraCookiesSeen
			extraCookiesCommand(t, g, &seen, 1, "Network.setCookie", map[string]any{"name": "ordinary-t", "value": "t", "url": extraCookiesBase + "/", "httpOnly": true, "path": "/"}, func() map[string]any { return map[string]any{"success": true} })
			extraCookiesCommand(t, g, &seen, 2, "Network.setCookies", map[string]any{"cookies": []any{map[string]any{"name": "batch-t", "value": "t", "url": extraCookiesBase + "/", "httpOnly": true, "path": "/"}}}, empty)
			extraCookiesCommand(t, g, &seen, 3, "Runtime.evaluate", map[string]any{"expression": "fetch(\"" + extraCookiesBase + "/ordinary-cookie?n=t\").then(r=>r.json())", "awaitPromise": true, "returnByValue": true}, func() map[string]any {
				return map[string]any{"result": map[string]any{"type": "object", "value": map[string]any{"ordinary": true, "batch": true}}}
			})
			extraCookiesCommand(t, g, &seen, 6, "Network.getCookies", map[string]any{"urls": []any{extraCookiesBase + "/"}}, jar)
			extraCookiesCommand(t, g, &seen, 7, "Network.getAllCookies", map[string]any{}, jar)
			extraCookiesCommand(t, g, &seen, 8, "Network.deleteCookies", map[string]any{"name": "ordinary-t", "url": extraCookiesBase + "/"}, empty)
			got := extraCookiesFlow(t, g, extraCookiesBase+"/ordinary-cookie?n=t&inspect=before", seeded(), order == "extra-first")
			ok := extraCookiesOrdinaryKey
			extraCookiesWant(t, got, true, true, []string{ok("canary-t"), ok("del"), ok("ordinary-t"), ok("batch-t"), ok("response-t"), ok("keep-t"), "part-t@ordinary.guard.test#http://cross.test"})
		})
	}
}
