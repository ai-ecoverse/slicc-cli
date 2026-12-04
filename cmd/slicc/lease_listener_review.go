//go:build !wasip1

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	guarded "github.com/ai-ecoverse/slicc-cli/internal/caps/cdp"
	"github.com/ai-ecoverse/slicc-cli/internal/ctl"
	"github.com/ai-ecoverse/slicc-cli/internal/lease"
	"golang.org/x/term"
)

type localReview struct {
	path string
	pid  int
	card listenerCard
}

func (c listenerCard) valid() bool {
	u, e := url.Parse(c.Origin)
	if e != nil || c.Origin != u.Scheme+"://"+u.Host || !safeThread.MatchString(c.Thread) || !safeLabel.MatchString(c.Label) || !brokerID.MatchString(c.Ticket) || c.Until <= time.Now().UnixMilli() {
		return false
	}
	if _, e = workerEndpoint(c.Origin + "/check"); e != nil {
		return false
	}
	switch c.Kind {
	case "connect":
		v, e := normalizePin(c.Pin)
		return e == nil && v == c.Pin
	case "trust", "browser":
		return lease.ValidJKT(c.Requester)
	case "lease":
		p := c.Offer
		return lease.ValidJKT(c.Requester) && p != nil && brokerID.MatchString(p.Request) && lease.ValidJKT(p.JKT) && guarded.LocalEndpoint(p.Browser) && p.TTL > 0 && p.TTL <= lease.MaxTTL && len(p.Allow) == 1 && p.Allow[0].Valid(nil) && c.Until == time.Unix(p.ReviewBy, 0).UnixMilli()
	}
	return false
}
func reviewsFor(ticket string) ([]localReview, error) {
	ctx := context.Background()
	entries, e := ctl.ListLocal(ctx)
	if e != nil {
		return nil, e
	}
	var found []localReview
	for _, ent := range entries {
		if ent.Status == nil || ent.Status.Mode != headlessMode || !slices.Contains(ent.Status.Ops, ctl.OpReviewShow) {
			continue
		}
		r, e := ctl.CallPID(ctx, ent.Path, ent.PID, ctl.Request{Op: ctl.OpReviewShow, Request: ticket})
		if e != nil || !r.OK || len(r.Review) == 0 {
			continue
		}
		var c listenerCard
		if json.Unmarshal(r.Review, &c) != nil || !c.valid() || ticket != "" && c.Ticket != ticket {
			return nil, errStaleReview
		}
		found = append(found, localReview{ent.Path, ent.PID, c})
	}
	return found, nil
}
func reviewListener(args []string, out io.Writer) error {
	if len(args) > 1 || len(args) == 1 && !brokerID.MatchString(args[0]) {
		return errors.New("use slicc lease review --pending [<ticket>]")
	}
	file, ok := out.(*os.File)
	if !ok || !term.IsTerminal(int(os.Stdin.Fd())) || !term.IsTerminal(int(file.Fd())) {
		return errors.New("review requires a local operator terminal on both input and output; nothing issued")
	}
	input, inputErr := os.Stdin.Stat()
	display, displayErr := file.Stat()
	if inputErr != nil || displayErr != nil || !os.SameFile(input, display) {
		return errors.New("review input and output must be the same local terminal; nothing issued")
	}
	ticket := ""
	if len(args) == 1 {
		ticket = args[0]
	}
	found, e := reviewsFor(ticket)
	if e != nil {
		return e
	}
	switch len(found) {
	case 0:
		return errors.New("no matching live local review; nothing issued")
	case 1:
		return found[0].review(out)
	default:
		fmt.Fprintln(out, "Multiple reviews pending; choose one:")
		for _, f := range found {
			fmt.Fprintf(out, "%s / %s (%s): %s %s\n", f.card.Origin, f.card.Thread, f.card.Kind, noticeCommand, f.card.Ticket)
		}
		return nil
	}
}
func (r localReview) review(out io.Writer) error {
	c := r.card
	ctx, cancel := context.WithDeadline(context.Background(), time.UnixMilli(c.Until))
	defer cancel()
	fmt.Fprintf(out, "Operator review — %s\nWorker: %s\nThread: %s (%s)\n", c.Kind, c.Origin, c.Thread, c.Label)
	if c.Requester != "" {
		fmt.Fprintf(out, "Thread fingerprint (JKT): %s\n", c.Requester)
	}
	choice := c.prompt(ctx, out)
	if ctx.Err() != nil {
		return errStaleReview
	}
	res, e := ctl.CallPID(ctx, r.path, r.pid, ctl.Request{Op: ctl.OpReviewAnswer, Request: c.Ticket, Decision: choice})
	if e = ownerResult(res, e); e != nil {
		return e
	}
	if choice == "deny" {
		fmt.Fprintln(out, "Declined. No access granted.")
		return nil
	}
	if c.Kind == "lease" {
		if !brokerID.MatchString(res.Lease) {
			return errors.New("check slicc lease status for the grant")
		}
		fmt.Fprintf(out, "Approved. This terminal may close. Revoke: slicc lease revoke %s\n", res.Lease)
	} else {
		fmt.Fprintln(out, "Decision sent. No browser access granted.")
	}
	return nil
}
func (c listenerCard) prompt(ctx context.Context, out io.Writer) string {
	switch c.Kind {
	case "connect":
		fmt.Fprintf(out, "Enter this broker fingerprint in the authenticated staff inbox for this thread:\n%s\n", c.Pin)
		if workerConfirm(ctx, out, "CONNECT") {
			return "connect"
		}
	case "trust":
		v := workerWord(ctx, out, "Compare the thread fingerprint with the staff inbox. Type ONCE or REMEMBER to trust this requester (Enter rejects): ")
		if v == "ONCE" || v == "REMEMBER" {
			return strings.ToLower(v)
		}
	case "browser":
		endpoint, _, err := wizardBrowser(ctx, out)
		if err == nil && guarded.LocalEndpoint(endpoint) {
			return endpoint
		}
	case "lease":
		p := c.Offer
		fmt.Fprintf(out, "Holder: jkt:%s\nBrowser: %s\nScope (%s): %s\nDuration: %s from approval\nAllows navigation and visible page text. No clicks, forms or unrelated tabs.\n", p.JKT, strconv.QuoteToASCII(p.Browser), p.Allow[0].Kind, strconv.QuoteToASCII(p.Allow[0].URL), time.Duration(p.TTL)*time.Second)
		if workerConfirm(ctx, out, "APPROVE "+p.Request[:6]) {
			return "approve"
		}
	}
	return "deny"
}
