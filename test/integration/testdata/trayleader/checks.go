package trayleader

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/link"
	"github.com/ai-ecoverse/slicc-cli/internal/signal/tray"
	"github.com/pion/webrtc/v4"
)

func waitSignal(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(25 * time.Second):
		t.Fatal("fixture barrier did not complete")
	}
}

func (h *lhub) await(t *testing.T, observed func() bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	for {
		h.mu.Lock()
		ok, ch := observed(), h.changed
		h.mu.Unlock()
		if ok {
			return
		}
		select {
		case <-ch:
		case <-ctx.Done():
			t.Fatal("hub did not receive the expected frame")
		}
	}
}

func (h *lhub) outcome(t *testing.T, id string) string {
	t.Helper()
	var state string
	h.await(t, func() bool {
		b := h.boots[id]
		if b.failure != nil {
			if retry, ok := b.failure["retryable"].(bool); !ok || retry {
				state = "retryable"
			} else {
				state, _ = b.failure["code"].(string)
			}
			return true
		}
		state = b.state
		return state == "offered"
	})
	return state
}

type routeProbe struct {
	origin         string
	total, foreign atomic.Int32
	transport      http.RoundTripper
}

func (p *routeProbe) RoundTrip(r *http.Request) (*http.Response, error) {
	p.total.Add(1)
	if r.URL.Scheme+"://"+r.URL.Host != p.origin {
		p.foreign.Add(1)
	}
	return p.transport.RoundTrip(r)
}

func TestLeaderTypedOrigin(t *testing.T) {
	for _, c := range []struct{ raw, canonical, cap string }{
		{"http://[0:0:0:0:0:0:0:1]:80", "http://[::1]", "ws://[::1]/controller/token"},
		{"https://hub.example:443", "https://hub.example", "wss://hub.example:443/controller/token"},
		{"https://xn--bcher-kva.example", "https://xn--bcher-kva.example", "wss://xn--bcher-kva.example/controller/token"},
	} {
		o, err := tray.ParseOrigin(c.raw)
		if err != nil || o.String() != c.canonical {
			t.Fatal("valid typed origin refused")
		}
		if _, err = o.Capability(c.cap, true); err != nil {
			t.Fatal("matching socket refused")
		}
	}
	for _, raw := range []string{"https://host:", "https://host?", "https://host#", "https://a..b", "https://-a.example", "https://a_b", "https://[host]", "https://[fe80::1%25zone]", "https://a:0001", "https://host/"} {
		if _, err := tray.ParseOrigin(raw); !errors.Is(err, tray.ErrTypedOrigin) {
			t.Fatal("invalid typed origin accepted")
		}
	}
	t.Log(rowPhase)
}

func TestLeaderDiagnostics(t *testing.T) {
	const canary = "not-a-capability-CANARY"
	for _, stage := range []string{"Typed", "Certificate", "MissingKey", "MismatchedKey", "Create", "CapabilityName", "Claim", "Socket"} {
		t.Run(stage, func(t *testing.T) {
			h := newLHub(t)
			cfg := rowConfig(h, rowCert(t), strings.Repeat("ab", 32), &recorder{})
			probe := &routeProbe{origin: h.srv.URL, transport: h.srv.Client().Transport}
			cfg.HTTP = &http.Client{Transport: probe}
			cause, n := ErrHub, 1
			switch stage {
			case "Typed":
				cfg.Hub = h.srv.URL + "/join/" + canary
				cause, n = tray.ErrTypedOrigin, 0
			case "Certificate":
				cfg.Certificate = webrtc.Certificate{}
				cause, n = ErrCertificate, 0
			case "MissingKey", "MismatchedKey":
				encoded, err := cfg.Certificate.PEM()
				if err != nil {
					t.Fatal("fixture certificate")
				}
				pair, err := tls.X509KeyPair([]byte(encoded), []byte(encoded))
				if err != nil || pair.Leaf == nil {
					t.Fatal("fixture key pair")
				}
				if stage == "MissingKey" {
					pair.PrivateKey = nil
				} else {
					key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
					if err != nil {
						t.Fatal("fixture key")
					}
					pair.PrivateKey = key
				}
				cfg.Certificate = webrtc.CertificateFromX509(pair.PrivateKey, pair.Leaf)
				cause, n = ErrCertificate, 0
			case "Create":
				h.createRedirect = "http://%zz/" + canary
			case "CapabilityName":
				h.createMutate = func(c map[string]any) { c[canary] = map[string]any{} }
			case "Claim":
				h.claimRedirect = "http://%zz/" + canary
				cause, n = ErrClaim, 2
			case "Socket":
				h.wsRedirect = "http://%zz/" + canary
				n = 3
			}
			l, err := Start(t.Context(), cfg)
			if l != nil {
				l.Close()
			}
			if !errors.Is(err, cause) || int(probe.total.Load()) != n {
				t.Fatal("wrong configuration or setup disposition")
			}
			diag := err.Error() + strings.Join(h.requests(), " ")
			if strings.Contains(diag, canary) || strings.Contains(diag, h.srv.URL) {
				t.Fatal("diagnostic contains rejected input")
			}
			h.with(func() {
				for _, secret := range []string{h.joinTok, h.ctrlTok, h.leaderKey} {
					if secret != "" && strings.Contains(diag, secret) {
						t.Error("diagnostic contains capability material")
					}
				}
			})
			t.Log(rowPhase)
		})
	}
}

func TestLeaderRelayConfig(t *testing.T) {
	urls := []string{"turn:relay.example:3478?transport=udp", "turn:relay.example:3478?transport=tcp", "turns:relay.example:5349?transport=tcp", "turn:relay.example:80?transport=tcp", "turns:relay.example:443?transport=tcp"}
	cfg, ok := iceConfig([]tray.ICEServer{{URLs: []string{"stun:stun.example:3478"}}, {URLs: urls, Username: "user", Credential: "credential"}})
	if !ok || len(cfg) != 2 || !slices.Equal(cfg[1].URLs, urls) || cfg[1].Username != "user" || cfg[1].Credential != "credential" {
		t.Fatal("separate STUN and TURN configuration lost")
	}
	t.Log(rowPhase)
}

func TestLeaderOfferOutbox(t *testing.T) {
	var o offerOutbox
	var order []string
	var mu sync.Mutex
	record := func(s string) { mu.Lock(); defer mu.Unlock(); order = append(order, s) }
	send := func(c webrtc.ICECandidateInit) { record(c.Candidate) }
	o.candidate(webrtc.ICECandidateInit{Candidate: "early"}, send)
	writing, trying, done, offered := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(offered)
		_ = o.offer(func() error { close(writing); <-trying; record("offer"); return nil }, send)
	}()
	go func() {
		defer close(done)
		<-writing
		close(trying)
		o.candidate(webrtc.ICECandidateInit{Candidate: "concurrent"}, send)
	}()
	waitSignal(t, done)
	waitSignal(t, offered)
	o.candidate(webrtc.ICECandidateInit{Candidate: "late"}, send)
	if !slices.Equal(order, []string{"offer", "early", "concurrent", "late"}) {
		t.Fatal("candidates overtook the offer or one another")
	}
	t.Log(rowPhase)
}

type acquireFunc func(context.Context, webrtc.Configuration) (*webrtc.PeerConnection, error)

func (f acquireFunc) NewPeerConnectionContext(ctx context.Context, c webrtc.Configuration) (*webrtc.PeerConnection, error) {
	return f(ctx, c)
}

func TestLeaderAdmissionDeadline(t *testing.T) {
	rowBounds(t)
	bootstrapBound = time.Second
	h := newLHub(t)
	cfg := rowConfig(h, rowCert(t), strings.Repeat("ab", 32), &recorder{})
	base := cfg.API
	entered, canceled := make(chan struct{}), make(chan struct{})
	var late *webrtc.PeerConnection
	cfg.API = acquireFunc(func(ctx context.Context, c webrtc.Configuration) (*webrtc.PeerConnection, error) {
		close(entered)
		<-ctx.Done()
		close(canceled)
		var err error
		late, err = base.NewPeerConnectionContext(context.Background(), c)
		return late, err
	})
	l := startRow(t, cfg)
	id := h.inject("waiting", nil)
	waitSignal(t, entered)
	l.mu.Lock()
	a := l.pending
	l.mu.Unlock()
	if a == nil {
		t.Fatal("missing admission")
	}
	if h.outcome(t, id) != "BOOTSTRAP_TIMEOUT" {
		t.Fatal("acquisition did not time out at the bootstrap deadline")
	}
	waitSignal(t, canceled)
	waitSignal(t, a.done)
	if late == nil || late.ConnectionState() != webrtc.PeerConnectionStateClosed || l.Err() != nil {
		t.Fatal("late resource retained or leader lost")
	}
	t.Log(rowPhase)
}

func TestLeaderHubErrors(t *testing.T) {
	rowBounds(t)
	h := newLHub(t)
	cfg := rowConfig(h, rowCert(t), strings.Repeat("ab", 32), &recorder{})
	base := cfg.API
	var calls atomic.Int32
	cfg.API = acquireFunc(func(ctx context.Context, c webrtc.Configuration) (*webrtc.PeerConnection, error) {
		calls.Add(1)
		return base.NewPeerConnectionContext(ctx, c)
	})
	l := startRow(t, cfg)
	id := h.inject("first", nil)
	if h.outcome(t, id) != "offered" {
		t.Fatal("missing offer")
	}
	a := l.attemptFor("first", id)
	if a == nil {
		t.Fatal("missing pending attempt")
	}
	h.mu.Lock()
	replay := h.joinRequested(h.boots[id], nil)
	h.mu.Unlock()
	h.toLeader(replay)
	for _, delta := range []map[string]any{{"trust": "guest"}, {"runtime": "unknown"}, {"iceServers": []tray.ICEServer{{URLs: []string{"https://invalid.example/"}}}}} {
		changed := maps.Clone(replay)
		maps.Copy(changed, delta)
		h.toLeader(changed)
	}
	missing := func(id string) {
		h.toLeader(map[string]string{"type": "error", "code": "BOOTSTRAP_NOT_FOUND", "bootstrapId": id})
	}
	missing("stale")
	if h.outcome(t, h.inject("different", nil)) != "LEADER_BUSY" || h.failureFor(id) != "" || l.attemptFor("first", id) != a || calls.Load() != 1 {
		t.Fatal("pending replay or unrelated error affected admission")
	}
	missing(id)
	waitSignal(t, a.done)
	h.toLeader(replay)
	if h.outcome(t, h.inject("barrier", map[string]any{"trust": "guest"})) != "UNTRUSTED" || calls.Load() != 1 || l.attemptFor("first", id) != nil {
		t.Fatal("replayed ended pair restarted acquisition")
	}
	next := h.inject("first", nil)
	if h.outcome(t, next) != "offered" || h.failureFor(id) != "" || a.ctx.Err() == nil || calls.Load() != 2 {
		t.Fatal("pruned pending bootstrap not discarded cleanly")
	}
	h.toLeader(map[string]string{"type": "error", "code": "INVALID_JSON"})
	waitSignal(t, l.readerDone)
	waitSignal(t, h.wsGone)
	if !errors.Is(l.Err(), ErrControl) {
		t.Fatal("unscoped control error not terminal")
	}
	t.Log(rowPhase)
}

func TestLeaderRemoteDescription(t *testing.T) {
	fp := strings.Repeat("AB:", 31) + "AB"
	pin := strings.Repeat("ab", 32)
	head := "v=0\r\no=- 1 1 IN IP4 127.0.0.1\r\ns=-\r\nt=0 0\r\n"
	attr := "a=fingerprint:sha-256 " + fp + "\r\n"
	for _, c := range []struct {
		name, text string
		calls      int
	}{{"Match", head + attr, 1}, {"OtherBroker", head + strings.Replace(attr, "AB:", "AC:", 1), 0}, {"SecondFingerprint", head + attr + strings.Replace(attr, "AB:", "AC:", 1), 0}, {"OtherAlgorithm", head + strings.Replace(attr, "sha-256", "sha-1", 1), 0}, {"NoFingerprint", head, 0}} {
		t.Run(c.name, func(t *testing.T) {
			n := 0
			kind := applyAnswer(c.text, pin, func(d webrtc.SessionDescription) error {
				n++
				if d.SDP != c.text || d.Type != webrtc.SDPTypeAnswer {
					t.Fatal("different answer applied")
				}
				return nil
			})
			t.Log(rowPhase)
			if n != c.calls {
				t.Fatal("trayleader reason: remote-description")
			}
			if (kind == EventPinMismatch) != (n == 0) {
				t.Fatal("wrong pin disposition")
			}
		})
	}
}

func TestLeaderPublication(t *testing.T) {
	h := link.Hello{V: 1, Role: "node", Caps: []string{"cdp-lease-v1"}, Version: "1.70.22"}
	if admitBroker(true, h, true) != EventLinked {
		t.Fatal("valid broker not admitted")
	}
	kind := admitBroker(false, h, true)
	t.Log(rowPhase)
	if kind != EventLeafMismatch {
		t.Fatal("trayleader reason: unverified-leaf")
	}
}

func TestLeaderHelloWire(t *testing.T) {
	const canary = "opaque-field-CANARY"
	for _, tc := range []struct {
		name   string
		change func(*link.Hello)
		want   EventKind
	}{
		{"Role", func(h *link.Hello) { h.Role = "page" }, EventFailed}, {"Protocol", func(h *link.Hello) { h.V = 2 }, EventPeerRefused}, {"Caps", func(h *link.Hello) { h.Caps = append(h.Caps, "net") }, EventFailed}, {"Version", func(h *link.Hello) { h.Version = "1.70.21" }, EventPeerRefused}, {"DevVersion", func(h *link.Hello) { h.Version = canary }, EventLinked}, {"Duplicate", func(*link.Hello) {}, EventLinked},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rowBounds(t)
			h := newLHub(t)
			cert := rowCert(t)
			rec := &recorder{}
			cfg := rowConfig(h, rowCert(t), certPin(t, cert), rec)
			var leaked atomic.Bool
			cfg.Logf = func(f string, v ...any) {
				if strings.Contains(fmt.Sprintf(f, v...), canary) {
					leaked.Store(true)
				}
			}
			l := startRow(t, cfg)
			id := h.inject(canary, nil)
			if h.outcome(t, id) != "offered" {
				t.Fatal("no offer")
			}
			h.mu.Lock()
			b := h.boots[id]
			first := b.events[0]
			offer, _ := first["offer"].(map[string]any)
			sdp, _ := offer["sdp"].(string)
			trayID := h.trayID
			h.mu.Unlock()
			if sdp == "" {
				t.Fatal("first signal was not the offer")
			}
			pc, err := cfg.API.NewPeerConnectionContext(t.Context(), webrtc.Configuration{Certificates: []webrtc.Certificate{cert}})
			if err != nil {
				t.Fatal("peer setup failed")
			}
			defer func() { _ = pc.Close() }()
			hello := link.Hello{V: 1, Role: "node", Caps: []string{"cdp-lease-v1"}, Version: "1.70.22", Name: canary}
			tc.change(&hello)
			raw, _ := json.Marshal(hello)
			control := make(chan *webrtc.DataChannel, 1)
			var extra atomic.Bool
			pc.OnDataChannel(func(dc *webrtc.DataChannel) {
				if dc.Label() != link.ControlName {
					extra.Store(true)
					return
				}
				dc.OnMessage(func(m webrtc.DataChannelMessage) {
					if !m.IsString {
						extra.Store(true)
						return
					}
					if dc.SendText(string(raw)) == nil {
						select {
						case control <- dc:
						default:
						}
					}
				})
			})
			if pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: sdp}) != nil {
				t.Fatal("peer refused offer")
			}
			var candidate webrtc.ICECandidateInit
			h.await(t, func() bool {
				for _, ev := range b.events {
					c, _ := ev["candidate"].(map[string]any)
					if v, _ := c["candidate"].(string); v != "" {
						candidate.Candidate = v
						return true
					}
				}
				return false
			})
			if pc.AddICECandidate(candidate) != nil {
				t.Fatal("peer refused candidate")
			}
			gathered := webrtc.GatheringCompletePromise(pc)
			answer, err := pc.CreateAnswer(nil)
			if err != nil || pc.SetLocalDescription(answer) != nil {
				t.Fatal("could not answer")
			}
			waitSignal(t, gathered)
			send := func(controller, boot, sdp string) {
				h.toLeader(map[string]any{"type": "bootstrap.answer", "trayId": trayID, "controllerId": controller, "bootstrapId": boot, "answer": map[string]string{"type": "answer", "sdp": sdp}})
			}
			send("stale", id, "invalid")
			send(canary, "stale", "invalid")
			send(canary, id, pc.LocalDescription().SDP)
			var dc *webrtc.DataChannel
			select {
			case dc = <-control:
			case <-time.After(10 * time.Second):
				t.Fatal("broker did not receive HELLO and send its HELLO response")
			}
			e := rec.wait(t, 10*time.Second, EventPeerRefused, EventFailed, EventLinked, EventPinMismatch)
			if e.Kind != tc.want {
				t.Fatal("wrong HELLO disposition")
			}
			if e.Kind == EventLinked {
				if dc.SendText(string(raw)) != nil {
					t.Fatal("duplicate HELLO not sent")
				}
				waitSignal(t, l.Done())
				if !errors.Is(l.Err(), ErrPeerLost) {
					t.Fatal("duplicate HELLO did not end the link")
				}
			}
			if extra.Load() || leaked.Load() || strings.Contains(fmt.Sprint(rec.all()), canary) {
				t.Fatal("unexpected data channel, frame or peer-controlled diagnostic")
			}
			t.Log(rowPhase)
		})
	}
}
