package cdp

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	sliccbrowsers "github.com/ai-ecoverse/slicc-browsers"
	"github.com/ai-ecoverse/slicc-cli/internal/link"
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
	bwRelaySession   = "RELAY"
	bwSeven          = "https://seven.sliccy.ai/"
	bwSnapshot       = `{"windowId":7,"bounds":{"left":10,"top":20,"width":1280,"height":720,"windowState":"normal"}}`
	bwBounds         = `{"height":720,"left":10,"top":20,"width":1280,"windowState":"normal"}`
)

var bwChildren = []struct{ name, target, session, typ, url string }{
	{"iframe", "BW-IFRAME", "S-BW-IFRAME", "iframe", "https://frame.other.test/inner"},
	{"service_worker", "BW-SW", "S-BW-SW", "service_worker", "https://page.ordinary.test/sw.js"},
	{"worker", "BW-WORKER", "S-BW-WORKER", "worker", "https://page.ordinary.test/w.js"},
}

func bwSurface(t *testing.T) string {
	t.Helper()
	s := sliccbrowsers.Default().Refusals["surface.protected"]
	if s == "" {
		t.Fatal("the pinned catalog has no surface.protected refusal")
	}
	return s
}

func bwGuard(t *testing.T) *guard {
	t.Helper()
	o, err := protect.New([]string{"https://seven.sliccy.ai", "https://vault.sliccy.ai"})
	if err != nil {
		t.Fatal(err)
	}
	g := newGuard(o, nil)
	g.relaySession = bwRelaySession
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
	g.observeAll(infos)
	g.mu.Lock()
	defer g.mu.Unlock()
	g.sessions[bwPageSession] = &session{id: bwPageSession, target: bwPage, typ: "page"}
	g.sessions[bwBrowserSession] = &session{id: bwBrowserSession, target: bwBrowserTarget, typ: "browser"}
	g.browserSessions[bwBrowserSession] = true
	for _, target := range []string{bwPage, bwOtherTarget} {
		nt := &navTarget{target: target, session: bwGuardSession + "-" + target, ready: make(chan struct{}), done: true}
		g.navTargets[target] = nt
		g.navSessions[nt.session] = nt
	}
	for _, c := range bwChildren {
		g.sessions[c.session] = &session{id: c.session, target: c.target, parent: bwPageSession, typ: c.typ}
		nt := &navTarget{target: c.target, session: bwGuardSession + "-" + c.name, ready: make(chan struct{}), done: true, worker: c.typ != "iframe"}
		g.navTargets[c.target] = nt
		g.navSessions[nt.session] = nt
	}
	return g
}

type bwStream struct {
	intercept func() error
	pr        *io.PipeReader
	pw        *io.PipeWriter
	mu        sync.Mutex
	buf       []byte
	frames    chan string
	done      chan struct{}
	once      sync.Once
}

func (s *bwStream) Read(p []byte) (int, error) { return s.pr.Read(p) }
func (s *bwStream) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if hook := s.intercept; hook != nil {
		s.intercept = nil
		if err := hook(); err != nil {
			return 0, err
		}
	}
	s.buf = append(s.buf, p...)
	for len(s.buf) >= 4 {
		n := int(binary.BigEndian.Uint32(s.buf))
		if len(s.buf) < 4+n {
			break
		}
		s.frames <- string(s.buf[4 : 4+n])
		s.buf = s.buf[4+n:]
	}
	return len(p), nil
}
func (s *bwStream) OpenPayload() json.RawMessage { return nil }
func (s *bwStream) Done() <-chan struct{}        { return s.done }
func (s *bwStream) Accept(any) error             { return nil }
func (s *bwStream) Reset(string) error {
	s.once.Do(func() { close(s.done); _ = s.pw.Close() })
	return nil
}
func (s *bwStream) CloseWrite() error                                 { return nil }
func (s *bwStream) WaitWritable(context.Context, int) error           { return nil }
func (s *bwStream) TryWrite(p []byte) (bool, error)                   { _, err := s.Write(p); return true, err }
func (s *bwStream) ReserveAllocation(n int, _ bool) *link.Reservation { return link.ReserveLocal(n) }

type bwHarness struct {
	t       *testing.T
	g       *guard
	rl      *relay
	s       *bwStream
	bconn   *websocket.Conn
	browser chan string
	closed  chan error
	pending []string
}

func bwStart(t *testing.T, g *guard) *bwHarness {
	t.Helper()
	peers := make(chan *websocket.Conn, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		c.SetReadLimit(MaxMessage)
		peers <- c
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)
	conn, _, err := websocket.Dial(t.Context(), strings.Replace(srv.URL, "http:", "ws:", 1), nil)
	if err != nil {
		t.Fatal(err)
	}
	conn.SetReadLimit(MaxMessage)
	bconn := <-peers
	pr, pw := io.Pipe()
	s := &bwStream{pr: pr, pw: pw, frames: make(chan string, 4096), done: make(chan struct{})}
	h := &bwHarness{t: t, g: g, s: s, bconn: bconn, browser: make(chan string, 4096), closed: make(chan error, 1)}
	h.rl = &relay{g: g, s: s, conn: conn, logf: func(string, ...any) {}, parked: map[parkKey][]parkedMessage{}, reader: &messageReader{reserve: func(n int) *link.Reservation { return link.ReserveLocal(n) }}}
	g.tryReserveBytes = func(n int) *link.Reservation { return link.ReserveLocal(n) }
	g.reserveBytes = func(n int) (*link.Reservation, bool) { r := link.ReserveLocal(n); return r, r != nil }
	g.reserveHold = func(data []byte) (*link.Reservation, bool) { r := link.ReserveLocal(cap(data)); return r, r != nil }
	g.reserveCompletion = g.reserveHold
	g.scheduleInitial = func(*navTarget) {}
	g.flushAsync = func(send, page [][]byte) {
		for _, m := range send {
			_ = conn.Write(context.Background(), websocket.MessageText, m)
		}
		for _, m := range page {
			_ = h.rl.writePage(m)
		}
	}
	go func() {
		for {
			_, data, err := bconn.Read(context.Background())
			if err != nil {
				h.closed <- err
				return
			}
			h.browser <- string(data)
		}
	}()
	pageDone, browserDone := make(chan struct{}), make(chan struct{})
	go func() { h.rl.toPage(); close(pageDone) }()
	go func() { h.rl.toBrowser(); close(browserDone) }()
	t.Cleanup(func() {
		_ = s.Reset("done")
		_ = conn.CloseNow()
		_ = bconn.CloseNow()
		<-pageDone
		<-browserDone
	})
	return h
}

func (h *bwHarness) send(raw string) {
	h.t.Helper()
	frame := make([]byte, 4+len(raw))
	binary.BigEndian.PutUint32(frame, uint32(len(raw)))
	copy(frame[4:], raw)
	if _, err := h.s.pw.Write(frame); err != nil {
		h.t.Fatal(err)
	}
}

func (h *bwHarness) emit(raw string) {
	h.t.Helper()
	if err := h.bconn.Write(context.Background(), websocket.MessageText, []byte(raw)); err != nil {
		h.t.Fatal(err)
	}
}

func (h *bwHarness) publish(session, target, typ string) {
	h.t.Helper()
	if err := h.rl.writePage(h.announcement(session, target, typ)); err != nil {
		h.t.Fatal(err)
	}
	h.clientWhere(func(m bwMessage) bool { return m.Method == "Target.attachedToTarget" })
}

func (h *bwHarness) announcement(sid, target, typ string) []byte {
	h.t.Helper()
	h.g.mu.Lock()
	defer h.g.mu.Unlock()
	v := h.g.deliverHeldLocked(&heldSession{id: sid, target: target, typ: typ, params: map[string]any{"sessionId": sid}})
	for _, data := range v.page {
		if bwParse(string(data)).Method == "Target.attachedToTarget" {
			return data
		}
	}
	h.t.Fatalf("no announcement for %s", sid)
	return nil
}

type bwMessage struct {
	ID        *int64          `json:"id"`
	Method    string          `json:"method"`
	SessionID string          `json:"sessionId"`
	Params    map[string]any  `json:"params"`
	Result    json.RawMessage `json:"result"`
	Error     *struct {
		Message string `json:"message"`
	} `json:"error"`
	raw string
}

func bwParse(raw string) bwMessage {
	var m bwMessage
	d := json.NewDecoder(strings.NewReader(raw))
	d.UseNumber()
	_ = d.Decode(&m)
	m.raw = raw
	return m
}

func (h *bwHarness) clientWhere(match func(bwMessage) bool) bwMessage {
	h.t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case raw := <-h.s.frames:
			if m := bwParse(raw); match(m) {
				return m
			}
		case <-deadline:
			h.t.Fatal("the client got no matching message")
		}
	}
}

func (h *bwHarness) clientReply(id int64, session string) bwMessage {
	h.t.Helper()
	return h.clientWhere(func(m bwMessage) bool { return m.ID != nil && *m.ID == id && m.SessionID == session })
}

func (h *bwHarness) browserWhere(match func(bwMessage) bool) bwMessage {
	h.t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case raw := <-h.browser:
			m := bwParse(raw)
			if match(m) {
				return m
			}
			h.pending = append(h.pending, raw)
		case <-deadline:
			h.t.Fatalf("the browser got no matching message; got %q", h.pending)
		}
	}
}

func (h *bwHarness) lookup() bwMessage {
	h.t.Helper()
	m := h.browserWhere(func(m bwMessage) bool { return m.Method != "" })
	if m.ID == nil || *m.ID < relayIDBase || m.Method != "Browser.getWindowForTarget" || m.SessionID != bwRelaySession || len(m.Params) != 1 || m.Params["targetId"] != bwPage {
		h.t.Fatalf("the browser got %s, want a fresh lookup of %s's window", m.raw, bwPage)
	}
	return m
}

var bwBarrierID int64 = 900000

func (h *bwHarness) barrier() []string {
	h.t.Helper()
	bwBarrierID++
	id := bwBarrierID
	h.send(`{"id":` + itoa(id) + `,"method":"Browser.getVersion"}`)
	h.browserWhere(func(m bwMessage) bool { return m.ID != nil && *m.ID == id && m.Method == "Browser.getVersion" })
	got := h.pending
	h.pending = nil
	return got
}

func bwWindowCall(raw string) bool {
	m := bwParse(raw)
	return strings.HasPrefix(m.Method, "Browser.") && (strings.Contains(m.Method, "Window") || m.Method == "Browser.close" || m.Method == "Browser.setContentsSize")
}

func (h *bwHarness) mustRefuse(id int64, method, params, session string) {
	h.t.Helper()
	raw := `{"id":` + itoa(id) + `,"method":"` + method + `"`
	if params != "" {
		raw += `,"params":` + params
	}
	if session != "" {
		raw += `,"sessionId":"` + session + `"`
	}
	h.send(raw + `}`)
	got := h.replyUnlessForwarded(id, session, raw)
	if got.Error == nil || got.Error.Message != bwSurface(h.t) || got.Result != nil {
		h.t.Fatalf("%s answered %s, want the surface refusal", raw, got.raw)
	}
	for _, m := range h.barrier() {
		if bwWindowCall(m) {
			h.t.Fatalf("%s reached the browser as %s", raw, m)
		}
	}
}

func (h *bwHarness) answer(m bwMessage, result string) {
	h.t.Helper()
	if strings.HasPrefix(result, `"error"`) {
		h.emit(`{"id":` + itoa(*m.ID) + `,"sessionId":"` + bwRelaySession + `",` + result + `}`)
		return
	}
	h.emit(`{"id":` + itoa(*m.ID) + `,"sessionId":"` + bwRelaySession + `","result":` + result + `}`)
}

func bwCall(id int64, method, params, session string) string {
	raw := `{"id":` + itoa(id) + `,"method":"` + method + `"`
	if params != "" {
		raw += `,"params":` + params
	}
	return raw + `,"sessionId":"` + session + `"}`
}

func bwReady(t *testing.T) *bwHarness {
	t.Helper()
	h := bwStart(t, bwGuard(t))
	h.publish(bwPageSession, bwPage, "page")
	return h
}

func TestBrowserWindowCloseAndContentsSizeRefused(t *testing.T) {
	h := bwReady(t)
	routes := []string{"", bwBrowserSession, bwPageSession}
	for _, c := range bwChildren {
		routes = append(routes, c.session)
	}
	id := int64(100)
	for _, session := range routes {
		for _, call := range []struct{ method, params string }{
			{"Browser.close", ""},
			{"Browser.close", `{}`},
			{"Browser.setContentsSize", `{"windowId":7,"width":800,"height":600}`},
			{"Browser.setContentsSize", `{"windowId":7}`},
		} {
			id++
			h.mustRefuse(id, call.method, call.params, session)
		}
	}
}

func TestBrowserWindowOffPageRefused(t *testing.T) {
	h := bwReady(t)
	routes := []string{"", bwBrowserSession}
	for _, c := range bwChildren {
		routes = append(routes, c.session)
	}
	id := int64(200)
	for _, session := range routes {
		for _, call := range []struct{ method, params string }{
			{"Browser.getWindowForTarget", ""},
			{"Browser.getWindowForTarget", `{"targetId":"` + bwPage + `"}`},
			{"Browser.getWindowForTarget", `{"targetId":"` + bwOtherTarget + `"}`},
			{"Browser.getWindowForTarget", `{"targetId":"` + bwBrowserTarget + `"}`},
			{"Browser.getWindowBounds", `{"windowId":7}`},
			{"Browser.setWindowBounds", `{"windowId":7,"bounds":{"width":800,"height":600}}`},
			{"Browser.setWindowBounds", `{"windowId":7,"bounds":{"left":0,"top":0}}`},
		} {
			id++
			h.mustRefuse(id, call.method, call.params, session)
		}
	}
}

func TestBrowserWindowPageFormsRefused(t *testing.T) {
	h := bwReady(t)
	id := int64(300)
	for _, call := range []struct{ method, params string }{
		{"Browser.getWindowForTarget", `{"targetId":"` + bwOtherTarget + `"}`},
		{"Browser.getWindowForTarget", `{"targetId":"` + bwBrowserTarget + `"}`},
		{"Browser.getWindowForTarget", `{"targetId":7}`},
		{"Browser.getWindowForTarget", `{"targetId":"` + bwPage + `","extra":1}`},
		{"Browser.getWindowBounds", ""},
		{"Browser.getWindowBounds", `{"windowId":"7"}`},
		{"Browser.getWindowBounds", `{"windowId":7.5}`},
		{"Browser.getWindowBounds", `{"windowId":7,"extra":1}`},
		{"Browser.setWindowBounds", ""},
		{"Browser.setWindowBounds", `{"bounds":{"width":800,"height":600}}`},
		{"Browser.setWindowBounds", `{"windowId":"7","bounds":{"width":800,"height":600}}`},
		{"Browser.setWindowBounds", `{"windowId":7}`},
		{"Browser.setWindowBounds", `{"windowId":7,"bounds":{"width":800}}`},
		{"Browser.setWindowBounds", `{"windowId":7,"bounds":{"height":600}}`},
		{"Browser.setWindowBounds", `{"windowId":7,"bounds":{"windowState":"maximized"}}`},
		{"Browser.setWindowBounds", `{"windowId":7,"bounds":{"windowState":"normal","width":800,"height":600}}`},
		{"Browser.setWindowBounds", `{"windowId":7,"bounds":{"left":0,"top":0}}`},
		{"Browser.setWindowBounds", `{"windowId":7,"bounds":{"width":800,"height":600,"left":0}}`},
		{"Browser.setWindowBounds", `{"windowId":7,"bounds":{"width":800,"height":600,"top":0}}`},
		{"Browser.setWindowBounds", `{"windowId":7,"bounds":{"width":0,"height":600}}`},
		{"Browser.setWindowBounds", `{"windowId":7,"bounds":{"width":-800,"height":600}}`},
		{"Browser.setWindowBounds", `{"windowId":7,"bounds":{"width":800.5,"height":600}}`},
		{"Browser.setWindowBounds", `{"windowId":7,"bounds":{"width":800.0,"height":600}}`},
		{"Browser.setWindowBounds", `{"windowId":7,"bounds":{"width":8e2,"height":600}}`},
		{"Browser.setWindowBounds", `{"windowId":7,"bounds":{"width":"800","height":600}}`},
		{"Browser.setWindowBounds", `{"windowId":7,"bounds":{"width":10000001,"height":600}}`},
		{"Browser.setWindowBounds", `{"windowId":7,"bounds":{"width":800,"height":600},"extra":1}`},
		{"Browser.setWindowBounds", `{"windowId":7,"bounds":[800,600]}`},
	} {
		id++
		h.mustRefuse(id, call.method, call.params, bwPageSession)
	}
}

func TestBrowserWindowUnpublishedRefused(t *testing.T) {
	h := bwStart(t, bwGuard(t))
	h.mustRefuse(400, "Browser.getWindowForTarget", "", bwPageSession)
	h.mustRefuse(401, "Browser.getWindowBounds", `{"windowId":7}`, bwPageSession)
	h.mustRefuse(402, "Browser.setWindowBounds", `{"windowId":7,"bounds":{"width":800,"height":600}}`, bwPageSession)
}

func TestBrowserWindowPageReadsOwnWindow(t *testing.T) {
	h := bwReady(t)
	for i, params := range []string{"", `{}`, `{"targetId":"` + bwPage + `"}`} {
		id := int64(510 + i)
		h.send(bwCall(id, "Browser.getWindowForTarget", params, bwPageSession))
		h.answer(h.lookup(), bwSnapshot)
		got := h.clientReply(id, bwPageSession)
		if want := `{"id":` + itoa(id) + `,"result":{"bounds":` + bwBounds + `,"windowId":7},"sessionId":"` + bwPageSession + `"}`; got.raw != want {
			t.Fatalf("own window read answered %s, want %s", got.raw, want)
		}
	}
	h.send(bwCall(520, "Browser.getWindowBounds", `{"windowId":7}`, bwPageSession))
	h.answer(h.lookup(), bwSnapshot)
	if got, want := h.clientReply(520, bwPageSession).raw, `{"id":520,"result":{"bounds":`+bwBounds+`},"sessionId":"`+bwPageSession+`"}`; got != want {
		t.Fatalf("own window bounds answered %s, want %s", got, want)
	}
	for _, m := range h.barrier() {
		if bwWindowCall(m) {
			t.Fatalf("a raw window call reached the browser: %s", m)
		}
	}
}

func (h *bwHarness) replyUnlessForwarded(id int64, session, raw string) bwMessage {
	h.t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case frame := <-h.s.frames:
			if m := bwParse(frame); m.ID != nil && *m.ID == id && m.SessionID == session {
				return m
			}
		case frame := <-h.browser:
			if m := bwParse(frame); m.ID != nil && *m.ID == id && m.SessionID == session && bwWindowCall(frame) {
				h.t.Fatalf("%s reached the browser as %s", raw, frame)
			}
			h.pending = append(h.pending, frame)
		case <-deadline:
			h.t.Fatalf("%s got no answer", raw)
		}
	}
}

func (h *bwHarness) mustRefuseLater(id int64) {
	h.t.Helper()
	got := h.clientReply(id, bwPageSession)
	if got.Error == nil || got.Error.Message != bwSurface(h.t) || got.Result != nil {
		h.t.Fatalf("id %d answered %s, want the surface refusal", id, got.raw)
	}
	for _, m := range h.barrier() {
		if bwWindowCall(m) {
			h.t.Fatalf("id %d reached the browser as %s", id, m)
		}
	}
}

func TestBrowserWindowPageResizesOwnWindow(t *testing.T) {
	h := bwReady(t)
	h.send(bwCall(600, "Browser.setWindowBounds", `{"windowId":7,"bounds":{"width":1280,"height":720}}`, bwPageSession))
	h.answer(h.lookup(), bwSnapshot)
	resize := h.browserWhere(func(m bwMessage) bool { return m.Method != "" })
	if want := `{"id":600,"method":"Browser.setWindowBounds","params":{"bounds":{"height":720,"width":1280},"windowId":7},"sessionId":"` + bwPageSession + `"}`; resize.raw != want {
		t.Fatalf("the browser got %s, want %s", resize.raw, want)
	}
	h.emit(`{"id":600,"result":{},"sessionId":"` + bwPageSession + `"}`)
	if got := h.clientReply(600, bwPageSession); got.raw != `{"id":600,"result":{},"sessionId":"`+bwPageSession+`"}` {
		t.Fatalf("the resize answer reached the client as %s", got.raw)
	}
	h.send(bwCall(601, "Browser.setWindowBounds", `{"windowId":7,"bounds":{"width":1304,"height":808}}`, bwPageSession))
	h.answer(h.lookup(), bwSnapshot)
	h.browserWhere(func(m bwMessage) bool { return m.ID != nil && *m.ID == 601 && m.Method == "Browser.setWindowBounds" })
	h.emit(`{"id":601,"error":{"code":-32000,"message":"Browser window not found"},"sessionId":"` + bwPageSession + `"}`)
	if got := h.clientReply(601, bwPageSession); got.Error == nil || got.Error.Message != "Browser window not found" {
		t.Fatalf("the backend error reached the client as %s", got.raw)
	}
}

func TestBrowserWindowLookupMismatchRefused(t *testing.T) {
	h := bwReady(t)
	h.send(bwCall(700, "Browser.setWindowBounds", `{"windowId":8,"bounds":{"width":1280,"height":720}}`, bwPageSession))
	h.answer(h.lookup(), bwSnapshot)
	h.mustRefuseLater(700)
	h.send(bwCall(701, "Browser.getWindowBounds", `{"windowId":8}`, bwPageSession))
	h.answer(h.lookup(), bwSnapshot)
	h.mustRefuseLater(701)
	h.send(bwCall(702, "Browser.setWindowBounds", `{"windowId":7,"bounds":{"width":1280,"height":720}}`, bwPageSession))
	h.answer(h.lookup(), `{"windowId":9,"bounds":{"left":0,"top":0,"width":1280,"height":720,"windowState":"normal"}}`)
	h.mustRefuseLater(702)
	h.send(bwCall(703, "Browser.setWindowBounds", `{"windowId":7,"bounds":{"width":1280,"height":720}}`, bwPageSession))
	h.answer(h.lookup(), `"error":{"code":-32000,"message":"No window"}`)
	h.mustRefuseLater(703)
}

func TestBrowserWindowMalformedLookupRefused(t *testing.T) {
	for i, body := range []string{
		`{"windowId":7}`,
		`{"bounds":{"left":0,"top":0,"width":1280,"height":720,"windowState":"normal"}}`,
		`{"windowId":"7","bounds":{"left":0,"top":0,"width":1280,"height":720,"windowState":"normal"}}`,
		`{"windowId":0,"bounds":{"left":0,"top":0,"width":1280,"height":720,"windowState":"normal"}}`,
		`{"windowId":7,"bounds":[1]}`,
		`{"windowId":7,"bounds":{"left":0,"top":0,"width":"1280","height":720,"windowState":"normal"}}`,
		`{"windowId":7,"bounds":{"left":0,"top":0,"width":1280,"windowState":"normal"}}`,
		`{"windowId":7,"bounds":{"left":0.5,"top":0,"width":1280,"height":720,"windowState":"normal"}}`,
		`{"windowId":7,"bounds":{"left":0,"top":"0","width":1280,"height":720,"windowState":"normal"}}`,
		`{"windowId":7,"bounds":{"left":0,"top":0,"width":0,"height":720,"windowState":"normal"}}`,
		`{"windowId":7,"bounds":{"left":0,"top":0,"width":1280,"height":-1,"windowState":"normal"}}`,
		`{"windowId":7,"bounds":{"left":0,"top":0,"width":1280,"height":720,"windowState":"weird"}}`,
		`{"windowId":7,"bounds":{"left":0,"top":0,"width":1280,"height":720,"windowState":1}}`,
		`{"windowId":7,"bounds":{"left":0,"top":0,"width":1280,"height":720,"windowState":"normal","extra":1}}`,
		`{"windowId":7,"bounds":{"left":0,"top":0,"width":1280,"height":720,"windowState":"normal"},"extra":1}`,
	} {
		t.Run(itoa(int64(i)), func(t *testing.T) {
			h := bwReady(t)
			h.send(bwCall(800, "Browser.getWindowForTarget", "", bwPageSession))
			h.answer(h.lookup(), body)
			h.mustRefuseLater(800)
			h.send(bwCall(801, "Browser.setWindowBounds", `{"windowId":7,"bounds":{"width":1280,"height":720}}`, bwPageSession))
			h.answer(h.lookup(), body)
			h.mustRefuseLater(801)
		})
	}
}

func TestBrowserWindowChangedBeforeDelivery(t *testing.T) {
	info := func(url string) string {
		b, _ := json.Marshal(map[string]any{"targetId": bwPage, "type": "page", "url": url, "title": "", "attached": true, "browserContextId": "CTX"})
		return string(b)
	}
	for _, tc := range []struct {
		name   string
		change func(h *bwHarness)
	}{
		{"detached", func(h *bwHarness) {
			h.emit(`{"method":"Target.detachedFromTarget","params":{"sessionId":"` + bwPageSession + `","targetId":"` + bwPage + `"}}`)
		}},
		{"protected", func(h *bwHarness) {
			h.emit(`{"method":"Target.targetInfoChanged","params":{"targetInfo":` + info(bwSeven) + `}}`)
		}},
		{"destroyed", func(h *bwHarness) {
			h.emit(`{"method":"Target.targetDestroyed","params":{"targetId":"` + bwPage + `"}}`)
		}},
		{"reattached", func(h *bwHarness) {
			h.g.mu.Lock()
			h.g.sessions[bwPageSession] = &session{id: bwPageSession, target: bwPage, typ: "page"}
			h.g.mu.Unlock()
			h.publish(bwPageSession, bwPage, "page")
		}},
		{"moved", func(h *bwHarness) {
			h.g.mu.Lock()
			h.g.sessions[bwPageSession] = &session{id: bwPageSession, target: bwOtherTarget, typ: "page"}
			h.g.mu.Unlock()
			h.publish(bwPageSession, bwOtherTarget, "page")
		}},
	} {
		for j, call := range []struct{ method, params string }{
			{"Browser.getWindowForTarget", ""},
			{"Browser.getWindowBounds", `{"windowId":7}`},
			{"Browser.setWindowBounds", `{"windowId":7,"bounds":{"width":1280,"height":720}}`},
		} {
			t.Run(tc.name+"/"+call.method, func(t *testing.T) {
				h := bwReady(t)
				id := int64(900 + j)
				h.send(bwCall(id, call.method, call.params, bwPageSession))
				l := h.lookup()
				tc.change(h)
				h.answer(l, bwSnapshot)
				got := h.clientReply(id, bwPageSession)
				if got.Error == nil || got.Result != nil {
					t.Fatalf("after the page %s the client got %s", tc.name, got.raw)
				}
				for _, m := range h.barrier() {
					if bwWindowCall(m) && bwParse(m).SessionID != bwRelaySession {
						t.Fatalf("after the page %s the browser got %s", tc.name, m)
					}
				}
			})
		}
	}
}

func TestBrowserWindowAnswerPrecedesLaterDetach(t *testing.T) {
	for i, call := range []struct{ method, params string }{
		{"Browser.getWindowForTarget", ""},
		{"Browser.getWindowBounds", `{"windowId":7}`},
	} {
		t.Run(call.method, func(t *testing.T) {
			h := bwReady(t)
			id := int64(940 + i)
			h.send(bwCall(id, call.method, call.params, bwPageSession))
			l := h.lookup()
			h.answer(l, bwSnapshot)
			h.emit(`{"method":"Target.detachedFromTarget","params":{"sessionId":"` + bwPageSession + `","targetId":"` + bwPage + `"}}`)
			answered := false
			deadline := time.After(5 * time.Second)
			for {
				select {
				case raw := <-h.s.frames:
					m := bwParse(raw)
					if m.ID != nil && *m.ID == id {
						if m.Result == nil {
							t.Fatalf("the read answered %s", raw)
						}
						answered = true
						continue
					}
					if m.Method == "Target.detachedFromTarget" {
						if !answered {
							t.Fatal("the detach reached the client before the read answered from the lookup taken before it")
						}
						return
					}
				case <-deadline:
					t.Fatalf("no detach reached the client (answered %v)", answered)
				}
			}
		})
	}
}

func TestBrowserWindowParkedCallKeepsItsAttachment(t *testing.T) {
	for j, call := range []struct{ method, params string }{
		{"Browser.getWindowForTarget", ""},
		{"Browser.setWindowBounds", `{"windowId":7,"bounds":{"width":1280,"height":720}}`},
	} {
		t.Run(call.method, func(t *testing.T) {
			g := bwGuard(t)
			g.mu.Lock()
			old := g.navTargets[bwPage]
			old.done = false
			g.mu.Unlock()
			h := bwStart(t, g)
			h.publish(bwPageSession, bwPage, "page")
			id := int64(950 + j)
			h.send(bwCall(id, call.method, call.params, bwPageSession))
			for _, m := range h.barrier() {
				if bwWindowCall(m) {
					t.Fatalf("the waiting call reached the browser as %s", m)
				}
			}
			g.mu.Lock()
			g.sessions[bwPageSession] = &session{id: bwPageSession, target: bwOtherTarget, typ: "page"}
			g.mu.Unlock()
			h.publish(bwPageSession, bwOtherTarget, "page")
			g.mu.Lock()
			old.done = true
			close(old.ready)
			g.mu.Unlock()
			got := h.clientReply(id, bwPageSession)
			if got.Error == nil || got.Result != nil {
				t.Fatalf("the call bound to the earlier attachment answered %s", got.raw)
			}
			for _, m := range h.barrier() {
				if bwWindowCall(m) {
					t.Fatalf("the call bound to the earlier attachment reached the browser as %s", m)
				}
			}
		})
	}
}

func TestBrowserWindowParkedRequestID(t *testing.T) {
	g := bwGuard(t)
	h := bwStart(t, g)
	h.publish(bwPageSession, bwPage, "page")
	g.mu.Lock()
	old := g.navTargets[bwPage]
	old.done = false
	g.mu.Unlock()
	h.send(bwCall(954, `Browser.get\u0057indowForTarget`, "", bwPageSession))
	h.barrier()
	h.publish(bwPageSession, bwOtherTarget, "page")
	h.send(bwCall(954, "Browser.getWindowBounds", `{"windowId":7}`, bwPageSession))
	h.barrier()
	g.mu.Lock()
	old.done = true
	close(old.ready)
	g.mu.Unlock()
	var l bwMessage
	select {
	case raw := <-h.browser:
		l = bwParse(raw)
	case <-time.After(time.Second):
		t.Fatal("no lookup for the second command")
	}
	if l.Method != "Browser.getWindowForTarget" || l.SessionID != bwRelaySession || l.Params["targetId"] != bwOtherTarget {
		t.Fatal(l.raw)
	}
	h.answer(l, bwSnapshot)
	first := h.clientReply(954, bwPageSession)
	second := h.clientReply(954, bwPageSession)
	if first.Error == nil || string(second.Result) != `{"bounds":`+bwBounds+`}` {
		t.Fatalf("reused request ID: first %s, second %s", first.raw, second.raw)
	}
}

func TestBrowserWindowReceiptBelongsToAnnouncement(t *testing.T) {
	h := bwStart(t, bwGuard(t))
	old := h.announcement(bwPageSession, bwPage, "page")
	h.announcement(bwPageSession, bwPage, "page")
	if err := h.rl.writePage(old); err != nil {
		t.Fatal(err)
	}
	h.mustRefuse(955, "Browser.getWindowForTarget", "", bwPageSession)
}

func TestBrowserWindowFirstReadDuringPublication(t *testing.T) {
	h := bwStart(t, bwGuard(t))
	announcement := h.announcement(bwPageSession, bwPage, "page")
	entered, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	h.s.intercept = func() error { close(entered); <-release; return nil }
	written := make(chan error, 1)
	go func() { written <- h.rl.writePage(announcement) }()
	<-entered
	h.send(bwCall(970, "Browser.getWindowForTarget", "", bwPageSession))
	go h.send(`{"id":971,"method":"Browser.getVersion"}`)
	select {
	case raw := <-h.browser:
		if m := bwParse(raw); m.Method != "Browser.getVersion" || m.ID == nil || *m.ID != 971 {
			t.Fatalf("before announcement delivery: %s", raw)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the first page call blocked unrelated client input")
	}
	unblock()
	if err := <-written; err != nil {
		t.Fatal(err)
	}
	h.answer(h.lookup(), bwSnapshot)
	if m := h.clientReply(970, bwPageSession); m.Error != nil || m.Result == nil {
		t.Fatal(m.raw)
	}
}

func TestBrowserWindowPublicationAfterWrite(t *testing.T) {
	h := bwStart(t, bwGuard(t))
	data := h.announcement(bwPageSession, bwPage, "page")
	entered := make(chan struct{})
	release := make(chan struct{})
	done := make(chan error, 1)
	h.s.intercept = func() error { close(entered); <-release; return io.ErrClosedPipe }
	go func() { done <- h.rl.writePage(data) }()
	<-entered
	h.send(bwCall(956, "Browser.getWindowForTarget", "", bwPageSession))
	close(release)
	if err := <-done; !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("announcement write: %v", err)
	}
	h.mustRefuseLater(956)
	h.mustRefuse(957, "Browser.setWindowBounds", `{"windowId":7,"bounds":{"width":800,"height":600}}`, bwPageSession)
}

func TestBrowserWindowEscapedMethodUsesPublishedPage(t *testing.T) {
	h := bwReady(t)
	h.send(bwCall(958, `Browser.get\u0057indowForTarget`, "", bwPageSession))
	select {
	case raw := <-h.s.frames:
		t.Fatalf("read answered before lookup: %s", raw)
	case raw := <-h.browser:
		l := bwParse(raw)
		if l.Method != "Browser.getWindowForTarget" || l.SessionID != bwRelaySession || l.Params["targetId"] != bwPage {
			t.Fatal(l.raw)
		}
		h.answer(l, bwSnapshot)
	case <-time.After(time.Second):
		t.Fatal("no lookup")
	}
	if m := h.clientReply(958, bwPageSession); m.Error != nil || m.Result == nil {
		t.Fatal(m.raw)
	}
}

func TestBrowserWindowAttachmentType(t *testing.T) {
	h := bwReady(t)
	h.g.mu.Lock()
	h.g.sessions[bwPageSession].typ = "iframe"
	h.g.mu.Unlock()
	h.mustRefuse(959, "Browser.getWindowForTarget", "", bwPageSession)
}

func TestBrowserWindowHoldExpiryDuringDelivery(t *testing.T) {
	for _, resize := range []bool{false, true} {
		method, params := "Browser.getWindowForTarget", ""
		if resize {
			method, params = "Browser.setWindowBounds", `{"windowId":7,"bounds":{"width":1280,"height":720}}`
		}
		t.Run(method, func(t *testing.T) {
			t.Setenv(HoldTimeoutEnv, "5ms")
			h := bwReady(t)
			const tab = "S-BW-TAB"
			h.g.mu.Lock()
			h.g.sessions[tab] = &session{id: tab, typ: "tab", target: "BW-TAB"}
			h.g.sessions[bwPageSession].parent = tab
			h.g.mu.Unlock()
			h.send(bwCall(960, method, params, bwPageSession))
			l := h.lookup()
			unblock := func() {}
			if resize {
				writer, err := h.rl.conn.Writer(t.Context(), websocket.MessageText)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := writer.Write([]byte("{}")); err != nil {
					t.Fatal(err)
				}
				unblock = sync.OnceFunc(func() { _ = writer.Close() })
			} else {
				h.rl.pageMu.Lock()
				unblock = sync.OnceFunc(h.rl.pageMu.Unlock)
			}
			defer unblock()
			h.answer(l, bwSnapshot)
			deadline := time.Now().Add(time.Second)
			for {
				h.g.mu.Lock()
				pending := h.g.relayCalls[callKey{bwRelaySession, *l.ID}] != nil
				h.g.mu.Unlock()
				if !pending {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("lookup did not reach delivery")
				}
				runtime.Gosched()
			}
			h.g.mu.Lock()
			h.g.held["S-BW-EXPIRY"] = &heldSession{id: "S-BW-EXPIRY", typ: "page", parent: tab, target: "BW-NO-TARGET"}
			h.g.mu.Unlock()
			h.rl.expireLater("S-BW-EXPIRY")
			<-time.After(100 * time.Millisecond)
			h.g.mu.Lock()
			live := h.g.sessions[bwPageSession] != nil
			h.g.mu.Unlock()
			unblock()
			if !live {
				t.Fatal("hold expiry revoked the attachment while its output was pending")
			}
			if resize {
				m := h.browserWhere(func(m bwMessage) bool { return m.Method != "" })
				if m.Method != method || m.SessionID != bwPageSession {
					t.Fatalf("first browser delivery: %s", m.raw)
				}
			} else if m := h.clientReply(960, bwPageSession); m.Result == nil {
				t.Fatal(m.raw)
			}
			h.clientWhere(func(m bwMessage) bool { return m.Method == "Target.detachedFromTarget" && m.Params["sessionId"] == tab })
			h.g.mu.Lock()
			defer h.g.mu.Unlock()
			if h.g.sessions[bwPageSession] != nil {
				t.Fatal("hold expiry did not revoke the attachment after delivery")
			}
		})
	}
}

func TestBrowserWindowLocalResizeCancellation(t *testing.T) {
	h := bwReady(t)
	h.send(bwCall(967, "Browser.setWindowBounds", `{"windowId":7,"bounds":{"width":1280,"height":720}}`, bwPageSession))
	l := h.lookup()
	local := &localStream{}
	ctx, cancel := context.WithCancel(t.Context())
	local.calls.Store(int64(967), ctx)
	cancel()
	rl := &relay{g: h.g, conn: h.rl.conn, s: local}
	raw := []byte(`{"id":` + itoa(*l.ID) + `,"sessionId":"` + bwRelaySession + `","result":` + bwSnapshot + `}`)
	if !rl.deliverBrowser(t.Context(), raw) {
		t.Fatal("canceled local call closed the transport")
	}
	for _, m := range h.barrier() {
		if bwWindowCall(m) {
			t.Fatalf("canceled local call reached the browser: %s", m)
		}
	}
}

func TestBrowserWindowResizeWriteError(t *testing.T) {
	h := bwReady(t)
	h.send(bwCall(968, "Browser.setWindowBounds", `{"windowId":7,"bounds":{"width":1280,"height":720}}`, bwPageSession))
	l := h.lookup()
	closed := bwStart(t, bwGuard(t))
	_ = closed.rl.conn.CloseNow()
	rl := &relay{g: h.g, conn: closed.rl.conn, s: h.s}
	raw := []byte(`{"id":` + itoa(*l.ID) + `,"sessionId":"` + bwRelaySession + `","result":` + bwSnapshot + `}`)
	if rl.deliverBrowser(t.Context(), raw) {
		t.Fatal("failed resize write did not terminate delivery")
	}
	select {
	case <-h.s.Done():
	default:
		t.Fatal("failed resize write did not reset the stream")
	}
}

func TestBrowserWindowLookupDeadline(t *testing.T) {
	h := bwReady(t)
	h.send(bwCall(961, "Browser.setWindowBounds", `{"windowId":7,"bounds":{"width":1280,"height":720}}`, bwPageSession))
	l := h.lookup()
	select {
	case raw := <-h.s.frames:
		m := bwParse(raw)
		if m.ID == nil || *m.ID != 961 || m.Error == nil || m.Result != nil {
			t.Fatal(raw)
		}
	case <-time.After(HistoryTimeout + 2*time.Second):
		t.Fatal("unanswered lookup did not complete")
	}
	h.answer(l, bwSnapshot)
	h.send(bwCall(961, "Browser.getWindowForTarget", "", bwPageSession))
	next := h.lookup()
	h.answer(next, bwSnapshot)
	if m := h.clientReply(961, bwPageSession); m.Error != nil || m.Result == nil {
		t.Fatal(m.raw)
	}
	h.send(`{"id":962,"method":"Browser.getVersion"}`)
	h.browserWhere(func(m bwMessage) bool { return m.ID != nil && *m.ID == 962 })
	h.emit(`{"id":962,"result":{"product":"fixture"}}`)
	select {
	case raw := <-h.s.frames:
		if m := bwParse(raw); m.ID == nil || *m.ID != 962 {
			t.Fatalf("unexpected second completion: %s", raw)
		}
	case <-time.After(time.Second):
		t.Fatal("no barrier")
	}
	for _, raw := range h.pending {
		if bwWindowCall(raw) {
			t.Fatalf("unexpected browser write: %s", raw)
		}
	}
}

func TestBrowserWindowNoRawAdmit(t *testing.T) {
	g := bwGuard(t)
	for i, method := range []string{"Browser.close", "Browser.setWindowBounds", "Browser.setContentsSize", "Browser.getWindowForTarget", "Browser.getWindowBounds"} {
		id := int64(1000 + i)
		c, _, ok := parseCommand([]byte(bwCall(id, method, `{"windowId":7,"bounds":{"width":800,"height":600}}`, bwPageSession)))
		if !ok {
			t.Fatal("parse")
		}
		g.mu.Lock()
		v := g.admitLocked(c)
		g.mu.Unlock()
		if v.forward != nil || len(v.send) != 0 || v.reply == nil {
			t.Fatalf("%s admitted raw: forward=%s reply=%s", method, v.forward, v.reply)
		}
	}
}

func TestBrowserWindowOwnedContextDisposal(t *testing.T) {
	h := bwReady(t)
	h.send(`{"id":1100,"method":"Target.createBrowserContext","params":{"disposeOnDetach":true}}`)
	created := h.browserWhere(func(m bwMessage) bool { return m.Method == "Target.createBrowserContext" })
	if created.ID == nil || *created.ID < relayIDBase || created.SessionID != "" || len(created.Params) != 1 || created.Params["disposeOnDetach"] != true {
		t.Fatalf("the creation reached the browser as %s", created.raw)
	}
	h.emit(`{"id":` + itoa(*created.ID) + `,"result":{"browserContextId":"OWN-CTX"}}`)
	if got := h.clientReply(1100, ""); got.raw != `{"id":1100,"result":{"browserContextId":"OWN-CTX"}}` {
		t.Fatalf("the creation answer reached the client as %s", got.raw)
	}
	h.send(`{"id":1101,"method":"Target.disposeBrowserContext","params":{"browserContextId":"OWN-CTX"}}`)
	listed := h.browserWhere(func(m bwMessage) bool { return m.Method == "Target.getBrowserContexts" })
	if listed.ID == nil || *listed.ID < relayIDBase || listed.SessionID != "" {
		t.Fatalf("the disposal check reached the browser as %s", listed.raw)
	}
	h.emit(`{"id":` + itoa(*listed.ID) + `,"result":{"browserContextIds":["OWN-CTX"]}}`)
	disposed := h.browserWhere(func(m bwMessage) bool { return m.Method == "Target.disposeBrowserContext" })
	if disposed.ID == nil || *disposed.ID < relayIDBase || disposed.SessionID != "" || len(disposed.Params) != 1 || disposed.Params["browserContextId"] != "OWN-CTX" {
		t.Fatalf("the disposal reached the browser as %s", disposed.raw)
	}
	h.emit(`{"id":` + itoa(*disposed.ID) + `,"result":{}}`)
	if got := h.clientReply(1101, ""); got.raw != `{"id":1101,"result":{}}` {
		t.Fatalf("the disposal answer reached the client as %s", got.raw)
	}
}

func TestBrowserWindowSingleTabClose(t *testing.T) {
	h := bwReady(t)
	closeTab := `{"id":1200,"method":"Target.closeTarget","params":{"targetId":"` + bwOtherTarget + `"}}`
	h.send(closeTab)
	if got := h.browserWhere(func(m bwMessage) bool { return m.ID != nil && *m.ID == 1200 }); got.raw != closeTab {
		t.Fatalf("the close reached the browser as %s", got.raw)
	}
	h.emit(`{"id":1200,"result":{"success":true}}`)
	if got := h.clientReply(1200, ""); !strings.Contains(got.raw, `"success":true`) {
		t.Fatalf("the close answer reached the client as %s", got.raw)
	}
}

func TestBrowserWindowClientDisconnect(t *testing.T) {
	h := bwReady(t)
	h.barrier()
	_ = h.s.pw.Close()
	select {
	case raw := <-h.browser:
		t.Fatalf("the browser got %s when the client disconnected", raw)
	case err := <-h.closed:
		var closed websocket.CloseError
		if !errors.As(err, &closed) || closed.Code != websocket.StatusNormalClosure {
			t.Fatalf("the browser socket ended with %v, want a normal close", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the client's disconnect did not reach the browser socket")
	}
}
