package screen

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"image"
	"image/jpeg"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/link"
	"github.com/ai-ecoverse/slicc-cli/internal/node"
	"github.com/ai-ecoverse/slicc-cli/internal/signal"
	"github.com/pion/webrtc/v4"
)

type lateFrameApp struct {
	mu         sync.Mutex
	safety     *net.UnixConn
	frames     *net.UnixConn
	launch     string
	connection string
	drained    chan lateFrameReplies
	native     chan safety
	granted    chan string
	done       chan struct{}
	reads      chan struct{}
	ageStart   chan chan struct{}
	writes     atomic.Int32
	notices    atomic.Int32
}

type lateFrameOptions struct {
	write      func(net.Conn, any, []byte, time.Duration) error
	authorized func(*Client) func() bool
}

func (a *lateFrameApp) write(fields map[string]any) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	fields["v"] = 1
	fields["launch"] = a.launch
	fields["connection"] = a.connection
	return WriteRecord(a.safety, fields, nil, time.Second) == nil
}

func (a *lateFrameApp) auth(l *net.UnixListener) *net.UnixConn {
	c, e := l.AcceptUnix()
	if e != nil {
		return nil
	}
	_ = c.SetDeadline(time.Now().Add(3 * time.Second))
	var hello map[string]any
	var n [4]byte
	if _, e = io.ReadFull(c, n[:]); e != nil {
		_ = c.Close()
		return nil
	}
	p := make([]byte, int(binary.BigEndian.Uint32(n[:])))
	if _, e = io.ReadFull(c, p); e != nil || json.Unmarshal(p, &hello) != nil {
		_ = c.Close()
		return nil
	}
	hello["serverNonce"] = ID(32)
	hello["connection"] = a.connection
	if writeHello(c, hello) != nil {
		_ = c.Close()
		return nil
	}
	_ = c.SetDeadline(time.Time{})
	return c
}

const lateFrameBarrier = "test-drain"

type lateFrameReplies struct {
	barrier string
	count   int
	first   safety
}

func (a *lateFrameApp) serve(sl, fl *net.UnixListener, authed chan<- struct{}) {
	defer close(a.done)
	a.safety = a.auth(sl)
	if a.safety == nil {
		close(authed)
		return
	}
	a.frames = a.auth(fl)
	close(authed)
	if a.frames == nil {
		return
	}
	seq := uint64(0)
	var replies lateFrameReplies
	for {
		var m safety
		if _, e := ReadRecord(a.safety, &m, 0, time.Second); e != nil {
			return
		}
		switch m.Type {
		case "heartbeat":
			seq++
			if !a.write(map[string]any{"type": "heartbeat", "seq": strconv.FormatUint(seq, 10), "echo": m.Seq}) {
				return
			}
		case "revoke":
			a.native <- m
			if !a.write(map[string]any{"type": "revoked", "request": m.Request, "link": m.Link, "session": m.Session}) {
				return
			}
		case "revoked":
			replies.count++
			if replies.count == 1 {
				replies.first = m
			}
		case lateFrameBarrier:
			replies.barrier = m.Request
			a.drained <- replies
			replies = lateFrameReplies{}
		case "granted":
			a.granted <- m.Request
		}
	}
}

func lateFrameJPEG(t *testing.T) []byte {
	t.Helper()
	var b bytes.Buffer
	if e := jpeg.Encode(&b, image.NewRGBA(image.Rect(0, 0, 2, 2)), nil); e != nil {
		t.Fatal(e)
	}
	return b.Bytes()
}

func lateFrameClient(t *testing.T, o lateFrameOptions) (*Client, *lateFrameApp) {
	t.Helper()
	dir, e := os.MkdirTemp("", "slf-")
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	b := Bootstrap{V: 1, Launch: ID(32), Challenge: ID(32), SafetyPath: filepath.Join(dir, "s"), FramesPath: filepath.Join(dir, "f"), ParentAuditToken: (Peer{}).Encoded()}
	sl, e := net.ListenUnix("unix", &net.UnixAddr{Name: b.SafetyPath, Net: "unix"})
	if e != nil {
		t.Fatal(e)
	}
	fl, e := net.ListenUnix("unix", &net.UnixAddr{Name: b.FramesPath, Net: "unix"})
	if e != nil {
		t.Fatal(e)
	}
	a := &lateFrameApp{reads: make(chan struct{}, 16), ageStart: make(chan chan struct{}, 1), launch: b.Launch, connection: ID(32), drained: make(chan lateFrameReplies, 1), native: make(chan safety, 16), granted: make(chan string, 16), done: make(chan struct{})}
	authed := make(chan struct{})
	go a.serve(sl, fl, authed)
	peer, _ := ParsePeer(b.ParentAuditToken)
	deadline := time.Now().Add(3 * time.Second)
	c := &Client{writeRecord: o.write, verifyGate: make(chan struct{}, 1), authUntil: deadline, bootstrap: b, peer: peer, verify: func(*net.UnixConn, Peer) error { return nil }, write: make(chan safety, 16), stop: make(chan struct{}), sent: "0", received: "0", echoed: "0", ready: make(chan struct{})}
	c.broker = NewBroker(func(string, string, string, string) error { return nil }, nil)
	c.broker.nativeRevoke = func(r Revocation) <-chan struct{} {
		a.notices.Add(1)
		return c.revokeBound(r)
	}
	c.broker.writeFrame = func(conn net.Conn, header any, body []byte, timeout time.Duration) error {
		a.writes.Add(1)
		return WriteRecord(conn, header, body, timeout)
	}
	c.broker.nativeStop = c.stopBound
	c.broker.waitStop = c.waitRevocation
	c.broker.onLinked = c.registerLink
	c.broker.registrationRequired = true
	c.broker.authorized = c.authorized
	if o.authorized != nil {
		c.broker.authorized = o.authorized(c)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		c.Close()
		_ = sl.Close()
		_ = fl.Close()
		<-authed
		if a.safety != nil {
			_ = a.safety.Close()
		}
		if a.frames != nil {
			_ = a.frames.Close()
		}
		<-a.done
	})
	if c.safety, e = c.dial(ctx, b.SafetyPath, "safety", deadline); e != nil {
		t.Fatal(e)
	}
	if c.frames, e = c.dial(ctx, b.FramesPath, "frames", deadline); e != nil {
		t.Fatal(e)
	}
	<-authed
	c.mu.Lock()
	c.health = time.Now()
	c.echoAt = c.health
	c.mu.Unlock()
	go c.writer(ctx)
	go c.reader()
	go c.images(lateFrameReader{privateConn{c.frames}, a})
	select {
	case <-a.reads:
	case <-time.After(time.Second):
		t.Fatal("image reader did not start")
	}
	go c.watchdog(ctx)
	if _, e = c.awaitReady(ctx, deadline); e != nil {
		t.Fatal("native client not ready", e)
	}
	return c, a
}

type lateFrameReader struct {
	net.Conn
	app *lateFrameApp
}

func (r lateFrameReader) SetReadDeadline(d time.Time) error {
	if d.IsZero() {
		r.app.reads <- struct{}{}
	} else {
		select {
		case started := <-r.app.ageStart:
			close(started)
		default:
		}
	}
	return r.Conn.SetReadDeadline(d)
}

func lateFrameGrant(t *testing.T, c *Client, limits Limits) Binding {
	t.Helper()
	b := c.broker
	b.mu.Lock()
	defer b.mu.Unlock()
	b.linkID = ID(16)
	binding := Binding{Link: b.linkID, Session: ID(16), Source: ID(16), GrantEpoch: "1", SourceEpoch: "1", ProtectionEpoch: "1"}
	session := binding.Session
	b.binding = &binding
	b.lastSession = &session
	b.limits = limits
	b.frameSeq = "0"
	b.lastImage = time.Now()
	b.byteAt = time.Now()
	b.generation.Store(&grantGeneration{binding: b.binding})
	b.publishLocked("active")
	return binding
}

func lateFrameHeader(a *lateFrameApp, binding Binding, seq int) Frame {
	return Frame{Type: "frame", V: 1, Binding: binding, Seq: Counter(strconv.Itoa(seq)), Captured: "1", Width: 2, Height: 2, Codec: "jpeg", Launch: a.launch, Connection: a.connection}
}

func lateFrameWrite(a *lateFrameApp, binding Binding, seq int, body []byte) error {
	return WriteRecord(a.frames, lateFrameHeader(a, binding, seq), body, time.Second)
}

func lateFrameSend(t *testing.T, a *lateFrameApp, binding Binding, seq int) {
	t.Helper()
	if e := lateFrameWrite(a, binding, seq, lateFrameJPEG(t)); e != nil {
		t.Fatal("frame send", e)
	}
}

func lateFrameAged(t *testing.T, a *lateFrameApp, header any, body []byte) {
	t.Helper()
	h, e := json.Marshal(header)
	if e != nil {
		t.Fatal(e)
	}
	record := lateFrameRecord(h, body)
	writePart := func(p []byte) {
		t.Helper()
		if e := a.frames.SetWriteDeadline(time.Now().Add(time.Second)); e != nil {
			t.Fatal(e)
		}
		if e := writeFull(a.frames, p); e != nil {
			t.Fatal(e)
		}
	}
	started := make(chan struct{})
	a.ageStart <- started
	writePart(record[:1])
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("image reader never consumed the first length byte")
	}
	<-time.After(700 * time.Millisecond)
	writePart(record[1:])
}

func lateFrameRecord(header, body []byte) []byte {
	p := binary.BigEndian.AppendUint32(nil, uint32(len(header)))
	p = append(p, header...)
	p = binary.BigEndian.AppendUint32(p, uint32(len(body)))
	return append(p, body...)
}

func lateFrameSettled(c *Client, a *lateFrameApp, seq int) bool {
	select {
	case <-a.reads:
		c.broker.mu.Lock()
		defer c.broker.mu.Unlock()
		return c.broker.frameSeq == Counter(strconv.Itoa(seq))
	case <-c.stop:
	case <-time.After(2 * time.Second):
	}
	return false
}

type lateFrameReceipt struct {
	id  string
	ack <-chan struct{}
}

func lateFrameBound(m safety, b Binding) bool {
	return m.Link != nil && *m.Link == b.Link && m.Session != nil && *m.Session == b.Session
}

func lateFrameAck(t *testing.T, c *Client, a *lateFrameApp, b Binding) lateFrameReceipt {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	select {
	case m := <-a.native:
		c.mu.Lock()
		r := lateFrameReceipt{c.revokeID, c.revokeAck}
		c.mu.Unlock()
		if m.Reason != "stopped" || !validID(m.Request, 16) || r.id != m.Request || r.ack == nil || !lateFrameBound(m, b) {
			t.Fatal("native revoke request did not match the binding and acknowledgement")
		}
		if e := c.waitRevocation(ctx, r.ack); e != nil {
			t.Fatal("native revoke not acknowledged", e)
		}
		return r
	case <-a.done:
		t.Fatal("native client closed before the revoke request")
	case <-ctx.Done():
		t.Fatal("no native revoke request for the binding")
	}
	return lateFrameReceipt{}
}

func lateFrameRevoke(t *testing.T, c *Client, a *lateFrameApp, b Binding, request string) lateFrameReceipt {
	t.Helper()
	if !a.write(map[string]any{"type": "revoke", "request": request, "link": b.Link, "session": b.Session, "reason": "stopped"}) {
		t.Fatal("revoke send failed")
	}
	r := lateFrameAck(t, c, a, b)
	barrier := c.base(lateFrameBarrier)
	barrier.Request = request
	if !c.queue(barrier) {
		t.Fatal("could not queue the writer barrier")
	}
	select {
	case replies := <-a.drained:
		echo := replies.first
		if replies.barrier != request || replies.count != 1 || echo.V != 1 || echo.Launch != a.launch || echo.Connection != a.connection || echo.Request != request || !lateFrameBound(echo, b) {
			t.Fatalf("at writer barrier: got %d revoked echoes, want one with the original request, link and session", replies.count)
		}
	case <-a.done:
		t.Fatal("native client closed both lanes instead of confirming the revoke")
	case <-time.After(3 * time.Second):
		t.Fatal("native writer never drained")
	}
	return r
}

func lateFrameAlive(t *testing.T, c *Client) {
	t.Helper()
	select {
	case <-c.stop:
		t.Fatal("a late frame for the revoked binding closed the native lanes")
	default:
	}
	c.broker.mu.Lock()
	restored := c.broker.binding != nil || c.broker.generation.Load().enabled()
	c.broker.mu.Unlock()
	if restored {
		t.Fatal("late frame restored authority")
	}
}

func lateFrameCloses(t *testing.T, c *Client, what string) {
	t.Helper()
	select {
	case <-c.stop:
	case <-time.After(time.Second):
		t.Fatal(what + " kept the native lanes open")
	}
}

func lateFrameRevoked(t *testing.T, c *Client, a *lateFrameApp, limits Limits, frames int) Binding {
	t.Helper()
	binding := lateFrameGrant(t, c, limits)
	for seq := 1; seq <= frames; seq++ {
		lateFrameSend(t, a, binding, seq)
		if !lateFrameSettled(c, a, seq) {
			t.Fatal("frame before the revoke not admitted")
		}
	}
	lateFrameRevoke(t, c, a, binding, ID(16))
	return binding
}

type lateFrameLink struct {
	page *link.Link
	l    *link.Link
}

func lateFrameLinks(t *testing.T, c *Client) lateFrameLink {
	t.Helper()
	api := link.NewAPI(link.APIOptions{Loopback: true})
	pc, e := api.NewPeerConnection(webrtc.Configuration{})
	if e != nil {
		t.Fatal(e)
	}
	page, e := link.New(pc, link.RolePage, link.Options{Hello: link.Hello{Caps: []string{PageCap}}, Handlers: map[string]link.Handler{PageCap: func(s *link.Stream) {
		_ = s.Accept(nil)
		_ = s.CloseWrite()
	}}})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { _ = page.Close() })
	n := node.New(node.Config{})
	c.broker.Register(n)
	offer, e := pc.CreateOffer(nil)
	if e != nil {
		t.Fatal(e)
	}
	gathered := webrtc.GatheringCompletePromise(pc)
	if e = pc.SetLocalDescription(offer); e != nil {
		t.Fatal(e)
	}
	<-gathered
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	links := make(chan *link.Link, 1)
	n.Subscribe(func(event node.Event) {
		if event.Kind == node.EventConnecting {
			links <- event.Link
		}
	})
	conn := &lateFrameSignal{messages: make(chan signal.Message, 1), send: func(_ context.Context, m signal.Message) error {
		if m.T == signal.TypeAnswer {
			return pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: m.SDP})
		}
		if m.T == signal.TypeCandidate && m.Candidate != nil {
			return pc.AddICECandidate(webrtc.ICECandidateInit{Candidate: m.Candidate.Candidate})
		}
		return nil
	}}
	done := make(chan struct{})
	go func() { defer close(done); _ = n.Serve(ctx, conn) }()
	t.Cleanup(func() { cancel(); <-done })
	conn.messages <- signal.Message{T: signal.TypeOffer, Nonce: "late-frame", SDP: pc.LocalDescription().SDP}
	var native *link.Link
	select {
	case native = <-links:
	case <-ctx.Done():
		t.Fatal("no node link")
	}
	t.Cleanup(func() { _ = native.Close() })
	select {
	case <-native.Ready():
	case <-ctx.Done():
		t.Fatal("link not ready")
	}
	return lateFrameLink{page: page, l: native}
}

type lateFrameSignal struct {
	messages chan signal.Message
	send     func(context.Context, signal.Message) error
}

func (c *lateFrameSignal) Recv(ctx context.Context) (signal.Message, error) {
	select {
	case m := <-c.messages:
		return m, nil
	case <-ctx.Done():
		return signal.Message{}, ctx.Err()
	}
}
func (c *lateFrameSignal) Send(ctx context.Context, m signal.Message) error { return c.send(ctx, m) }
func (c *lateFrameSignal) Close() error                                     { return nil }

func lateFrameRealGrant(t *testing.T, c *Client, a *lateFrameApp, epoch string) Binding {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		b := c.broker
		b.mu.Lock()
		id, registered := b.linkID, b.registeredID == b.linkID && b.linkID != ""
		b.mu.Unlock()
		if registered {
			binding := Binding{Link: id, Session: ID(16), Source: ID(16), GrantEpoch: Counter(epoch), SourceEpoch: "1", ProtectionEpoch: "1"}
			request := ID(16)
			if !a.write(map[string]any{"type": "grant", "request": request, "binding": binding, "scope": "window", "limits": DefaultLimits()}) {
				t.Fatal("grant send failed")
			}
			select {
			case got := <-a.granted:
				if got != request {
					t.Fatal("grant reply mismatch")
				}
				return binding
			case <-time.After(3 * time.Second):
				t.Fatal("grant never confirmed")
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("link never registered")
		}
		<-time.After(5 * time.Millisecond)
	}
}

func lateFrameSubscribe(t *testing.T, c *Client, l lateFrameLink, binding Binding) *link.Stream {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s, e := l.page.Open(ctx, Open{Kind: Cap, V: 1, Binding: binding, MaxFPS: 10}, link.OpenOptions{})
	if e != nil {
		t.Fatal("subscribe", e)
	}
	_ = s.CloseWrite()
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for {
		c.broker.mu.Lock()
		ready := c.broker.active != nil && c.broker.streamReady
		c.broker.mu.Unlock()
		if ready {
			return s
		}
		select {
		case <-tick.C:
		case <-ctx.Done():
			t.Fatal("subscriber never became ready")
		}
	}
}

func lateFrameFirst(t *testing.T, c *Client, a *lateFrameApp, s *link.Stream, binding Binding) {
	t.Helper()
	lateFrameSend(t, a, binding, 1)
	got, e := lateFrameReceive(t, s, time.Second)
	if e != nil || got.Seq != "1" || !lateFrameSettled(c, a, 1) || a.writes.Load() != 1 {
		t.Fatalf("ready subscriber's first frame: seq %q, error %v, writes %d", got.Seq, e, a.writes.Load())
	}
}

type lateFrameBounded struct {
	net.Conn
	until time.Time
}

func (c lateFrameBounded) SetReadDeadline(d time.Time) error {
	if d.IsZero() || d.After(c.until) {
		d = c.until
	}
	return c.Conn.SetReadDeadline(d)
}

func lateFrameReceive(t *testing.T, s *link.Stream, wait time.Duration) (Frame, error) {
	t.Helper()
	var got Frame
	_, e := ReadRecord(lateFrameBounded{s.Conn(), time.Now().Add(wait)}, &got, FrameBytes, wait)
	return got, e
}

func lateFrameGatedReply(t *testing.T, seq int) (*Client, *lateFrameApp, func(Binding)) {
	t.Helper()
	request := ID(16)
	binding := make(chan Binding, 1)
	settled := make(chan bool, 1)
	var first sync.Once
	img := lateFrameJPEG(t)
	var c *Client
	var a *lateFrameApp
	write := func(conn net.Conn, header any, body []byte, timeout time.Duration) error {
		if m, ok := header.(safety); ok && m.Type == "revoked" && m.Request == request {
			first.Do(func() {
				b := <-binding
				settled <- lateFrameWrite(a, b, seq, img) == nil && lateFrameSettled(c, a, seq)
			})
		}
		return WriteRecord(conn, header, body, timeout)
	}
	c, a = lateFrameClient(t, lateFrameOptions{write: write})
	return c, a, func(b Binding) {
		t.Helper()
		binding <- b
		lateFrameRevoke(t, c, a, b, request)
		if !<-settled {
			t.Fatal("image reader did not continue after the discarded frame")
		}
		lateFrameAlive(t, c)
	}
}

func TestScreenLateFrameBeforeRevokedReply(t *testing.T) {
	c, a, reply := lateFrameGatedReply(t, 2)
	binding := lateFrameGrant(t, c, DefaultLimits())
	lateFrameSend(t, a, binding, 1)
	if !lateFrameSettled(c, a, 1) {
		t.Fatal("first frame not admitted")
	}
	reply(binding)
}

func TestScreenLateFrameAfterRevokedReply(t *testing.T) {
	c, a := lateFrameClient(t, lateFrameOptions{})
	binding := lateFrameRevoked(t, c, a, DefaultLimits(), 1)
	lateFrameSend(t, a, binding, 2)
	if !lateFrameSettled(c, a, 2) {
		t.Fatal("late frame was not discarded")
	}
	lateFrameAlive(t, c)
}

func TestScreenLateFrameInsideTheFrameDecision(t *testing.T) {
	var armed atomic.Bool
	gated := make(chan bool, 1)
	gate := func(c *Client) func() bool {
		return func() bool {
			if armed.CompareAndSwap(true, false) {
				go c.broker.Revoke("stopped")
				deadline := time.Now().Add(time.Second)
				for c.broker.generation.Load().enabled() && time.Now().Before(deadline) {
					<-time.After(time.Millisecond)
				}
				gated <- !c.broker.generation.Load().enabled()
			}
			return c.authorized()
		}
	}
	c, a := lateFrameClient(t, lateFrameOptions{authorized: gate})
	l := lateFrameLinks(t, c)
	binding := lateFrameRealGrant(t, c, a, "1")
	s := lateFrameSubscribe(t, c, l, binding)
	lateFrameFirst(t, c, a, s, binding)
	const seq = 2
	<-time.After(150 * time.Millisecond)
	armed.Store(true)
	lateFrameSend(t, a, binding, seq)
	if !<-gated {
		t.Fatal("revoke did not invalidate inside the frame decision")
	}
	if !lateFrameSettled(c, a, seq) {
		t.Fatal("frame refused after a revoke inside its decision")
	}
	select {
	case <-a.native:
	case <-time.After(3 * time.Second):
		t.Fatal("native revoke never sent")
	}
	if a.writes.Load() != 1 {
		t.Fatalf("attempted %d record writes, want only the first frame", a.writes.Load())
	}
	lateFrameAlive(t, c)
}

func TestScreenLateFrameAgedAuthorizedNotForwarded(t *testing.T) {
	c, a := lateFrameClient(t, lateFrameOptions{})
	l := lateFrameLinks(t, c)
	binding := lateFrameRealGrant(t, c, a, "1")
	s := lateFrameSubscribe(t, c, l, binding)
	lateFrameFirst(t, c, a, s, binding)
	const seq = 1
	<-time.After(150 * time.Millisecond)
	lateFrameAged(t, a, lateFrameHeader(a, binding, seq+1), lateFrameJPEG(t))
	if !lateFrameSettled(c, a, seq+1) {
		t.Fatal("aged authorized frame not checked")
	}
	<-time.After(150 * time.Millisecond)
	lateFrameSend(t, a, binding, seq+2)
	got, e := lateFrameReceive(t, s, 3*time.Second)
	if e != nil || got.Seq != Counter(strconv.Itoa(seq+2)) {
		t.Fatalf("aged authorized frame forwarded: %v %q", e, got.Seq)
	}
}

func TestScreenLateFrameAfterNewGrantCloses(t *testing.T) {
	c, a := lateFrameClient(t, lateFrameOptions{})
	lateFrameLinks(t, c)
	old := lateFrameRealGrant(t, c, a, "1")
	lateFrameSend(t, a, old, 1)
	if !lateFrameSettled(c, a, 1) {
		t.Fatal("first frame not admitted")
	}
	lateFrameRevoke(t, c, a, old, ID(16))
	lateFrameRealGrant(t, c, a, "2")
	lateFrameSend(t, a, old, 2)
	lateFrameCloses(t, c, "a frame for the old binding after a new grant")
}

func TestScreenLateFrameOverlappingRevokesAndRegrant(t *testing.T) {
	c, a, reply := lateFrameGatedReply(t, 3)
	l := lateFrameLinks(t, c)
	old := lateFrameRealGrant(t, c, a, "1")
	b := c.broker
	delayed := b.invalidate()
	prior := lateFrameRevoke(t, c, a, old, ID(16))
	next := lateFrameRealGrant(t, c, a, "2")
	s := lateFrameSubscribe(t, c, l, next)
	lateFrameFirst(t, c, a, s, next)
	before, notices := b.Snapshot(), a.notices.Load()
	b.finishRevoke("paused", nil, false, delayed)
	b.mu.Lock()
	intact := b.binding != nil && *b.binding == next && b.generation.Load().enabled() && b.active != nil && b.streamReady && b.stateSeq == before.Seq
	b.mu.Unlock()
	if !intact || a.notices.Load() != notices {
		t.Error("finishing the old revoke changed the replacement grant or notified the app")
	}
	b.Revoke("stopped")
	fresh := lateFrameAck(t, c, a, next)
	if fresh.id == prior.id || fresh.ack == prior.ack {
		t.Fatal("replacement grant reused the earlier native revoke or acknowledgement")
	}
	b.mu.Lock()
	detached := !b.generation.Load().enabled() && b.binding == nil && b.active == nil && b.revoked != nil && *b.revoked == next
	b.mu.Unlock()
	if !detached {
		t.Fatal("fresh CLI revoke did not disable, detach and remember the replacement grant")
	}
	lateFrameSend(t, a, next, 2)
	if !lateFrameSettled(c, a, 2) || a.writes.Load() != 1 {
		t.Fatal("late frame between CLI and app revokes was not discarded without output")
	}
	reply(next)
	if a.writes.Load() != 1 {
		t.Fatal("attempted output for the revoked replacement grant")
	}
}

func TestScreenLateFrameForAnotherBindingCloses(t *testing.T) {
	c, a := lateFrameClient(t, lateFrameOptions{})
	binding := lateFrameRevoked(t, c, a, DefaultLimits(), 0)
	other := binding
	other.Session = ID(16)
	lateFrameSend(t, a, other, 1)
	lateFrameCloses(t, c, "a frame for another binding")
}

func TestScreenLateFrameAgedForAnotherBindingCloses(t *testing.T) {
	c, a := lateFrameClient(t, lateFrameOptions{})
	binding := lateFrameRevoked(t, c, a, DefaultLimits(), 0)
	other := binding
	other.Source = ID(16)
	lateFrameAged(t, a, lateFrameHeader(a, other, 1), lateFrameJPEG(t))
	lateFrameCloses(t, c, "an aged frame for another binding")
}

func TestScreenLateFrameAfterConfirmationWindowCloses(t *testing.T) {
	c, a := lateFrameClient(t, lateFrameOptions{})
	binding := lateFrameRevoked(t, c, a, DefaultLimits(), 0)
	c.broker.mu.Lock()
	c.broker.revokedUntil = time.Now()
	c.broker.mu.Unlock()
	lateFrameSend(t, a, binding, 1)
	lateFrameCloses(t, c, "a frame after the window")
}

func TestScreenLateFrameWindowStartsAtFirstInvalidation(t *testing.T) {
	c, a := lateFrameClient(t, lateFrameOptions{})
	binding := lateFrameGrant(t, c, DefaultLimits())
	c.broker.mu.Lock()
	go c.broker.Revoke("stopped")
	deadline := time.Now().Add(time.Second)
	for c.broker.generation.Load().enabled() && time.Now().Before(deadline) {
		<-time.After(time.Millisecond)
	}
	<-time.After(LeaseMillis*time.Millisecond + 100*time.Millisecond)
	c.broker.mu.Unlock()
	select {
	case <-a.native:
	case <-time.After(3 * time.Second):
		t.Fatal("native revoke never sent")
	}
	lateFrameSend(t, a, binding, 1)
	lateFrameCloses(t, c, "a frame 1.5 s after the first invalidation")
}

func TestScreenLateFrameMalformedCloses(t *testing.T) {
	c, a := lateFrameClient(t, lateFrameOptions{})
	binding := lateFrameRevoked(t, c, a, DefaultLimits(), 0)
	body := append(append([]byte{0xff, 0xd8}, make([]byte, 64)...), 0xff, 0xd9)
	if e := lateFrameWrite(a, binding, 1, body); e != nil {
		t.Fatal(e)
	}
	lateFrameCloses(t, c, "a malformed frame")
}

func TestScreenLateFrameCaseVariantKeyCloses(t *testing.T) {
	c, a := lateFrameClient(t, lateFrameOptions{})
	binding := lateFrameRevoked(t, c, a, DefaultLimits(), 0)
	header := map[string]any{"type": "frame", "v": 1, "binding": binding, "FrameSeq": "1", "capturedMonoMs": "1", "width": 2, "height": 2, "codec": "jpeg", "launch": a.launch, "connection": a.connection}
	if e := WriteRecord(a.frames, header, lateFrameJPEG(t), time.Second); e != nil {
		t.Fatal(e)
	}
	lateFrameCloses(t, c, "a frame with a case-variant key")
}

func TestScreenLateFrameHeaderOverLimitCloses(t *testing.T) {
	c, a := lateFrameClient(t, lateFrameOptions{})
	limits := DefaultLimits()
	limits.HeaderBytes = 256
	binding := lateFrameRevoked(t, c, a, limits, 0)
	lateFrameSend(t, a, binding, 1)
	lateFrameCloses(t, c, "a header over the grant's headerBytes")
}

func lateFramePaddedHeader(t *testing.T, over int) (*Client, *lateFrameApp) {
	t.Helper()
	c, a := lateFrameClient(t, lateFrameOptions{})
	limits := DefaultLimits()
	limits.HeaderBytes = 512
	binding := lateFrameRevoked(t, c, a, limits, 0)
	h, e := json.Marshal(lateFrameHeader(a, binding, 1))
	if e != nil || len(h)+2 > limits.HeaderBytes {
		t.Fatalf("unexpected compact header: %d bytes, %v", len(h), e)
	}
	h = append([]byte{'\t'}, h...)
	h = append(h, bytes.Repeat([]byte{' '}, limits.HeaderBytes+over-len(h))...)
	if e := writeFull(a.frames, lateFrameRecord(h, lateFrameJPEG(t))); e != nil {
		t.Fatal(e)
	}
	return c, a
}

func TestScreenLateFrameWireHeaderAtLimit(t *testing.T) {
	c, a := lateFramePaddedHeader(t, 0)
	if !lateFrameSettled(c, a, 1) {
		t.Fatal("padded wire header exactly at headerBytes was not discarded")
	}
	lateFrameAlive(t, c)
}

func TestScreenLateFrameWireHeaderOneOverCloses(t *testing.T) {
	c, _ := lateFramePaddedHeader(t, 1)
	lateFrameCloses(t, c, "padded wire header one byte over headerBytes")
}

func TestScreenLateFrameBodyOverLimitCloses(t *testing.T) {
	c, a := lateFrameClient(t, lateFrameOptions{})
	limits := DefaultLimits()
	limits.FrameBytes = 256
	binding := lateFrameRevoked(t, c, a, limits, 0)
	lateFrameSend(t, a, binding, 1)
	lateFrameCloses(t, c, "a body over the grant's frameBytes")
}

func TestScreenLateFrameReplayCloses(t *testing.T) {
	c, a := lateFrameClient(t, lateFrameOptions{})
	binding := lateFrameRevoked(t, c, a, DefaultLimits(), 2)
	lateFrameSend(t, a, binding, 2)
	lateFrameCloses(t, c, "a replayed frame sequence")
}
