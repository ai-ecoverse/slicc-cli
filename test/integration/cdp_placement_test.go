package integration

import (
	"bytes"
	"context"
	wire "encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	capcdp "github.com/ai-ecoverse/slicc-cli/internal/caps/cdp"
	"github.com/ai-ecoverse/slicc-cli/internal/link"
	"github.com/pion/webrtc/v4"
)

const (
	plMessage    = 1
	plBarrier    = 2
	plFresh      = 1
	plLate       = 2
	plUnbound    = 3
	plUnmodified = 1
	plHead       = 1 + 16 + 8 + 8
)

type plFrame struct {
	kind    byte
	nonce   [16]byte
	gen     uint64
	seq     uint64
	status  byte
	flags   byte
	data    []byte
	id      int64
	hasID   bool
	method  string
	session string
	err     bool
	at      time.Time
}

func (f plFrame) String() string {
	if f.kind == plBarrier {
		return fmt.Sprintf("barrier gen=%d seq=%d", f.gen, f.seq)
	}
	return fmt.Sprintf("message gen=%d seq=%d status=%d flags=%d id=%d method=%s session=%s err=%t", f.gen, f.seq, f.status, f.flags, f.id, f.method, f.session, f.err)
}

type plStream struct {
	t      *testing.T
	s      *link.Stream
	opened map[string]json.RawMessage
	placed bool
	nonce  [16]byte
	mu     sync.Mutex
	frames []plFrame
	wake   chan struct{}
	next   atomic.Int64
	done   chan struct{}
	broken error
}

func plLink(t *testing.T, handler link.Handler) *link.Link {
	t.Helper()
	api := link.NewAPI(link.APIOptions{Loopback: true})
	clientPC, err := api.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	serverPC, err := api.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	server, err := link.New(serverPC, link.RoleNode, link.Options{Hello: link.Hello{Caps: []string{"cdp"}}, Handlers: map[string]link.Handler{"cdp": handler}})
	if err != nil {
		t.Fatal(err)
	}
	client, err := link.New(clientPC, link.RolePage, link.Options{Hello: link.Hello{Caps: []string{"cdp"}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close(); _ = server.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	offer, err := clientPC.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	ready := webrtc.GatheringCompletePromise(clientPC)
	if err = clientPC.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}
	<-ready
	if err = serverPC.SetRemoteDescription(*clientPC.LocalDescription()); err != nil {
		t.Fatal(err)
	}
	answer, err := serverPC.CreateAnswer(nil)
	if err != nil {
		t.Fatal(err)
	}
	ready = webrtc.GatheringCompletePromise(serverPC)
	if err = serverPC.SetLocalDescription(answer); err != nil {
		t.Fatal(err)
	}
	<-ready
	if err = clientPC.SetRemoteDescription(*serverPC.LocalDescription()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-client.Ready():
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	return client
}

func plOpen(t *testing.T, l *link.Link, payload map[string]any) *plStream {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	s, err := l.Open(ctx, payload, link.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	p := &plStream{t: t, s: s, wake: make(chan struct{}), done: make(chan struct{})}
	if err := json.Unmarshal(s.OpenedPayload(), &p.opened); err != nil {
		t.Fatalf("accept payload %s: %v", s.OpenedPayload(), err)
	}
	if v, ok := p.opened["placement"]; ok {
		if string(v) != "1" {
			t.Fatalf("accept placement %s", v)
		}
		var nonce string
		if json.Unmarshal(p.opened["nonce"], &nonce) != nil || len(nonce) != 32 {
			t.Fatalf("accept nonce %s", p.opened["nonce"])
		}
		raw, err := hex.DecodeString(nonce)
		if err != nil {
			t.Fatal(err)
		}
		copy(p.nonce[:], raw)
		p.placed = true
	} else if _, ok := p.opened["nonce"]; ok {
		t.Fatal("nonce without placement")
	}
	go p.read()
	t.Cleanup(func() { _ = s.CloseWrite() })
	return p
}

func (p *plStream) fail(err error) {
	p.mu.Lock()
	if p.broken == nil {
		p.broken = err
	}
	p.mu.Unlock()
}

func (p *plStream) read() {
	defer close(p.done)
	for {
		var head [4]byte
		if _, err := io.ReadFull(p.s, head[:]); err != nil {
			return
		}
		n := wire.BigEndian.Uint32(head[:])
		if n > 80<<20 {
			p.fail(fmt.Errorf("frame of %d bytes", n))
			return
		}
		body := make([]byte, n)
		if _, err := io.ReadFull(p.s, body); err != nil {
			p.fail(err)
			return
		}
		f := plFrame{at: time.Now()}
		if !p.placed {
			if len(body) == 0 || body[0] != '{' {
				p.fail(fmt.Errorf("a plain stream carried a non-JSON frame %x", body[:min(len(body), 8)]))
				return
			}
			f.data = body
		} else {
			if len(body) < plHead {
				p.fail(fmt.Errorf("short placement frame %d", len(body)))
				return
			}
			f.kind = body[0]
			copy(f.nonce[:], body[1:17])
			f.gen = wire.BigEndian.Uint64(body[17:25])
			f.seq = wire.BigEndian.Uint64(body[25:33])
			switch f.kind {
			case plBarrier:
				if len(body) != plHead {
					p.fail(fmt.Errorf("barrier of %d bytes", len(body)))
					return
				}
			case plMessage:
				if len(body) < plHead+2 {
					p.fail(fmt.Errorf("message of %d bytes", len(body)))
					return
				}
				f.status, f.flags, f.data = body[33], body[34], body[35:]
			default:
				p.fail(fmt.Errorf("frame kind %d", f.kind))
				return
			}
		}
		if f.data != nil {
			d := json.NewDecoder(bytes.NewReader(f.data))
			d.UseNumber()
			var m struct {
				ID        *json.Number    `json:"id"`
				Method    string          `json:"method"`
				SessionID string          `json:"sessionId"`
				Error     json.RawMessage `json:"error"`
			}
			if err := d.Decode(&m); err != nil {
				p.fail(fmt.Errorf("frame JSON: %v", err))
				return
			}
			if m.ID != nil {
				id, err := m.ID.Int64()
				if err != nil {
					p.fail(err)
					return
				}
				f.id, f.hasID = id, true
			}
			f.method, f.session, f.err = m.Method, m.SessionID, len(m.Error) > 0
		}
		p.mu.Lock()
		p.frames = append(p.frames, f)
		close(p.wake)
		p.wake = make(chan struct{})
		p.mu.Unlock()
	}
}

func (p *plStream) snapshot() []plFrame {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]plFrame(nil), p.frames...)
}

func (p *plStream) await(what string, within time.Duration, pred func(plFrame) bool) plFrame {
	p.t.Helper()
	f, ok := p.tryAwait(what, within, pred)
	if !ok {
		p.t.Fatalf("%s: nothing within %s", what, within)
	}
	return f
}

func (p *plStream) tryAwait(what string, within time.Duration, pred func(plFrame) bool) (plFrame, bool) {
	p.t.Helper()
	deadline := time.After(within)
	seen := 0
	for {
		p.mu.Lock()
		frames, wake, broken := p.frames, p.wake, p.broken
		p.mu.Unlock()
		if broken != nil {
			p.t.Fatalf("%s: stream broken: %v", what, broken)
		}
		for ; seen < len(frames); seen++ {
			if frames[seen].kind != plBarrier && pred(frames[seen]) {
				return frames[seen], true
			}
		}
		select {
		case <-wake:
		case <-p.done:
			p.t.Fatalf("%s: stream ended", what)
		case <-deadline:
			return plFrame{}, false
		}
	}
}

func (p *plStream) send(session, method string, params any) int64 {
	p.t.Helper()
	id := p.next.Add(1)
	msg := map[string]any{"id": id, "method": method}
	if session != "" {
		msg["sessionId"] = session
	}
	if params != nil {
		msg["params"] = params
	}
	data, _ := json.Marshal(msg)
	frame := wire.BigEndian.AppendUint32(nil, uint32(len(data)))
	if _, err := p.s.Write(append(frame, data...)); err != nil {
		p.t.Fatalf("%s: %v", method, err)
	}
	return id
}

func (p *plStream) reply(session string, id int64) plFrame {
	p.t.Helper()
	return p.await(fmt.Sprintf("reply %d", id), 30*time.Second, func(f plFrame) bool { return f.hasID && f.id == id && f.session == session })
}

func (p *plStream) call(session, method string, params any) plFrame {
	p.t.Helper()
	return p.reply(session, p.send(session, method, params))
}

func (p *plStream) result(session, method string, params any, out any) plFrame {
	p.t.Helper()
	f := p.call(session, method, params)
	if f.err {
		p.t.Fatalf("%s: %s", method, f.data)
	}
	if out != nil {
		var r struct {
			Result json.RawMessage `json:"result"`
		}
		if err := json.Unmarshal(f.data, &r); err != nil || json.Unmarshal(r.Result, out) != nil {
			p.t.Fatalf("%s: %s", method, f.data)
		}
	}
	return f
}

func plStreamValid(nonce [16]byte, frames []plFrame) error {
	gen := uint64(0)
	for i, f := range frames {
		if f.seq != uint64(i)+1 {
			return fmt.Errorf("seq gap: frame %d has seq %d", i, f.seq)
		}
		if f.nonce != nonce {
			return fmt.Errorf("seq %d carries another nonce", f.seq)
		}
		switch f.kind {
		case plBarrier:
			if f.gen != gen+1 {
				return fmt.Errorf("barrier seq %d jumps gen %d to %d", f.seq, gen, f.gen)
			}
			gen = f.gen
		case plMessage:
			if f.gen != gen {
				return fmt.Errorf("message seq %d has gen %d without its barrier (current %d)", f.seq, f.gen, gen)
			}
		}
	}
	return nil
}

func plFence(nonce [16]byte, frames []plFrame, w0, e, w1 plFrame) error {
	for _, f := range []plFrame{w0, e, w1} {
		if f.nonce != nonce {
			return fmt.Errorf("%v: another OPEN's nonce", f)
		}
		if f.status != plFresh {
			return fmt.Errorf("%v: not fresh", f)
		}
	}
	for _, f := range []plFrame{w0, w1} {
		if f.flags&plUnmodified == 0 || f.err {
			return fmt.Errorf("%v: not an unmodified success", f)
		}
	}
	if w0.gen != e.gen || e.gen != w1.gen {
		return fmt.Errorf("gens %d %d %d differ", w0.gen, e.gen, w1.gen)
	}
	if w0.seq >= e.seq || e.seq >= w1.seq {
		return fmt.Errorf("seq %d %d %d out of order", w0.seq, e.seq, w1.seq)
	}
	var window []plFrame
	for _, f := range frames {
		if f.seq >= w0.seq && f.seq <= w1.seq {
			window = append(window, f)
		}
	}
	if uint64(len(window)) != w1.seq-w0.seq+1 {
		return fmt.Errorf("seq gap between %d and %d: %d frames", w0.seq, w1.seq, len(window))
	}
	for i, f := range window {
		if f.seq != w0.seq+uint64(i) {
			return fmt.Errorf("seq gap at %d", w0.seq+uint64(i))
		}
		if f.kind == plBarrier {
			return fmt.Errorf("barrier gen %d at seq %d between W0 and W1", f.gen, f.seq)
		}
	}
	return nil
}

type plEnv struct {
	t        *testing.T
	b        *chromeProc
	registry *capcdp.Registry
	browser  string
	link     *link.Link
	ordinary string
	seven    string
}

func plFixture(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		switch r.URL.Path {
		case "/host":
			_, _ = fmt.Fprint(w, `<!doctype html><title>placement host</title><p>placement host</p><iframe src="/child?n=1"></iframe><iframe src="/child?n=2"></iframe>`)
		case "/seven-marked":
			_, _ = fmt.Fprint(w, `<!doctype html><title>seven child</title><p>PL_SEVEN_MARKER</p>`)
		case "/fetched":
			_, _ = fmt.Fprint(w, `fetched`)
		default:
			_, _ = fmt.Fprint(w, `<!doctype html><title>placement child</title><p>child `+r.URL.Query().Get("n")+`</p>`)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func newPlEnv(t *testing.T, peer string) *plEnv {
	t.Helper()
	childDocRequireChrome(t)
	srv := plFixture(t)
	port := srv.URL[strings.LastIndexByte(srv.URL, ':')+1:]
	e := &plEnv{t: t, seven: "http://seven.protected.test:" + port, ordinary: "http://page.ordinary.test:" + port}
	e.b = launchBrowserOn(t, 0, "--unsafely-treat-insecure-origin-as-secure="+e.seven, "--host-resolver-rules=MAP *.test 127.0.0.1")
	e.registry = capcdp.NewRegistry(t.Logf)
	if err := e.registry.Protect([]string{e.seven}); err != nil {
		t.Fatal(err)
	}
	switch peer {
	case "seven":
		e.registry.PeerOrigins(func(*link.Link) string { return e.seven })
	case "other":
		e.registry.PeerOrigins(func(*link.Link) string { return e.ordinary })
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	entry, err := e.registry.Add(ctx, e.b.endpoint, false)
	if err != nil {
		t.Fatal(err)
	}
	e.browser = entry.ID
	e.link = plLink(t, e.registry.Handler())
	return e
}

func (e *plEnv) open(placement any) *plStream {
	payload := map[string]any{"kind": "cdp", "browser": e.browser}
	if placement != nil {
		payload["placement"] = placement
	}
	return plOpen(e.t, e.link, payload)
}

func (e *plEnv) page(p *plStream, url string) (string, string, string) {
	t := e.t
	t.Helper()
	var created struct {
		TargetID string `json:"targetId"`
	}
	p.result("", "Target.createTarget", map[string]any{"url": url}, &created)
	client := plAttach(t, p, created.TargetID)
	private := plAttach(t, p, created.TargetID)
	p.result(client, "Page.enable", nil, nil)
	p.result(client, "Runtime.enable", nil, nil)
	plWaitTrue(t, p, client, `document.readyState === 'complete' && [...document.querySelectorAll('iframe')].every(f => f.contentDocument === null || f.contentDocument.readyState === 'complete')`)
	return created.TargetID, client, private
}

func plAttach(t *testing.T, p *plStream, target string) string {
	t.Helper()
	var attached struct {
		SessionID string `json:"sessionId"`
	}
	p.result("", "Target.attachToTarget", map[string]any{"targetId": target, "flatten": true}, &attached)
	if attached.SessionID == "" {
		t.Fatal("no session")
	}
	return attached.SessionID
}

func plWaitTrue(t *testing.T, p *plStream, session, expr string) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		var out struct {
			Result struct {
				Value bool `json:"value"`
			} `json:"result"`
		}
		p.result(session, "Runtime.evaluate", map[string]any{"expression": expr, "returnByValue": true}, &out)
		if out.Result.Value {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("never true: %s", expr)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func plTryConsole(t *testing.T, p *plStream, session, marker string, within time.Duration) (plFrame, bool) {
	t.Helper()
	p.send(session, "Runtime.evaluate", map[string]any{"expression": "console.log(" + jsArgs(marker) + ")"})
	return p.tryAwait("console "+marker, within, func(f plFrame) bool {
		return f.method == "Runtime.consoleAPICalled" && f.session == session && bytes.Contains(f.data, []byte(marker))
	})
}

func plConsole(t *testing.T, p *plStream, session, marker string) plFrame {
	t.Helper()
	for i := 1; i <= 6; i++ {
		if f, ok := plTryConsole(t, p, session, fmt.Sprintf("%s-%d", marker, i), 4*time.Second); ok {
			return f
		}
		t.Logf("ci-receipt console %s-%d was not offered: the guard withheld it", marker, i)
	}
	t.Fatalf("unverified: the guard withheld every console event %s on session %s", marker, session)
	return plFrame{}
}

type plRun struct {
	full []plFrame
	pre  plFrame
	w0   plFrame
	e    plFrame
	w1   plFrame
}

type plDiscard struct {
	reason string
	detail string
}

func (d *plDiscard) Error() string { return d.reason + ": " + d.detail }

func plProof(nonce [16]byte, frames []plFrame, named map[string]plFrame, order []string) error {
	for _, n := range order {
		f := named[n]
		if f.nonce != nonce {
			return fmt.Errorf("%s %v carries another OPEN's nonce", n, f)
		}
		if f.err {
			return fmt.Errorf("%s %v failed: %s", n, f, plHeadOf(f.data))
		}
	}
	for _, n := range order {
		if f := named[n]; f.status != plFresh {
			return &plDiscard{"late", fmt.Sprintf("%s %v", n, f)}
		}
	}
	for _, n := range order {
		if f := named[n]; f.flags&plUnmodified == 0 {
			return fmt.Errorf("%s %v went out fresh but modified: %s", n, f, plHeadOf(f.data))
		}
	}
	first, last := named[order[0]], named[order[len(order)-1]]
	for _, n := range order {
		if f := named[n]; f.gen != first.gen {
			return &plDiscard{"gen moved", fmt.Sprintf("%s gen %d, %s gen %d", order[0], first.gen, n, f.gen)}
		}
	}
	for k := 1; k < len(order); k++ {
		if named[order[k-1]].seq >= named[order[k]].seq {
			return fmt.Errorf("%s seq %d is not below %s seq %d", order[k-1], named[order[k-1]].seq, order[k], named[order[k]].seq)
		}
	}
	next := first.seq
	for _, f := range frames {
		if f.seq < first.seq || f.seq > last.seq {
			continue
		}
		if f.seq != next {
			return fmt.Errorf("seq gap at %d between %s and %s", next, order[0], order[len(order)-1])
		}
		next++
		if f.kind == plBarrier {
			return &plDiscard{"barrier", fmt.Sprintf("gen %d at seq %d", f.gen, f.seq)}
		}
	}
	if next != last.seq+1 {
		return fmt.Errorf("seq gap before %d", last.seq)
	}
	return nil
}

func plProofAttempts(t *testing.T, row string, p *plStream, order []string, attempt func(n int) (map[string]plFrame, func(), error)) map[string]plFrame {
	t.Helper()
	nonce := p.nonce
	reasons := map[string]int{}
	for n := 1; n <= 8; n++ {
		named, cleanup, err := attempt(n)
		if err == nil {
			err = plProof(nonce, p.snapshot(), named, order)
		}
		if cleanup != nil {
			cleanup()
		}
		var d *plDiscard
		switch {
		case err == nil:
			parts := ""
			for _, k := range order {
				parts += fmt.Sprintf(" %s=%d", k, named[k].seq)
			}
			t.Logf("ci-receipt %s success attempt=%d nonce=%x gen=%d seq:%s discarded=%v", row, n, nonce, named[order[0]].gen, parts, reasons)
			return named
		case errors.As(err, &d):
			reasons[d.reason]++
			t.Logf("ci-receipt %s attempt=%d discarded reason=%s detail=%s", row, n, d.reason, d.detail)
			time.Sleep(300 * time.Millisecond)
		default:
			t.Fatalf("%s attempt %d: %v", row, n, err)
		}
	}
	t.Fatalf("%s unverified: no attempt satisfied the proof in 8 tries, discarded=%v", row, reasons)
	return nil
}

func plOrdinaryFence(t *testing.T, p *plStream, client, private string) plRun {
	t.Helper()
	runs := map[int]plRun{}
	order := []string{"tree", "DOM", "pre", "W0", "E", "W1"}
	plConsole(t, p, client, "pl-ready")
	got := plProofAttempts(t, "ordinary-positive", p, order, func(n int) (map[string]plFrame, func(), error) {
		var r plRun
		var ok bool
		r.full = append(r.full, p.call(private, "Page.getFrameTree", map[string]any{}))
		r.full = append(r.full, p.call(private, "DOM.getDocument", map[string]any{"depth": -1, "pierce": true}))
		if r.pre, ok = plTryConsole(t, p, client, fmt.Sprintf("pl-pre-%d", n), 5*time.Second); !ok {
			return nil, nil, &plDiscard{"withheld", "the pre event was not offered"}
		}
		r.w0 = p.call(private, "Page.getFrameTree", map[string]any{})
		if r.e, ok = plTryConsole(t, p, client, fmt.Sprintf("pl-event-%d", n), 5*time.Second); !ok {
			return nil, nil, &plDiscard{"withheld", "E was not offered"}
		}
		r.w1 = p.call(private, "Page.getFrameTree", map[string]any{})
		runs[n] = r
		return map[string]plFrame{"tree": r.full[0], "DOM": r.full[1], "pre": r.pre, "W0": r.w0, "E": r.e, "W1": r.w1}, nil, nil
	})
	for _, r := range runs {
		if r.w1.seq == got["W1"].seq {
			return r
		}
	}
	t.Fatal("the successful attempt was lost")
	return plRun{}
}

func plChildFrames(t *testing.T, f plFrame) int {
	t.Helper()
	var r struct {
		Result struct {
			FrameTree struct {
				ChildFrames []json.RawMessage `json:"childFrames"`
			} `json:"frameTree"`
		} `json:"result"`
	}
	if err := json.Unmarshal(f.data, &r); err != nil {
		t.Fatal(err)
	}
	return len(r.Result.FrameTree.ChildFrames)
}

func TestCDPPlacementFence(t *testing.T) {
	e := newPlEnv(t, "seven")
	a := e.open(1)
	if !a.placed {
		t.Fatalf("a seven peer's placement OPEN was not honoured: %s", a.s.OpenedPayload())
	}
	target, client, private := e.page(a, e.ordinary+"/host")
	var run plRun
	t.Run("ordinary-positive", func(t *testing.T) {
		a.t = t
		time.Sleep(2500 * time.Millisecond)
		run = plOrdinaryFence(t, a, client, private)
		if n := plChildFrames(t, run.w0); n != 2 {
			t.Fatalf("W0 lists %d child frames, want 2", n)
		}
		if err := plStreamValid(a.nonce, a.snapshot()); err != nil {
			t.Fatal(err)
		}
	})
	if run.w1.seq == 0 {
		t.FailNow()
	}
	frames := a.snapshot()
	t.Run("ordering/E-below-W0", func(t *testing.T) {
		if run.pre.seq >= run.w0.seq || run.pre.status != plFresh {
			t.Fatalf("pre-event %v, W0 %v", run.pre, run.w0)
		}
		if err := plFence(a.nonce, frames, run.w0, run.pre, run.w1); err == nil {
			t.Fatal("an event below W0 validated")
		}
	})
	t.Run("ordering/gap", func(t *testing.T) {
		var cut []plFrame
		for _, f := range frames {
			if f.seq != run.e.seq-1 {
				cut = append(cut, f)
			}
		}
		if err := plFence(a.nonce, cut, run.w0, run.e, run.w1); err == nil {
			t.Fatal("a gap between W0 and W1 validated")
		}
		if err := plStreamValid(a.nonce, cut); err == nil {
			t.Fatal("a gap in the stream went unnoticed")
		}
	})
	t.Run("ordering/W1-late", func(t *testing.T) {
		late := a.call("nope", "Page.getFrameTree", map[string]any{})
		t.Logf("ci-receipt W1-late %v %s", late, plHeadOf(late.data))
		if late.status == plFresh {
			t.Fatalf("a reply for no session went out fresh: %v", late)
		}
		if err := plFence(a.nonce, a.snapshot(), run.w0, run.e, late); err == nil {
			t.Fatal("a late W1 validated")
		}
	})
	t.Run("ordering/W1-other-OPEN", func(t *testing.T) {
		b := e.open(1)
		if !b.placed || b.nonce == a.nonce {
			t.Fatalf("second OPEN nonce %x vs %x", b.nonce, a.nonce)
		}
		other := plAttach(t, b, target)
		w1 := b.call(other, "Page.getFrameTree", map[string]any{})
		t.Logf("ci-receipt other-OPEN W1 %v first-seq=%d", w1, b.snapshot()[0].seq)
		if b.snapshot()[0].seq != 1 {
			t.Fatal("the second OPEN's seq doesn't start at 1")
		}
		if err := plFence(a.nonce, append(a.snapshot(), w1), run.w0, run.e, w1); err == nil {
			t.Fatal("a W1 from another OPEN validated")
		}
		if err := plStreamValid(b.nonce, b.snapshot()); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("ordering/barrier-between", func(t *testing.T) {
		a.t = t
		w0 := a.call(private, "Page.getFrameTree", map[string]any{})
		a.send(client, "Runtime.evaluate", map[string]any{"expression": `(() => { const f = document.createElement('iframe'); f.src = '/child?n=3'; document.body.appendChild(f); return true; })()`})
		attached := a.await("frameAttached", 20*time.Second, func(f plFrame) bool { return f.method == "Page.frameAttached" && f.session == client && f.seq > w0.seq })
		a.await("frameNavigated", 20*time.Second, func(f plFrame) bool {
			return f.method == "Page.frameNavigated" && f.session == client && f.seq > attached.seq
		})
		ev := plConsole(t, a, client, "pl-after-change")
		w1 := a.call(private, "Page.getFrameTree", map[string]any{})
		now := a.snapshot()
		barriers := 0
		for _, f := range now {
			if f.kind == plBarrier && f.seq > w0.seq && f.seq < w1.seq {
				barriers++
			}
		}
		t.Logf("ci-receipt barrier-between W0=%v attached=%v E=%v W1=%v barriers=%d", w0, attached, ev, w1, barriers)
		if barriers == 0 || w1.gen <= w0.gen {
			t.Fatal("a placement change left no barrier between W0 and W1")
		}
		if err := plFence(a.nonce, now, w0, ev, w1); err == nil {
			t.Fatal("a fence across a barrier validated")
		}
		t.Run("E-late", func(t *testing.T) {
			if attached.status == plFresh {
				t.Fatalf("a held frameAttached went out fresh: %v", attached)
			}
			if err := plFence(a.nonce, now, w0, attached, w1); err == nil {
				t.Fatal("a late E validated")
			}
		})
		if err := plStreamValid(a.nonce, now); err != nil {
			t.Fatal(err)
		}
	})
}

func TestCDPPlacementConcealedChild(t *testing.T) {
	e := newPlEnv(t, "seven")
	p := e.open(1)
	_, client, private := e.page(p, e.ordinary+"/host")
	p.send(client, "Runtime.evaluate", map[string]any{"expression": `(() => { const f = document.createElement('iframe'); f.src = ` + jsArgs(e.seven+"/seven-marked") + `; document.body.appendChild(f); return true; })()`})
	time.Sleep(2500 * time.Millisecond)
	tree := p.call(private, "Page.getFrameTree", map[string]any{})
	doc := p.call(private, "DOM.getDocument", map[string]any{"depth": -1, "pierce": true})
	t.Logf("ci-receipt concealed getFrameTree %v %s", tree, plHeadOf(tree.data))
	t.Logf("ci-receipt concealed getDocument %v %s", doc, plHeadOf(doc.data))
	for _, f := range []plFrame{tree, doc} {
		if f.flags&plUnmodified != 0 && f.status == plFresh && !f.err {
			t.Fatalf("a read of a page with a concealed child went out fresh and unmodified: %v", f)
		}
		if bytes.Contains(f.data, []byte("PL_SEVEN_MARKER")) || bytes.Contains(f.data, []byte("seven.protected.test")) {
			t.Fatalf("the concealed child reached the peer: %v", f)
		}
	}
	if err := plStreamValid(p.nonce, p.snapshot()); err != nil {
		t.Fatal(err)
	}
}

func TestCDPPlacementLifecycle(t *testing.T) {
	e := newPlEnv(t, "seven")
	t.Run("detach-replace", func(t *testing.T) {
		p := e.open(1)
		p.t = t
		target, client, _ := e.page(p, e.ordinary+"/host")
		slow := p.send(client, "Runtime.evaluate", map[string]any{"expression": "new Promise(r => setTimeout(() => r(1), 400))", "awaitPromise": true})
		before := p.snapshot()
		genBefore := before[len(before)-1].gen
		p.result("", "Target.detachFromTarget", map[string]any{"sessionId": client}, nil)
		detached := p.await("detachedFromTarget", 20*time.Second, func(f plFrame) bool {
			return f.method == "Target.detachedFromTarget" && bytes.Contains(f.data, []byte(client))
		})
		replaced := plAttach(t, p, target)
		p.result(replaced, "Page.enable", nil, nil)
		p.result(replaced, "Runtime.enable", nil, nil)
		p.result(replaced, "Fetch.enable", map[string]any{"patterns": []any{map[string]any{"urlPattern": "*/fetched*", "requestStage": "Request"}}}, nil)
		plWaitTrue(t, p, replaced, "document.readyState === 'complete'")
		time.Sleep(1500 * time.Millisecond)
		from, _ := plLastSeq(p)
		url := e.ordinary + "/fetched?replaced=1"
		plStartFetch(t, p, replaced, url)
		paused := plAwaitPaused(t, p, replaced, url, from)
		ev := paused.frame
		plAnswerPause(t, p, replaced, paused)
		frames := p.snapshot()
		t.Logf("ci-receipt detach-replace detached=%v replaced-event=%v gen-before=%d", detached, ev, genBefore)
		if detached.status == plFresh {
			t.Fatalf("the detach went out fresh: %v", detached)
		}
		advanced := false
		for _, f := range frames {
			if f.kind == plBarrier && f.seq > detached.seq && f.gen > genBefore {
				advanced = true
			}
			if f.kind == plMessage && f.session == client && f.seq > detached.seq && f.status == plFresh {
				t.Fatalf("a frame for the detached session went out fresh: %v", f)
			}
			if f.kind == plMessage && f.session == replaced && f.hasID && f.id == slow {
				t.Fatalf("the detached session's reply reached its replacement: %v", f)
			}
			if f.kind == plMessage && f.session == replaced && f.method == "Target.attachedToTarget" && f.status == plFresh {
				t.Fatalf("the replacement's announcement went out fresh: %v", f)
			}
		}
		if !advanced {
			t.Fatal("the detach advanced no generation")
		}
		if ev.status != plFresh || ev.gen <= genBefore {
			t.Fatalf("the replacement's ordinary event %v", ev)
		}
		if err := plStreamValid(p.nonce, frames); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("hold-release", func(t *testing.T) {
		p := e.open(1)
		p.t = t
		_, client, _ := e.page(p, e.ordinary+"/host")
		start := p.snapshot()
		last := start[len(start)-1].seq
		p.send(client, "Runtime.evaluate", map[string]any{"expression": `(() => { const f = document.createElement('iframe'); f.src = '/child?n=9'; document.body.appendChild(f); return true; })()`})
		attached := p.await("frameAttached", 20*time.Second, func(f plFrame) bool { return f.method == "Page.frameAttached" && f.session == client && f.seq > last })
		t.Logf("ci-receipt hold-release frameAttached=%v", attached)
		if attached.status == plFresh {
			t.Fatalf("a held child attach went out fresh: %v", attached)
		}
		if err := plStreamValid(p.nonce, p.snapshot()); err != nil {
			t.Fatal(err)
		}
	})
}

func TestCDPPlacementControls(t *testing.T) {
	e := newPlEnv(t, "seven")
	plain := func(t *testing.T, p *plStream) {
		t.Helper()
		if p.placed {
			t.Fatalf("placement honoured: %s", p.s.OpenedPayload())
		}
		keys := []string{}
		for k := range p.opened {
			keys = append(keys, k)
		}
		if len(keys) != 2 || p.opened["product"] == nil || p.opened["protocolVersion"] == nil {
			t.Fatalf("accept fields %v", keys)
		}
		f := p.result("", "Browser.getVersion", nil, nil)
		if f.kind != 0 || f.data[0] != '{' {
			t.Fatalf("a plain stream carried %v", f)
		}
	}
	t.Run("non-negotiated", func(t *testing.T) { plain(t, e.open(nil)) })
	t.Run("unknown-version-2", func(t *testing.T) { plain(t, e.open(2)) })
	t.Run("unknown-version-string", func(t *testing.T) { plain(t, e.open("1")) })
	t.Run("other-peer-origin", func(t *testing.T) {
		o := newPlEnv(t, "other")
		plain(t, o.open(1))
	})
	t.Run("no-peer-origin", func(t *testing.T) {
		o := newPlEnv(t, "")
		plain(t, o.open(1))
	})
	t.Run("local-lease-path", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		c, err := capcdp.OpenLocal(ctx, e.b.endpoint, []string{e.seven}, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = c.Close() }()
		var v struct {
			Product string `json:"product"`
		}
		if err := c.Call(ctx, "", "Browser.getVersion", nil, &v); err != nil || v.Product == "" {
			t.Fatalf("the local path: %v %q", err, v.Product)
		}
	})
	t.Run("closed-OPEN", func(t *testing.T) {
		p := e.open(1)
		p.result("", "Browser.getVersion", nil, nil)
		if err := p.s.CloseWrite(); err != nil {
			t.Fatal(err)
		}
		select {
		case <-p.done:
		case <-time.After(15 * time.Second):
			t.Fatal("a closed OPEN kept its stream")
		}
		q := e.open(1)
		if q.nonce == p.nonce {
			t.Fatal("a new OPEN reused a nonce")
		}
		f := q.result("", "Browser.getVersion", nil, nil)
		if f.nonce != q.nonce || f.seq == 0 {
			t.Fatalf("new OPEN frame %v", f)
		}
	})
}

func plHeadOf(data []byte) string {
	return string(data[:min(len(data), 300)])
}
