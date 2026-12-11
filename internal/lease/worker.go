//go:build !wasip1

package lease

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/tls"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"time"
)

const WorkerProtocol = "slicc-worker-lease-v1"

type workerWire struct {
	ctx        context.Context
	cancel     context.CancelFunc
	conn       *tls.Conn
	inbox, out chan []byte
}

func (w *workerWire) pump() {
	go func() {
		defer w.cancel()
		for {
			var h [4]byte
			if _, e := io.ReadFull(w.conn, h[:]); e != nil {
				return
			}
			n := binary.BigEndian.Uint32(h[:])
			if n == 0 || n > 65536 {
				return
			}
			buf := make([]byte, n)
			if _, e := io.ReadFull(w.conn, buf); e != nil {
				return
			}
			select {
			case w.inbox <- buf:
			default:
				return
			}
		}
	}()
	go func() {
		for {
			select {
			case <-w.ctx.Done():
				return
			case buf := <-w.out:
				_ = w.conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
				if _, e := w.conn.Write(buf); e != nil {
					w.cancel()
					return
				}
			}
		}
	}()
}
func (w *workerWire) emit(v any) bool {
	raw, e := json.Marshal(v)
	if e != nil || len(raw) > 65536 {
		return false
	}
	buf := make([]byte, len(raw)+4)
	binary.BigEndian.PutUint32(buf, uint32(len(raw)))
	copy(buf[4:], raw)
	select {
	case <-w.ctx.Done():
		return false
	case w.out <- buf:
		return true
	default:
		return false
	}
}

func (w *workerWire) recv(v any) bool {
	select {
	case <-w.ctx.Done():
		return false
	case buf := <-w.inbox:
		return strict(buf, v)
	}
}

func (b *Broker) workerRequest(w *workerWire, expected string) (*pending, ed25519.PublicKey, error) {
	_ = w.conn.SetReadDeadline(time.Now().Add(20 * time.Second))
	nonce := random(32)
	if !w.emit(map[string]string{"type": "challenge", "nonce": enc.EncodeToString(nonce)}) {
		return nil, nil, busy
	}
	var signed struct {
		JWK   jwk    `json:"jwk"`
		Offer string `json:"offer"`
		Sig   string `json:"sig"`
	}
	if !w.recv(&signed) {
		return nil, nil, invalid
	}
	pub, jkt := signed.JWK.key()
	raw, e := enc.DecodeString(signed.Offer)
	if e != nil || pub == nil || jkt != expected || len(raw) > 8192 {
		return nil, nil, errors.New("worker holder mismatch")
	}
	digest := sha256.Sum256(raw)
	transcript := append([]byte(WorkerProtocol+":request\x00"), nonce...)
	transcript = append(transcript, digest[:]...)
	if !ed25519.Verify(pub, transcript, decode(signed.Sig, 64)) {
		return nil, nil, errors.New("worker proof refused")
	}
	var offer struct {
		Allow []Rule   `json:"allow"`
		Can   []string `json:"can,omitempty"`
		TTL   int      `json:"ttlSeconds"`
	}
	if !strict(raw, &offer) || offer.Can == nil && len(offer.Allow) != 1 || !b.validRequest(open{Allow: offer.Allow, Can: offer.Can, TTL: offer.TTL}) {
		return nil, nil, invalid
	}
	p, e := b.register(jkt, open{Allow: offer.Allow, Can: offer.Can, TTL: offer.TTL}, w.ctx.Done())
	return p, pub, e
}
func (b *Broker) workerDecision(w *workerWire, p *pending, pendingID chan<- Pending) (string, error) {
	defer func() { _ = b.Deny(p.Request) }()
	_ = w.conn.SetReadDeadline(p.until)
	if !w.emit(map[string]string{"type": "pending"}) {
		return "", busy
	}
	select {
	case pendingID <- p.Pending:
	case <-w.ctx.Done():
		return "", retired
	}
	timer := time.NewTimer(time.Until(p.until))
	defer timer.Stop()
	var d Decision
	select {
	case <-w.ctx.Done():
		return "", retired
	case <-timer.C:
		return "", expired
	case d = <-p.deliver:
	}
	return d.jwt, d.err
}
func (b *Broker) WorkerSession(parent context.Context, conn *tls.Conn, expected string, pendingID chan<- Pending) error {
	state := conn.ConnectionState()
	if !state.HandshakeComplete || state.Version != tls.VersionTLS13 || state.NegotiatedProtocol != WorkerProtocol || !ValidJKT(expected) {
		return invalid
	}

	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	defer func() { _ = conn.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	w := &workerWire{ctx, cancel, conn, make(chan []byte, 2), make(chan []byte, 16)}
	w.pump()
	p, pub, e := b.workerRequest(w, expected)
	if e != nil {
		return e
	}
	jwt, e := b.workerDecision(w, p, pendingID)
	if e != nil {
		return e
	}
	c, e := b.verify(jwt, expected)
	if e != nil {
		return e
	}
	defer func() { _ = b.Revoke(c.ID) }()
	a, e := b.current(c)
	if e != nil {
		return e
	}
	cut := context.AfterFunc(a.ctx, w.cancel)
	defer cut()
	nonce := random(32)
	_ = w.conn.SetReadDeadline(time.Now().Add(20 * time.Second))
	if !w.emit(map[string]string{"type": "grant", "jwt": jwt, "nonce": enc.EncodeToString(nonce)}) {
		return busy
	}
	var ack struct {
		Sig string `json:"sig"`
	}
	digest := sha256.Sum256([]byte(jwt))
	if !w.recv(&ack) || !ed25519.Verify(pub, proof("data", nonce, digest[:]), decode(ack.Sig, 64)) {
		return invalid
	}
	if _, e = b.current(c); e != nil {
		return e
	}
	if !w.emit(map[string]string{"type": "ready"}) {
		return busy
	}
	_ = w.conn.SetReadDeadline(time.Unix(c.Exp, 0))
	if c.Can != nil {
		b.mu.Lock()
		if b.active[a.ID] == a {
			a.live = true
			a.notify = func(s Scope) {
				_ = w.conn.SetReadDeadline(time.Unix(s.Exp, 0))
				if !w.emit(map[string]any{"type": "scope", "allow": s.Allow, "can": s.Can, "exp": s.Exp}) {
					w.cancel()
				}
			}
		}
		b.mu.Unlock()
	}
	return b.workerActions(w, a)
}

type expandArgs struct {
	Allow []Rule   `json:"allow,omitempty"`
	Can   []string `json:"can,omitempty"`
}

func (b *Broker) expand(a *active, raw json.RawMessage) (map[string]any, error) {
	var x expandArgs
	if !strict(raw, &x) || len(x.Allow) > 8 || len(x.Can) > len(Capabilities) || len(x.Allow)+len(x.Can) == 0 {
		return nil, invalid
	}
	for _, r := range x.Allow {
		if !r.Valid(b.origins) {
			return nil, invalid
		}
	}
	for _, c := range x.Can {
		if !slices.Contains(Capabilities, c) {
			return nil, invalid
		}
	}
	out, e := b.ask(a, x)
	detail := []string{}
	for _, r := range x.Allow {
		detail = append(detail, r.URL)
	}
	detail = append(detail, x.Can...)
	outcome := "queued"
	if e != nil {
		outcome = e.Error()
	} else if out["granted"] == true {
		outcome = "granted"
	}
	b.record(Record{At: time.Now(), Lease: a.ID, Op: "expand", Detail: strings.Join(detail, " "), Outcome: outcome})
	return out, e
}
func (b *Broker) workerActions(w *workerWire, a *active) error {
	for id := 1; id <= 1<<30; id++ {
		var action struct {
			ID   int             `json:"id"`
			Op   string          `json:"op"`
			Args json.RawMessage `json:"args"`
		}
		if !w.recv(&action) || action.ID != id {
			return invalid
		}
		if _, e := b.live(a); e != nil {
			return e
		}
		var e error
		if action.Op == "expand" && a.live {
			var out map[string]any
			if out, e = b.expand(a, action.Args); e == nil && !w.emit(map[string]any{"type": "result", "id": id, "result": out}) {
				return busy
			}
		} else {
			e = b.action(w.ctx, a, action.Op, action.Args, func(result any) bool { return w.emit(map[string]any{"type": "result", "id": id, "result": result}) })
		}
		if e != nil && !w.emit(failure(e, id)) {
			return busy
		}
	}
	return invalid
}
