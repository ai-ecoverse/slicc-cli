//go:build !wasip1

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	guarded "github.com/ai-ecoverse/slicc-cli/internal/caps/cdp"
	"github.com/ai-ecoverse/slicc-cli/internal/ctl"
	"github.com/ai-ecoverse/slicc-cli/internal/lease"
	"github.com/ai-ecoverse/slicc-cli/internal/signal/tray"
	"github.com/ai-ecoverse/slicc-cli/internal/tui"
	"golang.org/x/term"
)

func wizardTerminal(out io.Writer) bool {
	f, ok := out.(*os.File)
	return ok && term.IsTerminal(int(f.Fd())) && os.Getenv("TERM") != "dumb"
}

func leasePairReply(fp, join string) string { return "slicc-pair-v1:" + fp + ":" + join }

func parsePairReply(s, hub string) (string, string, error) {
	v, ok := strings.CutPrefix(strings.TrimSpace(s), "slicc-pair-v1:")
	fp, join, found := strings.Cut(v, ":")
	if !ok || !found || len(fp) != 64 || len(join) > 4096 || strings.ContainsAny(join, " \t\r\n\x00\x1b") {
		return "", "", errors.New("paste the whole pairing reply from the requester, not just the join URL or fingerprint")
	}
	pin, err := normalizePin(fp)
	if err != nil || !tray.IsJoinURL(join) {
		return "", "", errors.New("invalid pairing reply; ask the requester to copy it again")
	}
	if !sameLeaseHub(join, hub) || tray.HubOrigin(join) != leaseCertKey(hub) {
		return "", "", fmt.Errorf("this reply is not for %s; no connection made", hub)
	}
	return pin, join, nil
}

func suppliedReply(fd int) (string, error) {
	if fd == -1 {
		return "", nil
	}
	if fd < 3 || fd > 1023 {
		return "", errors.New("--pair-fd must be an inherited pipe descriptor from 3 to 1023")
	}
	if err := preparePairPipe(fd); err != nil {
		return "", err
	}
	f := os.NewFile(uintptr(fd), "pairing response")
	if f == nil {
		return "", errors.New("pairing pipe is missing")
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || info.Mode()&os.ModeNamedPipe == 0 {
		return "", errors.New("--pair-fd expects a pipe, not a file or terminal")
	}
	if err = f.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
		return "", errors.New("pairing pipe does not support a bounded read")
	}
	b, err := io.ReadAll(io.LimitReader(f, 8193))
	if err != nil || len(b) == 0 || len(b) > 8192 {
		return "", errors.New("no complete pairing reply on pipe")
	}
	return strings.TrimSpace(string(b)), nil
}

func leasePanel(out io.Writer, cfg tui.LeasePanel) (string, string, error) {
	cfg.Color = os.Getenv("NO_COLOR") == ""
	return tui.RunLeasePanel(cfg, os.Stdin, out)
}
func button(id, key, label string) tui.LeaseButton {
	return tui.LeaseButton{ID: id, Key: key, Label: label}
}
func humanTTL(n int) string {
	if n == 60 {
		return "1 minute"
	}
	if n%60 == 0 {
		return fmt.Sprintf("%d minutes", n/60)
	}
	return (time.Duration(n) * time.Second).String()
}

func (f ownerFlags) wizardCold(rules []lease.Rule, out io.Writer) error {
	if !ctl.PeerPIDs {
		return errors.New("first pairing requires local peer verification; no access granted")
	}
	hub, err := reviewHubOrigin(configuredLeaseHub())
	if err != nil {
		return fmt.Errorf("SLICC_LEASE_HUB: %w", err)
	}
	insert, err := suppliedReply(f.replyFD)
	if err != nil {
		return err
	}
	endpoint, profile, err := wizardBrowser(out)
	if err != nil {
		return err
	}
	label := leasePairLabel(f.to)
	pin, join, err := wizardPair(out, profile, hub, insert, label)
	if err != nil {
		return err
	}
	cp := &coldPair{out: io.Discard}
	defer cp.abandon()
	fmt.Fprintln(out, "Pairing verified · waiting for the matching request…")
	var child *leaseChild
	var match selection
	func() {
		stop := cp.watchSignals()
		defer stop()
		child, err = cp.start(endpoint, label, pin, []byte(join))
		if err == nil {
			match, err = child.discover(f, rules)
		}
	}()
	if err != nil {
		return err
	}
	return f.wizardDecisionLoop(rules, cp, child, match, profile, out)
}

func (f ownerFlags) wizardDecisionLoop(rules []lease.Rule, cp *coldPair, child *leaseChild, match selection, profile string, out io.Writer) error {
	for {
		a, err := wizardConsent(match, profile, out)
		if err != nil {
			return err
		}
		switch a {
		case "allow":
			func() { stop := cp.watchSignals(); defer stop(); err = cp.approve(match) }()
			if err != nil {
				return err
			}
			if cp.approveUnknown {
				return errors.New("approval result unknown; check slicc lease status before trying again")
			}
			err = wizardLive(match, cp.issued, profile, out)
			if s, e := wizardSnapshot(match); e == nil && len(s.Active)+len(s.Pending) == 0 {
				child.stop()
			}
			return err
		case "deny":
			err = cp.afterDecision("DENY", cp.childCall(match, ctl.Request{Op: ctl.OpLeaseDeny, Request: match.p.Request}))
			if err == nil {
				fmt.Fprintln(out, "Request denied. No browser access granted.")
			}
			return err
		case "expired", "ended":
			a, _, err = leasePanel(out, tui.LeasePanel{Step: 3, Title: "This request is no longer pending", Body: "No access granted. Ask the requester to send a fresh request for this same page, then check again. Your browser choice is kept.", Buttons: []tui.LeaseButton{button("retry", "r", "Check for fresh request"), button("close", "q", "Close")}})
			if err != nil {
				return err
			}
			if a != "retry" {
				return nil
			}
			func() { stop := cp.watchSignals(); defer stop(); match, err = child.discover(f, rules) }()
			if err != nil {
				return err
			}
		case "unknown":
			return errors.New("broker status unavailable; no approval sent")
		default:
			fmt.Fprintln(out, "Review cancelled. No browser access granted.")
			return nil
		}
	}
}

func wizardBrowser(out io.Writer) (string, string, error) {
	entry, err := selectLeaseBrowser(out)
	if err != nil {
		return "", "", err
	}
	var endpoint, profile string
	if ep := entry.Endpoint; ep != nil {
		endpoint = ep.CDP
		profile = entry.Name
		if ep.UserDataDir != "" {
			profile += " · " + filepath.Base(ep.UserDataDir)
		}
	} else {
		a, v, e := leasePanel(out, tui.LeasePanel{Step: 1, Title: "Choose a browser session", Body: "Use the running, signed-in browser’s loopback address. No access is granted here.", Field: "Local browser address", Buttons: []tui.LeaseButton{button("verify", "ctrl+j", "Use this browser")}, Validate: func(s string) error {
			if !guarded.LocalEndpoint(s) {
				return errors.New("use a local HTTP address and port, e.g. http://127.0.0.1:9222")
			}
			return nil
		}})
		if e != nil {
			return "", "", e
		}
		if a != "verify" {
			return "", "", errors.New("cancelled; nothing issued")
		}
		endpoint = v
		profile = v
	}
	if !guarded.LocalEndpoint(endpoint) {
		return "", "", errors.New("invalid local session")
	}
	return endpoint, profile, nil
}

func wizardPair(out io.Writer, profile, hub, insert, label string) (string, string, error) {
	pin, err := leaseDevice(hub)
	if err != nil {
		return "", "", err
	}
	body := "Browser: " + profile + "\n\n1  Send this broker code to the requester.\n2  Insert their private reply below, then verify."
	if insert != "" {
		body = "Browser: " + profile + "\nA pairing reply is ready. Insert it below, then verify.\nBroker code for remote pairing:"
	}
	if os.Getenv("SLICC_LEASE_HUB") != "" {
		body += "\nHub override: " + hub
	}
	buttons := []tui.LeaseButton{}
	if insert != "" {
		buttons = append(buttons, button("insert", "ctrl+g", "Insert reply from requester"))
	}
	buttons = append(buttons, button("copy", "ctrl+y", "Copy broker code"), button("paste", "ctrl+v", "Insert clipboard into field"), button("verify", "ctrl+j", "Verify reply and connect"))
	a, value, err := leasePanel(out, tui.LeasePanel{Step: 2, Title: "Pair with the requester", Body: body, Code: pin, Insert: insert, Field: "Requester’s pairing reply (hidden)", Secret: true, Buttons: buttons, Validate: func(s string) error { _, _, e := parsePairReply(s, hub); return e }})
	if err != nil {
		return "", "", err
	}
	if a != "verify" {
		return "", "", errors.New("pairing cancelled; nothing issued")
	}
	peer, join, err := parsePairReply(value, hub)
	if err != nil {
		return "", "", err
	}
	if err = pairPin(label, peer); err != nil {
		return "", "", err
	}
	return pin, join, nil
}

func wizardSnapshot(c selection) (lease.Snapshot, error) {
	var s lease.Snapshot
	r, e := ctl.CallPID(context.Background(), c.path, c.pid, ctl.Request{Op: ctl.OpLeaseList})
	if e = ownerResult(r, e); e != nil {
		return s, e
	}
	if e = json.Unmarshal(r.Pending, &s.Pending); e != nil {
		return s, e
	}
	e = json.Unmarshal(r.Active, &s.Active)
	return s, e
}
func wizardConsent(c selection, profile string, out io.Writer) (string, error) {
	var lines []string
	lines = append(lines, "Browser     "+profile)
	for _, r := range c.p.Allow {
		lines = append(lines, fmt.Sprintf("%-11s %s", r.Kind, r.URL))
	}
	lines = append(lines, "Access      Navigate and read visible page text, including names if present.", "Duration    "+humanTTL(c.p.TTL)+" from approval. No clicks, typing or unrelated tabs.")
	panel := tui.LeasePanel{Step: 3, Title: "Allow this requester to read the page?", Body: strings.Join(lines, "\n"), Buttons: []tui.LeaseButton{button("allow", "a", "Allow for "+humanTTL(c.p.TTL)), button("deny", "d", "Deny request")}, Poll: func() (bool, error) {
		s, e := wizardSnapshot(c)
		return !slices.ContainsFunc(s.Pending, func(p lease.Pending) bool { return p.Request == c.p.Request }), e
	}}
	if c.p.ReviewBy > 0 {
		panel.Deadline = time.Unix(c.p.ReviewBy, 0)
	}
	a, _, err := leasePanel(out, panel)
	return a, err
}
func wizardLive(c selection, id, profile string, out io.Writer) error {
	if !brokerID.MatchString(id) {
		fmt.Fprintln(out, "Lease approved. Use slicc lease status to see the live lease and its revoke ID.")
		return nil
	}
	lookup := func() (lease.Active, bool, error) {
		s, e := wizardSnapshot(c)
		for _, a := range s.Active {
			if a.Lease == id && a.JKT == c.p.JKT {
				return a, true, e
			}
		}
		return lease.Active{}, false, e
	}
	active, ok, e := lookup()
	if e != nil {
		return errors.New("lease approved, but live status is unavailable; check slicc lease status")
	}
	if !ok {
		fmt.Fprintln(out, "Lease ended. No further reads on this lease.")
		return nil
	}
	a, _, err := leasePanel(out, tui.LeasePanel{Step: 4, Title: "✓ Lease active", Body: "Browser: " + profile + "\nThe requester can now read the approved page.", Deadline: time.Unix(active.Exp, 0), Poll: func() (bool, error) { _, ok, e := lookup(); return !ok, e }, Buttons: []tui.LeaseButton{button("revoke", "r", "Revoke access now"), button("leave", "q", "Leave running and return to shell")}})
	if err != nil {
		return err
	}
	switch a {
	case "revoke":
		if e = c.call(ctl.Request{Op: ctl.OpLeaseRevoke, Lease: id}); e != nil {
			return e
		}
		fmt.Fprintln(out, "✓ Lease revoked. No further reads.")
	case "expired":
		fmt.Fprintln(out, "Lease expired. No further reads.")
	case "ended":
		fmt.Fprintln(out, "Lease ended. No further reads.")
	default:
		fmt.Fprintf(out, "To revoke this lease: slicc lease revoke %s\n", id)
	}
	return nil
}
func idleLeaseRoute(r leaseRoute) bool {
	return r.status.State == ctl.StateDialing && len(r.Pending) == 0 && len(r.Active) == 0
}

func (f ownerFlags) replaceIdleRoute(r leaseRoute, rules []lease.Rule, out io.Writer) error {
	a, _, err := leasePanel(out, tui.LeasePanel{Step: 1, Title: "Previous pairing is disconnected", Body: fmt.Sprintf("The broker (PID %d) is trying to reconnect. It has no active or pending leases. Stop that pairing to choose a browser for this request.", r.status.PID), Buttons: []tui.LeaseButton{button("replace", "s", "Stop previous pairing and continue"), button("keep", "q", "Leave it running")}})
	if err != nil {
		return err
	}
	if a != "replace" {
		return nil
	}
	st, err := ctl.QueryPID(context.Background(), r.path, r.status.PID)
	if err != nil {
		return err
	}
	if st.State != ctl.StateDialing || !slices.Equal(st.Offers, []string{lease.Cap}) {
		return errors.New("previous pairing changed; not stopped")
	}
	s, err := wizardSnapshot(selection{path: r.path, pid: r.status.PID})
	if err != nil {
		return err
	}
	if len(s.Pending)+len(s.Active) != 0 {
		return errors.New("the previous pairing is now in use; not stopped")
	}
	reply, err := ctl.CallPID(context.Background(), r.path, r.status.PID, ctl.Request{Op: ctl.OpStop})
	if err = ownerResult(reply, err); err != nil {
		return err
	}
	return f.wizardCold(rules, out)
}

func (f ownerFlags) wizardWarm(choices []selection, routes []leaseRoute, out io.Writer) error {
	if len(choices) != 1 {
		return errors.New("multiple matching requests; use --plain to select a specific link")
	}
	c := choices[0]
	for _, r := range routes {
		if r.path == c.path {
			c.pid = r.status.PID
		}
	}
	a, e := wizardConsent(c, c.p.Browser, out)
	if e != nil {
		return e
	}
	if a == "deny" {
		return c.call(ctl.Request{Op: ctl.OpLeaseDeny, Request: c.p.Request})
	}
	if a != "allow" {
		fmt.Fprintln(out, "Review closed. No browser access granted.")
		return nil
	}
	r, e := ctl.CallPID(context.Background(), c.path, c.pid, ctl.Request{Op: ctl.OpLeaseApprove, Request: c.p.Request})
	if e != nil {
		return errors.New("approval result unknown; check slicc lease status")
	}
	if e = ownerResult(r, nil); e != nil {
		return e
	}
	return wizardLive(c, r.Lease, c.p.Browser, out)
}
