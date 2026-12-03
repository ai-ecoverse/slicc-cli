package cdp

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/ai-ecoverse/slicc-cli/internal/protect"
)

const (
	clIdp   = "ims-na1.adobelogin.com"
	clSeven = "http://127.0.0.1:7001"
	clHost  = "127.0.0.1"
)

func clGuard(t *testing.T, extra ...string) *guard {
	t.Helper()
	if len(extra) == 0 {
		extra = []string{clSeven}
	}
	return newGuard(protect.MustNew(extra), t.Logf)
}

func clMessage(t *testing.T, method string, params map[string]any) (*message, []byte) {
	t.Helper()
	data := encode(map[string]any{"method": method, "sessionId": "S", "params": params})
	var m message
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	return &m, data
}

func clForward(t *testing.T, v browserVerdict) map[string]any {
	t.Helper()
	if v.forward == nil {
		t.Fatal("the event was dropped")
	}
	var m message
	if err := json.Unmarshal(v.forward, &m); err != nil {
		t.Fatal(err)
	}
	p, ok := decodeObject(m.Params)
	if !ok {
		t.Fatal("the event has no params")
	}
	return p
}

func TestCookieLinesAmbiguous(t *testing.T) {
	for _, c := range []struct {
		name string
		line string
		want bool
	}{
		{"protected-first/control-character", "a=1\x01; Domain=example.test", true},
		{"protected-first/non-host-domain", "a=1; Domain=ad obe/login", true},
		{"protected-first/non-ascii-domain", "a=1; Domain=exämple.test", true},
		{"protected-first/mixed", "a=1; Domain=example.test; Domain=bad/host", true},
		{"ordinary", "a=1; Domain=example.test; Path=/", false},
		{"sign-in", "a=1; Domain=" + clIdp, false},
		{"host-only", "a=1; Path=/", false},
		{"protected-named-is-not-ambiguous", "a=1; Domain=vault.sliccy.ai", false},
		{"quoted", `a=1; Domain=".example.test"`, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := cookieLineAmbiguous(c.line); got != c.want {
				t.Fatalf("cookieLineAmbiguous(%q) = %v, want %v", c.line, got, c.want)
			}
		})
	}
}

func TestCookieLinesIssues(t *testing.T) {
	for _, c := range []struct {
		name    string
		details string
		guarded bool
	}{
		{"protected-first/raw-line-protected-domain", `{"cookieIssueDetails":{"cookie":{"name":"a","path":"/","domain":"example.test"},"rawCookieLine":"a=1; Domain=vault.sliccy.ai"}}`, true},
		{"protected-first/raw-line-seven-host", `{"cookieIssueDetails":{"cookie":{"name":"a","path":"/","domain":"example.test"},"rawCookieLine":"a=1; Domain=` + clHost + `"}}`, true},
		{"protected-first/raw-line-ambiguous", `{"cookieIssueDetails":{"cookie":{"name":"a","path":"/","domain":"example.test"},"rawCookieLine":"a=1; Domain=bad/host"}}`, true},
		{"protected-first/cookie-domain", `{"cookieIssueDetails":{"cookie":{"name":"a","path":"/","domain":".sliccy.ai"}}}`, true},
		{"protected-first/cookie-url", `{"cookieIssueDetails":{"cookieUrl":"https://vault.sliccy.ai/x"}}`, true},
		{"unknown-cookie-issue", `{"cookieIssueDetails":{"rawCookieLine":"a=1; Domain=example.test"}}`, true},
		{"ordinary", `{"cookieIssueDetails":{"cookie":{"name":"a","path":"/","domain":"example.test"},"cookieUrl":"https://example.test/","rawCookieLine":"a=1; Domain=example.test"}}`, false},
		{"sign-in", `{"cookieIssueDetails":{"cookie":{"name":"a","path":"/","domain":".adobelogin.com"},"cookieUrl":"https://` + clIdp + `/x","rawCookieLine":"a=1; Domain=adobelogin.com"}}`, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := clGuard(t)
			var v any
			if err := json.Unmarshal([]byte(c.details), &v); err != nil {
				t.Fatal(err)
			}
			g.mu.Lock()
			defer g.mu.Unlock()
			if got := g.issueNamesLocked("S", "", v, 0); got != c.guarded {
				t.Fatalf("issue guarded = %v, want %v", got, c.guarded)
			}
		})
	}
}

func clEntryLine(line any) map[string]any {
	return map[string]any{"blockedReasons": []any{}, "cookieLine": line}
}

func clEntryCookie(domain string) map[string]any {
	return map[string]any{"blockedReasons": []any{}, "cookie": map[string]any{"name": "c", "value": "v", "domain": domain, "path": "/"}}
}

func TestCookieLinesAssociated(t *testing.T) {
	for _, c := range []struct {
		name       string
		entry      map[string]any
		kept       int
		wantCookie bool
		wantAuth   bool
	}{
		{"protected-first/seven-cookie", clEntryCookie(clHost), 0, false, false},
		{"protected-first/protected-line", clEntryLine("a=1; Domain=vault.sliccy.ai"), 0, false, false},
		{"protected-first/ambiguous-line", clEntryLine("a=1\x01; Domain=example.test"), 0, false, true},
		{"protected-first/non-string-line", clEntryLine(7), 0, false, true},
		{"ordinary", clEntryCookie("example.test"), 1, true, true},
		{"sign-in", clEntryCookie(clIdp), 1, true, true},
		{"sign-in-line", clEntryLine("a=1; Domain=" + clIdp), 1, true, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := clGuard(t)
			p := map[string]any{"associatedCookies": []any{c.entry}, "headers": map[string]any{"Cookie": "s=1", "Authorization": "Bearer x"}}
			stripRequestExtra(p, false, g.dropAssociated(p, "associatedCookies"))
			if list, _ := p["associatedCookies"].([]any); len(list) != c.kept {
				t.Fatalf("kept %d entries, want %d", len(list), c.kept)
			}
			h, _ := p["headers"].(map[string]any)
			if _, has := h["Cookie"]; has != c.wantCookie {
				t.Fatalf("Cookie header present = %v, want %v", has, c.wantCookie)
			}
			if _, has := h["Authorization"]; has != c.wantAuth {
				t.Fatalf("Authorization header present = %v, want %v", has, c.wantAuth)
			}
		})
	}
}

func TestCookieLinesSetCookieHeaders(t *testing.T) {
	for _, c := range []struct {
		name      string
		headers   any
		ambiguous bool
	}{
		{"protected-first/map", map[string]any{"Set-Cookie": "a=1\x01; Domain=example.test"}, true},
		{"protected-first/list", []any{map[string]any{"name": "Set-Cookie", "value": "a=1; Domain=bad/host"}}, true},
		{"protected-first/second-line", map[string]any{"set-cookie": "a=1; Domain=example.test\nb=1; Domain=bad/host"}, true},
		{"protected-first/set-cookie2", map[string]any{"Set-Cookie2": "a=1; Domain=bad/host"}, true},
		{"ordinary", map[string]any{"Set-Cookie": "a=1; Domain=example.test"}, false},
		{"sign-in", []any{map[string]any{"name": "Set-Cookie", "value": "a=1; Domain=" + clIdp}}, false},
		{"other-header", map[string]any{"X-Note": "a=1; Domain=bad/host"}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := setCookieAmbiguous(c.headers); got != c.ambiguous {
				t.Fatalf("setCookieAmbiguous = %v, want %v", got, c.ambiguous)
			}
		})
	}
}

func TestCookieLinesHeadersText(t *testing.T) {
	for _, c := range []struct {
		line      string
		ambiguous bool
	}{
		{"a=1; Domain=bad/host", true},
		{"a=1\x01", true},
		{"a=1; Domain=example.test", false},
		{"a=1; Domain=" + clIdp, false},
	} {
		r := map[string]any{"headersText": "HTTP/1.1 200 OK\r\nSet-Cookie: " + c.line + "\r\n\r\n"}
		if got := responseCookiesMatch(r, cookieLineAmbiguous); got != c.ambiguous {
			t.Errorf("headersText line %q: ambiguous = %v, want %v", c.line, got, c.ambiguous)
		}
	}
}

func TestCookieLinesResponseEvent(t *testing.T) {
	for _, c := range []struct {
		name   string
		url    string
		cookie string
		strip  bool
	}{
		{"protected-first/ambiguous-line", "https://example.test/x", "a=1; Domain=bad/host", true},
		{"protected-first/protected-url", clSeven + "/x", "a=1; Domain=example.test", true},
		{"ordinary", "https://example.test/x", "a=1; Domain=example.test", false},
		{"sign-in", "https://" + clIdp + "/ims/token", "a=1; Domain=" + clIdp, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := clGuard(t)
			m, data := clMessage(t, "Network.responseReceived", map[string]any{
				"requestId": "r1",
				"response": map[string]any{
					"url":            c.url,
					"headers":        map[string]any{"Set-Cookie": c.cookie, "X-Kept": "k"},
					"requestHeaders": map[string]any{"Cookie": "s=1", "Authorization": "Bearer x"},
				},
			})
			g.mu.Lock()
			v := g.responseEvent(m, data)
			g.mu.Unlock()
			p := clForward(t, v)
			r, _ := p["response"].(map[string]any)
			h, _ := r["headers"].(map[string]any)
			if _, has := h["Set-Cookie"]; has == c.strip {
				t.Fatalf("Set-Cookie present = %v, want %v", has, !c.strip)
			}
			if h["X-Kept"] != "k" {
				t.Fatalf("X-Kept lost: %v", h)
			}
		})
	}
}

func TestCookieLinesRedirectEvent(t *testing.T) {
	g := clGuard(t)
	m, data := clMessage(t, "Network.requestWillBeSent", map[string]any{
		"requestId": "r1",
		"request":   map[string]any{"url": "https://example.test/next", "headers": map[string]any{"Cookie": "a=v"}},
		"redirectResponse": map[string]any{
			"url":     "https://example.test/start",
			"headers": map[string]any{"Set-Cookie": "a=1; Domain=bad/host"},
		},
	})
	g.mu.Lock()
	v := g.requestEvent(m, data)
	g.mu.Unlock()
	p := clForward(t, v)
	redirect, _ := p["redirectResponse"].(map[string]any)
	rh, _ := redirect["headers"].(map[string]any)
	if _, has := rh["Set-Cookie"]; has {
		t.Fatal("an ambiguous Set-Cookie line reached the client")
	}
	req, _ := p["request"].(map[string]any)
	hdr, _ := req["headers"].(map[string]any)
	if _, has := hdr["Cookie"]; has {
		t.Fatal("the request Cookie header stayed after an ambiguous redirect line")
	}
}

func TestCookieLinesResponseExtra(t *testing.T) {
	for _, c := range []struct {
		name  string
		extra map[string]any
		strip bool
	}{
		{"protected-first/ambiguous-header", map[string]any{"headers": map[string]any{"Set-Cookie": "a=1; Domain=bad/host"}}, true},
		{"protected-first/ambiguous-text", map[string]any{"headersText": "HTTP/1.1 200 OK\r\nSet-Cookie: a=1\x01\r\n\r\n"}, true},
		{"ordinary", map[string]any{"headers": map[string]any{"Set-Cookie": "a=1; Domain=example.test"}}, false},
		{"sign-in", map[string]any{"headers": map[string]any{"Set-Cookie": "a=1; Domain=" + clIdp}}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := clGuard(t)
			p := map[string]any{"blockedCookies": []any{}}
			for k, v := range c.extra {
				p[k] = v
			}
			g.responseExtra(p, false)
			h, _ := p["headers"].(map[string]any)
			text, _ := p["headersText"].(string)
			has := h["Set-Cookie"] != nil || strings.Contains(text, "Set-Cookie")
			if has == c.strip {
				t.Fatalf("Set-Cookie present = %v, want %v", has, !c.strip)
			}
		})
	}
}

func TestCookieLinesTrustTokens(t *testing.T) {
	g := clGuard(t, clSeven, "https://"+clIdp)
	list := []any{
		map[string]any{"issuerOrigin": clSeven, "count": 1},
		map[string]any{"issuerOrigin": "https://vault.sliccy.ai", "count": 2},
		map[string]any{"issuerOrigin": "https://" + clIdp, "count": 3},
		map[string]any{"issuerOrigin": "https://example.test", "count": 4},
	}
	got, _ := g.filterTrustTokens(list).([]any)
	var origins []string
	for _, item := range got {
		e, _ := item.(map[string]any)
		origins = append(origins, e["issuerOrigin"].(string))
	}
	if want := []string{"https://example.test"}; !slices.Equal(origins, want) {
		t.Fatalf("got %v, want %v", origins, want)
	}
	g = clGuard(t)
	got, _ = g.filterTrustTokens(list).([]any)
	if len(got) != 2 {
		t.Fatalf("an unprotected sign-in issuer must stay: kept %d entries, want 2", len(got))
	}
	if kept := g.filterTrustTokens("x"); kept != "x" {
		t.Fatalf("a non-list answer changed: %v", kept)
	}
}

func TestCookieLinesResultKinds(t *testing.T) {
	if got := resultKind("Storage.getTrustTokens"); got != kindTrustTokens {
		t.Fatalf("Storage.getTrustTokens kind = %v", got)
	}
	if got := resultKind("Storage.getAffectedUrlsForThirdPartyCookieMetadata"); got != kindAffectedURLs {
		t.Fatalf("Storage.getAffectedUrlsForThirdPartyCookieMetadata kind = %v", got)
	}
	if got := resultKind("Network.getCookies"); got != kindCookies {
		t.Fatalf("Network.getCookies kind = %v", got)
	}
}

func clNested(depth int) any {
	var v any = "leaf"
	for range depth {
		v = map[string]any{"k": v}
	}
	return v
}

func TestCookieLinesStorageDepth(t *testing.T) {
	for _, c := range []struct {
		name   string
		method string
		depth  int
		want   bool
	}{
		{"protected-first/dom-storage-too-deep", "DOMStorage.getDOMStorageItems", maxScanDepth + 2, true},
		{"protected-first/indexeddb-too-deep", "IndexedDB.requestDatabaseNames", maxScanDepth + 2, true},
		{"protected-first/storage-too-deep", "Storage.getUsageAndQuota", maxScanDepth + 2, true},
		{"shallow", "DOMStorage.getDOMStorageItems", 3, false},
		{"exempt-method", "Storage.getCookies", maxScanDepth + 2, false},
		{"other-domain", "Runtime.evaluate", maxScanDepth + 2, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := storageMethod(c.method) && tooDeep(map[string]any{"storageId": clNested(c.depth)}, 0)
			if got != c.want {
				t.Fatalf("refused = %v, want %v", got, c.want)
			}
		})
	}
	t.Run("rule", func(t *testing.T) {
		deep := &command{method: "DOMStorage.getDOMStorageItems", params: map[string]any{"storageId": clNested(maxScanDepth + 2)}}
		if got := storageDepthRule(deep); got != refusedDeep {
			t.Fatalf("got %q, want %q", got, refusedDeep)
		}
		ok := &command{method: "DOMStorage.getDOMStorageItems", params: map[string]any{"storageId": map[string]any{"securityOrigin": "https://example.test", "isLocalStorage": true}}}
		if got := storageDepthRule(ok); got != "" {
			t.Fatalf("an ordinary storage command was refused: %q", got)
		}
	})
	t.Run("event", func(t *testing.T) {
		g := clGuard(t)
		deep := encode(map[string]any{"method": "DOMStorage.domStorageItemAdded", "params": map[string]any{"storageId": clNested(maxScanDepth + 2)}})
		var m message
		if err := json.Unmarshal(deep, &m); err != nil {
			t.Fatal(err)
		}
		if !g.storageEventDropped(&m) {
			t.Fatal("a storage event nested too deeply to check was delivered")
		}
		shallow := encode(map[string]any{"method": "DOMStorage.domStorageItemAdded", "params": map[string]any{"storageId": clNested(3)}})
		if err := json.Unmarshal(shallow, &m); err != nil {
			t.Fatal(err)
		}
		if g.storageEventDropped(&m) {
			t.Fatal("an ordinary storage event was dropped")
		}
	})
}
