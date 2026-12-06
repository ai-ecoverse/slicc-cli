package cdp

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/browser"
	"github.com/ai-ecoverse/slicc-cli/internal/link"
	"github.com/coder/websocket"
)

const (
	fbBound    = "LAUNCH-ROOT-7f3A-0042"
	fbOther    = "LAUNCH-ROOT-OTHER-9911"
	fbKeyHex   = "8f1e2d3c4b5a69788796a5b4c3d2e1f00112233445566778899aabbccddeeff0"
	fbRefused  = "ECONNREFUSED: the browser is not the launch this registration is bound to"
	fbContract = 64
)

func fbRedact(v any) string {
	var s string
	switch x := v.(type) {
	case string:
		s = x
	default:
		b, _ := json.Marshal(x)
		s = string(b)
	}
	for _, secret := range []string{fbBound, fbOther, fbKeyHex, strings.ToUpper(fbKeyHex)} {
		s = strings.ReplaceAll(s, secret, "<redacted>")
	}
	return s
}

type fbConn struct {
	got    []string
	closed chan struct{}
}

type fbBackend struct {
	srv   *httptest.Server
	mu    sync.Mutex
	mode  string
	conns []*fbConn
}

type fbCall struct {
	ID        *int64          `json:"id"`
	Method    string          `json:"method"`
	SessionID *string         `json:"sessionId"`
	Params    json.RawMessage `json:"params"`
}

func fbMatchInfo() map[string]any {
	return map[string]any{"targetId": fbBound, "type": "browser", "title": "", "url": "", "attached": true, "canAccessOpener": false}
}

func fbLookupFrames(id int64, mode string) []struct {
	typ  websocket.MessageType
	data any
} {
	type frame = struct {
		typ  websocket.MessageType
		data any
	}
	text := func(v any) frame { return frame{websocket.MessageText, v} }
	match := map[string]any{"id": id, "result": map[string]any{"targetInfo": fbMatchInfo()}}
	base, valid := strings.CutSuffix(mode, "+valid")
	var out []frame
	switch base {
	case "match":
		out = append(out,
			text(map[string]any{"method": "Target.targetInfoChanged", "params": map[string]any{"targetInfo": map[string]any{"targetId": fbBound, "type": "browser"}}}),
			text(map[string]any{"id": id, "sessionId": "ELSEWHERE", "result": map[string]any{"targetInfo": map[string]any{"targetId": fbOther, "type": "page"}}}),
			text(map[string]any{"id": id + 1, "result": map[string]any{}}),
			text(match))
	case "binary":
		out = append(out, frame{websocket.MessageBinary, match})
	case "session-null":
		out = append(out, text(map[string]any{"id": id, "sessionId": nil, "result": map[string]any{"targetInfo": fbMatchInfo()}}))
	case "session-empty":
		out = append(out, text(map[string]any{"id": id, "sessionId": "", "result": map[string]any{"targetInfo": fbMatchInfo()}}))
	case "miscased-id":
		out = append(out, text(map[string]any{"ID": id, "result": map[string]any{"targetInfo": fbMatchInfo()}}))
	case "miscased-result":
		out = append(out, text(map[string]any{"id": id, "Result": map[string]any{"targetInfo": fbMatchInfo()}}))
	case "miscased-info":
		out = append(out, text(map[string]any{"id": id, "result": map[string]any{"TargetInfo": fbMatchInfo()}}))
	case "miscased-field":
		out = append(out, text(map[string]any{"id": id, "result": map[string]any{"targetInfo": map[string]any{"TargetId": fbBound, "Type": "browser"}}}))
	case "string-id":
		out = append(out, text(map[string]any{"id": strconv.FormatInt(id, 10), "result": map[string]any{"targetInfo": fbMatchInfo()}}))
	case "extra-member":
		out = append(out, text(map[string]any{"id": id, "method": "Target.getTargetInfo", "result": map[string]any{"targetInfo": fbMatchInfo()}}))
	case "other-id":
		out = append(out, text(map[string]any{"id": id, "result": map[string]any{"targetInfo": map[string]any{"targetId": fbOther, "type": "browser", "title": "", "url": "", "attached": true}}}))
	case "other-type":
		out = append(out, text(map[string]any{"id": id, "result": map[string]any{"targetInfo": map[string]any{"targetId": fbBound, "type": "page", "title": "", "url": "about:blank", "attached": false}}}))
	case "error":
		out = append(out, text(map[string]any{"id": id, "error": map[string]any{"code": -32602, "message": "No target with given id found"}}))
	case "large":
		out = append(out, text(map[string]any{"method": "Target.targetInfoChanged", "params": map[string]any{"pad": strings.Repeat("x", 16<<10)}}))
	case "silent":
	}
	if valid {
		out = append(out, text(match))
	}
	return out
}

func newFBBackend(t *testing.T, mode string) *fbBackend {
	t.Helper()
	b := &fbBackend{mode: mode}
	mux := http.NewServeMux()
	mux.HandleFunc("/json/version", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"Browser": "Chrome/150.0.0.0", "Protocol-Version": "1.3", "webSocketDebuggerUrl": "ws://" + r.Host + "/devtools/browser/fb"})
	})
	mux.HandleFunc("/devtools/browser/fb", func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		conn.SetReadLimit(MaxMessage)
		fc := &fbConn{closed: make(chan struct{})}
		b.mu.Lock()
		b.conns = append(b.conns, fc)
		socket := "SOCKET-" + strconv.Itoa(len(b.conns))
		b.mu.Unlock()
		defer close(fc.closed)
		defer func() { _ = conn.CloseNow() }()
		ctx := context.Background()
		write := func(typ websocket.MessageType, v any) bool {
			out, _ := json.Marshal(v)
			return conn.Write(ctx, typ, out) == nil
		}
		for {
			_, data, err := conn.Read(ctx)
			if err != nil {
				return
			}
			b.mu.Lock()
			fc.got = append(fc.got, string(data))
			mode := b.mode
			b.mu.Unlock()
			var c fbCall
			if json.Unmarshal(data, &c) != nil || c.ID == nil {
				continue
			}
			var p struct {
				TargetID string `json:"targetId"`
			}
			_ = json.Unmarshal(c.Params, &p)
			if c.Method == "Target.getTargetInfo" && c.SessionID == nil && p.TargetID != "" {
				for _, f := range fbLookupFrames(*c.ID, mode) {
					if !write(f.typ, f.data) {
						return
					}
				}
				continue
			}
			if c.Method == "Fake.hang" {
				continue
			}
			reply := map[string]any{"id": *c.ID}
			if c.SessionID != nil {
				reply["sessionId"] = *c.SessionID
			}
			switch {
			case c.Method == "Target.getTargetInfo":
				reply["result"] = map[string]any{"targetInfo": map[string]any{"targetId": socket, "type": "browser", "title": "", "url": "", "attached": true}}
			case c.Method == "Target.attachToBrowserTarget":
				reply["result"] = map[string]any{"sessionId": "RS-" + socket}
			case c.Method == "Target.getTargets":
				reply["result"] = map[string]any{"targetInfos": []any{}}
			case c.Method == "Browser.getVersion":
				reply["result"] = map[string]any{"product": "Chrome/150.0.0.0", "protocolVersion": "1.3"}
			case strings.HasPrefix(c.Method, "Slicc."):
				reply["error"] = map[string]any{"code": -32601, "message": "'" + c.Method + "' wasn't found"}
			default:
				reply["result"] = map[string]any{}
			}
			if !write(websocket.MessageText, reply) {
				return
			}
		}
	})
	b.srv = httptest.NewServer(mux)
	t.Cleanup(b.srv.Close)
	return b
}

func (b *fbBackend) setMode(mode string) {
	b.mu.Lock()
	b.mode = mode
	b.mu.Unlock()
}

func (b *fbBackend) count() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.conns)
}

func (b *fbBackend) conn(i int) *fbConn {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.conns[i]
}

func (b *fbBackend) received(i int) []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.conns[i].got...)
}

func (b *fbBackend) hostPort() string {
	return strings.TrimPrefix(b.srv.URL, "http://")
}

type fbStream struct {
	*localStream
	browser string
	deny    bool
	mu      sync.Mutex
	opened  []byte
	reset   string
}

func (s *fbStream) OpenPayload() json.RawMessage {
	out, _ := json.Marshal(Open{Kind: Kind, Browser: s.browser})
	return out
}

func (s *fbStream) Accept(v any) error {
	out, _ := json.Marshal(v)
	s.mu.Lock()
	s.opened = out
	s.mu.Unlock()
	close(s.ready)
	return nil
}

func (s *fbStream) ReserveAllocation(n int, wait bool) *link.Reservation {
	if s.deny && n > 4096 {
		return nil
	}
	return s.localStream.ReserveAllocation(n, wait)
}

func (s *fbStream) Reset(reason string) error {
	s.mu.Lock()
	s.reset = reason
	s.mu.Unlock()
	return s.localStream.CloseWrite()
}

type fbClient struct {
	t        *testing.T
	s        *fbStream
	pt       *localTransport
	accepted bool
	mu       sync.Mutex
	all      []string
	arrived  chan struct{}
}

func fbRegistry(t *testing.T, bind *FixtureBinding, backends ...*fbBackend) *Registry {
	t.Helper()
	r := NewRegistry(nil)
	r.probe = func(_ context.Context, raw string) (browser.Endpoint, error) {
		return browser.Endpoint{CDP: raw, Browser: "Chrome", Name: "Chrome", Version: "150.0.0.0"}, nil
	}
	r.check = func(context.Context, browser.Endpoint) error { return nil }
	r.BindFixture(bind)
	for _, b := range backends {
		if _, err := r.Add(t.Context(), b.srv.URL, false); err != nil {
			t.Fatal(err)
		}
	}
	return r
}

func fbOpen(t *testing.T, r *Registry, id string) *fbClient {
	t.Helper()
	return fbOpenWith(t, r, id, false)
}

func fbOpenWith(t *testing.T, r *Registry, id string, deny bool) *fbClient {
	t.Helper()
	a, page := net.Pipe()
	s := &fbStream{localStream: &localStream{Conn: a, ready: make(chan struct{}), done: make(chan struct{})}, browser: id, deny: deny}
	served := make(chan struct{})
	go func() { defer close(served); defer func() { _ = s.localStream.CloseWrite() }(); r.serveStream(s) }()
	t.Cleanup(func() { _ = page.Close(); <-served })
	c := &fbClient{t: t, s: s, pt: &localTransport{c: page, s: s.localStream}, arrived: make(chan struct{}, 1)}
	select {
	case <-s.ready:
		c.accepted = true
	case <-served:
	case <-time.After(30 * time.Second):
		t.Fatal("the OPEN was neither accepted nor reset")
	}
	if c.accepted {
		go func() {
			for {
				_, data, err := c.pt.Read(context.Background())
				if err != nil {
					return
				}
				c.mu.Lock()
				c.all = append(c.all, string(data))
				c.mu.Unlock()
				select {
				case c.arrived <- struct{}{}:
				default:
				}
			}
		}()
	}
	return c
}

func (c *fbClient) resetReason() string {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	return c.s.reset
}

func (c *fbClient) send(raw string) {
	c.t.Helper()
	if err := c.pt.Write(context.Background(), websocket.MessageText, []byte(raw)); err != nil {
		c.t.Fatalf("write %s: %v", fbRedact(raw), err)
	}
}

func (c *fbClient) transcript() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.all...)
}

func fbID(msg string) (string, bool) {
	var m map[string]json.RawMessage
	if json.Unmarshal([]byte(msg), &m) != nil {
		return "", false
	}
	raw, ok := m["id"]
	return string(raw), ok
}

func (c *fbClient) rawReplies(id int64) []string {
	var out []string
	for _, msg := range c.transcript() {
		if got, ok := fbID(msg); ok && got == strconv.FormatInt(id, 10) {
			out = append(out, msg)
		}
	}
	return out
}

func (c *fbClient) rawReply(id int64, within time.Duration) string {
	c.t.Helper()
	deadline := time.After(within)
	for {
		if got := c.rawReplies(id); len(got) > 0 {
			return got[0]
		}
		select {
		case <-c.arrived:
		case <-time.After(20 * time.Millisecond):
		case <-deadline:
			c.t.Fatalf("no reply to %d; transcript %s", id, fbRedact(c.transcript()))
		}
	}
}

func (c *fbClient) reply(id int64) map[string]any {
	c.t.Helper()
	raw := c.rawReply(id, 10*time.Second)
	var m map[string]any
	d := json.NewDecoder(strings.NewReader(raw))
	d.UseNumber()
	if d.Decode(&m) != nil {
		c.t.Fatalf("reply to %d does not decode", id)
	}
	return m
}

func (c *fbClient) call(id int64, raw string) map[string]any {
	c.t.Helper()
	c.send(raw)
	return c.reply(id)
}

func fbChallenge(id int64, nonce string) string {
	out, _ := json.Marshal(map[string]any{"id": id, "method": "Slicc.fixtureReceipt", "params": map[string]any{"nonce": nonce}})
	return string(out)
}

func fbExpected(t *testing.T, public, nonce string) string {
	t.Helper()
	key, err := hex.DecodeString(fbKeyHex)
	if err != nil {
		t.Fatal(err)
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte("slicc-cdp-open-v1\x00" + public + "\x00" + fbBound + "\x00" + nonce))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func fbEnv(vars map[string]string) func(string) (string, bool) {
	return func(name string) (string, bool) {
		v, ok := vars[name]
		return v, ok
	}
}

func fbBinding(t *testing.T, hostPort string, extras ...string) *FixtureBinding {
	t.Helper()
	b, err := ParseFixtureBinding(fbEnv(map[string]string{"SLICC_CDP_BIND": hostPort + "=" + fbBound, "SLICC_CDP_RECEIPT_KEY": fbKeyHex}), extras)
	if err != nil || b == nil {
		t.Fatal("the binding did not parse")
	}
	return b
}

func fbReceipt(t *testing.T, m map[string]any) string {
	t.Helper()
	result, _ := m["result"].(map[string]any)
	receipt, _ := result["receipt"].(string)
	if len(m) != 2 || len(result) != 1 || receipt == "" {
		t.Fatalf("not a receipt answer: %s", fbRedact(m))
	}
	return receipt
}

func fbErrorCode(t *testing.T, m map[string]any) string {
	t.Helper()
	e, _ := m["error"].(map[string]any)
	code, _ := e["code"].(json.Number)
	if e == nil || len(m) != 2 {
		t.Fatalf("not an error answer: %s", fbRedact(m))
	}
	return code.String()
}

func fbAssertPrivate(t *testing.T, where string, lines []string) {
	t.Helper()
	for i, l := range lines {
		if strings.Contains(l, fbBound) || strings.Contains(l, fbOther) || strings.Contains(strings.ToLower(l), fbKeyHex) {
			t.Fatalf("%s: message %d carries the bound launch or the key", where, i)
		}
	}
}

func fbRelay(t *testing.T, r *Registry, id string) *relay {
	t.Helper()
	e := r.lookup(id)
	r.mu.Lock()
	defer r.mu.Unlock()
	for rl := range e.relays {
		return rl
	}
	t.Fatal("no live relay")
	return nil
}

func lookupCall(raw string) bool {
	var c fbCall
	if json.Unmarshal([]byte(raw), &c) != nil || c.ID == nil {
		return false
	}
	var p map[string]any
	_ = json.Unmarshal(c.Params, &p)
	return c.Method == "Target.getTargetInfo" && c.SessionID == nil && len(p) == 1 && p["targetId"] == fbBound
}

func TestFixtureBindAcceptedReceipts(t *testing.T) {
	plain := newFBBackend(t, "match")
	bound := newFBBackend(t, "match")
	r := fbRegistry(t, fbBinding(t, bound.hostPort(), plain.srv.URL, bound.srv.URL), plain, bound)
	list := r.List()
	if len(list) != 2 || list[0].ID != "chrome" || list[1].ID != "chrome-2" {
		t.Fatalf("browsers %+v", list)
	}
	off := fbRegistry(t, nil, newFBBackend(t, "match"))
	defaultOpened := fbOpen(t, off, "chrome")
	if !defaultOpened.accepted {
		t.Fatalf("an OPEN without binding was refused: %q", defaultOpened.resetReason())
	}
	c := fbOpen(t, r, "chrome-2")
	if !c.accepted {
		t.Fatalf("the bound OPEN was refused: %q", fbRedact(c.resetReason()))
	}
	if string(c.s.opened) != string(defaultOpened.s.opened) || string(c.s.opened) != `{"product":"Chrome/150.0.0.0","protocolVersion":"1.3"}` {
		t.Fatalf("OPENED %s, default %s", c.s.opened, defaultOpened.s.opened)
	}
	got := bound.received(0)
	if len(got) < 2 || !lookupCall(got[0]) || !strings.Contains(got[1], `"method":"Target.getTargetInfo"`) || strings.Contains(got[1], "targetId") {
		t.Fatalf("the bound socket did not start with the targeted lookup and then the guard's own root read: %s", fbRedact(got))
	}
	var lc fbCall
	_ = json.Unmarshal([]byte(got[0]), &lc)
	if *lc.ID >= relayIDBase || *lc.ID <= versionID {
		t.Fatalf("lookup id %d collides with client or guard ids", *lc.ID)
	}
	for i, l := range got {
		if i > 0 && strings.Contains(l, fbBound) {
			t.Fatalf("the bound id was sent again in message %d", i)
		}
	}
	nonces := []string{"nonce-0123456789", "NONCE_abcdefghijklmnop-0001", strings.Repeat("z", 128)}
	seen := map[string]bool{}
	for i, nonce := range nonces {
		receipt := fbReceipt(t, c.call(int64(100+i), fbChallenge(int64(100+i), nonce)))
		if len(receipt) != 43 || receipt != fbExpected(t, "chrome-2", nonce) {
			t.Fatalf("receipt %d does not match the recomputed HMAC", i)
		}
		if seen[receipt] {
			t.Fatalf("receipt %d repeats across nonces", i)
		}
		seen[receipt] = true
	}
	if again := fbReceipt(t, c.call(110, fbChallenge(110, nonces[0]))); again != fbExpected(t, "chrome-2", nonces[0]) {
		t.Fatal("the receipt for a repeated nonce changed")
	}
	if fbExpected(t, "chrome", nonces[0]) == fbExpected(t, "chrome-2", nonces[0]) {
		t.Fatal("the receipt does not depend on the public id")
	}
	for i, raw := range bound.received(0) {
		if strings.Contains(raw, "Slicc.fixtureReceipt") {
			t.Fatalf("a root challenge reached the browser in message %d", i)
		}
	}
	rl := fbRelay(t, r, "chrome-2")
	rl.g.mu.Lock()
	_, known := rl.g.targets[fbBound]
	rootID := rl.g.root.id
	_, proof := rl.g.root.proofs[fbBound]
	ended := rl.g.root.ended[fbBound]
	rl.g.mu.Unlock()
	if known || proof || ended || rootID == fbBound {
		t.Fatalf("the guard recorded the bound launch: target %v proof %v ended %v root %v", known, proof, ended, rootID == fbBound)
	}
	c.call(111, `{"id":111,"method":"Target.getTargets"}`)
	fbAssertPrivate(t, "the client output", c.transcript())
	second := fbOpen(t, r, "chrome-2")
	if !second.accepted || bound.count() != 2 || !lookupCall(bound.received(1)[0]) {
		t.Fatalf("a second OPEN did not run its own lookup on its own socket: accepted %v, sockets %d", second.accepted, bound.count())
	}
	if receipt := fbReceipt(t, second.call(1, fbChallenge(1, nonces[1]))); receipt != fbExpected(t, "chrome-2", nonces[1]) {
		t.Fatal("the second stream's receipt does not match")
	}
}

func TestFixtureBindChallengeIDs(t *testing.T) {
	bound := newFBBackend(t, "match")
	r := fbRegistry(t, fbBinding(t, bound.hostPort(), bound.srv.URL), bound)
	off := fbRegistry(t, nil, newFBBackend(t, "match"))
	c := fbOpen(t, r, "chrome")
	o := fbOpen(t, off, "chrome")
	if !c.accepted || !o.accepted {
		t.Fatal("refused")
	}
	nonce := "nonce-for-the-id-rules"
	reserved := int64(relayIDBase)
	for _, x := range []*fbClient{c, o} {
		x.send(fbChallenge(reserved, nonce))
		x.send(fbChallenge(reserved+5, nonce))
		x.send(`{"id":7,"method":"Fake.hang"}`)
		x.send(fbChallenge(7, nonce))
		x.call(8, `{"id":8,"method":"Browser.getVersion"}`)
	}
	for _, id := range []int64{reserved, reserved + 5, 7} {
		cr, or := c.rawReply(id, 10*time.Second), o.rawReply(id, 10*time.Second)
		if cr != or {
			t.Fatalf("id %d: the bound stream answered %s, a stream without binding %s", id, fbRedact(cr), fbRedact(or))
		}
		if strings.Contains(cr, "receipt") {
			t.Fatalf("id %d got a receipt", id)
		}
		if n := len(c.rawReplies(id)); n != 1 {
			t.Fatalf("id %d got %d answers", id, n)
		}
	}
	for i, raw := range bound.received(0) {
		if strings.Contains(raw, "Slicc.fixtureReceipt") {
			t.Fatalf("a challenge reached the browser in message %d", i)
		}
	}
	if receipt := fbReceipt(t, c.call(9, fbChallenge(9, nonce))); receipt != fbExpected(t, "chrome", nonce) {
		t.Fatal("a free id after the refusals got no matching receipt")
	}
	for id := int64(10); id < 10+fbContract-1; id++ {
		fbReceipt(t, c.call(id, fbChallenge(id, nonce)))
	}
	if code := fbErrorCode(t, c.call(200, fbChallenge(200, nonce))); code != "-32602" {
		t.Fatalf("challenge 65 after refused ids: code %s", code)
	}
}

func TestFixtureBindNonceValidation(t *testing.T) {
	bound := newFBBackend(t, "match")
	r := fbRegistry(t, fbBinding(t, bound.hostPort(), bound.srv.URL), bound)
	c := fbOpen(t, r, "chrome")
	if !c.accepted {
		t.Fatalf("refused: %q", fbRedact(c.resetReason()))
	}
	bad := []string{
		`{"id":1,"method":"Slicc.fixtureReceipt"}`,
		`{"id":2,"method":"Slicc.fixtureReceipt","params":{}}`,
		`{"id":3,"method":"Slicc.fixtureReceipt","params":{"nonce":42}}`,
		`{"id":4,"method":"Slicc.fixtureReceipt","params":{"nonce":"short-nonce-123"}}`,
		`{"id":5,"method":"Slicc.fixtureReceipt","params":{"nonce":"` + strings.Repeat("a", 129) + `"}}`,
		`{"id":6,"method":"Slicc.fixtureReceipt","params":{"nonce":"has.a.dot.in.it.xx"}}`,
		`{"id":7,"method":"Slicc.fixtureReceipt","params":{"nonce":"has a space in it xx"}}`,
		`{"id":8,"method":"Slicc.fixtureReceipt","params":{"nonce":null}}`,
		`{"id":9,"method":"Slicc.fixtureReceipt","params":{"nonce":"ünicode-ünicode-ü"}}`,
	}
	for i, raw := range bad {
		if code := fbErrorCode(t, c.call(int64(i+1), raw)); code != "-32602" {
			t.Fatalf("bad nonce %d: code %s", i+1, code)
		}
	}
	if receipt := fbReceipt(t, c.call(20, fbChallenge(20, strings.Repeat("a", 16)))); receipt != fbExpected(t, "chrome", strings.Repeat("a", 16)) {
		t.Fatal("a 16-character nonce got no matching receipt")
	}
	used := len(bad) + 1
	for id := int64(21); used < fbContract; id++ {
		fbReceipt(t, c.call(id, fbChallenge(id, "nonce-for-bound-"+strconv.FormatInt(id, 10))))
		used++
	}
	if code := fbErrorCode(t, c.call(500, fbChallenge(500, "nonce-after-the-bound"))); code != "-32602" {
		t.Fatalf("challenge 65: code %s", code)
	}
	if code := fbErrorCode(t, c.call(501, fbChallenge(501, "nonce-after-the-bound-2"))); code != "-32602" {
		t.Fatalf("challenge 66: code %s", code)
	}
	if v := c.call(502, `{"id":502,"method":"Browser.getVersion"}`); v["result"] == nil {
		t.Fatal("the stream stopped relaying after the bound")
	}
	fbAssertPrivate(t, "the client output", c.transcript())
}

func TestFixtureBindUntouchedStreams(t *testing.T) {
	t.Setenv(GuardIdleEnv, "2s")
	plain := newFBBackend(t, "match")
	bound := newFBBackend(t, "match")
	r := fbRegistry(t, fbBinding(t, bound.hostPort(), bound.srv.URL, plain.srv.URL), plain, bound)
	off := fbRegistry(t, nil, newFBBackend(t, "match"))
	script := []string{
		`{"id":10,"method":"Slicc.fixtureReceipt","sessionId":"","params":{"nonce":"nonce-0123456789"}}`,
		`{"id":11,"method":"Slicc.fixtureReceipt","sessionId":"S-UNKNOWN","params":{"nonce":"nonce-0123456789"}}`,
		`{"id":"12","method":"Slicc.fixtureReceipt","params":{"nonce":"nonce-0123456789"}}`,
		`{"id":13.5,"method":"Slicc.fixtureReceipt","params":{"nonce":"nonce-0123456789"}}`,
		`{"id":14,"method":"Slicc.fixtureReceipt","params":"nonce-0123456789"}`,
		`{"id":15,"method":"Slicc.fixtureReceipt","sessionId":null,"params":{"nonce":"nonce-0123456789"}}`,
		`{"id":16,"method":"Slicc.fixtureReceipt","sessionId":"RS-SOCKET-1","params":{"nonce":"nonce-0123456789"}}`,
		`{"id":30,"method":"Browser.getVersion"}`,
	}
	expected := []int64{10, 11, 14, 15, 16, 30}
	run := func(name string, c *fbClient) map[int64]string {
		t.Helper()
		if !c.accepted {
			t.Fatalf("%s: refused", name)
		}
		for _, raw := range script {
			c.send(raw)
		}
		out := map[int64]string{}
		for _, id := range expected {
			out[id] = c.rawReply(id, 20*time.Second)
		}
		c.send(`{"id":40,"method":"Browser.getVersion"}`)
		c.rawReply(40, 10*time.Second)
		for i, msg := range c.transcript() {
			id, ok := fbID(msg)
			if !ok {
				continue
			}
			n, err := strconv.ParseInt(id, 10, 64)
			if err != nil || n != 40 && out[n] == "" {
				t.Fatalf("%s: message %d answers an unexpected id", name, i)
			}
			if strings.Contains(msg, "receipt") {
				t.Fatalf("%s: message %d is a receipt", name, i)
			}
		}
		return out
	}
	boundOut := run("bound", fbOpen(t, r, "chrome-2"))
	plainOut := run("plain", fbOpen(t, r, "chrome"))
	offOut := run("off", fbOpen(t, off, "chrome"))
	for _, id := range expected {
		if boundOut[id] != offOut[id] || plainOut[id] != offOut[id] {
			t.Fatalf("id %d differs from a stream without binding:\nbound %s\nplain %s\noff   %s", id, fbRedact(boundOut[id]), fbRedact(plainOut[id]), fbRedact(offOut[id]))
		}
	}
	clientCalls := func(b *fbBackend, i int) []string {
		var out []string
		for _, raw := range b.received(i) {
			var c fbCall
			if json.Unmarshal([]byte(raw), &c) == nil && c.ID != nil && *c.ID < versionID {
				out = append(out, raw)
			}
		}
		return out
	}
	if a, b := strings.Join(clientCalls(bound, 0), "\n"), strings.Join(clientCalls(plain, 0), "\n"); a != b {
		t.Fatalf("the browser got different client messages:\nbound %s\nplain %s", fbRedact(a), fbRedact(b))
	}
	pc := fbOpen(t, r, "chrome")
	m := pc.call(41, fbChallenge(41, "nonce-0123456789"))
	if m["result"] != nil || fbErrorCode(t, m) != "-32601" {
		t.Fatal("a root challenge on an unbound registration was not passed to the browser")
	}
	oc := fbOpen(t, off, "chrome")
	if m := oc.call(42, fbChallenge(42, "nonce-0123456789")); m["result"] != nil || fbErrorCode(t, m) != "-32601" {
		t.Fatal("a root challenge without binding was not passed to the browser")
	}
	if plain.count() != 2 {
		t.Fatalf("the unbound registration opened %d sockets", plain.count())
	}
	for i := 0; i < plain.count(); i++ {
		for j, raw := range plain.received(i) {
			if lookupCall(raw) || strings.Contains(raw, fbBound) {
				t.Fatalf("the unbound registration was asked for the bound launch in socket %d message %d", i, j)
			}
		}
	}
}

func TestFixtureBindRefusals(t *testing.T) {
	cases := []struct {
		mode   string
		accept bool
		wait   bool
	}{
		{"other-id", false, false},
		{"other-type", false, false},
		{"error", false, false},
		{"silent", false, true},
	}
	for _, skip := range []string{"binary", "session-null", "session-empty", "miscased-id", "miscased-result", "miscased-info", "miscased-field", "string-id", "extra-member"} {
		cases = append(cases, struct {
			mode   string
			accept bool
			wait   bool
		}{skip, false, true}, struct {
			mode   string
			accept bool
			wait   bool
		}{skip + "+valid", true, false})
	}
	for _, tc := range cases {
		t.Run(tc.mode, func(t *testing.T) {
			t.Parallel()
			bound := newFBBackend(t, "match")
			plain := newFBBackend(t, "match")
			r := fbRegistry(t, fbBinding(t, bound.hostPort(), bound.srv.URL, plain.srv.URL), bound, plain)
			ok := fbOpen(t, r, "chrome")
			if !ok.accepted {
				t.Fatal("the match first was refused")
			}
			bound.setMode(tc.mode)
			started := time.Now()
			c := fbOpen(t, r, "chrome")
			took := time.Since(started)
			if c.accepted != tc.accept {
				t.Fatalf("accepted %v, want %v", c.accepted, tc.accept)
			}
			if bound.count() != 2 || plain.count() != 0 {
				t.Fatalf("sockets: bound %d, peer %d", bound.count(), plain.count())
			}
			got := bound.received(1)
			if len(got) == 0 || !lookupCall(got[0]) {
				t.Fatal("the socket did not start with the targeted lookup")
			}
			if tc.accept {
				if receipt := fbReceipt(t, c.call(1, fbChallenge(1, "nonce-0123456789"))); receipt != fbExpected(t, "chrome", "nonce-0123456789") {
					t.Fatal("the receipt does not match")
				}
				return
			}
			if reason := c.resetReason(); reason != fbRefused {
				t.Fatal("the reset is not the binding refusal")
			}
			if tc.wait && (took < DialTimeout-time.Second || took > DialTimeout+5*time.Second) {
				t.Fatalf("the OPEN was decided after %s, want the %s dial bound", took, DialTimeout)
			}
			if !tc.wait && took > 3*time.Second {
				t.Fatalf("the answer was decided after %s", took)
			}
			if len(got) != 1 {
				t.Fatalf("the refused socket got %d messages, want only the lookup", len(got))
			}
			select {
			case <-bound.conn(1).closed:
			case <-time.After(5 * time.Second):
				t.Fatal("the refused socket stayed open")
			}
			bound.setMode("match")
			if again := fbOpen(t, r, "chrome"); !again.accepted {
				t.Fatal("the bound launch back was refused")
			}
		})
	}
}

func TestFixtureBindLookupAllocation(t *testing.T) {
	bound := newFBBackend(t, "large+valid")
	r := fbRegistry(t, fbBinding(t, bound.hostPort(), bound.srv.URL), bound)
	if c := fbOpen(t, r, "chrome"); !c.accepted {
		t.Fatal("a large unrelated frame before the answer was refused")
	}
	c := fbOpenWith(t, r, "chrome", true)
	if c.accepted {
		t.Fatal("accepted although the lookup could not reserve its read")
	}
	if c.resetReason() != fbRefused {
		t.Fatal("an allocation failure in the lookup is not the binding refusal")
	}
	select {
	case <-bound.conn(1).closed:
	case <-time.After(5 * time.Second):
		t.Fatal("the socket stayed open after the allocation failure")
	}
	off := fbRegistry(t, nil, newFBBackend(t, "match"))
	if c := fbOpenWith(t, off, "chrome", true); !c.accepted {
		t.Fatal("a stream without binding needs more than its first read")
	}
}

func TestFixtureBindParse(t *testing.T) {
	extras := []string{"http://127.0.0.1:9333", "http://example.test:9444"}
	set := func(bind, key string) func(string) (string, bool) {
		return fbEnv(map[string]string{"SLICC_CDP_BIND": bind, "SLICC_CDP_RECEIPT_KEY": key})
	}
	ok := []struct {
		name, bind, endpoint string
	}{
		{"ip", "127.0.0.1:9333=" + fbBound, "127.0.0.1:9333"},
		{"localhost", "localhost:9333=" + fbBound, "127.0.0.1:9333"},
		{"upper localhost", "LOCALHOST:9333=A", "127.0.0.1:9333"},
		{"name and 128", "Example.Test:9444=" + strings.Repeat("a", 128), "example.test:9444"},
	}
	for _, c := range ok {
		b, err := ParseFixtureBinding(set(c.bind, fbKeyHex), extras)
		if err != nil || b == nil || b.endpoint != c.endpoint {
			t.Fatalf("%s: not accepted as %s", c.name, c.endpoint)
		}
	}
	if b, err := ParseFixtureBinding(fbEnv(nil), extras); b != nil || err != nil {
		t.Fatal("genuine absence of both is not unbound")
	}
	if b, err := ParseFixtureBinding(fbEnv(map[string]string{"OTHER": "x"}), nil); b != nil || err != nil {
		t.Fatal("genuine absence without extras is not unbound")
	}
	if b, err := ParseFixtureBinding(set("127.0.0.1:9333=X", strings.ToUpper(fbKeyHex)), extras); err != nil || b == nil {
		t.Fatal("upper-case hex was refused")
	}
	if b, err := ParseFixtureBinding(set("127.0.0.1:9333="+fbBound, fbKeyHex), []string{"ws://localhost:9333/devtools/browser/x"}); err != nil || b == nil {
		t.Fatal("a ws extra does not normalize to its host:port")
	}
	bad := []struct {
		name string
		env  func(string) (string, bool)
	}{
		{"both empty", set("", "")},
		{"bind empty, key absent", fbEnv(map[string]string{"SLICC_CDP_BIND": ""})},
		{"key empty, bind absent", fbEnv(map[string]string{"SLICC_CDP_RECEIPT_KEY": ""})},
		{"bind empty, key valid", set("", fbKeyHex)},
		{"key empty, bind valid", set("127.0.0.1:9333="+fbBound, "")},
		{"bind only", fbEnv(map[string]string{"SLICC_CDP_BIND": "127.0.0.1:9333=" + fbBound})},
		{"key only", fbEnv(map[string]string{"SLICC_CDP_RECEIPT_KEY": fbKeyHex})},
		{"no equals", set("127.0.0.1:9333", fbKeyHex)},
		{"no target", set("127.0.0.1:9333=", fbKeyHex)},
		{"no endpoint", set("="+fbBound, fbKeyHex)},
		{"no port", set("127.0.0.1="+fbBound, fbKeyHex)},
		{"bare port", set("9333="+fbBound, fbKeyHex)},
		{"url", set("http://127.0.0.1:9333="+fbBound, fbKeyHex)},
		{"port range", set("127.0.0.1:99999="+fbBound, fbKeyHex)},
		{"leading zero", set("127.0.0.1:09333="+fbBound, fbKeyHex)},
		{"129", set("127.0.0.1:9333="+strings.Repeat("a", 129), fbKeyHex)},
		{"underscore", set("127.0.0.1:9333=has_underscore", fbKeyHex)},
		{"dot", set("127.0.0.1:9333=has.dot", fbKeyHex)},
		{"two equals", set("127.0.0.1:9333=a=b", fbKeyHex)},
		{"short key", set("127.0.0.1:9333="+fbBound, fbKeyHex[:62])},
		{"long key", set("127.0.0.1:9333="+fbBound, fbKeyHex+"00")},
		{"not hex", set("127.0.0.1:9333="+fbBound, "zz"+fbKeyHex[2:])},
		{"other port", set("127.0.0.1:9334="+fbBound, fbKeyHex)},
		{"other host", set("10.0.0.1:9333="+fbBound, fbKeyHex)},
	}
	for _, c := range bad {
		b, err := ParseFixtureBinding(c.env, extras)
		if err == nil || b != nil {
			t.Fatalf("%s: accepted", c.name)
		}
		msg := strings.ToLower(err.Error())
		if strings.Contains(msg, strings.ToLower(fbBound)) || strings.Contains(msg, fbKeyHex[:16]) || strings.Contains(msg, "aaaa") || strings.Contains(msg, "has_") || strings.Contains(msg, "9334") || strings.Contains(msg, "10.0.0.1") {
			t.Fatalf("%s: the message echoes a value", c.name)
		}
	}
}
