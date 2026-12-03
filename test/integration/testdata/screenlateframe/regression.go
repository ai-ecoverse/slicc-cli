package screen

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/link"
	"github.com/ai-ecoverse/slicc-cli/internal/node"
	"github.com/ai-ecoverse/slicc-cli/internal/signal"
	"github.com/pion/ice/v4"
	"github.com/pion/logging"
	"github.com/pion/transport/v5/vnet"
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
	frame      func(*frameConn, func() error) error
	audit      func(string) error
}

func (a *lateFrameApp) write(fields map[string]any) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	fields["v"] = 1
	fields["launch"] = a.launch
	fields["connection"] = a.connection
	return WriteRecord(a.safety, fields, nil, time.Second) == nil
}

const lateFrameBarrier = "test-drain"

type lateFrameReplies struct {
	barrier string
	count   int
	first   safety
}

func (a *lateFrameApp) serve() {
	defer close(a.done)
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

func lateFramePair(t *testing.T) (*net.UnixConn, *net.UnixConn) {
	t.Helper()
	fds, e := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if e != nil {
		t.Fatal(e)
	}
	end := func(fd int) *net.UnixConn {
		f := os.NewFile(uintptr(fd), "late-frame")
		defer func() { _ = f.Close() }()
		c, e := net.FileConn(f)
		if e != nil {
			t.Fatal(e)
		}
		return c.(*net.UnixConn)
	}
	return end(fds[0]), end(fds[1])
}

func lateFrameClient(t *testing.T, o lateFrameOptions) (*Client, *lateFrameApp) {
	t.Helper()
	b := Bootstrap{V: 1, Launch: ID(32), Challenge: ID(32), ParentAuditToken: (Peer{}).Encoded()}
	a := &lateFrameApp{reads: make(chan struct{}, 16), ageStart: make(chan chan struct{}, 1), launch: b.Launch, connection: ID(32), drained: make(chan lateFrameReplies, 1), native: make(chan safety, 16), granted: make(chan string, 16), done: make(chan struct{})}
	peer, _ := ParsePeer(b.ParentAuditToken)
	deadline := time.Now().Add(3 * time.Second)
	c := &Client{writeRecord: o.write, verifyGate: make(chan struct{}, 1), authUntil: deadline, bootstrap: b, peer: peer, verify: func(*net.UnixConn, Peer) error { return nil }, write: make(chan safety, 16), stop: make(chan struct{}), sent: "0", received: "0", echoed: "0", ready: make(chan struct{}), connection: a.connection}
	c.safety, a.safety = lateFramePair(t)
	c.frames, a.frames = lateFramePair(t)
	go a.serve()
	c.broker = NewBroker(func(event, _, _, _ string) error {
		if o.audit != nil {
			return o.audit(event)
		}
		return nil
	}, nil)
	c.broker.nativeRevoke = func(r Revocation) <-chan struct{} {
		a.notices.Add(1)
		return c.revokeBound(r)
	}
	c.broker.writeFrame = func(conn net.Conn, header any, body []byte, timeout time.Duration) error {
		a.writes.Add(1)
		write := func() error { return WriteRecord(conn, header, body, timeout) }
		if o.frame != nil {
			return o.frame(conn.(*frameConn), write)
		}
		return write()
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
		_ = a.safety.Close()
		_ = a.frames.Close()
		<-a.done
	})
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
	if _, e := c.awaitReady(ctx, deadline); e != nil {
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
	lateFramePastHold(time.Now())
	writePart(record[1:])
}

const lateFrameHoldBound = 500 * time.Millisecond

func lateFramePastHold(read time.Time) {
	<-time.After(time.Until(read.Add(lateFrameHoldBound)) + time.Millisecond)
}

func lateFrameNextSlot(c *Client) {
	c.broker.mu.Lock()
	next := c.broker.frameAt.Add(time.Second / time.Duration(c.broker.fps))
	c.broker.mu.Unlock()
	<-time.After(time.Until(next))
}

func lateFrameLanes(c *Client) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return fmt.Sprintf("native lanes closed %v, last heartbeat %v ago", lateFrameClosed(c.stop), time.Since(c.health).Round(time.Millisecond))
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

type lateFrameNet struct {
	net  *vnet.Net
	hold *lateFrameSCTP
}

type lateFrameSCTP struct {
	armed   atomic.Bool
	held    chan struct{}
	release chan struct{}
	once    sync.Once
}

func newLateFrameSCTP() *lateFrameSCTP {
	return &lateFrameSCTP{held: make(chan struct{}), release: make(chan struct{})}
}

func (h *lateFrameSCTP) Release() { h.once.Do(func() { close(h.release) }) }

func (h *lateFrameSCTP) NewLogger(scope string) logging.LeveledLogger {
	return lateFrameLogger{h, scope}
}

type lateFrameLogger struct {
	h     *lateFrameSCTP
	scope string
}

func (l lateFrameLogger) Tracef(format string, _ ...any) {
	if l.scope == "sctp" && (strings.HasPrefix(format, "[%s] SACK") || strings.HasPrefix(format, "[%s] DATA")) && l.h.armed.CompareAndSwap(true, false) {
		close(l.h.held)
		<-l.h.release
	}
}
func (lateFrameLogger) Trace(string)          {}
func (lateFrameLogger) Debug(string)          {}
func (lateFrameLogger) Debugf(string, ...any) {}
func (lateFrameLogger) Info(string)           {}
func (lateFrameLogger) Infof(string, ...any)  {}
func (lateFrameLogger) Warn(string)           {}
func (lateFrameLogger) Warnf(string, ...any)  {}
func (lateFrameLogger) Error(string)          {}
func (lateFrameLogger) Errorf(string, ...any) {}

func (n lateFrameNet) NewPeerConnection(cfg webrtc.Configuration) (*webrtc.PeerConnection, error) {
	se := webrtc.SettingEngine{}
	se.SetNet(n.net)
	se.SetICEMulticastDNSMode(ice.MulticastDNSModeDisabled)
	se.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4})
	se.SetSCTPMaxReceiveBufferSize(link.ReceiveBuffer)
	se.LoggerFactory = link.PionLoggerFactory(nil)
	if n.hold != nil {
		se.LoggerFactory = n.hold
	}
	return webrtc.NewAPI(webrtc.WithSettingEngine(se)).NewPeerConnection(cfg)
}

func lateFrameLinks(t *testing.T, c *Client) lateFrameLink {
	t.Helper()
	return lateFrameLinksHeld(t, c, nil)
}

func lateFrameLinksHeld(t *testing.T, c *Client, hold *lateFrameSCTP) lateFrameLink {
	t.Helper()
	router, e := vnet.NewRouter(&vnet.RouterConfig{CIDR: "10.38.0.0/24", LoggerFactory: link.PionLoggerFactory(nil)})
	if e != nil {
		t.Fatal(e)
	}
	nets := [2]*vnet.Net{}
	for i := range nets {
		if nets[i], e = vnet.NewNet(&vnet.NetConfig{StaticIPs: []string{"10.38.0." + strconv.Itoa(i+2)}}); e != nil {
			t.Fatal(e)
		}
		if e = router.AddNet(nets[i]); e != nil {
			t.Fatal(e)
		}
	}
	if e = router.Start(); e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { _ = router.Stop() })
	pc, e := lateFrameNet{nets[0], nil}.NewPeerConnection(webrtc.Configuration{})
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
	send := func(_ context.Context, m signal.Message) error {
		if m.T == signal.TypeAnswer {
			return pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: m.SDP})
		}
		if m.T == signal.TypeCandidate && m.Candidate != nil {
			return pc.AddICECandidate(webrtc.ICECandidateInit{Candidate: m.Candidate.Candidate})
		}
		return nil
	}
	native, e := link.Answer(ctx, lateFrameNet{nets[1], hold}, signal.Message{T: signal.TypeOffer, Nonce: "late-frame", SDP: pc.LocalDescription().SDP}, send, n.Options())
	if e != nil {
		t.Fatal("answer", e)
	}
	t.Cleanup(func() { _ = native.Close() })
	c.broker.Attach(native)
	select {
	case <-native.Ready():
	case <-native.Done():
		t.Fatal("node link closed before it was ready: ", native.Err())
	case <-page.Done():
		t.Fatal("page link closed before it was ready: ", page.Err())
	case <-ctx.Done():
		t.Fatal("link not ready: node ", native.Err(), ", page ", page.Err(), ", ICE ", pc.ICEConnectionState())
	}
	go c.registerLink(native)
	return lateFrameLink{page: page, l: native}
}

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
	lease := lateFrameLease(c)
	lateFrameAged(t, a, lateFrameHeader(a, binding, seq+1), lateFrameJPEG(t))
	if !lateFrameSettled(c, a, seq+1) {
		t.Fatal("aged authorized frame not checked: " + lateFrameLanes(c))
	}
	if lateFrameLease(c) != lease {
		t.Fatal("aged authorized frame renewed the image lease")
	}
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

type lateFrameAccept struct {
	c        *Client
	gate     int
	commits  int
	entered  chan bool
	returned chan struct{}
	late     atomic.Int64
	done     chan struct{}
}

func (g *lateFrameAccept) ScreenBufferRoom(int) bool { return true }
func (g *lateFrameAccept) Done() <-chan struct{}     { return g.done }
func (g *lateFrameAccept) TryWriteCommit(p []byte, commit func() error) (bool, error) {
	after := lateFrameClosed(g.returned)
	if e := commit(); e != nil {
		return false, e
	}
	if after {
		g.late.Add(int64(len(p)))
	}
	g.commits++
	if g.commits == g.gate {
		g.revoke()
	}
	return true, nil
}

func lateFrameClosed(c <-chan struct{}) bool {
	select {
	case <-c:
		return true
	default:
		return false
	}
}

func (g *lateFrameAccept) revoke() {
	b := g.c.broker
	go func() {
		g.c.broker.Revoke("stopped")
		close(g.returned)
	}()
	deadline := time.Now().Add(time.Second)
	for b.generation.Load().enabled() && time.Now().Before(deadline) {
		<-time.After(time.Millisecond)
	}
	g.entered <- !b.generation.Load().enabled()
	fenced := time.After(300 * time.Millisecond)
	for {
		if b.mu.TryLock() {
			b.mu.Unlock()
			select {
			case <-g.returned:
			case <-time.After(3 * time.Second):
			}
			g.acknowledged()
			return
		}
		select {
		case <-g.returned:
			g.acknowledged()
			return
		case <-fenced:
			return
		case <-time.After(time.Millisecond):
		}
	}
}

func (g *lateFrameAccept) acknowledged() {
	c := g.c
	c.mu.Lock()
	ack := c.revokeAck
	c.mu.Unlock()
	if ack == nil {
		return
	}
	select {
	case <-ack:
	case <-time.After(time.Second):
	}
}

func lateFrameFenced(t *testing.T, gate int) {
	t.Helper()
	g := &lateFrameAccept{gate: gate, entered: make(chan bool, 1), returned: make(chan struct{}), done: make(chan struct{})}
	var armed atomic.Bool
	c, a := lateFrameClient(t, lateFrameOptions{frame: func(conn *frameConn, write func() error) error {
		if armed.CompareAndSwap(true, false) {
			conn.s = g
		}
		return write()
	}})
	g.c = c
	l := lateFrameLinks(t, c)
	binding := lateFrameRealGrant(t, c, a, "1")
	s := lateFrameSubscribe(t, c, l, binding)
	lateFrameFirst(t, c, a, s, binding)
	<-time.After(150 * time.Millisecond)
	armed.Store(true)
	lateFrameSend(t, a, binding, 2)
	select {
	case ok := <-g.entered:
		if !ok {
			t.Fatal("revoke did not invalidate between the commit and the enqueue")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("forwarded frame never reached the gated chunk")
	}
	if !lateFrameSettled(c, a, 2) {
		t.Fatal("image reader did not continue after the revoked frame")
	}
	select {
	case <-g.returned:
	case <-time.After(3 * time.Second):
		t.Fatal("revoke never returned")
	}
	if n := g.late.Load(); n != 0 || g.commits != gate {
		t.Fatalf("after Revoke returned: %d bytes accepted, %d chunks committed, want 0 bytes and %d chunks", n, g.commits, gate)
	}
}

func TestScreenLateFrameRevokeBeforeEnqueueAdmitsNothing(t *testing.T) { lateFrameFenced(t, 1) }

func TestScreenLateFrameRevokeBeforeLaterChunkAdmitsNothing(t *testing.T) { lateFrameFenced(t, 3) }

func TestScreenLateFrameHeldAtLockNotForwarded(t *testing.T) {
	c, a := lateFrameClient(t, lateFrameOptions{})
	l := lateFrameLinks(t, c)
	binding := lateFrameRealGrant(t, c, a, "1")
	s := lateFrameSubscribe(t, c, l, binding)
	lateFrameFirst(t, c, a, s, binding)
	started := make(chan struct{})
	a.ageStart <- started
	c.broker.mu.Lock()
	if e := lateFrameWrite(a, binding, 2, lateFrameJPEG(t)); e != nil {
		c.broker.mu.Unlock()
		t.Fatal("frame send", e)
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		c.broker.mu.Unlock()
		t.Fatal("image reader never consumed the first length byte")
	}
	lateFramePastHold(time.Now())
	lease := c.broker.lastImage
	c.broker.mu.Unlock()
	if !lateFrameSettled(c, a, 2) {
		t.Fatal("frame held at the broker lock not checked: " + lateFrameLanes(c))
	}
	if lateFrameLease(c) != lease {
		t.Fatal("frame held at the broker lock renewed the image lease")
	}
	lateFrameSend(t, a, binding, 3)
	got, e := lateFrameReceive(t, s, 3*time.Second)
	if e != nil || got.Seq != "3" {
		t.Fatalf("frame held at the broker lock forwarded: %v %q", e, got.Seq)
	}
}

func lateFrameLease(c *Client) time.Time {
	c.broker.mu.Lock()
	defer c.broker.mu.Unlock()
	return c.broker.lastImage
}

type lateFrameRoom struct {
	frameSink
	until time.Time
}

func (r lateFrameRoom) ScreenBufferRoom(n int) bool {
	return time.Now().After(r.until) && r.frameSink.ScreenBufferRoom(n)
}

func TestScreenLateFrameHeldForBufferRoomNotForwarded(t *testing.T) {
	var armed atomic.Bool
	c, a := lateFrameClient(t, lateFrameOptions{frame: func(conn *frameConn, write func() error) error {
		if armed.CompareAndSwap(true, false) {
			conn.s = lateFrameRoom{conn.s, time.Now().Add(lateFrameHoldBound)}
		}
		return write()
	}})
	l := lateFrameLinks(t, c)
	binding := lateFrameRealGrant(t, c, a, "1")
	s := lateFrameSubscribe(t, c, l, binding)
	lateFrameFirst(t, c, a, s, binding)
	<-time.After(150 * time.Millisecond)
	armed.Store(true)
	lateFrameSend(t, a, binding, 2)
	if !lateFrameSettled(c, a, 2) || a.writes.Load() != 2 {
		t.Fatalf("frame held for buffer room not checked: %d record writes, %s", a.writes.Load(), lateFrameLanes(c))
	}
	lateFrameSend(t, a, binding, 3)
	got, e := lateFrameReceive(t, s, 3*time.Second)
	if e != nil || got.Seq != "3" {
		t.Fatalf("frame held for buffer room forwarded or stream reset: %v %q", e, got.Seq)
	}
}

func lateFrameActive(c *Client) (*link.Stream, *grantGeneration) {
	c.broker.mu.Lock()
	defer c.broker.mu.Unlock()
	return c.broker.active, c.broker.generation.Load()
}

func TestScreenLateFrameHeldWithoutCreditStalls(t *testing.T) {
	c, a := lateFrameClient(t, lateFrameOptions{})
	l := lateFrameLinks(t, c)
	binding := lateFrameRealGrant(t, c, a, "1")
	s := lateFrameSubscribe(t, c, l, binding)
	lateFrameFirst(t, c, a, s, binding)
	native, generation := lateFrameActive(c)
	fill := make([]byte, link.Window-2)
	until := time.Now().Add(2 * time.Second)
	for {
		ok, e := native.TryWrite(fill)
		if e != nil {
			t.Fatal(e)
		}
		if ok {
			break
		}
		if time.Now().After(until) {
			t.Fatal("credit for the first frame never returned")
		}
		<-time.After(time.Millisecond)
	}
	conn := func(age, wait time.Duration) *frameConn {
		now := time.Now()
		return &frameConn{s: native, b: c.broker, generation: generation, started: now.Add(-age), deadline: now.Add(wait)}
	}
	if _, e := conn(time.Second, 200*time.Millisecond).Write(make([]byte, 4)); !errors.Is(e, os.ErrDeadlineExceeded) {
		t.Fatalf("held frame without credit: %v, want the stall deadline", e)
	}
	_ = s.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, e := io.ReadFull(s, fill); e != nil {
		t.Fatal(e)
	}
	if _, e := conn(time.Second, 2*time.Second).Write(make([]byte, 4)); !errors.Is(e, errHeld) {
		t.Fatalf("held frame once credit returned: %v, want it dropped unsent", e)
	}
	fresh := []byte{1, 2, 3, 4}
	if _, e := conn(0, 2*time.Second).Write(fresh); e != nil {
		t.Fatal("fresh frame", e)
	}
	got := make([]byte, len(fresh))
	_ = s.SetReadDeadline(time.Now().Add(time.Second))
	if _, e := io.ReadFull(s, got); e != nil || !bytes.Equal(got, fresh) {
		t.Fatalf("subscriber read %v, %v; want only the fresh bytes", got, e)
	}
}

func TestScreenLateFrameHeldAtStreamLockNotForwarded(t *testing.T) {
	c, a := lateFrameClient(t, lateFrameOptions{})
	l := lateFrameLinks(t, c)
	binding := lateFrameRealGrant(t, c, a, "1")
	s := lateFrameSubscribe(t, c, l, binding)
	lateFrameFirst(t, c, a, s, binding)
	<-time.After(150 * time.Millisecond)
	native, _ := lateFrameActive(c)
	started := make(chan struct{})
	a.ageStart <- started
	release := native.LateFrameHold()
	if e := lateFrameWrite(a, binding, 2, lateFrameJPEG(t)); e != nil {
		release()
		t.Fatal("frame send", e)
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		release()
		t.Fatal("image reader never consumed the first length byte")
	}
	lateFramePastHold(time.Now())
	release()
	if !lateFrameSettled(c, a, 2) || a.writes.Load() != 2 {
		t.Fatalf("frame held at the stream lock not checked: %d record writes, %s", a.writes.Load(), lateFrameLanes(c))
	}
	lateFrameNextSlot(c)
	lateFrameSend(t, a, binding, 3)
	got, e := lateFrameReceive(t, s, 3*time.Second)
	if e != nil || got.Seq != "3" {
		t.Fatalf("frame held at the stream lock started late or reset the stream: %v %q", e, got.Seq)
	}
}

type lateFrameEntered struct {
	frameSink
	entered chan struct{}
	once    *sync.Once
}

func (s lateFrameEntered) TryWriteCommit(p []byte, commit func() error) (bool, error) {
	s.once.Do(func() { close(s.entered) })
	return s.frameSink.TryWriteCommit(p, commit)
}

func TestScreenLateFrameRevokeNotBlockedByStreamLock(t *testing.T) {
	entered := make(chan struct{})
	var armed atomic.Bool
	c, a := lateFrameClient(t, lateFrameOptions{frame: func(conn *frameConn, write func() error) error {
		if armed.CompareAndSwap(true, false) {
			conn.s = lateFrameEntered{conn.s, entered, &sync.Once{}}
		}
		return write()
	}})
	l := lateFrameLinks(t, c)
	binding := lateFrameRealGrant(t, c, a, "1")
	s := lateFrameSubscribe(t, c, l, binding)
	lateFrameFirst(t, c, a, s, binding)
	<-time.After(150 * time.Millisecond)
	native, _ := lateFrameActive(c)
	var once sync.Once
	hold := native.LateFrameHold()
	release := func() { once.Do(hold) }
	defer release()
	time.AfterFunc(700*time.Millisecond, release)
	armed.Store(true)
	lateFrameSend(t, a, binding, 2)
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("frame never reached the enqueue")
	}
	<-time.After(20 * time.Millisecond)
	start := time.Now()
	c.broker.Revoke("stopped")
	if took := time.Since(start); took > 300*time.Millisecond {
		t.Fatalf("revoke waited %v for a busy stream lock", took)
	}
}

func TestScreenLateFrameStalledWriterKeepsReplacement(t *testing.T) {
	held := make(chan bool, 1)
	release := make(chan struct{})
	var armed atomic.Bool
	c, a := lateFrameClient(t, lateFrameOptions{frame: func(conn *frameConn, write func() error) error {
		if !armed.CompareAndSwap(true, false) {
			return write()
		}
		conn.s = lateFrameRoom{conn.s, time.Now().Add(time.Hour)}
		conn.deadline = time.Now().Add(100 * time.Millisecond)
		e := write()
		held <- errors.Is(e, os.ErrDeadlineExceeded)
		<-release
		return e
	}})
	l := lateFrameLinks(t, c)
	old := lateFrameRealGrant(t, c, a, "1")
	s := lateFrameSubscribe(t, c, l, old)
	lateFrameFirst(t, c, a, s, old)
	<-time.After(150 * time.Millisecond)
	armed.Store(true)
	lateFrameSend(t, a, old, 2)
	select {
	case ok := <-held:
		if !ok {
			close(release)
			t.Fatal("writer did not miss its send deadline")
		}
	case <-time.After(3 * time.Second):
		close(release)
		t.Fatal("writer never finished")
	}
	c.broker.Revoke("stopped")
	lateFrameAck(t, c, a, old)
	next := lateFrameRealGrant(t, c, a, "2")
	close(release)
	select {
	case <-a.reads:
	case <-time.After(2 * time.Second):
		t.Fatal("image reader did not continue after the stalled writer")
	}
	b := c.broker
	b.mu.Lock()
	kept := b.binding != nil && *b.binding == next && b.generation.Load().enabled() && b.state.Reason == "active"
	b.mu.Unlock()
	if !kept {
		t.Fatal("the old grant's stalled writer revoked the replacement grant")
	}
}

type lateFrameWatch struct {
	frameSink
	until     func() bool
	expire    func()
	drain     func() bool
	admitted  chan struct{}
	sent      atomic.Int32
	commits   atomic.Int32
	late      atomic.Int32
	tried     atomic.Int32
	undrained atomic.Bool
	once      sync.Once
}

func (w *lateFrameWatch) TryWriteCommit(p []byte, commit func() error) (bool, error) {
	if w.drain != nil && w.commits.Load() > 0 && !w.drain() {
		w.undrained.Store(true)
	}
	ok, e := w.frameSink.TryWriteCommit(p, func() error {
		after := w.until()
		e := commit()
		if after {
			w.tried.Add(1)
		}
		if e == nil {
			w.commits.Add(1)
			if after {
				w.late.Add(1)
			}
			w.once.Do(func() {
				if w.expire != nil {
					w.expire()
				}
				close(w.admitted)
			})
		}
		return e
	})
	if ok {
		w.sent.Add(1)
	}
	return ok, e
}

type lateFrameHeldLink struct {
	c    *Client
	a    *lateFrameApp
	s    *link.Stream
	b    Binding
	hold *lateFrameSCTP
	hook atomic.Pointer[func(*frameConn)]
}

func lateFrameHeldSetup(t *testing.T) *lateFrameHeldLink {
	t.Helper()
	h := &lateFrameHeldLink{hold: newLateFrameSCTP()}
	h.c, h.a = lateFrameClient(t, lateFrameOptions{frame: func(conn *frameConn, write func() error) error {
		if f := h.hook.Swap(nil); f != nil {
			(*f)(conn)
		}
		return write()
	}})
	l := lateFrameLinksHeld(t, h.c, h.hold)
	t.Cleanup(h.hold.Release)
	h.b = lateFrameRealGrant(t, h.c, h.a, "1")
	h.s = lateFrameSubscribe(t, h.c, l, h.b)
	lateFrameFirst(t, h.c, h.a, h.s, h.b)
	return h
}

func (h *lateFrameHeldLink) engage(t *testing.T) {
	t.Helper()
	<-time.After(150 * time.Millisecond)
	img := lateFrameJPEG(t)
	if e := lateFrameWrite(h.a, h.b, 2, img); e != nil {
		t.Fatal("frame send", e)
	}
	if !lateFrameSettled(h.c, h.a, 2) {
		t.Fatal("second frame not admitted")
	}
	forwarded := lateFrameHeader(h.a, h.b, 2)
	forwarded.Launch, forwarded.Connection = "", ""
	header, e := json.Marshal(forwarded)
	if e != nil {
		t.Fatal(e)
	}
	until := time.Now().Add(3 * time.Second)
	for h.s.LateFrameBuffered() < len(lateFrameRecord(header, img)) {
		if time.Now().After(until) {
			t.Fatal("the subscriber never received the second frame")
		}
		<-time.After(time.Millisecond)
	}
	h.hold.armed.Store(true)
	got, e := lateFrameReceive(t, h.s, 2*time.Second)
	if e != nil || got.Seq != "2" {
		t.Fatalf("second frame: %v %q", e, got.Seq)
	}
	select {
	case <-h.hold.held:
	case <-time.After(3 * time.Second):
		t.Fatal("the SCTP association lock was never held")
	}
}

func (h *lateFrameHeldLink) watch(t *testing.T, until func() bool, expire func(*frameConn)) *lateFrameWatch {
	t.Helper()
	w := &lateFrameWatch{until: until, admitted: make(chan struct{})}
	f := func(conn *frameConn) {
		w.frameSink = conn.s
		conn.s = w
		if native, ok := w.frameSink.(*link.Stream); ok && expire != nil {
			w.expire = func() { expire(conn) }
			w.drain = func() bool { return lateFrameCredited(native, h.s) }
		}
	}
	h.hook.Store(&f)
	<-time.After(150 * time.Millisecond)
	lateFrameSend(t, h.a, h.b, 3)
	select {
	case <-w.admitted:
	case <-time.After(2 * time.Second):
		t.Fatal("third frame's first chunk was never admitted")
	}
	<-time.After(50 * time.Millisecond)
	if w.sent.Load() != 0 {
		t.Fatal("the admitted chunk was not held below slicc by the SCTP lock")
	}
	return w
}

func lateFrameCredited(native, sub *link.Stream) bool {
	until := time.Now().Add(3 * time.Second)
	for native.LateFrameOutstanding() != sub.LateFrameBuffered() {
		if time.Now().After(until) {
			return false
		}
		<-time.After(time.Millisecond)
	}
	return true
}

func lateFrameTail(t *testing.T, s *link.Stream) (int, string) {
	t.Helper()
	_ = s.SetReadDeadline(time.Now().Add(3 * time.Second))
	total := 0
	var p [64]byte
	for {
		n, e := s.Read(p[:])
		total += n
		if e != nil {
			var reset *link.ResetError
			if !errors.As(e, &reset) || !reset.Remote {
				t.Fatal("subscriber stream was not reset by the node", e)
			}
			return total, reset.Code
		}
	}
}

func TestScreenLateFrameSCTPLockRevokeAdmitsNothing(t *testing.T) {
	h := lateFrameHeldSetup(t)
	h.engage(t)
	returned := make(chan struct{})
	w := h.watch(t, func() bool { return lateFrameClosed(returned) }, nil)
	done := make(chan time.Duration, 1)
	start := time.Now()
	go func() {
		h.c.broker.Revoke("stopped")
		close(returned)
		done <- time.Since(start)
	}()
	var took time.Duration
	select {
	case took = <-done:
		<-time.After(100 * time.Millisecond)
		h.hold.Release()
	case <-time.After(time.Second):
		h.hold.Release()
		took = <-done
	}
	if took > 100*time.Millisecond {
		t.Fatalf("revoke waited %v behind the SCTP lock", took)
	}
	if !lateFrameSettled(h.c, h.a, 3) {
		t.Fatal("image reader did not continue after the revoke")
	}
	if w.late.Load() != 0 || w.commits.Load() != 1 {
		t.Fatalf("admitted %d chunks after Revoke returned, %d in all; want 0 and 1", w.late.Load(), w.commits.Load())
	}
	if n, code := lateFrameTail(t, h.s); n > 4 || code != "EACCES" {
		t.Fatalf("subscriber received %d bytes of the third frame and RESET %s, want at most its 4-byte prefix and EACCES", n, code)
	}
}

func TestScreenLateFrameSCTPLockPastDeadlineNotAdmitted(t *testing.T) {
	h := lateFrameHeldSetup(t)
	h.engage(t)
	var deadline time.Time
	w := h.watch(t, func() bool { return !deadline.IsZero() && time.Now().After(deadline) }, func(conn *frameConn) {
		deadline = time.Now()
		conn.deadline = deadline
	})
	h.hold.Release()
	if !lateFrameSettled(h.c, h.a, 3) {
		t.Fatal("image reader did not continue after the stalled record")
	}
	if w.undrained.Load() {
		t.Fatal("credit for the second frame was never applied after the SCTP lock was released")
	}
	if w.late.Load() != 0 || w.commits.Load() != 1 || w.tried.Load() != 1 {
		t.Fatalf("admitted %d of %d chunks tried after the send deadline, %d in all; want 0 of 1 and 1", w.late.Load(), w.tried.Load(), w.commits.Load())
	}
	if n, code := lateFrameTail(t, h.s); n > 4 || code != "ETIMEDOUT" {
		h.c.broker.mu.Lock()
		reason := h.c.broker.state.Reason
		h.c.broker.mu.Unlock()
		t.Fatalf("subscriber received %d bytes of the stalled frame and RESET %s with state %s and safety health %v, want at most its 4-byte prefix and ETIMEDOUT", n, code, reason, h.c.healthy())
	}
	h.c.broker.mu.Lock()
	stalled := h.c.broker.binding == nil && h.c.broker.state.Reason == "stalled"
	h.c.broker.mu.Unlock()
	if !stalled {
		t.Fatal("a record past its send deadline did not stall the grant")
	}
}

func TestScreenLateFrameSCTPLockOverAgeNotAdmitted(t *testing.T) {
	h := lateFrameHeldSetup(t)
	native, _ := lateFrameActive(h.c)
	fill := make([]byte, link.Window-2)
	until := time.Now().Add(2 * time.Second)
	for {
		ok, e := native.TryWrite(fill)
		if e != nil {
			t.Fatal(e)
		}
		if ok {
			break
		}
		if time.Now().After(until) {
			t.Fatal("credit for the first frame never returned")
		}
		<-time.After(time.Millisecond)
	}
	until = time.Now().Add(3 * time.Second)
	for h.s.LateFrameBuffered() < len(fill) {
		if time.Now().After(until) {
			t.Fatal("the subscriber never received the filler")
		}
		<-time.After(time.Millisecond)
	}
	h.hold.armed.Store(true)
	select {
	case <-h.hold.held:
	case <-time.After(3 * time.Second):
		t.Fatal("the SCTP association lock was never held")
	}
	h.c.broker.mu.Lock()
	h.c.broker.lastImage = time.Now()
	h.c.broker.mu.Unlock()
	_ = h.s.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, e := io.ReadFull(h.s, fill); e != nil {
		t.Fatal(e)
	}
	<-time.After(150 * time.Millisecond)
	started := make(chan struct{})
	h.a.ageStart <- started
	if e := lateFrameWrite(h.a, h.b, 2, lateFrameJPEG(t)); e != nil {
		t.Fatal("frame send", e)
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("image reader never consumed the first length byte")
	}
	lateFramePastHold(time.Now())
	h.hold.Release()
	if !lateFrameSettled(h.c, h.a, 2) || h.a.writes.Load() != 2 {
		t.Fatalf("frame held behind the SCTP lock not checked: %d record writes, %s", h.a.writes.Load(), lateFrameLanes(h.c))
	}
	lateFrameNextSlot(h.c)
	lateFrameSend(t, h.a, h.b, 3)
	got, e := lateFrameReceive(t, h.s, 3*time.Second)
	if e != nil || got.Seq != "3" {
		t.Fatalf("frame whose credit was held behind the SCTP lock was admitted over age: %v %q", e, got.Seq)
	}
}

func TestScreenLateFrameStalledWriterKeepsPendingReplacement(t *testing.T) {
	held := make(chan bool, 1)
	release := make(chan struct{})
	var armed, gating atomic.Bool
	entered := make(chan struct{})
	gate := make(chan struct{})
	var opened sync.Once
	c, a := lateFrameClient(t, lateFrameOptions{frame: func(conn *frameConn, write func() error) error {
		if !armed.CompareAndSwap(true, false) {
			return write()
		}
		conn.s = lateFrameRoom{conn.s, time.Now().Add(time.Hour)}
		conn.deadline = time.Now().Add(100 * time.Millisecond)
		e := write()
		held <- errors.Is(e, os.ErrDeadlineExceeded)
		<-release
		return e
	}, audit: func(event string) error {
		if event == "grant-intent" && gating.CompareAndSwap(true, false) {
			close(entered)
			<-gate
		}
		return nil
	}})
	t.Cleanup(func() { opened.Do(func() { close(gate) }) })
	l := lateFrameLinks(t, c)
	old := lateFrameRealGrant(t, c, a, "1")
	s := lateFrameSubscribe(t, c, l, old)
	lateFrameFirst(t, c, a, s, old)
	<-time.After(150 * time.Millisecond)
	armed.Store(true)
	lateFrameSend(t, a, old, 2)
	select {
	case ok := <-held:
		if !ok {
			close(release)
			t.Fatal("writer did not miss its send deadline")
		}
	case <-time.After(3 * time.Second):
		close(release)
		t.Fatal("writer never finished")
	}
	c.broker.Revoke("stopped")
	lateFrameAck(t, c, a, old)
	gating.Store(true)
	next := Binding{Link: c.broker.LinkID(), Session: ID(16), Source: ID(16), GrantEpoch: "2", SourceEpoch: "1", ProtectionEpoch: "1"}
	request := ID(16)
	if !a.write(map[string]any{"type": "grant", "request": request, "binding": next, "scope": "window", "limits": DefaultLimits()}) {
		close(release)
		t.Fatal("grant send failed")
	}
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		close(release)
		t.Fatal("replacement grant never reached its grant-intent audit")
	}
	notices := a.notices.Load()
	close(release)
	select {
	case <-a.reads:
	case <-time.After(2 * time.Second):
		t.Fatal("image reader did not continue after the stalled writer")
	}
	opened.Do(func() { close(gate) })
	select {
	case got := <-a.granted:
		if got != request {
			t.Fatal("grant reply mismatch")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the old grant's stalled writer stopped the pending replacement grant")
	}
	b := c.broker
	b.mu.Lock()
	kept := b.binding != nil && *b.binding == next && b.generation.Load().enabled() && b.state.Reason == "active"
	b.mu.Unlock()
	if !kept || a.notices.Load() != notices {
		t.Fatal("the old grant's stalled writer revoked the pending replacement or notified the app")
	}
}

type lateFrameLapse struct {
	frameSink
	after   int
	commits int
	lapse   func()
	refused func()
}

func (l *lateFrameLapse) TryWriteCommit(p []byte, commit func() error) (bool, error) {
	ok, e := l.frameSink.TryWriteCommit(p, commit)
	if ok {
		l.commits++
		if l.commits == l.after {
			l.lapse()
		}
	}
	if e != nil && l.refused != nil {
		l.refused()
		l.refused = nil
	}
	return ok, e
}

type lateFrameLapsed struct {
	c       *Client
	a       *lateFrameApp
	l       lateFrameLink
	s       *link.Stream
	b       Binding
	lapsed  atomic.Bool
	hook    atomic.Pointer[func(*frameConn)]
	sink    atomic.Pointer[lateFrameLapse]
	refused func()
}

func lateFrameLapseSetup(t *testing.T) *lateFrameLapsed {
	t.Helper()
	h := &lateFrameLapsed{}
	h.c, h.a = lateFrameClient(t, lateFrameOptions{authorized: func(c *Client) func() bool {
		return func() bool { return !h.lapsed.Load() && c.authorized() }
	}, frame: func(conn *frameConn, write func() error) error {
		if f := h.hook.Swap(nil); f != nil {
			(*f)(conn)
		}
		return write()
	}})
	h.l = lateFrameLinks(t, h.c)
	h.b = lateFrameRealGrant(t, h.c, h.a, "1")
	h.s = lateFrameSubscribe(t, h.c, h.l, h.b)
	lateFrameFirst(t, h.c, h.a, h.s, h.b)
	return h
}

func (h *lateFrameLapsed) second(t *testing.T, after int, lapse func()) {
	t.Helper()
	f := func(conn *frameConn) {
		if after == 0 {
			lapse()
			return
		}
		sink := &lateFrameLapse{frameSink: conn.s, after: after, lapse: lapse, refused: h.refused}
		h.sink.Store(sink)
		conn.s = sink
	}
	h.hook.Store(&f)
	<-time.After(150 * time.Millisecond)
	lateFrameSend(t, h.a, h.b, 2)
	if !lateFrameSettled(h.c, h.a, 2) || h.a.writes.Load() != 2 {
		t.Fatalf("second frame not written: %d record writes", h.a.writes.Load())
	}
}

func TestScreenLateFrameRevokeMidRecordResetsAccess(t *testing.T) {
	h := lateFrameLapseSetup(t)
	var delayed *grantGeneration
	h.second(t, 1, func() { delayed = h.c.broker.invalidate() })
	if n := h.sink.Load().commits; n != 1 {
		t.Fatalf("admitted %d chunks of the record, want only the one before the revoke", n)
	}
	native, generation := lateFrameActive(h.c)
	if native == nil || generation != delayed {
		t.Fatal("the writer reset or cleared the stream whose reset belongs to the pending revoke")
	}
	h.c.broker.finishRevoke("stopped", nil, false, delayed)
	if n, code := lateFrameTail(t, h.s); n > 4 || code != "EACCES" {
		t.Fatalf("subscriber received %d bytes of the revoked record and RESET %s, want at most its 4-byte prefix and EACCES", n, code)
	}
}

func TestScreenLateFrameLapseBeforeFirstChunkKeepsStream(t *testing.T) {
	h := lateFrameLapseSetup(t)
	h.second(t, 0, func() { h.lapsed.Store(true) })
	native, generation := lateFrameActive(h.c)
	if native == nil || !generation.enabled() {
		t.Fatal("a lapse before the record's first chunk reset the stream or revoked the grant")
	}
	h.lapsed.Store(false)
	<-time.After(150 * time.Millisecond)
	lateFrameSend(t, h.a, h.b, 3)
	got, e := lateFrameReceive(t, h.s, 3*time.Second)
	if e != nil || got.Seq != "3" {
		t.Fatalf("frame after a lapse before any chunk: %v %q, want frame 3 on the same stream", e, got.Seq)
	}
}

func TestScreenLateFrameLapseMidRecordResetsTimeout(t *testing.T) {
	h := lateFrameLapseSetup(t)
	h.second(t, 1, func() { h.lapsed.Store(true) })
	n, code := lateFrameTail(t, h.s)
	native, generation := lateFrameActive(h.c)
	if n > 4 || code != "ETIMEDOUT" {
		t.Fatalf("subscriber received %d bytes of the lapsed record and RESET %s, want at most its 4-byte prefix and ETIMEDOUT", n, code)
	}
	if native != nil || !generation.enabled() {
		t.Fatalf("after the lapse: stream attached %v, grant enabled %v; want the stream cleared and the grant kept", native != nil, generation.enabled())
	}
}

func TestScreenLateFrameLapseRecoveredWritesNoTail(t *testing.T) {
	h := lateFrameLapseSetup(t)
	h.second(t, 1, func() { h.lapsed.Store(true) })
	h.lapsed.Store(false)
	<-time.After(150 * time.Millisecond)
	lateFrameSend(t, h.a, h.b, 3)
	if !lateFrameSettled(h.c, h.a, 3) {
		t.Fatal("frame after the recovered lapse not checked")
	}
	if w := h.a.writes.Load(); w != 2 {
		t.Fatalf("attempted %d record writes, want none after the partial record", w)
	}
	if n, _ := lateFrameTail(t, h.s); n > 4 {
		t.Fatalf("subscriber received %d bytes after the partial record, want at most its 4-byte prefix", n)
	}
	s := lateFrameSubscribe(t, h.c, h.l, h.b)
	<-time.After(150 * time.Millisecond)
	lateFrameSend(t, h.a, h.b, 4)
	got, e := lateFrameReceive(t, s, 3*time.Second)
	if e != nil || got.Seq != "4" {
		t.Fatalf("fresh subscriber after the recovered lapse: %v %q, want frame 4", e, got.Seq)
	}
}

func TestScreenLateFrameLapseDetachesBeforeReset(t *testing.T) {
	h := lateFrameLapseSetup(t)
	native, _ := lateFrameActive(h.c)
	detached := make(chan bool, 1)
	h.refused = func() {
		release := native.LateFrameHold()
		go func() {
			defer release()
			until := time.Now().Add(500 * time.Millisecond)
			for {
				s, g := lateFrameActive(h.c)
				if s == nil && g.enabled() {
					detached <- true
					return
				}
				if time.Now().After(until) {
					detached <- false
					return
				}
				<-time.After(time.Millisecond)
			}
		}()
	}
	h.second(t, 1, func() { h.lapsed.Store(true) })
	if !<-detached {
		t.Fatal("the writer reset the lapsed stream before detaching it from the broker")
	}
	if n, code := lateFrameTail(t, h.s); n > 4 || code != "ETIMEDOUT" {
		t.Fatalf("subscriber received %d bytes of the lapsed record and RESET %s, want at most its 4-byte prefix and ETIMEDOUT", n, code)
	}
	h.lapsed.Store(false)
	s := lateFrameSubscribe(t, h.c, h.l, h.b)
	<-time.After(150 * time.Millisecond)
	lateFrameSend(t, h.a, h.b, 3)
	got, e := lateFrameReceive(t, s, 3*time.Second)
	if e != nil || got.Seq != "3" {
		t.Fatalf("reopened subscriber after the lapse: %v %q, want frame 3", e, got.Seq)
	}
}
