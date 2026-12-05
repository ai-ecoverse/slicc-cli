package cdp

import (
	"encoding/json"
	"reflect"
	"testing"

	sliccbrowsers "github.com/ai-ecoverse/slicc-browsers"
	"github.com/ai-ecoverse/slicc-cli/internal/protect"
)

const (
	bcPage           = "BC-PAGE"
	bcPageSession    = "S-BC-PAGE"
	bcGuardSession   = "S-BC-GUARD"
	bcBrowserSession = "S-BC-BROWSER"
	bcBrowserTarget  = "BC-BROWSER-TARGET"
	bcPageURL        = "https://page.ordinary.test/app"
	bcShared         = "CTX-SHARED"
	bcDefault        = "CTX-DEFAULT"
	bcOwn            = "CTX-OWN"
	bcSecond         = "CTX-SECOND"
	bcForeign        = "CTX-FOREIGN"
	bcRefused        = "slicc: refused: Target.disposeBrowserContext disposes only a live browser context this connection created"
)

var bcChildren = []struct{ name, target, session, typ, url string }{
	{"iframe", "BC-IFRAME", "S-BC-IFRAME", "iframe", "https://frame.other.test/inner"},
	{"service_worker", "BC-SW", "S-BC-SW", "service_worker", "https://page.ordinary.test/sw.js"},
	{"worker", "BC-WORKER", "S-BC-WORKER", "worker", "https://page.ordinary.test/w.js"},
	{"shared_worker", "BC-SHARED", "S-BC-SHARED", "shared_worker", "https://page.ordinary.test/shared.js"},
}

type bcWire struct {
	t      *testing.T
	g      *guard
	chrome []string
	client []string
}

func bcNew(t *testing.T) *bcWire {
	t.Helper()
	o, err := protect.New([]string{"https://seven.sliccy.ai", "https://vault.sliccy.ai"})
	if err != nil {
		t.Fatal(err)
	}
	w := &bcWire{t: t}
	w.g = newGuard(o, nil)
	w.g.relaySession = "RELAY"
	w.g.flushAsync = func(send, page [][]byte) {}
	infos := []targetInfo{
		{TargetID: bcPage, Type: "page", URL: bcPageURL, BrowserContextID: bcShared},
		{TargetID: bcBrowserTarget, Type: "browser"},
	}
	for _, c := range bcChildren {
		info := targetInfo{TargetID: c.target, Type: c.typ, URL: c.url, BrowserContextID: bcShared}
		if c.typ == "iframe" {
			info.ParentFrameID = bcPage
		}
		infos = append(infos, info)
	}
	w.g.observeAll(infos)
	w.g.mu.Lock()
	w.g.sessions[bcPageSession] = &session{id: bcPageSession, target: bcPage, typ: "page"}
	nt := &navTarget{target: bcPage, session: bcGuardSession, ready: make(chan struct{}), done: true}
	w.g.navTargets[bcPage] = nt
	w.g.navSessions[bcGuardSession] = nt
	for _, c := range bcChildren {
		w.g.sessions[c.session] = &session{id: c.session, target: c.target, parent: bcPageSession, typ: c.typ}
		nt := &navTarget{target: c.target, session: bcGuardSession + "-" + c.name, ready: make(chan struct{}), done: true, worker: c.typ != "iframe"}
		w.g.navTargets[c.target] = nt
		w.g.navSessions[nt.session] = nt
	}
	w.g.mu.Unlock()
	return w
}

func (w *bcWire) reset() {
	w.chrome, w.client = nil, nil
}

func (w *bcWire) cmd(raw string) {
	w.t.Helper()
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

func (w *bcWire) in(raw string) {
	w.t.Helper()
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

func bcSession(session string) string {
	if session == "" {
		return ""
	}
	return `,"sessionId":"` + session + `"`
}

func bcCall(id int, method, params, session string) string {
	if params != "" {
		params = `,"params":` + params
	}
	return `{"id":` + itoa(int64(id)) + `,"method":"` + method + `"` + params + bcSession(session) + `}`
}

func bcAnswer(id int, result, session string) string {
	return `{"id":` + itoa(int64(id)) + `,"result":` + result + bcSession(session) + `}`
}

func bcFailure(id int, session string) string {
	return `{"id":` + itoa(int64(id)) + `,"error":{"code":-32000,"message":"Failed to find context with id"}` + bcSession(session) + `}`
}

func bcRefusal(id int, session, message string) string {
	b, _ := json.Marshal(map[string]any{"code": -32000, "message": message})
	return `{"error":` + string(b) + `,"id":` + itoa(int64(id)) + bcSession(session) + `}`
}

func bcSurface(t *testing.T) string {
	t.Helper()
	s := sliccbrowsers.Default().Refusals["surface.protected"]
	if s == "" {
		t.Fatal("the pinned catalog has no surface.protected refusal")
	}
	return s
}

func bcDispose(id int, ctx, session string) string {
	return bcCall(id, "Target.disposeBrowserContext", `{"browserContextId":"`+ctx+`"}`, session)
}

func (w *bcWire) forwarded(raw string) {
	w.t.Helper()
	w.reset()
	w.cmd(raw)
	if len(w.client) != 0 || len(w.chrome) != 1 || w.chrome[0] != raw {
		w.t.Fatalf("%s was not forwarded as sent: chrome=%q client=%q", raw, w.chrome, w.client)
	}
}

func (w *bcWire) refused(id int, raw, session, message string) {
	w.t.Helper()
	w.reset()
	w.cmd(raw)
	if len(w.chrome) != 0 {
		w.t.Fatalf("%s reached the browser: %q", raw, w.chrome)
	}
	if want := bcRefusal(id, session, message); len(w.client) != 1 || w.client[0] != want {
		w.t.Fatalf("%s answered %q, want %s", raw, w.client, want)
	}
}

func (w *bcWire) delivered(want string) {
	w.t.Helper()
	if len(w.client) != 1 || !bcSameJSON(w.client[0], want) {
		w.t.Fatalf("the client got %q, want %s", w.client, want)
	}
}

func bcSameJSON(a, b string) bool {
	var x, y any
	if json.Unmarshal([]byte(a), &x) != nil || json.Unmarshal([]byte(b), &y) != nil {
		return false
	}
	return reflect.DeepEqual(x, y)
}

func (w *bcWire) browserSession(id int) {
	w.t.Helper()
	w.forwarded(bcCall(id, "Target.attachToBrowserTarget", "", ""))
	w.in(bcAnswer(id, `{"sessionId":"`+bcBrowserSession+`"}`, ""))
	w.forwarded(bcCall(id+1, "Browser.getVersion", "", bcBrowserSession))
}

func (w *bcWire) create(id int, session, params, ctx string) {
	w.t.Helper()
	w.forwarded(bcCall(id, "Target.createBrowserContext", params, session))
	w.reset()
	answer := bcAnswer(id, `{"browserContextId":"`+ctx+`"}`, session)
	w.in(answer)
	w.delivered(answer)
}

func (w *bcWire) disposed(id int, ctx, session string) {
	w.t.Helper()
	w.forwarded(bcDispose(id, ctx, session))
	w.reset()
	answer := bcAnswer(id, `{}`, session)
	w.in(answer)
	w.delivered(answer)
}

func (w *bcWire) notOwned(id int, ctx, session string) {
	w.t.Helper()
	w.refused(id, bcDispose(id, ctx, session), session, bcRefused)
}

func (w *bcWire) listed(id int, session, result, want string) {
	w.t.Helper()
	w.forwarded(bcCall(id, "Target.getBrowserContexts", "", session))
	w.reset()
	w.in(bcAnswer(id, result, session))
	w.delivered(bcAnswer(id, want, session))
}

func bcChildCallers() []struct{ name, session string } {
	callers := []struct{ name, session string }{{"page", bcPageSession}}
	for _, c := range bcChildren {
		callers = append(callers, struct{ name, session string }{c.name, c.session})
	}
	return callers
}

func TestBrowserContextChildRoutesRefused(t *testing.T) {
	forms := []struct{ method, params string }{
		{"Target.createBrowserContext", ""},
		{"Target.createBrowserContext", `{}`},
		{"Target.createBrowserContext", `{"disposeOnDetach":true,"proxyBypassList":"<-loopback>"}`},
		{"Target.disposeBrowserContext", `{"browserContextId":"` + bcOwn + `"}`},
		{"Target.disposeBrowserContext", `{"browserContextId":"` + bcForeign + `"}`},
		{"Target.disposeBrowserContext", `{"browserContextId":"` + bcShared + `"}`},
		{"Target.disposeBrowserContext", ""},
		{"Target.getBrowserContexts", ""},
		{"Target.getBrowserContexts", `{}`},
	}
	callers := append(bcChildCallers(), struct{ name, session string }{"page-under-browser", bcPageSession})
	for i, caller := range callers {
		for j, f := range forms {
			t.Run(caller.name+"/"+f.method+itoa(int64(j)), func(t *testing.T) {
				w := bcNew(t)
				w.browserSession(1)
				if caller.name == "page-under-browser" {
					w.g.mu.Lock()
					w.g.sessions[bcPageSession].parent = bcBrowserSession
					w.g.mu.Unlock()
				}
				w.create(5, "", "", bcOwn)
				id := 100 + 10*i + j
				w.refused(id, bcCall(id, f.method, f.params, caller.session), caller.session, bcSurface(t))
				w.forwarded(bcCall(id+1000, "Runtime.enable", "", caller.session))
				w.disposed(id+2000, bcOwn, "")
			})
		}
	}
}

func TestBrowserContextUnknownSessionNotSent(t *testing.T) {
	for i, method := range []string{"Target.createBrowserContext", "Target.disposeBrowserContext", "Target.getBrowserContexts"} {
		w := bcNew(t)
		w.create(1, "", "", bcOwn)
		w.reset()
		params := ""
		if method == "Target.disposeBrowserContext" {
			params = `{"browserContextId":"` + bcOwn + `"}`
		}
		w.cmd(bcCall(10+i, method, params, "S-BC-NEVER-SEEN"))
		if len(w.chrome) != 0 || len(w.client) != 1 || !bcSameJSON(w.client[0], string(missingSession(int64(10+i), "S-BC-NEVER-SEEN"))) {
			t.Fatalf("%s on an unknown session: chrome=%q client=%q", method, w.chrome, w.client)
		}
		w.disposed(20, bcOwn, "")
	}
}

func TestBrowserContextBrowserRouteRoundTrip(t *testing.T) {
	for i, c := range []struct{ name, create, dispose, params string }{
		{"root", "", "", ""},
		{"root-options", "", "", `{"disposeOnDetach":true,"proxyServer":"http://proxy.ordinary.test:3128"}`},
		{"browser-session", bcBrowserSession, bcBrowserSession, `{}`},
		{"root-then-browser-session", "", bcBrowserSession, `{"disposeOnDetach":true}`},
		{"browser-session-then-root", bcBrowserSession, "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := bcNew(t)
			w.browserSession(1)
			id := 10 + 10*i
			w.create(id, c.create, c.params, bcOwn)
			w.forwarded(bcCall(id+1, "Storage.clearCookies", `{"browserContextId":"`+bcOwn+`"}`, ""))
			w.forwarded(bcCall(id+2, "Browser.resetPermissions", `{"browserContextId":"`+bcOwn+`"}`, ""))
			w.disposed(id+3, bcOwn, c.dispose)
			w.notOwned(id+4, bcOwn, c.dispose)
			w.notOwned(id+5, bcOwn, "")
		})
	}
}

func TestBrowserContextTwoContextsIndependent(t *testing.T) {
	w := bcNew(t)
	w.create(1, "", "", bcOwn)
	w.create(2, "", "", bcSecond)
	w.disposed(3, bcOwn, "")
	w.notOwned(4, bcOwn, "")
	w.forwarded(bcCall(5, "Storage.clearCookies", `{"browserContextId":"`+bcSecond+`"}`, ""))
	w.disposed(6, bcSecond, "")
}

func TestBrowserContextDisposeFormsRefused(t *testing.T) {
	forms := []string{
		`{"browserContextId":"` + bcForeign + `"}`,
		`{"browserContextId":"` + bcShared + `"}`,
		`{"browserContextId":"` + bcDefault + `"}`,
		`{"browserContextId":""}`,
		`{"browserContextId":7}`,
		`{"browserContextId":null}`,
		`{"browserContextId":["` + bcOwn + `"]}`,
		`{"browserContextId":"` + bcOwn + `","extra":true}`,
		`{"browserContextID":"` + bcOwn + `"}`,
		`{}`,
		``,
	}
	for i, session := range []string{"", bcBrowserSession} {
		for j, params := range forms {
			t.Run(itoa(int64(i))+"/"+itoa(int64(j)), func(t *testing.T) {
				w := bcNew(t)
				w.browserSession(1)
				w.create(5, "", "", bcOwn)
				w.listed(6, "", `{"browserContextIds":["`+bcOwn+`"],"defaultBrowserContextId":"`+bcDefault+`"}`, `{"browserContextIds":["`+bcOwn+`"],"defaultBrowserContextId":"`+bcDefault+`"}`)
				id := 100 + j
				w.refused(id, bcCall(id, "Target.disposeBrowserContext", params, session), session, bcRefused)
				w.disposed(200, bcOwn, session)
			})
		}
	}
}

func TestBrowserContextOtherConnectionRefused(t *testing.T) {
	a, b := bcNew(t), bcNew(t)
	a.create(1, "", "", bcOwn)
	b.browserSession(1)
	b.notOwned(5, bcOwn, "")
	b.notOwned(6, bcOwn, bcBrowserSession)
	b.listed(7, "", `{"browserContextIds":["`+bcOwn+`"]}`, `{"browserContextIds":[]}`)
	b.create(8, "", "", bcSecond)
	a.notOwned(2, bcSecond, "")
	a.listed(3, "", `{"browserContextIds":["`+bcOwn+`","`+bcSecond+`"]}`, `{"browserContextIds":["`+bcOwn+`"]}`)
	a.disposed(4, bcOwn, "")
	b.disposed(9, bcSecond, "")
	fresh := bcNew(t)
	fresh.notOwned(1, bcOwn, "")
	fresh.notOwned(2, bcSecond, "")
}

func TestBrowserContextRegistrationNeedsMatchingSuccess(t *testing.T) {
	cases := []struct {
		name string
		run  func(w *bcWire)
	}{
		{"error", func(w *bcWire) {
			w.forwarded(bcCall(10, "Target.createBrowserContext", "", ""))
			w.reset()
			w.in(bcFailure(10, ""))
			w.delivered(bcFailure(10, ""))
		}},
		{"error-with-id", func(w *bcWire) {
			w.forwarded(bcCall(10, "Target.createBrowserContext", "", ""))
			w.reset()
			w.in(`{"id":10,"error":{"code":-32000,"message":"no"},"result":{"browserContextId":"` + bcOwn + `"}}`)
		}},
		{"unsent-id", func(w *bcWire) {
			w.in(bcAnswer(11, `{"browserContextId":"`+bcOwn+`"}`, ""))
			if len(w.client) != 0 {
				w.t.Fatalf("an answer to nothing reached the client: %q", w.client)
			}
		}},
		{"other-session", func(w *bcWire) {
			w.forwarded(bcCall(12, "Target.createBrowserContext", "", ""))
			w.reset()
			w.in(bcAnswer(12, `{"browserContextId":"`+bcOwn+`"}`, bcBrowserSession))
			w.in(bcAnswer(12, `{"browserContextId":"`+bcOwn+`"}`, bcPageSession))
		}},
		{"other-method", func(w *bcWire) {
			w.forwarded(bcCall(13, "Browser.getVersion", "", ""))
			w.in(bcAnswer(13, `{"browserContextId":"`+bcOwn+`"}`, ""))
			w.forwarded(bcCall(14, "Target.getTargetInfo", "", ""))
			w.in(bcAnswer(14, `{"targetInfo":{"targetId":"BC-NEW","type":"page","url":"about:blank","browserContextId":"`+bcOwn+`"},"browserContextId":"`+bcOwn+`"}`, ""))
			w.forwarded(bcCall(15, "Target.getBrowserContexts", "", ""))
			w.in(bcAnswer(15, `{"browserContextIds":["`+bcOwn+`"],"browserContextId":"`+bcOwn+`"}`, ""))
		}},
		{"malformed", func(w *bcWire) {
			for i, result := range []string{`{}`, `{"browserContextId":""}`, `{"browserContextId":7}`, `{"browserContextId":["` + bcOwn + `"]}`, `{"browserContextId":{"id":"` + bcOwn + `"}}`, `[]`, `"` + bcOwn + `"`} {
				w.forwarded(bcCall(20+i, "Target.createBrowserContext", "", ""))
				w.in(bcAnswer(20+i, result, ""))
			}
		}},
		{"existing-target-context", func(w *bcWire) {
			w.forwarded(bcCall(30, "Target.createBrowserContext", "", ""))
			w.in(bcAnswer(30, `{"browserContextId":"`+bcShared+`"}`, ""))
			w.notOwned(31, bcShared, "")
			w.forwarded(bcCall(32, "Target.createBrowserContext", "", ""))
			w.in(`{"method":"Target.targetCreated","params":{"targetInfo":{"targetId":"BC-LATE","type":"page","url":"about:blank","title":"","attached":false,"browserContextId":"` + bcOwn + `"}},"sessionId":"RELAY"}`)
			w.in(bcAnswer(32, `{"browserContextId":"`+bcOwn+`"}`, ""))
		}},
		{"default-context", func(w *bcWire) {
			w.listed(40, "", `{"browserContextIds":[],"defaultBrowserContextId":"`+bcOwn+`"}`, `{"browserContextIds":[],"defaultBrowserContextId":"`+bcOwn+`"}`)
			w.forwarded(bcCall(41, "Target.createBrowserContext", "", ""))
			w.in(bcAnswer(41, `{"browserContextId":"`+bcOwn+`"}`, ""))
		}},
		{"session-detached-before-answer", func(w *bcWire) {
			w.forwarded(bcCall(50, "Target.createBrowserContext", "", bcBrowserSession))
			w.in(`{"method":"Target.detachedFromTarget","params":{"sessionId":"` + bcBrowserSession + `","targetId":"` + bcBrowserTarget + `"}}`)
			w.reset()
			w.in(bcAnswer(50, `{"browserContextId":"`+bcOwn+`"}`, bcBrowserSession))
			if len(w.client) != 0 {
				w.t.Fatalf("an answer on a detached session reached the client: %q", w.client)
			}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := bcNew(t)
			w.browserSession(1)
			c.run(w)
			w.notOwned(90, bcOwn, "")
			w.refused(92, bcCall(92, "Storage.clearCookies", `{"browserContextId":"`+bcOwn+`"}`, ""), "", "slicc: refused: "+refusedCookies)
			w.listed(93, "", `{"browserContextIds":["`+bcOwn+`"]}`, `{"browserContextIds":[]}`)
		})
	}
}

func TestBrowserContextDuplicateAnswerDoesNotRevive(t *testing.T) {
	w := bcNew(t)
	w.create(1, "", "", bcOwn)
	w.reset()
	w.in(bcAnswer(1, `{"browserContextId":"`+bcOwn+`"}`, ""))
	if len(w.client) != 0 {
		t.Fatalf("a second answer reached the client: %q", w.client)
	}
	w.disposed(2, bcOwn, "")
	w.reset()
	w.in(bcAnswer(1, `{"browserContextId":"`+bcOwn+`"}`, ""))
	w.in(bcAnswer(2, `{}`, ""))
	if len(w.client) != 0 {
		t.Fatalf("late answers reached the client: %q", w.client)
	}
	w.notOwned(3, bcOwn, "")
}

func TestBrowserContextAuthorityEndsWhenDisposalStarts(t *testing.T) {
	w := bcNew(t)
	w.browserSession(1)
	w.create(5, "", "", bcOwn)
	w.forwarded(bcDispose(6, bcOwn, ""))
	w.notOwned(7, bcOwn, "")
	w.notOwned(8, bcOwn, bcBrowserSession)
	w.refused(9, bcCall(9, "Storage.clearCookies", `{"browserContextId":"`+bcOwn+`"}`, ""), "", "slicc: refused: "+refusedCookies)
	w.refused(10, bcCall(10, "Browser.resetPermissions", `{"browserContextId":"`+bcOwn+`"}`, ""), "", "slicc: refused: Browser.resetPermissions resets seven's permissions too")
	w.refused(11, bcCall(11, "Browser.grantPermissions", `{"browserContextId":"`+bcOwn+`","permissions":["geolocation"]}`, ""), "", "slicc: refused: Browser.grantPermissions without an origin reaches seven's origin too")
	w.listed(12, "", `{"browserContextIds":["`+bcOwn+`"]}`, `{"browserContextIds":[]}`)
	w.reset()
	w.in(bcAnswer(6, `{}`, ""))
	w.delivered(bcAnswer(6, `{}`, ""))
	w.notOwned(13, bcOwn, "")
}

func TestBrowserContextSimultaneousDisposals(t *testing.T) {
	w := bcNew(t)
	w.browserSession(1)
	w.create(5, "", "", bcOwn)
	w.forwarded(bcDispose(6, bcOwn, ""))
	w.notOwned(6, bcOwn, bcBrowserSession)
	w.reset()
	w.in(bcAnswer(6, `{}`, ""))
	w.delivered(bcAnswer(6, `{}`, ""))
}

func TestBrowserContextFailedDisposalDoesNotRevive(t *testing.T) {
	for i, session := range []string{"", bcBrowserSession} {
		w := bcNew(t)
		w.browserSession(1)
		w.create(5, "", "", bcOwn)
		id := 10 + i
		w.forwarded(bcDispose(id, bcOwn, session))
		w.reset()
		w.in(bcFailure(id, session))
		w.delivered(bcFailure(id, session))
		w.notOwned(20, bcOwn, "")
		w.notOwned(21, bcOwn, bcBrowserSession)
		w.refused(22, bcCall(22, "Storage.clearCookies", `{"browserContextId":"`+bcOwn+`"}`, ""), "", "slicc: refused: "+refusedCookies)
		w.listed(23, "", `{"browserContextIds":["`+bcOwn+`"]}`, `{"browserContextIds":[]}`)
	}
}

func TestBrowserContextCreatorSessionEnds(t *testing.T) {
	w := bcNew(t)
	w.browserSession(1)
	w.create(5, bcBrowserSession, `{"disposeOnDetach":true}`, bcOwn)
	w.create(6, "", `{"disposeOnDetach":true}`, bcSecond)
	w.reset()
	w.in(`{"method":"Target.detachedFromTarget","params":{"sessionId":"` + bcBrowserSession + `","targetId":"` + bcBrowserTarget + `"}}`)
	w.notOwned(7, bcOwn, "")
	w.refused(8, bcCall(8, "Storage.clearCookies", `{"browserContextId":"`+bcOwn+`"}`, ""), "", "slicc: refused: "+refusedCookies)
	w.listed(9, "", `{"browserContextIds":["`+bcOwn+`","`+bcSecond+`"]}`, `{"browserContextIds":["`+bcSecond+`"]}`)
	w.forwarded(bcCall(30, "Target.attachToBrowserTarget", "", ""))
	w.in(bcAnswer(30, `{"sessionId":"S-BC-BROWSER-AGAIN"}`, ""))
	w.notOwned(10, bcOwn, "")
	w.notOwned(31, bcOwn, "S-BC-BROWSER-AGAIN")
	w.disposed(11, bcSecond, "")
}

func TestBrowserContextListing(t *testing.T) {
	w := bcNew(t)
	w.browserSession(1)
	w.create(5, "", "", bcOwn)
	w.create(6, bcBrowserSession, "", bcSecond)
	all := `["` + bcForeign + `","` + bcOwn + `","` + bcShared + `","` + bcSecond + `"]`
	w.listed(10, "", `{"browserContextIds":`+all+`,"defaultBrowserContextId":"`+bcDefault+`","otherContexts":`+all+`}`, `{"browserContextIds":["`+bcOwn+`","`+bcSecond+`"],"defaultBrowserContextId":"`+bcDefault+`"}`)
	w.listed(11, bcBrowserSession, `{"browserContextIds":`+all+`}`, `{"browserContextIds":["`+bcOwn+`","`+bcSecond+`"]}`)
	w.listed(12, "", `{"browserContextIds":"`+bcOwn+`","defaultBrowserContextId":7}`, `{"browserContextIds":[]}`)
	w.listed(13, "", `{}`, `{"browserContextIds":[]}`)
	w.reset()
	w.forwarded(bcCall(14, "Target.getBrowserContexts", "", ""))
	w.reset()
	w.in(bcFailure(14, ""))
	w.delivered(bcFailure(14, ""))
	w.notOwned(15, bcDefault, "")
	w.notOwned(16, bcForeign, "")
	w.disposed(17, bcOwn, "")
	w.listed(18, "", `{"browserContextIds":`+all+`}`, `{"browserContextIds":["`+bcSecond+`"]}`)
	w.disposed(19, bcSecond, bcBrowserSession)
	w.listed(20, "", `{"browserContextIds":`+all+`}`, `{"browserContextIds":[]}`)
}

func TestBrowserContextListedDefaultNeverOwned(t *testing.T) {
	w := bcNew(t)
	w.create(5, "", "", bcOwn)
	w.listed(6, "", `{"browserContextIds":["`+bcOwn+`"],"defaultBrowserContextId":"`+bcOwn+`"}`, `{"browserContextIds":[],"defaultBrowserContextId":"`+bcOwn+`"}`)
	w.notOwned(7, bcOwn, "")
}

func TestBrowserContextPermanentBrowserRouteUnchanged(t *testing.T) {
	for i, session := range []string{"", bcBrowserSession} {
		w := bcNew(t)
		w.browserSession(1)
		w.create(5, "", "", bcOwn)
		id := 100 * (i + 1)
		for _, raw := range []string{
			bcCall(id, "Browser.setDownloadBehavior", `{"behavior":"allowAndName","browserContextId":"`+bcOwn+`","downloadPath":"/downloads/bc","eventsEnabled":true}`, session),
			bcCall(id+1, "Browser.setDownloadBehavior", `{"behavior":"deny","downloadPath":"/downloads/bc","eventsEnabled":true}`, session),
			bcCall(id+2, "Browser.setDownloadBehavior", `{"behavior":"default","browserContextId":"`+bcForeign+`"}`, session),
			bcCall(id+3, "Browser.cancelDownload", `{"browserContextId":"`+bcOwn+`","guid":"BC-GUID"}`, session),
			bcCall(id+4, "Browser.cancelDownload", `{"guid":"BC-GUID"}`, session),
			bcCall(id+5, "Browser.grantPermissions", `{"browserContextId":"`+bcOwn+`","permissions":["geolocation"]}`, session),
			bcCall(id+6, "Browser.grantPermissions", `{"origin":"https://page.ordinary.test","permissions":["geolocation"]}`, session),
			bcCall(id+7, "Browser.setPermission", `{"origin":"https://page.ordinary.test","permission":{"name":"geolocation"},"setting":"granted"}`, session),
			bcCall(id+8, "Browser.setPermission", `{"browserContextId":"`+bcOwn+`","permission":{"name":"geolocation"},"setting":"granted"}`, session),
			bcCall(id+9, "Browser.resetPermissions", `{"browserContextId":"`+bcOwn+`"}`, session),
		} {
			w.forwarded(raw)
		}
		w.disposed(id+20, bcOwn, session)
	}
}
