package integration

import (
	"encoding/base64"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

const (
	sfPausedRefusal = "slicc: refused: slicc didn't pass this paused request to the page, so it could be seven's"
	sfPlantRefusal  = "slicc: refused: this origin holds sign-in credentials"
)

type sfRow struct {
	id, url, method string
	params          map[string]any
}

func sfWillBeSent(id, url string) string {
	return `{"sessionId":"$SESSION","method":"Network.requestWillBeSent","params":{"requestId":"` + id + `","loaderId":"L","documentURL":"` + url + `","request":{"url":"` + url + `","headers":{}},"timestamp":1,"wallTime":1,"initiator":{"type":"other"},"type":"XHR"}}`
}

func sfPaused(id, url string) string {
	return `{"sessionId":"$SESSION","method":"Fetch.requestPaused","params":{"requestId":"` + id + `","networkId":"` + id + `","request":{"url":"` + url + `","headers":{}},"resourceType":"XHR","responseStatusCode":200,"responseHeaders":[{"name":"Content-Type","value":"application/json"}]}}`
}

func sfBinary(parts ...string) string {
	return base64.StdEncoding.EncodeToString([]byte(strings.Join(parts, "\x00") + "\x00"))
}

func sfList(pairs ...string) []any {
	var out []any
	for i := 0; i+1 < len(pairs); i += 2 {
		out = append(out, map[string]any{"name": pairs[i], "value": pairs[i+1]})
	}
	return out
}

func sfScript(rows []sfRow) func(seven, allowed string) fakeScript {
	return func(string, string) fakeScript {
		var events []string
		for _, r := range rows {
			events = append(events, sfWillBeSent(r.id, r.url), sfPaused(r.id, r.url))
		}
		return withPage(afterEnable(events))
	}
}

func sfOutcomes(t *testing.T, env *protectEnv, rows []sfRow) ([]callOutcome, string) {
	t.Helper()
	calls := [][]any{{"Network.enable", map[string]any{}, "page"}}
	paused := []string{}
	for _, r := range rows {
		calls = append(calls, []any{r.method, r.params, "page"})
		paused = append(paused, r.id)
	}
	var res struct {
		Out []callOutcome `json:"out"`
	}
	env.evalJSON(t, "linkTest.protect.callsOnPage("+jsArgs("chrome-2", calls, paused)+")", &res)
	raw, _ := json.Marshal(res)
	b := string(raw)
	if len(res.Out) != len(calls) {
		t.Fatalf("calls: %s", b)
	}
	if !res.Out[0].OK {
		t.Fatalf("Network.enable refused: %s", b)
	}
	return res.Out[1:], b
}

func sfRun(t *testing.T, rows []sfRow) ([]callOutcome, string, []string, *protectEnv) {
	t.Helper()
	env, fake := setupFakeProtect(t, sfScript(rows))
	out, b := sfOutcomes(t, env, rows)
	return out, b, fake.received(), env
}

type sfSent struct {
	Method string         `json:"method"`
	Params map[string]any `json:"params"`
}

func sfForwarded(t *testing.T, got []string, r sfRow) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, m := range got {
		var s sfSent
		if json.Unmarshal([]byte(m), &s) != nil || s.Method != r.method || s.Params["requestId"] != r.id {
			continue
		}
		out = append(out, s.Params)
	}
	return out
}

func sfNormal(t *testing.T, v any) any {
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

func sfWantRefused(t *testing.T, rows []sfRow, out []callOutcome, b string, got []string, refusal string) {
	t.Helper()
	for i, r := range rows {
		if o := out[i]; o.OK || o.Error.Message != refusal {
			t.Errorf("%s %s: want %q, got %s", r.method, r.id, refusal, b)
		}
		if fwd := sfForwarded(t, got, r); len(fwd) != 0 {
			t.Errorf("%s %s reached the browser: %v", r.method, r.id, fwd)
		}
	}
}

func sfWantForwarded(t *testing.T, rows []sfRow, out []callOutcome, b string, got []string) {
	t.Helper()
	for i, r := range rows {
		if !out[i].OK {
			t.Errorf("%s %s was refused: %s", r.method, r.id, b)
			continue
		}
		fwd := sfForwarded(t, got, r)
		if len(fwd) != 1 {
			t.Errorf("%s %s reached the browser %d times, want once", r.method, r.id, len(fwd))
			continue
		}
		if want := sfNormal(t, r.params); !reflect.DeepEqual(sfNormal(t, fwd[0]), want) {
			t.Errorf("%s %s changed on its way to the browser:\n got %v\nwant %v", r.method, r.id, fwd[0], want)
		}
	}
}

func sfCommands(prefix, url string, list []any, binary string) []sfRow {
	return []sfRow{
		{prefix + "-fulfill", url, "Fetch.fulfillRequest", map[string]any{"requestId": prefix + "-fulfill", "responseCode": 200, "responseHeaders": list, "body": "e30="}},
		{prefix + "-fulfill-bin", url, "Fetch.fulfillRequest", map[string]any{"requestId": prefix + "-fulfill-bin", "responseCode": 200, "binaryResponseHeaders": binary, "body": "e30="}},
		{prefix + "-cont", url, "Fetch.continueResponse", map[string]any{"requestId": prefix + "-cont", "responseCode": 200, "responseHeaders": list}},
		{prefix + "-cont-bin", url, "Fetch.continueResponse", map[string]any{"requestId": prefix + "-cont-bin", "responseCode": 200, "binaryResponseHeaders": binary}},
	}
}

func TestCDPFetchOnProtectedPausesStaysRefused(t *testing.T) {
	var rows []sfRow
	seven := ""
	env, fake := setupFakeProtect(t, func(s, allowed string) fakeScript {
		seven = s
		for _, c := range []struct{ prefix, url, domain string }{{"pseven", s + "/x", "127.0.0.1"}, {"pvault", "https://vault.sliccy.ai/x", ".sliccy.ai"}} {
			list := sfList("Content-Type", "application/json", "Set-Cookie", "a=bad-host; Path=/", "set-cookie", "b=bad-parent; Domain="+c.domain)
			rows = append(rows, sfCommands(c.prefix, c.url, list, sfBinary("Content-Type: application/json", "Set-Cookie: a=bad-host; Path=/", "set-cookie: b=bad-parent; Domain="+c.domain))...)
		}
		return sfScript(rows)(s, allowed)
	})
	if seven == "" || len(rows) != 8 {
		t.Fatalf("setup: %d rows, seven %q", len(rows), seven)
	}
	calls := [][]any{{"Network.enable", map[string]any{}, "page"}}
	for _, r := range rows {
		calls = append(calls, []any{r.method, r.params, "page"})
	}
	out, b := outcomesOf(t, env, calls)
	if !out[0].OK {
		t.Fatalf("Network.enable refused: %s", b)
	}
	got := fake.received()
	sfWantRefused(t, rows, out[1:], b, got, sfPausedRefusal)
	for _, m := range got {
		if strings.Contains(m, "bad-host") || strings.Contains(m, "bad-parent") {
			t.Errorf("the browser got a cookie planted on a protected pause: %s", m)
		}
	}
}

func TestCDPFetchSetCookieOnSignInPausesIsForwarded(t *testing.T) {
	var rows []sfRow
	for _, c := range []struct{ prefix, url, line string }{
		{"idp-dom", idpOrigin + "/ims/authorize", "sid=open-idp; Domain=.adobelogin.com; Secure; HttpOnly"},
		{"idp-host", idpOrigin + "/ims/authorize", "sid=open-idp-host; Path=/; Secure"},
		{"stg-dom", stgOrigin + "/ims/token", "sid=open-stg; Domain=ims-na1-stg1.adobelogin.com; Secure"},
		{"plain", "", "a=open-plain; Path=/"},
	} {
		rows = append(rows, sfCommands(c.prefix, c.url, sfList("Content-Type", "application/json", "Set-Cookie", c.line), sfBinary("Content-Type: application/json", "Set-Cookie: "+c.line))...)
	}
	env, fake := setupFakeProtect(t, func(seven, allowed string) fakeScript {
		for i := range rows {
			if rows[i].url == "" {
				rows[i].url = allowed + "/x"
			}
		}
		return sfScript(rows)(seven, allowed)
	})
	out, b := sfOutcomes(t, env, rows)
	sfWantForwarded(t, rows, out, b, fake.received())
	credentialLogClean(t, env)
}

func TestCDPFetchUnreadableResponsesAreRefused(t *testing.T) {
	ctl := "sid=bad-ctl\x01; Domain=.adobelogin.com"
	var refused, forwarded []sfRow
	for _, c := range []struct{ prefix, url string }{{"uidp", idpOrigin + "/ims/authorize"}, {"ustg", stgOrigin + "/ims/token"}} {
		refused = append(refused, sfCommands(c.prefix+"-ctl", c.url, sfList("Content-Type", "application/json", "Set-Cookie", ctl), sfBinary("Content-Type: application/json", "Set-Cookie: "+ctl))...)
		refused = append(refused,
			sfRow{c.prefix + "-map", c.url, "Fetch.fulfillRequest", map[string]any{"requestId": c.prefix + "-map", "responseCode": 200, "responseHeaders": map[string]any{"Set-Cookie": "sid=bad-map"}}},
			sfRow{c.prefix + "-badbin", c.url, "Fetch.continueResponse", map[string]any{"requestId": c.prefix + "-badbin", "responseCode": 200, "binaryResponseHeaders": "@@@"}},
			sfRow{c.prefix + "-code", c.url, "Fetch.fulfillRequest", map[string]any{"requestId": c.prefix + "-code", "responseCode": "200", "responseHeaders": sfList("Set-Cookie", "sid=bad-code")}},
			sfRow{c.prefix + "-fold", c.url, "Fetch.fulfillRequest", map[string]any{"requestId": c.prefix + "-fold", "responseCode": 200, "binaryResponseHeaders": sfBinary("Content-Type: application/json", " Set-Cookie: sid=bad-fold")}},
		)
	}
	refused = append(refused,
		sfRow{"unone-fulfill", "", "Fetch.fulfillRequest", map[string]any{"requestId": "unone-fulfill", "responseCode": 200, "responseHeaders": sfList("Set-Cookie", "sid=bad-nourl")}},
		sfRow{"unone-cont", "", "Fetch.continueResponse", map[string]any{"requestId": "unone-cont", "responseCode": 200, "responseHeaders": sfList("Set-Cookie", "sid=bad-nourl")}},
	)
	forwarded = append(forwarded, sfRow{"unone-ok", "", "Fetch.fulfillRequest", map[string]any{"requestId": "unone-ok", "responseCode": 200, "responseHeaders": sfList("Content-Type", "application/json")}})
	rows := append(append([]sfRow{}, forwarded...), refused...)
	out, b, got, env := sfRun(t, rows)
	sfWantForwarded(t, forwarded, out[:len(forwarded)], b, got)
	sfWantRefused(t, refused, out[len(forwarded):], b, got, sfPlantRefusal)
	for _, m := range got {
		if strings.Contains(m, "sid=bad-") {
			t.Errorf("the browser got an unreadable response: %s", m)
		}
	}
	credentialLogClean(t, env)
}
