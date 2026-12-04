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
	"sync/atomic"
	"time"
)

const noticeDomain = "slicc-thread-requester-v1:"

type requesterOffer struct {
	seq         int
	job, holder string
}
type RequesterChannel struct {
	ctx      context.Context
	stop     context.CancelFunc
	offers   chan requesterOffer
	armed    atomic.Int64
	conn     *tls.Conn
	identity ed25519.PublicKey
	binding  [32]byte
	seq      int
	started  bool
	stopped  func() bool
}

func noticeWrite(conn *tls.Conn, v any) error {
	raw, e := json.Marshal(v)
	if e != nil {
		return e
	}
	buf := make([]byte, 4+len(raw))
	binary.BigEndian.PutUint32(buf, uint32(len(raw)))
	copy(buf[4:], raw)
	_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	_, e = conn.Write(buf)
	return e
}
func signedNotice(domain string, binding, body []byte) []byte {
	b := append([]byte(noticeDomain+domain+"\x00"), binding...)
	h := sha256.Sum256(body)
	return append(b, h[:]...)
}
func AuthenticateRequester(ctx context.Context, conn *tls.Conn, route, pin, thread string) (*RequesterChannel, string, error) {
	state := conn.ConnectionState()
	if !state.HandshakeComplete || state.Version != tls.VersionTLS13 || state.NegotiatedProtocol != WorkerProtocol {
		return nil, "", invalid
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	ok := false
	defer func() {
		if !ok {
			stop()
			_ = conn.Close()
		}
	}()
	nonce := random(32)
	_ = conn.SetReadDeadline(time.Now().Add(20 * time.Second))
	if e := noticeWrite(conn, map[string]string{"type": "identify", "nonce": enc.EncodeToString(nonce)}); e != nil {
		return nil, "", e
	}
	var r struct {
		Type   string `json:"type"`
		Thread string `json:"thread"`
		JWK    jwk    `json:"jwk"`
		Sig    string `json:"sig"`
	}
	if !read(conn, &r) || r.Type != "identity" || r.Thread != thread {
		return nil, "", errors.New("unexpected requester thread")
	}
	pub, fp := r.JWK.key()
	body := []byte(route + "\x00" + thread + "\x00" + pin)
	if pub == nil || !ed25519.Verify(pub, signedNotice("identity", nonce, body), decode(r.Sig, 64)) {
		return nil, "", errors.New("requester identity proof refused")
	}
	if e := conn.SetReadDeadline(time.Time{}); e != nil {
		return nil, "", e
	}
	ok = true
	live, cancel := context.WithCancel(ctx)
	ch := &RequesterChannel{ctx: live, stop: cancel, offers: make(chan requesterOffer, 1), conn: conn, identity: pub, binding: sha256.Sum256(signedNotice("identity", nonce, body)), stopped: stop}
	_ = conn.SetReadDeadline(time.Time{})
	ch.armed.Store(1)
	go ch.monitor()
	return ch, fp, nil
}
func (r *RequesterChannel) Context() context.Context { return r.ctx }
func (r *RequesterChannel) Close()                   { r.stop(); r.stopped(); _ = r.conn.Close() }
func (r *RequesterChannel) Next() (string, string, error) {
	if !r.started {
		r.started = true
		_ = r.conn.SetReadDeadline(time.Now().Add(time.Hour))
		if e := noticeWrite(r.conn, map[string]string{"type": "trusted"}); e != nil {
			return "", "", e
		}
	}
	select {
	case <-r.ctx.Done():
		return "", "", retired
	case v := <-r.offers:
		r.seq = v.seq
		return v.job, v.holder, nil
	}
}
func (r *RequesterChannel) monitor() {
	defer r.Close()
	for {
		var offer struct {
			Seq    int    `json:"seq"`
			Job    string `json:"job"`
			Holder string `json:"holder"`
			Sig    string `json:"sig"`
		}
		if !read(r.conn, &offer) || offer.Seq < 1 || !r.armed.CompareAndSwap(int64(offer.Seq), 0) || !ValidJKT(offer.Holder) || decode(offer.Job, 18) == nil {
			return
		}
		body, _ := json.Marshal([]any{offer.Seq, offer.Job, offer.Holder})
		if !ed25519.Verify(r.identity, signedNotice("job", r.binding[:], body), decode(offer.Sig, 64)) {
			return
		}
		_ = r.conn.SetReadDeadline(time.Time{})
		select {
		case <-r.ctx.Done():
			return
		case r.offers <- requesterOffer{offer.Seq, offer.Job, offer.Holder}:
		}
	}
}
func (r *RequesterChannel) Finished() error {
	r.armed.Store(int64(r.seq) + 1)
	_ = r.conn.SetReadDeadline(time.Now().Add(time.Hour))
	return noticeWrite(r.conn, map[string]any{"type": "finished", "seq": r.seq})
}
