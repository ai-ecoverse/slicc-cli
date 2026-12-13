//go:build !wasip1

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"strconv"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/browser"
	capcdp "github.com/ai-ecoverse/slicc-cli/internal/caps/cdp"
	hostfs "github.com/ai-ecoverse/slicc-cli/internal/caps/fs"
	httpcap "github.com/ai-ecoverse/slicc-cli/internal/caps/http"
	"github.com/ai-ecoverse/slicc-cli/internal/caps/kernelin"
	"github.com/ai-ecoverse/slicc-cli/internal/caps/resolve"
	"github.com/ai-ecoverse/slicc-cli/internal/caps/tcp"
	udpcap "github.com/ai-ecoverse/slicc-cli/internal/caps/udp"
	wscap "github.com/ai-ecoverse/slicc-cli/internal/caps/ws"
	"github.com/ai-ecoverse/slicc-cli/internal/cdp"
	"github.com/ai-ecoverse/slicc-cli/internal/flow"
	"github.com/ai-ecoverse/slicc-cli/internal/node"
	"github.com/ai-ecoverse/slicc-cli/internal/policy"
	"github.com/ai-ecoverse/slicc-cli/internal/signal"
)

const attachUsage = `usage: slicc attach --cdp <url> [flags]

Link a seven that is open in a running CDP browser. slicc finds the seven
tab, sets up a WebRTC link with it (seven offers, slicc answers), and serves
the link until interrupted. Status lines go to stderr.

flags:
  --cdp <url>          the browser's CDP endpoint: http://host:port, ws://...,
                       host:port or a bare port (on 127.0.0.1)
                       seven can drive this browser over the link (cdp)
  --cdp-extra <url>    also let seven drive this browser (repeatable)
  --origin <origin>    also accept seven on this origin (repeatable); the
                       default is https://<label>.sliccy.ai, except service
                       hosts such as vault
  --signal cdp|stdio   carry the setup messages over CDP (default), or as
                       NDJSON on stdin and stdout for a harness that relays
                       them itself; --cdp is then optional
  --name <name>        the name and host this link shows in seven
  --json               NDJSON events on stdout (see README.md); not with
                       --signal stdio
  --allow <rule>       allow CIDR or CIDR:port (repeatable, comma-separated)
  --deny <rule>        deny CIDR or CIDR:port (repeatable, comma-separated)
` + exposeUsage + `  --kernel-port <n>    serve http://<port>.kernel.localhost on this local
                       port instead of 80
  --no-kernel          don't serve <port>.kernel.localhost at all
` + jerkLocalUsage + mountUsage + computeUsage + `
The link offers the net capability (tcp and resolve streams) and the http
capability (fetches without redirects) under the local policy: public
addresses, this machine and the local network, but not link-local addresses,
the debugging ports (below), or the browsers' endpoints. With --runner it
also offers ssh: seven's kernel reaches this machine's SSH server, which
never listens on a port, and its forwarding goes through the same policy.
With --cdp or --cdp-extra it also offers cdp: seven gets full control of
every browser listed, except tabs, cookies and storage on seven's own
origins (sliccy.ai and --origin), and the browser's privileged pages:
chrome://, chrome-untrusted://, devtools://, the other Chromium browsers'
UI schemes, extension pages (chrome-extension://), file:// and Chrome's own
UI targets. With --mount it also offers fs: seven's kernel can mount the
folders listed, read-only with :ro.

When seven offers kernel-in, slicc listens on 127.0.0.1:<kernel port> and
carries navigations and WebSockets to http://<port>.kernel.localhost/ into
the page's kernel. On macOS, where only 0.0.0.0 lets a normal user bind 80,
it listens there and refuses every peer that isn't loopback. When 80 is out
of reach, it uses the first free port in 17180-17189. If the port can't be
bound, slicc says so and runs on without it.
` + debugPortsHelp

type attachFlags struct {
	cdp        string
	cdpTwice   bool
	extra      []string
	origins    []string
	signal     string
	name       string
	allow      policy.Rules
	deny       policy.Rules
	expose     policy.Ports
	compute    computeFlags
	hosts      hostsFlag
	kernelPort int
	noKernel   bool
	mounts     stringList
	noJerk     bool
	json       bool
	bind       *capcdp.FixtureBinding
}

func takeEnv(names ...string) func(string) (string, bool) {
	taken := map[string]string{}
	for _, name := range names {
		if v, ok := os.LookupEnv(name); ok {
			taken[name] = v
		}
		_ = os.Unsetenv(name)
	}
	return func(name string) (string, bool) {
		v, ok := taken[name]
		return v, ok
	}
}

func parseAttach(args []string, stderr io.Writer) (attachFlags, int) {
	var f attachFlags
	fixtureEnv := takeEnv(capcdp.FixtureBindEnv, capcdp.FixtureReceiptKeyEnv)
	args, compute, err := extractCompute(args)
	if err != nil {
		fmt.Fprintf(stderr, "slicc attach: %v\n\n%s", err, attachUsage)
		return f, 2
	}
	f.compute = compute
	fs := flag.NewFlagSet("attach", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Var(singleCDP{&f.cdp, &f.cdpTwice}, "cdp", "")
	fs.Var((*multi)(&f.extra), "cdp-extra", "")
	fs.Var((*multi)(&f.origins), "origin", "")
	fs.StringVar(&f.signal, "signal", "cdp", "")
	fs.StringVar(&f.name, "name", "", "")
	fs.Var(&f.allow, "allow", "")
	fs.Var(&f.deny, "deny", "")
	fs.Var(&f.expose, "expose-debug-port", "")
	f.compute.register(fs)
	fs.Var(&f.hosts, "hosts", "")
	fs.IntVar(&f.kernelPort, "kernel-port", kernelin.DefaultPort, "")
	fs.BoolVar(&f.noKernel, "no-kernel", false, "")
	fs.Var(&f.mounts, "mount", "")
	fs.BoolVar(&f.noJerk, "no-jerk", false, "")
	fs.BoolVar(&f.json, "json", false, "")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stderr, attachUsage)
			return f, 0
		}
		fmt.Fprintf(stderr, "slicc attach: %v\n\n%s", err, attachUsage)
		return f, 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "slicc attach: unexpected argument %q\n\n%s", fs.Arg(0), attachUsage)
		return f, 2
	}
	if err := f.compute.validate(); err != nil {
		fmt.Fprintf(stderr, "slicc attach: %v\n\n%s", err, attachUsage)
		return f, 2
	}
	if code := f.compute.checkRunner(stderr); code >= 0 {
		return f, code
	}
	if code := checkMounts(f.mounts, "slicc attach", stderr); code >= 0 {
		return f, code
	}
	switch {
	case f.cdpTwice:
		fmt.Fprintf(stderr, "slicc attach: %v\n\n%s", errOneCDP, attachUsage)
		return f, 2
	case f.signal != "cdp" && f.signal != "stdio":
		fmt.Fprintf(stderr, "slicc attach: --signal must be cdp or stdio\n")
		return f, 2
	case f.json && f.signal == "stdio":
		fmt.Fprintf(stderr, "slicc attach: --json and --signal stdio don't go together: stdout carries the setup messages\n")
		return f, 2
	case f.signal == "cdp" && f.cdp == "":
		fmt.Fprintf(stderr, "slicc attach: --cdp is required\n\n%s", attachUsage)
		return f, 2
	case f.kernelPort < 1 || f.kernelPort > 65535:
		fmt.Fprintf(stderr, "slicc attach: --kernel-port must be 1-65535\n")
		return f, 2
	}
	if err := browser.CheckCDPURLs(append([]string{f.cdp}, f.extra...)); err != nil {
		fmt.Fprintf(stderr, "slicc attach: %v\n", err)
		return f, 2
	}
	if f.bind, err = capcdp.ParseFixtureBinding(fixtureEnv, f.extra); err != nil {
		fmt.Fprintf(stderr, "slicc attach: %v\n", err)
		return f, 2
	}
	return f, -1
}

func attach(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	for _, a := range args {
		if a == "--help" || a == "-h" {
			fmt.Fprint(stdout, attachUsage)
			return 0
		}
	}
	f, code := parseAttach(args, stderr)
	if code >= 0 {
		return code
	}
	status := func(format string, a ...any) { fmt.Fprintf(stderr, "slicc: "+format+"\n", a...) }
	logf := func(string, ...any) {}
	if os.Getenv("SLICC_DEBUG") != "" {
		logf = func(format string, a ...any) { fmt.Fprintf(stderr, "slicc debug: "+format+"\n", a...) }
	}
	out := newJSONLines(stdout, f.json)
	st := &stopper{}
	defer func() { out.end(st.kept()) }()
	fail := func(err error, code int) int {
		status("%v", err)
		out.fail(err.Error(), "", false)
		return code
	}
	origins, err := signal.NewOrigins(f.origins)
	if err != nil {
		return fail(err, 2)
	}
	if !f.noKernel {
		f.kernelPort = kernelin.Pick(f.kernelPort, status)
	}
	ctx, stop := signalContext(context.Background(), st, false)
	defer stop()
	if f.signal == "cdp" {
		out.emit(flow.Event{Event: flow.Connecting, Mode: modeCDP})
	}
	conn, closer, err := openSignal(ctx, f, origins, stdin, stdout, status, logf, attachWaiting(status, out))
	if err != nil {
		return fail(err, 1)
	}
	defer closer()
	pol := policy.Local(kernelPolicyPort(f)).With(f.allow, f.deny)
	if err := guardCDP(ctx, browser.Guard, pol, browser.Options{Status: status}, append([]string{f.cdp}, f.extra...), f.expose, logf); err != nil {
		return fail(err, 1)
	}
	browsers, err := cdpBrowsersFor(ctx, f.cdp, f.extra, f.origins, pol, f.hosts.hosts, logf, status, conn, f.bind)
	if err != nil {
		return fail(err, 1)
	}
	n := node.New(node.Config{Name: f.name, Host: f.name, Version: version, Mode: "local", Policy: pol, Hosts: f.hosts.hosts, Exit: true, Logf: logf, Status: status})
	tcp.Register(n)
	resolve.Register(n)
	httpcap.Register(n)
	wscap.Register(n)
	udpcap.Register(n)
	js := localJerk(f.noJerk, n, status)
	closeSSH, err := f.compute.serve(n, status)
	if err != nil {
		return fail(err, 1)
	}
	defer closeSSH()
	mounts, rejected := hostfs.LoadAll(f.mounts, status)
	defer serveMounts(n, mounts, status)()
	serveBrowsers(ctx, n, browsers)
	kernelPort := f.kernelPort
	if f.noKernel {
		kernelPort = 0
	} else {
		n.OnHello(kernelin.Announce(kernelPort))
	}
	h, closeCtl := serveCtl("attach", n, kernelPort, st, logf)
	serveLeases(h, js)
	defer closeCtl()
	defer watchLocal(h, n, kernelPort)()
	defer out.watchLinks(n, modeCDP, resourceSource{mounts: mounts, rejected: rejected, sftp: f.compute.sftpOn(), kernelPort: kernelPort})()
	if !f.noKernel {
		kern := kernelin.New(kernelin.Config{Port: f.kernelPort, Logf: logf, Status: status})
		defer func() { _ = kern.Close() }()
		n.Subscribe(func(e node.Event) {
			if e.Kind == node.EventLinked {
				go kern.Add(e.Link)
			}
		})
	}
	if err := n.Serve(ctx, conn); err != nil && ctx.Err() == nil {
		return fail(err, 1)
	}
	return 0
}

func openSignal(ctx context.Context, f attachFlags, origins *signal.Origins, stdin io.Reader, stdout io.Writer, status, logf func(string, ...any), waiting func(signal.Waiting)) (signal.Conn, func(), error) {
	if f.signal == "stdio" {
		s, err := signal.NewStdio(stdin, stdout)
		if err != nil {
			return nil, nil, err
		}
		status("setup messages on stdin and stdout")
		return s, func() { _ = s.Close() }, nil
	}
	dctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	client, target, err := dialCDP(dctx, f.cdp)
	if err != nil {
		return nil, nil, err
	}
	status("connected to %s", cdp.Redact(target))
	s := signal.NewCDP(signal.CDPOptions{Client: client, Origins: origins, Logf: logf, Status: status, Waiting: waiting, Framebuster: true})
	return s, func() { _ = s.Close(); _ = client.Close() }, nil
}

func attachWaiting(status func(string, ...any), out *jsonLines) func(signal.Waiting) {
	return func(w signal.Waiting) {
		status("%s", w.Message)
		e := flow.WaitingEvent(w)
		e.Mode = modeCDP
		out.emit(e)
	}
}

func kernelPolicyPort(f attachFlags) uint16 {
	if f.noKernel {
		return 0
	}
	return uint16(f.kernelPort)
}

func debugPort(raw string) uint16 {
	u, err := url.Parse(raw)
	if err != nil {
		return 0
	}
	port := u.Port()
	if port == "" {
		switch u.Scheme {
		case "http", "ws":
			port = "80"
		case "https", "wss":
			port = "443"
		}
	}
	p, _ := strconv.ParseUint(port, 10, 16)
	return uint16(p)
}
