package lease

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/link"
)

const (
	JobRequest = "R1"
	JobLease   = "L1"
)

const (
	actionWait  = 20 * time.Second
	replyWait   = 25 * time.Second
	openWait    = 10 * time.Second
	maxJobReply = 128 << 10
)

type Grant struct {
	ID    string
	Exp   time.Time
	Allow []Rule
}

type Holder struct {
	key   ed25519.PrivateKey
	pub   jwk
	jkt   string
	allow []Rule
	ttl   int
	gate  chan struct{}

	mu      sync.Mutex
	lk      *link.Link
	state   string
	request string
	jwt     string
	grant   Grant
	data    *link.Stream
	last    int
}

func NewHolder(allow []Rule, ttl int) (*Holder, error) {
	if !ValidRules(allow, nil) || ttl < 1 || ttl > MaxTTL {
		return nil, invalid
	}
	pub, priv, e := ed25519.GenerateKey(rand.Reader)
	if e != nil {
		return nil, e
	}
	k := jwk{Crv: "Ed25519", Kty: "OKP", X: enc.EncodeToString(pub)}
	_, jkt := k.key()
	if jkt == "" {
		return nil, invalid
	}
	return &Holder{key: priv, pub: k, jkt: jkt, allow: slices.Clone(allow), ttl: ttl, gate: make(chan struct{}, 1), state: "E_PENDING"}, nil
}

func (h *Holder) JKT() string { return h.jkt }

func (h *Holder) Allow() []Rule { return slices.Clone(h.allow) }

func (h *Holder) TTL() int { return h.ttl }

func (h *Holder) setState(s string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.state == "" || h.state == "E_PENDING" {
		h.state = s
	}
}

func (h *Holder) Lost() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.lk = nil
	if h.state == "" || h.state == "E_PENDING" {
		h.state = "E_UNAVAILABLE"
	}
}

func resetCode(e error) string {
	var r *link.ResetError
	if errors.As(e, &r) {
		return r.Code
	}
	return ""
}

func (h *Holder) prove(s *link.Stream, mode string, binding []byte) bool {
	var o struct {
		Nonce string `json:"nonce"`
	}
	if json.Unmarshal(s.OpenedPayload(), &o) != nil {
		return false
	}
	nonce := decode(o.Nonce, 32)
	if nonce == nil {
		return false
	}
	sig := ed25519.Sign(h.key, proof(mode, nonce, binding))
	return send(s, map[string]string{"type": "proof", "sig": enc.EncodeToString(sig)})
}

type brokerMsg struct {
	Type    string          `json:"type"`
	ID      int             `json:"id,omitempty"`
	Request string          `json:"request,omitempty"`
	JWT     string          `json:"jwt,omitempty"`
	Reason  string          `json:"reason,omitempty"`
	Message string          `json:"message,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
}

func (h *Holder) Request(ctx context.Context, lk *link.Link, onPending func(string)) (Grant, error) {
	h.mu.Lock()
	h.lk = lk
	h.mu.Unlock()
	octx, cancel := context.WithTimeout(ctx, openWait)
	s, e := lk.Open(octx, open{Kind: Cap, Mode: "request", Key: h.pub, Allow: h.allow, TTL: h.ttl}, link.OpenOptions{})
	cancel()
	if e != nil {
		return Grant{}, h.fail(e)
	}
	defer func() { _ = s.Reset("E_CLOSED") }()
	stop := context.AfterFunc(ctx, func() { _ = s.Reset("ECANCELED") })
	defer stop()
	if !h.prove(s, "request", decode(h.jkt, 32)) {
		return Grant{}, h.fail(nil)
	}
	var m brokerMsg
	if !read(s, &m) || m.Type != "pending" || m.Request == "" {
		return Grant{}, h.fail(s.Err())
	}
	h.mu.Lock()
	h.request = m.Request
	h.mu.Unlock()
	if onPending != nil {
		onPending(m.Request)
	}
	m = brokerMsg{}
	if !read(s, &m) {
		return Grant{}, h.fail(s.Err())
	}
	switch {
	case m.Type == "error" && m.Reason == "E_DENIED":
		h.setState("E_DENIED")
		return Grant{}, errors.New("E_DENIED")
	case m.Type == "error":
		return Grant{}, h.fail(errors.New(m.Reason))
	case m.Type != "grant" || m.JWT == "":
		return Grant{}, h.fail(nil)
	}
	g, ok := h.check(m.JWT)
	if !ok {
		return Grant{}, h.fail(nil)
	}
	h.mu.Lock()
	if h.state == "E_PENDING" {
		h.state, h.jwt, h.grant = "", m.JWT, g
	}
	h.mu.Unlock()
	return g, nil
}

func (h *Holder) fail(e error) error {
	code := resetCode(e)
	if code == "" && e != nil && strings.HasPrefix(e.Error(), "E_") {
		code = e.Error()
	}
	switch code {
	case "E_DENIED", "E_EXPIRED", "E_REVOKED":
		h.setState(code)
	default:
		h.setState("E_UNAVAILABLE")
		if code == "" {
			code = "E_UNAVAILABLE"
		}
	}
	return errors.New(code)
}

func (h *Holder) check(jwt string) (Grant, bool) {
	p := strings.Split(jwt, ".")
	if len(p) != 3 {
		return Grant{}, false
	}
	raw, e := enc.DecodeString(p[1])
	var c claims
	if e != nil || json.Unmarshal(raw, &c) != nil {
		return Grant{}, false
	}
	now := time.Now().Unix()
	if c.CNF.JKT != h.jkt || c.ID == "" || c.Exp <= now || c.Exp > now+int64(h.ttl)+5 || !slices.Equal(c.Allow, h.allow) {
		return Grant{}, false
	}
	return Grant{ID: c.ID, Exp: time.Unix(c.Exp, 0), Allow: c.Allow}, true
}

func (h *Holder) stream(ctx context.Context) (*link.Stream, string) {
	h.mu.Lock()
	s, lk, jwt, state := h.data, h.lk, h.jwt, h.state
	h.mu.Unlock()
	if state != "" {
		return nil, state
	}
	if s != nil {
		select {
		case <-s.Done():
			if code := resetCode(s.Err()); code == "E_REVOKED" || code == "E_EXPIRED" {
				h.setState(code)
				return nil, code
			}
		default:
			return s, ""
		}
	}
	if lk == nil {
		return nil, "E_UNAVAILABLE"
	}
	octx, cancel := context.WithTimeout(ctx, openWait)
	defer cancel()
	s, e := lk.Open(octx, open{Kind: Cap, Mode: "data", Key: h.pub, JWT: jwt}, link.OpenOptions{})
	if e != nil {
		if code := resetCode(e); code == "E_REVOKED" || code == "E_EXPIRED" {
			h.setState(code)
			return nil, code
		}
		return nil, "E_UNAVAILABLE"
	}
	digest := sha256.Sum256([]byte(jwt))
	var m brokerMsg
	_ = s.SetReadDeadline(time.Now().Add(openWait))
	if !h.prove(s, "data", digest[:]) || !read(s, &m) || m.Type != "ready" {
		code := resetCode(s.Err())
		_ = s.Reset("E_CLOSED")
		if code == "E_REVOKED" || code == "E_EXPIRED" {
			h.setState(code)
			return nil, code
		}
		return nil, "E_UNAVAILABLE"
	}
	_ = s.SetReadDeadline(time.Time{})
	h.mu.Lock()
	h.data, h.last = s, 0
	h.mu.Unlock()
	return s, ""
}

func (h *Holder) act(ctx context.Context, op string, args json.RawMessage) (json.RawMessage, string) {
	t := time.NewTimer(actionWait)
	defer t.Stop()
	select {
	case h.gate <- struct{}{}:
	case <-t.C:
		return nil, "E_UNAVAILABLE"
	case <-ctx.Done():
		return nil, "E_UNAVAILABLE"
	}
	defer func() { <-h.gate }()
	s, reason := h.stream(ctx)
	if s == nil {
		return nil, reason
	}
	h.mu.Lock()
	h.last++
	id := h.last
	h.mu.Unlock()
	if !send(s, map[string]any{"type": "action", "id": id, "op": op, "args": args}) {
		_ = s.Reset("E_CLOSED")
		return nil, "E_UNAVAILABLE"
	}
	_ = s.SetReadDeadline(time.Now().Add(replyWait))
	var m brokerMsg
	if !read(s, &m) || m.ID != id {
		code := resetCode(s.Err())
		_ = s.Reset("E_CLOSED")
		if code == "E_REVOKED" || code == "E_EXPIRED" {
			h.setState(code)
			return nil, code
		}
		return nil, "E_OUTCOME_UNKNOWN"
	}
	_ = s.SetReadDeadline(time.Time{})
	switch m.Type {
	case "result":
		if len(m.Result) == 0 {
			return nil, "E_OUTCOME_UNKNOWN"
		}
		return m.Result, ""
	case "error":
		switch m.Reason {
		case "E_INVALID":
			return nil, "E_UNSUPPORTED"
		case "E_SCOPE", "E_STALE", "E_UNSUPPORTED", "E_EXPIRED", "E_REVOKED":
			if m.Reason == "E_EXPIRED" || m.Reason == "E_REVOKED" {
				h.setState(m.Reason)
			}
			return nil, m.Reason
		case "E_BUSY":
			return nil, "E_UNAVAILABLE"
		}
	}
	return nil, "E_OUTCOME_UNKNOWN"
}

type jobCall struct {
	ID     int             `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

func jobError(reason string) []byte {
	b, _ := json.Marshal(map[string]any{"id": 1, "error": map[string]any{"code": -32000, "message": "Lease call refused.", "data": map[string]string{"reason": reason}}})
	return b
}

func jobResult(v any) []byte {
	b, e := json.Marshal(map[string]any{"id": 1, "result": v})
	if e != nil || len(b) >= maxJobReply {
		return jobError("E_OUTCOME_UNKNOWN")
	}
	return b
}

func brokerArgs(op string, raw json.RawMessage) (json.RawMessage, bool) {
	var click struct {
		Ref string `json:"ref"`
	}
	if op == "click" {
		return raw, strict(raw, &click)
	}
	var fill struct {
		Ref   string `json:"ref"`
		Value string `json:"value"`
	}
	if !strict(raw, &fill) {
		return nil, false
	}
	out, e := json.Marshal(map[string]string{"ref": fill.Ref, "text": fill.Value})
	return out, e == nil
}

func (h *Holder) Answer(ctx context.Context, record []byte) []byte {
	var c jobCall
	d := json.NewDecoder(bytes.NewReader(record))
	if d.Decode(&c) != nil || c.ID != 1 {
		return jobError("E_UNSUPPORTED")
	}
	switch c.Method {
	case "Slicc.leaseRequest":
		var p struct {
			Allow  []Rule `json:"allow"`
			TTL    int    `json:"ttlSeconds"`
			Reason string `json:"reason"`
			Lease  string `json:"lease"`
		}
		if json.Unmarshal(c.Params, &p) != nil || p.Lease != "" || p.TTL != h.ttl || !slices.Equal(p.Allow, h.allow) {
			return jobError("E_UNSUPPORTED")
		}
		return jobResult(map[string]string{"request": JobRequest, "lease": JobLease, "jkt": h.jkt})
	case "Slicc.leaseAction":
		var p struct {
			Lease string          `json:"lease"`
			Op    string          `json:"op"`
			Args  json.RawMessage `json:"args"`
		}
		if json.Unmarshal(c.Params, &p) != nil {
			return jobError("E_UNSUPPORTED")
		}
		if p.Lease != JobLease {
			return jobError("E_STALE")
		}
		switch p.Op {
		case "goto":
			var a struct {
				URL string `json:"url"`
			}
			if json.Unmarshal(p.Args, &a) != nil || !matches(h.allow, a.URL, nil) {
				return jobError("E_SCOPE")
			}
		case "snapshot":
		case "click", "fill":
			var ok bool
			if p.Args, ok = brokerArgs(p.Op, p.Args); !ok {
				return jobError("E_UNSUPPORTED")
			}
		default:
			return jobError("E_UNSUPPORTED")
		}
		r, reason := h.act(ctx, p.Op, p.Args)
		if reason != "" {
			return jobError(reason)
		}
		return jobResult(map[string]json.RawMessage{"result": r})
	}
	return jobError("E_UNSUPPORTED")
}
