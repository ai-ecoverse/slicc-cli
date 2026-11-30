package cdp

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/ai-ecoverse/slicc-cli/internal/protect"
)

const (
	extraCookiesBase  = "http://ordinary.guard.test:7002"
	extraCookiesSeven = "http://seven.guard.test:7002"
	extraCookiesLine  = "response-t=t; ordinary-t=t"
	extraCookiesAuth  = "Bearer ordinary"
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

func extraCookiesEntry(name, domain string, reasons ...any) map[string]any {
	if reasons == nil {
		reasons = []any{}
	}
	return map[string]any{
		"cookie":         map[string]any{"name": name, "value": "t", "domain": domain, "path": "/", "httpOnly": true, "secure": false, "session": true, "sameSite": "Lax", "priority": "Medium", "sourceScheme": "NonSecure", "sourcePort": 7002},
		"blockedReasons": reasons,
	}
}

func extraCookiesOrdinary() map[string]any {
	return extraCookiesEntry("response-t", "ordinary.guard.test")
}

type extraCookiesSeen struct {
	found  bool
	header map[string]any
	names  []string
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
			c, _ := e["cookie"].(map[string]any)
			name, _ := c["name"].(string)
			seen.names = append(seen.names, name)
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

func extraCookiesExtra(id any, entries []any) map[string]any {
	p := map[string]any{
		"headers":             map[string]any{"Accept": "*/*", "Cookie": extraCookiesLine, "Authorization": extraCookiesAuth, "Host": "ordinary.guard.test:7002"},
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
		extraCookiesSend(t, g, &seen, extraCookiesExtra("R1", entries))
		extraCookiesSend(t, g, &seen, extraCookiesRequest(url))
	} else {
		extraCookiesSend(t, g, &seen, extraCookiesRequest(url))
		extraCookiesSend(t, g, &seen, extraCookiesExtra("R1", entries))
	}
	extraCookiesSettle(t, g, &seen, url)
	if !seen.found {
		t.Fatal("the page never got the request extra-info")
	}
	return seen
}

func extraCookiesHeader(h map[string]any, name string) (string, bool) {
	v, ok := h[name].(string)
	return v, ok
}

func extraCookiesWant(t *testing.T, seen extraCookiesSeen, cookie, auth bool, names []string) {
	t.Helper()
	got, has := extraCookiesHeader(seen.header, "Cookie")
	if cookie != has || has && got != extraCookiesLine {
		t.Errorf("Cookie header: %q present=%v, want present=%v unchanged", got, has, cookie)
	}
	gotAuth, hasAuth := extraCookiesHeader(seen.header, "Authorization")
	if auth != hasAuth || hasAuth && gotAuth != extraCookiesAuth {
		t.Errorf("Authorization header: %q present=%v, want present=%v unchanged", gotAuth, hasAuth, auth)
	}
	if host, _ := extraCookiesHeader(seen.header, "Host"); host != "ordinary.guard.test:7002" {
		t.Errorf("Host header: %q", host)
	}
	if !slices.Equal(seen.names, names) {
		t.Errorf("associatedCookies: %q, want %q", seen.names, names)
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
	return []extraCookiesRow{
		{"protected-first/seven-host-sent", extraCookiesBase + "/ordinary-cookie?n=t", []any{ord(), e("canary-t", "seven.guard.test")}, false, false, []string{"response-t"}},
		{"protected-first/seven-parent-sent", extraCookiesBase + "/ordinary-cookie?n=t", []any{ord(), e("shared", ".guard.test")}, false, false, []string{"response-t"}},
		{"protected-first/seven-bare-parent-sent", extraCookiesBase + "/ordinary-cookie?n=t", []any{ord(), e("shared", "guard.test")}, false, false, []string{"response-t"}},
		{"protected-first/vault-sent", extraCookiesBase + "/ordinary-cookie?n=t", []any{ord(), e("v", "vault.sliccy.ai")}, false, false, []string{"response-t"}},
		{"protected-first/sliccy-apex-sent", extraCookiesBase + "/ordinary-cookie?n=t", []any{ord(), e("b", ".sliccy.ai")}, false, false, []string{"response-t"}},
		{"protected-first/seven-exempted-sent", extraCookiesBase + "/ordinary-cookie?n=t", []any{ord(), func() map[string]any { x := e("x", ".guard.test"); x["exemptionReason"] = "TPCDHeuristics"; return x }()}, false, false, []string{"response-t"}},
		{"protected-first/seven-sent-then-blocked", extraCookiesBase + "/ordinary-cookie?n=t", []any{ord(), e("a", ".guard.test"), e("b", "seven.guard.test", "DomainMismatch")}, false, false, []string{"response-t"}},
		{"protected-first/seven-blocked-then-sent", extraCookiesBase + "/ordinary-cookie?n=t", []any{ord(), e("b", "seven.guard.test", "DomainMismatch"), e("a", ".guard.test")}, false, false, []string{"response-t"}},
		{"protected-first/seven-missing-reasons", extraCookiesBase + "/ordinary-cookie?n=t", []any{ord(), func() map[string]any { x := e("x", "seven.guard.test"); delete(x, "blockedReasons"); return x }()}, false, false, []string{"response-t"}},
		{"protected-first/seven-reasons-not-a-list", extraCookiesBase + "/ordinary-cookie?n=t", []any{ord(), func() map[string]any {
			x := e("x", "seven.guard.test")
			x["blockedReasons"] = "DomainMismatch"
			return x
		}()}, false, false, []string{"response-t"}},
		{"protected-first/seven-empty-reason", extraCookiesBase + "/ordinary-cookie?n=t", []any{ord(), e("x", "seven.guard.test", "")}, false, false, []string{"response-t"}},
		{"protected-first/seven-non-string-reason", extraCookiesBase + "/ordinary-cookie?n=t", []any{ord(), e("x", "seven.guard.test", "DomainMismatch", 7)}, false, false, []string{"response-t"}},
		{"protected-first/seven-line-blocked", extraCookiesBase + "/ordinary-cookie?n=t", []any{ord(), map[string]any{"cookieLine": "x=1; Domain=seven.guard.test", "blockedReasons": []any{"DomainMismatch"}}}, false, false, []string{"response-t"}},
		{"protected-first/ambiguous-line-blocked", extraCookiesBase + "/ordinary-cookie?n=t", []any{ord(), map[string]any{"cookieLine": 5, "blockedReasons": []any{"DomainMismatch"}}}, false, true, []string{"response-t"}},
		{"protected-first/credential-sent", extraCookiesBase + "/ordinary-cookie?n=t", []any{ord(), e("ims", "ims-na1.adobelogin.com")}, false, true, []string{"response-t"}},
		{"protected-first/credential-parent-sent", extraCookiesBase + "/ordinary-cookie?n=t", []any{ord(), e("ims", ".adobelogin.com")}, false, true, []string{"response-t"}},
		{"protected-first/credential-sent-then-blocked", extraCookiesBase + "/ordinary-cookie?n=t", []any{ord(), e("a", ".adobelogin.com"), e("b", "ims-na1.adobelogin.com", "DomainMismatch")}, false, true, []string{"response-t"}},
		{"protected-first/seven-url", extraCookiesSeven + "/x", []any{ord()}, false, false, []string{"response-t"}},
		{"protected-first/seven-url-blocked-seven", extraCookiesSeven + "/x", []any{ord(), e("b", "seven.guard.test", "DomainMismatch")}, false, false, []string{"response-t"}},
		{"ordinary/seven-host-blocked", extraCookiesBase + "/ordinary-cookie?n=t", []any{ord(), e("canary-t", "seven.guard.test", "DomainMismatch"), e("del", "seven.guard.test", "DomainMismatch")}, true, true, []string{"response-t"}},
		{"ordinary/seven-parent-blocked", extraCookiesBase + "/ordinary-cookie?n=t", []any{ord(), e("shared", ".guard.test", "SameSiteStrict")}, true, true, []string{"response-t"}},
		{"ordinary/vault-blocked", extraCookiesBase + "/ordinary-cookie?n=t", []any{ord(), e("v", ".sliccy.ai", "SameSiteLax", "SecureOnly")}, true, true, []string{"response-t"}},
		{"ordinary/credential-blocked", extraCookiesBase + "/ordinary-cookie?n=t", []any{ord(), e("ims", "ims-na1.adobelogin.com", "DomainMismatch")}, true, true, []string{"response-t"}},
		{"ordinary/no-protected-cookie", extraCookiesBase + "/ordinary-cookie?n=t", []any{ord(), e("keep-t", "ordinary.guard.test")}, true, true, []string{"response-t", "keep-t"}},
	}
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

func TestExtraCookiesUnknown(t *testing.T) {
	blocked := func() []any {
		return []any{extraCookiesOrdinary(), extraCookiesEntry("b", "seven.guard.test", "DomainMismatch")}
	}
	t.Run("protected-first/no-request-id", func(t *testing.T) {
		g := extraCookiesGuard(t)
		var seen extraCookiesSeen
		extraCookiesSend(t, g, &seen, extraCookiesExtra(nil, blocked()))
		if !seen.found {
			t.Fatal("the page never got the request extra-info")
		}
		extraCookiesWant(t, seen, false, false, []string{"response-t"})
	})
	t.Run("protected-first/expired", func(t *testing.T) {
		g := extraCookiesGuard(t)
		var seen extraCookiesSeen
		v := extraCookiesSend(t, g, &seen, extraCookiesExtra("R9", blocked()))
		if seen.found || len(v.extra) != 1 {
			t.Fatalf("an extra-info without its request was not held: found=%v held=%d", seen.found, len(v.extra))
		}
		page, _ := g.expireExtras(v.extra[0])
		extraCookiesCollect(t, &seen, page...)
		if !seen.found {
			t.Fatal("the page never got the expired extra-info")
		}
		extraCookiesWant(t, seen, false, false, []string{"response-t"})
	})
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
			extraCookiesEntry("canary-t", "seven.guard.test", "DomainMismatch"), extraCookiesEntry("del", "seven.guard.test", "DomainMismatch"),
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
			extraCookiesWant(t, got, true, true, []string{"canary-t", "del", "ordinary-t", "batch-t", "response-t", "keep-t"})
		})
	}
}
