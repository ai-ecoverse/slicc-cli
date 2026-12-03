//go:build !wasip1

package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	tea "charm.land/bubbletea/v2"
	"golang.org/x/term"

	"github.com/ai-ecoverse/slicc-cli/internal/browser"
	capcdp "github.com/ai-ecoverse/slicc-cli/internal/caps/cdp"
	hostfs "github.com/ai-ecoverse/slicc-cli/internal/caps/fs"
	httpcap "github.com/ai-ecoverse/slicc-cli/internal/caps/http"
	capjerk "github.com/ai-ecoverse/slicc-cli/internal/caps/jerk"
	"github.com/ai-ecoverse/slicc-cli/internal/caps/kernelin"
	"github.com/ai-ecoverse/slicc-cli/internal/caps/resolve"
	"github.com/ai-ecoverse/slicc-cli/internal/caps/tcp"
	udpcap "github.com/ai-ecoverse/slicc-cli/internal/caps/udp"
	wscap "github.com/ai-ecoverse/slicc-cli/internal/caps/ws"
	"github.com/ai-ecoverse/slicc-cli/internal/cdp"
	"github.com/ai-ecoverse/slicc-cli/internal/flow"
	"github.com/ai-ecoverse/slicc-cli/internal/jerk"
	"github.com/ai-ecoverse/slicc-cli/internal/node"
	"github.com/ai-ecoverse/slicc-cli/internal/policy"
	"github.com/ai-ecoverse/slicc-cli/internal/tui"
)

const defaultUsage = "usage: slicc [flags]\n" + defaultHelp

const defaultHelp = `
With no command, slicc finds browsers, launches or attaches to the best one,
opens seven in it and links it. In a terminal it shows a picker and then a
dashboard. Without a terminal, or with --yes, --browser, --plain or --json,
it takes the best match and prints status lines on stderr. q, Ctrl-C or
SIGTERM says bye to seven, closes the browsers this run launched and exits.
In the dashboard, d detaches instead and leaves them running, and u updates
slicc (as slicc update does) and restarts it without closing them.
With no SLICC profile and no CDP endpoint (and no --browser, --cdp or
--profile), slicc links seven in your default browser instead, as slicc
pair does; in a terminal (or with --open) it opens the pairing URL there.
When SLICC six's Chrome profile holds six's data (and no --page is given),
slicc uses that profile instead, as --profile six does, so six moves into
seven in place on ` + flow.SixPage + `.

flags for slicc with no command:
  --default-browser   link seven in your everyday browser instead, without
                      CDP: the same as slicc open (see slicc open --help)
  --browser <id>      use this browser from "slicc browsers" (repeatable;
                      the first one hosts seven)
  --cdp <url>         also consider this CDP endpoint (repeatable)
  --page <url>        the seven page to open (default ` + flow.DefaultPage + `,
                      or ` + flow.SixPage + ` in SLICC six's profile,
                      where six upgrades in place); its origin is accepted
                      too
  --origin <origin>   also accept seven on this origin (repeatable)
  --profile <name>    SLICC profile for a launched browser (default: its id)
  --profile six[:<port>]
                      use SLICC six's own Chrome profile in place: attach
                      to six's Chrome when it runs with CDP, else launch
                      Chrome in it (no picker; --browser picks the browser)
  --headless          launch browsers without a window
  --name <name>       the name and host this link shows in seven
  --kernel-port <n>   serve http://<port>.kernel.localhost on this local
                      port instead of 80
  --no-kernel         don't serve <port>.kernel.localhost at all
  --keep-browsers     on SIGTERM, leave the browsers this run launched
                      running (as the control socket's detach does); not
                      in the dashboard: needs --plain, --yes or --json
  --no-fallback       never fall back to the default browser: launch an
                      installed browser in a new SLICC profile as before,
                      or exit when nothing can host seven
  --open              when falling back without a terminal, open the
                      pairing URL in the default browser too
  --no-jerk           don't offer this machine's slicc-jerk to seven
  --mount <path>[:<name>][:ro]
                      share this folder with seven's kernel (repeatable)
  --allow <rule>      allow CIDR or CIDR:port (repeatable, comma-separated)
  --deny <rule>       deny CIDR or CIDR:port (repeatable, comma-separated)
` + exposeUsageDefault + `  --yes               no picker: take the best match
  --plain             no picker and no dashboard: plain status lines
  --json              NDJSON events on stdout (see README.md)
` + computeUsage + debugPortsHelp + `
SLICC six's flags (such as --electron, --lead, --serve-only or -v) print
how to run six with npx sliccy@6, and exit 2.
`

type defaultFlags struct {
	browsers   []string
	cdp        []string
	page       string
	pageSet    bool
	chose      bool
	origins    []string
	profile    string
	six        *int
	headless   bool
	kernel     int
	noKernel   bool
	name       string
	allow      policy.Rules
	deny       policy.Rules
	expose     policy.Ports
	yes        bool
	plain      bool
	json       bool
	compute    computeFlags
	mounts     stringList
	noJerk     bool
	open       bool
	noFallback bool
	keep       bool
}

func isDefault(args []string) bool {
	return len(args) == 0 || (strings.HasPrefix(args[0], "-") && args[0] != "-" && !quietCommands[args[0]])
}

func parseDefault(args []string, stderr io.Writer) (defaultFlags, int) {
	var f defaultFlags
	given := args
	args, compute, err := extractCompute(args)
	if err != nil {
		fmt.Fprintf(stderr, "slicc: %v\n\n%s", err, defaultUsage)
		return f, 2
	}
	f.compute = compute
	fs := flag.NewFlagSet("slicc", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	f.compute.register(fs)
	fs.Var((*multi)(&f.browsers), "browser", "")
	fs.Var((*multi)(&f.cdp), "cdp", "")
	fs.StringVar(&f.page, "page", flow.DefaultPage, "")
	fs.Var((*multi)(&f.origins), "origin", "")
	fs.StringVar(&f.profile, "profile", "", "")
	fs.BoolVar(&f.headless, "headless", false, "")
	fs.StringVar(&f.name, "name", "", "")
	fs.IntVar(&f.kernel, "kernel-port", kernelin.DefaultPort, "")
	fs.BoolVar(&f.noKernel, "no-kernel", false, "")
	fs.Var(&f.allow, "allow", "")
	fs.Var(&f.deny, "deny", "")
	fs.Var(&f.expose, "expose-debug-port", "")
	fs.BoolVar(&f.yes, "yes", false, "")
	fs.BoolVar(&f.plain, "plain", false, "")
	fs.BoolVar(&f.json, "json", false, "")
	fs.Var(&f.mounts, "mount", "")
	fs.BoolVar(&f.noJerk, "no-jerk", false, "")
	fs.BoolVar(&f.open, "open", false, "")
	fs.BoolVar(&f.noFallback, "no-fallback", false, "")
	fs.BoolVar(&f.keep, "keep-browsers", false, "")
	fs.Bool("default-browser", false, "")
	var six string
	registerSix(fs, &six)
	err = fs.Parse(args)
	if six != "" {
		return f, sixPointer(stderr, six, given)
	}
	if err != nil {
		fmt.Fprintf(stderr, "slicc: %v\n\n%s", err, defaultUsage)
		return f, 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "slicc: unexpected argument %q\n\n%s", fs.Arg(0), defaultUsage)
		return f, 2
	}
	if err := f.compute.validate(); err != nil {
		fmt.Fprintf(stderr, "slicc: %v\n\n%s", err, defaultUsage)
		return f, 2
	}
	if code := f.compute.checkRunner(stderr); code >= 0 {
		return f, code
	}
	if code := checkMounts(f.mounts, "slicc", stderr); code >= 0 {
		return f, code
	}
	if f.kernel < 1 || f.kernel > 65535 {
		fmt.Fprintf(stderr, "slicc: --kernel-port must be 1-65535\n")
		return f, 2
	}
	if f.noKernel {
		f.kernel = 0
	}
	if code := f.parseProfile(stderr); code >= 0 {
		return f, code
	}
	if _, err := flow.PageOrigins(f.page, f.origins); err != nil {
		fmt.Fprintf(stderr, "slicc: %v\n", err)
		return f, 2
	}
	fs.Visit(func(fl *flag.Flag) {
		f.pageSet = f.pageSet || fl.Name == "page"
		f.chose = f.chose || sixHomeOptOuts[fl.Name]
	})
	return f, -1
}

func (f *defaultFlags) parseProfile(stderr io.Writer) int {
	port, six, err := browser.ParseSixProfile(f.profile)
	switch {
	case err != nil:
		fmt.Fprintf(stderr, "slicc: %v\n", err)
		return 2
	case six:
		f.six = &port
		f.profile = ""
	case f.profile != "" && !browser.ValidProfileName(f.profile):
		fmt.Fprintf(stderr, "slicc: invalid profile name %q\n", f.profile)
		return 2
	}
	return -1
}

func registerCaps(lc *liveCaps, origins []string, st *stopper, logf func(string, ...any)) func(context.Context, *node.Node, *policy.Policy, []flow.Browser) (flow.Caps, error) {
	return func(ctx context.Context, n *node.Node, pol *policy.Policy, browsers []flow.Browser) (flow.Caps, error) {
		c := lc.snapshot()
		tcp.Register(n)
		resolve.Register(n)
		httpcap.Register(n)
		wscap.Register(n)
		udpcap.Register(n)
		var js *capjerk.Server
		if c.jerk {
			js = serveJerk(n, true, false, logf)
		}
		srv, closeFS := shareMounts(n, c.mounts, logf)
		lc.setFS(nil, srv)
		closeMounts := func() {
			lc.setFS(srv, nil)
			closeFS()
		}
		var seven string
		var extra []string
		for _, b := range browsers {
			if b.Seven {
				seven = b.CDP
			} else {
				extra = append(extra, b.CDP)
			}
		}
		reg, err := cdpBrowsers(ctx, seven, extra, origins, pol, nil, logf, logf)
		if err != nil {
			closeMounts()
			return flow.Caps{}, err
		}
		closeSSH, err := c.compute.serve(n, logf)
		if err != nil {
			closeMounts()
			return flow.Caps{}, err
		}
		ids := map[string]string{}
		unlisted := map[string]bool{}
		for _, b := range browsers {
			if id, ok := reg.IDOf(b.CDP); ok {
				ids[id] = b.ID
			} else {
				unlisted[b.ID] = true
			}
		}
		wctx, cancel := context.WithCancel(ctx)
		serveBrowsers(wctx, n, reg)
		h, closeCtl := serveCtl("default", n, c.kernel, st, logf)
		serveLeases(h, js)
		unwatch := watchLocal(h, n, c.kernel)
		live := func() map[string]bool {
			out := map[string]bool{}
			for _, b := range reg.List() {
				if id, ok := ids[b.ID]; ok {
					out[id] = true
				}
			}
			return out
		}
		return flow.Caps{
			Release:       func() { unwatch(); closeCtl(); cancel(); closeSSH(); closeMounts() },
			Live:          live,
			Unlisted:      unlisted,
			SetHostTarget: reg.SetHostTarget,
		}, nil
	}
}

func (cf *computeFlags) dashboard() string {
	if len(cf.runner) == 0 {
		return ""
	}
	return "ssh via " + strings.Join(cf.runner, " ")
}

func isTerminal(w any) bool {
	f, ok := w.(*os.File)
	return ok && term.IsTerminal(int(f.Fd()))
}

func runDefault(args []string, stdout, stderr io.Writer) int {
	if rest, ok := defaultBrowserArgs(args); ok {
		return runOpen("open", rest, os.Stdin, stdout, stderr)
	}
	f, code := parseDefault(args, stderr)
	if code >= 0 {
		return code
	}
	interactive := !f.json && !f.plain && !f.yes && len(f.browsers) == 0 && f.six == nil && isTerminal(os.Stdin) && isTerminal(stdout)
	if interactive && f.keep {
		fmt.Fprintf(stderr, "slicc: --keep-browsers needs --plain, --yes or --json: the dashboard closes the browsers it launched when it quits\n")
		return 2
	}
	logf := func(string, ...any) {}
	if os.Getenv("SLICC_DEBUG") != "" && !interactive {
		logf = func(format string, a ...any) { fmt.Fprintf(stderr, "slicc debug: "+format+"\n", a...) }
	}
	resume := resumed
	if !interactive {
		resume = nil
	}
	warnf := func(format string, a ...any) { fmt.Fprintf(stderr, "slicc: "+format+"\n", a...) }
	mounts := hostfs.Load(f.mounts, warnf)
	lc := newLiveCaps(f.compute, mounts, !f.noJerk, f.kernel)
	if resume != nil && resume.Settings != nil && !resume.Pair {
		lc.restore(*resume.Settings, warnf)
	}
	caps := lc.snapshot()
	st := &stopper{}
	cfg := flow.Config{
		Page: f.chosenPage(), Origins: f.origins, Profile: f.profile, Headless: f.headless, Kernel: caps.kernel, Name: f.name, Version: version,
		Allow: f.allow, Deny: f.deny, Expose: f.expose, Register: registerCaps(lc, pageOrigins(f.page, f.origins), st, logf), Keep: st.kept, Compute: caps.compute.dashboard(), Logf: logf,
		Adopt: resume.adopt(),
	}
	origins, _ := flow.PageOrigins(f.page, f.origins)
	cfg.Browser = browser.Options{CDPURLs: append(slices.Clone(f.cdp), resume.cdps()...), Origins: origins}
	six := f.sixData(cfg.Browser)
	if interactive {
		cfg.Chosen = true
		var pair pairFunc
		if f.fallbackAllowed() {
			pair = func(ctx context.Context, emit func(flow.Event), renew <-chan struct{}) int {
				return servePairIn(ctx, f, mounts, st, emit, renew)
			}
		}
		return runTUI(cfg, pair, lc, st, tuiRun{args: args, resume: resume, six: six}, stdout, stderr)
	}
	cfg.Chosen = len(f.browsers) > 0 || f.six != nil
	return runPlain(cfg, f, six, mounts, st, stdout, stderr)
}

func runPlain(cfg flow.Config, f defaultFlags, six browser.SixData, mounts []hostfs.Mount, st *stopper, stdout, stderr io.Writer) int {
	flushNotice(stderr)
	out := plainOut{stdout: stdout, stderr: stderr, json: f.json}
	cfg.Emit = out.event
	ctx, stop := signalContext(context.Background(), st, f.keep)
	defer stop()
	r := browser.Discover(ctx, cfg.Browser)
	for _, err := range r.Errors {
		fmt.Fprintf(stderr, "slicc: %v\n", err)
	}
	out.event(flow.Event{Schema: flow.Schema, Event: flow.Discovered, Entries: r.Entries})
	six = flow.DecideSix(six, cfg.Browser, r.Entries)
	printSixNotices(stderr, six)
	if six.Chosen {
		port := 0
		f.six, cfg.Chosen = &port, true
	}
	if f.fallbackAllowed() && flow.Fallback(cfg.Browser, r.Entries) {
		stop()
		return runFallback(f, mounts, st, stdout, stderr)
	}
	var sel []browser.Entry
	var err error
	if f.six != nil {
		sel, err = flow.ResolveSix(cfg.Browser, *f.six, r.Entries, f.browsers)
	} else {
		sel, err = flow.Resolve(r.Entries, f.browsers)
	}
	if err != nil {
		out.event(flow.Event{Schema: flow.Schema, Event: flow.Error, Message: err.Error()})
		return 1
	}
	if err := flow.Go(ctx, cfg, sel); err != nil {
		return 1
	}
	return 0
}

type plainOut struct {
	mu     sync.Mutex
	stdout io.Writer
	stderr io.Writer
	json   bool
}

func (o *plainOut) event(e flow.Event) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.json && flow.Public[e.Event] {
		b, _ := json.Marshal(e)
		fmt.Fprintf(o.stdout, "%s\n", b)
	}
	if line := plainLine(e); line != "" && (!o.json || e.Event == flow.Error || e.Event == flow.ForeignBrowser) {
		fmt.Fprintf(o.stderr, "slicc: %s\n", line)
	}
}

func named(e flow.Event) string {
	s := e.Name
	if e.Version != "" {
		s += " " + e.Version
	}
	return s
}

func plainLine(e flow.Event) string {
	switch e.Event {
	case flow.Discovered:
		return fmt.Sprintf("found %d browsers", len(e.Entries))
	case flow.Launched:
		return fmt.Sprintf("launched %s (profile %s)", named(e), e.ProfileDir)
	case flow.Attached:
		role := "hosts seven"
		if e.Role == flow.RoleExtra {
			role = "extra browser"
		}
		return fmt.Sprintf("attached to %s at %s (%s)", named(e), cdp.Redact(e.CDP), role)
	case flow.Serving:
		line := fmt.Sprintf("offering %s; policy: %s", strings.Join(e.Caps, ", "), e.Policy)
		if e.Compute != "" {
			line += "; compute: " + e.Compute
		}
		return line
	case flow.BrowserGone:
		if e.Reason == flow.NoBrowserSession {
			return fmt.Sprintf("seven can't drive %s through slicc: %v. It isn't listed for cdp; the rest of the link works", e.Name, capcdp.ErrUnguarded)
		}
		return e.Name + " quit; it is no longer listed for cdp"
	case flow.BrowserBack:
		return e.Name + " is back and listed for cdp again"
	case flow.BrowserSlow:
		return flow.SlowLine(e.Name, e.Elapsed)
	case flow.Linked:
		return fmt.Sprintf("linked with %q in %s", firstNonEmpty(e.Peer, "seven"), firstNonEmpty(e.Tab, "the seven tab"))
	case flow.LinkLost:
		return "link lost: " + firstNonEmpty(e.Message, e.Reason, "closed")
	case flow.Status, flow.Waiting:
		return e.Message
	case flow.ForeignBrowser:
		return foreignLine(e)
	case flow.Error:
		return "error: " + e.Message
	case flow.Closed:
		if len(e.Kept) > 0 {
			return "detached; left " + strings.Join(e.Kept, ", ") + " running"
		}
		if len(e.Browsers) == 0 {
			return "done"
		}
		return "closed " + strings.Join(e.Browsers, ", ")
	}
	return ""
}

func foreignLine(e flow.Event) string {
	who := e.Name
	if e.Profile != "" {
		who += " (profile " + e.Profile + ")"
	}
	what := "found a seven tab"
	if e.OpenedTab != nil && *e.OpenedTab {
		what = "opened a new seven tab"
	}
	return fmt.Sprintf("using %s at %s, which slicc didn't launch; %s. Use --browser or --cdp to choose another.", who, cdp.Redact(e.CDP), what)
}

func firstNonEmpty(s ...string) string {
	for _, v := range s {
		if v != "" {
			return v
		}
	}
	return ""
}

func tuiProfiles(o browser.Options) func(browser.Entry) []string {
	return func(e browser.Entry) []string {
		if e.Installed == nil || e.Six != nil {
			return nil
		}
		return flow.Profiles(o, *e.Installed)
	}
}

func tuiDir(o browser.Options) func(browser.Entry, string) string {
	return func(e browser.Entry, name string) string {
		if e.Installed == nil {
			return ""
		}
		dir, _ := browser.ProfileDir(o, *e.Installed, name)
		return dir
	}
}

type pairFunc func(ctx context.Context, emit func(flow.Event), renew <-chan struct{}) int

var errPairFailed = errors.New("pairing seven in the default browser failed")

type tuiRun struct {
	args   []string
	resume *resumeState
	six    browser.SixData
}

func runTUI(cfg flow.Config, pair pairFunc, lc *liveCaps, st *stopper, tr tuiRun, stdout, stderr io.Writer) int {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	st.set(cancel)
	var p *tea.Program
	var started sync.WaitGroup
	var failed error
	var wantRestart atomic.Bool
	sess := &session{}
	renew := make(chan struct{}, 1)
	tcfg := tui.Config{
		Profile:  cfg.Profile,
		Last:     browser.LoadLast(cfg.Browser),
		Dir:      tuiDir(cfg.Browser),
		Color:    os.Getenv("NO_COLOR") == "",
		Notice:   strings.TrimSpace(takeNotice()),
		Profiles: tuiProfiles(cfg.Browser),
		Stop:     cancel,
		Runner:   defaultRunner(),
		NewPairing: func() {
			select {
			case renew <- struct{}{}:
			default:
			}
		},
		Detach: func(restart bool) {
			if restart {
				wantRestart.Store(true)
			}
			st.detach()
		},
	}
	exe, updatable := updatableExe()
	if updatable {
		tcfg.Update = func() { go dashboardUpdate(ctx, exe, func(m tea.Msg) { p.Send(m) }) }
	}
	cfg.Relink = lc.relink
	if j, _ := jerk.Find(jerkDirs()...); j != nil {
		tcfg.JerkVersion = j.Version
	}
	tcfg.Settings = lc.settings(tcfg.JerkVersion != "")
	tcfg.LiveMounts = lc.liveMounts
	tcfg.Apply = func(s tui.Settings, relink bool) {
		status := statusTo(func(e flow.Event) { go p.Send(tui.EventMsg(e)) })
		lc.apply(s, relink, status)
	}
	tcfg.Start = func(c tui.Choice) {
		fc := cfg
		fc.Profiles = c.Profiles
		events := make(chan tea.Msg, 4096)
		sess.pair = len(c.Entries) > 0 && flow.IsPair(c.Entries[0])
		fc.Emit = func(e flow.Event) {
			sess.see(e)
			events <- tui.EventMsg(e)
		}
		started.Add(1)
		go func() {
			for m := range events {
				p.Send(m)
			}
		}()
		go func() {
			defer started.Done()
			var err error
			if len(c.Entries) > 0 && flow.IsPair(c.Entries[0]) {
				if pair(ctx, fc.Emit, renew) != 0 {
					err = errPairFailed
				}
			} else {
				err = flow.Go(ctx, fc, c.Entries)
			}
			failed = err
			events <- tui.DoneMsg{Err: err}
			close(events)
		}()
	}
	p = tea.NewProgram(tui.New(tcfg), tea.WithOutput(stdout))
	go func() {
		entries := browser.Discover(ctx, cfg.Browser).Entries
		entries, six := flow.PickerEntries(cfg.Browser, entries, tr.six, pair != nil)
		six.Chosen = false
		if notices := flow.SixNotices(six); len(notices) > 0 {
			p.Send(tui.WarningMsg(strings.Join(notices, "\n")))
		}
		if c, ok := tr.resume.choice(entries); ok {
			p.Send(tui.GoMsg(c))
			return
		}
		p.Send(tui.EntriesMsg(entries))
	}()
	_, err := p.Run()
	cancel()
	started.Wait()
	if err != nil && !errors.Is(err, tea.ErrProgramKilled) && !errors.Is(err, tea.ErrInterrupted) {
		fmt.Fprintf(stderr, "slicc: %v\n", err)
		return 1
	}
	if failed != nil {
		fmt.Fprintf(stderr, "slicc: %v\n", failed)
		return 1
	}
	if !st.kept() {
		return 0
	}
	return afterDetach(sess, wantRestart.Load(), exe, tr.args, lc, stderr)
}

func afterDetach(sess *session, restarting bool, exe string, args []string, lc *liveCaps, stderr io.Writer) int {
	if restarting {
		if err := planRestart(exe, args, sess.resume(lc.settings(true))); err != nil {
			fmt.Fprintf(stderr, "slicc: restarting: %v\n", err)
			return 1
		}
		return 0
	}
	if kept := sess.keptIDs(); len(kept) > 0 {
		fmt.Fprintf(stderr, "slicc: detached; left %s running; run slicc to link seven there again\n", strings.Join(kept, ", "))
	} else {
		fmt.Fprintf(stderr, "slicc: detached\n")
	}
	return 0
}

func pageOrigins(page string, extra []string) []string {
	origins, err := flow.PageOrigins(page, extra)
	if err != nil {
		return extra
	}
	return origins
}

func (f defaultFlags) chosenPage() string {
	if f.pageSet {
		return f.page
	}
	return ""
}
