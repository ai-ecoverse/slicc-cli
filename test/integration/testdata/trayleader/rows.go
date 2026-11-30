package trayleader

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/link"
	"github.com/ai-ecoverse/slicc-cli/internal/signal/tray"
	"github.com/coder/websocket"
	"github.com/pion/webrtc/v4"
)

const (
	rowFollowersEnv = "SLICC_TRAYLEADER_FOLLOWERS"
	rowPhase        = "trayleader phase reached"
	rowLabel        = "tl"
)

type lboot struct {
	id, controller, runtime, state string
	events                         []map[string]any
	failure                        map[string]any
}

type lhub struct {
	t   *testing.T
	srv *httptest.Server
	mu  sync.Mutex

	createStatus   int
	createMutate   func(caps map[string]any)
	createRedirect string
	claimStatus    int
	claimMutate    func(reply map[string]any)
	claimRedirect  string
	wsRedirect     string
	noConnected    bool
	connectedAs    string
	connectedAfter time.Duration
	noPong         bool
	answerMutate   func(string) string

	ingress      []string
	creates      int
	claims       int
	wsDials      int
	runtimes     []string
	trayID       string
	joinTok      string
	ctrlTok      string
	controllerID string
	leaderKey    string
	out          chan []byte
	ws           *websocket.Conn
	wsGone       chan struct{}
	boots        map[string]*lboot
	order        []string
	failures     []map[string]any
	offers       []string
	answers      int
	seq          int
}

func newLHub(t *testing.T) *lhub {
	t.Helper()
	h := &lhub{t: t, boots: map[string]*lboot{}, wsGone: make(chan struct{})}
	h.srv = httptest.NewServer(http.HandlerFunc(h.serve))
	t.Cleanup(func() {
		h.mu.Lock()
		ws := h.ws
		h.mu.Unlock()
		if ws != nil {
			_ = ws.CloseNow()
		}
		h.srv.Close()
	})
	return h
}

func foreignHub(t *testing.T) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	n := &atomic.Int64{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(srv.Close)
	return srv, n
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (h *lhub) with(fn func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	fn()
}

func (h *lhub) serve(w http.ResponseWriter, r *http.Request) {
	h.with(func() { h.ingress = append(h.ingress, r.Method+" "+r.URL.Path) })
	switch {
	case r.URL.Path == "/tray" && r.Method == http.MethodPost:
		h.create(w)
	case strings.HasPrefix(r.URL.Path, "/controller/") && strings.EqualFold(r.Header.Get("Upgrade"), "websocket"):
		h.socket(w, r)
	case strings.HasPrefix(r.URL.Path, "/controller/") && r.Method == http.MethodPost:
		h.claim(w, r)
	case strings.HasPrefix(r.URL.Path, "/join/") && r.Method == http.MethodPost:
		h.join(w, r)
	default:
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "Not found", "code": "NOT_FOUND"})
	}
}

func (h *lhub) create(w http.ResponseWriter) {
	h.mu.Lock()
	h.creates++
	if h.createRedirect != "" {
		h.mu.Unlock()
		w.Header().Set("Location", h.createRedirect)
		w.WriteHeader(http.StatusTemporaryRedirect)
		return
	}
	if h.createStatus != 0 {
		status := h.createStatus
		h.mu.Unlock()
		writeJSON(w, status, map[string]any{"error": "refused", "code": "REFUSED"})
		return
	}
	h.trayID = "tray-" + randomHex(4)
	h.joinTok = h.trayID + "." + randomHex(18)
	h.ctrlTok = h.trayID + "." + randomHex(18)
	base := h.srv.URL
	caps := map[string]any{
		"join":       map[string]any{"token": h.joinTok, "url": base + "/join/" + h.joinTok},
		"controller": map[string]any{"token": h.ctrlTok, "url": base + "/controller/" + h.ctrlTok},
		"webhook":    map[string]any{"token": h.trayID + ".hook", "url": base + "/webhook/" + h.trayID + ".hook"},
	}
	if h.createMutate != nil {
		h.createMutate(caps)
	}
	body := map[string]any{"trayId": h.trayID, "createdAt": time.Now().UTC().Format(time.RFC3339Nano), "capabilities": caps}
	h.mu.Unlock()
	writeJSON(w, http.StatusCreated, body)
}

func (h *lhub) claim(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ControllerID string `json:"controllerId"`
		Runtime      string `json:"runtime"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	h.mu.Lock()
	if strings.TrimPrefix(r.URL.Path, "/controller/") != h.ctrlTok {
		h.mu.Unlock()
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "Invalid controller capability", "code": "INVALID_CONTROLLER_CAPABILITY"})
		return
	}
	h.claims++
	h.runtimes = append(h.runtimes, body.Runtime)
	if h.claimRedirect != "" {
		h.mu.Unlock()
		w.Header().Set("Location", h.claimRedirect)
		w.WriteHeader(http.StatusTemporaryRedirect)
		return
	}
	if h.claimStatus != 0 {
		status := h.claimStatus
		h.mu.Unlock()
		writeJSON(w, status, map[string]any{"error": "refused", "code": "LEADER_ALREADY_CONNECTED"})
		return
	}
	h.controllerID = body.ControllerID
	h.leaderKey = randomHex(16)
	ws := "ws://" + r.Host + "/controller/" + h.ctrlTok + "?controllerId=" + h.controllerID + "&leaderKey=" + h.leaderKey
	reply := map[string]any{"trayId": h.trayID, "controllerId": h.controllerID, "role": "leader", "leaderKey": h.leaderKey, "leader": map[string]any{"controllerId": h.controllerID, "connected": false}, "websocket": map[string]any{"url": ws}}
	if h.claimMutate != nil {
		h.claimMutate(reply)
	}
	h.mu.Unlock()
	writeJSON(w, http.StatusOK, reply)
}

func (h *lhub) socket(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	h.wsDials++
	if h.wsRedirect != "" {
		h.mu.Unlock()
		w.Header().Set("Location", h.wsRedirect)
		w.WriteHeader(http.StatusTemporaryRedirect)
		return
	}
	q := r.URL.Query()
	ok := strings.TrimPrefix(r.URL.Path, "/controller/") == h.ctrlTok && q.Get("controllerId") == h.controllerID && q.Get("leaderKey") == h.leaderKey && h.leaderKey != ""
	h.mu.Unlock()
	if !ok {
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "Only the elected leader may open the tray WebSocket", "code": "LEADER_ONLY"})
		return
	}
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	conn.SetReadLimit(1 << 20)
	out := make(chan []byte, 256)
	h.mu.Lock()
	h.ws, h.out = conn, out
	noConnected, as, after := h.noConnected, h.connectedAs, h.connectedAfter
	if as == "" {
		as = h.controllerID
	}
	trayID := h.trayID
	h.mu.Unlock()
	ctx := r.Context()
	go func() {
		for b := range out {
			if conn.Write(ctx, websocket.MessageText, b) != nil {
				return
			}
		}
	}()
	if !noConnected {
		time.Sleep(after)
		h.toLeader(map[string]any{"type": "leader.connected", "trayId": trayID, "controllerId": as})
	}
	defer close(h.wsGone)
	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			return
		}
		h.fromLeader(data)
	}
}

func (h *lhub) toLeader(v any) {
	b, _ := json.Marshal(v)
	h.mu.Lock()
	out := h.out
	h.mu.Unlock()
	if out == nil {
		return
	}
	select {
	case out <- b:
	default:
		h.t.Errorf("leader socket queue full")
	}
}

func (h *lhub) dropSocket() {
	h.mu.Lock()
	ws := h.ws
	h.mu.Unlock()
	if ws != nil {
		_ = ws.CloseNow()
	}
}

func (h *lhub) fromLeader(data []byte) {
	var m map[string]any
	if json.Unmarshal(data, &m) != nil {
		h.t.Errorf("leader sent non-JSON")
		return
	}
	kind, _ := m["type"].(string)
	id, _ := m["bootstrapId"].(string)
	h.mu.Lock()
	b := h.boots[id]
	switch kind {
	case "ping":
		noPong, trayID := h.noPong, h.trayID
		h.mu.Unlock()
		if !noPong {
			h.toLeader(map[string]any{"type": "pong", "trayId": trayID})
		}
		return
	case "bootstrap.offer":
		h.offers = append(h.offers, id)
		if b != nil {
			b.state = "offered"
			b.events = append(b.events, map[string]any{"type": "bootstrap.offer", "offer": m["offer"]})
		}
	case "bootstrap.ice_candidate":
		if b != nil {
			b.events = append(b.events, map[string]any{"type": "bootstrap.ice_candidate", "candidate": m["candidate"]})
		}
	case "bootstrap.failed":
		h.failures = append(h.failures, m)
		if b != nil {
			b.state = "failed"
			b.failure = map[string]any{"code": m["code"], "message": m["message"], "retryable": false, "retryAfterMs": nil, "failedAt": time.Now().UTC().Format(time.RFC3339Nano)}
			b.events = append(b.events, map[string]any{"type": "bootstrap.failed", "failure": b.failure})
		}
	default:
		h.t.Errorf("leader sent unexpected %q", kind)
	}
	h.mu.Unlock()
}

func (h *lhub) summary(controller string) map[string]any {
	return map[string]any{"trayId": h.trayID, "controllerId": controller, "role": "follower", "trust": "full", "leader": map[string]any{"controllerId": h.controllerID, "connected": h.ws != nil, "reconnectDeadline": nil}, "participantCount": 2}
}

func (b *lboot) status() map[string]any {
	return map[string]any{"controllerId": b.controller, "bootstrapId": b.id, "attempt": 1, "state": b.state, "expiresAt": time.Now().Add(20 * time.Second).UTC().Format(time.RFC3339Nano), "cursor": len(b.events), "maxRetries": 3, "retriesRemaining": 3, "retryAfterMs": nil, "failure": b.failure}
}

func (h *lhub) newBoot(controller, runtime string) *lboot {
	h.seq++
	b := &lboot{id: fmt.Sprintf("bootstrap-%d", h.seq), controller: controller, runtime: runtime, state: "pending"}
	h.boots[b.id] = b
	h.order = append(h.order, b.id)
	return b
}

func (h *lhub) joinRequested(b *lboot, extra map[string]any) map[string]any {
	m := map[string]any{"type": "follower.join_requested", "trayId": h.trayID, "controllerId": b.controller, "runtime": b.runtime, "bootstrapId": b.id, "attempt": 1, "expiresAt": time.Now().Add(20 * time.Second).UTC().Format(time.RFC3339Nano), "iceServers": []any{}, "trust": "full"}
	for k, v := range extra {
		if v == nil {
			delete(m, k)
		} else {
			m[k] = v
		}
	}
	return m
}

func (h *lhub) inject(controller string, extra map[string]any) string {
	h.mu.Lock()
	b := h.newBoot(controller, "slicc-link/1")
	m := h.joinRequested(b, extra)
	h.mu.Unlock()
	h.toLeader(m)
	return b.id
}

func (h *lhub) join(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	if body == nil {
		body = map[string]any{}
	}
	controller, _ := body["controllerId"].(string)
	if controller == "" {
		controller = "generated-" + randomHex(4)
	}
	action, _ := body["action"].(string)
	h.mu.Lock()
	if strings.TrimPrefix(r.URL.Path, "/join/") != h.joinTok {
		h.mu.Unlock()
		writeJSON(w, http.StatusForbidden, map[string]any{"error": "Invalid join capability", "code": "INVALID_JOIN_CAPABILITY"})
		return
	}
	id, _ := body["bootstrapId"].(string)
	b := h.boots[id]
	var forward map[string]any
	var status int
	var reply map[string]any
	switch action {
	case "":
		status, reply, forward = h.attach(controller, body)
	case "poll":
		status, reply = h.poll(b, controller, body)
	case "answer":
		status, reply, forward = h.answer(b, controller, body)
	case "ice-candidate":
		status, reply, forward = h.candidate(b, controller, body)
	default:
		status, reply = http.StatusConflict, h.bootReply(b, controller, nil)
	}
	h.mu.Unlock()
	if forward != nil {
		h.toLeader(forward)
	}
	writeJSON(w, status, reply)
}

func (h *lhub) attach(controller string, body map[string]any) (int, map[string]any, map[string]any) {
	out := h.summary(controller)
	if h.ws == nil {
		out["result"] = map[string]any{"action": "wait", "code": "LEADER_NOT_CONNECTED", "retryAfterMs": 10}
		return http.StatusOK, out, nil
	}
	var b *lboot
	for _, id := range h.order {
		if c := h.boots[id]; c.controller == controller && c.state != "failed" {
			b = c
		}
	}
	var forward map[string]any
	if b == nil {
		runtime, _ := body["runtime"].(string)
		b = h.newBoot(controller, runtime)
		forward = h.joinRequested(b, nil)
	}
	out["result"] = map[string]any{"action": "signal", "code": "LEADER_CONNECTED", "bootstrap": b.status()}
	out["iceServers"] = []any{}
	return http.StatusOK, out, forward
}

func (h *lhub) bootReply(b *lboot, controller string, events []map[string]any) map[string]any {
	out := h.summary(controller)
	if b != nil {
		out["bootstrap"] = b.status()
	}
	if events == nil {
		events = []map[string]any{}
	}
	out["events"] = events
	out["iceServers"] = []any{}
	return out
}

func (h *lhub) poll(b *lboot, controller string, body map[string]any) (int, map[string]any) {
	if b == nil || b.controller != controller {
		return http.StatusNotFound, map[string]any{"error": "Bootstrap not found", "code": "BOOTSTRAP_NOT_FOUND"}
	}
	cursor := 0
	if c, ok := body["cursor"].(float64); ok {
		cursor = int(c)
	}
	var events []map[string]any
	for i, ev := range b.events {
		if i+1 > cursor {
			e := map[string]any{"sequence": i + 1, "sentAt": time.Now().UTC().Format(time.RFC3339Nano)}
			for k, v := range ev {
				e[k] = v
			}
			events = append(events, e)
		}
	}
	return http.StatusOK, h.bootReply(b, controller, events)
}

func (h *lhub) answer(b *lboot, controller string, body map[string]any) (int, map[string]any, map[string]any) {
	if b == nil || b.controller != controller {
		return http.StatusNotFound, map[string]any{"error": "Bootstrap not found", "code": "BOOTSTRAP_NOT_FOUND"}, nil
	}
	if b.state == "failed" {
		return http.StatusConflict, h.bootReply(b, controller, nil), nil
	}
	answer, _ := body["answer"].(map[string]any)
	sdp, _ := answer["sdp"].(string)
	if h.answerMutate != nil {
		sdp = h.answerMutate(sdp)
	}
	h.answers++
	b.state = "connected"
	return http.StatusOK, h.bootReply(b, controller, nil), map[string]any{"type": "bootstrap.answer", "trayId": h.trayID, "controllerId": controller, "bootstrapId": b.id, "answer": map[string]any{"type": "answer", "sdp": sdp}}
}

func (h *lhub) candidate(b *lboot, controller string, body map[string]any) (int, map[string]any, map[string]any) {
	if b == nil || b.controller != controller {
		return http.StatusNotFound, map[string]any{"error": "Bootstrap not found", "code": "BOOTSTRAP_NOT_FOUND"}, nil
	}
	if b.state == "failed" {
		return http.StatusConflict, h.bootReply(b, controller, nil), nil
	}
	return http.StatusOK, h.bootReply(b, controller, nil), map[string]any{"type": "bootstrap.ice_candidate", "trayId": h.trayID, "controllerId": controller, "bootstrapId": b.id, "candidate": body["candidate"]}
}

func (h *lhub) failureFor(id string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, f := range h.failures {
		if f["bootstrapId"] == id {
			code, _ := f["code"].(string)
			return code
		}
	}
	return ""
}

func (h *lhub) offered(id string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Contains(h.offers, id)
}

func (h *lhub) counts() (creates, claims, dials int, runtimes []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.creates, h.claims, h.wsDials, slices.Clone(h.runtimes)
}

func (h *lhub) requests() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.ingress)
}

type recorder struct {
	mu     sync.Mutex
	events []Event
}

func (r *recorder) add(e Event) {
	r.mu.Lock()
	r.events = append(r.events, e)
	r.mu.Unlock()
}

func (r *recorder) first(kinds ...EventKind) (Event, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, e := range r.events {
		if slices.Contains(kinds, e.Kind) {
			return e, true
		}
	}
	return Event{}, false
}

func (r *recorder) wait(t *testing.T, within time.Duration, kinds ...EventKind) Event {
	t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if e, ok := r.first(kinds...); ok {
			return e
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("no leader event of kind %v within %s; saw %v", kinds, within, r.all())
	return Event{}
}

func (r *recorder) all() []Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.events)
}

func rowCert(t *testing.T) webrtc.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := webrtc.GenerateCertificate(key)
	if err != nil {
		t.Fatal(err)
	}
	return *cert
}

func certPin(t *testing.T, c webrtc.Certificate) string {
	t.Helper()
	fps, err := c.GetFingerprints()
	if err != nil || len(fps) == 0 {
		t.Fatal(err)
	}
	return strings.ToLower(strings.ReplaceAll(fps[0].Value, ":", ""))
}

func rowConfig(h *lhub, cert webrtc.Certificate, pin string, rec *recorder) Config {
	return Config{Hub: h.srv.URL, Certificate: cert, BrokerPin: pin, Name: "launcher", Version: "1.2.3-test", API: link.NewAPI(link.APIOptions{Loopback: true}), OnEvent: rec.add}
}

func rowBounds(t *testing.T) {
	t.Helper()
	prev := [4]time.Duration{setupBound, pingEvery, idleBound, bootstrapBound}
	setupBound, pingEvery, idleBound, bootstrapBound = 5*time.Second, 200*time.Millisecond, 5*time.Second, 20*time.Second
	t.Cleanup(func() { setupBound, pingEvery, idleBound, bootstrapBound = prev[0], prev[1], prev[2], prev[3] })
}

func startRow(t *testing.T, cfg Config) *Leader {
	t.Helper()
	l, err := Start(t.Context(), cfg)
	if err != nil {
		t.Fatalf("leader start: %v", err)
	}
	t.Cleanup(func() {
		l.Close()
		<-l.Done()
	})
	return l
}

func followerBins(t *testing.T) map[string]string {
	t.Helper()
	raw := os.Getenv(rowFollowersEnv)
	if raw == "" {
		t.Fatalf("%s is not set; the trayleader rows run only under the integration driver with verified followers", rowFollowersEnv)
	}
	out := map[string]string{}
	for _, part := range strings.Split(raw, ",") {
		v, path, ok := strings.Cut(part, "=")
		if !ok {
			t.Fatalf("bad %s entry %q", rowFollowersEnv, part)
		}
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("follower %s: %v", v, err)
		}
		out[v] = path
	}
	return out
}

func followerBin(t *testing.T, version string) string {
	t.Helper()
	bin, ok := followerBins(t)[version]
	if !ok {
		t.Fatalf("no verified follower %s", version)
	}
	return bin
}

type syncLog struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncLog) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncLog) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

type follower struct {
	env  []string
	pin  string
	cmd  *exec.Cmd
	log  *syncLog
	done chan struct{}
}

func fakeBrowser(t *testing.T) string {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/json/version", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"Browser": "Chrome/150.0.0.0", "Protocol-Version": "1.3", "webSocketDebuggerUrl": "ws://" + r.Host + "/devtools/browser/tl"})
	})
	mux.HandleFunc("/devtools/browser/tl", func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.CloseNow() }()
		conn.SetReadLimit(1 << 20)
		ctx := r.Context()
		for {
			_, data, err := conn.Read(ctx)
			if err != nil {
				return
			}
			var p struct {
				ID        int64  `json:"id"`
				Method    string `json:"method"`
				SessionID string `json:"sessionId"`
			}
			if json.Unmarshal(data, &p) != nil {
				continue
			}
			result := map[string]any{}
			switch p.Method {
			case "Browser.getVersion":
				result = map[string]any{"product": "Chrome/150.0.0.0", "protocolVersion": "1.3"}
			case "Target.attachToBrowserTarget":
				result = map[string]any{"sessionId": "tl"}
			}
			out, _ := json.Marshal(map[string]any{"id": p.ID, "sessionId": p.SessionID, "result": result})
			if conn.Write(ctx, websocket.MessageText, out) != nil {
				return
			}
		}
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL
}

func newFollower(t *testing.T, h *lhub) *follower {
	t.Helper()
	home := t.TempDir()
	rt, err := os.MkdirTemp("/tmp", "tl-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(rt) })
	cfg := filepath.Join(home, ".config")
	set := map[string]string{"HOME": home, "XDG_CONFIG_HOME": cfg, "XDG_RUNTIME_DIR": rt, "TMPDIR": rt, "SLICC_NO_TELEMETRY": "1"}
	var env []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if _, ok := set[k]; !ok && !strings.HasPrefix(k, "SLICC_") {
			env = append(env, kv)
		}
	}
	for k, v := range set {
		env = append(env, k+"="+v)
	}
	base := cfg
	if runtime.GOOS == "darwin" {
		base = filepath.Join(home, "Library", "Application Support")
	}
	certs := tray.OpenCerts(filepath.Join(base, "slicc", "tray-certs.json.lease"))
	if _, _, err := certs.LoadLease(tray.HubOrigin(h.srv.URL + "/join/key")); err != nil {
		t.Fatalf("seed the broker identity: %v", err)
	}
	known := certs.Known()
	if len(known) != 1 || len(known[0].Fingerprint) != 64 {
		t.Fatalf("seeded broker identity: %+v", known)
	}
	return &follower{env: env, pin: known[0].Fingerprint}
}

func (f *follower) start(t *testing.T, bin, join, leaderPin string) {
	t.Helper()
	pair := exec.Command(bin, "lease", "pair", "--link", rowLabel, "--peer", leaderPin)
	pair.Env = f.env
	if out, err := pair.CombinedOutput(); err != nil {
		t.Fatalf("lease pair: %v %s", err, out)
	}
	cmd := exec.Command(bin, "-", "follow", "--lease-browser", fakeBrowser(t), "--name", rowLabel)
	cmd.Env = f.env
	cmd.Stdin = strings.NewReader(join + "\n")
	f.log = &syncLog{}
	cmd.Stdout, cmd.Stderr = f.log, f.log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	f.cmd, f.done = cmd, make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(f.done)
	}()
	t.Cleanup(func() {
		f.stop()
		if t.Failed() {
			t.Logf("follower log:\n%s", f.log.String())
		}
	})
}

func (f *follower) stop() {
	if f.cmd == nil {
		return
	}
	_ = f.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-f.done:
	case <-time.After(5 * time.Second):
		_ = f.cmd.Process.Kill()
		<-f.done
	}
}

func linkedRow(t *testing.T, version string) (*lhub, *Leader, *follower, *recorder, *Peer) {
	t.Helper()
	rowBounds(t)
	h := newLHub(t)
	f := newFollower(t, h)
	cert := rowCert(t)
	rec := &recorder{}
	l := startRow(t, rowConfig(h, cert, f.pin, rec))
	f.start(t, followerBin(t, version), l.JoinURL(), certPin(t, cert))
	t.Log(rowPhase)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	p, err := l.Peer(ctx)
	if err != nil {
		t.Fatalf("no verified broker link from released %s: %v; events %v", version, err, rec.all())
	}
	return h, l, f, rec, p
}

func TestLeaderLinksReleasedBroker(t *testing.T) {
	for _, version := range []string{"1.71.0", "1.70.22"} {
		t.Run("v"+version, func(t *testing.T) {
			h, l, _, rec, p := linkedRow(t, version)
			if p.Hello.Version != version || p.Hello.Role != link.RoleNode || !slices.Equal(p.Hello.Caps, []string{link.LeaseCap}) {
				t.Fatalf("peer HELLO %+v", p.Hello)
			}
			creates, claims, dials, runtimes := h.counts()
			if creates != 1 || claims != 1 || dials != 1 || !slices.Equal(runtimes, []string{Runtime}) {
				t.Fatalf("hub saw %d creates, %d claims, %d sockets, runtimes %v", creates, claims, dials, runtimes)
			}
			if _, ok := rec.first(EventPinMismatch, EventLeafMismatch, EventPeerRefused, EventRefused); ok {
				t.Fatalf("a refusal on the positive path: %v", rec.all())
			}
			select {
			case <-l.Done():
				t.Fatalf("leader ended: %v", l.Err())
			default:
			}
		})
	}
}

func TestLeaderRefusesOlderOrUnreleasedBroker(t *testing.T) {
	for _, version := range []string{"1.70.21", "1.70.18", "1.2.3-test"} {
		t.Run("v"+version, func(t *testing.T) {
			rowBounds(t)
			h := newLHub(t)
			f := newFollower(t, h)
			cert := rowCert(t)
			rec := &recorder{}
			l := startRow(t, rowConfig(h, cert, f.pin, rec))
			f.start(t, followerBin(t, version), l.JoinURL(), certPin(t, cert))
			t.Log(rowPhase)
			e := rec.wait(t, 40*time.Second, EventPeerRefused, EventLinked, EventPinMismatch, EventLeafMismatch)
			if e.Kind != EventPeerRefused || !strings.Contains(e.Detail, `"`+version+`"`) {
				t.Fatalf("broker %s: event %+v, want a version refusal naming it", version, e)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			if p, err := l.Peer(ctx); p != nil || !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("an old broker became the leader's peer: %v %v", p, err)
			}
			if _, ok := rec.first(EventLinked); ok {
				t.Fatal("an old broker was reported linked")
			}
		})
	}
}

func TestLeaderVersionFloor(t *testing.T) {
	t.Log(rowPhase)
	for v, want := range map[string]bool{"1.70.22": true, "1.70.23": true, "1.71.0": true, "1.70.100": true, "2.0.0": true, "1.100.0": true, "1.70.21": false, "1.70.9": false, "1.69.99": false, "0.99.99": false, "": false, "dev": false, "1.2.3-test": false, "1.71.0-rc.1": false, "v1.71.0": false, "01.71.0": false, "1.71": false, "1.71.0.1": false, " 1.71.0": false} {
		if got := releasedAtLeast(v, MinFollower); got != want {
			t.Errorf("releasedAtLeast(%q) = %v, want %v", v, got, want)
		}
	}
}

func TestLeaderAnswerPin(t *testing.T) {
	wrong := func(t *testing.T, f *follower) string { return strings.Repeat("ab", 32) }
	same := func(t *testing.T, f *follower) string { return f.pin }
	cases := []struct {
		name   string
		pin    func(*testing.T, *follower) string
		mutate func(string) string
	}{
		{"OtherBroker", wrong, nil},
		{"SecondFingerprint", same, func(s string) string {
			return strings.Replace(s, "a=fingerprint:", "a=fingerprint:sha-256 "+strings.Repeat("CD:", 31)+"CD\r\na=fingerprint:", 1)
		}},
		{"OtherAlgorithm", same, func(s string) string { return strings.Replace(s, "a=fingerprint:sha-256", "a=fingerprint:sha-1", 1) }},
		{"NoFingerprint", same, func(s string) string {
			var keep []string
			for _, line := range strings.Split(s, "\r\n") {
				if !strings.HasPrefix(line, "a=fingerprint:") {
					keep = append(keep, line)
				}
			}
			return strings.Join(keep, "\r\n")
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rowBounds(t)
			h := newLHub(t)
			h.answerMutate = c.mutate
			f := newFollower(t, h)
			cert := rowCert(t)
			rec := &recorder{}
			l := startRow(t, rowConfig(h, cert, c.pin(t, f), rec))
			f.start(t, followerBin(t, "1.71.0"), l.JoinURL(), certPin(t, cert))
			t.Log(rowPhase)
			e := rec.wait(t, 40*time.Second, EventPinMismatch, EventLeafMismatch, EventLinked, EventFailed, EventPeerRefused)
			if e.Kind != EventPinMismatch {
				t.Fatalf("answer %s: first event %+v, want a refusal of the answer's fingerprint", c.name, e)
			}
			if code := h.failureFor(e.Bootstrap); code != "UNTRUSTED" {
				t.Fatalf("the hub saw %q for the refused bootstrap, want UNTRUSTED", code)
			}
			if strings.Contains(f.log.String(), "linked to ") {
				t.Fatal("the broker reports a link after its answer was refused")
			}
		})
	}
}

func TestLeaderHubOrigins(t *testing.T) {
	type mut struct {
		name   string
		create func(caps map[string]any, h *lhub, foreign string)
		claim  func(reply map[string]any, h *lhub, foreign string)
	}
	setURL := func(field string, rewrite func(u, foreign string) string) func(map[string]any, *lhub, string) {
		return func(caps map[string]any, _ *lhub, foreign string) {
			c := caps[field].(map[string]any)
			c["url"] = rewrite(c["url"].(string), foreign)
		}
	}
	onForeign := func(u, foreign string) string {
		i := strings.Index(u[len("http://"):], "/")
		return foreign + u[len("http://")+i:]
	}
	spell := func(from, to string) func(string, string) string {
		return func(u, _ string) string { return strings.Replace(u, from, to, 1) }
	}
	wsURL := func(rewrite func(u, foreign string) string) func(map[string]any, *lhub, string) {
		return func(reply map[string]any, _ *lhub, foreign string) {
			w := reply["websocket"].(map[string]any)
			w["url"] = rewrite(w["url"].(string), foreign)
		}
	}
	wsForeign := func(u, foreign string) string {
		rest := u[len("ws://"):]
		return "ws://" + strings.TrimPrefix(foreign, "http://") + rest[strings.Index(rest, "/"):]
	}
	cases := []mut{
		{name: "JoinOnAnotherOrigin", create: setURL("join", onForeign)},
		{name: "ControllerOnAnotherOrigin", create: setURL("controller", onForeign)},
		{name: "WebhookOnAnotherOrigin", create: setURL("webhook", onForeign)},
		{name: "ExtraCapabilityOnAnotherOrigin", create: func(caps map[string]any, _ *lhub, foreign string) {
			caps["preview"] = map[string]any{"token": "x", "url": foreign + "/preview/x"}
		}},
		{name: "ControllerHTTPS", create: setURL("controller", spell("http://", "https://"))},
		{name: "ControllerLocalhost", create: setURL("controller", spell("127.0.0.1", "localhost"))},
		{name: "ControllerUserInfo", create: setURL("controller", spell("http://", "http://user@"))},
		{name: "ControllerFragment", create: setURL("controller", func(u, _ string) string { return u + "#x" })},
		{name: "ControllerTrailingDot", create: setURL("controller", spell("127.0.0.1", "127.0.0.1."))},
		{name: "SocketOnAnotherOrigin", claim: wsURL(wsForeign)},
		{name: "SocketSecureScheme", claim: wsURL(spell("ws://", "wss://"))},
		{name: "SocketHTTPScheme", claim: wsURL(spell("ws://", "http://"))},
		{name: "SocketOtherPath", claim: wsURL(spell("/controller/", "/join/"))},
		{name: "SocketExtraQuery", claim: wsURL(func(u, _ string) string { return u + "&next=1" })},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rowBounds(t)
			h := newLHub(t)
			foreign, hits := foreignHub(t)
			if c.create != nil {
				h.createMutate = func(caps map[string]any) { c.create(caps, h, foreign.URL) }
			}
			if c.claim != nil {
				h.claimMutate = func(reply map[string]any) { c.claim(reply, h, foreign.URL) }
			}
			rec := &recorder{}
			t.Log(rowPhase)
			l, err := Start(t.Context(), rowConfig(h, rowCert(t), strings.Repeat("ab", 32), rec))
			if err == nil {
				l.Close()
				t.Fatal("the leader started on a hub that sent a foreign address")
			}
			if hits.Load() != 0 {
				t.Fatalf("%d requests reached the foreign origin", hits.Load())
			}
			want := 1
			if c.claim != nil {
				want = 2
			}
			if reqs := h.requests(); len(reqs) != want {
				t.Fatalf("the hub saw %v; nothing should follow the refused address", reqs)
			}
			_, _, dials, _ := h.counts()
			if dials != 0 {
				t.Fatal("the leader opened a socket after a refused address")
			}
		})
	}
}

func TestLeaderRefusesRedirects(t *testing.T) {
	for _, where := range []string{"Create", "Claim", "Socket"} {
		t.Run(where, func(t *testing.T) {
			rowBounds(t)
			h := newLHub(t)
			foreign, hits := foreignHub(t)
			switch where {
			case "Create":
				h.createRedirect = foreign.URL + "/tray"
			case "Claim":
				h.claimRedirect = foreign.URL + "/controller/x"
			case "Socket":
				h.wsRedirect = foreign.URL + "/controller/x"
			}
			t.Log(rowPhase)
			l, err := Start(t.Context(), rowConfig(h, rowCert(t), strings.Repeat("ab", 32), &recorder{}))
			if err == nil {
				l.Close()
				t.Fatal("the leader followed a redirect")
			}
			if hits.Load() != 0 {
				t.Fatalf("%d requests followed the redirect to the foreign origin", hits.Load())
			}
		})
	}
}

func TestLeaderClaimsWithItsOwnRuntime(t *testing.T) {
	cases := []struct {
		name   string
		status int
		mutate func(map[string]any)
	}{
		{"Forbidden", http.StatusForbidden, nil},
		{"Conflict", http.StatusConflict, nil},
		{"Follower", 0, func(r map[string]any) { r["role"] = "follower"; r["websocket"] = nil }},
		{"NoSocket", 0, func(r map[string]any) { r["websocket"] = nil }},
		{"OtherController", 0, func(r map[string]any) { r["controllerId"] = "someone-else" }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rowBounds(t)
			h := newLHub(t)
			h.claimStatus, h.claimMutate = c.status, c.mutate
			t.Log(rowPhase)
			l, err := Start(t.Context(), rowConfig(h, rowCert(t), strings.Repeat("ab", 32), &recorder{}))
			if err == nil {
				l.Close()
				t.Fatal("the leader started without being the tray leader")
			}
			time.Sleep(300 * time.Millisecond)
			creates, claims, dials, runtimes := h.counts()
			if creates != 1 || claims != 1 || dials != 0 || !slices.Equal(runtimes, []string{Runtime}) {
				t.Fatalf("after a refused claim the hub saw %d creates, %d claims (%v), %d sockets", creates, claims, runtimes, dials)
			}
		})
	}
}

func TestLeaderWaitsForConnected(t *testing.T) {
	t.Run("Delayed", func(t *testing.T) {
		rowBounds(t)
		h := newLHub(t)
		h.connectedAfter = 700 * time.Millisecond
		t.Log(rowPhase)
		start := time.Now()
		l := startRow(t, rowConfig(h, rowCert(t), strings.Repeat("ab", 32), &recorder{}))
		if took := time.Since(start); took < 700*time.Millisecond || l.JoinURL() == "" {
			t.Fatalf("the leader showed its join URL %s after start, before leader.connected", took)
		}
	})
	for _, c := range []struct {
		name string
		set  func(*lhub)
	}{{"Missing", func(h *lhub) { h.noConnected = true }}, {"OtherController", func(h *lhub) { h.connectedAs = "someone-else" }}} {
		t.Run(c.name, func(t *testing.T) {
			rowBounds(t)
			setupBound = 2 * time.Second
			h := newLHub(t)
			c.set(h)
			t.Log(rowPhase)
			l, err := Start(t.Context(), rowConfig(h, rowCert(t), strings.Repeat("ab", 32), &recorder{}))
			if err == nil {
				l.Close()
				t.Fatal("the leader started without a matching leader.connected")
			}
			if !errors.Is(err, ErrConnected) {
				t.Fatalf("start failed with %v, want the connected check", err)
			}
		})
	}
}

func TestLeaderRefusesUntrustedJoins(t *testing.T) {
	cases := []struct {
		name  string
		extra map[string]any
	}{
		{"GuestSeat", map[string]any{"trust": "biscotto", "biscotto": map[string]any{"id": "g1", "label": "guest", "gates": map[string]any{}}}},
		{"GuestMetadataOnFull", map[string]any{"biscotto": map[string]any{"id": "g1", "label": "guest"}}},
		{"TrustMissing", map[string]any{"trust": nil}},
		{"SevenRuntime", map[string]any{"runtime": "slicc-seven/1"}},
		{"NoRuntime", map[string]any{"runtime": nil}},
		{"ForeignICEServer", map[string]any{"iceServers": []any{map[string]any{"urls": []string{"https://evil.example/ice"}}}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rowBounds(t)
			h := newLHub(t)
			rec := &recorder{}
			startRow(t, rowConfig(h, rowCert(t), strings.Repeat("ab", 32), rec))
			t.Log(rowPhase)
			id := h.inject("c-"+randomHex(4), c.extra)
			e := rec.wait(t, 5*time.Second, EventRefused, EventBusy, EventFailed, EventLinked)
			if e.Kind != EventRefused || e.Bootstrap != id {
				t.Fatalf("join %s: %+v", c.name, e)
			}
			deadline := time.Now().Add(2 * time.Second)
			for h.failureFor(id) == "" && time.Now().Before(deadline) {
				time.Sleep(20 * time.Millisecond)
			}
			if code := h.failureFor(id); code != "UNTRUSTED" || h.offered(id) {
				t.Fatalf("join %s: hub saw failure %q, offer %v", c.name, code, h.offered(id))
			}
		})
	}
	t.Run("FullJoinIsOffered", func(t *testing.T) {
		rowBounds(t)
		h := newLHub(t)
		rec := &recorder{}
		startRow(t, rowConfig(h, rowCert(t), strings.Repeat("ab", 32), rec))
		t.Log(rowPhase)
		id := h.inject("c-"+randomHex(4), nil)
		deadline := time.Now().Add(5 * time.Second)
		for !h.offered(id) && time.Now().Before(deadline) {
			time.Sleep(20 * time.Millisecond)
		}
		if !h.offered(id) || h.failureFor(id) != "" {
			t.Fatalf("a full slicc-link/1 join got no offer: %v", rec.all())
		}
	})
}

func TestLeaderKeepsItsBroker(t *testing.T) {
	h, l, f, rec, p := linkedRow(t, "1.71.0")
	id := h.inject("c-second", nil)
	e := rec.wait(t, 5*time.Second, EventBusy, EventRefused)
	if e.Kind != EventBusy || e.Bootstrap != id || h.failureFor(id) != "LEADER_BUSY" || h.offered(id) {
		t.Fatalf("second join while linked: %+v, hub failure %q, offered %v", e, h.failureFor(id), h.offered(id))
	}
	h.mu.Lock()
	var live string
	for _, bid := range h.order {
		if h.boots[bid].state == "connected" {
			live = bid
		}
	}
	controller := h.boots[live].controller
	trayID := h.trayID
	h.mu.Unlock()
	h.toLeader(map[string]any{"type": "bootstrap.answer", "trayId": trayID, "controllerId": controller, "bootstrapId": live, "answer": map[string]any{"type": "answer", "sdp": "v=0\r\n"}})
	h.toLeader(map[string]any{"type": "bootstrap.answer", "trayId": trayID, "controllerId": "stale", "bootstrapId": "bootstrap-999", "answer": map[string]any{"type": "answer", "sdp": "v=0\r\n"}})
	time.Sleep(500 * time.Millisecond)
	select {
	case <-l.Done():
		t.Fatalf("a duplicate or stale answer ended the leader: %v", l.Err())
	case <-p.Link.Done():
		t.Fatal("a duplicate or stale answer closed the live link")
	default:
	}
	if _, ok := rec.first(EventPinMismatch, EventFailed); ok {
		t.Fatalf("a duplicate answer was processed: %v", rec.all())
	}
	if strings.Count(f.log.String(), "linked to ") != 1 {
		t.Fatalf("the broker linked %d times", strings.Count(f.log.String(), "linked to "))
	}
}

func TestLeaderLossIsTerminal(t *testing.T) {
	t.Run("BrokerGone", func(t *testing.T) {
		h, l, f, _, _ := linkedRow(t, "1.71.0")
		f.stop()
		select {
		case <-l.Done():
		case <-time.After(30 * time.Second):
			t.Fatal("the leader outlived its broker link")
		}
		if !errors.Is(l.Err(), ErrPeerLost) {
			t.Fatalf("leader ended with %v", l.Err())
		}
		time.Sleep(500 * time.Millisecond)
		if creates, claims, dials, _ := h.counts(); creates != 1 || claims != 1 || dials != 1 {
			t.Fatalf("after loss the hub saw %d creates, %d claims, %d sockets", creates, claims, dials)
		}
	})
	t.Run("SocketGone", func(t *testing.T) {
		rowBounds(t)
		pingEvery = time.Minute
		h := newLHub(t)
		l := startRow(t, rowConfig(h, rowCert(t), strings.Repeat("ab", 32), &recorder{}))
		t.Log(rowPhase)
		h.dropSocket()
		select {
		case <-l.Done():
		case <-time.After(10 * time.Second):
			t.Fatal("the leader outlived its hub socket")
		}
		if !errors.Is(l.Err(), ErrLost) {
			t.Fatalf("leader ended with %v", l.Err())
		}
		time.Sleep(500 * time.Millisecond)
		if creates, claims, dials, _ := h.counts(); creates != 1 || claims != 1 || dials != 1 {
			t.Fatalf("after socket loss the hub saw %d creates, %d claims, %d sockets", creates, claims, dials)
		}
	})
	t.Run("HubQuiet", func(t *testing.T) {
		rowBounds(t)
		idleBound = time.Second
		h := newLHub(t)
		h.noPong = true
		l := startRow(t, rowConfig(h, rowCert(t), strings.Repeat("ab", 32), &recorder{}))
		t.Log(rowPhase)
		select {
		case <-l.Done():
		case <-time.After(10 * time.Second):
			t.Fatal("the leader outlived a hub that stopped answering pings")
		}
		if !errors.Is(l.Err(), ErrIdle) {
			t.Fatalf("leader ended with %v", l.Err())
		}
	})
	t.Run("HubAnswers", func(t *testing.T) {
		rowBounds(t)
		idleBound = time.Second
		h := newLHub(t)
		l := startRow(t, rowConfig(h, rowCert(t), strings.Repeat("ab", 32), &recorder{}))
		t.Log(rowPhase)
		select {
		case <-l.Done():
			t.Fatalf("the leader ended although the hub answered its pings: %v", l.Err())
		case <-time.After(3 * time.Second):
		}
	})
}
