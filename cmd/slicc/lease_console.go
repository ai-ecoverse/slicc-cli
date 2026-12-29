//go:build !wasip1

package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/browser"
	guarded "github.com/ai-ecoverse/slicc-cli/internal/caps/cdp"
	"github.com/ai-ecoverse/slicc-cli/internal/ctl"
	"github.com/ai-ecoverse/slicc-cli/internal/lease"
	"github.com/ai-ecoverse/slicc-cli/internal/tui"
)

type quietError struct{ error }

func (q quietError) Unwrap() error { return q.error }

type listenerAsker interface {
	ask(ctx context.Context, c listenerCard, apply func(string) (string, error)) (string, error)
}

type consoleQuestion struct {
	card   listenerCard
	ui     tui.ConsoleCard
	ctx    context.Context
	answer chan string
	apply  func(string, []bool) (string, error)
}

func (q *consoleQuestion) live() bool {
	return q != nil && q.ctx.Err() == nil && time.Now().Before(q.ui.Until)
}

type leaseConsole struct {
	mu       sync.Mutex
	base     tui.ConsoleState
	q        *consoleQuestion
	broker   *lease.Broker
	lease    string
	history  []tui.ConsoleRecord
	notes    []tui.ConsoleNote
	profiles map[string]string
	quit     context.CancelFunc
	quitting bool
	done     bool
	partial  string
}

func newLeaseConsole(r requesterPin) *leaseConsole {
	return &leaseConsole{base: tui.ConsoleState{Phase: tui.PhaseStarting, Origin: r.Origin, Thread: r.Thread, Label: r.Label}, profiles: map[string]string{}}
}

func (c *leaseConsole) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	text := c.partial + string(p)
	lines := strings.Split(text, "\n")
	c.partial = lines[len(lines)-1]
	for _, l := range lines[:len(lines)-1] {
		if l = strings.TrimSpace(l); l != "" {
			c.noteLocked(tui.NoteInfo, l)
		}
	}
	return len(p), nil
}

func (c *leaseConsole) noteLocked(level int, text string) {
	c.notes = append(c.notes, tui.ConsoleNote{At: time.Now(), Text: text, Level: level})
	if len(c.notes) > 32 {
		c.notes = slices.Clone(c.notes[len(c.notes)-32:])
	}
}

func (c *leaseConsole) note(level int, text string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.noteLocked(level, text)
}

func (c *leaseConsole) set(f func(*tui.ConsoleState)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	f(&c.base)
}

func (c *leaseConsole) finish(e error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.done = true
	if e != nil {
		c.noteLocked(tui.NoteBad, e.Error())
	}
}

func sessionName(e browser.Entry) string {
	name := e.Name
	if e.Endpoint != nil && e.Endpoint.UserDataDir != "" {
		name += " · " + filepath.Base(e.Endpoint.UserDataDir)
	}
	return name
}

func (c *leaseConsole) sessions(ctx context.Context) []tui.ConsoleSession {
	scan, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var out []tui.ConsoleSession
	for _, e := range browser.RunningSessions(scan, browser.Options{}) {
		if e.Endpoint == nil || !guarded.LocalEndpoint(e.Endpoint.CDP) {
			continue
		}
		out = append(out, tui.ConsoleSession{Name: sessionName(e), Endpoint: e.Endpoint.CDP})
	}
	c.mu.Lock()
	for _, s := range out {
		c.profiles[s.Endpoint] = s.Name
	}
	c.mu.Unlock()
	return out
}

func (c *leaseConsole) profile(endpoint string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if p := c.profiles[endpoint]; p != "" {
		return p
	}
	return endpoint
}

func reviewScopes(p *lease.Pending) []tui.ConsoleScope {
	var out []tui.ConsoleScope
	for _, r := range p.Allow {
		out = append(out, tui.ConsoleScope{Kind: "site", Name: r.URL, Detail: r.Kind, On: true})
	}
	can := p.Can
	if can == nil {
		can = []string{lease.CanRead}
	}
	for _, k := range can {
		out = append(out, tui.ConsoleScope{Kind: "can", Name: k, Detail: lease.CapabilityText[k], On: true, Fixed: k == lease.CanRead})
	}
	return out
}

func picked(p *lease.Pending, picks []bool) ([]lease.Rule, []string, error) {
	var allow []lease.Rule
	can := []string{lease.CanRead}
	for i, r := range p.Allow {
		if i < len(picks) && picks[i] {
			allow = append(allow, r)
		}
	}
	if len(allow) == 0 {
		return nil, nil, errors.New("keep at least one site, or deny the request")
	}
	if p.Can == nil {
		return allow, nil, nil
	}
	for i, k := range p.Can {
		j := len(p.Allow) + i
		if k != lease.CanRead && j < len(picks) && picks[j] {
			can = append(can, k)
		}
	}
	return allow, can, nil
}

func (c *leaseConsole) ask(ctx context.Context, card listenerCard, apply func(string) (string, error)) (string, error) {
	var wrapped func(string, []bool) (string, error)
	if apply != nil {
		wrapped = func(v string, _ []bool) (string, error) { return apply(v) }
	}
	return c.pose(ctx, card, wrapped)
}

func (c *leaseConsole) pose(ctx context.Context, card listenerCard, apply func(string, []bool) (string, error)) (string, error) {
	deadline, ok := ctx.Deadline()
	if !ok || ctx.Err() != nil {
		return "", errStaleReview
	}
	var token [18]byte
	if _, e := rand.Read(token[:]); e != nil {
		return "", e
	}
	ui := tui.ConsoleCard{Ticket: base64.RawURLEncoding.EncodeToString(token[:]), Kind: card.Kind, Until: deadline, Pin: card.Pin, Requester: card.Requester}
	phase := map[string]string{"connect": tui.PhaseLink, "trust": tui.PhaseTrust, "browser": tui.PhaseBrowser, "lease": tui.PhaseReview}[card.Kind]
	switch card.Kind {
	case "browser":
		ui.Sessions = c.sessions(ctx)
	case "lease":
		p := card.Offer
		ui.Holder = "jkt:" + p.JKT
		ui.Browser = c.profile(p.Browser)
		ui.TTL = time.Duration(p.TTL) * time.Second
		ui.Scopes = reviewScopes(p)
	}
	q := &consoleQuestion{card: card, ui: ui, ctx: ctx, answer: make(chan string, 1), apply: apply}
	c.mu.Lock()
	if c.q != nil && c.q.live() {
		c.mu.Unlock()
		return "", errors.New("another local review is pending")
	}
	c.q = q
	prev := c.base.Phase
	c.base.Phase = phase
	c.mu.Unlock()
	defer c.set(func(s *tui.ConsoleState) {
		if s.Phase == phase {
			s.Phase = prev
		}
	})
	var answer string
	select {
	case answer = <-q.answer:
	case <-ctx.Done():
		c.mu.Lock()
		taken := c.q != q
		if !taken {
			c.q = nil
		}
		c.mu.Unlock()
		if !taken {
			return "", errStaleReview
		}
		answer = <-q.answer
	}
	if answer == "deny" {
		return "", errNotApproved
	}
	return answer, nil
}

func (c *leaseConsole) answer(a tui.ConsoleAction) (string, bool) {
	c.mu.Lock()
	q := c.q
	if !q.live() || q.ui.Ticket != a.Ticket {
		c.mu.Unlock()
		return "That question expired or was withdrawn.", true
	}
	v := a.Value
	valid := v == "deny"
	switch q.card.Kind {
	case "connect":
		valid = valid || v == "connect"
	case "trust":
		valid = valid || v == "once" || v == "remember"
	case "browser":
		valid = valid || guarded.LocalEndpoint(v)
		if !valid {
			c.mu.Unlock()
			return "Use a local HTTP address and port, e.g. http://127.0.0.1:9222", true
		}
	case "lease":
		valid = valid || v == "approve"
	}
	if !valid {
		c.mu.Unlock()
		return "", false
	}
	if q.card.Kind == "lease" && v == "approve" {
		if _, _, e := picked(q.card.Offer, a.Picks); e != nil {
			c.mu.Unlock()
			return e.Error(), true
		}
	}
	c.q = nil
	c.mu.Unlock()
	if q.apply != nil && v != "deny" {
		if _, e := q.apply(v, a.Picks); e != nil {
			q.answer <- "deny"
			return "Not approved: " + e.Error(), true
		}
	}
	switch {
	case q.card.Kind == "trust" && v == "once":
		c.set(func(s *tui.ConsoleState) { s.Trust = "trusted once" })
	case q.card.Kind == "trust" && v == "remember":
		c.set(func(s *tui.ConsoleState) { s.Trust = "remembered" })
	}
	q.answer <- v
	return "", false
}

func (c *leaseConsole) current() (*lease.Broker, lease.Active, bool) {
	c.mu.Lock()
	b, id := c.broker, c.lease
	c.mu.Unlock()
	if b == nil || id == "" {
		return nil, lease.Active{}, false
	}
	for _, a := range b.List().Active {
		if a.Lease == id {
			return b, a, true
		}
	}
	return nil, lease.Active{}, false
}

func (c *leaseConsole) act(a tui.ConsoleAction) (string, bool) {
	switch a.Kind {
	case "answer":
		return c.answer(a)
	case "quit":
		c.mu.Lock()
		quit := c.quit
		c.quitting = true
		c.mu.Unlock()
		if quit != nil {
			quit()
		}
		return "Disconnecting…", false
	}
	b, l, ok := c.current()
	if !ok {
		return "No active lease.", true
	}
	switch a.Kind {
	case "extend", "revoke", "ask", "site":
		return c.leaseAct(b, l, a)
	}
	if a.Index < len(l.Allow) {
		return c.siteAct(b, l, a)
	}
	return c.canAct(b, l, a)
}

func refusedBy(e error) (string, bool) { return "Refused: " + e.Error(), true }

func (c *leaseConsole) leaseAct(b *lease.Broker, l lease.Active, a tui.ConsoleAction) (string, bool) {
	switch a.Kind {
	case "extend":
		exp, e := b.Extend(l.Lease, time.Duration(a.Seconds)*time.Second)
		if e != nil {
			return "Already at the one-day limit.", true
		}
		msg := "Extended to " + time.Unix(exp, 0).Format("15:04:05")
		c.note(tui.NoteGood, msg)
		return msg, false
	case "revoke":
		if e := b.Revoke(l.Lease); e != nil {
			return refusedBy(e)
		}
		return "Access ended.", false
	case "ask":
		if e := b.AnswerAsk(l.Lease, a.ID, a.Approve); e != nil {
			return refusedBy(e)
		}
		if a.Approve {
			c.note(tui.NoteGood, "Granted the requested scope.")
			return "Granted.", false
		}
		return "Declined.", false
	}
	r, e := ownerRule(a.Value)
	if e != nil {
		return "Use an https origin, an exact https URL, or a prefix ending in /**.", true
	}
	if slices.Contains(l.Allow, r) {
		return "Already allowed.", true
	}
	if e := b.SetAllow(l.Lease, append(slices.Clone(l.Allow), r)); e != nil {
		return refusedBy(e)
	}
	c.note(tui.NoteGood, "Added "+r.URL)
	return "", false
}

func (c *leaseConsole) siteAct(b *lease.Broker, l lease.Active, a tui.ConsoleAction) (string, bool) {
	r := l.Allow[a.Index]
	switch a.Kind {
	case "remove":
		if len(l.Allow) == 1 {
			return "The last site can't be removed; revoke the lease instead.", true
		}
		if e := b.SetAllow(l.Lease, slices.Delete(slices.Clone(l.Allow), a.Index, a.Index+1)); e != nil {
			return refusedBy(e)
		}
		c.note(tui.NoteWarn, "Removed "+r.URL)
		return "", false
	case "widen":
		if r.Kind == "origin" {
			return "Already the whole origin.", true
		}
		origin, ok := originOf(r.URL)
		if !ok {
			return "Can't widen this rule.", true
		}
		var next []lease.Rule
		for i, x := range l.Allow {
			if i == a.Index {
				x = lease.Rule{Kind: "origin", URL: origin}
			}
			if !slices.Contains(next, x) {
				next = append(next, x)
			}
		}
		if e := b.SetAllow(l.Lease, next); e != nil {
			return refusedBy(e)
		}
		c.note(tui.NoteGood, "Widened to "+origin)
		return "", false
	}
	return "Sites: x removes, w widens to the whole origin.", true
}

func (c *leaseConsole) canAct(b *lease.Broker, l lease.Active, a tui.ConsoleAction) (string, bool) {
	k := a.Index - len(l.Allow)
	if k < 0 || k >= len(lease.Capabilities) || a.Kind != "toggle" {
		return "", false
	}
	can := slices.Clone(l.Can)
	if can == nil {
		can = []string{lease.CanRead}
	}
	name := lease.Capabilities[k]
	if name == lease.CanRead {
		return "read is the base scope; revoke the lease to end it.", true
	}
	verb := "Granted "
	if slices.Contains(can, name) {
		can = slices.DeleteFunc(can, func(s string) bool { return s == name })
		verb = "Took away "
	} else {
		can = lease.CanonicalCan(append(can, name))
	}
	if e := b.SetCan(l.Lease, can); e != nil {
		return refusedBy(e)
	}
	c.note(tui.NoteGood, verb+name)
	return "", false
}

func originOf(raw string) (string, bool) {
	rest, ok := strings.CutPrefix(raw, "https://")
	if !ok {
		return "", false
	}
	host, _, _ := strings.Cut(rest, "/")
	host, _, _ = strings.Cut(host, "?")
	host, _, _ = strings.Cut(host, "#")
	return "https://" + host, host != ""
}

func records(rs []lease.Record) []tui.ConsoleRecord {
	out := make([]tui.ConsoleRecord, 0, len(rs))
	for _, r := range rs {
		out = append(out, tui.ConsoleRecord{At: r.At, Op: r.Op, Detail: r.Detail, Outcome: r.Outcome, Size: r.Size})
	}
	return out
}

func (c *leaseConsole) state() tui.ConsoleState {
	c.mu.Lock()
	s := c.base
	b, id := c.broker, c.lease
	if q := c.q; q.live() {
		ui := q.ui
		s.Card = &ui
	}
	s.History = slices.Clone(c.history)
	s.Notes = slices.Clone(c.notes)
	s.Done = c.done
	c.mu.Unlock()
	if b == nil {
		return s
	}
	s.History = append(s.History, records(b.History())...)
	if id == "" {
		return s
	}
	for _, a := range b.List().Active {
		if a.Lease != id {
			continue
		}
		can := a.Can
		if can == nil {
			can = []string{lease.CanRead}
		}
		l := &tui.ConsoleLease{ID: a.Lease, Holder: "jkt:" + a.JKT, Granted: time.Unix(a.Granted, 0), Exp: time.Unix(a.Exp, 0), Mutable: a.Live}
		for _, r := range a.Allow {
			l.Scopes = append(l.Scopes, tui.ConsoleScope{Kind: "site", Name: r.URL, Detail: r.Kind, On: true})
		}
		for _, k := range lease.Capabilities {
			l.Scopes = append(l.Scopes, tui.ConsoleScope{Kind: "can", Name: k, Detail: lease.CapabilityText[k], On: slices.Contains(can, k), Fixed: k == lease.CanRead})
		}
		for _, k := range a.Asks {
			var parts []string
			parts = append(parts, k.Can...)
			for _, r := range k.Allow {
				parts = append(parts, r.URL)
			}
			l.Asks = append(l.Asks, tui.ConsoleAsk{ID: k.ID, Text: strings.Join(parts, ", ")})
		}
		s.Lease = l
		s.Phase = tui.PhaseActive
	}
	return s
}

func (c *leaseConsole) grant(ctx context.Context, ended <-chan struct{}, b *lease.Broker, p lease.Pending) error {
	c.mu.Lock()
	c.broker, c.lease = b, ""
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		if c.broker == b {
			c.history = append(c.history, records(b.History())...)
			if len(c.history) > 512 {
				c.history = slices.Clone(c.history[len(c.history)-512:])
			}
			c.broker, c.lease = nil, ""
		}
		c.mu.Unlock()
	}()
	review, cancel := context.WithDeadline(ctx, time.Unix(p.ReviewBy, 0))
	defer cancel()
	_, e := c.pose(review, listenerCard{Kind: "lease", Offer: &p, Requester: p.JKT}, func(_ string, picks []bool) (string, error) {
		allow, can, e := picked(&p, picks)
		if e != nil {
			return "", e
		}
		id, e := b.ApproveScope(p.Request, allow, can)
		if e == nil {
			c.mu.Lock()
			c.lease = id
			c.mu.Unlock()
		}
		return id, e
	})
	if e != nil {
		_ = b.Deny(p.Request)
		c.note(tui.NoteWarn, "Request denied. The agent got no access.")
		if errors.Is(e, errStaleReview) {
			return errNotApproved
		}
		return e
	}
	holder := ctl.NewHolder("lease-worker", version)
	holder.Update(func(st *ctl.Status) { st.Offers = []string{lease.Cap}; st.Origin = c.base.Origin })
	leaseControl(holder, b, false)
	if srv, e := ctl.Serve(holder); e == nil {
		defer srv.Close()
	}
	c.note(tui.NoteGood, "Approved for "+humanTTL(p.TTL)+".")
	<-ended
	c.note(tui.NoteWarn, "Access ended. The agent can't use the browser any more.")
	return nil
}

func runConsole(ctx context.Context, l *workerListener) error {
	c := l.console
	run, cancel := context.WithCancel(ctx)
	defer cancel()
	c.mu.Lock()
	c.quit = cancel
	c.mu.Unlock()
	result := make(chan error, 1)
	go func() {
		e := l.run(run)
		c.finish(e)
		result <- e
	}()
	cfg := tui.LeaseConsole{State: c.state, Act: c.act, Color: os.Getenv("NO_COLOR") == ""}
	uiErr := tui.RunLeaseConsole(context.Background(), cfg, os.Stdin, l.screen)
	cancel()
	e := <-result
	c.mu.Lock()
	if c.quitting {
		e = nil
	}
	c.mu.Unlock()
	s := c.state()
	reason := ""
	switch {
	case errors.Is(e, errNotApproved):
		reason = "you declined"
	case e != nil:
		reason = e.Error()
	}
	fmt.Fprintln(l.screen, tui.LeaseFarewell(len(s.History), reason, cfg.Color))
	if e == nil {
		e = uiErr
	}
	if e != nil {
		return quietError{e}
	}
	return nil
}
