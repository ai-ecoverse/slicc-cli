//go:build !wasip1

package main

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"regexp"
	"strconv"
	"strings"
	"time"

	guarded "github.com/ai-ecoverse/slicc-cli/internal/caps/cdp"
	"github.com/ai-ecoverse/slicc-cli/internal/ctl"
	"github.com/ai-ecoverse/slicc-cli/internal/lease"
	"github.com/coder/websocket"
	"github.com/muesli/cancelreader"
	"golang.org/x/term"
)

const workerUsage = "slicc lease worker --endpoint <https://worker/path> --to jkt:<holder> [--browser <loopback-http-origin>]"
const brokerName = "broker.slicc.invalid"

var workerPath = regexp.MustCompile(`^(/[A-Za-z0-9_-]+)+$`)
var workerHost = regexp.MustCompile(`^[a-zA-Z0-9.:-]+$`)

func workerEndpoint(raw string) (*url.URL, error) {
	u, e := url.Parse(raw)
	if e != nil || len(raw) > 2048 || u.User != nil || !workerHost.MatchString(u.Host) || u.Hostname() == "" || !workerPath.MatchString(u.EscapedPath()) || strings.ContainsAny(raw, "?#") || u.Scheme != "https" && (u.Scheme != "http" || u.Hostname() != "127.0.0.1") {
		return nil, errors.New("need an explicit HTTPS Worker endpoint without credentials, query or fragment")
	}
	return u, nil
}
func workerCertificate() (tls.Certificate, string, error) {
	k, e := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if e != nil {
		return tls.Certificate{}, "", e
	}
	serial, e := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if e != nil {
		return tls.Certificate{}, "", e
	}
	now := time.Now()
	tpl := &x509.Certificate{Subject: pkix.Name{CommonName: brokerName}, SerialNumber: serial, NotBefore: now.Add(-time.Minute), NotAfter: now.Add(25 * time.Hour), DNSNames: []string{brokerName}, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, BasicConstraintsValid: true}
	der, e := x509.CreateCertificate(rand.Reader, tpl, tpl, &k.PublicKey, k)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: k}, fmt.Sprintf("%x", sha256.Sum256(der)), e
}
func workerConfirm(ctx context.Context, out io.Writer, word string) bool {
	return workerWord(ctx, out, fmt.Sprintf("Type %s to continue (Enter cancels): ", word)) == word
}
func workerWord(ctx context.Context, out io.Writer, prompt string) string {
	reader, e := cancelreader.NewReader(os.Stdin)
	if e != nil {
		return ""
	}
	defer func() { _ = reader.Close() }()
	finished := make(chan struct{})
	stop := context.AfterFunc(ctx, func() { reader.Cancel(); close(finished) })
	flushLeaseInput(int(os.Stdin.Fd()))
	fmt.Fprint(out, prompt)
	word := line(bufio.NewReader(reader), io.Discard, "")
	if !stop() {
		<-finished
	}
	if ctx.Err() != nil {
		return ""
	}
	return word
}

var errWorkerJobGone = errors.New("worker request is no longer pending")
var errNotLinked = errors.New("worker did not accept the paired connection")
var errWorkerBusy = errors.New("worker asked to slow down")
var errWorkerUnreachable = errors.New("worker could not be reached")

func transient(e error) bool {
	var cert *tls.CertificateVerificationError
	var alert tls.AlertError
	var header tls.RecordHeaderError
	if errors.As(e, &cert) || errors.As(e, &alert) || errors.As(e, &header) {
		return false
	}
	var ne net.Error
	return errors.Is(e, context.DeadlineExceeded) || errors.As(e, &ne)
}

func dialWorker(ctx context.Context, u *url.URL, cert tls.Certificate) (*tls.Conn, error) {
	if u.Scheme == "https" {
		u.Scheme = "wss"
	} else {
		u.Scheme = "ws"
	}
	dial, done := context.WithTimeout(ctx, 20*time.Second)
	defer done()
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = nil
	defer tr.CloseIdleConnections()
	ws, res, e := websocket.Dial(dial, u.String(), &websocket.DialOptions{HTTPClient: &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, Subprotocols: []string{lease.WorkerProtocol}, HTTPHeader: http.Header{"Slicc-Lease-Certificate": {base64.RawURLEncoding.EncodeToString(cert.Certificate[0])}}})
	if e != nil {
		switch {
		case res == nil && transient(e):
			return nil, errWorkerUnreachable
		case res == nil:
			return nil, fmt.Errorf("could not connect to %s: %w", u.Host, e)
		case res.StatusCode == http.StatusGone:
			return nil, errWorkerJobGone
		case res.StatusCode == http.StatusTooManyRequests:
			return nil, errWorkerBusy
		}
		return nil, errNotLinked
	}
	success := false
	defer func() {
		if !success {
			_ = ws.CloseNow()
		}
	}()
	if ws.Subprotocol() != lease.WorkerProtocol {
		return nil, errors.New("worker did not negotiate the lease-only protocol")
	}
	conn := tls.Server(websocket.NetConn(ctx, ws, websocket.MessageBinary), &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS13, NextProtos: []string{lease.WorkerProtocol}, SessionTicketsDisabled: true})
	ws.SetReadLimit(65536)
	if conn.HandshakeContext(dial) != nil || conn.ConnectionState().NegotiatedProtocol != lease.WorkerProtocol {
		return nil, errors.New("worker lease TLS handshake refused")
	}
	success = true
	return conn, nil
}

func scopeLines(p lease.Pending) string {
	var b strings.Builder
	for _, r := range p.Allow {
		fmt.Fprintf(&b, "Scope (%s): %s\n", r.Kind, strconv.QuoteToASCII(r.URL))
	}
	if p.Can == nil {
		b.WriteString("Allows navigation and visible page text. No clicks, forms or unrelated tabs.\n")
		return b.String()
	}
	for _, c := range p.Can {
		fmt.Fprintf(&b, "Can %s: %s\n", c, lease.CapabilityText[c])
	}
	return b.String()
}

func confirmWorkerGrant(ctx context.Context, out io.Writer, b *lease.Broker, p lease.Pending, origin, jkt, profile string) error {
	title := "Read-only browser lease"
	if len(p.Can) > 1 {
		title = "Browser lease"
	}
	fmt.Fprintf(out, "%s\nWorker: %s\nHolder: jkt:%s\nBrowser: %s\n%sDuration: %s from approval\n", title, origin, jkt, strconv.QuoteToASCII(profile), scopeLines(p), time.Duration(p.TTL)*time.Second)
	review, endReview := context.WithDeadline(ctx, time.Unix(p.ReviewBy, 0))
	defer endReview()
	if !workerConfirm(review, out, "APPROVE "+p.Request[:6]) {
		_ = b.Deny(p.Request)
		return errNotApproved
	}
	return nil
}

func workerReview(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("worker", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	raw := fs.String("endpoint", "", "")
	to := fs.String("to", "", "")
	browser := fs.String("browser", "", "")
	if fs.Parse(args) != nil || fs.NArg() != 0 {
		return errors.New(workerUsage)
	}
	jkt, ok := strings.CutPrefix(*to, "jkt:")
	if !ok || !lease.ValidJKT(jkt) {
		return errors.New(workerUsage)
	}
	u, e := workerEndpoint(*raw)
	if e != nil {
		return e
	}
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		return errors.New("worker lease review requires an owner terminal; nothing issued")
	}
	profile := *browser
	if profile == "" {
		*browser, profile, e = wizardBrowser(context.Background(), out)
		if e != nil {
			return e
		}
	}
	if !guarded.LocalEndpoint(*browser) {
		return errors.New("choose a loopback HTTP browser endpoint")
	}
	cert, pin, e := workerCertificate()
	if e != nil {
		return e
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	pair, stop := context.WithTimeout(ctx, 5*time.Minute)
	defer stop()
	fmt.Fprintf(out, "Worker: %s\nHolder: jkt:%s\nIn that job run: slicc lease pair %s\nPairing does not grant access.\n", u, jkt, pin)
	if !workerConfirm(pair, out, "CONNECT") {
		return errNotApproved
	}
	return serveWorkerJob(ctx, u, cert, *browser, profile, jkt, out, nil)
}
func serveWorkerJob(parent context.Context, u *url.URL, cert tls.Certificate, browser, profile, jkt string, out io.Writer, l *workerListener) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	origin := u.Scheme + "://" + u.Host
	conn, e := dialWorker(ctx, u, cert)
	if e != nil {
		return e
	}
	defer func() { _ = conn.Close() }()
	dial, done := context.WithTimeout(ctx, 10*time.Second)
	defer done()
	b, e := lease.New(dial, browser, "worker", []string{origin})
	if e != nil {
		return e
	}
	defer b.Close()
	pCh := make(chan lease.Pending, 1)
	ended := make(chan struct{})
	go func() { defer close(ended); defer cancel(); _ = b.WorkerSession(ctx, conn, jkt, pCh) }()
	var p lease.Pending
	select {
	case p = <-pCh:
	case <-ctx.Done():
		return errors.New("requester disconnected or failed holder verification")
	}
	if l != nil && l.reviews != nil {
		return l.reviews.grant(ctx, ended, b, p, l)
	}
	if l != nil && l.console != nil {
		return l.console.grant(ctx, ended, b, p)
	}
	if e := confirmWorkerGrant(ctx, out, b, p, origin, jkt, profile); e != nil {
		return e
	}
	return liveWorkerGrant(out, b, p, origin, ended)
}

func liveWorkerGrant(out io.Writer, b *lease.Broker, p lease.Pending, origin string, ended <-chan struct{}) error {
	holder := ctl.NewHolder("lease-worker", version)
	holder.Update(func(st *ctl.Status) { st.Offers = []string{lease.Cap}; st.Origin = origin })
	leaseControl(holder, b, false)
	srv, e := ctl.Serve(holder)
	if e != nil {
		return e
	}
	defer srv.Close()
	id, e := b.ApproveID(p.Request)
	if e != nil {
		return e
	}
	fmt.Fprintf(out, "Lease active until expiry or disconnect. Ctrl-C revokes, or run: slicc lease revoke %s\n", id)
	<-ended
	fmt.Fprintln(out, "Lease ended. No further reads.")
	return nil
}
