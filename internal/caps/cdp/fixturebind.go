package cdp

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strconv"
	"strings"

	"github.com/coder/websocket"
)

const (
	FixtureBindEnv       = "SLICC_CDP_BIND"
	FixtureReceiptKeyEnv = "SLICC_CDP_RECEIPT_KEY"
	fixtureReceiptMethod = "Slicc.fixtureReceipt"
	fixtureReceiptLabel  = "slicc-cdp-open-v1"
	maxFixtureReceipts   = 64
	launchLookupID       = versionID + 1
)

type FixtureBinding struct {
	endpoint string
	target   string
	key      []byte
}

var errLaunchRefused = errors.New("the browser is not the launch this registration is bound to")

func ParseFixtureBinding(lookup func(string) (string, bool), extras []string) (*FixtureBinding, error) {
	bind, bindSet := lookup(FixtureBindEnv)
	key, keySet := lookup(FixtureReceiptKeyEnv)
	if !bindSet && !keySet {
		return nil, nil
	}
	if !bindSet || !keySet {
		return nil, errors.New(FixtureBindEnv + " and " + FixtureReceiptKeyEnv + " go together: set both or neither")
	}
	i := strings.LastIndexByte(bind, '=')
	if i < 0 {
		return nil, errors.New(FixtureBindEnv + " must be <host:port>=<target id>")
	}
	endpoint, ok := bindEndpoint(bind[:i])
	if !ok || !validRun(bind[i+1:], 1, 128, false) {
		return nil, errors.New(FixtureBindEnv + " must be <host:port>=<target id>")
	}
	if len(key) != 64 {
		return nil, errors.New(FixtureReceiptKeyEnv + " must be 64 hex digits")
	}
	raw, err := hex.DecodeString(key)
	if err != nil {
		return nil, errors.New(FixtureReceiptKeyEnv + " must be 64 hex digits")
	}
	for _, extra := range extras {
		if k, err := endpointKey(extra); err == nil && k == endpoint {
			return &FixtureBinding{endpoint: endpoint, target: bind[i+1:], key: raw}, nil
		}
	}
	return nil, errors.New(FixtureBindEnv + " names no --cdp-extra endpoint of this process")
}

func bindEndpoint(hp string) (string, bool) {
	host, port, err := net.SplitHostPort(hp)
	if err != nil || host == "" || strings.ContainsAny(hp, "/?#@ ") {
		return "", false
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port {
		return "", false
	}
	key, err := endpointKey(hp)
	return key, err == nil
}

func validRun(s string, lo, hi int, underscore bool) bool {
	if len(s) < lo || len(s) > hi {
		return false
	}
	for _, c := range []byte(s) {
		switch {
		case c >= '0' && c <= '9', c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c == '-':
		case underscore && c == '_':
		default:
			return false
		}
	}
	return true
}

func (r *Registry) BindFixture(b *FixtureBinding) {
	r.mu.Lock()
	r.fixture = b
	r.mu.Unlock()
}

type launchVerdict int

const (
	launchSkip launchVerdict = iota
	launchAccept
	launchRefuse
)

func confirmLaunch(ctx context.Context, conn *websocket.Conn, reader *messageReader, target string) error {
	req, _ := json.Marshal(map[string]any{"id": launchLookupID, "method": "Target.getTargetInfo", "params": map[string]any{"targetId": target}})
	if err := conn.Write(ctx, websocket.MessageText, req); err != nil {
		return errLaunchRefused
	}
	for {
		typ, data, err := reader.readMessage(ctx, conn)
		if err != nil {
			return errLaunchRefused
		}
		switch launchAnswer(typ, data, target) {
		case launchAccept:
			return nil
		case launchRefuse:
			return errLaunchRefused
		}
	}
}

func exactObject(raw []byte) (map[string]json.RawMessage, bool) {
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil || m == nil {
		return nil, false
	}
	return m, true
}

func launchAnswer(typ websocket.MessageType, data []byte, target string) launchVerdict {
	if typ != websocket.MessageText {
		return launchSkip
	}
	top, ok := exactObject(data)
	if !ok || len(top) != 2 {
		return launchSkip
	}
	var id json.Number
	if raw := top["id"]; len(raw) == 0 || raw[0] == '"' || json.Unmarshal(raw, &id) != nil {
		return launchSkip
	}
	if n, err := id.Int64(); err != nil || n != launchLookupID {
		return launchSkip
	}
	if raw, ok := top["error"]; ok {
		if _, ok := exactObject(raw); ok {
			return launchRefuse
		}
		return launchSkip
	}
	result, ok := exactObject(top["result"])
	if !ok {
		return launchSkip
	}
	info, ok := exactObject(result["targetInfo"])
	if !ok {
		return launchSkip
	}
	var got, kind string
	if json.Unmarshal(info["targetId"], &got) != nil || json.Unmarshal(info["type"], &kind) != nil {
		return launchSkip
	}
	if got == target && kind == "browser" {
		return launchAccept
	}
	return launchRefuse
}

func (r *Registry) confirmFixture(ctx context.Context, s relayStream, e *entry, conn *websocket.Conn, reader *messageReader) (*fixtureStream, error) {
	b := e.fixture
	if b == nil {
		return nil, nil
	}
	if err := confirmLaunch(ctx, conn, reader, b.target); err != nil {
		_ = conn.CloseNow()
		r.logf("cdp %s: %v", e.info.ID, err)
		_ = s.Reset("ECONNREFUSED: " + err.Error())
		return nil, err
	}
	return &fixtureStream{key: b.key, browser: e.info.ID, target: b.target}, nil
}

type fixtureStream struct {
	key     []byte
	browser string
	target  string
	used    int
}

func (f *fixtureStream) receipt(nonce string) string {
	mac := hmac.New(sha256.New, f.key)
	for i, part := range []string{fixtureReceiptLabel, f.browser, f.target, nonce} {
		if i > 0 {
			mac.Write([]byte{0})
		}
		mac.Write([]byte(part))
	}
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (f *fixtureStream) answer(c *command) []byte {
	f.used++
	if f.used > maxFixtureReceipts {
		return fixtureError(c.id, "slicc: at most "+strconv.Itoa(maxFixtureReceipts)+" receipts on a stream")
	}
	nonce, ok := c.params["nonce"].(string)
	if !ok || !validRun(nonce, 16, 128, true) {
		return fixtureError(c.id, "slicc: "+fixtureReceiptMethod+" needs params.nonce of 16-128 characters from A-Z, a-z, 0-9, - and _")
	}
	return encode(map[string]any{"id": c.id, "result": map[string]any{"receipt": f.receipt(nonce)}})
}

func fixtureError(id int64, message string) []byte {
	return encode(map[string]any{"id": id, "error": map[string]any{"code": -32602, "message": message}})
}

func (rl *relay) fixtureReceipt(c *command) (bool, bool) {
	if rl.fixture == nil || c == nil || c.method != fixtureReceiptMethod || c.sessionSet {
		return false, true
	}
	if err := rl.writeOwn(rl.fixtureReply(c)); err != nil {
		_ = rl.conn.CloseNow()
		return true, false
	}
	return true, true
}

func (rl *relay) fixtureReply(c *command) []byte {
	reason := ""
	if c.id >= relayIDBase {
		reason = "id " + itoa(c.id) + " is reserved"
	} else {
		rl.g.mu.Lock()
		busy := rl.g.callBusyLocked(callKey{"", c.id})
		rl.g.mu.Unlock()
		if busy {
			reason = "id " + itoa(c.id) + " is in use"
		}
	}
	if reason == "" {
		return rl.fixture.answer(c)
	}
	rl.g.logf("cdp: refused %s: %s", c.method, reason)
	return refusal(c.id, "", reason)
}

func (rl *relay) writeOwn(data []byte) error {
	rl.pageMu.Lock()
	defer rl.pageMu.Unlock()
	reservation := rl.s.ReserveAllocation(len(data)+4, false)
	if reservation == nil {
		rl.kill("ENOBUFS: shared HTTP/CDP allocation limit")
		return errAllocation
	}
	defer reservation.Release()
	msg := pageFrame(data)
	n, err := rl.s.Write(msg)
	if err == nil && n != len(msg) {
		err = io.ErrShortWrite
	}
	return err
}
