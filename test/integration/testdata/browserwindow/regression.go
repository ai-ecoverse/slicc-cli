package cdp

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	sliccbrowsers "github.com/ai-ecoverse/slicc-browsers"
	"github.com/ai-ecoverse/slicc-cli/internal/protect"
	"github.com/coder/websocket"
)

const (
	bwPage           = "BW-PAGE"
	bwPageSession    = "S-BW-PAGE"
	bwGuardSession   = "S-BW-GUARD"
	bwBrowserSession = "S-BW-BROWSER"
	bwPageURL        = "https://page.ordinary.test/app"
	bwBrowserTarget  = "BW-BROWSER-TARGET"
	bwOtherTarget    = "BW-OTHER"
	bwRelay          = "RELAY"
)

var bwChildren = []struct{ name, target, session, typ, url string }{
	{"iframe", "BW-IFRAME", "S-BW-IFRAME", "iframe", "https://frame.other.test/inner"},
	{"service_worker", "BW-SW", "S-BW-SW", "service_worker", "https://page.ordinary.test/sw.js"},
	{"worker", "BW-WORKER", "S-BW-WORKER", "worker", "https://page.ordinary.test/w.js"},
}

type bwWire struct {
	t      *testing.T
	g      *guard
	chrome []string
	client []string
}

func bwNew(t *testing.T) *bwWire {
	t.Helper()
	o, err := protect.New([]string{"https://seven.sliccy.ai", "https://vault.sliccy.ai"})
	if err != nil {
		t.Fatal(err)
	}
	w := &bwWire{t: t}
	w.g = newGuard(o, nil)
	w.g.relaySession = bwRelay
	w.g.flushAsync = func(send, page [][]byte) {}
	infos := []targetInfo{
		{TargetID: bwPage, Type: "page", URL: bwPageURL, BrowserContextID: "CTX"},
		{TargetID: bwBrowserTarget, Type: "browser"},
		{TargetID: bwOtherTarget, Type: "page", URL: "https://other.ordinary.test/doc", BrowserContextID: "CTX"},
	}
	for _, c := range bwChildren {
		info := targetInfo{TargetID: c.target, Type: c.typ, URL: c.url, BrowserContextID: "CTX"}
		if c.typ == "iframe" {
			info.ParentFrameID = bwPage
		}
		infos = append(infos, info)
	}
	w.g.observeAll(infos)
	w.g.mu.Lock()
	w.g.sessions[bwPageSession] = &session{id: bwPageSession, target: bwPage, typ: "page"}
	nt := &navTarget{target: bwPage, session: bwGuardSession, ready: make(chan struct{}), done: true}
	w.g.navTargets[bwPage] = nt
	w.g.navSessions[bwGuardSession] = nt
	for _, c := range bwChildren {
		w.g.sessions[c.session] = &session{id: c.session, target: c.target, parent: bwPageSession, typ: c.typ}
		nt := &navTarget{target: c.target, session: bwGuardSession + "-" + c.name, ready: make(chan struct{}), done: true, worker: c.typ != "iframe"}
		w.g.navTargets[c.target] = nt
		w.g.navSessions[nt.session] = nt
	}
	w.g.mu.Unlock()
	return w
}

func (w *bwWire) reset() {
	w.chrome, w.client = nil, nil
}

func (w *bwWire) cmd(raw string) pageVerdict {
	w.t.Helper()
	c, id, ok := parseCommand([]byte(raw))
	v := w.g.fromCommand(c, id, ok)
	if v.wait != nil || v.history != nil || v.extension != nil || v.closeProof != nil {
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
	return v
}

func (w *bwWire) in(raw string) {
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

func bwSession(session string) string {
	if session == "" {
		return ""
	}
	return `,"sessionId":"` + session + `"`
}

func bwCommand(id int, method, params, session string) string {
	out := `{"id":` + itoa(int64(id)) + `,"method":"` + method + `"`
	if params != "" {
		out += `,"params":` + params
	}
	return out + bwSession(session) + `}`
}

func bwRefusal(id int, session, message string) string {
	b, _ := json.Marshal(map[string]any{"code": -32000, "message": message})
	return `{"error":` + string(b) + `,"id":` + itoa(int64(id)) + bwSession(session) + `}`
}

func bwSurface(t *testing.T) string {
	t.Helper()
	s := sliccbrowsers.Default().Refusals["surface.protected"]
	if s == "" {
		t.Fatal("the pinned catalog has no surface.protected refusal")
	}
	return s
}

func (w *bwWire) mustForward(raw string) {
	w.t.Helper()
	w.reset()
	v := w.cmd(raw)
	if v.window != nil || len(w.client) != 0 || len(w.chrome) != 1 || w.chrome[0] != raw {
		w.t.Fatalf("%s was not forwarded as sent: chrome=%q client=%q", raw, w.chrome, w.client)
	}
}

func (w *bwWire) mustRefuse(id int, raw, session string) {
	w.t.Helper()
	w.reset()
	v := w.cmd(raw)
	if v.window != nil {
		w.t.Fatalf("%s was taken for a window read", raw)
	}
	if len(w.chrome) != 0 {
		w.t.Fatalf("%s reached the browser: %q", raw, w.chrome)
	}
	if want := bwRefusal(id, session, bwSurface(w.t)); len(w.client) != 1 || w.client[0] != want {
		w.t.Fatalf("%s answered %q, want %s", raw, w.client, want)
	}
}

func (w *bwWire) browserSession(id int) {
	w.t.Helper()
	w.mustForward(bwCommand(id, "Target.attachToBrowserTarget", "", ""))
	w.in(`{"id":` + itoa(int64(id)) + `,"result":{"sessionId":"` + bwBrowserSession + `"}}`)
	w.g.mu.Lock()
	known := w.g.browserSessions[bwBrowserSession]
	w.g.mu.Unlock()
	if !known {
		w.t.Fatal("the browser session is not tracked")
	}
}

func bwRoutes(w *bwWire) []string {
	w.browserSession(1)
	routes := []string{"", bwBrowserSession, bwPageSession, "S-BW-UNKNOWN"}
	for _, c := range bwChildren {
		routes = append(routes, c.session)
	}
	return routes
}

func TestBrowserWindowCloseRefusedOnEveryRoute(t *testing.T) {
	w := bwNew(t)
	for i, session := range bwRoutes(w) {
		for j, params := range []string{"", `{}`} {
			id := 100 + 10*i + j
			w.mustRefuse(id, bwCommand(id, "Browser.close", params, session), session)
		}
	}
}

func TestBrowserWindowContentsSizeRefusedOnEveryRoute(t *testing.T) {
	w := bwNew(t)
	for i, session := range bwRoutes(w) {
		for j, params := range []string{`{"windowId":7,"width":800,"height":600}`, `{"windowId":7}`} {
			id := 200 + 10*i + j
			w.mustRefuse(id, bwCommand(id, "Browser.setContentsSize", params, session), session)
		}
	}
}

var bwResizeForms = []string{
	`{"windowId":7,"bounds":{"width":800,"height":600}}`,
	`{"windowId":7,"bounds":{"windowState":"normal"}}`,
	`{"windowId":7,"bounds":{"left":0,"top":0}}`,
	`{"windowId":7,"bounds":{"width":800,"height":600,"left":0}}`,
}

func TestBrowserWindowResizeRefusedOffPage(t *testing.T) {
	w := bwNew(t)
	w.browserSession(1)
	routes := []string{"", bwBrowserSession}
	for _, c := range bwChildren {
		routes = append(routes, c.session)
	}
	for i, session := range routes {
		for j, params := range bwResizeForms {
			id := 250 + 10*i + j
			w.mustRefuse(id, bwCommand(id, "Browser.setWindowBounds", params, session), session)
		}
	}
}

func TestBrowserWindowReadRefusedOffPage(t *testing.T) {
	w := bwNew(t)
	w.browserSession(1)
	routes := []string{"", bwBrowserSession}
	for _, c := range bwChildren {
		routes = append(routes, c.session)
	}
	calls := []struct{ method, params string }{
		{"Browser.getWindowForTarget", ""},
		{"Browser.getWindowForTarget", `{}`},
		{"Browser.getWindowForTarget", `{"targetId":"` + bwPage + `"}`},
		{"Browser.getWindowForTarget", `{"targetId":"` + bwOtherTarget + `"}`},
		{"Browser.getWindowForTarget", `{"targetId":"` + bwBrowserTarget + `"}`},
		{"Browser.getWindowBounds", `{"windowId":7}`},
		{"Browser.getWindowBounds", `{"windowId":1}`},
	}
	for i, session := range routes {
		for j, call := range calls {
			id := 300 + 10*i + j
			w.mustRefuse(id, bwCommand(id, call.method, call.params, session), session)
		}
	}
	for j, call := range calls {
		id := 390 + j
		w.reset()
		w.cmd(bwCommand(id, call.method, call.params, "S-BW-UNKNOWN"))
		if want := `{"error":{"code":-32001,"message":"Session with given id not found."},"id":` + itoa(int64(id)) + `,"sessionId":"S-BW-UNKNOWN"}`; len(w.chrome) != 0 || len(w.client) != 1 || w.client[0] != want {
			t.Fatalf("%s on an unknown session: chrome=%q client=%q", call.method, w.chrome, w.client)
		}
	}
}

func TestBrowserWindowPageReadOtherWindowRefused(t *testing.T) {
	w := bwNew(t)
	for i, call := range []struct{ method, params string }{
		{"Browser.getWindowForTarget", `{"targetId":"` + bwOtherTarget + `"}`},
		{"Browser.getWindowForTarget", `{"targetId":"` + bwBrowserTarget + `"}`},
		{"Browser.getWindowForTarget", `{"targetId":7}`},
		{"Browser.getWindowForTarget", `{"targetId":"` + bwPage + `","extra":1}`},
		{"Browser.getWindowBounds", ""},
		{"Browser.getWindowBounds", `{}`},
		{"Browser.getWindowBounds", `{"windowId":"7"}`},
		{"Browser.getWindowBounds", `{"windowId":7.5}`},
		{"Browser.getWindowBounds", `{"windowId":7,"extra":1}`},
	} {
		id := 400 + i
		w.mustRefuse(id, bwCommand(id, call.method, call.params, bwPageSession), bwPageSession)
	}
}

func TestBrowserWindowPageResizeShapeRefused(t *testing.T) {
	w := bwNew(t)
	for i, params := range []string{
		``,
		`{}`,
		`{"bounds":{"width":800,"height":600}}`,
		`{"windowId":"7","bounds":{"width":800,"height":600}}`,
		`{"windowId":7}`,
		`{"windowId":7,"bounds":{"width":800}}`,
		`{"windowId":7,"bounds":{"height":600}}`,
		`{"windowId":7,"bounds":{"windowState":"maximized"}}`,
		`{"windowId":7,"bounds":{"windowState":"normal","width":800,"height":600}}`,
		`{"windowId":7,"bounds":{"left":0,"top":0}}`,
		`{"windowId":7,"bounds":{"width":800,"height":600,"left":0}}`,
		`{"windowId":7,"bounds":{"width":800,"height":600,"top":0}}`,
		`{"windowId":7,"bounds":{"width":0,"height":600}}`,
		`{"windowId":7,"bounds":{"width":-800,"height":600}}`,
		`{"windowId":7,"bounds":{"width":800.5,"height":600}}`,
		`{"windowId":7,"bounds":{"width":800.0,"height":600}}`,
		`{"windowId":7,"bounds":{"width":8e2,"height":600}}`,
		`{"windowId":7,"bounds":{"width":"800","height":600}}`,
		`{"windowId":7,"bounds":{"width":10000001,"height":600}}`,
		`{"windowId":7,"bounds":{"width":800,"height":600},"extra":1}`,
		`{"windowId":7,"bounds":[800,600]}`,
	} {
		id := 450 + i
		w.mustRefuse(id, bwCommand(id, "Browser.setWindowBounds", params, bwPageSession), bwPageSession)
	}
	w.reset()
	w.cmd(bwCommand(499, "Browser.setWindowBounds", bwResizeForms[0], "S-BW-UNKNOWN"))
	if len(w.chrome) != 0 || len(w.client) != 1 || !strings.Contains(w.client[0], "-32001") {
		t.Fatalf("resize on an unknown session: chrome=%q client=%q", w.chrome, w.client)
	}
}

type bwRead struct {
	c      *command
	l      windowLookup
	call   *relayCall
	lookup string
}

func (w *bwWire) startRead(raw string) bwRead {
	w.t.Helper()
	w.reset()
	v := w.cmd(raw)
	if v.window == nil || len(w.chrome) != 0 || len(w.client) != 0 {
		w.t.Fatalf("%s was not taken for a mediated read: window=%v chrome=%q client=%q", raw, v.window != nil, w.chrome, w.client)
	}
	msg, call, l := w.g.beginWindowRead(v.window)
	if call == nil || l.target != bwPage {
		w.t.Fatalf("no fresh lookup for %s (target %q)", raw, l.target)
	}
	var m struct {
		ID        int64          `json:"id"`
		Method    string         `json:"method"`
		SessionID string         `json:"sessionId"`
		Params    map[string]any `json:"params"`
	}
	if err := json.Unmarshal(msg, &m); err != nil || m.ID < relayIDBase || m.Method != "Browser.getWindowForTarget" || m.SessionID != bwRelay || len(m.Params) != 1 || m.Params["targetId"] != bwPage {
		w.t.Fatalf("the fresh lookup is %s", msg)
	}
	return bwRead{c: v.window, l: l, call: call, lookup: itoa(m.ID)}
}

func (w *bwWire) answer(r bwRead, body string) message {
	w.t.Helper()
	w.reset()
	w.in(`{"id":` + r.lookup + `,` + body + `,"sessionId":"` + bwRelay + `"}`)
	if len(w.client) != 0 {
		w.t.Fatalf("the lookup answer reached the client: %q", w.client)
	}
	select {
	case m := <-r.call.ch:
		return m
	default:
		w.t.Fatal("the lookup answer did not reach the guard's call")
	}
	return message{}
}

func (w *bwWire) finishRead(r bwRead, m message) string {
	w.t.Helper()
	w.g.cancel(r.call)
	v := w.g.afterWindowRead(r.c, r.l, m, m.Error == nil)
	if v.forward != nil || len(v.send) != 0 || v.reply == nil {
		w.t.Fatalf("the mediated read did not answer locally: %+v", v)
	}
	return string(v.reply)
}

const bwSnapshot = `"result":{"windowId":7,"bounds":{"left":10,"top":20,"width":1280,"height":720,"windowState":"normal"},"extra":"x"}`

func TestBrowserWindowPageReadsOwnWindow(t *testing.T) {
	for i, params := range []string{"", `{}`, `{"targetId":"` + bwPage + `"}`} {
		w := bwNew(t)
		id := 500 + i
		r := w.startRead(bwCommand(id, "Browser.getWindowForTarget", params, bwPageSession))
		got := w.finishRead(r, w.answer(r, bwSnapshot))
		want := `{"id":` + itoa(int64(id)) + `,"result":{"bounds":{"height":720,"left":10,"top":20,"width":1280,"windowState":"normal"},"windowId":7},"sessionId":"` + bwPageSession + `"}`
		if got != want {
			t.Fatalf("own window read answered %s, want %s", got, want)
		}
	}
	w := bwNew(t)
	r := w.startRead(bwCommand(510, "Browser.getWindowBounds", `{"windowId":7}`, bwPageSession))
	got := w.finishRead(r, w.answer(r, bwSnapshot))
	if want := `{"id":510,"result":{"bounds":{"height":720,"left":10,"top":20,"width":1280,"windowState":"normal"}},"sessionId":"` + bwPageSession + `"}`; got != want {
		t.Fatalf("own window bounds answered %s, want %s", got, want)
	}
}

func TestBrowserWindowPageReadRechecked(t *testing.T) {
	refused := func(id int) string { return bwRefusal(id, bwPageSession, bwSurface(t)) }
	t.Run("another window id", func(t *testing.T) {
		w := bwNew(t)
		r := w.startRead(bwCommand(600, "Browser.getWindowBounds", `{"windowId":8}`, bwPageSession))
		if got := w.finishRead(r, w.answer(r, bwSnapshot)); got != refused(600) {
			t.Fatalf("answered %s", got)
		}
	})
	t.Run("target gone", func(t *testing.T) {
		w := bwNew(t)
		r := w.startRead(bwCommand(601, "Browser.getWindowForTarget", "", bwPageSession))
		m := w.answer(r, bwSnapshot)
		w.g.mu.Lock()
		w.g.targets[bwPage].gone = true
		w.g.mu.Unlock()
		if got := w.finishRead(r, m); got != refused(601) {
			t.Fatalf("answered %s", got)
		}
	})
	t.Run("session moved", func(t *testing.T) {
		w := bwNew(t)
		r := w.startRead(bwCommand(602, "Browser.getWindowForTarget", "", bwPageSession))
		m := w.answer(r, bwSnapshot)
		w.g.mu.Lock()
		w.g.sessions[bwPageSession].target = bwOtherTarget
		w.g.mu.Unlock()
		if got := w.finishRead(r, m); got != refused(602) {
			t.Fatalf("answered %s", got)
		}
	})
	t.Run("session gone", func(t *testing.T) {
		w := bwNew(t)
		r := w.startRead(bwCommand(603, "Browser.getWindowForTarget", "", bwPageSession))
		m := w.answer(r, bwSnapshot)
		w.g.mu.Lock()
		delete(w.g.sessions, bwPageSession)
		w.g.mu.Unlock()
		if got := w.finishRead(r, m); got != refused(603) {
			t.Fatalf("answered %s", got)
		}
	})
	t.Run("browser error", func(t *testing.T) {
		w := bwNew(t)
		r := w.startRead(bwCommand(604, "Browser.getWindowForTarget", "", bwPageSession))
		if got := w.finishRead(r, w.answer(r, `"error":{"code":-32000,"message":"No window"}`)); got != refused(604) {
			t.Fatalf("answered %s", got)
		}
	})
	t.Run("no answer", func(t *testing.T) {
		w := bwNew(t)
		r := w.startRead(bwCommand(605, "Browser.getWindowForTarget", "", bwPageSession))
		w.g.cancel(r.call)
		v := w.g.afterWindowRead(r.c, r.l, message{}, false)
		if string(v.reply) != refused(605) || v.forward != nil {
			t.Fatalf("answered %s", v.reply)
		}
	})
	for i, body := range []string{
		`"result":{"windowId":7}`,
		`"result":{"bounds":{"width":1}}`,
		`"result":{"windowId":"7","bounds":{"width":1}}`,
		`"result":{"windowId":7,"bounds":[1]}`,
		`"result":[]`,
	} {
		t.Run("malformed "+itoa(int64(i)), func(t *testing.T) {
			w := bwNew(t)
			id := 610 + i
			r := w.startRead(bwCommand(id, "Browser.getWindowForTarget", "", bwPageSession))
			if got := w.finishRead(r, w.answer(r, body)); got != refused(id) {
				t.Fatalf("answered %s", got)
			}
		})
	}
}

func TestBrowserWindowResizeAfterOwnReadRefused(t *testing.T) {
	w := bwNew(t)
	r := w.startRead(bwCommand(700, "Browser.getWindowForTarget", "", bwPageSession))
	w.finishRead(r, w.answer(r, bwSnapshot))
	w.mustRefuse(701, bwCommand(701, "Browser.setWindowBounds", `{"windowId":7,"bounds":{"left":0,"top":0,"width":1280,"height":720}}`, bwPageSession), bwPageSession)
	w.mustRefuse(702, bwCommand(702, "Browser.setContentsSize", `{"windowId":7,"width":1280,"height":720}`, bwPageSession), bwPageSession)
}

func (w *bwWire) resizeVerdict(r bwRead, m message) pageVerdict {
	w.t.Helper()
	w.g.cancel(r.call)
	return w.g.afterWindowRead(r.c, r.l, m, m.Error == nil)
}

func TestBrowserWindowPageResizesOwnWindow(t *testing.T) {
	w := bwNew(t)
	r := w.startRead(bwCommand(720, "Browser.setWindowBounds", `{"windowId":7,"bounds":{"width":1280,"height":720}}`, bwPageSession))
	v := w.resizeVerdict(r, w.answer(r, bwSnapshot))
	want := `{"id":720,"method":"Browser.setWindowBounds","params":{"bounds":{"height":720,"width":1280},"windowId":7},"sessionId":"` + bwPageSession + `"}`
	if v.reply != nil || len(v.send) != 0 || string(v.forward) != want {
		t.Fatalf("the resize was not forwarded as validated: forward=%s reply=%s send=%q", v.forward, v.reply, v.send)
	}
	w.reset()
	w.in(`{"id":720,"result":{},"sessionId":"` + bwPageSession + `"}`)
	if len(w.client) != 1 || w.client[0] != `{"id":720,"result":{},"sessionId":"`+bwPageSession+`"}` {
		t.Fatalf("the resize answer reached the client as %q", w.client)
	}
	r = w.startRead(bwCommand(721, "Browser.setWindowBounds", `{"windowId":7,"bounds":{"width":1304,"height":808}}`, bwPageSession))
	v = w.resizeVerdict(r, w.answer(r, bwSnapshot))
	if v.forward == nil {
		t.Fatalf("the second resize was not forwarded: %s", v.reply)
	}
	w.reset()
	w.in(`{"id":721,"error":{"code":-32000,"message":"Browser window not found"},"sessionId":"` + bwPageSession + `"}`)
	if len(w.client) != 1 || !strings.Contains(w.client[0], "Browser window not found") || !strings.Contains(w.client[0], `"id":721`) {
		t.Fatalf("the backend error reached the client as %q", w.client)
	}
}

func TestBrowserWindowPageResizeRechecked(t *testing.T) {
	resize := `{"windowId":7,"bounds":{"width":1280,"height":720}}`
	for i, tc := range []struct {
		name   string
		params string
		body   string
		change func(g *guard)
	}{
		{"another window id", `{"windowId":8,"bounds":{"width":1280,"height":720}}`, bwSnapshot, nil},
		{"window moved", resize, `"result":{"windowId":9,"bounds":{"width":1280,"height":720}}`, nil},
		{"lookup failed", resize, `"error":{"code":-32000,"message":"No window"}`, nil},
		{"malformed lookup", resize, `"result":{"windowId":7}`, nil},
		{"target gone", resize, bwSnapshot, func(g *guard) { g.targets[bwPage].gone = true }},
		{"target protected", resize, bwSnapshot, func(g *guard) { g.targets[bwPage].protected = true }},
		{"session detached", resize, bwSnapshot, func(g *guard) { delete(g.sessions, bwPageSession) }},
		{"session moved", resize, bwSnapshot, func(g *guard) { g.sessions[bwPageSession].target = bwOtherTarget }},
		{"session reattached", resize, bwSnapshot, func(g *guard) {
			g.sessions[bwPageSession] = &session{id: bwPageSession, target: bwPage, typ: "page"}
		}},
		{"session refused", resize, bwSnapshot, func(g *guard) { g.sessions[bwPageSession].refused = true }},
		{"guard not ready", resize, bwSnapshot, func(g *guard) { g.navTargets[bwPage].done = false }},
		{"guard failed", resize, bwSnapshot, func(g *guard) { g.navTargets[bwPage].failed = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := bwNew(t)
			id := 730 + i
			r := w.startRead(bwCommand(id, "Browser.setWindowBounds", tc.params, bwPageSession))
			m := w.answer(r, tc.body)
			if tc.change != nil {
				w.g.mu.Lock()
				tc.change(w.g)
				w.g.mu.Unlock()
			}
			v := w.resizeVerdict(r, m)
			if v.forward != nil || len(v.send) != 0 || v.reply == nil || !strings.Contains(string(v.reply), `"error"`) {
				t.Fatalf("resize after %s: forward=%s send=%q reply=%s", tc.name, v.forward, v.send, v.reply)
			}
		})
	}
}

func TestBrowserWindowPageResizeNotReady(t *testing.T) {
	w := bwNew(t)
	w.g.mu.Lock()
	w.g.targets[bwPage].protected = true
	w.g.mu.Unlock()
	w.reset()
	w.cmd(bwCommand(760, "Browser.setWindowBounds", `{"windowId":7,"bounds":{"width":1280,"height":720}}`, bwPageSession))
	if len(w.chrome) != 0 || len(w.client) != 1 || !strings.Contains(w.client[0], `"error"`) {
		t.Fatalf("resize on a protected page: chrome=%q client=%q", w.chrome, w.client)
	}
}

func TestBrowserWindowNoRawAdmit(t *testing.T) {
	w := bwNew(t)
	for i, method := range []string{"Browser.close", "Browser.setWindowBounds", "Browser.setContentsSize", "Browser.getWindowForTarget", "Browser.getWindowBounds"} {
		id := 800 + i
		c, _, ok := parseCommand([]byte(bwCommand(id, method, `{"windowId":7}`, bwPageSession)))
		if !ok {
			t.Fatal("parse")
		}
		w.g.mu.Lock()
		v := w.g.admitLocked(c)
		w.g.mu.Unlock()
		if v.forward != nil || len(v.send) != 0 || string(v.reply) != bwRefusal(id, bwPageSession, bwSurface(t)) {
			t.Fatalf("%s admitted raw: forward=%s reply=%s", method, v.forward, v.reply)
		}
	}
}

func TestBrowserWindowOwnedContextDisposal(t *testing.T) {
	w := bwNew(t)
	w.mustForward(bwCommand(900, "Target.createBrowserContext", `{"disposeOnDetach":true}`, ""))
	w.reset()
	w.in(`{"id":900,"result":{"browserContextId":"OWN-CTX"}}`)
	w.g.mu.Lock()
	owned := w.g.ownContexts["OWN-CTX"]
	w.g.mu.Unlock()
	if !owned {
		t.Fatalf("the created context is not owned; client=%q", w.client)
	}
	w.mustForward(bwCommand(901, "Target.disposeBrowserContext", `{"browserContextId":"OWN-CTX"}`, ""))
	w.reset()
	w.in(`{"id":901,"result":{}}`)
	if len(w.client) != 1 || w.client[0] != `{"id":901,"result":{}}` {
		t.Fatalf("the disposal answer reached the client as %q", w.client)
	}
}

func TestBrowserWindowSingleTabClose(t *testing.T) {
	w := bwNew(t)
	w.mustForward(bwCommand(950, "Target.closeTarget", `{"targetId":"`+bwOtherTarget+`"}`, ""))
	w.reset()
	w.in(`{"id":950,"result":{"success":true}}`)
	if len(w.client) != 1 || !strings.Contains(w.client[0], `"success":true`) {
		t.Fatalf("the close answer reached the client as %q", w.client)
	}
}

type bwUpgrade struct {
	net.Conn
	headers http.Header
}

func (u *bwUpgrade) Header() http.Header { return u.headers }
func (u *bwUpgrade) WriteHeader(status int) {
	_, _ = fmt.Fprintf(u.Conn, "HTTP/1.1 %d %s\r\n", status, http.StatusText(status))
	_ = u.headers.Write(u.Conn)
	_, _ = io.WriteString(u.Conn, "\r\n")
}
func (u *bwUpgrade) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return u.Conn, bufio.NewReadWriter(bufio.NewReader(u.Conn), bufio.NewWriter(u.Conn)), nil
}

type bwTransport struct{ peer chan *websocket.Conn }

func (tr bwTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	client, peer := net.Pipe()
	go func() {
		parsed, err := http.ReadRequest(bufio.NewReader(peer))
		if err != nil {
			_ = peer.Close()
			return
		}
		socket, err := websocket.Accept(&bwUpgrade{Conn: peer, headers: http.Header{}}, parsed, nil)
		if err != nil {
			_ = peer.Close()
			return
		}
		tr.peer <- socket
	}()
	if err := req.Write(client); err != nil {
		_ = client.Close()
		return nil, err
	}
	reply, err := http.ReadResponse(bufio.NewReader(client), req)
	if err != nil {
		_ = client.Close()
		return nil, err
	}
	reply.Body = client
	return reply, nil
}

func TestBrowserWindowClientDisconnect(t *testing.T) {
	transport := bwTransport{peer: make(chan *websocket.Conn, 1)}
	socket, _, err := websocket.Dial(t.Context(), "ws://memory.test/browser", &websocket.DialOptions{HTTPClient: &http.Client{Transport: transport}})
	if err != nil {
		t.Fatal(err)
	}
	peer := <-transport.peer
	t.Cleanup(func() { _ = peer.CloseNow() })
	rl := &relay{conn: socket, g: bwNew(t).g}
	done := make(chan struct{})
	go func() { rl.pageClosed(io.EOF); close(done) }()
	_, data, err := peer.Read(t.Context())
	if err == nil {
		t.Fatalf("the browser got %s when the client disconnected", data)
	}
	var closed websocket.CloseError
	if !errors.As(err, &closed) || closed.Code != websocket.StatusNormalClosure {
		t.Fatalf("the browser socket ended with %v, want a normal close", err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the client's disconnect did not finish")
	}
	if !rl.pageEnded.Load() {
		t.Fatal("the disconnect was not recorded as the client's end")
	}
}
