//go:build !wasip1

package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"runtime"
	"sync"
	"time"

	guarded "github.com/ai-ecoverse/slicc-cli/internal/caps/cdp"
	"github.com/ai-ecoverse/slicc-cli/internal/ctl"
	"github.com/ai-ecoverse/slicc-cli/internal/lease"
)

const headlessMode = "lease-listener"
const noticeCommand = "slicc lease review --pending"

var errStaleReview = errors.New("review expired, withdrawn or already answered; nothing issued")

type listenerCard struct {
	Ticket    string         `json:"ticket"`
	Kind      string         `json:"kind"`
	Until     int64          `json:"until"`
	Origin    string         `json:"origin"`
	Thread    string         `json:"thread"`
	Label     string         `json:"label"`
	Pin       string         `json:"broker,omitempty"`
	Requester string         `json:"requester,omitempty"`
	Offer     *lease.Pending `json:"offer,omitempty"`
}
type listenerQuestion struct {
	card   listenerCard
	ctx    context.Context
	answer chan string
	apply  func(string) (string, error)
}
type listenerDesk struct {
	quiet   bool
	mu      sync.Mutex
	pending *listenerQuestion
	broker  *lease.Broker
	out     io.Writer
}

func deskFail(e error) map[string]any { return map[string]any{"ok": false, "error": e.Error()} }
func (d *listenerDesk) serve() (*ctl.Server, error) {
	h := ctl.NewHolder(headlessMode, version)
	h.Update(func(s *ctl.Status) { s.Offers = []string{lease.Cap} })
	h.Answer(ctl.OpReviewShow, d.show)
	h.Answer(ctl.OpReviewAnswer, d.decide)
	h.Answer(ctl.OpLeaseList, func(ctl.Request) map[string]any {
		d.mu.Lock()
		defer d.mu.Unlock()
		s := lease.Snapshot{Active: []lease.Active{}}
		if d.broker != nil {
			s = d.broker.List()
		}
		return map[string]any{"ok": true, "pending": []lease.Pending{}, "active": s.Active}
	})
	h.Answer(ctl.OpLeaseRevoke, func(q ctl.Request) map[string]any {
		d.mu.Lock()
		defer d.mu.Unlock()
		if d.broker == nil {
			return deskFail(errStaleReview)
		}
		if e := d.broker.Revoke(q.Lease); e != nil {
			return deskFail(e)
		}
		return map[string]any{"ok": true}
	})
	return ctl.Serve(h)
}
func (q *listenerQuestion) live() bool {
	return q != nil && q.ctx.Err() == nil && time.Now().UnixMilli() < q.card.Until
}
func (d *listenerDesk) show(req ctl.Request) map[string]any {
	d.mu.Lock()
	defer d.mu.Unlock()
	q := d.pending
	if q.live() && (req.Request == "" || req.Request == q.card.Ticket) {
		return map[string]any{"ok": true, "review": q.card}
	}
	return map[string]any{"ok": true}
}
func (c listenerCard) accepts(v string) bool {
	if v == "deny" {
		return true
	}
	switch c.Kind {
	case "connect":
		return v == "connect"
	case "trust":
		return v == "once" || v == "remember"
	case "browser":
		return guarded.LocalEndpoint(v)
	case "lease":
		return v == "approve"
	}
	return false
}
func (d *listenerDesk) decide(req ctl.Request) map[string]any {
	d.mu.Lock()
	defer d.mu.Unlock()
	q := d.pending
	if !q.live() || req.Request != q.card.Ticket || !q.card.accepts(req.Decision) {
		return deskFail(errStaleReview)
	}
	d.pending = nil
	id := ""
	if q.apply != nil && req.Decision != "deny" {
		var err error
		id, err = q.apply(req.Decision)
		if err != nil {
			q.answer <- "deny"
			return deskFail(err)
		}
	}
	q.answer <- req.Decision
	return map[string]any{"ok": true, "lease": id}
}
func (d *listenerDesk) ask(ctx context.Context, c listenerCard, apply func(string) (string, error)) (string, error) {
	deadline, ok := ctx.Deadline()
	if !ok || ctx.Err() != nil {
		return "", errStaleReview
	}
	var token [18]byte
	if _, e := rand.Read(token[:]); e != nil {
		return "", e
	}
	c.Ticket = base64.RawURLEncoding.EncodeToString(token[:])
	c.Until = deadline.UnixMilli()
	q := &listenerQuestion{c, ctx, make(chan string, 1), apply}
	d.mu.Lock()
	if d.pending != nil {
		d.mu.Unlock()
		return "", errors.New("another local review is pending")
	}
	d.pending = q
	d.mu.Unlock()
	defer func() {
		d.mu.Lock()
		if d.pending == q {
			d.pending = nil
		}
		d.mu.Unlock()
	}()
	fmt.Fprintf(d.out, "Local %s review pending. Run: %s %s\n", c.Kind, noticeCommand, c.Ticket)
	if !d.quiet {
		go notifyListener(ctx)
	}
	var answer string
	select {
	case answer = <-q.answer:
	case <-ctx.Done():
		d.mu.Lock()
		defer d.mu.Unlock()
		select {
		case answer = <-q.answer:
		default:
			return "", errStaleReview
		}
	}
	if answer == "deny" {
		return "", errNotApproved
	}
	return answer, nil
}
func notifyListener(parent context.Context) {
	ctx, cancel := context.WithTimeout(parent, 2*time.Second)
	defer cancel()
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.CommandContext(ctx, "/usr/bin/osascript", "-e", `display notification "Open a local terminal and run slicc lease review --pending" with title "SLICC: operator review requested"`)
	case "linux":
		cmd = exec.CommandContext(ctx, "/usr/bin/notify-send", "SLICC: operator review requested", "Open a local terminal and run slicc lease review --pending")
	default:
		return
	}
	_ = cmd.Run()
}
func (d *listenerDesk) grant(ctx context.Context, ended <-chan struct{}, b *lease.Broker, p lease.Pending, l *workerListener) error {
	d.mu.Lock()
	d.broker = b
	d.mu.Unlock()
	defer func() { d.mu.Lock(); d.broker = nil; d.mu.Unlock() }()
	review, cancel := context.WithDeadline(ctx, time.Unix(p.ReviewBy, 0))
	defer cancel()
	_, e := d.ask(review, listenerCard{Kind: "lease", Thread: l.identity.Thread, Origin: l.identity.Origin, Label: l.identity.Label, Requester: l.identity.Fingerprint, Offer: &p}, func(string) (string, error) { return b.ApproveID(p.Request) })
	if e != nil {
		_ = b.Deny(p.Request)
		if errors.Is(e, errStaleReview) {
			return errNotApproved
		}
		return e
	}
	<-ended
	fmt.Fprintln(d.out, "Lease ended. No further reads.")
	return nil
}
