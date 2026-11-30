package trayleader

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/lease"
	"github.com/ai-ecoverse/slicc-cli/internal/link"
	"github.com/ai-ecoverse/slicc-cli/internal/signal/tray"
	"github.com/coder/websocket"
	"github.com/pion/sdp/v3"
	"github.com/pion/webrtc/v4"
)

var (
	ErrLost     = errors.New("trayleader: the hub connection was lost")
	ErrIdle     = errors.New("trayleader: the hub stopped answering")
	ErrPeerLost = errors.New("trayleader: the broker link was lost")
	ErrClosed   = errors.New("trayleader: closed")
)

var (
	pingEvery      = 20 * time.Second
	idleBound      = 60 * time.Second
	bootstrapBound = 20 * time.Second
	sendBound      = 5 * time.Second
)

const (
	maxEarlyICE   = 32
	maxICEServers = 8
	maxICEURLs    = 4
	maxField      = 512
)

var signalID = regexp.MustCompile(`^[\x21-\x7e]{1,128}$`)

type EventKind string

const (
	EventRefused      EventKind = "refused"
	EventBusy         EventKind = "busy"
	EventPinMismatch  EventKind = "pin-mismatch"
	EventLeafMismatch EventKind = "leaf-mismatch"
	EventPeerRefused  EventKind = "peer-refused"
	EventFailed       EventKind = "failed"
	EventLinked       EventKind = "linked"
)

type Event struct {
	Kind      EventKind
	Bootstrap string
	Detail    string
}

type Config struct {
	Hub         string
	Certificate webrtc.Certificate
	BrokerPin   string
	Name        string
	Version     string
	API         link.PeerConnectionFactory
	HTTP        *http.Client
	Logf        func(string, ...any)
	OnEvent     func(Event)
}

type Peer struct {
	Link  *link.Link
	Hello link.Hello
}

type Leader struct {
	cfg          Config
	pin          string
	trayID       string
	controllerID string
	join         string
	conn         *websocket.Conn
	ctx          context.Context
	cancel       context.CancelFunc
	sendMu       sync.Mutex
	pingEvery    time.Duration
	idleBound    time.Duration
	bootBound    time.Duration

	mu       sync.Mutex
	pending  *attempt
	live     *attempt
	peer     *Peer
	linked   chan struct{}
	lastPong time.Time
	done     chan struct{}
	err      error
}

func normalizePin(raw string) (string, error) {
	pin := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(raw), ":", ""))
	b, err := hex.DecodeString(pin)
	if err != nil || len(b) != 32 {
		return "", errors.New("trayleader: the broker fingerprint must be a full SHA-256")
	}
	return pin, nil
}

func Start(ctx context.Context, cfg Config) (*Leader, error) {
	hub, err := canonicalHub(cfg.Hub)
	if err != nil {
		return nil, err
	}
	pin, err := normalizePin(cfg.BrokerPin)
	if err != nil {
		return nil, err
	}
	if fps, err := cfg.Certificate.GetFingerprints(); err != nil || len(fps) == 0 {
		return nil, errors.New("trayleader: no launcher certificate")
	}
	if cfg.Logf == nil {
		cfg.Logf = func(string, ...any) {}
	}
	c := hubClient(cfg.HTTP)
	sctx, cancel := context.WithTimeout(ctx, setupBound)
	defer cancel()
	t, err := createTray(sctx, c, hub)
	if err != nil {
		return nil, err
	}
	id := newControllerID()
	ws, err := claim(sctx, c, hub, t, id)
	if err != nil {
		return nil, err
	}
	conn, res, err := websocket.Dial(sctx, ws.String(), &websocket.DialOptions{HTTPClient: c})
	if err != nil {
		if res != nil {
			return nil, fmt.Errorf("%w: leader socket status %d", ErrHub, res.StatusCode)
		}
		return nil, fmt.Errorf("%w: leader socket: %s", ErrHub, scrubErr(err))
	}
	conn.SetReadLimit(maxBody)
	_, data, err := conn.Read(sctx)
	var first struct {
		Type         string `json:"type"`
		TrayID       string `json:"trayId"`
		ControllerID string `json:"controllerId"`
	}
	if err != nil || json.Unmarshal(data, &first) != nil || first.Type != "leader.connected" || first.TrayID != t.trayID || first.ControllerID != id {
		_ = conn.CloseNow()
		return nil, ErrConnected
	}
	l := &Leader{cfg: cfg, pin: pin, trayID: t.trayID, controllerID: id, join: t.join, conn: conn, linked: make(chan struct{}), done: make(chan struct{}), lastPong: time.Now(), pingEvery: pingEvery, idleBound: idleBound, bootBound: bootstrapBound}
	l.ctx, l.cancel = context.WithCancel(context.Background())
	go l.readLoop()
	go l.keepalive()
	return l, nil
}

func (l *Leader) JoinURL() string { return l.join }

func (l *Leader) Done() <-chan struct{} { return l.done }

func (l *Leader) Err() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.err
}

func (l *Leader) Close() { l.fail(ErrClosed) }

func (l *Leader) Peer(ctx context.Context) (*Peer, error) {
	select {
	case <-l.linked:
		l.mu.Lock()
		defer l.mu.Unlock()
		if l.err != nil {
			return nil, l.err
		}
		return l.peer, nil
	case <-l.done:
		return nil, l.Err()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (l *Leader) fail(err error) {
	l.mu.Lock()
	if l.err != nil {
		l.mu.Unlock()
		return
	}
	l.err = err
	p, v := l.pending, l.live
	l.pending, l.live = nil, nil
	close(l.done)
	l.mu.Unlock()
	l.cancel()
	_ = l.conn.CloseNow()
	if p != nil {
		p.close()
	}
	if v != nil {
		v.close()
	}
}

func (l *Leader) event(kind EventKind, bootstrap, detail string) {
	if l.cfg.OnEvent != nil {
		l.cfg.OnEvent(Event{Kind: kind, Bootstrap: bootstrap, Detail: detail})
	}
}

func (l *Leader) send(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	l.sendMu.Lock()
	defer l.sendMu.Unlock()
	ctx, cancel := context.WithTimeout(l.ctx, sendBound)
	defer cancel()
	if err := l.conn.Write(ctx, websocket.MessageText, b); err != nil {
		go l.fail(ErrLost)
		return err
	}
	return nil
}

func (l *Leader) readLoop() {
	for {
		_, data, err := l.conn.Read(l.ctx)
		if err != nil {
			l.fail(ErrLost)
			return
		}
		l.handle(data)
	}
}

func (l *Leader) keepalive() {
	t := time.NewTicker(l.pingEvery)
	defer t.Stop()
	for {
		select {
		case <-l.done:
			return
		case <-t.C:
		}
		l.mu.Lock()
		quiet := time.Since(l.lastPong)
		l.mu.Unlock()
		if quiet > l.idleBound {
			l.fail(ErrIdle)
			return
		}
		_ = l.send(map[string]string{"type": "ping"})
	}
}

func (l *Leader) handle(data []byte) {
	var m struct {
		Type   string `json:"type"`
		TrayID string `json:"trayId"`
	}
	if json.Unmarshal(data, &m) != nil {
		return
	}
	switch m.Type {
	case "pong":
		if m.TrayID == l.trayID {
			l.mu.Lock()
			l.lastPong = time.Now()
			l.mu.Unlock()
		}
	case "follower.join_requested":
		l.onJoin(data)
	case "bootstrap.answer":
		l.onAnswer(data)
	case "bootstrap.ice_candidate":
		l.onRemoteICE(data)
	}
}

func (l *Leader) refuse(controllerID, bootstrapID, code, message string, kind EventKind) {
	_ = l.send(map[string]any{"type": "bootstrap.failed", "controllerId": controllerID, "bootstrapId": bootstrapID, "code": code, "message": message, "retryable": false, "retryAfterMs": nil})
	l.event(kind, bootstrapID, message)
}

func (l *Leader) onJoin(data []byte) {
	var j struct {
		TrayID       string           `json:"trayId"`
		ControllerID string           `json:"controllerId"`
		Runtime      string           `json:"runtime"`
		BootstrapID  string           `json:"bootstrapId"`
		IceServers   []tray.ICEServer `json:"iceServers"`
		Trust        *string          `json:"trust"`
		Biscotto     json.RawMessage  `json:"biscotto"`
	}
	if json.Unmarshal(data, &j) != nil || j.TrayID != l.trayID || !signalID.MatchString(j.ControllerID) || !signalID.MatchString(j.BootstrapID) {
		return
	}
	guest := len(j.Biscotto) > 0 && string(j.Biscotto) != "null"
	if j.Runtime != FollowerRuntime || j.Trust == nil || *j.Trust != "full" || guest {
		l.refuse(j.ControllerID, j.BootstrapID, "UNTRUSTED", "this tray links only a full slicc lease broker", EventRefused)
		return
	}
	servers, ok := iceConfig(j.IceServers)
	if !ok {
		l.refuse(j.ControllerID, j.BootstrapID, "UNTRUSTED", "the hub's ICE servers were refused", EventRefused)
		return
	}
	l.mu.Lock()
	if l.err != nil {
		l.mu.Unlock()
		return
	}
	if l.live != nil || l.pending != nil {
		l.mu.Unlock()
		l.refuse(j.ControllerID, j.BootstrapID, "LEADER_BUSY", "this tray already has its broker", EventBusy)
		return
	}
	a := &attempt{l: l, controllerID: j.ControllerID, bootstrapID: j.BootstrapID}
	l.pending = a
	l.mu.Unlock()
	go a.run(servers)
}

func iceConfig(in []tray.ICEServer) ([]webrtc.ICEServer, bool) {
	if len(in) > maxICEServers {
		return nil, false
	}
	var out []webrtc.ICEServer
	for _, s := range in {
		if len(s.URLs) == 0 || len(s.URLs) > maxICEURLs || len(s.Username) > maxField || len(s.Credential) > maxField {
			return nil, false
		}
		for _, u := range s.URLs {
			scheme, rest, ok := strings.Cut(u, ":")
			if !ok || rest == "" || len(u) > maxField || strings.ContainsAny(u, " \t\r\n/@") || scheme != "stun" && scheme != "turn" && scheme != "turns" {
				return nil, false
			}
		}
		out = append(out, webrtc.ICEServer{URLs: slices.Clone(s.URLs), Username: s.Username, Credential: s.Credential})
	}
	return out, true
}

func (l *Leader) attemptFor(controllerID, bootstrapID string) *attempt {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, a := range []*attempt{l.pending, l.live} {
		if a != nil && a.controllerID == controllerID && a.bootstrapID == bootstrapID {
			return a
		}
	}
	return nil
}

func (l *Leader) onAnswer(data []byte) {
	var m struct {
		TrayID       string `json:"trayId"`
		ControllerID string `json:"controllerId"`
		BootstrapID  string `json:"bootstrapId"`
		Answer       *struct {
			Type string `json:"type"`
			SDP  string `json:"sdp"`
		} `json:"answer"`
	}
	if json.Unmarshal(data, &m) != nil || m.TrayID != l.trayID {
		return
	}
	a := l.attemptFor(m.ControllerID, m.BootstrapID)
	if a == nil {
		return
	}
	if m.Answer == nil || m.Answer.Type != "answer" {
		a.answer("")
		return
	}
	a.answer(m.Answer.SDP)
}

func (l *Leader) onRemoteICE(data []byte) {
	var m struct {
		TrayID       string          `json:"trayId"`
		ControllerID string          `json:"controllerId"`
		BootstrapID  string          `json:"bootstrapId"`
		Candidate    *tray.Candidate `json:"candidate"`
	}
	if json.Unmarshal(data, &m) != nil || m.TrayID != l.trayID || m.Candidate == nil || m.Candidate.Candidate == "" || len(m.Candidate.Candidate) > maxField*2 {
		return
	}
	if a := l.attemptFor(m.ControllerID, m.BootstrapID); a != nil {
		a.remote(webrtc.ICECandidateInit{Candidate: m.Candidate.Candidate, SDPMid: m.Candidate.SDPMid, SDPMLineIndex: m.Candidate.SDPMLineIndex, UsernameFragment: m.Candidate.UsernameFragment})
	}
}

func answerPinned(text, pin string) bool {
	var d sdp.SessionDescription
	if d.UnmarshalString(text) != nil {
		return false
	}
	var fps []string
	collect := func(attrs []sdp.Attribute) {
		for _, a := range attrs {
			if a.Key == "fingerprint" {
				fps = append(fps, a.Value)
			}
		}
	}
	collect(d.Attributes)
	for _, m := range d.MediaDescriptions {
		collect(m.Attributes)
	}
	if len(fps) == 0 {
		return false
	}
	for _, v := range fps {
		alg, val, ok := strings.Cut(strings.TrimSpace(v), " ")
		if !ok || !strings.EqualFold(alg, "sha-256") || strings.ToLower(strings.ReplaceAll(strings.TrimSpace(val), ":", "")) != pin {
			return false
		}
	}
	return true
}

type attempt struct {
	l            *Leader
	controllerID string
	bootstrapID  string

	mu        sync.Mutex
	pc        *webrtc.PeerConnection
	link      *link.Link
	offered   bool
	answered  bool
	remoteSet bool
	closed    bool
	localICE  []webrtc.ICECandidateInit
	remoteICE []webrtc.ICECandidateInit
}

func (a *attempt) newPC(cfg webrtc.Configuration) (*webrtc.PeerConnection, error) {
	api := a.l.cfg.API
	if api == nil {
		api = link.NewAPI(link.APIOptions{Logf: a.l.cfg.Logf})
	}
	if contextual, ok := api.(interface {
		NewPeerConnectionContext(context.Context, webrtc.Configuration) (*webrtc.PeerConnection, error)
	}); ok {
		return contextual.NewPeerConnectionContext(a.l.ctx, cfg)
	}
	return api.NewPeerConnection(cfg)
}

func (a *attempt) run(servers []webrtc.ICEServer) {
	pc, err := a.newPC(webrtc.Configuration{Certificates: []webrtc.Certificate{a.l.cfg.Certificate}, ICEServers: servers})
	if err != nil {
		a.abort("BOOTSTRAP_FAILED", "the launcher could not start WebRTC", EventFailed)
		return
	}
	lk, err := link.New(pc, link.RolePage, link.Options{Hello: link.Hello{Name: a.l.cfg.Name, Version: a.l.cfg.Version, Caps: []string{link.LeaseCap}}, Logf: a.l.cfg.Logf})
	if err != nil {
		_ = pc.Close()
		a.abort("BOOTSTRAP_FAILED", "the launcher could not start its link", EventFailed)
		return
	}
	a.mu.Lock()
	a.pc, a.link = pc, lk
	closed := a.closed
	a.mu.Unlock()
	if closed {
		_ = lk.Close()
		return
	}
	pc.OnICECandidate(func(c *webrtc.ICECandidate) {
		if c != nil {
			a.local(c.ToJSON())
		}
	})
	offer, err := pc.CreateOffer(nil)
	if err == nil {
		err = pc.SetLocalDescription(offer)
	}
	if err != nil {
		a.abort("BOOTSTRAP_FAILED", "the launcher could not make an offer", EventFailed)
		return
	}
	a.mu.Lock()
	a.offered = true
	a.mu.Unlock()
	if a.l.send(map[string]any{"type": "bootstrap.offer", "controllerId": a.controllerID, "bootstrapId": a.bootstrapID, "offer": map[string]string{"type": "offer", "sdp": offer.SDP}}) != nil {
		a.close()
		return
	}
	a.mu.Lock()
	early := a.localICE
	a.localICE = nil
	a.mu.Unlock()
	for _, c := range early {
		a.sendCandidate(c)
	}
	timer := time.NewTimer(a.l.bootBound)
	defer timer.Stop()
	select {
	case <-lk.Ready():
		a.accept()
	case <-lk.Done():
		a.abort("BOOTSTRAP_FAILED", "the link to the broker failed", EventFailed)
	case <-timer.C:
		a.abort("BOOTSTRAP_TIMEOUT", "the broker did not link in time", EventFailed)
	case <-a.l.done:
		a.close()
	}
}

func (a *attempt) local(c webrtc.ICECandidateInit) {
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return
	}
	if !a.offered || a.localICE != nil {
		if len(a.localICE) < maxEarlyICE {
			a.localICE = append(a.localICE, c)
		}
		a.mu.Unlock()
		return
	}
	a.mu.Unlock()
	a.sendCandidate(c)
}

func (a *attempt) sendCandidate(c webrtc.ICECandidateInit) {
	_ = a.l.send(map[string]any{"type": "bootstrap.ice_candidate", "controllerId": a.controllerID, "bootstrapId": a.bootstrapID, "candidate": tray.Candidate{Candidate: c.Candidate, SDPMid: c.SDPMid, SDPMLineIndex: c.SDPMLineIndex, UsernameFragment: c.UsernameFragment}})
}

func (a *attempt) answer(text string) {
	a.mu.Lock()
	if a.closed || a.answered || !a.offered || a.pc == nil {
		a.mu.Unlock()
		return
	}
	a.answered = true
	pc := a.pc
	a.mu.Unlock()
	if text == "" || len(text) > maxBody || !answerPinned(text, a.l.pin) {
		a.abort("UNTRUSTED", "the broker's fingerprint is not the one the owner gave", EventPinMismatch)
		return
	}
	if err := pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: text}); err != nil {
		a.abort("BOOTSTRAP_FAILED", "the broker's answer was refused", EventFailed)
		return
	}
	a.mu.Lock()
	a.remoteSet = true
	queued := a.remoteICE
	a.remoteICE = nil
	a.mu.Unlock()
	for _, c := range queued {
		_ = pc.AddICECandidate(c)
	}
}

func (a *attempt) remote(c webrtc.ICECandidateInit) {
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return
	}
	if !a.remoteSet {
		if len(a.remoteICE) < maxEarlyICE {
			a.remoteICE = append(a.remoteICE, c)
		}
		a.mu.Unlock()
		return
	}
	pc := a.pc
	a.mu.Unlock()
	_ = pc.AddICECandidate(c)
}

func (a *attempt) accept() {
	l := a.l
	if !lease.PinMatches(a.pc, l.pin) {
		a.abort("UNTRUSTED", "the broker's certificate is not the one the owner gave", EventLeafMismatch)
		return
	}
	h, ok := a.link.PeerHello()
	if !ok || h.V != link.Version || h.Role != link.RoleNode || !slices.Equal(h.Caps, []string{link.LeaseCap}) || !releasedAtLeast(h.Version, MinFollower) {
		a.abort("", "the broker is not a released slicc "+MinFollower+" or later (it reports "+quoteVersion(h.Version)+")", EventPeerRefused)
		return
	}
	l.mu.Lock()
	if l.err != nil || l.pending != a {
		l.mu.Unlock()
		a.close()
		return
	}
	l.pending, l.live = nil, a
	l.peer = &Peer{Link: a.link, Hello: h}
	close(l.linked)
	l.mu.Unlock()
	l.event(EventLinked, a.bootstrapID, "broker "+quoteVersion(h.Version))
	go func() {
		select {
		case <-a.link.Done():
			l.fail(ErrPeerLost)
		case <-l.done:
		}
	}()
}

func quoteVersion(v string) string {
	if len(v) > 32 {
		v = v[:32]
	}
	return strconv.Quote(v)
}

func (a *attempt) close() bool {
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return false
	}
	a.closed = true
	lk, pc := a.link, a.pc
	a.mu.Unlock()
	if lk != nil {
		_ = lk.Close()
	} else if pc != nil {
		_ = pc.Close()
	}
	return true
}

func (a *attempt) abort(code, message string, kind EventKind) {
	if !a.close() {
		return
	}
	l := a.l
	l.mu.Lock()
	if l.pending == a {
		l.pending = nil
	}
	l.mu.Unlock()
	if code != "" {
		l.refuse(a.controllerID, a.bootstrapID, code, message, kind)
		return
	}
	l.event(kind, a.bootstrapID, message)
}
