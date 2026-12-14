//go:build !wasip1

package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/signal"
	"runtime"
	"syscall"
	"time"

	guarded "github.com/ai-ecoverse/slicc-cli/internal/caps/cdp"
	"github.com/ai-ecoverse/slicc-cli/internal/lease"
	"github.com/ai-ecoverse/slicc-cli/internal/tui"
	"golang.org/x/term"
)

const listenUsage = "slicc lease listen [--plain | --headless [--no-notify]] --endpoint <https://worker/path> --thread <opaque-id> [--label <local-name>] [--browser <loopback-http-origin>]"

type workerListener struct {
	endpoint *url.URL
	identity requesterPin
	browser  string
	out      io.Writer
	screen   io.Writer
	reviews  *listenerDesk
	console  *leaseConsole
	profile  string
}

func (l *workerListener) asker() listenerAsker {
	switch {
	case l.reviews != nil:
		return l.reviews
	case l.console != nil:
		return l.console
	}
	return nil
}

func consoleTerminal(out io.Writer) bool {
	f, ok := out.(*os.File)
	return ok && term.IsTerminal(int(f.Fd())) && term.IsTerminal(int(os.Stdin.Fd())) && os.Getenv("TERM") != "dumb"
}

func listenWorker(args []string, out io.Writer) error {
	if len(args) == 1 && args[0] == "--help" {
		fmt.Fprintln(out, listenUsage)
		return nil
	}
	fs := flag.NewFlagSet("listen", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	endpoint := fs.String("endpoint", "", "")
	thread := fs.String("thread", "", "")
	label := fs.String("label", "Thread requester", "")
	browser := fs.String("browser", "", "")
	headless := fs.Bool("headless", false, "")
	quiet := fs.Bool("no-notify", false, "")
	plain := fs.Bool("plain", false, "")
	if fs.Parse(args) != nil || fs.NArg() != 0 || !safeThread.MatchString(*thread) || !safeLabel.MatchString(*label) || (*quiet && !*headless) || (*plain && *headless) {
		return errors.New(listenUsage)
	}
	u, e := workerEndpoint(*endpoint)
	if e != nil || u.String() != *endpoint {
		return errors.New(listenUsage)
	}
	if !*headless && !term.IsTerminal(int(os.Stdin.Fd())) {
		return errors.New("requester trust and approval require an owner terminal (or use --headless for separate review)")
	}
	if *browser != "" && !guarded.LocalEndpoint(*browser) {
		return errors.New("choose a loopback HTTP browser endpoint")
	}
	l := workerListener{endpoint: u, identity: requesterPin{Origin: u.Scheme + "://" + u.Host, Thread: *thread, Label: *label}, browser: *browser, out: out}
	if *headless {
		if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
			return errors.New("headless review requires Linux or macOS local peer credentials")
		}
		l.reviews = &listenerDesk{out: out, quiet: *quiet}
		srv, e := l.reviews.serve()
		if e != nil {
			return e
		}
		defer srv.Close()
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if !*headless && !*plain && consoleTerminal(out) {
		l.console = newLeaseConsole(l.identity)
		l.console.base.Browser, l.console.base.Endpoint = l.browser, l.browser
		l.screen, l.out = out, l.console
		return runConsole(ctx, &l)
	}
	return l.run(ctx)
}

const linkEvery = 6 * time.Second

func (l *workerListener) phase(p string) {
	if l.console != nil {
		l.console.set(func(s *tui.ConsoleState) { s.Phase = p })
	}
}

func (l *workerListener) run(ctx context.Context) error {
	if l.console != nil {
		if l.browser == "" {
			l.phase(tui.PhaseBrowser)
			endpoint, profile, e := l.pickBrowser(ctx)
			if e != nil {
				return e
			}
			l.browser, l.profile = endpoint, profile
		}
		l.console.set(func(s *tui.ConsoleState) { s.Endpoint = l.browser })
	}
	cert, pin, e := workerCertificate()
	if e != nil {
		return e
	}
	setup, done := context.WithTimeout(ctx, 5*time.Minute)
	defer done()
	conn, e := l.link(ctx, setup, cert, pin)
	if e != nil {
		return e
	}
	ch, fp, e := lease.AuthenticateRequester(ctx, conn, l.endpoint.String(), pin, l.identity.Thread)
	if e != nil {
		return e
	}
	defer ch.Close()
	l.identity.Fingerprint = fp
	if l.console != nil {
		l.console.set(func(s *tui.ConsoleState) { s.Requester, s.Phase = fp, tui.PhaseTrust })
	}
	trust, stop := context.WithCancel(setup)
	defer stop()
	unhook := context.AfterFunc(ch.Context(), stop)
	defer unhook()
	release, e := trustDecision(trust, l.out, l.identity, l.asker())
	if e != nil {
		return e
	}
	defer release()
	if l.console != nil {
		l.console.set(func(s *tui.ConsoleState) {
			if s.Trust == "" {
				s.Trust = "remembered"
			}
		})
	}
	return l.wait(ctx, ch, cert)
}

func linkRetry(e error) bool {
	return errors.Is(e, errNotLinked) || errors.Is(e, errWorkerBusy) || errors.Is(e, errWorkerUnreachable)
}

func (l *workerListener) link(ctx, setup context.Context, cert tls.Certificate, pin string) (*tls.Conn, error) {
	if l.console == nil {
		return l.linkPrompted(ctx, setup, cert, pin)
	}
	until, _ := setup.Deadline()
	l.console.set(func(s *tui.ConsoleState) { s.Broker, s.Phase, s.LinkUntil = pin, tui.PhaseLink, until })
	for {
		route := *l.endpoint
		conn, e := dialWorker(ctx, &route, cert)
		if e == nil {
			l.console.set(func(s *tui.ConsoleState) { s.Phase, s.LinkNote = tui.PhaseConnecting, "" })
			return conn, nil
		}
		if !linkRetry(e) {
			return nil, e
		}
		wait := linkEvery
		note := "Not linked yet."
		switch {
		case errors.Is(e, errWorkerBusy):
			wait, note = 30*time.Second, "The inbox asked to slow down; checking again in 30 s."
		case errors.Is(e, errWorkerUnreachable):
			note = "Can't reach " + l.endpoint.Host + " right now; still trying."
		}
		l.console.set(func(s *tui.ConsoleState) { s.LinkTry, s.LinkNote = time.Now(), note })
		select {
		case <-setup.Done():
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, errors.New("the inbox didn't link this terminal within 5 minutes. Enroll the thread again and run the new command")
		case <-time.After(wait):
		}
	}
}

func (l *workerListener) linkPrompted(ctx, setup context.Context, cert tls.Certificate, pin string) (*tls.Conn, error) {
	for {
		if a := l.asker(); a != nil {
			if _, e := a.ask(setup, listenerCard{Kind: "connect", Origin: l.identity.Origin, Thread: l.identity.Thread, Label: l.identity.Label, Pin: pin}, nil); e != nil {
				return nil, e
			}
		} else {
			fmt.Fprintf(l.out, "Link this waiting terminal in the staff inbox for %s / %s.\nBroker fingerprint: %s\n", l.endpoint.Host, l.identity.Thread, pin)
			if !workerConfirm(setup, l.out, "CONNECT") {
				return nil, errNotApproved
			}
		}
		route := *l.endpoint
		conn, e := dialWorker(ctx, &route, cert)
		if e == nil || !linkRetry(e) || setup.Err() != nil {
			return conn, e
		}
		fmt.Fprintln(l.out, "The inbox hasn't linked this terminal yet. Paste the broker fingerprint in the thread's Browser session dialog, choose Link terminal, then confirm again.")
	}
}

func (l *workerListener) wait(parent context.Context, ch *lease.RequesterChannel, cert tls.Certificate) error {
	ctx := ch.Context()
	if l.profile == "" {
		l.profile = l.browser
	}
	for {
		if l.console != nil {
			l.phase(tui.PhaseWaiting)
		} else {
			fmt.Fprintf(l.out, "Waiting for requests from %s / %s (%s). No automatic approval. Ctrl-C disconnects.\n", l.endpoint.Host, l.identity.Thread, l.identity.Fingerprint)
		}
		job, jkt, e := ch.Next()
		if e != nil {
			if parent.Err() != nil {
				return nil
			}
			return errors.New("requester disconnected, idle deadline reached, or invalid signed notice; not reconnecting")
		}
		if l.reviews == nil && l.console == nil {
			fmt.Fprintf(l.out, "Request from verified thread %s / %s\n", l.endpoint.Host, l.identity.Thread)
		}
		if e = l.ensureBrowser(ctx); e != nil {
			if parent.Err() != nil {
				return nil
			}
			return e
		}
		l.phase(tui.PhaseReview)
		endpoint := *l.endpoint
		endpoint.Path += "/job/" + job
		e = serveWorkerJob(ctx, &endpoint, cert, l.browser, l.profile, jkt, l.out, l)
		if e != nil && parent.Err() != nil {
			return nil
		}
		switch {
		case errors.Is(e, errWorkerJobGone):
			fmt.Fprintln(l.out, "Request no longer pending. Nothing issued.")
		case errors.Is(e, errNotApproved):
			fmt.Fprintln(l.out, "Request not approved.")
		case e != nil:
			return e
		}
		if e = ch.Finished(); e != nil {
			if parent.Err() != nil {
				return nil
			}
			return e
		}
	}
}
func (l *workerListener) pickBrowser(ctx context.Context) (string, string, error) {
	a := l.asker()
	if a == nil {
		return wizardBrowser(ctx, l.out)
	}
	setup, end := context.WithTimeout(ctx, 5*time.Minute)
	defer end()
	endpoint, e := a.ask(setup, listenerCard{Kind: "browser", Origin: l.identity.Origin, Thread: l.identity.Thread, Label: l.identity.Label, Requester: l.identity.Fingerprint}, nil)
	if e != nil || l.console == nil {
		return endpoint, endpoint, e
	}
	profile := l.console.profile(endpoint)
	l.console.set(func(s *tui.ConsoleState) { s.Browser = profile })
	return endpoint, profile, nil
}

func (l *workerListener) ensureBrowser(ctx context.Context) error {
	if l.browser != "" {
		return nil
	}
	var e error
	l.browser, l.profile, e = l.pickBrowser(ctx)
	return e
}
