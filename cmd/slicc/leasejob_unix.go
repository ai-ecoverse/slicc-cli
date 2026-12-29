//go:build linux || darwin

package main

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	ossignal "os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/lease"
	"github.com/ai-ecoverse/slicc-cli/internal/link"
	"github.com/ai-ecoverse/slicc-cli/internal/signal/trayleader"
	"github.com/pion/webrtc/v4"
	"golang.org/x/term"
)

const leaseJobNotice = "This is a cooperative tool, not an OS sandbox: the job socket answers any process of this OS user, and a process of the owner's OS user can reach the owner's lease sockets. It asks only to open and read pages; it can fill and submit one form only if the owner adds --ordinary-form to the review line."

func runLeaseJob(args []string, stdin io.Reader, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("lease job", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	hub := fs.String("hub", configuredLeaseHub(), "")
	ttl := fs.Duration("for", 0, "")
	var allow stringList
	fs.Var(&allow, "allow", "")
	if e := fs.Parse(args); e != nil || fs.NArg() != 0 || *hub == "" || len(allow) == 0 {
		if errors.Is(e, flag.ErrHelp) {
			fmt.Fprint(out, leaseJobUsage)
			return 0
		}
		fmt.Fprint(errOut, leaseJobUsage)
		return 2
	}
	fail := func(format string, a ...any) int {
		fmt.Fprintf(errOut, "slicc lease job: "+format+"\n", a...)
		return 1
	}
	origin, e := reviewHubOrigin(*hub)
	if e != nil {
		return fail("%v", e)
	}
	h, words, e := leaseJobHolder(allow, *ttl)
	if e != nil {
		return fail("%v", e)
	}
	secs := h.TTL()
	cert, fp, e := leaseJobCert()
	if e != nil {
		return fail("no launcher certificate: %v", e)
	}
	ctx, stop := ossignal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	fmt.Fprintln(out, leaseJobNotice)
	fmt.Fprintf(out, "Launcher SHA-256 fingerprint: %s\n", fp)
	fmt.Fprintln(out, "Give the owner this line to paste into their terminal; it opens a review and grants nothing by itself:")
	fmt.Fprintf(out, "slicc lease review --to jkt:%s %s --for %s\n", h.JKT(), strings.Join(words, " "), ttlArg(secs))
	fmt.Fprintln(out, "Review asks the owner for the launcher fingerprint above and prints the broker fingerprint. Nothing is dialed until you enter it.")
	fmt.Fprint(out, "Broker SHA-256 fingerprint: ")
	pin, e := bufio.NewReader(stdin).ReadString('\n')
	if f, ok := stdin.(*os.File); !ok || !term.IsTerminal(int(f.Fd())) {
		fmt.Fprintln(out)
	}
	if e != nil && strings.TrimSpace(pin) == "" {
		return fail("no broker fingerprint; nothing was dialed")
	}
	if _, e = normalizePin(strings.TrimSpace(pin)); e != nil {
		return fail("%v; nothing was dialed", e)
	}
	l, e := trayleader.Start(ctx, trayleader.Config{Hub: origin, Certificate: *cert, BrokerPin: strings.TrimSpace(pin), Name: "lease-job", Version: version, API: link.NewAPI(link.APIOptions{Loopback: true}), OnEvent: func(ev trayleader.Event) {
		if ev.Kind != trayleader.EventLinked {
			fmt.Fprintf(out, "A join was refused: %s.\n", ev.Detail)
		}
	}})
	if e != nil {
		return fail("tray hub: %v", e)
	}
	defer func() { l.Close(); <-l.Done() }()
	fmt.Fprintf(out, "Pairing reply (private; send to the owner): %s\n", leasePairReply(fp, l.JoinURL()))
	return leaseJobServe(ctx, l, h, out, fail)
}

func leaseJobServe(ctx context.Context, l *trayleader.Leader, h *lease.Holder, out io.Writer, fail func(string, ...any) int) int {
	dir, e := os.MkdirTemp("", "slicc-job-")
	if e != nil {
		return fail("%v", e)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	sock := filepath.Join(dir, "job.sock")
	ln, e := net.Listen("unix", sock)
	if e != nil {
		return fail("job socket: %v", e)
	}
	defer func() { _ = ln.Close() }()
	go serveLeaseJob(ctx, ln, h)
	fmt.Fprintf(out, "Join URL for the owner's hidden prompt (a reusable bearer; give it to the owner only): %s\n", l.JoinURL())
	fmt.Fprintf(out, "Job socket: SLICC_LEASE_JOB=%s\n", sock)
	fmt.Fprintf(out, "Run the client through it: SLICC_LEASE_JOB=%s slicc lease exec -- playwright-cli --lease %s snapshot\n", shellWord(sock), lease.JobLease)
	peer, e := l.Peer(ctx)
	if e != nil {
		if ctx.Err() != nil {
			fmt.Fprintln(out, "Stopped; nothing was linked.")
			return 0
		}
		return fail("the tray ended before the broker linked: %v", e)
	}
	fmt.Fprintln(out, "Linked to the broker. Request sent; the owner types REVIEW, then APPROVE.")
	go func() {
		g, e := h.Request(ctx, peer.Link, func(id string) { fmt.Fprintf(out, "Pending owner review: request %s.\n", id) })
		if e != nil {
			fmt.Fprintf(out, "Not granted: %v. Calls on lease %s now get that reason.\n", e, lease.JobLease)
			return
		}
		fmt.Fprintf(out, "Approved: lease %s is broker lease %s until %s. The owner revokes it with: slicc lease revoke %s\n", lease.JobLease, g.ID, g.Exp.Format(time.RFC3339), g.ID)
	}()
	select {
	case <-ctx.Done():
		fmt.Fprintln(out, "Stopped. An approved lease stays valid on the broker until it expires or the owner revokes it.")
		return 0
	case <-l.Done():
		h.Lost()
		return fail("the link to the broker ended; calls on lease %s now get E_UNAVAILABLE", lease.JobLease)
	}
}

func leaseJobCert() (*webrtc.Certificate, string, error) {
	key, e := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if e != nil {
		return nil, "", e
	}
	cert, e := webrtc.GenerateCertificate(key)
	if e != nil {
		return nil, "", e
	}
	fps, e := cert.GetFingerprints()
	if e != nil || len(fps) == 0 {
		return nil, "", errors.New("no fingerprint")
	}
	return cert, deviceHex(fps[0]), nil
}

func leaseJobHolder(allow []string, ttl time.Duration) (*lease.Holder, []string, error) {
	if ttl < time.Second || ttl > lease.MaxTTL*time.Second || ttl%time.Second != 0 {
		return nil, nil, errors.New("--for must be whole seconds from 1s to 24h")
	}
	var rules []lease.Rule
	var words []string
	for _, raw := range allow {
		r, e := ownerRule(raw)
		if e != nil || strings.Contains(r.URL, "'") {
			return nil, nil, fmt.Errorf("%s: invalid or protected HTTPS rule", raw)
		}
		rules = append(rules, r)
		words = append(words, "--allow", shellWord(ruleArg(r)))
	}
	h, e := lease.NewHolder(rules, int(ttl/time.Second))
	if e != nil {
		return nil, nil, errors.New("invalid or duplicate --allow rules")
	}
	return h, words, nil
}

func serveLeaseJob(ctx context.Context, ln net.Listener, h *lease.Holder) {
	slots := make(chan struct{}, 8)
	for {
		c, e := ln.Accept()
		if e != nil {
			return
		}
		select {
		case slots <- struct{}{}:
		default:
			_ = c.Close()
			continue
		}
		go func() {
			defer func() { <-slots }()
			defer func() { _ = c.Close() }()
			_ = c.SetDeadline(time.Now().Add(10 * time.Second))
			rd := bufio.NewReaderSize(c, 64<<10)
			rec, e := rd.ReadSlice('\n')
			if e != nil {
				return
			}
			_ = c.SetDeadline(time.Now().Add(30 * time.Second))
			_, _ = c.Write(append(h.Answer(ctx, rec), '\n'))
		}()
	}
}

func runLeaseExec(args []string, errOut io.Writer) int {
	if len(args) < 2 || args[0] != "--" {
		fmt.Fprint(errOut, leaseJobUsage)
		return 2
	}
	args = args[1:]
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if k != "SLICC_LEASE_JOB" && k != "SLICC_LEASE_FD" && k != "SLICC_CDP_LEASE_URL" {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.Env = append(cmd.Env, "SLICC_LEASE_FD=3")
	var conn net.Conn
	var mine *os.File
	if path := os.Getenv("SLICC_LEASE_JOB"); path != "" {
		conn, _ = net.DialTimeout("unix", path, 5*time.Second)
	}
	if conn == nil {
		fmt.Fprintln(errOut, "slicc lease exec: no lease job answers at $SLICC_LEASE_JOB; the client runs without one")
	} else {
		defer func() { _ = conn.Close() }()
		syscall.ForkLock.RLock()
		fds, e := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
		if e == nil {
			syscall.CloseOnExec(fds[0])
			syscall.CloseOnExec(fds[1])
		}
		syscall.ForkLock.RUnlock()
		if e != nil {
			fmt.Fprintf(errOut, "slicc lease exec: %v\n", e)
			return 1
		}
		mine = os.NewFile(uintptr(fds[0]), "lease")
		theirs := os.NewFile(uintptr(fds[1]), "lease-client")
		defer func() { _ = mine.Close() }()
		cmd.ExtraFiles = []*os.File{theirs}
		defer func() { _ = theirs.Close() }()
	}
	if e := cmd.Start(); e != nil {
		fmt.Fprintf(errOut, "slicc lease exec: %v\n", e)
		return 1
	}
	if mine != nil {
		_ = cmd.ExtraFiles[0].Close()
		go func() { _, _ = io.Copy(conn, mine) }()
		go func() { _, _ = io.Copy(mine, conn) }()
	}
	e := cmd.Wait()
	var exit *exec.ExitError
	if errors.As(e, &exit) {
		if exit.ExitCode() < 0 {
			return 1
		}
		return exit.ExitCode()
	}
	if e != nil {
		return 1
	}
	return 0
}
