package cdp

import (
	"encoding/base64"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/ai-ecoverse/slicc-cli/internal/protect"
)

const (
	fpBase     = "http://ordinary.guard.test:7002"
	fpSeven    = "http://seven.guard.test:7002"
	fpVault    = "https://vault.sliccy.ai"
	fpIdp      = "https://ims-na1.adobelogin.com"
	fpStg      = "https://ims-na1-stg1.adobelogin.com"
	fpRefusal  = "slicc: refused: " + refusedPaused
	fpPlantNo  = "slicc: refused: this origin holds sign-in credentials"
	fpBodyText = "e30="
)

func fpGuard(t *testing.T) *guard {
	t.Helper()
	g := newGuard(protect.MustNew([]string{"http://127.0.0.1:7001", fpSeven}), t.Logf)
	page := map[string]any{"targetId": "P", "type": "page", "url": fpBase + "/blank", "attached": true}
	g.fromBrowser(encode(map[string]any{"method": "Target.targetCreated", "params": map[string]any{"targetInfo": page}}))
	g.fromBrowser(encode(map[string]any{"method": "Target.attachedToTarget", "params": map[string]any{"sessionId": "S", "waitingForDebugger": false, "targetInfo": page}}))
	g.mu.Lock()
	defer g.mu.Unlock()
	nt := &navTarget{target: "P", session: "NAV", done: true, fetchArmed: true}
	g.navTargets["P"] = nt
	g.navSessions["NAV"] = nt
	if tg := g.targets["P"]; tg == nil || tg.protected {
		t.Fatal("setup: the ordinary page is missing or protected")
	}
	if s := g.sessions["S"]; s == nil || s.refused {
		t.Fatal("setup: the ordinary page's session is missing or refused")
	}
	return g
}

func fpHeaders(pairs ...string) []any {
	var out []any
	for i := 0; i+1 < len(pairs); i += 2 {
		out = append(out, map[string]any{"name": pairs[i], "value": pairs[i+1]})
	}
	return out
}

func fpBinary(pairs ...string) string {
	var parts []string
	for i := 0; i+1 < len(pairs); i += 2 {
		parts = append(parts, pairs[i]+": "+pairs[i+1])
	}
	return base64.StdEncoding.EncodeToString([]byte(strings.Join(parts, "\x00") + "\x00"))
}

func fpPauseEvent(id, url string, response []any) map[string]any {
	p := map[string]any{
		"requestId": id, "networkId": "N" + id, "frameId": "P", "resourceType": "XHR",
		"request": map[string]any{"url": url, "method": "GET", "headers": map[string]any{"Accept": "*/*"}, "initialPriority": "High", "referrerPolicy": "strict-origin-when-cross-origin"},
	}
	if response != nil {
		p["responseStatusCode"] = 200
		p["responseStatusText"] = "OK"
		p["responseHeaders"] = response
	}
	return map[string]any{"method": "Fetch.requestPaused", "sessionId": "S", "params": p}
}

func fpNormal(t *testing.T, v any) any {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

type fpWire struct {
	ID     int64          `json:"id"`
	Method string         `json:"method"`
	Params map[string]any `json:"params"`
	Error  *struct {
		Message string `json:"message"`
	} `json:"error"`
}

func fpDecode(t *testing.T, raw []byte) fpWire {
	t.Helper()
	var w fpWire
	if err := json.Unmarshal(raw, &w); err != nil {
		t.Fatalf("the guard sent bytes that aren't JSON: %v", err)
	}
	return w
}

func fpPageEvents(t *testing.T, v browserVerdict) []fpWire {
	t.Helper()
	var out []fpWire
	for _, raw := range append([][]byte{v.forward}, v.page...) {
		if raw != nil {
			out = append(out, fpDecode(t, raw))
		}
	}
	return out
}

func fpNavSeen(t *testing.T, g *guard, id, url string) {
	t.Helper()
	v := g.fromBrowser(encode(map[string]any{"method": "Network.requestWillBeSent", "sessionId": "NAV", "params": map[string]any{
		"requestId": "N" + id, "loaderId": "L", "documentURL": fpBase + "/blank", "frameId": "P", "type": "XHR",
		"request":   map[string]any{"url": url, "method": "GET", "headers": map[string]any{"Accept": "*/*"}},
		"initiator": map[string]any{"type": "script"},
	}}))
	if v.forward != nil || len(v.page) != 0 {
		t.Fatal("setup: the navigation guard's own request event reached the page")
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.navSeen[requestKey{"P", "N" + id}] {
		t.Fatal("setup: the navigation guard did not see the request")
	}
}

func fpPause(t *testing.T, g *guard, id, url string, response []any) browserVerdict {
	t.Helper()
	fpNavSeen(t, g, id, url)
	return g.fromBrowser(encode(fpPauseEvent(id, url, response)))
}

func fpCommand(g *guard, id int64, method string, params map[string]any) pageVerdict {
	c, n, ok := parseCommand(encode(map[string]any{"id": id, "sessionId": "S", "method": method, "params": params}))
	return g.fromCommand(c, n, ok)
}

type fpPlant struct {
	name     string
	method   string
	response bool
	params   func(id string, pairs []string) map[string]any
}

func fpCookieHeader(pairs []string) string {
	var out []string
	for i := 1; i < len(pairs); i += 2 {
		pair, _, _ := strings.Cut(pairs[i], ";")
		out = append(out, pair)
	}
	return strings.Join(out, "; ")
}

func fpPauseFor(t *testing.T, g *guard, plant fpPlant, url string, response []any) browserVerdict {
	t.Helper()
	if !plant.response {
		response = nil
	}
	return fpPause(t, g, "I1", url, response)
}

func fpPausedList(t *testing.T, v browserVerdict) []any {
	t.Helper()
	events := fpPageEvents(t, v)
	if len(events) != 1 || events[0].Method != "Fetch.requestPaused" || events[0].Params["requestId"] != "I1" {
		t.Fatalf("the page got %+v, want the paused event of I1", events)
	}
	list, ok := events[0].Params["responseHeaders"].([]any)
	if !ok {
		t.Fatalf("the paused event lost its responseHeaders list: %v", events[0].Params)
	}
	kept := false
	for _, h := range list {
		e, _ := h.(map[string]any)
		n, _ := e["name"].(string)
		if strings.EqualFold(n, "set-cookie") || strings.EqualFold(n, "set-cookie2") {
			t.Fatalf("the paused event kept a %s header: %v", n, list)
		}
		if strings.EqualFold(n, "content-type") && e["value"] == "application/json" {
			kept = true
		}
	}
	if !kept {
		t.Fatalf("the paused event lost its Content-Type: %v", list)
	}
	return list
}

func fpPlants() []fpPlant {
	return []fpPlant{
		{"fulfill", "Fetch.fulfillRequest", true, func(id string, pairs []string) map[string]any {
			return map[string]any{"requestId": id, "responseCode": 200, "responseHeaders": fpHeaders(append([]string{"Content-Type", "application/json"}, pairs...)...), "body": fpBodyText}
		}},
		{"fulfill-binary", "Fetch.fulfillRequest", true, func(id string, pairs []string) map[string]any {
			return map[string]any{"requestId": id, "responseCode": 200, "binaryResponseHeaders": fpBinary(append([]string{"Content-Type", "application/json"}, pairs...)...), "body": fpBodyText}
		}},
		{"continue-response", "Fetch.continueResponse", true, func(id string, pairs []string) map[string]any {
			return map[string]any{"requestId": id, "responseCode": 200, "responseHeaders": fpHeaders(append([]string{"Content-Type", "application/json"}, pairs...)...)}
		}},
		{"continue-response-binary", "Fetch.continueResponse", true, func(id string, pairs []string) map[string]any {
			return map[string]any{"requestId": id, "responseCode": 200, "binaryResponseHeaders": fpBinary(append([]string{"Content-Type", "application/json"}, pairs...)...)}
		}},
		{"continue-request-headers", "Fetch.continueRequest", false, func(id string, pairs []string) map[string]any {
			return map[string]any{"requestId": id, "headers": fpHeaders("Accept", "*/*", "Cookie", fpCookieHeader(pairs)), "interceptResponse": false}
		}},
	}
}

type fpTarget struct {
	name  string
	url   string
	pairs []string
}

func fpProtectedTargets() []fpTarget {
	return []fpTarget{
		{"seven", fpSeven + "/x", []string{"Set-Cookie", "a=m-host; Domain=seven.guard.test; Path=/", "set-cookie", "b=m-parent; Domain=.guard.test", "SET-COOKIE2", "c=m-bare; domain=GUARD.TEST"}},
		{"vault", fpVault + "/x", []string{"Set-Cookie", "a=m-host; Domain=vault.sliccy.ai; Path=/", "set-cookie", "b=m-parent; Domain=.sliccy.ai", "Set-Cookie2", "c=m-bare; domain=SLICCY.AI"}},
	}
}

func fpSignInTargets() []fpTarget {
	return []fpTarget{
		{"idp-host-only", fpIdp + "/ims/authorize", []string{"Set-Cookie", "ims=m-host; Path=/; Secure; HttpOnly", "set-cookie", "sid=m-host2; Secure"}},
		{"idp-domain", fpIdp + "/ims/authorize", []string{"Set-Cookie", "ims=m-host; Domain=ims-na1.adobelogin.com; Secure", "set-cookie", "p=m-parent; Domain=.adobelogin.com; Secure", "SET-COOKIE2", "q=m-bare; domain=ADOBELOGIN.COM"}},
		{"stg-host-only", fpStg + "/ims/token", []string{"Set-Cookie", "ims=m-stg; Path=/; Secure"}},
		{"stg-domain", fpStg + "/ims/token", []string{"set-cookie", "ims=m-stg; Domain=IMS-NA1-STG1.adobelogin.com.; Secure"}},
	}
}

func TestFetchPlantProtected(t *testing.T) {
	for _, target := range fpProtectedTargets() {
		for _, stage := range []string{"request", "response"} {
			t.Run("protected-first/"+target.name+"/"+stage+"-pause", func(t *testing.T) {
				g := fpGuard(t)
				var response []any
				if stage == "response" {
					response = fpHeaders(target.pairs...)
				}
				v := fpPause(t, g, "I1", target.url, response)
				if events := fpPageEvents(t, v); len(events) != 0 {
					t.Fatalf("the page got a paused request into a protected origin: %+v", events)
				}
				if len(v.send) != 1 {
					t.Fatalf("the guard settled the protected pause with %d messages, want 1", len(v.send))
				}
				if w := fpDecode(t, v.send[0]); w.Method != "Fetch.continueRequest" || w.Params["requestId"] != "I1" || len(w.Params) != 1 {
					t.Fatalf("the guard settled the protected pause with %+v, want a bare Fetch.continueRequest", w)
				}
			})
		}
		for _, plant := range fpPlants() {
			t.Run("protected-first/"+target.name+"/"+plant.name, func(t *testing.T) {
				g := fpGuard(t)
				fpPauseFor(t, g, plant, target.url, fpHeaders(target.pairs...))
				v := fpCommand(g, 41, plant.method, plant.params("I1", target.pairs))
				if v.forward != nil || len(v.send) != 0 {
					t.Fatalf("%s for a protected pause reached the browser: forward=%s send=%d", plant.method, v.forward, len(v.send))
				}
				if v.reply == nil {
					t.Fatalf("%s for a protected pause got no answer", plant.method)
				}
				if w := fpDecode(t, v.reply); w.ID != 41 || w.Error == nil || w.Error.Message != fpRefusal {
					t.Fatalf("%s for a protected pause: %s, want the refusal %q", plant.method, v.reply, fpRefusal)
				}
			})
		}
	}
	t.Run("protected-first/location-into-seven", func(t *testing.T) {
		g := fpGuard(t)
		response := fpHeaders("Location", fpSeven+"/x", "set-cookie", "a=m-redirect; Path=/", "SET-COOKIE2", "b=m-redirect2", "Content-Type", "application/json")
		v := fpPause(t, g, "I1", fpBase+"/go", response)
		if list := fpPausedList(t, v); len(list) != 2 {
			t.Fatalf("a pause that redirects into seven kept %d headers, want Location and Content-Type: %v", len(list), list)
		}
	})
}

func fpB64(raw string) string {
	return base64.StdEncoding.EncodeToString([]byte(raw))
}

func fpRefused(t *testing.T, v pageVerdict, method string) {
	t.Helper()
	if v.forward != nil || len(v.send) != 0 {
		t.Fatalf("%s reached the browser: forward=%s send=%d", method, v.forward, len(v.send))
	}
	if v.reply == nil {
		t.Fatalf("%s got no answer", method)
	}
	if w := fpDecode(t, v.reply); w.ID != 41 || w.Error == nil || w.Error.Message != fpPlantNo {
		t.Fatalf("%s: %s, want the refusal %q", method, v.reply, fpPlantNo)
	}
}

func fpResponsePlants() []fpPlant {
	var out []fpPlant
	for _, p := range fpPlants() {
		if p.response {
			out = append(out, p)
		}
	}
	return out
}

func TestFetchPlantRefused(t *testing.T) {
	lines := []struct{ name, line string }{
		{"control-character", "a=m-ctl\x01; Path=/"},
		{"control-in-domain", "a=m-ctl; Domain=ordinary\x7f.guard.test"},
		{"non-ascii-domain", "a=m-idn; Domain=ordinary.guärd.test"},
		{"full-width-domain", "a=m-idn; Domain=ｏrdinary.guard.test"},
		{"second-domain-ambiguous", "a=m-two; Domain=ordinary.guard.test; Domain=exa mple.test"},
	}
	for _, target := range []struct{ name, url string }{{"ordinary", fpBase + "/x"}, {"idp", fpIdp + "/ims/authorize"}, {"stg", fpStg + "/ims/token"}} {
		for _, l := range lines {
			for _, plant := range fpResponsePlants() {
				t.Run("refused/"+target.name+"/"+l.name+"/"+plant.name, func(t *testing.T) {
					g := fpGuard(t)
					fpPause(t, g, "I1", target.url, fpHeaders("Content-Type", "application/json"))
					fpRefused(t, fpCommand(g, 41, plant.method, plant.params("I1", []string{"Set-Cookie", "ok=m-ok; Path=/", "set-cookie", l.line})), plant.method)
				})
			}
		}
	}
	envelopes := []struct {
		name   string
		params map[string]any
	}{
		{"headers-not-a-list", map[string]any{"responseHeaders": map[string]any{"Set-Cookie": "a=1"}}},
		{"header-not-an-object", map[string]any{"responseHeaders": []any{"Set-Cookie: a=1"}}},
		{"header-value-not-a-string", map[string]any{"responseHeaders": []any{map[string]any{"name": "Set-Cookie", "value": 7}}}},
		{"header-name-not-a-string", map[string]any{"responseHeaders": []any{map[string]any{"name": 7, "value": "a=1"}}}},
		{"header-name-with-space", map[string]any{"responseHeaders": []any{map[string]any{"name": "Set Cookie", "value": "a=1"}}}},
		{"header-value-with-newline", map[string]any{"responseHeaders": []any{map[string]any{"name": "X-Note", "value": "a\r\nSet-Cookie: b=1"}}}},
		{"binary-not-base64", map[string]any{"binaryResponseHeaders": "%%%"}},
		{"binary-not-a-string", map[string]any{"binaryResponseHeaders": []any{"Set-Cookie: a=1"}}},
		{"binary-folded-line", map[string]any{"binaryResponseHeaders": fpB64("Content-Type: text/plain\x00 Set-Cookie: a=1\x00")}},
		{"binary-part-without-colon", map[string]any{"binaryResponseHeaders": fpB64("Content-Type: text/plain\x00Set-Cookie a=1\x00")}},
		{"binary-control-character", map[string]any{"binaryResponseHeaders": fpB64("Content-Type: text/plain\x00Set-Cookie: a=1\x01\x00")}},
		{"binary-ambiguous-line", map[string]any{"binaryResponseHeaders": fpB64("Content-Type: text/plain\x00set-cookie2: a=1; Domain=ordinary.guärd.test\x00")}},
		{"code-not-a-number", map[string]any{"responseCode": "200"}},
		{"code-not-an-integer", map[string]any{"responseCode": 200.5}},
		{"phrase-not-a-string", map[string]any{"responseCode": 200, "responsePhrase": 7}},
		{"phrase-with-newline", map[string]any{"responseCode": 200, "responsePhrase": "OK\r\nSet-Cookie: a=1"}},
		{"phrase-with-ambiguous-line", map[string]any{"responseCode": 200, "responsePhrase": "OK: a=1; Domain=ordinary.guärd.test"}},
	}
	for _, e := range envelopes {
		for _, method := range []string{"Fetch.fulfillRequest", "Fetch.continueResponse"} {
			short := map[string]string{"Fetch.fulfillRequest": "fulfill", "Fetch.continueResponse": "continue-response"}[method]
			t.Run("refused/envelope/"+e.name+"/"+short, func(t *testing.T) {
				g := fpGuard(t)
				fpPause(t, g, "I1", fpBase+"/x", fpHeaders("Content-Type", "application/json"))
				params := map[string]any{"requestId": "I1"}
				for k, v := range e.params {
					params[k] = v
				}
				fpRefused(t, fpCommand(g, 41, method, params), method)
			})
		}
	}
	for _, plant := range fpResponsePlants() {
		t.Run("refused/no-pause-url/"+plant.name, func(t *testing.T) {
			g := fpGuard(t)
			fpPause(t, g, "I1", "", fpHeaders("Content-Type", "application/json"))
			fpRefused(t, fpCommand(g, 41, plant.method, plant.params("I1", []string{"Set-Cookie", "ok=m-ok; Path=/"})), plant.method)
		})
		t.Run("refused/no-pause-url-domain/"+plant.name, func(t *testing.T) {
			g := fpGuard(t)
			fpPause(t, g, "I1", "", fpHeaders("Content-Type", "application/json"))
			fpRefused(t, fpCommand(g, 41, plant.method, plant.params("I1", []string{"Set-Cookie", "ok=m-ok; Domain=ordinary.guard.test; Path=/"})), plant.method)
		})
		t.Run("ordinary/no-pause-url-no-cookie/"+plant.name, func(t *testing.T) {
			g := fpGuard(t)
			fpPause(t, g, "I1", "", fpHeaders("Content-Type", "application/json"))
			params := plant.params("I1", nil)
			v := fpCommand(g, 41, plant.method, params)
			if v.reply != nil || v.forward == nil {
				t.Fatalf("%s without a Set-Cookie: reply=%s forward=%v", plant.method, v.reply, v.forward != nil)
			}
			if got, want := fpNormal(t, fpDecode(t, v.forward).Params), fpNormal(t, params); !reflect.DeepEqual(got, want) {
				t.Fatalf("%s without a Set-Cookie changed:\n got %v\nwant %v", plant.method, got, want)
			}
		})
	}
}

func TestFetchPlantSignIn(t *testing.T) {
	for _, target := range fpSignInTargets() {
		t.Run("ordinary/"+target.name+"/response-pause", func(t *testing.T) {
			g := fpGuard(t)
			sent := fpPauseEvent("I1", target.url, fpHeaders(target.pairs...))
			fpNavSeen(t, g, "I1", target.url)
			v := g.fromBrowser(encode(sent))
			events := fpPageEvents(t, v)
			if len(events) != 1 || events[0].Method != "Fetch.requestPaused" {
				t.Fatalf("the page got %+v for a sign-in pause, want the paused event", events)
			}
			if got, want := fpNormal(t, events[0].Params), fpNormal(t, sent["params"]); !reflect.DeepEqual(got, want) {
				t.Fatalf("a sign-in pause changed on its way to the page:\n got %v\nwant %v", got, want)
			}
		})
		for _, plant := range fpPlants() {
			t.Run("ordinary/"+target.name+"/"+plant.name, func(t *testing.T) {
				g := fpGuard(t)
				fpPauseFor(t, g, plant, target.url, fpHeaders("Content-Type", "application/json"))
				params := plant.params("I1", target.pairs)
				v := fpCommand(g, 41, plant.method, params)
				if v.reply != nil {
					t.Fatalf("%s for a sign-in pause was answered by the guard: %s", plant.method, v.reply)
				}
				if v.forward == nil {
					t.Fatalf("%s for a sign-in pause never reached the browser", plant.method)
				}
				w := fpDecode(t, v.forward)
				if w.Method != plant.method {
					t.Fatalf("forwarded %q, want %q", w.Method, plant.method)
				}
				if got, want := fpNormal(t, w.Params), fpNormal(t, params); !reflect.DeepEqual(got, want) {
					t.Fatalf("%s for a sign-in pause changed on its way to the browser:\n got %v\nwant %v", plant.method, got, want)
				}
			})
		}
	}
	for _, c := range []struct{ name, url, line string }{
		{"idp-control-character", fpIdp + "/ims/authorize", "a=m-ctl\x01; Domain=ims-na1.adobelogin.com"},
		{"idp-non-ascii-domain", fpIdp + "/ims/authorize", "a=m-idn; Domain=ims-na1.adobelögin.com"},
		{"stg-non-ascii-domain", fpStg + "/ims/token", "a=m-idn; Domain=ｓliccy.ai"},
	} {
		t.Run("ambiguous/"+c.name+"/response-pause", func(t *testing.T) {
			g := fpGuard(t)
			v := fpPause(t, g, "I1", c.url, fpHeaders("Content-Type", "application/json", "Set-Cookie", c.line, "set-cookie", "ok=m-ok; Secure"))
			fpPausedList(t, v)
		})
	}
}

func TestFetchPlantOrdinaryControl(t *testing.T) {
	for _, plant := range fpPlants() {
		t.Run("ordinary/plain/"+plant.name, func(t *testing.T) {
			g := fpGuard(t)
			fpPauseFor(t, g, plant, fpBase+"/x", fpHeaders("Content-Type", "application/json"))
			params := plant.params("I1", []string{"Set-Cookie", "plain=m-plain; Path=/"})
			v := fpCommand(g, 41, plant.method, params)
			if v.reply != nil || v.forward == nil {
				t.Fatalf("%s for an ordinary pause: reply=%s forward=%v", plant.method, v.reply, v.forward != nil)
			}
			if got, want := fpNormal(t, fpDecode(t, v.forward).Params), fpNormal(t, params); !reflect.DeepEqual(got, want) {
				t.Fatalf("%s for an ordinary pause changed:\n got %v\nwant %v", plant.method, got, want)
			}
		})
	}
}
