//go:build !wasip1

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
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

func wizardReceipt(out io.Writer, state, detail, command string) {
	fmt.Fprintln(out, tui.LeaseReceipt(state, detail, command, wizardTerminal(out) && os.Getenv("NO_COLOR") == "", true))
}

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

type pairSource struct {
	buffer string
	live   net.Conn
}

func suppliedReply(fd int) (pairSource, error) {
	var src pairSource
	if fd == -1 {
		return src, nil
	}
	if fd < 3 || fd > 1023 {
		return src, errors.New("--pair-fd requires an inherited pairing descriptor")
	}
	if err := preparePairPipe(fd); err != nil {
		return src, err
	}
	f := os.NewFile(uintptr(fd), "pairing response")
	if f == nil {
		return src, errors.New("pairing descriptor is missing")
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return src, err
	}
	if info.Mode()&os.ModeSocket != 0 {
		conn, e := net.FileConn(f)
		if e != nil {
			return src, e
		}
		if _, ok := conn.(*net.UnixConn); !ok || conn.LocalAddr().Network() != "unix" {
			_ = conn.Close()
			return src, errors.New("pairing needs a local Unix stream")
		}
		src.live = conn
		return src, nil
	}
	if info.Mode()&os.ModeNamedPipe == 0 {
		return src, errors.New("pairing descriptor must be a pipe or local Unix stream")
	}
	if err = f.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
		return src, err
	}
	b, err := bufio.NewReaderSize(f, 8193).ReadSlice('\n')
	if (err != nil && !errors.Is(err, io.EOF)) || len(b) == 0 || len(b) > 8192 {
		return src, errors.New("no complete pairing reply on pipe")
	}
	src.buffer = strings.TrimSpace(string(b))
	return src, nil
}

func (src pairSource) exchange(pin string) (string, error) {
	if err := src.live.SetDeadline(time.Now().Add(45 * time.Second)); err != nil {
		return "", err
	}
	if _, err := fmt.Fprintln(src.live, pin); err != nil {
		return "", errors.New("local requester disconnected before pairing")
	}
	b, err := bufio.NewReaderSize(src.live, 8193).ReadSlice('\n')
	if err != nil || len(b) > 8192 {
		return "", errors.New("no complete pairing reply returned by the local requester")
	}
	return strings.TrimSpace(string(b)), nil
}

func leasePanel(out io.Writer, cfg tui.LeasePanel) (string, string, error) {
	cfg.Color = os.Getenv("NO_COLOR") == ""
	return tui.RunLeasePanel(context.Background(), cfg, os.Stdin, out)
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
	src, err := suppliedReply(f.replyFD)
	if src.live != nil {
		defer func() { _ = src.live.Close() }()
	}
	if err != nil {
		return err
	}
	endpoint, profile, err := wizardBrowser(context.Background(), out)
	if err != nil {
		return err
	}
	label := leasePairLabel(f.to)
	pin, join, err := wizardPair(out, profile, hub, src, label)
	if err != nil {
		return err
	}
	cp := &coldPair{out: io.Discard, forms: f.form != ""}
	defer cp.abandon()
	fmt.Fprintln(out, "Pairing verified · waiting for the matching request…")
	var child *leaseChild
	func() {
		stop := cp.watchSignals()
		defer stop()
		child, err = cp.start(endpoint, label, pin, []byte(join))
	}()
	if err != nil {
		return err
	}
	match, err := f.waitForRequest(child, rules, out)
	if err != nil {
		return err
	}
	return f.wizardDecisionLoop(rules, cp, child, match, profile, out)
}

func (f ownerFlags) waitForRequest(child *leaseChild, rules []lease.Rule, out io.Writer) (selection, error) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	type reply struct {
		s   selection
		err error
	}
	matched := make(chan reply, 1)
	observe := func() (string, bool, error) {
		list, detail, e := child.matching(ctx, f, rules)
		if len(list) > 1 {
			e = errors.New("more than one matching request; ambiguous")
		}
		if e != nil {
			matched <- reply{err: e}
			return "", false, e
		}
		if len(list) == 1 {
			matched <- reply{s: list[0]}
			return "", true, nil
		}
		return detail, false, nil
	}
	for {
		a, _, err := leasePanel(out, tui.LeasePanel{Step: 2, Title: "Waiting for the requester", Body: "Pairing reply verified. No browser access has been granted.", Deadline: time.Now().Add(leaseDiscovery), DeadlineLabel: "Connection wait remaining", Observe: observe, Buttons: []tui.LeaseButton{button("cancel", "q", "Cancel request")}})
		if err != nil {
			return selection{}, err
		}
		switch a {
		case "ended", "unknown":
			r := <-matched
			return r.s, r.err
		case "expired":
			a, _, err = leasePanel(out, tui.LeasePanel{Step: 2, Title: "The requester hasn’t sent a matching request yet", Body: "Check that the requester is still running. You can keep this pairing open without repeating setup. No access granted.", Buttons: []tui.LeaseButton{button("wait", "w", "Keep waiting"), button("cancel", "q", "Cancel")}})
			if err != nil {
				return selection{}, err
			}
			if a == "wait" {
				continue
			}
		}
		return selection{}, errors.New("cancelled; no access granted")
	}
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
			return wizardLive(match, cp.issued, profile, out)
		case "deny":
			err = cp.afterDecision("DENY", cp.childCall(match, ctl.Request{Op: ctl.OpLeaseDeny, Request: match.p.Request}))
			if err == nil {
				wizardReceipt(out, "denied", "No browser access granted.", "")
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
			match, err = f.waitForRequest(child, rules, out)
			if err != nil {
				return err
			}
		case "unknown":
			return errors.New("broker status unavailable; no approval sent")
		default:
			wizardReceipt(out, "cancelled", "No browser access granted.", "")
			return nil
		}
	}
}

func wizardBrowser(ctx context.Context, out io.Writer) (string, string, error) {
	entry, err := selectLeaseBrowser(ctx, out)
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
		a, v, e := tui.RunLeasePanel(ctx, tui.LeasePanel{Color: os.Getenv("NO_COLOR") == "", Step: 1, Title: "Choose a browser session", Body: "Use the running, signed-in browser’s loopback address. No access is granted here.", Field: "Local browser address", Buttons: []tui.LeaseButton{button("verify", "enter", "Use this browser")}, Validate: func(s string) error {
			if !guarded.LocalEndpoint(s) {
				return errors.New("use a local HTTP address and port, e.g. http://127.0.0.1:9222")
			}
			return nil
		}}, os.Stdin, out)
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

func wizardPair(out io.Writer, profile, hub string, src pairSource, label string) (string, string, error) {
	pin, err := leaseDevice(hub)
	if err != nil {
		return "", "", err
	}
	if src.live != nil {
		v, e := connectLocalRequester(out, profile, hub, src, pin)
		if e != nil {
			return "", "", e
		}
		return verifyPairReply(pin, v, hub, label)
	}
	insert := src.buffer
	body := "Send the code to the requester, then paste their reply."
	fields := []tui.LeaseField{{Label: "browser", Value: profile}}
	code := pin
	buttons := []tui.LeaseButton{button("verify", "enter", "Verify reply and connect")}
	if insert != "" {
		body = "The reply is already filled in. Verify it to continue."
		code = ""
	} else {
		buttons = append(buttons, button("copy", "", "Copy code"))
	}
	if os.Getenv("SLICC_LEASE_HUB") != "" {
		body += "\nHub override: " + hub
	}
	buttons = append(buttons, button("paste", "", "Paste reply"))
	a, value, err := leasePanel(out, tui.LeasePanel{Step: 2, Title: "Pair with the requester", Body: body, Fields: fields, Code: code, Insert: insert, Field: "Requester’s pairing reply (hidden)", Secret: true, Buttons: buttons, Validate: func(s string) error { _, _, e := parsePairReply(s, hub); return e }})
	if err != nil {
		return "", "", err
	}
	if a != "verify" {
		return "", "", errors.New("pairing cancelled; nothing issued")
	}
	return verifyPairReply(pin, value, hub, label)
}

func connectLocalRequester(out io.Writer, profile, hub string, src pairSource, pin string) (string, error) {
	body := "No copying or pasting. No browser access yet."
	fields := []tui.LeaseField{{Label: "browser", Value: profile}, {Label: "requester", Value: "Local · ready to connect"}}
	if os.Getenv("SLICC_LEASE_HUB") != "" {
		body += "\nHub override: " + hub
	}
	a, _, err := leasePanel(out, tui.LeasePanel{Step: 2, Title: "Connect to the requester", Body: body, Fields: fields, Default: "connect", Buttons: []tui.LeaseButton{button("connect", "enter", "Connect"), button("cancel", "q", "Cancel")}})
	if err != nil {
		return "", err
	}
	if a != "connect" {
		return "", errors.New("cancelled; no access granted")
	}
	fmt.Fprintln(out, "Connecting to local requester…")
	return src.exchange(pin)
}

func verifyPairReply(pin, value, hub, label string) (string, string, error) {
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
	fields := []tui.LeaseField{{Label: "browser", Value: profile}}
	for _, r := range c.p.Allow {
		fields = append(fields, tui.LeaseField{Label: r.Kind, Value: r.URL})
	}
	fields = append(fields, tui.LeaseField{Label: "access", Value: "Navigate and read visible page text, including names if present."})
	title, limits := "Allow this requester to read the page?", " from approval. No clicks, typing or unrelated tabs."
	if c.form != "" {
		title, limits = "Allow this requester to read the page and submit one form?", " from approval. No other clicks or typing, no unrelated tabs."
		fields = append(fields, tui.LeaseField{Label: "form", Value: c.form}, tui.LeaseField{Label: "changes", Value: formConsent})
	}
	fields = append(fields, tui.LeaseField{Label: "duration", Value: humanTTL(c.p.TTL) + limits})
	panel := tui.LeasePanel{Step: 3, Title: title, Fields: fields, Buttons: []tui.LeaseButton{button("allow", "a", "Allow for "+humanTTL(c.p.TTL)), button("deny", "d", "Deny request")}, Poll: func() (bool, error) {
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
		wizardReceipt(out, "approved", "Use slicc lease status for the grant and its revoke ID.", "")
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
		wizardReceipt(out, "ended", "No further reads on this lease.", "")
		return nil
	}
	fields := []tui.LeaseField{{Label: "browser", Value: profile}, {Label: "scope", Value: "The approved page is readable"}}
	if c.form != "" {
		fields = append(fields, tui.LeaseField{Label: "form", Value: "One submit to " + c.form})
	}
	a, _, err := leasePanel(out, tui.LeasePanel{Step: 4, Title: "Lease active", Fields: fields, Deadline: time.Unix(active.Exp, 0), Poll: func() (bool, error) { _, ok, e := lookup(); return !ok, e }, Buttons: []tui.LeaseButton{button("revoke", "r", "Revoke access now"), button("leave", "q", "Leave running and return to shell")}})
	if err != nil {
		return err
	}
	switch a {
	case "revoke":
		if e = c.call(ctl.Request{Op: ctl.OpLeaseRevoke, Lease: id}); e != nil {
			return e
		}
		wizardReceipt(out, "revoked", "No further reads.", "")
	case "expired":
		wizardReceipt(out, "expired", "No further reads.", "")
	case "ended":
		wizardReceipt(out, "ended", "No further reads on this lease.", "")
	default:
		wizardReceipt(out, "active", "Still running until expiry or revocation.", "slicc lease revoke "+id)
	}
	return nil
}
func idleLeaseRoute(r leaseRoute) bool {
	return disconnectedLeaseState(r.status.State) && len(r.Pending) == 0 && len(r.Active) == 0
}

func disconnectedLeaseState(state string) bool {
	return state == ctl.StateDialing || state == ctl.StateReconnecting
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
	if !disconnectedLeaseState(st.State) || !leaseOnlyLink(st) {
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
		wizardReceipt(out, "closed", "No browser access granted.", "")
		return nil
	}
	r, e := ctl.CallPID(context.Background(), c.path, c.pid, c.approval())
	if e != nil {
		return errors.New("approval result unknown; check slicc lease status")
	}
	if e = ownerResult(r, nil); e != nil {
		return e
	}
	return wizardLive(c, r.Lease, c.p.Browser, out)
}
