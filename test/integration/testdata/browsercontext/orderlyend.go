package cdp

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/link"
	"github.com/coder/websocket"
)

const bcClosed = "slicc: refused: the browser closed its connection before answering"

type bcClient struct {
	in       chan []byte
	pending  []byte
	done     chan struct{}
	stop     sync.Once
	reserved chan struct{}
	failing  bool
	hold     chan struct{}
	held     chan struct{}
	mu       sync.Mutex
	frames   []string
	ended    bool
	reset    string
	late     int
}

func newBCClient() *bcClient {
	return &bcClient{in: make(chan []byte, 8), done: make(chan struct{}), reserved: make(chan struct{}, 64), held: make(chan struct{}, 1)}
}

func (s *bcClient) send(raw string) { s.in <- pageFrame([]byte(raw)) }

func (s *bcClient) Read(p []byte) (int, error) {
	if len(s.pending) == 0 {
		select {
		case b, ok := <-s.in:
			if !ok {
				return 0, io.EOF
			}
			s.pending = b
		case <-s.done:
			return 0, errors.New("stream reset")
		}
	}
	n := copy(p, s.pending)
	s.pending = s.pending[n:]
	return n, nil
}

func (s *bcClient) Write(p []byte) (int, error) {
	s.mu.Lock()
	hold := s.hold
	s.mu.Unlock()
	if hold != nil {
		select {
		case s.held <- struct{}{}:
		default:
		}
		select {
		case <-hold:
		case <-s.done:
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended || s.reset != "" || s.failing {
		s.late++
		return 0, errors.New("stream closed")
	}
	n := int(binary.BigEndian.Uint32(p))
	s.frames = append(s.frames, string(p[4:4+n]))
	return len(p), nil
}

func (s *bcClient) OpenPayload() json.RawMessage { return nil }
func (s *bcClient) Done() <-chan struct{}        { return s.done }
func (s *bcClient) Accept(any) error             { return nil }
func (s *bcClient) TryWrite(p []byte) (bool, error) {
	_, err := s.Write(p)
	return true, err
}
func (s *bcClient) WaitWritable(context.Context, int) error { return nil }
func (s *bcClient) ReserveAllocation(n int, wait bool) *link.Reservation {
	if !wait {
		select {
		case s.reserved <- struct{}{}:
		default:
		}
	}
	return link.ReserveLocal(n)
}

func (s *bcClient) Reset(reason string) error {
	s.mu.Lock()
	if s.reset == "" {
		s.reset = reason
	}
	s.mu.Unlock()
	s.stop.Do(func() { close(s.done) })
	return nil
}

func (s *bcClient) CloseWrite() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ended = true
	return nil
}

func (s *bcClient) seen() ([]string, bool, string, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.frames...), s.ended, s.reset, s.late
}

type bcGate struct {
	net.Conn
	held    bool
	shut    atomic.Bool
	closing chan struct{}
	release chan struct{}
	opened  sync.Once
}

func (c *bcGate) open() { c.opened.Do(func() { close(c.release) }) }

func (c *bcGate) Close() error {
	if c.held && c.shut.CompareAndSwap(false, true) {
		close(c.closing)
		<-c.release
	}
	return c.Conn.Close()
}

type bcUpgrade struct {
	net.Conn
	headers http.Header
}

func (u *bcUpgrade) Header() http.Header { return u.headers }
func (u *bcUpgrade) WriteHeader(status int) {
	_, _ = fmt.Fprintf(u.Conn, "HTTP/1.1 %d %s\r\n", status, http.StatusText(status))
	_ = u.headers.Write(u.Conn)
	_, _ = io.WriteString(u.Conn, "\r\n")
}
func (u *bcUpgrade) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return u.Conn, bufio.NewReadWriter(bufio.NewReader(u.Conn), bufio.NewWriter(u.Conn)), nil
}

type bcTransport struct {
	peer chan *websocket.Conn
	gate *bcGate
}

func (tr bcTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	client, peer := net.Pipe()
	go func() {
		parsed, err := http.ReadRequest(bufio.NewReader(peer))
		if err != nil {
			_ = peer.Close()
			return
		}
		socket, err := websocket.Accept(&bcUpgrade{Conn: peer, headers: http.Header{}}, parsed, nil)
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
	tr.gate.Conn = client
	reply.Body = tr.gate
	return reply, nil
}

type bcRelay struct {
	t         *testing.T
	rl        *relay
	client    *bcClient
	browser   *websocket.Conn
	gate      *bcGate
	toBrowser chan struct{}
	toPage    chan struct{}
	closeIn   sync.Once
}

func bcStart(t *testing.T, w *bcWire, held bool) *bcRelay {
	t.Helper()
	gate := &bcGate{held: held, closing: make(chan struct{}), release: make(chan struct{})}
	transport := bcTransport{peer: make(chan *websocket.Conn, 1), gate: gate}
	socket, _, err := websocket.Dial(t.Context(), "ws://memory.test/browser", &websocket.DialOptions{HTTPClient: &http.Client{Transport: transport}, CompressionMode: websocket.CompressionDisabled})
	if err != nil {
		t.Fatal(err)
	}
	b := &bcRelay{t: t, client: newBCClient(), browser: <-transport.peer, gate: gate, toBrowser: make(chan struct{}), toPage: make(chan struct{})}
	b.rl = &relay{g: w.g, s: b.client, conn: socket, id: "bc", logf: func(string, ...any) {}, reader: &messageReader{reserve: func(n int) *link.Reservation { return link.ReserveLocal(n) }}, parked: map[parkKey][]parkedMessage{}}
	go func() { defer close(b.toBrowser); b.rl.toBrowser() }()
	go func() { defer close(b.toPage); b.rl.toPage() }()
	t.Cleanup(func() {
		b.endInput()
		gate.open()
		_ = b.browser.CloseNow()
		_ = socket.CloseNow()
		_ = b.client.Reset("ECANCELED")
		<-b.toBrowser
		<-b.toPage
		b.rl.reader.release()
	})
	return b
}

func (b *bcRelay) endInput() { b.closeIn.Do(func() { close(b.client.in) }) }

func (b *bcRelay) wait(ch <-chan struct{}, what string) {
	b.t.Helper()
	select {
	case <-ch:
	case <-time.After(10 * time.Second):
		b.t.Fatalf("%s did not happen", what)
	}
}

func (b *bcRelay) privateCall(method string) {
	b.t.Helper()
	ctx, cancel := context.WithTimeout(b.t.Context(), 10*time.Second)
	defer cancel()
	_, data, err := b.browser.Read(ctx)
	if err != nil || !strings.Contains(string(data), `"method":"`+method+`"`) {
		b.t.Fatalf("the browser got %s, %v; want %s", data, err, method)
	}
}

func (b *bcRelay) closeBrowser() chan struct{} {
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		_ = b.browser.Close(websocket.StatusNormalClosure, "")
	}()
	return closed
}

func (b *bcRelay) admitted() {
	b.t.Helper()
	b.client.send(bcCall(10, "Target.createBrowserContext", "", ""))
	b.privateCall("Target.createBrowserContext")
	b.client.send(bcCall(11, "Target.getBrowserContexts", "", bcBrowserSession))
	b.privateCall("Target.getBrowserContexts")
}

func (b *bcRelay) ledgerEmpty(w *bcWire) {
	b.t.Helper()
	w.g.mu.Lock()
	calls, creating := len(w.g.contexts.calls), w.g.contexts.creating
	w.g.mu.Unlock()
	if calls != 0 || creating != 0 {
		b.t.Fatalf("the guard still holds %d context calls (%d creations) after the stream ended", calls, creating)
	}
}

func (b *bcRelay) privateResumeFails(w *bcWire) {
	b.t.Helper()
	w.g.mu.Lock()
	state := &debuggerState{owner: bcPageSession, target: bcPage}
	pause := &debuggerPause{state: state, deadline: time.Now()}
	state.pause = pause
	w.g.debuggers[bcPageSession] = state
	w.g.mu.Unlock()
	b.rl.verifyDebugger(pause)
}

func (b *bcRelay) writeFailed() {
	b.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !b.rl.browserDone.Load() {
		select {
		case <-b.client.done:
			return
		default:
		}
		if time.Now().After(deadline) {
			b.t.Fatal("the write toward the browser never failed")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestBrowserContextOrderlyEndRelay(t *testing.T) {
	writers := []struct {
		name string
		fail func(*bcRelay, *bcWire)
	}{
		{"client-write", func(b *bcRelay, _ *bcWire) {
			b.client.send(bcCall(12, "Browser.getVersion", "", bcBrowserSession))
			b.writeFailed()
		}},
		{"private-resume", (*bcRelay).privateResumeFails},
	}
	for _, writer := range writers {
		for _, c := range []struct {
			name    string
			gone    bool
			failing bool
		}{{"writable", false, false}, {"client-gone", true, false}, {"downstream-write-fails", false, true}} {
			t.Run(writer.name+"-fails-during-browser-close/"+c.name, func(t *testing.T) {
				w := bcNew(t)
				w.browserSession(1)
				b := bcStart(t, w, true)
				b.admitted()
				closed := b.closeBrowser()
				b.wait(b.gate.closing, "the browser reader closing the socket")
				writer.fail(b, w)
				if c.gone {
					_ = b.client.Reset("ECONNRESET: client gone")
				}
				b.client.mu.Lock()
				b.client.failing = c.failing
				b.client.mu.Unlock()
				b.gate.open()
				b.wait(b.toPage, "the browser reader finishing")
				b.wait(closed, "the browser's close handshake")
				frames, ended, reset, _ := b.client.seen()
				switch {
				case c.gone:
					if len(frames) != 0 || ended || reset != "ECONNRESET: client gone" {
						t.Fatalf("a gone client got %q, ended=%v, reset=%q", frames, ended, reset)
					}
				case c.failing:
					if len(frames) != 0 || ended || reset != "ECONNRESET: browser socket closed" {
						t.Fatalf("a failing client got %q, ended=%v, reset=%q; want a reset", frames, ended, reset)
					}
				default:
					want := []string{bcRefusal(10, "", bcClosed), bcRefusal(11, bcBrowserSession, bcClosed)}
					if reset != "" || !ended || len(frames) != 2 || !bcSameJSON(frames[0], want[0]) || !bcSameJSON(frames[1], want[1]) {
						t.Fatalf("the client got %q, ended=%v, reset=%q; want %q and then the end", frames, ended, reset, want)
					}
				}
				if !c.gone {
					b.ledgerEmpty(w)
				}
			})
		}
	}
	t.Run("frame-read-before-the-end-admitted-after-the-drain", func(t *testing.T) {
		w := bcNew(t)
		w.browserSession(1)
		w.g.mu.Lock()
		confirm := &navTarget{target: bcPage, ready: make(chan struct{})}
		w.g.navTargets[bcPage].confirm = confirm
		w.g.mu.Unlock()
		b := bcStart(t, w, false)
		b.client.send(bcCall(10, "Target.createBrowserContext", "", ""))
		b.privateCall("Target.createBrowserContext")
		b.client.send(bcCall(11, "Target.getBrowserContexts", `{"targetId":"`+bcPage+`"}`, ""))
		b.wait(b.client.reserved, "the listing waiting for the page's check")
		b.rl.parkMu.Lock()
		parked := len(b.rl.parked)
		b.rl.parkMu.Unlock()
		if parked != 1 {
			t.Fatalf("%d parked queues, want the listing waiting", parked)
		}
		closed := b.closeBrowser()
		b.wait(b.toPage, "the browser reader finishing")
		b.wait(closed, "the browser's close handshake")
		w.g.mu.Lock()
		confirm.settle(false)
		w.g.mu.Unlock()
		deadline := time.Now().Add(10 * time.Second)
		for {
			b.rl.parkMu.Lock()
			parked = len(b.rl.parked)
			b.rl.parkMu.Unlock()
			if parked == 0 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("the waiting listing was never decided")
			}
			time.Sleep(time.Millisecond)
		}
		frames, ended, reset, late := b.client.seen()
		if reset != "" || !ended || len(frames) != 1 || !bcSameJSON(frames[0], bcRefusal(10, "", bcClosed)) || late != 0 {
			t.Fatalf("the client got %q, ended=%v, reset=%q, %d writes after the end; want the creation's refusal and then the end", frames, ended, reset, late)
		}
		b.ledgerEmpty(w)
		b.endInput()
		b.wait(b.toBrowser, "the client reader finishing")
	})
}

func (b *bcRelay) stallOnCredit() chan struct{} {
	b.t.Helper()
	hold := make(chan struct{})
	b.client.mu.Lock()
	b.client.hold = hold
	b.client.mu.Unlock()
	b.client.send(bcCall(20, "Browser.getVersion", "", bcBrowserSession))
	b.privateCall("Browser.getVersion")
	ctx, cancel := context.WithTimeout(b.t.Context(), 10*time.Second)
	defer cancel()
	if err := b.browser.Write(ctx, websocket.MessageText, []byte(bcAnswer(20, `{"product":"Chrome"}`, bcBrowserSession))); err != nil {
		b.t.Fatal(err)
	}
	b.wait(b.client.held, "the browser reader waiting for client credit")
	_ = b.browser.CloseNow()
	b.client.send(bcCall(21, "Browser.getVersion", "", bcBrowserSession))
	b.writeFailed()
	return hold
}

func TestBrowserContextFailedWriteAbruptClose(t *testing.T) {
	t.Run("client-end-after-the-failure", func(t *testing.T) {
		w := bcNew(t)
		w.browserSession(1)
		b := bcStart(t, w, false)
		hold := b.stallOnCredit()
		b.endInput()
		b.wait(b.toBrowser, "the client reader taking the client's end")
		close(hold)
		b.wait(b.toPage, "the browser reader finishing")
		_, ended, reset, _ := b.client.seen()
		if ended || reset != "ECONNRESET: browser socket closed" {
			t.Fatalf("ended=%v, reset=%q; an abrupt browser close after a failed write wants a reset, not END", ended, reset)
		}
	})
	t.Run("reader-waiting-for-credit", func(t *testing.T) {
		w := bcNew(t)
		w.browserSession(1)
		b := bcStart(t, w, false)
		b.stallOnCredit()
		b.wait(b.client.done, "a reset while the browser reader waits for credit")
		b.wait(b.toPage, "the browser reader finishing after the reset")
		_, ended, reset, _ := b.client.seen()
		if ended || reset != "ECONNRESET: browser socket closed" {
			t.Fatalf("ended=%v, reset=%q; want a reset", ended, reset)
		}
	})
}
