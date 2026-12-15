package cdp

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"reflect"
	"strings"
	"sync"
	"testing"

	sliccbrowsers "github.com/ai-ecoverse/slicc-browsers"
	"github.com/ai-ecoverse/slicc-cli/internal/link"
	"github.com/ai-ecoverse/slicc-cli/internal/protect"
	"github.com/coder/websocket"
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
	bcOptions        = "slicc: refused: Target.createBrowserContext takes only disposeOnDetach, proxyServer and proxyBypassList"
	bcLimit          = "slicc: refused: this connection has too many browser contexts or calls about them"
	bcUnchecked      = "slicc: refused: slicc can't check the browser's answer about browser contexts"
	bcEnded          = "slicc: refused: the session that created this browser context is ending"
	bcCookies        = "slicc: refused: a cookie command may name only a live browser context this connection created, or the browser's current default context for a read or write, on the root connection or a browser session it attached"
	bcMaxCalls       = 64
	bcMaxContexts    = 256
	bcMaxDefaults    = 16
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
	made   map[string]bool
}

func bcNew(t *testing.T) *bcWire {
	t.Helper()
	o, err := protect.New([]string{"https://seven.sliccy.ai", "https://vault.sliccy.ai"})
	if err != nil {
		t.Fatal(err)
	}
	w := &bcWire{t: t, made: map[string]bool{}}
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
	bcVerifyRoot(w.g)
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
	w.reset()
	w.feed(raw)
}

func (w *bcWire) quiet(raws ...string) {
	w.t.Helper()
	w.reset()
	for _, raw := range raws {
		w.feed(raw)
	}
	w.silent()
}

func (w *bcWire) feed(raw string) {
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

func bcCall(id int64, method, params, session string) string {
	if params != "" {
		params = `,"params":` + params
	}
	return `{"id":` + itoa(id) + `,"method":"` + method + `"` + params + bcSession(session) + `}`
}

func bcAnswer(id int64, result, session string) string {
	return `{"id":` + itoa(id) + `,"result":` + result + bcSession(session) + `}`
}

const bcError = `{"code":-32000,"message":"Failed to find context with id"}`

func bcFailure(id int64, session string) string {
	return `{"id":` + itoa(id) + `,"error":` + bcError + bcSession(session) + `}`
}

func bcRefusal(id int64, session, message string) string {
	b, _ := json.Marshal(map[string]any{"code": -32000, "message": message})
	return `{"error":` + string(b) + `,"id":` + itoa(id) + bcSession(session) + `}`
}

func bcSurface(t *testing.T) string {
	t.Helper()
	s := sliccbrowsers.Default().Refusals["surface.protected"]
	if s == "" {
		t.Fatal("the pinned catalog has no surface.protected refusal")
	}
	return s
}

func bcDispose(id int64, ctx, session string) string {
	return bcCall(id, "Target.disposeBrowserContext", `{"browserContextId":"`+ctx+`"}`, session)
}

func bcList(ids ...string) string {
	b, _ := json.Marshal(map[string]any{"browserContextIds": append([]string{}, ids...)})
	return string(b)
}

func (w *bcWire) forwarded(raw string) {
	w.t.Helper()
	w.reset()
	w.cmd(raw)
	if len(w.client) != 0 || len(w.chrome) != 1 || w.chrome[0] != raw {
		w.t.Fatalf("%s was not forwarded as sent: chrome=%q client=%q", raw, w.chrome, w.client)
	}
}

func (w *bcWire) refused(id int64, raw, session, message string) {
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

func (w *bcWire) silent() {
	w.t.Helper()
	if len(w.client) != 0 || len(w.chrome) != 0 {
		w.t.Fatalf("expected nothing: chrome=%q client=%q", w.chrome, w.client)
	}
}

func bcSameJSON(a, b string) bool {
	var x, y any
	if json.Unmarshal([]byte(a), &x) != nil || json.Unmarshal([]byte(b), &y) != nil {
		return false
	}
	return reflect.DeepEqual(x, y)
}

func (w *bcWire) sent(method, session, params string) int64 {
	w.t.Helper()
	if len(w.chrome) != 1 || len(w.client) != 0 {
		w.t.Fatalf("want one %s to the browser: chrome=%q client=%q", method, w.chrome, w.client)
	}
	var m struct {
		ID        *int64          `json:"id"`
		Method    string          `json:"method"`
		SessionID string          `json:"sessionId"`
		Params    json.RawMessage `json:"params"`
		Extra     json.RawMessage `json:"extra"`
	}
	if json.Unmarshal([]byte(w.chrome[0]), &m) != nil || m.ID == nil || *m.ID < relayIDBase || m.Method != method || m.SessionID != session {
		w.t.Fatalf("the browser got %s, want a fresh %s on %q", w.chrome[0], method, session)
	}
	if params == "" || params == "{}" {
		if len(m.Params) != 0 {
			w.t.Fatalf("the browser got %s, want no params", w.chrome[0])
		}
	} else if !bcSameJSON(string(m.Params), params) {
		w.t.Fatalf("the browser got %s, want params %s", w.chrome[0], params)
	}
	w.reset()
	return *m.ID
}

func (w *bcWire) browserSession(id int64) {
	w.t.Helper()
	w.forwarded(bcCall(id, "Target.attachToBrowserTarget", "", ""))
	w.in(bcAnswer(id, `{"sessionId":"`+bcBrowserSession+`"}`, ""))
	w.forwarded(bcCall(id+1, "Browser.getVersion", "", bcBrowserSession))
}

func (w *bcWire) creating(id int64, session, params string) int64 {
	w.t.Helper()
	w.reset()
	w.cmd(bcCall(id, "Target.createBrowserContext", params, session))
	return w.sent("Target.createBrowserContext", session, params)
}

func (w *bcWire) create(id int64, session, params, ctx string) {
	w.t.Helper()
	p := w.creating(id, session, params)
	w.in(bcAnswer(p, `{"browserContextId":"`+ctx+`"}`, session))
	w.delivered(bcAnswer(id, `{"browserContextId":"`+ctx+`"}`, session))
	w.made[ctx] = true
}

func (w *bcWire) disposed(id int64, ctx, session string) {
	w.t.Helper()
	w.forwarded(bcDispose(id, ctx, session))
	w.in(bcAnswer(id, `{}`, session))
	w.delivered(bcAnswer(id, `{}`, session))
	delete(w.made, ctx)
}

func (w *bcWire) answered(want []byte) {
	w.t.Helper()
	n := 0
	for _, m := range w.client {
		if bcSameJSON(m, string(want)) {
			n++
		}
	}
	if n != 1 {
		w.t.Fatalf("the client got %q, want %s exactly once", w.client, want)
	}
}

func (w *bcWire) notOwned(id int64, ctx, session string) {
	w.t.Helper()
	w.refused(id, bcDispose(id, ctx, session), session, bcRefused)
}

func (w *bcWire) listing(id int64, session string) int64 {
	w.t.Helper()
	w.reset()
	w.cmd(bcCall(id, "Target.getBrowserContexts", "", session))
	return w.sent("Target.getBrowserContexts", session, "")
}

func (w *bcWire) listed(id int64, session, result, want string) {
	w.t.Helper()
	p := w.listing(id, session)
	w.in(bcAnswer(p, result, session))
	w.delivered(want)
}

func (w *bcWire) cookiesRefused(id int64, ctx string) {
	w.t.Helper()
	w.refused(id, bcCall(id, "Storage.clearCookies", `{"browserContextId":"`+ctx+`"}`, ""), "", bcCookies)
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
				id := int64(100 + 10*i + j)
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
		id := int64(10 + i)
		w.cmd(bcCall(id, method, params, "S-BC-NEVER-SEEN"))
		if len(w.chrome) != 0 || len(w.client) != 1 || !bcSameJSON(w.client[0], string(missingSession(id, "S-BC-NEVER-SEEN"))) {
			t.Fatalf("%s on an unknown session: chrome=%q client=%q", method, w.chrome, w.client)
		}
		w.disposed(20, bcOwn, "")
	}
}

func TestBrowserContextEmptyOrNullSelectorRefused(t *testing.T) {
	for i, method := range []string{"Target.createBrowserContext", "Target.disposeBrowserContext", "Target.getBrowserContexts"} {
		for j, selector := range []string{`,"sessionId":""`, `,"sessionId":null`} {
			w := bcNew(t)
			w.create(1, "", "", bcOwn)
			params := ""
			if method == "Target.disposeBrowserContext" {
				params = `,"params":{"browserContextId":"` + bcOwn + `"}`
			}
			id := int64(10 + 10*i + j)
			w.refused(id, `{"id":`+itoa(id)+`,"method":"`+method+`"`+params+selector+`}`, "", bcSurface(t))
			w.disposed(90, bcOwn, "")
		}
	}
}

func TestBrowserContextBrowserRouteRoundTrip(t *testing.T) {
	for i, c := range []struct{ name, create, dispose, params string }{
		{"root", "", "", ""},
		{"root-options", "", "", `{"disposeOnDetach":true,"proxyServer":"http://proxy.ordinary.test:3128","proxyBypassList":"<-loopback>,*.internal.test"}`},
		{"root-no-detach", "", "", `{"disposeOnDetach":false,"proxyServer":""}`},
		{"browser-session", bcBrowserSession, bcBrowserSession, `{}`},
		{"root-then-browser-session", "", bcBrowserSession, `{"disposeOnDetach":true}`},
		{"browser-session-then-root", bcBrowserSession, "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := bcNew(t)
			w.browserSession(1)
			id := int64(10 + 10*i)
			w.create(id, c.create, c.params, bcOwn)
			w.forwarded(bcCall(id+1, "Storage.clearCookies", `{"browserContextId":"`+bcOwn+`"}`, ""))
			w.forwarded(bcCall(id+2, "Browser.resetPermissions", `{"browserContextId":"`+bcOwn+`"}`, ""))
			w.disposed(id+3, bcOwn, c.dispose)
			w.notOwned(id+4, bcOwn, c.dispose)
			w.notOwned(id+5, bcOwn, "")
		})
	}
}

func TestBrowserContextCreateOptionsRefused(t *testing.T) {
	for i, params := range []string{
		`{"originsWithUniversalNetworkAccess":["https://page.ordinary.test"]}`,
		`{"originsWithUniversalNetworkAccess":[]}`,
		`{"disposeOnDetach":true,"originsWithUniversalNetworkAccess":["https://seven.sliccy.ai"]}`,
		`{"originsWithUniversalNetworkAccess":null}`,
		`{"futureOption":true}`,
		`{"disposeOnDetach":"yes"}`,
		`{"disposeOnDetach":null}`,
		`{"proxyServer":null}`,
		`{"proxyServer":7}`,
		`{"proxyBypassList":["<-loopback>"]}`,
	} {
		for j, session := range []string{"", bcBrowserSession} {
			w := bcNew(t)
			w.browserSession(1)
			id := int64(10 + 10*i + j)
			w.refused(id, bcCall(id, "Target.createBrowserContext", params, session), session, bcOptions)
			w.create(id+500, session, `{"disposeOnDetach":true}`, bcOwn)
		}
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
				w.listed(6, "", `{"browserContextIds":["`+bcOwn+`"],"defaultBrowserContextId":"`+bcDefault+`"}`, bcAnswer(6, `{"browserContextIds":["`+bcOwn+`"],"defaultBrowserContextId":"`+bcDefault+`"}`, ""))
				id := int64(100 + j)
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
	b.listed(7, "", bcList(bcOwn), bcAnswer(7, bcList(), ""))
	b.create(8, "", "", bcSecond)
	a.notOwned(2, bcSecond, "")
	a.listed(3, "", bcList(bcOwn, bcSecond), bcAnswer(3, bcList(bcOwn), ""))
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
			p := w.creating(10, "", "")
			w.in(bcFailure(p, ""))
			w.delivered(bcFailure(10, ""))
		}},
		{"error-with-result", func(w *bcWire) {
			p := w.creating(10, "", "")
			w.in(`{"id":` + itoa(p) + `,"error":` + bcError + `,"result":{"browserContextId":"` + bcOwn + `"}}`)
			w.delivered(bcFailure(10, ""))
		}},
		{"client-id-answer", func(w *bcWire) {
			p := w.creating(10, "", "")
			w.quiet(bcAnswer(10, `{"browserContextId":"`+bcOwn+`"}`, ""))
			w.in(bcAnswer(p, `{"browserContextId":"`+bcSecond+`"}`, ""))
			w.delivered(bcAnswer(10, `{"browserContextId":"`+bcSecond+`"}`, ""))
		}},
		{"unsent-id", func(w *bcWire) {
			w.quiet(bcAnswer(relayIDBase+500, `{"browserContextId":"`+bcOwn+`"}`, ""))
		}},
		{"other-session", func(w *bcWire) {
			p := w.creating(12, "", "")
			w.reset()
			w.feed(bcAnswer(p, `{"browserContextId":"`+bcOwn+`"}`, bcBrowserSession))
			w.feed(bcAnswer(p, `{"browserContextId":"`+bcOwn+`"}`, bcPageSession))
			if len(w.client) != 0 {
				w.t.Fatalf("an answer on another session reached the client: %q", w.client)
			}
		}},
		{"other-method", func(w *bcWire) {
			w.forwarded(bcCall(13, "Browser.getVersion", "", ""))
			w.in(bcAnswer(13, `{"browserContextId":"`+bcOwn+`"}`, ""))
			w.forwarded(bcCall(14, "Target.getTargetInfo", "", ""))
			w.in(bcAnswer(14, `{"targetInfo":{"targetId":"BC-NEW","type":"page","url":"about:blank","browserContextId":"`+bcOwn+`"},"browserContextId":"`+bcOwn+`"}`, ""))
			p := w.listing(15, "")
			w.in(bcAnswer(p, `{"browserContextIds":["`+bcOwn+`"],"browserContextId":"`+bcOwn+`"}`, ""))
		}},
		{"malformed", func(w *bcWire) {
			for i, result := range []string{`{}`, `{"browserContextId":""}`, `{"browserContextId":7}`, `{"browserContextId":null}`, `{"browserContextId":["` + bcOwn + `"]}`, `{"browserContextId":{"id":"` + bcOwn + `"}}`, `[]`, `"` + bcOwn + `"`, `null`} {
				id := int64(20 + i)
				p := w.creating(id, "", "")
				w.in(bcAnswer(p, result, ""))
				w.delivered(bcRefusal(id, "", bcUnchecked))
			}
		}},
		{"existing-target-context", func(w *bcWire) {
			p := w.creating(30, "", "")
			w.in(bcAnswer(p, `{"browserContextId":"`+bcShared+`"}`, ""))
			w.delivered(bcRefusal(30, "", bcUnchecked))
			w.notOwned(31, bcShared, "")
			p = w.creating(32, "", "")
			w.in(`{"method":"Target.targetCreated","params":{"targetInfo":{"targetId":"BC-LATE","type":"page","url":"about:blank","title":"","attached":false,"browserContextId":"` + bcOwn + `"}},"sessionId":"RELAY"}`)
			w.reset()
			w.in(bcAnswer(p, `{"browserContextId":"`+bcOwn+`"}`, ""))
			w.delivered(bcRefusal(32, "", bcUnchecked))
		}},
		{"default-context", func(w *bcWire) {
			w.listed(40, "", `{"browserContextIds":[],"defaultBrowserContextId":"`+bcOwn+`"}`, bcAnswer(40, `{"browserContextIds":[],"defaultBrowserContextId":"`+bcOwn+`"}`, ""))
			p := w.creating(41, "", "")
			w.in(bcAnswer(p, `{"browserContextId":"`+bcOwn+`"}`, ""))
			w.delivered(bcRefusal(41, "", bcUnchecked))
		}},
		{"session-detached-before-answer", func(w *bcWire) {
			p := w.creating(50, bcBrowserSession, "")
			w.in(`{"method":"Target.detachedFromTarget","params":{"sessionId":"` + bcBrowserSession + `","targetId":"` + bcBrowserTarget + `"}}`)
			w.answered(missingSession(50, bcBrowserSession))
			w.quiet(bcAnswer(p, `{"browserContextId":"`+bcOwn+`"}`, bcBrowserSession))
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := bcNew(t)
			w.browserSession(1)
			c.run(w)
			w.notOwned(90, bcOwn, "")
			w.cookiesRefused(92, bcOwn)
			w.listed(93, "", bcList(bcOwn), bcAnswer(93, bcList(), ""))
		})
	}
}

func TestBrowserContextReusedClientID(t *testing.T) {
	w := bcNew(t)
	first := w.creating(10, "", "")
	w.refused(10, bcCall(10, "Browser.getVersion", "", ""), "", "slicc: refused: id 10 is in use")
	w.refused(10, bcCall(10, "Target.createBrowserContext", "", ""), "", "slicc: refused: id 10 is in use")
	w.in(bcAnswer(first, `{"browserContextId":"`+bcOwn+`"}`, ""))
	w.delivered(bcAnswer(10, `{"browserContextId":"`+bcOwn+`"}`, ""))
	w.disposed(11, bcOwn, "")
	second := w.creating(10, "", "")
	w.quiet(bcAnswer(first, `{"browserContextId":"`+bcOwn+`"}`, ""), bcAnswer(10, `{"browserContextId":"`+bcOwn+`"}`, ""))
	w.notOwned(12, bcOwn, "")
	w.in(bcAnswer(second, `{"browserContextId":"`+bcSecond+`"}`, ""))
	w.delivered(bcAnswer(10, `{"browserContextId":"`+bcSecond+`"}`, ""))
	w.notOwned(13, bcOwn, "")

	firstList := w.listing(20, "")
	w.in(bcAnswer(firstList, bcList(bcSecond, bcForeign), ""))
	w.delivered(bcAnswer(20, bcList(bcSecond), ""))
	secondList := w.listing(20, "")
	w.quiet(bcAnswer(firstList, bcList(bcSecond, bcForeign), ""), bcAnswer(20, bcList(bcSecond, bcForeign), ""))
	w.in(bcAnswer(secondList, bcList(bcSecond, bcForeign), ""))
	w.delivered(bcAnswer(20, bcList(bcSecond), ""))

	w.forwarded(bcDispose(30, bcSecond, ""))
	w.in(bcAnswer(30, `{}`, ""))
	w.delivered(bcAnswer(30, `{}`, ""))
	w.notOwned(31, bcSecond, "")
}

func TestBrowserContextDuplicateAnswerDoesNotRevive(t *testing.T) {
	w := bcNew(t)
	p := w.creating(1, "", "")
	w.in(bcAnswer(p, `{"browserContextId":"`+bcOwn+`"}`, ""))
	w.delivered(bcAnswer(1, `{"browserContextId":"`+bcOwn+`"}`, ""))
	w.quiet(bcAnswer(p, `{"browserContextId":"`+bcOwn+`"}`, ""))
	w.disposed(2, bcOwn, "")
	w.quiet(bcAnswer(p, `{"browserContextId":"`+bcOwn+`"}`, ""), bcAnswer(1, `{"browserContextId":"`+bcOwn+`"}`, ""), bcAnswer(2, `{}`, ""))
	w.notOwned(3, bcOwn, "")
}

func TestBrowserContextAuthorityEndsWhenDisposalStarts(t *testing.T) {
	w := bcNew(t)
	w.browserSession(1)
	w.create(5, "", "", bcOwn)
	w.forwarded(bcDispose(6, bcOwn, ""))
	w.notOwned(7, bcOwn, "")
	w.notOwned(8, bcOwn, bcBrowserSession)
	w.cookiesRefused(9, bcOwn)
	w.refused(10, bcCall(10, "Browser.resetPermissions", `{"browserContextId":"`+bcOwn+`"}`, ""), "", "slicc: refused: Browser.resetPermissions resets seven's permissions too")
	w.refused(11, bcCall(11, "Browser.grantPermissions", `{"browserContextId":"`+bcOwn+`","permissions":["geolocation"]}`, ""), "", "slicc: refused: Browser.grantPermissions without an origin reaches seven's origin too")
	w.listed(12, "", bcList(bcOwn), bcAnswer(12, bcList(), ""))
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
	w.notOwned(7, bcOwn, "")
	w.in(bcAnswer(6, `{}`, ""))
	w.delivered(bcAnswer(6, `{}`, ""))
}

func TestBrowserContextFailedDisposalDoesNotRevive(t *testing.T) {
	for i, session := range []string{"", bcBrowserSession} {
		w := bcNew(t)
		w.browserSession(1)
		w.create(5, "", "", bcOwn)
		id := int64(10 + i)
		w.forwarded(bcDispose(id, bcOwn, session))
		w.in(bcFailure(id, session))
		w.delivered(bcFailure(id, session))
		w.notOwned(20, bcOwn, "")
		w.notOwned(21, bcOwn, bcBrowserSession)
		w.cookiesRefused(22, bcOwn)
		w.listed(23, "", bcList(bcOwn), bcAnswer(23, bcList(), ""))
	}
}

func TestBrowserContextInventoryRevokesOmitted(t *testing.T) {
	w := bcNew(t)
	w.browserSession(1)
	w.create(5, "", "", bcOwn)
	w.create(6, bcBrowserSession, "", bcSecond)
	asked := w.listing(7, "")
	w.create(8, "", "", bcOwn+"-LATE")
	w.in(bcAnswer(asked, bcList(bcSecond, bcForeign), ""))
	w.delivered(bcAnswer(7, bcList(bcSecond), ""))
	w.notOwned(9, bcOwn, "")
	w.cookiesRefused(10, bcOwn)
	w.listed(11, "", bcList(bcOwn, bcSecond, bcOwn+"-LATE"), bcAnswer(11, bcList(bcSecond, bcOwn+"-LATE"), ""))
	w.disposed(12, bcOwn+"-LATE", "")

	omitted := w.listing(13, bcBrowserSession)
	w.in(bcAnswer(omitted, bcList(bcOwn+"-KEPT-NOT-YET"), bcBrowserSession))
	w.delivered(bcAnswer(13, bcList(), bcBrowserSession))
	w.notOwned(14, bcSecond, "")

	w.create(15, "", "", bcOwn+"-KEPT")
	failed := w.listing(16, "")
	w.in(bcFailure(failed, ""))
	w.delivered(bcFailure(16, ""))
	malformed := w.listing(17, "")
	w.in(bcAnswer(malformed, `{"browserContextIds":null}`, ""))
	w.delivered(bcRefusal(17, "", bcUnchecked))
	w.disposed(18, bcOwn+"-KEPT", "")
}

func TestBrowserContextCreatorSessionEnds(t *testing.T) {
	w := bcNew(t)
	w.browserSession(1)
	w.create(5, bcBrowserSession, `{"disposeOnDetach":true}`, bcOwn)
	w.create(6, "", `{"disposeOnDetach":true}`, bcSecond)
	w.reset()
	w.in(`{"method":"Target.detachedFromTarget","params":{"sessionId":"` + bcBrowserSession + `","targetId":"` + bcBrowserTarget + `"}}`)
	w.notOwned(7, bcOwn, "")
	w.cookiesRefused(8, bcOwn)
	w.listed(9, "", bcList(bcOwn, bcSecond), bcAnswer(9, bcList(bcSecond), ""))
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
	w.listed(10, "", `{"browserContextIds":`+all+`,"defaultBrowserContextId":"`+bcDefault+`","otherContexts":`+all+`}`, bcAnswer(10, `{"browserContextIds":["`+bcOwn+`","`+bcSecond+`"],"defaultBrowserContextId":"`+bcDefault+`"}`, ""))
	w.listed(11, bcBrowserSession, `{"browserContextIds":`+all+`}`, bcAnswer(11, `{"browserContextIds":["`+bcOwn+`","`+bcSecond+`"]}`, bcBrowserSession))
	for i, result := range []string{
		`{"browserContextIds":"` + bcOwn + `"}`,
		`{"browserContextIds":` + all + `,"defaultBrowserContextId":7}`,
		`{"browserContextIds":` + all + `,"defaultBrowserContextId":""}`,
		`{"browserContextIds":` + all + `,"defaultBrowserContextId":null}`,
		`{"browserContextIds":["` + bcOwn + `",7,"` + bcForeign + `"]}`,
		`{"browserContextIds":["` + bcOwn + `","","` + bcForeign + `"]}`,
		`{"browserContextIds":null}`,
		`{}`,
		`[` + all + `]`,
		all,
		`"` + bcOwn + `"`,
		`null`,
	} {
		id := int64(20 + i)
		w.listed(id, "", result, bcRefusal(id, "", bcUnchecked))
	}
	for i, raw := range []string{
		`,"error":` + bcError,
		`,"error":` + bcError + `,"result":{"browserContextIds":` + all + `}`,
		`,"result":{"browserContextIds":` + all + `},"error":` + bcError,
	} {
		id := int64(40 + i)
		p := w.listing(id, "")
		w.in(`{"id":` + itoa(p) + raw + `}`)
		w.delivered(bcFailure(id, ""))
	}
	w.notOwned(50, bcDefault, "")
	w.notOwned(51, bcForeign, "")
	w.disposed(52, bcOwn, "")
	w.listed(53, "", `{"browserContextIds":`+all+`}`, bcAnswer(53, bcList(bcSecond), ""))
	w.disposed(54, bcSecond, bcBrowserSession)
	w.listed(55, "", `{"browserContextIds":`+all+`}`, bcAnswer(55, bcList(), ""))
}

func TestBrowserContextListedDefaultNeverOwned(t *testing.T) {
	w := bcNew(t)
	w.create(5, "", "", bcOwn)
	w.listed(6, "", `{"browserContextIds":["`+bcOwn+`"],"defaultBrowserContextId":"`+bcOwn+`"}`, bcAnswer(6, `{"browserContextIds":[],"defaultBrowserContextId":"`+bcOwn+`"}`, ""))
	w.notOwned(7, bcOwn, "")
}

func TestBrowserContextLedgerBounded(t *testing.T) {
	w := bcNew(t)
	var pending []int64
	for i := range bcMaxCalls {
		pending = append(pending, w.creating(int64(1000+i), "", ""))
	}
	w.refused(999, bcCall(999, "Target.createBrowserContext", "", ""), "", bcLimit)
	w.refused(998, bcCall(998, "Target.getBrowserContexts", "", ""), "", bcLimit)
	for i, p := range pending {
		w.reset()
		w.in(bcAnswer(p, `{"browserContextId":"CTX-`+itoa(int64(i))+`"}`, ""))
		w.delivered(bcAnswer(int64(1000+i), `{"browserContextId":"CTX-`+itoa(int64(i))+`"}`, ""))
	}
	for i := bcMaxCalls; i < bcMaxContexts-1; i++ {
		w.create(int64(1000+i), "", "", "CTX-"+itoa(int64(i)))
	}
	last := w.creating(2000, "", "")
	w.refused(2001, bcCall(2001, "Target.createBrowserContext", "", ""), "", bcLimit)
	w.in(bcAnswer(last, `{"browserContextId":"CTX-LAST"}`, ""))
	w.delivered(bcAnswer(2000, `{"browserContextId":"CTX-LAST"}`, ""))
	w.refused(2002, bcCall(2002, "Target.createBrowserContext", "", ""), "", bcLimit)
	w.disposed(2003, "CTX-LAST", "")
	w.create(2004, "", "", "CTX-AGAIN")

	d := bcNew(t)
	for i := range bcMaxDefaults {
		d.listed(int64(10+i), "", `{"browserContextIds":[],"defaultBrowserContextId":"DEF-`+itoa(int64(i))+`"}`, bcAnswer(int64(10+i), `{"browserContextIds":[],"defaultBrowserContextId":"DEF-`+itoa(int64(i))+`"}`, ""))
	}
	d.create(50, "", "", bcOwn)
	d.listed(51, "", `{"browserContextIds":["`+bcOwn+`"],"defaultBrowserContextId":"DEF-OVER"}`, bcAnswer(51, `{"browserContextIds":["`+bcOwn+`"],"defaultBrowserContextId":"DEF-OVER"}`, ""))
	d.refused(52, bcCall(52, "Target.createBrowserContext", "", ""), "", bcLimit)
	d.notOwned(53, "DEF-OVER", "")
	d.disposed(54, bcOwn, "")
}

func TestBrowserContextPermanentBrowserRouteUnchanged(t *testing.T) {
	for i, session := range []string{"", bcBrowserSession} {
		w := bcNew(t)
		w.browserSession(1)
		w.create(5, "", "", bcOwn)
		id := int64(100 * (i + 1))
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

func bcVerifyRoot(g *guard) {
	var call struct {
		ID int64 `json:"id"`
	}
	_ = json.Unmarshal(g.beginRootRead(), &call)
	g.fromBrowser([]byte(`{"id":` + itoa(call.ID) + `,"result":{"targetInfo":{"targetId":"` + bcBrowserTarget + `","type":"browser","url":"","title":"","attached":true}}}`))
	g.endRootRead()
}

func bcDetachEvent(session string) string {
	return `{"method":"Target.detachedFromTarget","params":{"sessionId":"` + session + `","targetId":"` + bcBrowserTarget + `"}}`
}

func (w *bcWire) nestedSession(id int64, parent, session string) {
	w.t.Helper()
	w.forwarded(bcCall(id, "Target.attachToBrowserTarget", "", parent))
	w.in(bcAnswer(id, `{"sessionId":"`+session+`"}`, parent))
}

func bcAttachedEvent(parent, session, typ, target string) string {
	return `{"method":"Target.attachedToTarget"` + bcSession(parent) + `,"params":{"sessionId":"` + session + `","targetInfo":{"targetId":"` + target + `","type":"` + typ + `","url":"","title":"","attached":true},"waitingForDebugger":false}}`
}

func (w *bcWire) contextRouteRefused(t *testing.T, id int64, session string) {
	t.Helper()
	w.refused(id, bcCall(id, "Target.createBrowserContext", "", session), session, bcSurface(t))
	w.refused(id+1, bcCall(id+1, "Target.getBrowserContexts", "", session), session, bcSurface(t))
	w.refused(id+2, bcDispose(id+2, bcOwn, session), session, bcSurface(t))
}

func TestBrowserContextNestedRoutesRefused(t *testing.T) {
	const (
		replied   = "S-BC-NESTED"
		announced = "S-BC-NESTED-EVENT"
		below     = "S-BC-NESTED-BELOW"
		placeless = "S-BC-PLACELESS"
	)
	w := bcNew(t)
	w.browserSession(1)
	w.nestedSession(3, bcBrowserSession, replied)
	w.in(bcAttachedEvent(bcBrowserSession, announced, "browser", bcBrowserTarget))
	w.nestedSession(4, replied, below)
	w.g.mu.Lock()
	w.g.browserSessions[placeless] = true
	routes := []bool{w.g.browserSessions[replied], w.g.browserSessions[announced], w.g.browserSessions[below]}
	w.g.mu.Unlock()
	for i, ok := range routes {
		if !ok {
			t.Fatalf("nested browser session %d is not tracked as a browser session", i)
		}
	}
	w.create(5, "", "", bcOwn)
	for i, session := range []string{replied, announced, below, placeless} {
		w.contextRouteRefused(t, int64(10+10*i), session)
		w.forwarded(bcCall(int64(15+10*i), "Browser.getVersion", "", session))
	}
	w.create(60, bcBrowserSession, "", bcSecond)
	w.disposed(61, bcSecond, bcBrowserSession)
	w.disposed(62, bcOwn, "")
}

func TestBrowserContextAnnouncedDirectSession(t *testing.T) {
	const direct = "S-BC-DIRECT"
	w := bcNew(t)
	w.in(bcAttachedEvent("", direct, "browser", bcBrowserTarget))
	w.create(5, direct, `{"disposeOnDetach":true}`, bcOwn)
	w.listed(6, direct, bcList(bcOwn, bcForeign), bcAnswer(6, bcList(bcOwn), direct))
	w.forwarded(bcCall(7, "Target.attachToBrowserTarget", "", direct))
	w.in(bcAnswer(7, `{"sessionId":"S-BC-DIRECT-CHILD"}`, direct))
	w.in(bcAttachedEvent(direct, "S-BC-DIRECT-EVENT", "browser", bcBrowserTarget))
	pending := w.creating(8, direct, "")
	listing := w.listing(9, direct)
	w.in(bcDetachEvent(direct))
	first := -1
	for i, m := range w.client {
		if first < 0 && strings.Contains(m, "Target.detachedFromTarget") {
			first = i
		}
	}
	for _, want := range []string{string(missingSession(8, direct)), string(missingSession(9, direct))} {
		at := -1
		for i, m := range w.client {
			if bcSameJSON(m, want) {
				at = i
			}
		}
		if at < 0 || first < 0 || at > first {
			t.Fatalf("the detach delivered %q, want %s before any detach event", w.client, want)
		}
	}
	w.quiet(bcAnswer(pending, `{"browserContextId":"`+bcSecond+`"}`, direct), bcAnswer(listing, bcList(bcOwn), direct))
	w.notOwned(10, bcOwn, "")
}

func TestBrowserContextDetachRetiresAtAdmission(t *testing.T) {
	for _, c := range []struct{ name, params string }{
		{"session", `{"sessionId":"` + bcBrowserSession + `"}`},
		{"target", `{"targetId":"` + bcBrowserTarget + `"}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := bcNew(t)
			w.browserSession(1)
			w.create(5, bcBrowserSession, `{"disposeOnDetach":true}`, bcOwn)
			w.create(7, "", `{"disposeOnDetach":true}`, bcSecond)
			pending := w.creating(8, bcBrowserSession, `{"disposeOnDetach":true}`)
			w.forwarded(bcCall(20, "Target.detachFromTarget", c.params, ""))
			w.notOwned(21, bcOwn, "")
			w.cookiesRefused(24, bcOwn)
			w.contextRouteRefused(t, 30, bcBrowserSession)
			w.listed(25, "", bcList(bcOwn, bcSecond), bcAnswer(25, bcList(bcSecond), ""))
			w.in(bcAnswer(pending, `{"browserContextId":"`+bcOwn+`-PENDING"}`, bcBrowserSession))
			w.delivered(bcRefusal(8, bcBrowserSession, bcEnded))
			w.notOwned(26, bcOwn+"-PENDING", "")
			w.in(bcFailure(20, ""))
			w.contextRouteRefused(t, 40, bcBrowserSession)
			w.notOwned(27, bcOwn, "")
			w.create(50, "", "", bcOwn+"-ROOT")
			w.disposed(51, bcOwn+"-ROOT", "")
			w.disposed(28, bcSecond, "")
		})
	}
	t.Run("other-session", func(t *testing.T) {
		w := bcNew(t)
		w.browserSession(1)
		w.create(5, bcBrowserSession, "", bcOwn)
		pending := w.creating(8, bcBrowserSession, "")
		w.forwarded(bcCall(20, "Target.detachFromTarget", `{"sessionId":"`+bcPageSession+`"}`, ""))
		w.in(bcAnswer(pending, `{"browserContextId":"`+bcSecond+`"}`, bcBrowserSession))
		w.delivered(bcAnswer(8, `{"browserContextId":"`+bcSecond+`"}`, bcBrowserSession))
		w.made[bcSecond] = true
		w.disposed(22, bcOwn, bcBrowserSession)
		w.disposed(23, bcSecond, "")
	})
}

func TestBrowserContextDetachSettlesRemappedCalls(t *testing.T) {
	w := bcNew(t)
	w.browserSession(1)
	created := w.creating(10, bcBrowserSession, "")
	listed := w.listing(11, bcBrowserSession)
	root := w.creating(14, "", "")
	w.in(bcDetachEvent(bcBrowserSession))
	w.answered(missingSession(10, bcBrowserSession))
	w.answered(missingSession(11, bcBrowserSession))
	w.answered(missingSession(2, bcBrowserSession))
	if len(w.client) != 4 || !bcSameJSON(w.client[len(w.client)-1], bcDetachEvent(bcBrowserSession)) {
		t.Fatalf("the detach delivered %q, want three answers and then the event", w.client)
	}
	w.quiet(
		bcAnswer(created, `{"browserContextId":"`+bcOwn+`"}`, bcBrowserSession),
		bcAnswer(listed, bcList(bcOwn), bcBrowserSession),
	)
	w.notOwned(16, bcOwn, "")
	w.in(bcAnswer(root, `{"browserContextId":"`+bcSecond+`"}`, ""))
	w.delivered(bcAnswer(14, `{"browserContextId":"`+bcSecond+`"}`, ""))
	w.made[bcSecond] = true
	w.disposed(18, bcSecond, "")
}

func TestBrowserContextLostSettlesRemappedCalls(t *testing.T) {
	w := bcNew(t)
	w.browserSession(1)
	created := w.creating(10, "", "")
	listed := w.listing(11, bcBrowserSession)
	w.in(`{"method":"Target.detachedFromTarget","params":{"sessionId":"RELAY","targetId":"` + bcBrowserTarget + `"}}`)
	w.answered(bcRefusalBytes(10, "", "slicc: refused: "+refusedLost))
	w.answered(bcRefusalBytes(11, bcBrowserSession, "slicc: refused: "+refusedLost))
	if len(w.client) != 2 {
		t.Fatalf("losing the guard delivered %q, want two answers", w.client)
	}
	w.quiet(bcAnswer(created, `{"browserContextId":"`+bcOwn+`"}`, ""), bcAnswer(listed, bcList(bcOwn), bcBrowserSession))
	w.refused(12, bcCall(12, "Target.createBrowserContext", "", ""), "", "slicc: refused: "+refusedLost)
}

func bcRefusalBytes(id int64, session, message string) []byte {
	return []byte(bcRefusal(id, session, message))
}

func TestBrowserContextDefaultOverflowBlocksOutstandingCreate(t *testing.T) {
	w := bcNew(t)
	for i := range bcMaxDefaults {
		id := int64(10 + i)
		result := `{"browserContextIds":[],"defaultBrowserContextId":"DEF-` + itoa(int64(i)) + `"}`
		w.listed(id, "", result, bcAnswer(id, result, ""))
	}
	pending := w.creating(40, "", "")
	over := `{"browserContextIds":[],"defaultBrowserContextId":"DEF-OVER"}`
	w.listed(41, "", over, bcAnswer(41, over, ""))
	w.in(bcAnswer(pending, `{"browserContextId":"DEF-OVER"}`, ""))
	w.delivered(bcRefusal(40, "", bcLimit))
	w.notOwned(42, "DEF-OVER", "")
	w.cookiesRefused(43, "DEF-OVER")
}

func TestBrowserContextErrorShapes(t *testing.T) {
	bad := []string{`null`, `[]`, `"no"`, `7`, `{}`, `{"message":"x"}`, `{"code":"-32000","message":"x"}`, `{"code":-32000}`, `{"code":-32000,"message":7}`, `{"code":1.5,"message":"x"}`}
	for i, e := range bad {
		for j, method := range []string{"create", "list"} {
			w := bcNew(t)
			id := int64(10 + 10*i + j)
			var p int64
			if method == "create" {
				p = w.creating(id, "", "")
			} else {
				p = w.listing(id, "")
			}
			w.in(`{"id":` + itoa(p) + `,"error":` + e + `,"result":{"browserContextId":"` + bcOwn + `","browserContextIds":["` + bcOwn + `"]}}`)
			w.delivered(bcRefusal(id, "", bcUnchecked))
			w.notOwned(id+500, bcOwn, "")
		}
	}
	w := bcNew(t)
	p := w.creating(1, "", "")
	w.in(`{"id":` + itoa(p) + `,"error":{"code":-32000,"message":"no","data":"detail"}}`)
	w.delivered(`{"id":1,"error":{"code":-32000,"message":"no","data":"detail"}}`)
}

func TestBrowserContextDocumentsOnlyProjection(t *testing.T) {
	w := bcNew(t)
	failed := w.creating(1, "", "")
	created := w.creating(2, "", "")
	listed := w.listing(3, "")
	w.g.mu.Lock()
	w.g.documentsOnly = true
	w.g.mu.Unlock()
	w.in(`{"id":` + itoa(failed) + `,"error":{"code":-32000,"message":"no","data":"detail"}}`)
	w.delivered(`{"id":1,"error":{"code":-32000,"message":"no"}}`)
	w.in(bcAnswer(created, `{"browserContextId":"`+bcOwn+`"}`, ""))
	w.delivered(bcRefusal(2, "", "slicc: refused: "+refusedDocumentsCommand))
	w.in(bcAnswer(listed, bcList(bcOwn), ""))
	w.delivered(bcRefusal(3, "", "slicc: refused: "+refusedDocumentsCommand))
	w.g.mu.Lock()
	w.g.documentsOnly = false
	w.g.mu.Unlock()
	w.notOwned(4, bcOwn, "")
}

func TestBrowserContextOverlappingClientKey(t *testing.T) {
	w := bcNew(t)
	p := w.creating(10, "", "")
	w.refused(10, bcCall(10, "Slicc.action", `{"type":"click"}`, ""), "", "slicc: refused: id 10 is in use")
	c, _, ok := parseCommand([]byte(bcCall(10, "Target.closeTarget", `{"targetId":"`+bcPage+`"}`, "")))
	if !ok {
		t.Fatal("parse")
	}
	w.g.mu.Lock()
	v := w.g.admitLocked(c)
	w.g.mu.Unlock()
	if v.forward != nil || len(v.send) != 0 || !bcSameJSON(string(v.reply), bcRefusal(10, "", "slicc: refused: id 10 is in use")) {
		t.Fatalf("a late admission on a busy key: forward=%s reply=%s", v.forward, v.reply)
	}
	w.in(bcAnswer(p, `{"browserContextId":"`+bcOwn+`"}`, ""))
	w.delivered(bcAnswer(10, `{"browserContextId":"`+bcOwn+`"}`, ""))
}

func TestBrowserContextWireIDExhaustion(t *testing.T) {
	w := bcNew(t)
	w.g.mu.Lock()
	w.g.nextID = 2147483647
	w.g.mu.Unlock()
	w.refused(1, bcCall(1, "Target.createBrowserContext", "", ""), "", "slicc: refused: "+refusedLost)
	w.refused(2, bcCall(2, "Target.getBrowserContexts", "", ""), "", "slicc: refused: "+refusedLost)
	w.refused(3, bcCall(3, "Browser.getVersion", "", ""), "", "slicc: refused: "+refusedLost)
}

func TestBrowserContextDisposeAnswerChecked(t *testing.T) {
	for i, form := range []string{
		`{"id":ID}`,
		`{"id":ID,"result":7}`,
		`{"id":ID,"result":[]}`,
		`{"id":ID,"result":null}`,
		`{"id":ID,"result":"ok"}`,
		`{"id":ID,"result":{"success":true}}`,
		`{"id":ID,"error":null}`,
		`{"id":ID,"error":"no"}`,
		`{"id":ID,"error":[]}`,
		`{"id":ID,"error":{"code":"-32000","message":"no"}}`,
		`{"id":ID,"error":{"code":-32000}}`,
		`{"id":ID,"error":{"code":-32000,"message":7}}`,
		`{"id":ID,"error":null,"result":{}}`,
	} {
		for j, session := range []string{"", bcBrowserSession} {
			w := bcNew(t)
			w.browserSession(1)
			w.create(5, "", "", bcOwn)
			id := int64(100 + 10*i + j)
			w.forwarded(bcDispose(id, bcOwn, session))
			answer := strings.Replace(form, "ID", itoa(id), 1)
			if session != "" {
				answer = strings.TrimSuffix(answer, "}") + bcSession(session) + "}"
			}
			w.in(answer)
			w.delivered(bcRefusal(id, session, bcUnchecked))
			w.notOwned(id+1000, bcOwn, "")
		}
	}
	w := bcNew(t)
	w.create(1, "", "", bcOwn)
	w.create(2, "", "", bcSecond)
	w.create(3, "", "", bcOwn+"-3")
	w.forwarded(bcDispose(10, bcOwn, ""))
	w.in(`{"id":10,"error":{"code":-32000,"message":"no","data":"detail"},"result":{}}`)
	w.delivered(`{"id":10,"error":{"code":-32000,"message":"no","data":"detail"}}`)
	w.forwarded(bcDispose(11, bcSecond, ""))
	w.forwarded(bcDispose(12, bcOwn+"-3", ""))
	w.g.mu.Lock()
	w.g.documentsOnly = true
	w.g.mu.Unlock()
	w.in(`{"id":11,"error":{"code":-32000,"message":"no","data":"detail"}}`)
	w.delivered(`{"id":11,"error":{"code":-32000,"message":"no"}}`)
	w.in(`{"id":12,"result":{}}`)
	w.delivered(`{"id":12,"result":{}}`)
}

type bcStream struct {
	mu       sync.Mutex
	frames   []string
	closedAt int
	done     chan struct{}
}

func (s *bcStream) Read([]byte) (int, error) { return 0, io.EOF }
func (s *bcStream) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for rest := p; len(rest) >= 4; {
		n := int(binary.BigEndian.Uint32(rest))
		s.frames = append(s.frames, string(rest[4:4+n]))
		rest = rest[4+n:]
	}
	return len(p), nil
}
func (s *bcStream) OpenPayload() json.RawMessage { return nil }
func (s *bcStream) Done() <-chan struct{}        { return s.done }
func (s *bcStream) Accept(any) error             { return nil }
func (s *bcStream) Reset(string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closedAt == 0 {
		s.closedAt = -1
	}
	return nil
}
func (s *bcStream) CloseWrite() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closedAt = len(s.frames) + 1
	return nil
}
func (s *bcStream) WaitWritable(context.Context, int) error           { return nil }
func (s *bcStream) TryWrite(p []byte) (bool, error)                   { _, err := s.Write(p); return true, err }
func (s *bcStream) ReserveAllocation(n int, _ bool) *link.Reservation { return link.ReserveLocal(n) }

func TestBrowserContextOrderlyEndAnswersCalls(t *testing.T) {
	closed := "slicc: refused: the browser closed its connection before answering"
	for _, c := range []struct {
		name      string
		pageEnded bool
		err       error
	}{
		{"browser-closed", false, websocket.CloseError{Code: websocket.StatusNormalClosure}},
		{"client-ended", true, io.EOF},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := bcNew(t)
			w.browserSession(1)
			created := w.creating(10, "", "")
			listed := w.listing(11, bcBrowserSession)
			s := &bcStream{done: make(chan struct{})}
			rl := &relay{g: w.g, s: s, logf: func(string, ...any) {}, parked: map[parkKey][]parkedMessage{}}
			rl.pageEnded.Store(c.pageEnded)
			rl.browserClosed(c.err)
			want := []string{bcRefusal(10, "", closed), bcRefusal(11, bcBrowserSession, closed)}
			if len(s.frames) != 2 || !bcSameJSON(s.frames[0], want[0]) || !bcSameJSON(s.frames[1], want[1]) || s.closedAt != 3 {
				t.Fatalf("the client got %q, closed at %d; want %q and then the end", s.frames, s.closedAt, want)
			}
			w.quiet(bcAnswer(created, `{"browserContextId":"`+bcOwn+`"}`, ""), bcAnswer(listed, bcList(bcOwn), bcBrowserSession))
			w.notOwned(12, bcOwn, "")
		})
	}
	t.Run("client-gone", func(t *testing.T) {
		w := bcNew(t)
		w.creating(10, "", "")
		s := &bcStream{done: make(chan struct{})}
		close(s.done)
		rl := &relay{g: w.g, s: s, logf: func(string, ...any) {}, parked: map[parkKey][]parkedMessage{}}
		rl.browserClosed(websocket.CloseError{Code: websocket.StatusNormalClosure})
		if len(s.frames) != 0 || s.closedAt != 0 {
			t.Fatalf("a gone client got %q, closed at %d", s.frames, s.closedAt)
		}
	})
}

func TestBrowserContextCreateIDBounded(t *testing.T) {
	long := strings.Repeat("C", 257)
	w := bcNew(t)
	p := w.creating(1, "", "")
	w.in(bcAnswer(p, `{"browserContextId":"`+long+`"}`, ""))
	w.delivered(bcRefusal(1, "", bcUnchecked))
	w.notOwned(2, long, "")
	w.listed(3, "", `{"browserContextIds":[],"defaultBrowserContextId":"`+long+`"}`, bcRefusal(3, "", bcUnchecked))
	edge := strings.Repeat("C", 256)
	w.create(4, "", "", edge)
	w.disposed(5, edge, "")
}

func TestBrowserContextStaleAttachNotRegistered(t *testing.T) {
	const late = "S-BC-LATE"
	for i, method := range []string{"Target.attachToBrowserTarget", "Target.attachToTarget"} {
		w := bcNew(t)
		params := ""
		if method == "Target.attachToTarget" {
			params = `{"targetId":"` + bcBrowserTarget + `","flatten":true}`
		}
		id := int64(10 + 10*i)
		w.reset()
		w.cmd(bcCall(id, method, params, ""))
		if len(w.chrome) != 1 || len(w.client) != 0 {
			t.Fatalf("%s was not forwarded: chrome=%q client=%q", method, w.chrome, w.client)
		}
		w.in(bcDetachEvent(late))
		w.in(bcAnswer(id, `{"sessionId":"`+late+`"}`, ""))
		w.g.mu.Lock()
		browser := w.g.browserSessions[late]
		w.g.mu.Unlock()
		if browser {
			t.Fatalf("%s answered after %s detached registered it as a browser session", method, late)
		}
		for j, m := range []string{"Target.createBrowserContext", "Target.getBrowserContexts"} {
			w.reset()
			w.cmd(bcCall(id+1+int64(j), m, "", late))
			if len(w.chrome) != 0 || len(w.client) != 1 {
				t.Fatalf("%s on a detached session: chrome=%q client=%q", m, w.chrome, w.client)
			}
		}
		w.create(id+5, "", "", bcOwn)
		w.disposed(id+6, bcOwn, "")
	}
}
