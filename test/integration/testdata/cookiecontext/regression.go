package cdp

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/ai-ecoverse/slicc-cli/internal/protect"
)

const (
	ccPage           = "CC-PAGE"
	ccPageSession    = "S-CC-PAGE"
	ccGuardSession   = "S-CC-GUARD"
	ccBrowserSession = "S-CC-BROWSER"
	ccNestedSession  = "S-CC-NESTED"
	ccBrowserTarget  = "CC-BROWSER-TARGET"
	ccShared         = "CTX-CC-SHARED"
	ccDefault        = "CTX-CC-DEFAULT"
	ccOwn            = "CTX-CC-OWN"
	ccForeign        = "CTX-CC-FOREIGN"
	ccRefused        = "slicc: refused: a cookie command may name only a live browser context this connection created, on the root connection or a browser session it attached"
	ccCookies        = "slicc: refused: " + refusedCookies
)

var ccChildren = []struct{ name, target, session, typ, url string }{
	{"iframe", "CC-IFRAME", "S-CC-IFRAME", "iframe", "https://frame.other.test/inner"},
	{"service_worker", "CC-SW", "S-CC-SW", "service_worker", "https://page.ordinary.test/sw.js"},
	{"worker", "CC-WORKER", "S-CC-WORKER", "worker", "https://page.ordinary.test/w.js"},
	{"shared_worker", "CC-SHARED", "S-CC-SHARED", "shared_worker", "https://page.ordinary.test/shared.js"},
}

type ccWire struct {
	t      *testing.T
	g      *guard
	chrome []string
	client []string
}

func ccNew(t *testing.T) *ccWire {
	t.Helper()
	o, err := protect.New([]string{"https://seven.sliccy.ai", "https://vault.sliccy.ai"})
	if err != nil {
		t.Fatal(err)
	}
	w := &ccWire{t: t}
	w.g = newGuard(o, nil)
	w.g.relaySession = "RELAY"
	w.g.flushAsync = func(send, page [][]byte) {}
	infos := []targetInfo{
		{TargetID: ccPage, Type: "page", URL: "https://page.ordinary.test/app", BrowserContextID: ccShared},
		{TargetID: ccBrowserTarget, Type: "browser"},
	}
	for _, c := range ccChildren {
		info := targetInfo{TargetID: c.target, Type: c.typ, URL: c.url, BrowserContextID: ccShared}
		if c.typ == "iframe" {
			info.ParentFrameID = ccPage
		}
		infos = append(infos, info)
	}
	w.g.observeAll(infos)
	w.g.mu.Lock()
	w.g.sessions[ccPageSession] = &session{id: ccPageSession, target: ccPage, typ: "page"}
	nt := &navTarget{target: ccPage, session: ccGuardSession, ready: make(chan struct{}), done: true}
	w.g.navTargets[ccPage] = nt
	w.g.navSessions[ccGuardSession] = nt
	for _, c := range ccChildren {
		w.g.sessions[c.session] = &session{id: c.session, target: c.target, parent: ccPageSession, typ: c.typ}
		nt := &navTarget{target: c.target, session: ccGuardSession + "-" + c.name, ready: make(chan struct{}), done: true, worker: c.typ != "iframe"}
		w.g.navTargets[c.target] = nt
		w.g.navSessions[nt.session] = nt
	}
	w.g.mu.Unlock()
	return w
}

func (w *ccWire) cmd(raw string) {
	w.t.Helper()
	w.chrome, w.client = nil, nil
	c, id, ok := parseCommand([]byte(raw))
	v := w.g.fromCommand(c, id, ok)
	if v.blocks() {
		w.t.Fatalf("the command waits instead of being decided: %s", raw)
	}
	if v.reply != nil {
		w.client = append(w.client, string(v.reply))
	}
	for _, m := range v.send {
		w.chrome = append(w.chrome, string(m))
	}
	if v.forward != nil {
		w.chrome = append(w.chrome, string(v.forward))
	}
}

func (w *ccWire) in(raw string) {
	w.t.Helper()
	w.chrome, w.client = nil, nil
	v := w.g.fromBrowser([]byte(raw))
	for _, m := range v.send {
		w.chrome = append(w.chrome, string(m))
	}
	if v.forward != nil {
		w.client = append(w.client, string(v.forward))
	}
	for _, m := range v.page {
		w.client = append(w.client, string(m))
	}
}

func ccSession(session string) string {
	if session == "" {
		return ""
	}
	return `,"sessionId":"` + session + `"`
}

func ccCall(id int64, method, params, session string) string {
	if params != "" {
		params = `,"params":` + params
	}
	return `{"id":` + itoa(id) + `,"method":"` + method + `"` + params + ccSession(session) + `}`
}

func ccAnswer(id int64, result, session string) string {
	return `{"id":` + itoa(id) + `,"result":` + result + ccSession(session) + `}`
}

func ccRefusal(id int64, session, message string) string {
	b, _ := json.Marshal(map[string]any{"code": -32000, "message": message})
	return `{"error":` + string(b) + `,"id":` + itoa(id) + ccSession(session) + `}`
}

func ccSame(a, b string) bool {
	var x, y any
	if json.Unmarshal([]byte(a), &x) != nil || json.Unmarshal([]byte(b), &y) != nil {
		return false
	}
	return reflect.DeepEqual(x, y)
}

func (w *ccWire) forwarded(raw string) {
	w.t.Helper()
	w.cmd(raw)
	if len(w.client) != 0 || len(w.chrome) != 1 || !ccSame(w.chrome[0], raw) {
		w.t.Fatalf("%s was not forwarded as sent: chrome=%q client=%q", raw, w.chrome, w.client)
	}
}

func (w *ccWire) refused(id int64, raw, session, message string) {
	w.t.Helper()
	w.cmd(raw)
	if len(w.chrome) != 0 {
		w.t.Fatalf("%s reached the browser: %q", raw, w.chrome)
	}
	if want := ccRefusal(id, session, message); len(w.client) != 1 || w.client[0] != want {
		w.t.Fatalf("%s answered %q, want %s", raw, w.client, want)
	}
}

func (w *ccWire) delivered(want string) {
	w.t.Helper()
	if len(w.client) != 1 || !ccSame(w.client[0], want) {
		w.t.Fatalf("the client got %q, want %s", w.client, want)
	}
}

func (w *ccWire) private(method, session string) int64 {
	w.t.Helper()
	var m struct {
		ID        *int64 `json:"id"`
		Method    string `json:"method"`
		SessionID string `json:"sessionId"`
	}
	if len(w.chrome) != 1 || len(w.client) != 0 || json.Unmarshal([]byte(w.chrome[0]), &m) != nil || m.ID == nil || m.Method != method || m.SessionID != session {
		w.t.Fatalf("want one %s on %q: chrome=%q client=%q", method, session, w.chrome, w.client)
	}
	return *m.ID
}

func (w *ccWire) browserSession(id int64) {
	w.t.Helper()
	w.forwarded(ccCall(id, "Target.attachToBrowserTarget", "", ""))
	w.in(ccAnswer(id, `{"sessionId":"`+ccBrowserSession+`"}`, ""))
	w.forwarded(ccCall(id+1, "Target.attachToBrowserTarget", "", ccBrowserSession))
	w.in(ccAnswer(id+1, `{"sessionId":"`+ccNestedSession+`"}`, ccBrowserSession))
}

func (w *ccWire) create(id int64, session, ctx string) {
	w.t.Helper()
	w.cmd(ccCall(id, "Target.createBrowserContext", "", session))
	p := w.private("Target.createBrowserContext", session)
	w.in(ccAnswer(p, `{"browserContextId":"`+ctx+`"}`, session))
	w.delivered(ccAnswer(id, `{"browserContextId":"`+ctx+`"}`, session))
}

func (w *ccWire) dispose(id int64, ctx string) {
	w.t.Helper()
	w.forwarded(ccCall(id, "Target.disposeBrowserContext", `{"browserContextId":"`+ctx+`"}`, ""))
	w.in(ccAnswer(id, `{}`, ""))
	w.delivered(ccAnswer(id, `{}`, ""))
}

func ccWith(params, ctx string) string {
	selector := `"browserContextId":` + ctx
	if params == "" {
		return "{" + selector + "}"
	}
	return strings.TrimSuffix(params, "}") + "," + selector + "}"
}

var ccForms = []struct{ method, params string }{
	{"Storage.getCookies", ""},
	{"Storage.setCookies", `{"cookies":[{"name":"a","value":"1","domain":"page.ordinary.test","path":"/"}]}`},
	{"Storage.clearCookies", ""},
	{"Network.getCookies", `{"urls":["https://page.ordinary.test/"]}`},
	{"Network.getAllCookies", ""},
	{"Network.setCookie", `{"name":"a","value":"1","url":"https://page.ordinary.test/"}`},
	{"Network.setCookies", `{"cookies":[{"name":"a","value":"1","url":"https://page.ordinary.test/"}]}`},
	{"Network.deleteCookies", `{"name":"a","url":"https://page.ordinary.test/"}`},
	{"Network.clearBrowserCookies", ""},
}

var ccPageForms = []struct{ method, params string }{
	{"Page.getCookies", ""},
	{"Page.deleteCookie", `{"cookieName":"a","url":"https://page.ordinary.test/"}`},
}

func TestCookieContextBrowserRouteSelectorsRefused(t *testing.T) {
	selectors := []struct{ name, value string }{
		{"foreign", `"` + ccForeign + `"`},
		{"shared-target", `"` + ccShared + `"`},
		{"default", `"` + ccDefault + `"`},
		{"empty", `""`},
		{"null", `null`},
		{"number", `7`},
		{"array", `["` + ccOwn + `"]`},
		{"object", `{"id":"` + ccOwn + `"}`},
	}
	for _, route := range []string{"", ccBrowserSession} {
		for i, f := range ccForms {
			for j, s := range selectors {
				t.Run(route+"/"+f.method+"/"+s.name, func(t *testing.T) {
					w := ccNew(t)
					w.browserSession(1)
					w.create(5, "", ccOwn)
					id := int64(100 + 20*i + j)
					w.refused(id, ccCall(id, f.method, ccWith(f.params, s.value), route), route, ccRefused)
					w.dispose(6, ccOwn)
				})
			}
		}
	}
}

func TestCookieContextStaleSelectorRefused(t *testing.T) {
	for _, c := range []string{"disposed", "omitted", "creator-detached", "other-connection"} {
		for i, f := range ccForms {
			t.Run(c+"/"+f.method, func(t *testing.T) {
				w := ccNew(t)
				w.browserSession(1)
				switch c {
				case "disposed":
					w.create(5, "", ccOwn)
					w.dispose(6, ccOwn)
				case "omitted":
					w.create(5, "", ccOwn)
					w.cmd(ccCall(6, "Target.getBrowserContexts", "", ""))
					p := w.private("Target.getBrowserContexts", "")
					w.in(ccAnswer(p, `{"browserContextIds":[]}`, ""))
					w.delivered(ccAnswer(6, `{"browserContextIds":[]}`, ""))
				case "creator-detached":
					w.create(5, ccBrowserSession, ccOwn)
					w.forwarded(ccCall(6, "Target.detachFromTarget", `{"sessionId":"`+ccBrowserSession+`"}`, ""))
				case "other-connection":
					ccNew(t).create(5, "", ccOwn)
				}
				id := int64(100 + i)
				w.refused(id, ccCall(id, f.method, ccWith(f.params, `"`+ccOwn+`"`), ""), "", ccRefused)
			})
		}
	}
}

func TestCookieContextChildRoutesRefused(t *testing.T) {
	callers := []struct{ name, session string }{{"page", ccPageSession}, {"nested-browser", ccNestedSession}}
	for _, c := range ccChildren {
		callers = append(callers, struct{ name, session string }{c.name, c.session})
	}
	for _, caller := range callers {
		for i, f := range append(append([]struct{ method, params string }{}, ccForms...), ccPageForms...) {
			for j, ctx := range []string{ccOwn, ccShared, ccForeign} {
				if caller.session == ccNestedSession && strings.HasPrefix(f.method, "Page.") {
					continue
				}
				t.Run(caller.name+"/"+f.method+"/"+ctx, func(t *testing.T) {
					w := ccNew(t)
					w.browserSession(1)
					w.create(5, "", ccOwn)
					id := int64(100 + 10*i + j)
					w.refused(id, ccCall(id, f.method, ccWith(f.params, `"`+ctx+`"`), caller.session), caller.session, ccRefused)
				})
			}
		}
	}
}

func TestCookieContextOwnedPositives(t *testing.T) {
	for _, route := range []string{"", ccBrowserSession} {
		t.Run("route"+route, func(t *testing.T) {
			w := ccNew(t)
			w.browserSession(1)
			w.create(5, "", ccOwn)
			own := `"` + ccOwn + `"`
			read := ccCall(10, "Storage.getCookies", ccWith("", own), route)
			w.forwarded(read)
			w.in(ccAnswer(10, `{"cookies":[{"name":"o","value":"1","domain":"page.ordinary.test","path":"/"},{"name":"s","value":"1","domain":"seven.sliccy.ai","path":"/"}]}`, route))
			w.delivered(ccAnswer(10, `{"cookies":[{"name":"o","value":"1","domain":"page.ordinary.test","path":"/"}]}`, route))
			w.forwarded(ccCall(11, "Storage.setCookies", ccWith(ccForms[1].params, own), route))
			w.forwarded(ccCall(12, "Storage.clearCookies", ccWith("", own), route))
			w.refused(13, ccCall(13, "Storage.setCookies", ccWith(`{"cookies":[{"name":"a","value":"1","domain":"page.ordinary.test","path":"/"},{"name":"b","value":"1","domain":"seven.sliccy.ai","path":"/"}]}`, own), route), route, ccCookies)
			w.refused(14, ccCall(14, "Storage.setCookies", ccWith(`{"cookies":[{"name":"a","value":"1","domain":"page.ordinary.test","path":"/"},{"name":"b","value":"1","url":"https://vault.sliccy.ai/"}]}`, own), route), route, ccCookies)
			w.refused(15, ccCall(15, "Storage.setCookies", ccWith(`{"cookies":[{"name":"a","value":"1","domain":"page.ordinary.test","path":"/"}]}`, `"`+ccForeign+`"`), route), route, ccRefused)
			w.dispose(16, ccOwn)
			w.refused(17, ccCall(17, "Storage.getCookies", ccWith("", own), route), route, ccRefused)
		})
	}
}

func TestCookieContextSharedDefaultUnchanged(t *testing.T) {
	for _, route := range []string{"", ccBrowserSession} {
		t.Run("route"+route, func(t *testing.T) {
			w := ccNew(t)
			w.browserSession(1)
			w.forwarded(ccCall(10, "Storage.getCookies", "", route))
			w.in(ccAnswer(10, `{"cookies":[{"name":"o","value":"1","domain":"page.ordinary.test","path":"/"},{"name":"s","value":"1","domain":"seven.sliccy.ai","path":"/"}]}`, route))
			w.delivered(ccAnswer(10, `{"cookies":[{"name":"o","value":"1","domain":"page.ordinary.test","path":"/"}]}`, route))
			w.forwarded(ccCall(11, "Storage.getCookies", `{}`, route))
			w.forwarded(ccCall(12, "Storage.setCookies", ccForms[1].params, route))
			w.forwarded(ccCall(13, "Network.getAllCookies", "", route))
			w.forwarded(ccCall(14, "Network.setCookie", ccForms[5].params, route))
			w.refused(15, ccCall(15, "Storage.setCookies", `{"cookies":[{"name":"a","value":"1","domain":"page.ordinary.test","path":"/"},{"name":"b","value":"1","domain":"seven.sliccy.ai","path":"/"}]}`, route), route, ccCookies)
			w.refused(16, ccCall(16, "Storage.clearCookies", "", route), route, ccCookies)
			w.refused(17, ccCall(17, "Network.clearBrowserCookies", "", route), route, ccCookies)
		})
	}
	w := ccNew(t)
	w.forwarded(ccCall(20, "Network.getCookies", ccForms[3].params, ccPageSession))
	w.forwarded(ccCall(21, "Network.setCookie", ccForms[5].params, ccPageSession))
	w.forwarded(ccCall(22, "Network.getAllCookies", "", ccPageSession))
	w.refused(23, ccCall(23, "Network.clearBrowserCookies", "", ccPageSession), ccPageSession, ccCookies)
	w.refused(24, ccCall(24, "Storage.clearCookies", "", ccPageSession), ccPageSession, ccCookies)
}

func TestCookieContextOwnedPageClear(t *testing.T) {
	w := ccNew(t)
	w.create(5, "", ccOwn)
	w.in(`{"method":"Target.targetCreated","sessionId":"RELAY","params":{"targetInfo":{"targetId":"CC-OWN-PAGE","type":"page","url":"about:blank","title":"","attached":false,"browserContextId":"` + ccOwn + `"}}}`)
	w.g.mu.Lock()
	w.g.sessions["S-CC-OWN-PAGE"] = &session{id: "S-CC-OWN-PAGE", target: "CC-OWN-PAGE", typ: "page"}
	nt := &navTarget{target: "CC-OWN-PAGE", session: "S-CC-OWN-GUARD", ready: make(chan struct{}), done: true}
	w.g.navTargets["CC-OWN-PAGE"] = nt
	w.g.navSessions["S-CC-OWN-GUARD"] = nt
	w.g.mu.Unlock()
	w.forwarded(ccCall(10, "Network.clearBrowserCookies", "", "S-CC-OWN-PAGE"))
	w.refused(11, ccCall(11, "Network.clearBrowserCookies", `{"browserContextId":"`+ccOwn+`"}`, "S-CC-OWN-PAGE"), "S-CC-OWN-PAGE", ccRefused)
	w.dispose(12, ccOwn)
	w.refused(13, ccCall(13, "Network.clearBrowserCookies", "", "S-CC-OWN-PAGE"), "S-CC-OWN-PAGE", ccCookies)
}

func (w *ccWire) listDefault(id int64, route, def string) {
	w.t.Helper()
	w.cmd(ccCall(id, "Target.getBrowserContexts", "", route))
	p := w.private("Target.getBrowserContexts", route)
	result := `{"browserContextIds":[],"defaultBrowserContextId":"` + def + `"}`
	w.in(ccAnswer(p, result, route))
	w.delivered(ccAnswer(id, result, route))
}

func TestCookieContextVerifiedDefault(t *testing.T) {
	def := `"` + ccDefault + `"`
	for _, route := range []string{"", ccBrowserSession} {
		t.Run("route"+route, func(t *testing.T) {
			w := ccNew(t)
			w.browserSession(1)
			w.refused(5, ccCall(5, "Storage.getCookies", ccWith("", def), route), route, ccRefused)
			w.listDefault(6, "", ccDefault)
			read := ccCall(10, "Storage.getCookies", ccWith("", def), route)
			w.forwarded(read)
			w.in(ccAnswer(10, `{"cookies":[{"name":"o","value":"1","domain":"page.ordinary.test","path":"/"},{"name":"s","value":"1","domain":"seven.sliccy.ai","path":"/"}]}`, route))
			w.delivered(ccAnswer(10, `{"cookies":[{"name":"o","value":"1","domain":"page.ordinary.test","path":"/"}]}`, route))
			for i, f := range ccForms {
				id := int64(20 + i)
				raw := ccCall(id, f.method, ccWith(f.params, def), route)
				switch f.method {
				case "Storage.getCookies", "Storage.setCookies", "Network.getCookies", "Network.getAllCookies", "Network.setCookie", "Network.setCookies":
					w.forwarded(raw)
				case "Storage.clearCookies", "Network.clearBrowserCookies":
					w.cmd(raw)
					if len(w.chrome) != 0 || len(w.client) != 1 || !strings.Contains(w.client[0], "slicc: refused") {
						t.Fatalf("%s on the default context: chrome=%q client=%q", f.method, w.chrome, w.client)
					}
				default:
					w.refused(id, raw, route, ccRefused)
				}
			}
			w.refused(40, ccCall(40, "Storage.setCookies", ccWith(`{"cookies":[{"name":"b","value":"1","domain":"seven.sliccy.ai","path":"/"}]}`, def), route), route, ccCookies)
			w.refused(41, ccCall(41, "Storage.getCookies", ccWith("", `"`+ccForeign+`"`), route), route, ccRefused)
		})
	}
	w := ccNew(t)
	w.browserSession(1)
	w.listDefault(6, "", ccDefault)
	for i, session := range []string{ccPageSession, ccNestedSession, ccChildren[0].session} {
		id := int64(50 + i)
		w.refused(id, ccCall(id, "Storage.getCookies", ccWith("", def), session), session, ccRefused)
	}
	other := ccNew(t)
	other.refused(60, ccCall(60, "Storage.getCookies", ccWith("", def), ""), "", ccRefused)
}

func TestCookieContextDefaultLimitUnverified(t *testing.T) {
	w := ccNew(t)
	for i := range 16 {
		w.listDefault(int64(10+i), "", "CTX-CC-DEF-"+itoa(int64(i)))
	}
	w.listDefault(40, "", "CTX-CC-DEF-OVER")
	w.forwarded(ccCall(41, "Storage.getCookies", `{"browserContextId":"CTX-CC-DEF-0"}`, ""))
	w.refused(42, ccCall(42, "Storage.getCookies", `{"browserContextId":"CTX-CC-DEF-OVER"}`, ""), "", ccRefused)
}
