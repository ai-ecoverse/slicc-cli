package cdp

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/browser"
	cdpclient "github.com/ai-ecoverse/slicc-cli/internal/cdp"
	"github.com/ai-ecoverse/slicc-cli/internal/link"
	"github.com/coder/websocket"
)

type Open struct {
	Kind    string `json:"kind"`
	Browser string `json:"browser"`
}

type Opened struct {
	Product         string `json:"product"`
	ProtocolVersion string `json:"protocolVersion"`
	Placement       int    `json:"placement,omitempty"`
	Nonce           string `json:"nonce,omitempty"`
}

var dropped = [][]byte{
	[]byte(`{"method":"Network.webSocketFrameReceived"`),
	[]byte(`{"method":"Network.webSocketFrameSent"`),
}

var httpClient = cdpclient.EndpointClient(nil, 0)

var errAllocation = errors.New("ENOBUFS: shared HTTP/CDP allocation limit")

func (r *Registry) Handler() link.Handler {
	return r.serve
}

func (r *Registry) serve(s *link.Stream) {
	r.serveStream(s)
}

type relayStream interface {
	io.ReadWriter
	OpenPayload() json.RawMessage
	Done() <-chan struct{}
	Accept(any) error
	Reset(string) error
	CloseWrite() error
	ReserveAllocation(int, bool) *link.Reservation
	WaitWritable(context.Context, int) error
	TryWrite([]byte) (bool, error)
}

func (r *Registry) serveStream(s relayStream) {
	var req Open
	if err := json.Unmarshal(s.OpenPayload(), &req); err != nil || req.Browser == "" {
		_ = s.Reset("EPROTO: cdp OPEN needs a browser")
		return
	}
	e := r.lookup(req.Browser)
	if e == nil {
		_ = s.Reset("ENOENT: no browser " + strconv.Quote(req.Browser))
		return
	}
	reader := &messageReader{reserve: func(n int) *link.Reservation { return s.ReserveAllocation(n, false) }}
	if !reader.grow(4096) {
		_ = s.Reset(errAllocation.Error())
		return
	}
	defer reader.release()
	ctx, cancel := context.WithTimeout(context.Background(), DialTimeout)
	go func() {
		select {
		case <-s.Done():
			cancel()
		case <-ctx.Done():
		}
	}()
	conn, opened, err := dial(ctx, e.ep, reader)
	if err != nil {
		cancel()
		r.logf("cdp %s: %v", req.Browser, err)
		if errors.Is(err, errAllocation) {
			_ = s.Reset(errAllocation.Error())
		} else {
			_ = s.Reset("ECONNREFUSED: " + err.Error())
		}
		return
	}
	fixture, err := r.confirmFixture(ctx, s, e, conn, reader)
	if err != nil {
		cancel()
		return
	}
	rl := &relay{s: s, conn: conn, logf: r.logf, id: req.Browser, g: newGuard(r.origins(), r.logf), reader: reader, parked: map[parkKey][]parkedMessage{}, fixture: fixture}
	_, rl.g.leaseFrameReads = s.(*localStream)
	rl.g.setHostTarget(r.hostTargetID)
	rl.g.tryReserveBytes = func(n int) *link.Reservation { return s.ReserveAllocation(n, false) }
	rl.g.reserveBytes = func(n int) (*link.Reservation, bool) {
		r := rl.g.tryReserveBytes(n)
		if r == nil {
			rl.kill(errAllocation.Error())
		}
		return r, r != nil
	}
	rl.g.reserveHold = func(data []byte) (*link.Reservation, bool) { return rl.g.reserveBytes(cap(data)) }
	rl.g.reserveCompletion = func(data []byte) (*link.Reservation, bool) {
		r := s.ReserveAllocation(cap(data), false)
		return r, r != nil
	}
	defer rl.g.releaseAllocations()
	rl.g.scheduleInitial = rl.scheduleInitial
	rl.g.flushAsync = func(send, page [][]byte) {
		for _, msg := range send {
			_ = rl.conn.Write(context.Background(), websocket.MessageText, msg)
		}
		for _, msg := range page {
			_ = rl.writePage(msg)
		}
	}
	err = rl.bootstrap(ctx)
	cancel()
	if err != nil {
		_ = conn.CloseNow()
		r.logf("cdp %s: %v", req.Browser, err)
		if errors.Is(err, errAllocation) {
			_ = s.Reset(errAllocation.Error())
		} else {
			_ = s.Reset("ECONNREFUSED: slicc can't watch the browser's targets: " + err.Error())
		}
		return
	}
	if !r.track(e, rl) {
		_ = conn.CloseNow()
		_ = s.Reset("ENOENT: browser removed")
		return
	}
	defer r.untrack(e, rl)
	rl.negotiatePlacement(placementRequested(s.OpenPayload()) && r.sevenPeer(s), &opened)
	if err := rl.acceptGuarded(opened); err != nil {
		_ = conn.CloseNow()
		return
	}
	rl.run()
}

func (rl *relay) acceptGuarded(opened Opened) error {
	if err := rl.g.o.Ready(); err != nil {
		_ = rl.s.Reset("ECONNREFUSED: cannot initialize CDP guard")
		return err
	}
	return rl.s.Accept(opened)
}

type versionInfo struct {
	Browser         string `json:"Browser"`
	ProtocolVersion string `json:"Protocol-Version"`
	WebSocketURL    string `json:"webSocketDebuggerUrl"`
}

func dial(ctx context.Context, ep browser.Endpoint, reader *messageReader) (*websocket.Conn, Opened, error) {
	wsURL := ep.DialURL()
	var opened Opened
	if !ep.WSOnly {
		vi, err := fetchVersion(ctx, ep.CDP, ep.Query())
		if err != nil {
			return nil, opened, err
		}
		wsURL = cdpclient.WithQuery(vi.WebSocketURL, ep.Query())
		opened = Opened{Product: vi.Browser, ProtocolVersion: vi.ProtocolVersion}
	}
	conn, resp, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPClient: httpClient, CompressionMode: websocket.CompressionDisabled})
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		return nil, opened, fmt.Errorf("connect %s: %w", cdpclient.Redact(ep.CDP), cdpclient.RedactError(err, wsURL))
	}
	conn.SetReadLimit(MaxMessage)
	if ep.WSOnly {
		if opened, err = getVersion(ctx, conn, reader); err != nil {
			_ = conn.CloseNow()
			return nil, opened, err
		}
	}
	return conn, opened, nil
}

func fetchVersion(ctx context.Context, base, query string) (versionInfo, error) {
	var vi versionInfo
	u := cdpclient.WithQuery(base+"/json/version", query)
	shown := cdpclient.Redact(u)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return vi, fmt.Errorf("%s: %w", shown, cdpclient.RedactError(err, u))
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return vi, fmt.Errorf("%s: %w", shown, cdpclient.RedactError(cdpclient.RedactError(err, u), base))
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return vi, fmt.Errorf("%s: %s", shown, resp.Status)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&vi); err != nil {
		return vi, fmt.Errorf("%s: %w", shown, err)
	}
	if vi.WebSocketURL == "" {
		return vi, fmt.Errorf("%s: no webSocketDebuggerUrl", shown)
	}
	return vi, nil
}

const versionID = 1 << 30

func getVersion(ctx context.Context, conn *websocket.Conn, reader *messageReader) (Opened, error) {
	req, _ := json.Marshal(map[string]any{"id": versionID, "method": "Browser.getVersion"})
	if err := conn.Write(ctx, websocket.MessageText, req); err != nil {
		return Opened{}, fmt.Errorf("Browser.getVersion: %w", err)
	}
	for {
		_, data, err := reader.readMessage(ctx, conn)
		if err != nil {
			return Opened{}, fmt.Errorf("Browser.getVersion: %w", err)
		}
		var res struct {
			ID     int64  `json:"id"`
			Result Opened `json:"result"`
		}
		if json.Unmarshal(data, &res) == nil && res.ID == versionID {
			return res.Result, nil
		}
	}
}

type parkedMessage struct {
	command     *command
	size        int
	reservation *link.Reservation
	verdict     *pageVerdict
}

type parkKey struct {
	session string
	target  string
}

type relay struct {
	reader  *messageReader
	s       relayStream
	conn    *websocket.Conn
	logf    func(format string, args ...any)
	id      string
	g       *guard
	fixture *fixtureStream
	pageMu  sync.Mutex
	parkMu  sync.Mutex
	parked  map[parkKey][]parkedMessage

	parkedCount int
	parkedBytes int

	pageEnded   atomic.Bool
	browserDone atomic.Bool
	pageDecided atomic.Bool
	writeFailed atomic.Bool
	killOnce    sync.Once

	placed          atomic.Bool
	nonce           [16]byte
	seq             uint64
	barrier         uint64
	pendingDebugger pageFrames
	ingress         *ingressStamp
}

func (rl *relay) kill(reason string) {
	rl.killOnce.Do(func() {
		_ = rl.s.Reset(reason)
		_ = rl.conn.CloseNow()
	})
}

func (rl *relay) browserWriteFailed() {
	rl.browserDone.Store(true)
	_ = rl.conn.CloseNow()
	if rl.writeFailed.CompareAndSwap(false, true) {
		rl.g.afterFunc(LostGrace, func() {
			if !rl.pageDecided.Load() {
				rl.kill("ECONNRESET: browser socket closed")
			}
		})
	}
}

func (rl *relay) run() {
	done := make(chan struct{})
	stop := make(chan struct{})
	defer close(stop)
	defer rl.g.closeHeldWaits()
	go rl.g.watch(stop)
	go rl.watchPlacement(stop)
	go func() {
		defer close(done)
		rl.toBrowser()
	}()
	rl.toPage()
	<-done
}

func (rl *relay) sendGuardVerdict(ctx context.Context, v browserVerdict) bool {
	for _, msg := range v.send {
		var command struct {
			Method string `json:"method"`
		}
		if json.Unmarshal(msg, &command) == nil && debuggerDomain(command.Method) {
			if !rl.writeDebugger(msg) {
				return false
			}
		} else {
			_ = rl.conn.Write(ctx, websocket.MessageText, msg)
		}
	}
	for _, pause := range v.debuggerDeadlines {
		rl.expireDebuggerLater(pause)
	}
	for _, pause := range v.debuggerReads {
		go rl.verifyDebugger(pause)
	}
	return true
}

func (rl *relay) toPage() {
	defer rl.pageDecided.Store(true)
	ctx := context.Background()
	for {
		typ, data, err := rl.readBrowser(ctx)
		if err != nil {
			rl.browserClosed(err)
			return
		}
		if typ != websocket.MessageText || filtered(data) {
			continue
		}
		if !rl.deliverBrowser(ctx, data) {
			return
		}
	}
}

func (rl *relay) deliverBrowser(ctx context.Context, data []byte) bool {
	rl.g.deliveryMu.Lock()
	defer rl.g.deliveryMu.Unlock()
	v := rl.g.fromBrowser(data)
	defer releaseReservations(v.releases)
	if v.lost {
		rl.g.afterFunc(LostGrace, func() {
			if !rl.browserDone.Load() {
				rl.kill("ECONNRESET: " + refusedLost)
			}
		})
	}
	for _, p := range v.extensionPaints {
		rl.expireExtensionPaintLater(p)
	}
	if v.window != nil && !rl.deliverWindow(v.window) {
		return false
	}
	if !rl.sendGuardVerdict(ctx, v) {
		return false
	}
	rl.scheduleBrowserVerdict(v)
	if v.forward != nil {
		v.page = append([][]byte{v.forward}, v.page...)
	}
	rl.setIngress(v.ingress)
	defer rl.setIngress(nil)
	for _, msg := range v.page {
		if err := rl.writePage(msg); err != nil {
			_ = rl.conn.CloseNow()
			return false
		}
	}
	rl.syncBarriers(false)
	return true
}

func (rl *relay) scheduleBrowserVerdict(v browserVerdict) {
	for _, id := range v.hold {
		rl.expireLater(id)
	}
	for _, k := range v.extra {
		rl.expireExtrasLater(k)
	}
	for _, k := range v.answers {
		rl.expireAnswerLater(k)
	}
	for _, k := range v.pauses {
		rl.expirePauseLater(k)
	}
}

func (rl *relay) scheduleInitial(nt *navTarget) {
	rl.g.afterFunc(50*time.Millisecond, func() {
		if rl.browserDone.Load() || rl.pageEnded.Load() {
			return
		}
		msg := rl.g.retryInitial(nt)
		if msg == nil {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), HistoryTimeout)
		defer cancel()
		if rl.conn.Write(ctx, websocket.MessageText, msg) != nil {
			rl.g.mu.Lock()
			nt.settle(true)
			rl.g.mu.Unlock()
		}
	})
}

func (rl *relay) readBrowser(ctx context.Context) (websocket.MessageType, []byte, error) {
	if d := rl.g.reads.back(time.Now()); d > slowGuard {
		rl.g.logf("cdp: slicc didn't read the browser for %s while it passed messages on; the guards' idle bound leaves that time out", d.Round(time.Millisecond))
	}
	typ, data, err := rl.reader.readMessage(ctx, rl.conn)
	rl.g.reads.left(time.Now())
	return typ, data, err
}

func (rl *relay) expireLater(sessionID string) {
	rl.g.afterFunc(holdTimeout(), func() {
		rl.g.deliveryMu.Lock()
		defer rl.g.deliveryMu.Unlock()
		page, send := rl.g.expireHold(sessionID)
		for _, msg := range send {
			_ = rl.conn.Write(context.Background(), websocket.MessageText, msg)
		}
		for _, msg := range page {
			if rl.writePage(msg) != nil {
				return
			}
		}
	})
}

func (rl *relay) expireExtrasLater(k requestKey) {
	rl.g.afterRequestHold(ExtraHold, func() {
		rl.g.deliveryMu.Lock()
		defer rl.g.deliveryMu.Unlock()
		page, releases := rl.g.expireExtras(k)
		defer releaseReservations(releases)
		for _, msg := range page {
			if rl.writePage(msg) != nil {
				return
			}
		}
	})
}

func (rl *relay) expirePauseLater(k requestKey) {
	rl.g.afterFunc(ExtraHold, func() {
		rl.g.deliveryMu.Lock()
		defer rl.g.deliveryMu.Unlock()
		page, send, releases := rl.g.expirePause(k)
		defer releaseReservations(releases)
		for _, msg := range send {
			_ = rl.conn.Write(context.Background(), websocket.MessageText, msg)
		}
		for _, msg := range page {
			if rl.writePage(msg) != nil {
				return
			}
		}
	})
}

func (rl *relay) expireAnswerLater(k callKey) {
	rl.g.afterRequestHold(ExtraHold, func() {
		page, send, releases := rl.g.expireAnswer(k)
		defer releaseReservations(releases)
		for _, msg := range send {
			_ = rl.conn.Write(context.Background(), websocket.MessageText, msg)
		}
		for _, msg := range page {
			if rl.writePage(msg) != nil {
				return
			}
		}
	})
}

func (rl *relay) expireExtensionPaintLater(p extensionPaintDeadline) {
	d := time.Until(p.deadline)
	if d < 0 {
		d = 0
	}
	rl.g.afterFunc(d, func() {
		page, releases := rl.g.expireExtensionPaint(p.key, p.generation)
		defer releaseReservations(releases)
		if rl.browserDone.Load() || rl.pageEnded.Load() {
			return
		}
		for _, msg := range page {
			if rl.writePage(msg) != nil {
				return
			}
		}
	})
}

func pageFrame(data []byte) []byte {
	msg := make([]byte, 4+len(data))
	binary.BigEndian.PutUint32(msg, uint32(len(data)))
	copy(msg[4:], data)
	return msg
}

func (rl *relay) writePage(data []byte) error {
	rl.pageMu.Lock()
	defer rl.pageMu.Unlock()
	original := data
	data = rl.g.scrub(data)
	if data == nil {
		return nil
	}
	return rl.emitLocked(original, data, rl.ingress, true, io.ErrShortBuffer)
}

func (rl *relay) setIngress(in *ingressStamp) {
	rl.pageMu.Lock()
	rl.ingress = in
	rl.pageMu.Unlock()
}

func (rl *relay) browserClosed(err error) {
	rl.browserDone.Store(true)
	select {
	case <-rl.s.Done():
		return
	default:
	}
	switch {
	case errors.Is(err, errAllocation):
		rl.kill(errAllocation.Error())
	case rl.pageEnded.Load():
		rl.endPage()
	case errors.Is(err, websocket.ErrMessageTooBig):
		rl.kill("EMSGSIZE: a browser message over 64 MiB")
	case websocket.CloseStatus(err) == websocket.StatusNormalClosure:
		rl.endPage()
	default:
		rl.logf("cdp %s: browser socket: %v", rl.id, err)
		rl.kill("ECONNRESET: browser socket closed")
	}
}

func (rl *relay) endPage() {
	rl.g.deliveryMu.Lock()
	defer rl.g.deliveryMu.Unlock()
	for _, msg := range rl.g.closedContextCalls() {
		if rl.writePage(msg) != nil {
			rl.kill("ECONNRESET: browser socket closed")
			return
		}
	}
	_ = rl.s.CloseWrite()
}

func filtered(data []byte) bool {
	for _, p := range dropped {
		if bytes.HasPrefix(data, p) {
			return true
		}
	}
	return false
}

func (rl *relay) forward(id int64, out []byte) error {
	if local, ok := rl.s.(*localStream); ok {
		v, live := local.calls.Load(id)
		if !live || v.(context.Context).Err() != nil {
			return nil
		}
		if d, ok := v.(context.Context).Value(formDispatchKey{}).(formDispatch); ok && !rl.g.formPlaced(d, out) {
			if !rl.deliverBrowser(context.Background(), refusal(id, d.session, "the form page's placement is unconfirmed")) {
				return errLocal
			}
			return nil
		}
	}
	return rl.conn.Write(context.Background(), websocket.MessageText, out)
}

func (rl *relay) toBrowser() {
	var hdr [4]byte
	var reservation *link.Reservation
	defer func() { reservation.Release() }()
	for {
		reservation.Release()
		reservation = nil
		if _, err := io.ReadFull(rl.s, hdr[:]); err != nil {
			rl.pageClosed(err)
			return
		}
		n := binary.BigEndian.Uint32(hdr[:])
		if n > MaxMessage {
			rl.kill(fmt.Sprintf("EMSGSIZE: a message of %d bytes, over 64 MiB", n))
			return
		}
		reservation = rl.s.ReserveAllocation(int(n), true)
		if reservation == nil {
			rl.kill("ENOBUFS: shared HTTP/CDP allocation limit")
			return
		}
		buf := make([]byte, int(n))
		if _, err := io.ReadFull(rl.s, buf); err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				rl.kill("EPROTO: END inside a message")
				return
			}
			rl.pageClosed(err)
			return
		}
		if rl.browserDone.Load() {
			continue
		}
		c, id, valid := parseCommand(buf)
		out, ok, parked := rl.fromClient(buf, c, id, valid)
		if !ok {
			return
		}
		rl.syncBarriers(false)
		if parked || out == nil {
			continue
		}
		if err := rl.forward(id, out); err != nil {
			if !rl.browserDone.Load() {
				rl.logf("cdp %s: write: %v", rl.id, err)
			}
			rl.browserWriteFailed()
		}
	}
}

func (rl *relay) fromClient(buf []byte, c *command, id int64, valid bool) ([]byte, bool, bool) {
	if handled, alive := rl.fixtureReceipt(c); handled {
		return nil, alive, true
	}
	rl.g.bindWindowCall(c)
	if rl.park(len(buf), c) {
		return nil, true, true
	}
	return rl.admitOrPark(buf, c, id, valid)
}

func (rl *relay) pageClosed(err error) {
	if errors.Is(err, io.EOF) {
		if rl.browserDone.Load() {
			return
		}
		rl.pageEnded.Store(true)
		_ = rl.conn.Close(websocket.StatusNormalClosure, "")
		return
	}
	if errors.Is(err, io.ErrUnexpectedEOF) {
		rl.kill("EPROTO: END inside a message")
		return
	}
	_ = rl.conn.CloseNow()
}

type messageReader struct {
	reserve     func(int) *link.Reservation
	reservation *link.Reservation
	data        []byte
	used        bool
}

func (r *messageReader) release() {
	r.data = nil
	r.reservation.Release()
	r.reservation = nil
}

func (r *messageReader) grow(capacity int) bool {
	reservation := r.reserve(capacity)
	if reservation == nil {
		return false
	}
	next := make([]byte, len(r.data), capacity)
	copy(next, r.data)
	r.data = next
	r.reservation.Release()
	r.reservation = reservation
	return true
}

func (r *messageReader) readMessage(ctx context.Context, conn *websocket.Conn) (websocket.MessageType, []byte, error) {
	if r.used {
		if cap(r.data) == 4096 {
			r.data = nil
			r.data = make([]byte, 0, 4096)
		} else {
			r.release()
		}
	}
	r.used = true
	if r.reservation == nil && !r.grow(4096) {
		return 0, nil, errAllocation
	}
	typ, source, err := conn.Reader(ctx)
	if err != nil {
		return typ, nil, err
	}
	for {
		if len(r.data) == cap(r.data) {
			capacity := min(MaxMessage+1, 2*cap(r.data))
			if !r.grow(capacity) {
				return typ, nil, errAllocation
			}
		}
		n, err := source.Read(r.data[len(r.data):cap(r.data)])
		r.data = r.data[:len(r.data)+n]
		if len(r.data) > MaxMessage {
			return typ, nil, websocket.ErrMessageTooBig
		}
		if errors.Is(err, io.EOF) {
			return typ, r.data, nil
		}
		if err != nil {
			return typ, nil, err
		}
	}
}
