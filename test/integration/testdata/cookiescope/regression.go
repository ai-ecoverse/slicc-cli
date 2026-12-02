package cdp

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/ai-ecoverse/slicc-cli/internal/protect"
)

const (
	csBase     = "http://ordinary.guard.test:7002"
	csSeven    = "http://seven.guard.test:7002"
	csEcho     = "http://echo.sliccy.ai:7002"
	csSocket   = "ws://ordinary.guard.test:7002/s"
	csNoCookie = "slicc: refused: cookies on seven's origin"
	csNoPlant  = "slicc: refused: this origin holds sign-in credentials"
	csBody     = "e30="
	csAuth     = "Bearer m-auth"
)

var csOrigins = protect.MustNew([]string{"http://127.0.0.1:7001", csSeven})

func csGuard(t *testing.T) *guard {
	t.Helper()
	g := newGuard(csOrigins, t.Logf)
	page := map[string]any{"targetId": "P", "type": "page", "url": csBase + "/blank", "attached": true}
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

type csWire struct {
	ID     int64          `json:"id"`
	Method string         `json:"method"`
	Params map[string]any `json:"params"`
	Result map[string]any `json:"result"`
	Error  *struct {
		Message string `json:"message"`
	} `json:"error"`
}

func csDecode(t *testing.T, raw []byte) csWire {
	t.Helper()
	var w csWire
	if err := json.Unmarshal(raw, &w); err != nil {
		t.Fatalf("the guard sent bytes that aren't JSON: %v", err)
	}
	return w
}

func csPage(t *testing.T, v browserVerdict) []csWire {
	t.Helper()
	var out []csWire
	for _, raw := range append([][]byte{v.forward}, v.page...) {
		if raw != nil {
			out = append(out, csDecode(t, raw))
		}
	}
	return out
}

func csNormal(t *testing.T, v any) any {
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

func csSend(t *testing.T, g *guard, method string, params map[string]any) []csWire {
	t.Helper()
	return csPage(t, g.fromBrowser(encode(map[string]any{"method": method, "sessionId": "S", "params": params})))
}

func csOne(t *testing.T, msgs []csWire, method string) map[string]any {
	t.Helper()
	var found []map[string]any
	for _, m := range msgs {
		if m.Method == method {
			found = append(found, m.Params)
		}
	}
	if len(found) != 1 {
		t.Fatalf("the page got %d %s events, want 1: %+v", len(found), method, msgs)
	}
	return found[0]
}

func csNone(t *testing.T, msgs []csWire, method string) {
	t.Helper()
	for _, m := range msgs {
		if m.Method == method {
			t.Fatalf("the page got %s too early: %+v", method, m.Params)
		}
	}
}

func csRequest(id, url string) map[string]any {
	return map[string]any{
		"requestId": id, "loaderId": "L", "documentURL": csBase + "/blank", "frameId": "P", "type": "Fetch",
		"request":   map[string]any{"url": url, "method": "GET", "headers": map[string]any{"Accept": "*/*"}},
		"initiator": map[string]any{"type": "other"},
	}
}

func csResponse(id, url string) map[string]any {
	return map[string]any{"requestId": id, "loaderId": "L", "frameId": "P", "type": "Fetch", "response": map[string]any{"url": url, "status": 200, "headers": map[string]any{"Content-Type": "application/json"}}}
}

func csHeaderMap(value string) map[string]any {
	return map[string]any{"Set-Cookie": value, "X-Kept": "k"}
}

func csHeaderList(value string) []any {
	var out []any
	for _, line := range strings.Split(value, "\n") {
		out = append(out, map[string]any{"name": "Set-Cookie", "value": line})
	}
	return append(out, map[string]any{"name": "X-Kept", "value": "k"})
}

func csHeaderText(first, value string) string {
	var b strings.Builder
	b.WriteString(first + "\r\n")
	for _, line := range strings.Split(value, "\n") {
		b.WriteString("Set-Cookie: " + line + "\r\n")
	}
	b.WriteString("X-Kept: k\r\n\r\n")
	return b.String()
}

func csMapCookie(h any) (bool, bool) {
	m, _ := h.(map[string]any)
	cookie := false
	for k := range m {
		cookie = cookie || strings.EqualFold(k, "set-cookie") || strings.EqualFold(k, "set-cookie2")
	}
	return cookie, m["X-Kept"] == "k"
}

func csListCookie(h any) (bool, bool) {
	list, _ := h.([]any)
	cookie, kept := false, false
	for _, item := range list {
		e, _ := item.(map[string]any)
		n, _ := e["name"].(string)
		cookie = cookie || strings.EqualFold(n, "set-cookie") || strings.EqualFold(n, "set-cookie2")
		kept = kept || n == "X-Kept" && e["value"] == "k"
	}
	return cookie, kept
}

func csTextCookie(h any) (bool, bool) {
	text, _ := h.(string)
	return strings.Contains(strings.ToLower(text), "set-cookie"), strings.Contains(text, "X-Kept: k\r\n")
}

type csSurface struct {
	name string
	run  func(t *testing.T, g *guard, value string) (sent, got any, cookie, kept bool)
}

func csExchange(url, inner string, outer, innerHeaders map[string]any) map[string]any {
	outerResponse := map[string]any{"status": 200, "headers": outer, "mimeType": "application/signed-exchange"}
	if url != "" {
		outerResponse["url"] = url
	}
	return map[string]any{"requestId": "R1", "info": map[string]any{
		"outerResponse": outerResponse,
		"header":        map[string]any{"requestUrl": inner, "responseCode": 200, "responseHeaders": innerHeaders, "signatures": []any{}, "headerIntegrity": "sha256-x"},
		"hasExtraInfo":  false,
	}}
}

func csSurfaces() []csSurface {
	return []csSurface{
		{"response", func(t *testing.T, g *guard, value string) (any, any, bool, bool) {
			csSend(t, g, "Network.requestWillBeSent", csRequest("R1", csBase+"/x"))
			p := csResponse("R1", csBase+"/x")
			p["response"].(map[string]any)["headers"] = csHeaderMap(value)
			got := csOne(t, csSend(t, g, "Network.responseReceived", p), "Network.responseReceived")
			c, k := csMapCookie(got["response"].(map[string]any)["headers"])
			return p, got, c, k
		}},
		{"redirect", func(t *testing.T, g *guard, value string) (any, any, bool, bool) {
			csSend(t, g, "Network.requestWillBeSent", csRequest("R1", csBase+"/start"))
			p := csRequest("R1", csBase+"/next")
			p["redirectResponse"] = map[string]any{"url": csBase + "/start", "status": 302, "headers": csHeaderMap(value)}
			got := csOne(t, csSend(t, g, "Network.requestWillBeSent", p), "Network.requestWillBeSent")
			c, k := csMapCookie(got["redirectResponse"].(map[string]any)["headers"])
			return p, got, c, k
		}},
		{"extra-map", func(t *testing.T, g *guard, value string) (any, any, bool, bool) {
			csSend(t, g, "Network.requestWillBeSent", csRequest("R1", csBase+"/x"))
			p := map[string]any{"requestId": "R1", "statusCode": 200, "headers": csHeaderMap(value), "blockedCookies": []any{}}
			csNone(t, csSend(t, g, "Network.responseReceivedExtraInfo", p), "Network.responseReceivedExtraInfo")
			got := csOne(t, csSend(t, g, "Network.responseReceived", csResponse("R1", csBase+"/x")), "Network.responseReceivedExtraInfo")
			c, k := csMapCookie(got["headers"])
			return p, got, c, k
		}},
		{"extra-text", func(t *testing.T, g *guard, value string) (any, any, bool, bool) {
			csSend(t, g, "Network.requestWillBeSent", csRequest("R1", csBase+"/x"))
			p := map[string]any{"requestId": "R1", "statusCode": 200, "headers": map[string]any{"X-Kept": "k"}, "headersText": csHeaderText("HTTP/1.1 200 OK", value), "blockedCookies": []any{}}
			csNone(t, csSend(t, g, "Network.responseReceivedExtraInfo", p), "Network.responseReceivedExtraInfo")
			got := csOne(t, csSend(t, g, "Network.responseReceived", csResponse("R1", csBase+"/x")), "Network.responseReceivedExtraInfo")
			c, k := csTextCookie(got["headersText"])
			return p, got, c, k
		}},
		{"paused-list", func(t *testing.T, g *guard, value string) (any, any, bool, bool) {
			p := csPauseEvent("I1", csBase+"/x", csHeaderList(value))
			got := csOne(t, csPause(t, g, "I1", p), "Fetch.requestPaused")
			c, k := csListCookie(got["responseHeaders"])
			return p, got, c, k
		}},
		{"early-hints", func(t *testing.T, g *guard, value string) (any, any, bool, bool) {
			csSend(t, g, "Network.requestWillBeSent", csRequest("R1", csBase+"/x"))
			p := map[string]any{"requestId": "R1", "headers": map[string]any{"Set-Cookie": value, "X-Kept": "k", "Link": "</a.css>; rel=preload"}}
			got := csOne(t, csSend(t, g, "Network.responseReceivedEarlyHints", p), "Network.responseReceivedEarlyHints")
			c, k := csMapCookie(got["headers"])
			return p, got, c, k
		}},
		{"exchange-outer", func(t *testing.T, g *guard, value string) (any, any, bool, bool) {
			p := csExchange(csBase+"/x.sxg", "https://cross.test/inner", csHeaderMap(value), map[string]any{"Content-Type": "text/html"})
			got := csOne(t, csSend(t, g, "Network.signedExchangeReceived", p), "Network.signedExchangeReceived")
			c, k := csMapCookie(got["info"].(map[string]any)["outerResponse"].(map[string]any)["headers"])
			return p, got, c, k
		}},
		{"exchange-inner", func(t *testing.T, g *guard, value string) (any, any, bool, bool) {
			p := csExchange(csBase+"/x.sxg", "https://cross.test/inner", map[string]any{"Content-Type": "application/signed-exchange"}, csHeaderMap(value))
			got := csOne(t, csSend(t, g, "Network.signedExchangeReceived", p), "Network.signedExchangeReceived")
			c, k := csMapCookie(got["info"].(map[string]any)["header"].(map[string]any)["responseHeaders"])
			return p, got, c, k
		}},
		{"socket-map", func(t *testing.T, g *guard, value string) (any, any, bool, bool) {
			csSend(t, g, "Network.webSocketCreated", map[string]any{"requestId": "R1", "url": csSocket, "initiator": map[string]any{"type": "other"}})
			p := map[string]any{"requestId": "R1", "timestamp": 1, "response": map[string]any{"status": 101, "statusText": "Switching Protocols", "headers": csHeaderMap(value)}}
			got := csOne(t, csSend(t, g, "Network.webSocketHandshakeResponseReceived", p), "Network.webSocketHandshakeResponseReceived")
			c, k := csMapCookie(got["response"].(map[string]any)["headers"])
			return p, got, c, k
		}},
		{"socket-text", func(t *testing.T, g *guard, value string) (any, any, bool, bool) {
			csSend(t, g, "Network.webSocketCreated", map[string]any{"requestId": "R1", "url": csSocket, "initiator": map[string]any{"type": "other"}})
			p := map[string]any{"requestId": "R1", "timestamp": 1, "response": map[string]any{"status": 101, "statusText": "Switching Protocols", "headers": map[string]any{"X-Kept": "k"}, "headersText": csHeaderText("HTTP/1.1 101 Switching Protocols", value)}}
			got := csOne(t, csSend(t, g, "Network.webSocketHandshakeResponseReceived", p), "Network.webSocketHandshakeResponseReceived")
			c, k := csTextCookie(got["response"].(map[string]any)["headersText"])
			return p, got, c, k
		}},
	}
}

func csProtectedLines() [][2]string {
	return [][2]string{
		{"seven-host", "a=m; Domain=seven.guard.test; Path=/"},
		{"parent", "a=m; Domain=.guard.test"},
		{"bare-parent-upper", "a=m; domain=GUARD.TEST"},
		{"trailing-dot", "a=m; Domain=guard.test."},
		{"quoted", `a=m; Domain=".guard.test"`},
		{"vault", "a=m; Domain=vault.sliccy.ai"},
		{"zone-apex", "a=m; Domain=.sliccy.ai"},
		{"seven-ip", "a=m; Domain=127.0.0.1"},
		{"second-domain", "a=m; Domain=ordinary.guard.test; Domain=guard.test"},
		{"second-line", "o=k; Path=/\na=m; Domain=.guard.test"},
		{"ambiguous", "a=m; Domain=bad/host"},
		{"control-character", "a=m\x01; Path=/"},
	}
}

func csOrdinaryLines() [][2]string {
	return [][2]string{
		{"host-only", "o=k; Path=/; HttpOnly"},
		{"own-domain", "o=k; Domain=ordinary.guard.test"},
		{"adobe", "o=k; Domain=.adobe.com"},
		{"sign-in", "o=k; Domain=.adobelogin.com"},
		{"zone-sibling", "o=k; Domain=echo.sliccy.ai"},
		{"deletion", "o=; Max-Age=0"},
		{"two-lines", "o=k\np=k; Domain=ordinary.guard.test"},
	}
}

func TestCookieScopeResponses(t *testing.T) {
	for _, s := range csSurfaces() {
		for _, l := range csProtectedLines() {
			t.Run("protected-first/"+s.name+"/"+l[0], func(t *testing.T) {
				_, got, cookie, kept := s.run(t, csGuard(t), l[1])
				if cookie {
					t.Errorf("a Set-Cookie line for a protected cookie domain reached the client: %v", got)
				}
				if !kept {
					t.Errorf("the response lost a header that isn't a cookie: %v", got)
				}
			})
		}
		for _, l := range csOrdinaryLines() {
			t.Run("ordinary/"+s.name+"/"+l[0], func(t *testing.T) {
				sent, got, cookie, _ := s.run(t, csGuard(t), l[1])
				if !cookie {
					t.Errorf("an ordinary Set-Cookie line was withheld: %v", got)
				}
				if want := csNormal(t, sent); !reflect.DeepEqual(csNormal(t, got), want) {
					t.Errorf("an ordinary response changed on its way to the client:\n got %v\nwant %v", got, want)
				}
			})
		}
	}
}

func TestCookieScopeEarlyHints(t *testing.T) {
	for _, c := range []struct {
		name, url string
		params    map[string]any
	}{
		{"protected-first/seven-url", csSeven + "/x", map[string]any{"requestId": "R1"}},
		{"protected-first/unseen-request", "", map[string]any{"requestId": "R9"}},
		{"protected-first/no-request-id", "", map[string]any{}},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := csGuard(t)
			if c.url != "" {
				csSend(t, g, "Network.requestWillBeSent", csRequest("R1", c.url))
			}
			c.params["headers"] = map[string]any{"set-cookie": "s=m; Path=/", "X-Kept": "k"}
			got := csOne(t, csSend(t, g, "Network.responseReceivedEarlyHints", c.params), "Network.responseReceivedEarlyHints")
			if cookie, kept := csMapCookie(got["headers"]); cookie || !kept {
				t.Fatalf("early hints: Set-Cookie kept=%v, X-Kept kept=%v: %v", cookie, kept, got)
			}
		})
	}
}

func csExchangeStripped(t *testing.T, got map[string]any) {
	t.Helper()
	info, _ := got["info"].(map[string]any)
	outer, _ := info["outerResponse"].(map[string]any)
	header, _ := info["header"].(map[string]any)
	if cookie, kept := csMapCookie(outer["headers"]); cookie || !kept {
		t.Errorf("outer response: Set-Cookie kept=%v, X-Kept kept=%v", cookie, kept)
	}
	if cookie, kept := csTextCookie(outer["headersText"]); cookie || !kept {
		t.Errorf("outer headersText: Set-Cookie kept=%v, X-Kept kept=%v", cookie, kept)
	}
	rh, _ := outer["requestHeaders"].(map[string]any)
	if _, has := rh["Cookie"]; has {
		t.Errorf("outer request headers kept Cookie: %v", rh)
	}
	if rh["Accept"] != "*/*" {
		t.Errorf("outer request headers lost Accept: %v", rh)
	}
	if text, _ := outer["requestHeadersText"].(string); strings.Contains(text, "Cookie") || !strings.Contains(text, "Accept: */*") {
		t.Errorf("outer requestHeadersText: %q", text)
	}
	if cookie, kept := csMapCookie(header["responseHeaders"]); cookie || !kept {
		t.Errorf("inner response: Set-Cookie kept=%v, X-Kept kept=%v", cookie, kept)
	}
}

func csExchangeFull(url, inner string) map[string]any {
	p := csExchange(url, inner, csHeaderMap("s=m; Path=/"), csHeaderMap("i=m; Path=/"))
	outer := p["info"].(map[string]any)["outerResponse"].(map[string]any)
	outer["headersText"] = csHeaderText("HTTP/1.1 200 OK", "s=m; Path=/")
	outer["requestHeaders"] = map[string]any{"Cookie": "c=m", "Accept": "*/*"}
	outer["requestHeadersText"] = "GET /x.sxg HTTP/1.1\r\nCookie: c=m\r\nAccept: */*\r\n\r\n"
	return p
}

func TestCookieScopeSignedExchange(t *testing.T) {
	t.Run("protected-first/seven-outer", func(t *testing.T) {
		g := csGuard(t)
		csExchangeStripped(t, csOne(t, csSend(t, g, "Network.signedExchangeReceived", csExchangeFull(csSeven+"/x.sxg", "https://cross.test/inner")), "Network.signedExchangeReceived"))
	})
	t.Run("protected-first/seven-inner", func(t *testing.T) {
		g := csGuard(t)
		csExchangeStripped(t, csOne(t, csSend(t, g, "Network.signedExchangeReceived", csExchangeFull(csBase+"/x.sxg", csSeven+"/inner")), "Network.signedExchangeReceived"))
		g.mu.Lock()
		marked := g.requestMarkedLocked("S", "R1")
		g.mu.Unlock()
		if !marked {
			t.Fatal("a signed exchange whose inner url is protected left its request unmarked")
		}
	})
	t.Run("protected-first/unseen-no-url", func(t *testing.T) {
		g := csGuard(t)
		csExchangeStripped(t, csOne(t, csSend(t, g, "Network.signedExchangeReceived", csExchangeFull("", "https://cross.test/inner")), "Network.signedExchangeReceived"))
	})
	t.Run("ordinary/seen-no-url", func(t *testing.T) {
		g := csGuard(t)
		csSend(t, g, "Network.requestWillBeSent", csRequest("R1", csBase+"/x.sxg"))
		sent := csExchangeFull("", "https://cross.test/inner")
		got := csOne(t, csSend(t, g, "Network.signedExchangeReceived", sent), "Network.signedExchangeReceived")
		if want := csNormal(t, sent); !reflect.DeepEqual(csNormal(t, got), want) {
			t.Fatalf("an ordinary signed exchange changed:\n got %v\nwant %v", got, want)
		}
	})
}

func csExtraText(t *testing.T, g *guard, url, text string) string {
	t.Helper()
	csSend(t, g, "Network.requestWillBeSent", csRequest("R1", url))
	msgs := csSend(t, g, "Network.responseReceivedExtraInfo", map[string]any{"requestId": "R1", "statusCode": 200, "headers": map[string]any{}, "headersText": text})
	got := csOne(t, append(msgs, csSend(t, g, "Network.responseReceived", csResponse("R1", url))...), "Network.responseReceivedExtraInfo")
	s, _ := got["headersText"].(string)
	return s
}

func TestCookieScopeHeadersText(t *testing.T) {
	for _, c := range []struct {
		name, text, want string
	}{
		{"protected-first/request-text-lf", "GET /x HTTP/1.1\nCookie: s=m\nAuthorization: Bearer m\nAccept: */*\n\n", "GET /x HTTP/1.1\nAccept: */*\n\n"},
		{"protected-first/request-text-fold", "GET /x HTTP/1.1\r\nCookie: s=m;\r\n t=m\r\nAccept: */*\r\n\r\n", "GET /x HTTP/1.1\r\nAccept: */*\r\n\r\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := csGuard(t)
			csSend(t, g, "Network.requestWillBeSent", csRequest("R1", csSeven+"/x"))
			p := csResponse("R1", csSeven+"/x")
			p["response"].(map[string]any)["requestHeadersText"] = c.text
			got := csOne(t, csSend(t, g, "Network.responseReceived", p), "Network.responseReceived")
			if text, _ := got["response"].(map[string]any)["requestHeadersText"].(string); text != c.want {
				t.Fatalf("requestHeadersText:\n got %q\nwant %q", text, c.want)
			}
		})
	}
	for _, c := range []struct {
		name, url, text, want string
	}{
		{"protected-first/seven-lf", csSeven + "/x", "HTTP/1.1 200 OK\nSet-Cookie: s=m\nX-Kept: k\n\n", "HTTP/1.1 200 OK\nX-Kept: k\n\n"},
		{"protected-first/seven-lone-cr", csSeven + "/x", "HTTP/1.1 200 OK\rSet-Cookie: s=m\rX-Kept: k\r\r", "HTTP/1.1 200 OK\rX-Kept: k\r\r"},
		{"protected-first/seven-mixed", csSeven + "/x", "HTTP/1.1 200 OK\r\nSet-Cookie: s=m\nX-Kept: k\r\n\r\n", "HTTP/1.1 200 OK\r\nX-Kept: k\r\n\r\n"},
		{"protected-first/seven-fold", csSeven + "/x", "HTTP/1.1 200 OK\r\nSet-Cookie: s=m\r\n Domain=guard.test; Path=/\r\n\tSecure\r\nX-Kept: k\r\n\r\n", "HTTP/1.1 200 OK\r\nX-Kept: k\r\n\r\n"},
		{"protected-first/seven-fold-named", csSeven + "/x", "HTTP/1.1 200 OK\r\n Set-Cookie: s=m\r\nX-Kept: k\r\n\r\n", "HTTP/1.1 200 OK\r\nX-Kept: k\r\n\r\n"},
		{"protected-first/seven-last-line", csSeven + "/x", "HTTP/1.1 200 OK\r\nX-Kept: k\r\nSet-Cookie: s=m", "HTTP/1.1 200 OK\r\nX-Kept: k"},
		{"protected-first/lf-protected-domain", csBase + "/x", "HTTP/1.1 200 OK\nSet-Cookie: a=m; Domain=.guard.test\nX-Kept: k\n\n", "HTTP/1.1 200 OK\nX-Kept: k\n\n"},
		{"protected-first/lf-ambiguous", csBase + "/x", "HTTP/1.1 200 OK\nSet-Cookie: a=m; Domain=bad/host\nX-Kept: k\n\n", "HTTP/1.1 200 OK\nX-Kept: k\n\n"},
		{"protected-first/cr-protected-domain", csBase + "/x", "HTTP/1.1 200 OK\rSet-Cookie: a=m; Domain=.sliccy.ai\rX-Kept: k\r\r", "HTTP/1.1 200 OK\rX-Kept: k\r\r"},
		{"protected-first/fold-ordinary", csBase + "/x", "HTTP/1.1 200 OK\r\nSet-Cookie: o=k\r\n Domain=guard.test\r\nX-Kept: k\r\n\r\n", "HTTP/1.1 200 OK\r\nX-Kept: k\r\n\r\n"},
		{"protected-first/fold-named-ordinary", csBase + "/x", "HTTP/1.1 200 OK\r\nX-A: 1\r\n Set-Cookie: o=k\r\nX-Kept: k\r\n\r\n", "HTTP/1.1 200 OK\r\nX-A: 1\r\nX-Kept: k\r\n\r\n"},
		{"ordinary/lf", csBase + "/x", "HTTP/1.1 200 OK\nSet-Cookie: o=k; Path=/\nX-Kept: k\n\n", "HTTP/1.1 200 OK\nSet-Cookie: o=k; Path=/\nX-Kept: k\n\n"},
		{"ordinary/lone-cr", csBase + "/x", "HTTP/1.1 200 OK\rSet-Cookie: o=k; Path=/\rX-Kept: k\r\r", "HTTP/1.1 200 OK\rSet-Cookie: o=k; Path=/\rX-Kept: k\r\r"},
		{"ordinary/fold-other-header", csBase + "/x", "HTTP/1.1 200 OK\r\nSet-Cookie: o=k\r\nX-Long: a\r\n b\r\n\r\n", "HTTP/1.1 200 OK\r\nSet-Cookie: o=k\r\nX-Long: a\r\n b\r\n\r\n"},
		{"ordinary/crlf", csBase + "/x", "HTTP/1.1 200 OK\r\nSet-Cookie: o=k; Domain=ordinary.guard.test\r\nX-Kept: k\r\n\r\n", "HTTP/1.1 200 OK\r\nSet-Cookie: o=k; Domain=ordinary.guard.test\r\nX-Kept: k\r\n\r\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := csExtraText(t, csGuard(t), c.url, c.text); got != c.want {
				t.Fatalf("headersText:\n got %q\nwant %q", got, c.want)
			}
		})
	}
}

func csOrdinaryEntry(name string) map[string]any {
	return map[string]any{"cookie": map[string]any{"name": name, "value": "m-" + name, "domain": "ordinary.guard.test", "path": "/"}, "blockedReasons": []any{}}
}

func csRequestExtra(id any) map[string]any {
	p := map[string]any{
		"headers":           map[string]any{"Cookie": "o=m-o", "Authorization": csAuth, "Proxy-Authorization": csAuth, "Accept": "*/*"},
		"associatedCookies": []any{csOrdinaryEntry("o")},
	}
	if id != nil {
		p["requestId"] = id
	}
	return p
}

func csResponseExtra(id any) map[string]any {
	p := map[string]any{
		"statusCode":      200,
		"headers":         map[string]any{"Set-Cookie": "o=k; Path=/", "X-Kept": "k"},
		"headersText":     csHeaderText("HTTP/1.1 200 OK", "o=k; Path=/"),
		"blockedCookies":  []any{map[string]any{"cookieLine": "b=k; Path=/", "blockedReasons": []any{"SecureOnly"}}},
		"exemptedCookies": []any{map[string]any{"cookieLine": "e=k; Path=/", "exemptionReason": "TPCDHeuristics", "cookie": map[string]any{"name": "e", "value": "k", "domain": "ordinary.guard.test", "path": "/"}}},
	}
	if id != nil {
		p["requestId"] = id
	}
	return p
}

func csBlindRequest(t *testing.T, got map[string]any) {
	t.Helper()
	h, _ := got["headers"].(map[string]any)
	for _, n := range []string{"Cookie", "Authorization", "Proxy-Authorization"} {
		if _, has := h[n]; has {
			t.Errorf("an extra-info event without an observed url kept %s: %v", n, h)
		}
	}
	if h["Accept"] != "*/*" {
		t.Errorf("the event lost a header that isn't a credential: %v", h)
	}
	if list, ok := got["associatedCookies"].([]any); !ok || len(list) != 0 {
		t.Errorf("associatedCookies: %v, want an empty list", got["associatedCookies"])
	}
}

func csBlindResponse(t *testing.T, got map[string]any) {
	t.Helper()
	if cookie, kept := csMapCookie(got["headers"]); cookie || !kept {
		t.Errorf("headers: Set-Cookie kept=%v, X-Kept kept=%v", cookie, kept)
	}
	if cookie, kept := csTextCookie(got["headersText"]); cookie || !kept {
		t.Errorf("headersText: Set-Cookie kept=%v, X-Kept kept=%v", cookie, kept)
	}
	for _, k := range []string{"blockedCookies", "exemptedCookies"} {
		if list, ok := got[k].([]any); !ok || len(list) != 0 {
			t.Errorf("%s: %v, want an empty list", k, got[k])
		}
	}
}

func csKeptRequest(t *testing.T, got map[string]any) {
	t.Helper()
	want := csNormal(t, csRequestExtra("ID"))
	got = csNormal(t, got).(map[string]any)
	delete(got, "requestId")
	delete(want.(map[string]any), "requestId")
	if !reflect.DeepEqual(got, want) {
		t.Errorf("an ordinary request's extra-info changed:\n got %v\nwant %v", got, want)
	}
}

func csKeptResponse(t *testing.T, got map[string]any) {
	t.Helper()
	want := csNormal(t, csResponseExtra("ID"))
	got = csNormal(t, got).(map[string]any)
	delete(got, "requestId")
	delete(want.(map[string]any), "requestId")
	if !reflect.DeepEqual(got, want) {
		t.Errorf("an ordinary response's extra-info changed:\n got %v\nwant %v", got, want)
	}
}

func TestCookieScopeUnseen(t *testing.T) {
	for _, end := range []struct{ name, method string }{{"finished-only", "Network.loadingFinished"}, {"failed-only", "Network.loadingFailed"}} {
		for _, kind := range []string{"request", "response"} {
			t.Run("protected-first/"+end.name+"/"+kind, func(t *testing.T) {
				g := csGuard(t)
				method, params, check := requestExtraInfo, csRequestExtra("R1"), csBlindRequest
				if kind == "response" {
					method, params, check = "Network.responseReceivedExtraInfo", csResponseExtra("R1"), csBlindResponse
				}
				csNone(t, csSend(t, g, method, params), method)
				check(t, csOne(t, csSend(t, g, end.method, map[string]any{"requestId": "R1", "timestamp": 1, "encodedDataLength": 1, "errorText": "net::ERR_FAILED", "type": "Fetch"}), method))
			})
		}
	}
	t.Run("protected-first/expired/response", func(t *testing.T) {
		g := csGuard(t)
		v := g.fromBrowser(encode(map[string]any{"method": "Network.responseReceivedExtraInfo", "sessionId": "S", "params": csResponseExtra("R9")}))
		if len(csPage(t, v)) != 0 || len(v.extra) != 1 {
			t.Fatalf("an extra-info without its request was not held: %d held", len(v.extra))
		}
		page, _ := g.expireExtras(v.extra[0])
		csBlindResponse(t, csOne(t, csPage(t, browserVerdict{page: page}), "Network.responseReceivedExtraInfo"))
	})
	for _, kind := range []string{"request", "response"} {
		t.Run("protected-first/expired-seen/"+kind, func(t *testing.T) {
			g := csGuard(t)
			method, params, check := requestExtraInfo, csRequestExtra("R1"), csBlindRequest
			if kind == "response" {
				method, params, check = "Network.responseReceivedExtraInfo", csResponseExtra("R1"), csBlindResponse
			}
			csSend(t, g, "Network.requestWillBeSent", csRequest("R1", csBase+"/x"))
			v := g.fromBrowser(encode(map[string]any{"method": method, "sessionId": "S", "params": params}))
			if len(csPage(t, v)) != 0 || len(v.extra) != 1 {
				t.Fatalf("an extra-info whose request has not settled was not held: %d held", len(v.extra))
			}
			page, _ := g.expireExtras(v.extra[0])
			check(t, csOne(t, csPage(t, browserVerdict{page: page}), method))
		})
	}
	t.Run("protected-first/no-request-id/response", func(t *testing.T) {
		g := csGuard(t)
		csBlindResponse(t, csOne(t, csSend(t, g, "Network.responseReceivedExtraInfo", csResponseExtra(nil)), "Network.responseReceivedExtraInfo"))
	})
	t.Run("protected-first/expired/request", func(t *testing.T) {
		g := csGuard(t)
		v := g.fromBrowser(encode(map[string]any{"method": requestExtraInfo, "sessionId": "S", "params": csRequestExtra("R9")}))
		if len(csPage(t, v)) != 0 || len(v.extra) != 1 {
			t.Fatalf("an extra-info without its request was not held: %d held", len(v.extra))
		}
		page, _ := g.expireExtras(v.extra[0])
		csBlindRequest(t, csOne(t, csPage(t, browserVerdict{page: page}), requestExtraInfo))
	})
	t.Run("protected-first/no-request-id/request", func(t *testing.T) {
		g := csGuard(t)
		csBlindRequest(t, csOne(t, csSend(t, g, requestExtraInfo, csRequestExtra(nil)), requestExtraInfo))
	})
	t.Run("protected-first/forgotten-session/request", func(t *testing.T) {
		g := csGuard(t)
		csSend(t, g, "Network.requestWillBeSent", csRequest("R1", csBase+"/x"))
		g.mu.Lock()
		g.forgetExtrasLocked("S")
		g.mu.Unlock()
		csNone(t, csSend(t, g, requestExtraInfo, csRequestExtra("R1")), requestExtraInfo)
		csBlindRequest(t, csOne(t, csSend(t, g, "Network.loadingFinished", map[string]any{"requestId": "R1", "timestamp": 1, "encodedDataLength": 1}), requestExtraInfo))
	})
	t.Run("protected-first/seen-bound", func(t *testing.T) {
		g := csGuard(t)
		g.mu.Lock()
		defer g.mu.Unlock()
		for i := range maxSettled + 1 {
			g.noteURLLocked(requestKey{"S", fmt.Sprintf("B%d", i)})
		}
		if g.urlSeen[requestKey{"S", "B0"}] || !g.urlSeen[requestKey{"S", fmt.Sprintf("B%d", maxSettled)}] || len(g.urlSeen) != maxSettled {
			t.Fatalf("the observed urls are not bounded: %d kept", len(g.urlSeen))
		}
	})
	for _, kind := range []string{"request", "response"} {
		t.Run("ordinary/seen-request/"+kind, func(t *testing.T) {
			g := csGuard(t)
			method, params, check := requestExtraInfo, csRequestExtra("R1"), csKeptRequest
			if kind == "response" {
				method, params, check = "Network.responseReceivedExtraInfo", csResponseExtra("R1"), csKeptResponse
			}
			csSend(t, g, "Network.requestWillBeSent", csRequest("R1", csBase+"/x"))
			csNone(t, csSend(t, g, method, params), method)
			check(t, csOne(t, csSend(t, g, "Network.responseReceived", csResponse("R1", csBase+"/x")), method))
		})
	}
	t.Run("ordinary/seen-request-failed/request", func(t *testing.T) {
		g := csGuard(t)
		csSend(t, g, "Network.requestWillBeSent", csRequest("R1", csBase+"/x"))
		csNone(t, csSend(t, g, requestExtraInfo, csRequestExtra("R1")), requestExtraInfo)
		csKeptRequest(t, csOne(t, csSend(t, g, "Network.loadingFailed", map[string]any{"requestId": "R1", "timestamp": 1, "type": "Fetch", "errorText": "net::ERR_CONNECTION_RESET"}), requestExtraInfo))
	})
	t.Run("ordinary/seen-response/request", func(t *testing.T) {
		g := csGuard(t)
		csNone(t, csSend(t, g, requestExtraInfo, csRequestExtra("R1")), requestExtraInfo)
		csKeptRequest(t, csOne(t, csSend(t, g, "Network.responseReceived", csResponse("R1", csBase+"/x")), requestExtraInfo))
	})
	t.Run("ordinary/seen-pause/request", func(t *testing.T) {
		g := csGuard(t)
		csPause(t, g, "I1", csPauseEvent("I1", csBase+"/x", nil))
		csNone(t, csSend(t, g, requestExtraInfo, csRequestExtra("NI1")), requestExtraInfo)
		csKeptRequest(t, csOne(t, csSend(t, g, "Network.loadingFinished", map[string]any{"requestId": "NI1", "timestamp": 1, "encodedDataLength": 1}), requestExtraInfo))
	})
	t.Run("ordinary/seen-socket/request", func(t *testing.T) {
		g := csGuard(t)
		csSend(t, g, "Network.webSocketCreated", map[string]any{"requestId": "R1", "url": csSocket, "initiator": map[string]any{"type": "other"}})
		csKeptRequest(t, csOne(t, csSend(t, g, requestExtraInfo, csRequestExtra("R1")), requestExtraInfo))
	})
}

func csCookie(domain string) map[string]any {
	return map[string]any{"name": "c", "value": "m", "domain": domain, "path": "/"}
}

func csWith(c map[string]any, k string, v any) map[string]any {
	c[k] = v
	return c
}

func csRecordCases() (protected, ordinary [][2]any) {
	protected = [][2]any{
		{"entry-not-an-object", "c=m"},
		{"entry-null", nil},
		{"domain-missing", map[string]any{"name": "c", "value": "m", "path": "/"}},
		{"domain-not-a-string", map[string]any{"name": "c", "value": "m", "domain": 7, "path": "/"}},
		{"domain-empty", csCookie("")},
		{"domain-dot", csCookie(".")},
		{"domain-space", csCookie("exa mple.test")},
		{"domain-non-ascii", csCookie("exämple.test")},
		{"partition-opaque", csWith(csCookie("ordinary.guard.test"), "partitionKeyOpaque", true)},
		{"partition-opaque-not-bool", csWith(csCookie("ordinary.guard.test"), "partitionKeyOpaque", "no")},
		{"partition-not-a-site", csWith(csCookie("ordinary.guard.test"), "partitionKey", "garbage")},
		{"partition-not-http", csWith(csCookie("ordinary.guard.test"), "partitionKey", "ftp://cross.test")},
		{"partition-object-without-site", csWith(csCookie("ordinary.guard.test"), "partitionKey", map[string]any{"hasCrossSiteAncestor": false})},
		{"partition-site-not-a-string", csWith(csCookie("ordinary.guard.test"), "partitionKey", map[string]any{"topLevelSite": 7})},
		{"partition-not-a-key", csWith(csCookie("ordinary.guard.test"), "partitionKey", 7)},
		{"partition-nested", csWith(csCookie("ordinary.guard.test"), "partitionKey", map[string]any{"topLevelSite": map[string]any{"topLevelSite": "https://cross.test"}})},
		{"seven-domain", csCookie("seven.guard.test")},
		{"protected-partition", csWith(csCookie("ordinary.guard.test"), "partitionKey", map[string]any{"topLevelSite": "http://guard.test"})},
	}
	ordinary = [][2]any{
		{"host", csCookie("ordinary.guard.test")},
		{"dotted-parent", csCookie(".adobe.com")},
		{"upper-trailing-dot", csCookie("IMS-NA1-STG1.adobelogin.com.")},
		{"ip", csCookie("10.0.0.1")},
		{"partition-object", csWith(csCookie("cdn.example.test"), "partitionKey", map[string]any{"topLevelSite": "https://cross.test", "hasCrossSiteAncestor": true})},
		{"partition-string", csWith(csCookie("cdn.example.test"), "partitionKey", "https://cross.test")},
		{"partition-null", csWith(csCookie("cdn.example.test"), "partitionKey", nil)},
		{"opaque-false", csWith(csCookie("cdn.example.test"), "partitionKeyOpaque", false)},
	}
	return protected, ordinary
}

func TestCookieScopeRecords(t *testing.T) {
	protected, ordinary := csRecordCases()
	for _, c := range protected {
		t.Run("protected-first/"+c[0].(string), func(t *testing.T) {
			g := csGuard(t)
			got, _ := g.filterCookies(csNormal(t, []any{c[1], csCookie("ordinary.guard.test")})).([]any)
			if want := csNormal(t, []any{csCookie("ordinary.guard.test")}); !reflect.DeepEqual(csNormal(t, got), want) {
				t.Fatalf("cookies: got %v, want %v", got, want)
			}
		})
	}
	for _, c := range ordinary {
		t.Run("ordinary/"+c[0].(string), func(t *testing.T) {
			g := csGuard(t)
			sent := csNormal(t, []any{c[1]})
			if got := g.filterCookies(sent); !reflect.DeepEqual(csNormal(t, got), sent) {
				t.Fatalf("cookies: got %v, want %v", got, sent)
			}
		})
	}
	for _, c := range []struct {
		name string
		list any
	}{{"protected-first/list-not-a-list", map[string]any{"c": csCookie("ordinary.guard.test")}}, {"protected-first/list-a-string", "c=m"}} {
		t.Run(c.name, func(t *testing.T) {
			got, ok := csGuard(t).filterCookies(csNormal(t, c.list)).([]any)
			if !ok || len(got) != 0 {
				t.Fatalf("cookies: got %v, want an empty list", got)
			}
		})
	}
	t.Run("ordinary/no-list", func(t *testing.T) {
		if got := csGuard(t).filterCookies(nil); got != nil {
			t.Fatalf("cookies: got %v, want nil", got)
		}
	})
	t.Run("protected-first/reply", func(t *testing.T) {
		g := csGuard(t)
		c, n, ok := parseCommand(encode(map[string]any{"id": 5, "sessionId": "S", "method": "Network.getCookies", "params": map[string]any{}}))
		v := g.fromCommand(c, n, ok)
		if v.forward == nil {
			t.Fatalf("Network.getCookies was not forwarded: %s", v.reply)
		}
		sent := csDecode(t, v.forward)
		var list []any
		for _, p := range protected {
			list = append(list, p[1])
		}
		for _, o := range ordinary {
			list = append(list, o[1])
		}
		reply := csPage(t, g.fromBrowser(encode(map[string]any{"id": sent.ID, "sessionId": "S", "result": map[string]any{"cookies": list}})))
		var want []any
		for _, o := range ordinary {
			want = append(want, o[1])
		}
		if len(reply) != 1 || !reflect.DeepEqual(csNormal(t, reply[0].Result["cookies"]), csNormal(t, want)) {
			t.Fatalf("the reply: %+v, want only the ordinary cookies %v", reply, want)
		}
	})
}

func TestCookieScopeAssociated(t *testing.T) {
	line := "c=m; Path=/"
	for _, c := range []struct {
		name  string
		entry any
	}{
		{"entry-not-an-object", "c=m"},
		{"entry-without-cookie-or-line", map[string]any{"blockedReasons": []any{}}},
		{"cookie-not-an-object", map[string]any{"cookie": "c=m", "cookieLine": line, "blockedReasons": []any{}}},
		{"cookie-unclassified-domain", map[string]any{"cookie": csCookie("exa mple.test"), "blockedReasons": []any{}}},
		{"cookie-opaque-partition", map[string]any{"cookie": csWith(csCookie("ordinary.guard.test"), "partitionKeyOpaque", true), "blockedReasons": []any{}}},
		{"cookie-partition-not-a-site", map[string]any{"cookie": csWith(csCookie("ordinary.guard.test"), "partitionKey", "garbage"), "cookieLine": line, "blockedReasons": []any{}}},
	} {
		t.Run("protected-first/request/"+c.name, func(t *testing.T) {
			g := csGuard(t)
			p := csNormal(t, map[string]any{"associatedCookies": []any{c.entry, csOrdinaryEntry("o")}, "headers": map[string]any{"Cookie": "o=m-o; c=m", "Authorization": csAuth}}).(map[string]any)
			g.requestExtra(p, false)
			if want := csNormal(t, []any{csOrdinaryEntry("o")}); !reflect.DeepEqual(p["associatedCookies"], want) {
				t.Errorf("associatedCookies: got %v, want %v", p["associatedCookies"], want)
			}
			h, _ := p["headers"].(map[string]any)
			if _, has := h["Cookie"]; has {
				t.Errorf("the Cookie header stayed next to an unclassifiable cookie: %v", h)
			}
			if h["Authorization"] != csAuth {
				t.Errorf("the Authorization header was dropped: %v", h)
			}
		})
		t.Run("protected-first/blocked/"+c.name, func(t *testing.T) {
			g := csGuard(t)
			kept := map[string]any{"cookieLine": "o=k; Path=/", "blockedReasons": []any{"SecureOnly"}}
			p := csNormal(t, map[string]any{"blockedCookies": []any{c.entry, kept}, "headers": map[string]any{"X-Kept": "k"}}).(map[string]any)
			g.responseExtra(p, false)
			if want := csNormal(t, []any{kept}); !reflect.DeepEqual(p["blockedCookies"], want) {
				t.Errorf("blockedCookies: got %v, want %v", p["blockedCookies"], want)
			}
		})
	}
	for _, c := range []struct {
		name  string
		entry map[string]any
	}{
		{"cookie", csOrdinaryEntry("c")},
		{"line", map[string]any{"cookieLine": line, "blockedReasons": []any{"SecureOnly"}}},
		{"cookie-and-line", map[string]any{"cookie": csCookie("ordinary.guard.test"), "cookieLine": line, "blockedReasons": []any{}}},
		{"partitioned", map[string]any{"cookie": csWith(csCookie("cdn.example.test"), "partitionKey", map[string]any{"topLevelSite": "https://cross.test", "hasCrossSiteAncestor": true}), "blockedReasons": []any{}}},
	} {
		t.Run("ordinary/request/"+c.name, func(t *testing.T) {
			g := csGuard(t)
			sent := csNormal(t, map[string]any{"associatedCookies": []any{c.entry}, "headers": map[string]any{"Cookie": "c=m", "Authorization": csAuth}}).(map[string]any)
			p := csNormal(t, sent).(map[string]any)
			g.requestExtra(p, false)
			if !reflect.DeepEqual(p, sent) {
				t.Errorf("an ordinary request's extra-info changed:\n got %v\nwant %v", p, sent)
			}
		})
	}
}

func TestCookieScopePartition(t *testing.T) {
	for _, c := range []struct {
		name   string
		params map[string]any
	}{
		{"opaque", map[string]any{"cookiePartitionKeyOpaque": true}},
		{"opaque-not-bool", map[string]any{"cookiePartitionKeyOpaque": "no"}},
		{"key-not-a-site", map[string]any{"cookiePartitionKey": "garbage"}},
		{"key-not-http", map[string]any{"cookiePartitionKey": map[string]any{"topLevelSite": "ftp://cross.test"}}},
		{"key-object-without-site", map[string]any{"cookiePartitionKey": map[string]any{"hasCrossSiteAncestor": false}}},
		{"key-not-a-key", map[string]any{"cookiePartitionKey": 7}},
		{"key-protected-site", map[string]any{"cookiePartitionKey": map[string]any{"topLevelSite": "http://guard.test", "hasCrossSiteAncestor": false}}},
		{"key-protected-string", map[string]any{"cookiePartitionKey": "http://guard.test"}},
	} {
		t.Run("protected-first/"+c.name, func(t *testing.T) {
			g := csGuard(t)
			p := csNormal(t, csResponseExtra("R1")).(map[string]any)
			for k, v := range c.params {
				p[k] = v
			}
			g.responseExtra(p, false)
			if cookie, kept := csMapCookie(p["headers"]); cookie || !kept {
				t.Errorf("headers: Set-Cookie kept=%v, X-Kept kept=%v", cookie, kept)
			}
			if cookie, kept := csTextCookie(p["headersText"]); cookie || !kept {
				t.Errorf("headersText: Set-Cookie kept=%v, X-Kept kept=%v", cookie, kept)
			}
			for _, k := range []string{"blockedCookies", "exemptedCookies"} {
				if _, has := p[k]; has {
					t.Errorf("%s stayed: %v", k, p[k])
				}
			}
		})
	}
	for _, c := range []struct {
		name   string
		params map[string]any
	}{
		{"key-object", map[string]any{"cookiePartitionKey": map[string]any{"topLevelSite": "https://cross.test", "hasCrossSiteAncestor": true}}},
		{"key-string", map[string]any{"cookiePartitionKey": "https://cross.test"}},
		{"key-null", map[string]any{"cookiePartitionKey": nil}},
		{"opaque-false", map[string]any{"cookiePartitionKeyOpaque": false}},
	} {
		t.Run("ordinary/"+c.name, func(t *testing.T) {
			g := csGuard(t)
			p := csNormal(t, csResponseExtra("R1")).(map[string]any)
			for k, v := range c.params {
				p[k] = v
			}
			sent := csNormal(t, p)
			g.responseExtra(p, false)
			if !reflect.DeepEqual(csNormal(t, p), sent) {
				t.Errorf("an ordinary response's extra-info changed:\n got %v\nwant %v", p, sent)
			}
		})
	}
}

func csPauseEvent(id, url string, response []any) map[string]any {
	p := map[string]any{
		"requestId": id, "networkId": "N" + id, "frameId": "P", "resourceType": "XHR",
		"request": map[string]any{"url": url, "method": "GET", "headers": map[string]any{"Accept": "*/*"}, "initialPriority": "High", "referrerPolicy": "strict-origin-when-cross-origin"},
	}
	if response != nil {
		p["responseStatusCode"] = 200
		p["responseStatusText"] = "OK"
		p["responseHeaders"] = response
	}
	return p
}

func csPause(t *testing.T, g *guard, id string, params map[string]any) []csWire {
	t.Helper()
	req, _ := params["request"].(map[string]any)
	url, _ := req["url"].(string)
	v := g.fromBrowser(encode(map[string]any{"method": "Network.requestWillBeSent", "sessionId": "NAV", "params": map[string]any{
		"requestId": "N" + id, "loaderId": "L", "documentURL": csBase + "/blank", "frameId": "P", "type": "XHR",
		"request":   map[string]any{"url": url, "method": "GET", "headers": map[string]any{"Accept": "*/*"}},
		"initiator": map[string]any{"type": "script"},
	}}))
	if v.forward != nil || len(v.page) != 0 {
		t.Fatal("setup: the navigation guard's own request event reached the page")
	}
	return csPage(t, g.fromBrowser(encode(map[string]any{"method": "Fetch.requestPaused", "sessionId": "S", "params": params})))
}

type csPlant struct {
	name, method string
	params       func(lines []string) map[string]any
}

func csPlantList(lines []string) []any {
	out := []any{map[string]any{"name": "Content-Type", "value": "application/json"}}
	for i := 0; i+1 < len(lines); i += 2 {
		out = append(out, map[string]any{"name": lines[i], "value": lines[i+1]})
	}
	return out
}

func csPlantBinary(lines []string) string {
	parts := []string{"Content-Type: application/json"}
	for i := 0; i+1 < len(lines); i += 2 {
		parts = append(parts, lines[i]+": "+lines[i+1])
	}
	return base64.StdEncoding.EncodeToString([]byte(strings.Join(parts, "\x00") + "\x00"))
}

func csPlants() []csPlant {
	return []csPlant{
		{"fulfill", "Fetch.fulfillRequest", func(lines []string) map[string]any {
			return map[string]any{"requestId": "I1", "responseCode": 200, "responseHeaders": csPlantList(lines), "body": csBody}
		}},
		{"fulfill-binary", "Fetch.fulfillRequest", func(lines []string) map[string]any {
			return map[string]any{"requestId": "I1", "responseCode": 200, "binaryResponseHeaders": csPlantBinary(lines), "body": csBody}
		}},
		{"continue-response", "Fetch.continueResponse", func(lines []string) map[string]any {
			return map[string]any{"requestId": "I1", "responseCode": 200, "responseHeaders": csPlantList(lines)}
		}},
		{"continue-response-binary", "Fetch.continueResponse", func(lines []string) map[string]any {
			return map[string]any{"requestId": "I1", "responseCode": 200, "binaryResponseHeaders": csPlantBinary(lines)}
		}},
	}
}

func csPlantRun(t *testing.T, plant csPlant, url string, lines []string) (map[string]any, pageVerdict) {
	t.Helper()
	g := csGuard(t)
	if got := csPause(t, g, "I1", csPauseEvent("I1", url, csPlantList(nil))); len(got) != 1 {
		t.Fatalf("setup: the pause for %s did not reach the page: %+v", url, got)
	}
	params := plant.params(lines)
	c, n, ok := parseCommand(encode(map[string]any{"id": 41, "sessionId": "S", "method": plant.method, "params": params}))
	return params, g.fromCommand(c, n, ok)
}

func TestCookieScopeFetch(t *testing.T) {
	type row struct {
		name, url string
		lines     []string
		refusal   string
	}
	var rows []row
	for _, l := range [][2]string{
		{"seven-host", "a=m; Domain=seven.guard.test; Path=/"},
		{"parent", "b=m; Domain=.guard.test"},
		{"bare-parent-upper", "c=m; domain=GUARD.TEST"},
		{"trailing-dot", "d=m; Domain=guard.test."},
		{"quoted", `e=m; Domain=".guard.test"`},
		{"second-domain", "f=m; Domain=ordinary.guard.test; Domain=guard.test"},
		{"vault", "g=m; Domain=vault.sliccy.ai"},
		{"zone-apex", "h=m; Domain=.sliccy.ai"},
		{"seven-ip", "i=m; Domain=127.0.0.1"},
	} {
		rows = append(rows, row{"protected-first/" + l[0], csBase + "/x", []string{"Set-Cookie", l[1]}, csNoCookie})
	}
	rows = append(rows,
		row{"protected-first/set-cookie2", csBase + "/x", []string{"Set-Cookie2", "j=m; Domain=.guard.test"}, csNoCookie},
		row{"protected-first/second-header", csBase + "/x", []string{"Set-Cookie", "o=k; Path=/", "set-cookie", "k=m; Domain=.guard.test"}, csNoCookie},
		row{"protected-first/host-only-parent", "http://guard.test:7002/x", []string{"Set-Cookie", "s=m; Path=/"}, csNoCookie},
		row{"protected-first/host-only-zone-apex", "http://sliccy.ai:7002/x", []string{"Set-Cookie", "s=m; Path=/"}, csNoCookie},
		row{"protected-first/host-only-seven-ip", "http://127.0.0.1:7002/x", []string{"Set-Cookie", "s=m; Path=/"}, csNoCookie},
		row{"protected-first/empty-domain-parent", "http://guard.test:7002/x", []string{"Set-Cookie", "s=m; Domain=; Path=/"}, csNoCookie},
		row{"protected-first/host-only-hostless", "data:text/plain,x", []string{"Set-Cookie", "s=m; Path=/"}, csNoPlant},
		row{"ordinary/host-only", csBase + "/x", []string{"Set-Cookie", "o=k; Path=/; HttpOnly"}, ""},
		row{"ordinary/own-domain", csBase + "/x", []string{"Set-Cookie", "o=k; Domain=ordinary.guard.test"}, ""},
		row{"ordinary/adobe", csBase + "/x", []string{"Set-Cookie", "o=k; Domain=.adobe.com"}, ""},
		row{"ordinary/sign-in", csBase + "/x", []string{"Set-Cookie", "o=k; Domain=.adobelogin.com"}, ""},
		row{"ordinary/deletion", csBase + "/x", []string{"Set-Cookie", "sid=; Max-Age=0"}, ""},
		row{"ordinary/empty-domain", csBase + "/x", []string{"Set-Cookie", "o=k; Domain=; Path=/"}, ""},
		row{"ordinary/zone-sibling-host-only", csEcho + "/x", []string{"Set-Cookie", "o=k; Path=/"}, ""},
		row{"ordinary/zone-sibling-domain", csEcho + "/x", []string{"Set-Cookie", "o=k; Domain=echo.sliccy.ai"}, ""},
		row{"ordinary/hostless-explicit-domain", "data:text/plain,x", []string{"Set-Cookie", "o=k; Domain=ordinary.guard.test"}, ""},
	)
	for _, r := range rows {
		for _, plant := range csPlants() {
			t.Run(r.name+"/"+plant.name, func(t *testing.T) {
				params, v := csPlantRun(t, plant, r.url, r.lines)
				if r.refusal != "" {
					if v.forward != nil || len(v.send) != 0 {
						t.Fatalf("%s reached the browser: %s", plant.method, v.forward)
					}
					if v.reply == nil {
						t.Fatalf("%s got no answer", plant.method)
					}
					if w := csDecode(t, v.reply); w.ID != 41 || w.Error == nil || w.Error.Message != r.refusal {
						t.Fatalf("%s: %s, want the refusal %q", plant.method, v.reply, r.refusal)
					}
					return
				}
				if v.reply != nil || v.forward == nil {
					t.Fatalf("%s for an ordinary cookie: reply=%s forward=%v", plant.method, v.reply, v.forward != nil)
				}
				w := csDecode(t, v.forward)
				if got, want := csNormal(t, w.Params), csNormal(t, params); w.Method != plant.method || !reflect.DeepEqual(got, want) {
					t.Fatalf("%s changed on its way to the browser:\n got %s %v\nwant %v", plant.method, w.Method, got, want)
				}
			})
		}
	}
}
