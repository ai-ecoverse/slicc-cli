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
	"time"

	guarded "github.com/ai-ecoverse/slicc-cli/internal/caps/cdp"
	"github.com/ai-ecoverse/slicc-cli/internal/lease"
	"golang.org/x/term"
)

const listenUsage = "slicc lease listen --endpoint <https://worker/path> --thread <opaque-id> [--label <local-name>] [--browser <loopback-http-origin>]"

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
	if fs.Parse(args) != nil || fs.NArg() != 0 || !safeThread.MatchString(*thread) || !safeLabel.MatchString(*label) {
		return errors.New(listenUsage)
	}
	u, e := workerEndpoint(*endpoint)
	if e != nil || u.String() != *endpoint {
		return errors.New(listenUsage)
	}
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		return errors.New("requester trust and approval require an owner terminal")
	}
	if *browser != "" && !guarded.LocalEndpoint(*browser) {
		return errors.New("choose a loopback HTTP browser endpoint")
	}
	cert, pin, e := workerCertificate()
	if e != nil {
		return e
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	fmt.Fprintf(out, "Link this waiting terminal in the staff inbox for %s / %s.\nBroker fingerprint: %s\n", u.Host, *thread, pin)
	setup, done := context.WithTimeout(ctx, 5*time.Minute)
	defer done()
	if !workerConfirm(setup, out, "CONNECT") {
		return errNotApproved
	}
	route := *u
	conn, e := dialWorker(ctx, &route, cert)
	if e != nil {
		return e
	}
	ch, fp, e := lease.AuthenticateRequester(ctx, conn, *endpoint, pin, *thread)
	if e != nil {
		return e
	}
	defer ch.Close()
	trust, endTrust := context.WithCancel(setup)
	defer endTrust()
	unhook := context.AfterFunc(ch.Context(), endTrust)
	defer unhook()
	release, e := trustDecision(trust, out, requesterPin{u.Scheme + "://" + u.Host, *thread, fp, *label})
	if e != nil {
		return e
	}
	defer release()
	return waitWorkerJobs(ctx, ch, u, cert, *thread, fp, *browser, out)
}
func waitWorkerJobs(parent context.Context, ch *lease.RequesterChannel, u *url.URL, cert tls.Certificate, thread, fp, browser string, out io.Writer) error {
	ctx := ch.Context()
	profile := browser
	for {
		fmt.Fprintf(out, "Waiting for requests from %s / %s (%s). No automatic approval. Ctrl-C disconnects.\n", u.Host, thread, fp)
		job, jkt, e := ch.Next()
		if e != nil {
			if parent.Err() != nil {
				return nil
			}
			return errors.New("requester disconnected, idle deadline reached, or invalid signed notice; not reconnecting")
		}
		fmt.Fprintf(out, "Request from verified thread %s / %s\n", u.Host, thread)
		if browser == "" {
			browser, profile, e = wizardBrowser(out)
			if e != nil {
				return e
			}
		}
		endpoint := *u
		endpoint.Path += "/job/" + job
		e = serveWorkerJob(ctx, &endpoint, cert, browser, profile, jkt, out)
		switch {
		case errors.Is(e, errWorkerJobGone):
			fmt.Fprintln(out, "Request no longer pending. Nothing issued.")
		case errors.Is(e, errNotApproved):
			fmt.Fprintln(out, "Request not approved.")
		case e != nil:
			return e
		}
		if e = ch.Finished(); e != nil {
			return e
		}
	}
}
