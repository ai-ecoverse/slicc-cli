package cdp

import (
	"encoding/json"
	"testing"

	sliccbrowsers "github.com/ai-ecoverse/slicc-browsers"
	"github.com/ai-ecoverse/slicc-cli/internal/protect"
)

const (
	btPage           = "BT-PAGE"
	btPageSession    = "S-BT-PAGE"
	btGuardSession   = "S-BT-GUARD"
	btBrowserSession = "S-BT-BROWSER"
	btPageURL        = "https://page.ordinary.test/app"
	btFetchRefused   = "slicc: refused: Fetch.enable on the browser intercepts seven's requests too"
)

var btChildren = []struct{ name, target, session, typ, url string }{
	{"iframe", "BT-IFRAME", "S-BT-IFRAME", "iframe", "https://frame.other.test/inner"},
	{"service_worker", "BT-SW", "S-BT-SW", "service_worker", "https://page.ordinary.test/sw.js"},
	{"worker", "BT-WORKER", "S-BT-WORKER", "worker", "https://page.ordinary.test/w.js"},
}

type btWire struct {
	t      *testing.T
	g      *guard
	chrome []string
	client []string
}

func btNew(t *testing.T) *btWire {
	t.Helper()
	o, err := protect.New([]string{"https://seven.sliccy.ai", "https://vault.sliccy.ai"})
	if err != nil {
		t.Fatal(err)
	}
	w := &btWire{t: t}
	w.g = newGuard(o, nil)
	w.g.relaySession = "RELAY"
	w.g.flushAsync = func(send, page [][]byte) {}
	infos := []targetInfo{{TargetID: btPage, Type: "page", URL: btPageURL, BrowserContextID: "CTX"}}
	for _, c := range btChildren {
		info := targetInfo{TargetID: c.target, Type: c.typ, URL: c.url, BrowserContextID: "CTX"}
		if c.typ == "iframe" {
			info.ParentFrameID = btPage
		}
		infos = append(infos, info)
	}
	w.g.observeAll(infos)
	w.g.mu.Lock()
	w.g.sessions[btPageSession] = &session{id: btPageSession, target: btPage, typ: "page"}
	nt := &navTarget{target: btPage, session: btGuardSession, ready: make(chan struct{}), done: true}
	w.g.navTargets[btPage] = nt
	w.g.navSessions[btGuardSession] = nt
	for _, c := range btChildren {
		w.g.sessions[c.session] = &session{id: c.session, target: c.target, parent: btPageSession, typ: c.typ}
		nt := &navTarget{target: c.target, session: btGuardSession + "-" + c.name, ready: make(chan struct{}), done: true, worker: c.typ != "iframe"}
		w.g.navTargets[c.target] = nt
		w.g.navSessions[nt.session] = nt
	}
	w.g.mu.Unlock()
	return w
}

func (w *btWire) reset() {
	w.chrome, w.client = nil, nil
}

func (w *btWire) cmd(raw string) pageVerdict {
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
	return v
}

func (w *btWire) in(raw string) {
	w.t.Helper()
	v := w.g.fromBrowser([]byte(raw))
	for _, m := range v.send {
		w.chrome = append(w.chrome, string(m))
	}
	if v.forward != nil {
		w.client = append(w.client, string(v.forward))
	}
	w.client = append(w.client, btStrings(v.page)...)
}

func btStrings(in [][]byte) []string {
	var out []string
	for _, m := range in {
		out = append(out, string(m))
	}
	return out
}

func btSession(session string) string {
	if session == "" {
		return ""
	}
	return `,"sessionId":"` + session + `"`
}

func btCommand(id int, method, session string) string {
	b, _ := json.Marshal(id)
	return `{"id":` + string(b) + `,"method":"` + method + `"` + btSession(session) + `}`
}

func btRefusal(id int, session, message string) string {
	b, _ := json.Marshal(map[string]any{"code": -32000, "message": message})
	n, _ := json.Marshal(id)
	return `{"error":` + string(b) + `,"id":` + string(n) + btSession(session) + `}`
}

func btSurface(t *testing.T) string {
	t.Helper()
	s := sliccbrowsers.Default().Refusals["surface.protected"]
	if s == "" {
		t.Fatal("the pinned catalog has no surface.protected refusal")
	}
	return s
}

func (w *btWire) mustForward(raw string) {
	w.t.Helper()
	w.reset()
	w.cmd(raw)
	if len(w.client) != 0 || len(w.chrome) != 1 || w.chrome[0] != raw {
		w.t.Fatalf("%s was not forwarded as sent: chrome=%q client=%q", raw, w.chrome, w.client)
	}
}

func (w *btWire) mustRefuse(id int, method, session, message string) {
	w.t.Helper()
	w.reset()
	w.cmd(btCommand(id, method, session))
	if len(w.chrome) != 0 {
		w.t.Fatalf("%s on %q reached the browser: %q", method, session, w.chrome)
	}
	if want := btRefusal(id, session, message); len(w.client) != 1 || w.client[0] != want {
		w.t.Fatalf("%s on %q answered %q, want %s", method, session, w.client, want)
	}
}

func (w *btWire) browserSession(id int) {
	w.t.Helper()
	w.mustForward(btCommand(id, "Target.attachToBrowserTarget", ""))
	w.in(`{"id":` + itoa(int64(id)) + `,"result":{"sessionId":"` + btBrowserSession + `"}}`)
	w.g.mu.Lock()
	known := w.g.browserSessions[btBrowserSession]
	w.g.mu.Unlock()
	if !known {
		w.t.Fatal("the session from the root's Target.attachToBrowserTarget is not tracked as a browser session")
	}
}

func TestBrowserTargetRootAndBrowserSessionForwarded(t *testing.T) {
	w := btNew(t)
	w.browserSession(1)
	w.mustForward(btCommand(2, "Target.attachToBrowserTarget", btBrowserSession))
	w.mustRefuse(3, "Fetch.enable", btBrowserSession, btFetchRefused)
	w.mustRefuse(4, "Fetch.enable", "", btFetchRefused)
}

func TestBrowserTargetPageSessionRefused(t *testing.T) {
	w := btNew(t)
	w.mustForward(btCommand(1, "Page.enable", btPageSession))
	w.mustRefuse(2, "Target.attachToBrowserTarget", btPageSession, btSurface(t))
	w.g.mu.Lock()
	defer w.g.mu.Unlock()
	if len(w.g.browserSessions) != 0 {
		t.Fatalf("a page session's refused call left browser sessions: %v", w.g.browserSessions)
	}
}

func TestBrowserTargetChildSessionsRefused(t *testing.T) {
	for i, c := range btChildren {
		t.Run(c.name, func(t *testing.T) {
			w := btNew(t)
			w.mustForward(btCommand(10+i, "Runtime.enable", c.session))
			w.mustRefuse(20+i, "Target.attachToBrowserTarget", c.session, btSurface(t))
		})
	}
}

func TestBrowserTargetUnderBrowserSessionRefused(t *testing.T) {
	w := btNew(t)
	w.browserSession(1)
	w.g.mu.Lock()
	w.g.sessions[btPageSession].parent = btBrowserSession
	w.g.mu.Unlock()
	w.mustRefuse(2, "Target.attachToBrowserTarget", btPageSession, btSurface(t))
}

func TestBrowserTargetExposeRefusedEverywhere(t *testing.T) {
	w := btNew(t)
	w.browserSession(1)
	for i, session := range []string{"", btBrowserSession, btPageSession} {
		w.mustRefuse(30+i, "Target.exposeDevToolsProtocol", session, btSurface(t))
	}
}
