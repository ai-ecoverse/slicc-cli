package integration

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/ai-ecoverse/slicc-cli/internal/protect"
)

const (
	idpOrigin = "https://ims-na1.adobelogin.com"
	stgOrigin = "https://ims-na1-stg1.adobelogin.com"
)

func scriptedAnswers(answers map[string]string, after map[string][]string) fakeScript {
	return func(method string, _ json.RawMessage) (string, []string) {
		if r, ok := answers[method]; ok {
			return r, after[method]
		}
		return "{}", after[method]
	}
}

func credentialLogClean(t *testing.T, env *protectEnv) {
	t.Helper()
	log := env.a.stderr.String()
	for _, leak := range []string{"secret", "adobelogin"} {
		if strings.Contains(log, leak) {
			t.Errorf("slicc's debug log names %q:\n%s", leak, log)
		}
	}
}

func withPage(script fakeScript) fakeScript {
	page := guardWaitScript("{}")
	return func(method string, params json.RawMessage) (string, []string) {
		switch method {
		case "Target.createTarget", "Target.attachToTarget", "Browser.getVersion", "Page.getFrameTree":
			return page(method, params)
		}
		return script(method, params)
	}
}

func outcomesOf(t *testing.T, env *protectEnv, calls [][]any) ([]callOutcome, string) {
	t.Helper()
	var r struct {
		Out []callOutcome `json:"out"`
	}
	env.evalJSON(t, "linkTest.protect.callsOnPage("+jsArgs("chrome-2", calls)+")", &r)
	b, _ := json.Marshal(r)
	if len(r.Out) != len(calls) {
		t.Fatalf("calls: %s", b)
	}
	return r.Out, string(b)
}

func TestCDPSignInCookiesAreOrdinaryOnRead(t *testing.T) {
	jarOf := func(sevenHost string) string {
		return `{"cookies":[` +
			`{"name":"seven","value":"secret-seven","domain":"` + sevenHost + `","path":"/"},` +
			`{"name":"zone","value":"secret-zone","domain":".sliccy.ai","path":"/"},` +
			`{"name":"chipsseven","value":"secret-chipsseven","domain":"cdn.example.test","path":"/","partitionKey":{"topLevelSite":"https://vault.sliccy.ai","hasCrossSiteAncestor":true}},` +
			`{"name":"idp","value":"open-idp","domain":"ims-na1.adobelogin.com","path":"/"},` +
			`{"name":"parent","value":"open-parent","domain":".adobelogin.com","path":"/"},` +
			`{"name":"stg","value":"open-stg","domain":"IMS-NA1-STG1.adobelogin.com.","path":"/"},` +
			`{"name":"chips","value":"open-chips","domain":"cdn.example.test","path":"/","partitionKey":{"topLevelSite":"https://adobelogin.com","hasCrossSiteAncestor":true}},` +
			`{"name":"plain","value":"kept-plain","domain":"localhost","path":"/"},` +
			`{"name":"adobe","value":"kept-adobe","domain":".adobe.com","path":"/"}]}`
	}
	env, _ := setupFakeProtect(t, func(seven, _ string) fakeScript {
		jar := jarOf(strings.TrimPrefix(strings.Split(seven, ":")[1], "//"))
		return withPage(scriptedAnswers(map[string]string{
			"Network.getAllCookies": jar,
			"Network.getCookies":    jar,
			"Storage.getCookies":    jar,
			"Page.getCookies":       jar,
		}, nil))
	})
	calls := [][]any{
		{"Network.getAllCookies", map[string]any{}},
		{"Network.getCookies", map[string]any{"urls": []string{idpOrigin + "/ims/authorize", env.allowed + "/"}}},
		{"Network.getCookies", map[string]any{}},
		{"Storage.getCookies", map[string]any{}},
		{"Page.getCookies", map[string]any{}, "page"},
	}
	out, b := outcomesOf(t, env, calls)
	for i, o := range out {
		text := string(o.Result)
		if !o.OK || strings.Contains(text, "secret") || !strings.Contains(text, "open-idp") || !strings.Contains(text, "open-parent") || !strings.Contains(text, "open-stg") || !strings.Contains(text, "open-chips") || !strings.Contains(text, "kept-plain") || !strings.Contains(text, "kept-adobe") {
			t.Errorf("call %d %s: want the sign-in and ordinary cookies returned and the protected ones withheld, got %s", i, o.Method, b)
		}
	}
	credentialLogClean(t, env)
}

func transcriptCount(msgs []string, method string) int {
	n := 0
	for _, m := range msgs {
		if strings.Contains(m, `"method":"`+method+`"`) {
			n++
		}
	}
	return n
}

func TestCDPSignInWritesAndStorageAreOrdinary(t *testing.T) {
	env, fake := setupFakeProtect(t, func(string, string) fakeScript { return withPage(scriptedAnswers(nil, nil)) })
	partition := map[string]any{"topLevelSite": "https://adobelogin.com", "hasCrossSiteAncestor": false}
	calls := [][]any{
		{"Network.setCookie", map[string]any{"name": "w", "value": "1", "url": idpOrigin + "/"}},
		{"Network.setCookie", map[string]any{"name": "w", "value": "2", "domain": ".adobelogin.com", "path": "/"}},
		{"Network.setCookie", map[string]any{"name": "w", "value": "3", "url": env.allowed + "/", "secure": true, "partitionKey": partition}},
		{"Network.setCookies", map[string]any{"cookies": []any{map[string]any{"name": "w", "value": "4", "domain": "ims-na1.adobelogin.com", "path": "/"}}}},
		{"Network.deleteCookies", map[string]any{"name": "w", "url": idpOrigin + "/"}},
		{"Page.deleteCookie", map[string]any{"cookieName": "w", "url": idpOrigin + "/ims"}, "page"},
		{"Storage.setCookies", map[string]any{"cookies": []any{map[string]any{"name": "w", "value": "5", "domain": "ims-na1-stg1.adobelogin.com", "path": "/"}}}},
		{"DOMStorage.getDOMStorageItems", map[string]any{"storageId": map[string]any{"securityOrigin": idpOrigin, "isLocalStorage": true}}, "page"},
		{"IndexedDB.requestDatabaseNames", map[string]any{"securityOrigin": stgOrigin}, "page"},
		{"CacheStorage.requestCacheNames", map[string]any{"securityOrigin": idpOrigin}, "page"},
		{"Storage.getUsageAndQuota", map[string]any{"origin": idpOrigin}},
	}
	out, b := outcomesOf(t, env, calls)
	want := map[string]int{}
	for i, o := range out {
		want[o.Method]++
		if !o.OK {
			t.Errorf("call %d %s: a sign-in origin is ordinary, but it was refused: %s", i, o.Method, b)
		}
	}
	got := fake.received()
	for method, n := range want {
		if c := transcriptCount(got, method); c != n {
			t.Errorf("%s reached the browser %d times, want %d", method, c, n)
		}
	}
	credentialLogClean(t, env)
}

func TestCDPAnswersDropOnlyProtectedEntries(t *testing.T) {
	var sevenOrigin string
	env, fake := setupFakeProtect(t, func(seven, _ string) fakeScript {
		sevenOrigin = seven
		return withPage(scriptedAnswers(map[string]string{
			"Storage.getTrustTokens":                             `{"tokens":[{"issuerOrigin":"` + idpOrigin + `","count":1},{"issuerOrigin":"` + seven + `","count":2},{"issuerOrigin":"https://example.test","count":3}]}`,
			"Storage.getAffectedUrlsForThirdPartyCookieMetadata": `{"matchedUrls":["` + idpOrigin + `/a","` + seven + `/b","https://example.test/c"]}`,
		}, nil))
	})
	out, b := outcomesOf(t, env, [][]any{
		{"Storage.getTrustTokens", map[string]any{}},
		{"Storage.getAffectedUrlsForThirdPartyCookieMetadata", map[string]any{"contexts": []any{}}},
	})
	if out[0].OK || out[0].Error.Message != "slicc: refused: "+protect.SurfaceReason() {
		t.Errorf("call 0 %s: want the command-scope refusal, got %s", out[0].Method, b)
	}
	if n := transcriptCount(fake.received(), "Storage.getTrustTokens"); n != 0 {
		t.Errorf("Storage.getTrustTokens reached the browser %d times, want 0", n)
	}
	for i, o := range out[1:] {
		i++
		text := string(o.Result)
		if !o.OK || strings.Contains(text, strings.TrimPrefix(sevenOrigin, "http://")) || !strings.Contains(text, "adobelogin.com") || !strings.Contains(text, "example.test") {
			t.Errorf("call %d %s: want the sign-in and ordinary entries kept and the protected one dropped, got %s", i, o.Method, b)
		}
	}
}

func TestCDPStorageParametersNestedTooDeeplyAreRefused(t *testing.T) {
	env, fake := setupFakeProtect(t, func(string, string) fakeScript { return withPage(scriptedAnswers(nil, nil)) })
	var deep any = "leaf"
	for range 40 {
		deep = map[string]any{"k": deep}
	}
	out, b := outcomesOf(t, env, [][]any{
		{"DOMStorage.getDOMStorageItems", map[string]any{"storageId": deep}, "page"},
		{"DOMStorage.getDOMStorageItems", map[string]any{"storageId": map[string]any{"securityOrigin": env.allowed, "isLocalStorage": true}}, "page"},
	})
	if out[0].OK || !strings.Contains(out[0].Error.Message, "nested too deeply") {
		t.Errorf("a deeply nested storage command: %s", b)
	}
	if !out[1].OK {
		t.Errorf("the control storage command was refused: %s", b)
	}
	if n := transcriptCount(fake.received(), "DOMStorage.getDOMStorageItems"); n != 1 {
		t.Errorf("DOMStorage.getDOMStorageItems reached the browser %d times, want 1", n)
	}
}

func TestCDPProtectedCookieWritesStayRefused(t *testing.T) {
	env, fake := setupFakeProtect(t, func(string, string) fakeScript { return withPage(scriptedAnswers(nil, nil)) })
	calls := [][]any{
		{"Network.setCookie", map[string]any{"name": "w", "value": "secret-w1", "domain": ".sliccy.ai", "path": "/"}},
		{"Network.setCookie", map[string]any{"name": "w", "value": "secret-w2", "url": "https://vault.sliccy.ai/"}},
		{"Network.deleteCookies", map[string]any{"name": "secret-w3", "domain": "sliccy.ai"}},
		{"Network.clearBrowserCookies", map[string]any{}},
		{"Storage.clearCookies", map[string]any{}},
		{"Network.setCookie", map[string]any{"name": "plain", "value": "kept", "url": env.allowed + "/"}},
	}
	out, b := outcomesOf(t, env, calls)
	for i, o := range out {
		if i < 5 && (o.OK || o.Error.Message != "slicc: refused: cookies on seven's origin") {
			t.Errorf("call %d %s: want the protected refusal, got %s", i, o.Method, b)
		}
		if i == 5 && !o.OK {
			t.Errorf("call %d %s: the control was refused: %s", i, o.Method, b)
		}
	}
	got := fake.received()
	for _, method := range []string{"Network.clearBrowserCookies", "Storage.clearCookies"} {
		if n := transcriptCount(got, method); n != 0 {
			t.Errorf("%s reached the browser %d times", method, n)
		}
	}
	if n := transcriptCount(got, "Network.setCookie"); n != 1 {
		t.Errorf("Network.setCookie reached the browser %d times, want only the control", n)
	}
	if n := transcriptCount(got, "Network.deleteCookies"); n != 0 {
		t.Errorf("a protected Network.deleteCookies reached the browser %d times", n)
	}
	for _, m := range got {
		if strings.Contains(m, "secret-w") {
			t.Errorf("the browser got %s", m)
		}
	}
}

func eventScript(seven, allowed string) []string {
	ev := func(method, params string) string {
		return `{"method":"` + method + `","params":` + params + `}`
	}
	return []string{
		netEvent("requestWillBeSent", `{"requestId":"idp","request":{"url":"`+idpOrigin+`/ims/token","headers":{"Cookie":"s=open-rq","Authorization":"Bearer kept-auth"}}}`),
		netEvent("requestWillBeSentExtraInfo", `{"requestId":"idp","associatedCookies":[{"blockedReasons":[],"cookie":{"name":"s","value":"open-assoc","domain":"ims-na1.adobelogin.com","path":"/"}}],"headers":{"Cookie":"s=open-xrq"}}`),
		netEvent("responseReceived", `{"requestId":"idp","response":{"url":"`+idpOrigin+`/ims/token","headers":{"Set-Cookie":"s=open-resp-hdr"},"requestHeaders":{"Cookie":"s=open-resp-reqhdr"},"headersText":"HTTP/1.1 200 OK\r\nSet-Cookie: s=open-resp-text\r\n\r\n"}}`),
		netEvent("responseReceivedExtraInfo", `{"requestId":"idp","statusCode":200,"headers":{"Set-Cookie":"s=open-xrs"},"blockedCookies":[{"blockedReasons":["SecureOnly"],"cookieLine":"s=open-line; Domain=.adobelogin.com"}]}`),
		netEvent("loadingFinished", `{"requestId":"idp","timestamp":1,"encodedDataLength":1}`),
		ev("Fetch.requestPaused", `{"requestId":"fidp","request":{"url":"`+idpOrigin+`/ims/authorize","headers":{"Cookie":"s=open-fetch-req"}},"resourceType":"XHR","responseStatusCode":200,"responseHeaders":[{"name":"Set-Cookie","value":"s=open-fetch-set"}]}`),
		netEvent("webSocketCreated", `{"requestId":"ws","url":"wss://ims-na1.adobelogin.com/socket"}`),
		netEvent("webSocketWillSendHandshakeRequest", `{"requestId":"ws","timestamp":1,"wallTime":1,"request":{"headers":{"Cookie":"s=open-ws"}}}`),
		ev("DOMStorage.domStorageItemAdded", `{"storageId":{"securityOrigin":"`+idpOrigin+`","isLocalStorage":true},"key":"k","newValue":"open-dom"}`),
		ev("Storage.indexedDBContentUpdated", `{"origin":"`+stgOrigin+`","storageKey":"`+stgOrigin+`/","bucketId":"b","databaseName":"open-idb","objectStoreName":"o"}`),
		netEvent("requestWillBeSent", `{"requestId":"sev","request":{"url":"`+seven+`/x","headers":{"Cookie":"s=secret-sevenrq"}}}`),
		netEvent("responseReceived", `{"requestId":"sev","response":{"url":"`+seven+`/x","headers":{"Set-Cookie":"s=secret-sevenrs"}}}`),
		netEvent("requestWillBeSent", `{"requestId":"plain","request":{"url":"`+allowed+`/x","headers":{"Cookie":"a=kept-cookie"}}}`),
		netEvent("requestWillBeSent", `{"requestId":"end","request":{"url":"`+allowed+`/end","headers":{}}}`),
		netEvent("loadingFinished", `{"requestId":"end","timestamp":1,"encodedDataLength":1}`),
	}
}

func TestCDPSignInEventsAreOrdinary(t *testing.T) {
	env, _ := setupFakeProtect(t, func(seven, allowed string) fakeScript {
		return afterEnable(eventScript(seven, allowed))
	})
	var r struct {
		Events []struct {
			Method string `json:"method"`
			Text   string `json:"text"`
		} `json:"events"`
	}
	env.evalJSON(t, "linkTest.protect.eventsAfter("+jsArgs("chrome-2", [][]any{{"Network.enable", map[string]any{}}}, "Network.loadingFinished", "end")+")", &r)
	b, _ := json.Marshal(r)
	sevenEvents := 0
	for _, e := range r.Events {
		if strings.Contains(e.Text, "secret") {
			t.Errorf("%s carried a protected cookie: %s", e.Method, e.Text)
		}
		if strings.Contains(e.Text, `"requestId":"sev"`) && (e.Method == "Network.requestWillBeSent" || e.Method == "Network.responseReceived") {
			sevenEvents++
		}
	}
	if sevenEvents != 2 {
		t.Errorf("the protected request's two events must arrive without their cookie fields, got %d: %s", sevenEvents, b)
	}
	for _, kept := range []string{"kept-auth", "kept-cookie", "open-rq", "open-xrq", "open-assoc", "open-resp-hdr", "open-resp-reqhdr", "open-resp-text", "open-xrs", "open-line", "open-fetch-req", "open-fetch-set", "open-ws", "open-dom", "open-idb", "/ims/token", "/ims/authorize", "wss://ims-na1.adobelogin.com/socket"} {
		if !strings.Contains(string(b), kept) {
			t.Errorf("an event lost %s: %s", kept, b)
		}
	}
	credentialLogClean(t, env)
}

func TestCDPKeepsSignInPagesDrivable(t *testing.T) {
	page := idpOrigin + "/ims/authorize/v2"
	info := `{"targetId":"T1","type":"page","url":"` + page + `","title":"Sign in","attached":false}`
	env, _ := setupFakeProtect(t, func(string, string) fakeScript {
		attach := guardWaitScript("{}")
		return func(method string, params json.RawMessage) (string, []string) {
			switch method {
			case "Target.createTarget":
				return `{"targetId":"T1"}`, []string{`{"method":"Target.targetCreated","sessionId":"RELAY","params":{"targetInfo":` + info + `}}`}
			case "Page.getFrameTree":
				return `{"frameTree":{"frame":{"id":"T1","loaderId":"L0","url":"` + page + `","securityOrigin":"` + idpOrigin + `","mimeType":"text/html"}}}`, nil
			case "Target.getTargets":
				return `{"targetInfos":[` + info + `]}`, nil
			case "Target.attachToTarget":
				result, after := attach(method, params)
				for i := range after {
					after[i] = strings.Replace(after[i], `"url":"about:blank"`, `"url":"`+page+`"`, 1)
				}
				return result, after
			}
			return attach(method, params)
		}
	})
	var r map[string]cdpOutcome
	var raw map[string]json.RawMessage
	env.evalJSON(t, "linkTest.protect.drivePage("+jsArgs("chrome-2", page)+")", &raw)
	b, _ := json.Marshal(raw)
	if err := json.Unmarshal(b, &r); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"create", "targets", "attach", "navigate", "evaluate", "document", "click", "fill"} {
		if !r[k].OK {
			t.Errorf("%s on a sign-in page: %s", k, b)
		}
	}
	if !strings.Contains(string(raw["targets"]), page) {
		t.Errorf("the sign-in page's listing lost its URL: %s", raw["targets"])
	}
}

func cookieIssue(id, details string) string {
	return `{"method":"Audits.issueAdded","params":{"issue":{"code":"CookieIssue","issueId":"` + id + `","details":{"cookieIssueDetails":{` + details + `"cookieWarningReasons":[],"cookieExclusionReasons":["ExcludeSameSiteStrict"],"operation":"SetCookie"}}}}}`
}

func deprecationIssue(id, url string) string {
	return `{"method":"Audits.issueAdded","params":{"issue":{"code":"DeprecationIssue","issueId":"` + id + `","details":{"deprecationIssueDetails":{"sourceCodeLocation":{"url":"` + url + `","lineNumber":1,"columnNumber":1},"type":"X"}}}}}`
}

func TestCDPCookieIssuesDropOnlyProtectedOnes(t *testing.T) {
	env, _ := setupFakeProtect(t, func(seven, allowed string) fakeScript {
		host := strings.TrimPrefix(strings.Split(seven, ":")[1], "//")
		return scriptedAnswers(nil, map[string][]string{"Network.enable": {
			cookieIssue("secret-sevenraw", `"cookie":{"name":"s","path":"/","domain":"example.test"},"rawCookieLine":"s=1; Domain=`+host+`",`),
			cookieIssue("secret-sevenurl", `"cookieUrl":"`+seven+`/x",`),
			cookieIssue("secret-sevendomain", `"cookie":{"name":"s","path":"/","domain":".sliccy.ai"},`),
			cookieIssue("secret-rawonly", `"rawCookieLine":"s=1",`),
			cookieIssue("open-req", `"request":{"requestId":"r1","url":"`+idpOrigin+`/ims/token"},"rawCookieLine":"s=1",`),
			cookieIssue("open-domain", `"cookie":{"name":"s","path":"/","domain":".adobelogin.com"},`),
			cookieIssue("open-url", `"cookieUrl":"`+stgOrigin+`/x",`),
			deprecationIssue("open-dep", idpOrigin+"/ims/app.js"),
			cookieIssue("kept-issue", `"cookie":{"name":"a","path":"/","domain":"example.test"},"cookieUrl":"https://example.test/","request":{"requestId":"q","url":"https://example.test/"},"rawCookieLine":"a=1; Domain=example.test",`),
			deprecationIssue("kept-dep", allowed+"/app.js"),
			netEvent("loadingFinished", `{"requestId":"end","timestamp":1,"encodedDataLength":1}`),
		}})
	})
	var r struct {
		Events []struct {
			Method string `json:"method"`
			Text   string `json:"text"`
		} `json:"events"`
	}
	env.evalJSON(t, "linkTest.protect.eventsAfter("+jsArgs("chrome-2", [][]any{{"Network.enable", map[string]any{}}}, "Network.loadingFinished", "end")+")", &r)
	b, _ := json.Marshal(r)
	for _, e := range r.Events {
		if strings.Contains(e.Text, "secret") {
			t.Errorf("%s reached the page: %s", e.Method, e.Text)
		}
	}
	for _, kept := range []string{"kept-issue", "kept-dep", "open-req", "open-domain", "open-url", "open-dep"} {
		if !strings.Contains(string(b), kept) {
			t.Errorf("the control %s was dropped: %s", kept, b)
		}
	}
	credentialLogClean(t, env)
}
