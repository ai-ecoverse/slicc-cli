package screen

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/link"
	"github.com/ai-ecoverse/slicc-cli/internal/node"
)

type State struct {
	Kind        string   `json:"kind"`
	V           int      `json:"v"`
	Seq         Counter  `json:"stateSeq"`
	Caps        []string `json:"caps"`
	Binding     *Binding `json:"binding,omitempty"`
	Scope       string   `json:"scope,omitempty"`
	Reason      string   `json:"reason"`
	Limits      *Limits  `json:"limits,omitempty"`
	Link        string   `json:"link,omitempty"`
	LastSession *string  `json:"lastSession,omitempty"`
}

func (s State) MarshalJSON() ([]byte, error) {
	if len(s.Caps) > 0 {
		type active struct {
			Kind    string   `json:"kind"`
			V       int      `json:"v"`
			Seq     Counter  `json:"stateSeq"`
			Caps    []string `json:"caps"`
			Binding *Binding `json:"binding"`
			Scope   string   `json:"scope"`
			Reason  string   `json:"reason"`
			Limits  *Limits  `json:"limits"`
		}
		return json.Marshal(active{s.Kind, s.V, s.Seq, s.Caps, s.Binding, s.Scope, s.Reason, s.Limits})
	}
	type disabled struct {
		Kind        string   `json:"kind"`
		V           int      `json:"v"`
		Seq         Counter  `json:"stateSeq"`
		Caps        []string `json:"caps"`
		Link        string   `json:"link"`
		LastSession *string  `json:"lastSession"`
		Reason      string   `json:"reason"`
	}
	return json.Marshal(disabled{s.Kind, s.V, s.Seq, []string{}, s.Link, s.LastSession, s.Reason})
}

type Audit func(event, reason, scope, session string) error

type Broker struct {
	mu                   sync.Mutex
	writeMu              sync.Mutex
	generation           atomic.Pointer[grantGeneration]
	writeFrame           func(net.Conn, any, []byte, time.Duration) error
	authorized           func() bool
	grantSeq             Counter
	l                    *link.Link
	linkID               string
	lastSession          *string
	binding              *Binding
	revoked              *Binding
	revokedLimits        Limits
	revokedUntil         time.Time
	scope                string
	limits               Limits
	frameSeq             Counter
	stateSeq             Counter
	state                State
	wake                 chan struct{}
	active               *link.Stream
	streamReady          bool
	openBudget           tokenBudget
	stopPending          bool
	pendingGrant         bool
	pendingStopped       bool
	resourceLogged       bool
	revoke               func(string)
	nativeRevoke         func(Revocation) <-chan struct{}
	nativeStop           func(Revocation) <-chan struct{}
	waitStop             func(context.Context, <-chan struct{}) error
	onLinked             func(*link.Link)
	registrationRequired bool
	registeredID         string
	registrationReady    chan struct{}
	audit                Audit
	closed               atomic.Bool
	frameAt              time.Time
	lastImage            time.Time
	byteAt               time.Time
	tokens               float64
	fps                  int
	maxWidth             int
	maxHeight            int
}

func NewBroker(audit Audit, revoke func(string)) *Broker {
	return &Broker{writeFrame: WriteRecord, wake: make(chan struct{}, 1), limits: DefaultLimits(), grantSeq: "0", frameSeq: "0", stateSeq: "0", audit: audit, revoke: revoke}
}
func (b *Broker) Register(n *node.Node) {
	n.HandleKind(Cap, b.handleScreen)
	n.HandleKind("screen-stop", b.handleStop)
	n.OnHello(func(h *link.Hello) { s := supported([]string{"window", "display"}); h.Screen = &s })
	n.Subscribe(func(e node.Event) {
		switch e.Kind {
		case node.EventConnecting:
			b.Attach(e.Link)
		case node.EventLinked:
			if b.onLinked != nil {
				go b.onLinked(e.Link)
			}
		case node.EventLinkDown:
			b.revokeLink(e.Link, "link-lost")
		}
	})
}
func (b *Broker) Attach(l *link.Link) {
	b.Revoke("link-lost")
	b.mu.Lock()
	if b.closed.Load() {
		b.mu.Unlock()
		return
	}
	if b.registrationReady != nil {
		select {
		case <-b.registrationReady:
		default:
			close(b.registrationReady)
		}
	}
	b.registrationReady = make(chan struct{})
	b.registeredID = ""
	b.l = l
	b.linkID = ID(16)
	b.lastSession = nil
	b.resourceLogged = false
	b.stateSeq = "0"
	b.grantSeq = "0"
	b.mu.Unlock()
	l.OnScreenLimit(func() { b.revokeLink(l, "resource-limit") })
	go func() {
		select {
		case <-l.Ready():
			select {
			case <-l.HelloSent():
			case <-l.Done():
				return
			}
			b.mu.Lock()
			if b.l == l {
				b.publishLocked("awaiting-consent")
			}
			b.mu.Unlock()
			b.states(l)
		case <-l.Done():
		}
	}()
}
func (b *Broker) LinkID() string  { b.mu.Lock(); defer b.mu.Unlock(); return b.linkID }
func (b *Broker) Snapshot() State { b.mu.Lock(); defer b.mu.Unlock(); return b.state }
func (b *Broker) Grant(binding Binding, scope string, limits Limits) error {
	generation := b.generation.Load()
	if b.authorized != nil && !b.authorized() {
		return ErrAccess
	}
	if !validGrantShape(binding, scope, limits) {
		return ErrProtocol
	}
	b.mu.Lock()
	if e := b.admitGrantLocked(binding); e != nil {
		b.mu.Unlock()
		return e
	}
	b.pendingGrant = true
	b.pendingStopped = false
	link := b.l
	b.mu.Unlock()
	auditErr := b.audit("grant-intent", "active", scope, binding.Session)
	b.mu.Lock()
	defer b.mu.Unlock()
	b.pendingGrant = false
	if auditErr != nil {
		return ErrAudit
	}
	if b.closed.Load() || b.l != link || b.binding != nil || b.stopPending || link.Err() != nil || (b.authorized != nil && !b.authorized()) || !b.generation.CompareAndSwap(generation, &grantGeneration{binding: &binding}) {
		return ErrAccess
	}
	b.grantSeq = binding.GrantEpoch
	session := binding.Session
	b.binding = &binding
	b.revoked = nil
	b.lastSession = &session
	b.scope = scope
	b.limits = limits
	b.frameSeq = "0"
	b.frameAt = time.Time{}
	b.lastImage = time.Now()
	b.byteAt = time.Now()
	b.tokens = float64(limits.FrameBytes)
	if !b.publishLocked("active") {
		b.binding = nil
		return ErrStale
	}
	audit := b.audit
	go func() {
		if audit("grant", "active", scope, session) != nil {
			b.Revoke("audit")
		}
	}()
	return nil
}

func (b *Broker) admitGrantLocked(binding Binding) error {
	if b.closed.Load() || b.l == nil || b.binding != nil || b.pendingGrant || b.stopPending || binding.Link != b.linkID || b.l.Err() != nil {
		return ErrStale
	}
	if b.registrationRequired && b.registeredID != b.linkID {
		return ErrAccess
	}
	if !b.l.ScreenAllowed() {
		return ErrAccess
	}
	peer, ok := b.l.PeerHello()
	if !ok || !peer.HasCap(PageCap) {
		return ErrAccess
	}
	next, _ := binding.GrantEpoch.Value()
	old, _ := b.grantSeq.Value()
	if next <= old || (b.lastSession != nil && *b.lastSession == binding.Session) {
		return ErrStale
	}
	if b.audit == nil {
		return ErrAudit
	}
	return nil
}

func (b *Broker) publishLocked(reason string) bool {
	next, e := b.stateSeq.Next()
	if e != nil {
		b.invalidate()
		b.binding = nil
		if b.l != nil {
			go func() { _ = b.l.Close() }()
		}
		return false
	}
	b.stateSeq = next
	s := State{Kind: PageCap, V: 1, Seq: next, Caps: []string{}, Link: b.linkID, LastSession: b.lastSession, Reason: reason}
	if b.binding != nil {
		binding := *b.binding
		limits := b.limits
		s.Caps = []string{Cap}
		s.Binding = &binding
		s.Scope = b.scope
		s.Limits = &limits
		s.Reason = "active"
	}
	b.state = s
	select {
	case b.wake <- struct{}{}:
	default:
	}
	return true
}
func (b *Broker) Revoke(reason string) { b.revokeExpected(reason, nil, false) }

type stopExpectation struct {
	link     *link.Link
	id       string
	session  *string
	ack      <-chan struct{}
	linkOnly bool
}
type Revocation struct {
	Reason  string
	Link    string
	Session *string
}

func (b *Broker) revokeExpected(reason string, expected *stopExpectation, forceNative bool) bool {
	if reason == "active" || !validReason(reason) {
		reason = "peer-untrusted"
	}
	var invalidation *grantGeneration
	if expected == nil {
		invalidation = b.invalidate()
	}
	return b.finishRevoke(reason, expected, forceNative, invalidation)
}

func (b *Broker) finishRevoke(reason string, expected *stopExpectation, forceNative bool, invalidation *grantGeneration) bool {
	b.mu.Lock()
	if expected != nil {
		if !b.matchesStopLocked(expected) {
			b.mu.Unlock()
			return false
		}
		invalidation = b.invalidate()
	} else if invalidation.binding != b.generation.Load().binding {
		b.mu.Unlock()
		return false
	}
	return b.detachLocked(reason, "EACCES", expected, forceNative, invalidation)
}

func (b *Broker) detachLocked(reason, code string, expected *stopExpectation, forceNative bool, invalidation *grantGeneration) bool {
	had := b.binding != nil
	firstResource := reason == "resource-limit" && !b.resourceLogged
	if firstResource {
		b.resourceLogged = true
	}
	pending := b.pendingGrant && !b.pendingStopped
	if pending {
		b.pendingStopped = true
	}
	if had {
		b.revoked, b.revokedLimits, b.revokedUntil = b.binding, b.limits, invalidation.until
	}
	b.binding = nil
	s := b.active
	b.active = nil
	if b.l != nil {
		b.publishLocked(reason)
	}
	b.notifyRevokeLocked(reason, expected, had, pending, forceNative)
	f := b.revoke
	audit := b.audit
	b.mu.Unlock()
	if s != nil {
		go func() { _ = s.Reset(code) }()
	}
	if had && f != nil {
		go f(reason)
	}
	if (had || pending || firstResource) && audit != nil {
		go func() {
			event := "stop"
			if reason == "resource-limit" {
				event = "refusal"
			}
			_ = audit(event, reason, "", "")
		}()
	}

	return true
}

type grantGeneration struct {
	binding *Binding
	until   time.Time
}

func (g *grantGeneration) enabled() bool { return g != nil && g.binding != nil && g.until.IsZero() }

func (b *Broker) revokeGrant(reason, code string, grant *Binding) {
	b.mu.Lock()
	if !b.ownsLocked(grant) {
		b.mu.Unlock()
		return
	}
	b.detachLocked(reason, code, nil, false, b.invalidate())
}

func (b *Broker) ownsLocked(grant *Binding) bool {
	g := b.generation.Load()
	return grant != nil && b.binding == grant && g.enabled() && g.binding == grant
}

func (b *Broker) invalidate() *grantGeneration {
	for {
		current := b.generation.Load()
		next := &grantGeneration{}
		if current != nil {
			*next = *current
		}
		if next.until.IsZero() {
			next.until = time.Now().Add(LeaseMillis * time.Millisecond)
		}
		if b.generation.CompareAndSwap(current, next) {
			return next
		}
	}
}

func (b *Broker) notifyRevokeLocked(reason string, expected *stopExpectation, had, pending, forceNative bool) {
	r := Revocation{reason, b.linkID, b.lastSession}
	if expected != nil && !expected.linkOnly && b.nativeStop != nil {
		expected.ack = b.nativeStop(r)
	} else if (had || pending || forceNative || (b.registrationRequired && b.l != nil)) && b.nativeRevoke != nil {
		ack := b.nativeRevoke(r)
		if expected != nil {
			expected.ack = ack
		}
	}

}

func (b *Broker) matchesStopLocked(expected *stopExpectation) bool {
	if b.l != expected.link || b.linkID != expected.id {
		return false
	}
	if expected.linkOnly {
		return true
	}
	if expected.session == nil || b.lastSession == nil {
		return expected.session == nil && b.lastSession == nil
	}
	return *expected.session == *b.lastSession
}

func (b *Broker) Close() { b.closed.Store(true); b.Revoke("peer-lost") }

func (b *Broker) states(l *link.Link) {
	for {
		select {
		case <-l.Done():
			return
		case <-b.wake:
		}
		b.mu.Lock()
		if b.l != l {
			b.mu.Unlock()
			return
		}
		state := b.state
		b.mu.Unlock()
		peer, ok := l.PeerHello()
		if !ok || !peer.HasCap(PageCap) {
			b.Revoke("incompatible")
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		s, e := l.Open(ctx, state, link.OpenOptions{Shared: true})
		cancel()
		if e != nil {
			b.Revoke("stalled")
			return
		}
		_ = s.CloseWrite()
		select {
		case <-s.Done():
		case <-l.Done():
			return
		case <-time.After(10 * time.Second):
			b.Revoke("stalled")
			_ = s.Reset("ETIMEDOUT")
			return
		}
		select {
		case <-time.After(200 * time.Millisecond):
		case <-l.Done():
			return
		}
	}
}
func (b *Broker) handleScreen(s *link.Stream) {
	o, e := parseOpen(s.OpenPayload())
	if e != nil {
		_ = s.Reset(e.Error())
		return
	}
	if s.Shared() {
		_ = s.Reset("EPROTO")
		return
	}
	b.mu.Lock()
	if !b.openBudget.take(time.Now(), 10) {
		b.mu.Unlock()
		b.Revoke("resource-limit")
		_ = s.Reset("EBUSY")
		return
	}
	if !b.generation.Load().enabled() || b.l != s.Link() || b.binding == nil {
		b.mu.Unlock()
		_ = s.Reset("EACCES")
		return
	}
	if *b.binding != o.Binding {
		b.mu.Unlock()
		_ = s.Reset("ESTALE")
		return
	}
	if b.active != nil {
		b.mu.Unlock()
		_ = s.Reset("EBUSY")
		return
	}
	peer, ok := s.Link().PeerHello()
	if !ok || !peer.HasCap(PageCap) {
		b.mu.Unlock()
		_ = s.Reset("EACCES")
		return
	}
	b.active = s
	b.streamReady = false
	b.fps = min(o.MaxFPS, b.limits.MaxFPS)
	b.maxWidth = min(o.MaxWidth, b.limits.LongEdge)
	b.maxHeight = min(o.MaxHeight, b.limits.LongEdge)
	o.MaxFPS = b.fps
	o.MaxWidth = b.maxWidth
	o.MaxHeight = b.maxHeight
	b.mu.Unlock()
	opened := struct {
		V         int     `json:"v"`
		Binding   Binding `json:"binding"`
		Codec     string  `json:"codec"`
		MaxWidth  int     `json:"maxWidth"`
		MaxHeight int     `json:"maxHeight"`
		MaxFPS    int     `json:"maxFps"`
	}{1, o.Binding, "jpeg", o.MaxWidth, o.MaxHeight, o.MaxFPS}
	if e := s.Accept(opened); e != nil {
		b.clearStream(s)
		return
	}
	b.mu.Lock()
	if b.active == s && b.binding != nil && *b.binding == o.Binding && b.generation.Load().enabled() {
		b.streamReady = true
	}
	b.mu.Unlock()
	var one [1]byte
	_ = s.SetReadDeadline(time.Now().Add(3 * time.Second))
	n, e := s.Read(one[:])
	if n != 0 || !errors.Is(e, io.EOF) {
		b.clearStream(s)
		_ = s.Reset("EPROTO")
		return
	}
	<-s.Done()
	b.clearStream(s)
}
func (b *Broker) clearStream(s *link.Stream) {
	b.mu.Lock()
	if b.active == s {
		b.active = nil
	}
	b.mu.Unlock()
}
func (b *Broker) takeStream(s *link.Stream, generation *grantGeneration) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if generation != b.generation.Load() || b.active != s {
		return false
	}
	b.active = nil
	return true
}
func (b *Broker) handleStop(s *link.Stream) {
	var o Stop
	if e := Strict(s.OpenPayload(), &o, HeaderBytes); e != nil {
		_ = s.Reset(e.Error())
		return
	}
	if o.Kind != "screen-stop" || o.V != 1 || !validID(o.Link, 16) {
		_ = s.Reset("EPROTO")
		return
	}
	b.mu.Lock()
	if b.stopPending {
		b.mu.Unlock()
		_ = s.Reset("EBUSY")
		return
	}
	b.stopPending = true
	defer func() { b.mu.Lock(); b.stopPending = false; b.mu.Unlock() }()
	b.mu.Unlock()
	expected := &stopExpectation{link: s.Link(), id: o.Link, session: o.Session}
	if !b.revokeExpected("stopped", expected, true) {
		_ = s.Reset("ESTALE")
		return
	}
	if b.waitStop != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
		e := b.waitStop(ctx, expected.ack)
		cancel()
		if e != nil {
			_ = s.Reset("ECONNRESET")
			return
		}
	}
	if e := s.Accept(struct {
		V       int  `json:"v"`
		Stopped bool `json:"stopped"`
	}{1, true}); e == nil {
		_ = s.CloseWrite()
		_ = s.SetReadDeadline(time.Now().Add(3 * time.Second))
		var p [1]byte
		n, e := s.Read(p[:])
		if n != 0 || !errors.Is(e, io.EOF) {
			_ = s.Reset("EPROTO")
		}
	}
}
func (b *Broker) Frame(f Frame, jpeg []byte) error { return b.frame(f, jpeg, nil, time.Now()) }

func (b *Broker) frame(f Frame, jpeg, header []byte, started time.Time) error {
	b.mu.Lock()
	authorized := b.authorized == nil || b.authorized()
	generation := b.generation.Load()
	if !authorized || !generation.enabled() || b.binding == nil || b.closed.Load() {
		e := b.lateLocked(f, jpeg, header)
		b.mu.Unlock()
		return e
	}
	if e := CheckFrame(f, jpeg, *b.binding, b.frameSeq, b.limits); e != nil {
		b.mu.Unlock()
		return e
	}
	b.frameSeq = f.Seq
	if time.Since(started) > holdLimit {
		b.mu.Unlock()
		return nil
	}
	b.lastImage = time.Now()
	now := time.Now()
	b.tokens = min(float64(b.limits.FrameBytes), b.tokens+now.Sub(b.byteAt).Seconds()*float64(b.limits.BytesPerSecond))
	b.byteAt = now
	s := b.active
	if s == nil || !b.streamReady || now.Sub(b.frameAt) < time.Second/time.Duration(b.fps) || b.tokens < float64(len(jpeg)) {
		b.mu.Unlock()
		return nil
	}
	if f.Width > b.maxWidth || f.Height > b.maxHeight {
		b.mu.Unlock()
		_ = s.Reset("EMSGSIZE")
		b.clearStream(s)
		return nil
	}
	b.frameAt = now
	b.tokens -= float64(len(jpeg))
	f.Launch = ""
	f.Connection = ""
	b.mu.Unlock()
	if !b.writeMu.TryLock() {
		return nil
	}
	defer b.writeMu.Unlock()
	if generation != b.generation.Load() {
		return nil
	}
	conn := &frameConn{Conn: s.Conn(), s: s, b: b, generation: generation, started: started, deadline: time.Now().Add(2 * time.Second)}
	if e := b.writeFrame(conn, f, jpeg, 2*time.Second); e != nil {
		switch {
		case errors.Is(e, ErrAccess) && conn.begun:
			if b.takeStream(s, generation) {
				_ = s.Reset("ETIMEDOUT")
			}
		case errors.Is(e, errHeld), errors.Is(e, ErrAccess):
		case errors.Is(e, os.ErrDeadlineExceeded):
			b.revokeGrant("stalled", "ETIMEDOUT", generation.binding)
		default:
			_ = s.Reset("ETIMEDOUT")
			b.clearStream(s)
		}
		return nil
	}
	return nil
}

var errLate = errors.New("late frame")
var errHeld = errors.New("frame held too long")

func (b *Broker) lateLocked(f Frame, jpeg, header []byte) error {
	target, limits, until := b.revoked, b.revokedLimits, b.revokedUntil
	if b.binding != nil {
		pending := b.generation.Load()
		if pending == nil || pending.binding != b.binding || pending.until.IsZero() {
			return ErrAccess
		}
		target, limits, until = b.binding, b.limits, pending.until
	}
	if b.closed.Load() || header == nil || target == nil || !time.Now().Before(until) || len(header) > limits.HeaderBytes || !canonicalFrame(header) {
		return ErrAccess
	}
	if e := CheckFrame(f, jpeg, *target, b.frameSeq, limits); e != nil {
		return e
	}
	b.frameSeq = f.Seq
	return errLate
}

func canonicalFrame(header []byte) bool {
	exact := func(raw []byte, keys ...string) map[string]json.RawMessage {
		var m map[string]json.RawMessage
		if json.Unmarshal(raw, &m) != nil || len(m) != len(keys) {
			return nil
		}
		for _, k := range keys {
			if _, ok := m[k]; !ok {
				return nil
			}
		}
		return m
	}
	m := exact(header, "type", "v", "binding", "frameSeq", "capturedMonoMs", "width", "height", "codec", "launch", "connection")
	return m != nil && exact(m["binding"], "link", "session", "source", "grantEpoch", "sourceEpoch", "protectionEpoch") != nil
}

func parseOpen(payload []byte) (Open, error) {
	var o Open
	if e := Strict(payload, &o, HeaderBytes); e != nil {
		return o, e
	}
	if o.V != 1 || o.Kind != Cap || !o.Binding.Valid() {
		return o, ErrProtocol
	}
	if o.MaxFPS == 0 {
		o.MaxFPS = 5
	}
	if o.MaxWidth == 0 {
		o.MaxWidth = LongEdge
	}
	if o.MaxHeight == 0 {
		o.MaxHeight = LongEdge
	}
	if o.MaxFPS < 1 || o.MaxFPS > 10 || o.MaxWidth < 1 || o.MaxHeight < 1 || o.MaxWidth > LongEdge || o.MaxHeight > LongEdge {
		return o, errors.New("EINVAL")
	}

	return o, nil
}

func (b *Broker) checkImageLease() {
	b.mu.Lock()
	if b.lastImage.IsZero() || time.Since(b.lastImage) <= 2*time.Second || !b.ownsLocked(b.binding) {
		b.mu.Unlock()
		return
	}
	b.detachLocked("stalled", "EACCES", nil, false, b.invalidate())
}

func validGrantShape(b Binding, scope string, l Limits) bool {
	return b.Valid() && l.Valid() && (scope == "window" || scope == "display")
}

type linkRegistration struct {
	link        *link.Link
	id          string
	fingerprint string
}

func (b *Broker) registrationSnapshot(l *link.Link) (*linkRegistration, error) {
	b.mu.Lock()
	if b.closed.Load() || b.l != l || l == nil || l.Err() != nil {
		b.mu.Unlock()
		return nil, ErrStale
	}
	id := b.linkID
	b.mu.Unlock()
	cert := l.PeerConnection().SCTP().Transport().GetRemoteCertificate()
	if len(cert) == 0 {
		return nil, ErrAccess
	}
	sum := sha256.Sum256(cert)
	r := &linkRegistration{l, id, hex.EncodeToString(sum[:])}
	if !b.registrationCurrent(r) {
		return nil, ErrStale
	}
	return r, nil
}
func (b *Broker) registrationCurrent(r *linkRegistration) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.registrationCurrentLocked(r)
}
func (b *Broker) registrationCurrentLocked(r *linkRegistration) bool {
	return r != nil && !b.closed.Load() && b.l == r.link && b.linkID == r.id && r.link.Err() == nil
}
func (b *Broker) completeRegistration(r *linkRegistration) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.registrationCurrentLocked(r) {
		return false
	}
	b.registeredID = r.id
	select {
	case <-b.registrationReady:
	default:
		close(b.registrationReady)
	}
	return true
}
func (b *Broker) awaitRegistration(ctx context.Context, id string, stop <-chan struct{}) error {
	b.mu.Lock()
	if !b.registrationRequired {
		b.mu.Unlock()
		return nil
	}
	if b.l == nil || b.linkID != id {
		b.mu.Unlock()
		return ErrStale
	}
	ready := b.registrationReady
	b.mu.Unlock()
	select {
	case <-ready:
	case <-stop:
		return ErrAccess
	case <-ctx.Done():
		return ErrAccess
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed.Load() || b.linkID != id || b.registeredID != id {
		return ErrStale
	}
	return nil
}

func (b *Broker) revokeLink(l *link.Link, reason string) {
	b.mu.Lock()
	if b.l != l || l == nil {
		b.mu.Unlock()
		return
	}
	id := b.linkID
	b.mu.Unlock()
	b.revokeExpected(reason, &stopExpectation{link: l, id: id, linkOnly: true}, true)
}
