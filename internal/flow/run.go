package flow

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/browser"
	"github.com/ai-ecoverse/slicc-cli/internal/caps/kernelin"
	"github.com/ai-ecoverse/slicc-cli/internal/cdp"
	"github.com/ai-ecoverse/slicc-cli/internal/node"
	"github.com/ai-ecoverse/slicc-cli/internal/policy"
	"github.com/ai-ecoverse/slicc-cli/internal/protect"
	"github.com/ai-ecoverse/slicc-cli/internal/signal"
	"github.com/ai-ecoverse/slicc-cli/internal/telemetry"
)

const DefaultPage = "https://seven.sliccy.ai/"

const SixPage = "https://www.sliccy.ai/7/"

type Browser struct {
	ID           string
	Name         string
	Version      string
	CDP          string
	WebSocketURL string
	Seven        bool
	Launched     bool
	ep           *browser.Endpoint
}

func (b Browser) Target() string {
	if b.ep == nil {
		return b.CDP
	}
	return b.ep.Target()
}

func (b Browser) Queried() bool {
	return b.ep != nil && b.ep.Query() != ""
}

func (b Browser) dial() string {
	target := b.WebSocketURL
	if b.ep != nil {
		target = b.ep.DialURL()
	}
	if target == "" {
		return b.Target()
	}
	return target
}

type Config struct {
	Page     string
	Origins  []string
	Profile  string
	Profiles map[string]string
	Headless bool
	Kernel   int
	Name     string
	Version  string
	Allow    policy.Rules
	Deny     policy.Rules
	Expose   []uint16
	Browser  browser.Options
	Chosen   bool
	Register func(ctx context.Context, n *node.Node, pol *policy.Policy, browsers []Browser) (Caps, error)
	Compute  string
	Relink   <-chan Relink
	Emit     func(Event)
	Logf     func(format string, args ...any)
	Keep     func() bool
	Adopt    map[string]bool
}

type Relink struct {
	Kernel  int
	Compute string
}

const RelinkReason = "slicc is relinking"

type launched struct {
	id string
	b  *browser.Browser
}

type adopted struct {
	id     string
	target string
}

type run struct {
	cfg      Config
	origins  []string
	mu       sync.Mutex
	launched []launched
	adopted  []adopted
	browsers []Browser
	client   *cdp.Client
	allowed  *signal.Origins
	sixHome  bool
	kernel   int
	host     func() string
	deduped  bool
}

func PageOrigins(page string, extra []string) ([]string, error) {
	u, err := url.Parse(page)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("--page %q is not an http(s) URL", page)
	}
	o := browser.OriginOf(page)
	if (!browser.IsSevenOrigin(o, nil) || !protect.Parses(o)) && protect.MustNew(nil).Loaded(o) {
		return nil, fmt.Errorf("--page %s is on a protected host and is not a seven page", o)
	}
	origins := append([]string(nil), extra...)
	if !browser.IsSevenOrigin(o, extra) {
		origins = append(origins, o)
	}
	if _, err := signal.NewOrigins(origins); err != nil {
		return nil, err
	}
	return origins, nil
}

func Go(ctx context.Context, cfg Config, sel []browser.Entry) error {
	if cfg.Logf == nil {
		cfg.Logf = func(string, ...any) {}
	}
	sixHome := false
	switch {
	case len(sel) > 0 && IsSix(sel[0]) && cfg.Page == "":
		cfg.Page, sixHome = SixPage, true
	case len(sel) > 0 && IsSix(sel[0]):
		cfg.Page, sixHome = SixPageFor(cfg.Page)
	case cfg.Page == "":
		cfg.Page = DefaultPage
	}
	if cfg.Register == nil {
		cfg.Register = func(context.Context, *node.Node, *policy.Policy, []Browser) (Caps, error) { return Caps{}, nil }
	}
	r := &run{cfg: cfg, sixHome: sixHome}
	r.cfg.Emit = r.serialize(cfg.Emit)
	err := r.start(ctx, sel)
	if err != nil && ctx.Err() == nil {
		r.emit(Event{Event: Error, Message: err.Error()})
	} else {
		err = nil
	}
	r.cleanup()
	return err
}

func (r *run) serialize(emit func(Event)) func(Event) {
	if emit == nil {
		return func(Event) {}
	}
	var mu sync.Mutex
	return func(e Event) {
		mu.Lock()
		defer mu.Unlock()
		e.Schema = Schema
		if e.Time.IsZero() {
			e.Time = time.Now()
		}
		emit(e)
	}
}

func (r *run) emit(e Event) { r.cfg.Emit(e) }

func (r *run) start(ctx context.Context, sel []browser.Entry) error {
	if err := Check(sel); err != nil {
		return err
	}
	origins, err := PageOrigins(r.cfg.Page, r.cfg.Origins)
	if err != nil {
		return err
	}
	r.origins = origins
	r.allowed, _ = signal.NewOrigins(origins)
	if err := r.setupHost(ctx, sel[0]); err != nil {
		telemetry.ReportError(telemetry.Browser, reportable(sel[0], err))
		return err
	}
	for _, e := range sel[1:] {
		if err := r.setupExtra(ctx, e); err != nil {
			telemetry.ReportError(telemetry.Browser, reportable(e, err))
			return err
		}
	}
	return r.serve(ctx)
}

func (r *run) profileFor(e browser.Entry, host bool) string {
	if p := r.cfg.Profiles[e.ID]; p != "" {
		return p
	}
	if host {
		return r.cfg.Profile
	}
	return ""
}

func (r *run) launch(ctx context.Context, e browser.Entry, role, page string) (*browser.Browser, error) {
	opts := r.cfg.Browser
	opts.Origins = r.origins
	slow := r.slowReporter(e, role)
	var b *browser.Browser
	var err error
	if e.Six != nil {
		b, err = browser.LaunchSix(ctx, *e.Installed, *e.Six, browser.LaunchOptions{Options: opts, URL: page, Headless: r.cfg.Headless, Slow: slow})
	} else {
		b, err = browser.Launch(ctx, *e.Installed, browser.LaunchOptions{Options: opts, Profile: r.profileFor(e, role == RoleSeven), URL: page, Headless: r.cfg.Headless, Slow: slow})
	}
	if err != nil {
		return nil, fmt.Errorf("launch %s: %w", e.Name, err)
	}
	r.mu.Lock()
	r.launched = append(r.launched, launched{id: e.ID, b: b})
	r.mu.Unlock()
	if role == RoleSeven {
		if err := browser.SaveLast(opts, browser.Last{ID: e.ID, Profile: b.Profile}); err != nil {
			r.cfg.Logf("remember last launch: %v", err)
		}
	}
	r.emit(Event{
		Event: Launched, Browser: e.ID, Name: e.Name, Version: e.Version, Role: role, PID: b.PID,
		Profile: b.Profile, ProfileDir: b.ProfileDir, CDP: b.CDP, WebSocketURL: b.WebSocketURL,
	})
	return b, nil
}

func (r *run) slowReporter(e browser.Entry, role string) func(time.Duration) {
	return func(elapsed time.Duration) {
		r.emit(Event{Event: BrowserSlow, Browser: e.ID, Name: e.Name, Role: role, Elapsed: int(elapsed / time.Second)})
	}
}

func (r *run) setupHost(ctx context.Context, e browser.Entry) error {
	e, err := r.resolveSix(ctx, e)
	if err != nil {
		return err
	}
	br := Browser{ID: e.ID, Name: e.Name, Version: e.Version, Seven: true}
	if e.Kind == browser.KindInstalled {
		b, err := r.launch(ctx, e, RoleSeven, r.cfg.Page)
		if err != nil {
			return err
		}
		br.CDP, br.WebSocketURL, br.Launched, br.ep = b.CDP, b.WebSocketURL, true, b.Endpoint()
	} else {
		br.CDP, br.WebSocketURL, br.ep = e.Endpoint.CDP, e.Endpoint.WebSocketURL, e.Endpoint
		br.Launched = r.adopt(e.ID, br, e.Endpoint.WSOnly)
	}
	dctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	client, err := cdp.Dial(dctx, br.dial())
	if err != nil {
		return fmt.Errorf("attach to %s: %w", e.Name, err)
	}
	r.client = client
	r.browsers = append(r.browsers, br)
	r.emit(Event{Event: Attached, Browser: e.ID, Name: e.Name, Version: e.Version, Role: RoleSeven, Launched: br.Launched, CDP: br.CDP, WebSocketURL: br.WebSocketURL, Queried: br.Queried()})
	if e.Kind == browser.KindInstalled {
		return nil
	}
	opened, err := r.ensureTab(ctx)
	if err != nil {
		return err
	}
	switch {
	case IsSix(e):
		r.emit(Event{Event: ForeignBrowser, Browser: e.ID, Name: e.Name, Profile: SixLabel(e), CDP: br.CDP, OpenedTab: &opened})
	case r.foreign(e):
		r.emit(Event{Event: ForeignBrowser, Browser: e.ID, Name: e.Name, Profile: ProfileLabel(*e.Endpoint), CDP: br.CDP, OpenedTab: &opened})
	}
	return nil
}

func InstancePath(wsURL string) string {
	u, err := url.Parse(wsURL)
	if err != nil || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		return ""
	}
	id, ok := strings.CutPrefix(u.Path, "/devtools/browser/")
	if !ok || id == "" || strings.Contains(id, "/") {
		return ""
	}
	return u.Path
}

func directTarget(cdpURL, wsURL string) bool {
	u, err := url.Parse(wsURL)
	if err != nil || (u.Scheme != "ws" && u.Scheme != "wss") || u.Port() == "" {
		return false
	}
	key := browser.EndpointKey(cdpURL)
	return key != "" && browser.EndpointKey("http://"+u.Host) == key
}

func AdoptKey(cdpURL, instance string) string {
	key := browser.EndpointKey(cdpURL)
	if key == "" || instance == "" || InstancePath("ws://"+key+instance) != instance {
		return ""
	}
	return key + instance
}

func (r *run) adopt(id string, br Browser, wsOnly bool) bool {
	if wsOnly || !directTarget(br.CDP, br.WebSocketURL) {
		return false
	}
	if k := AdoptKey(br.CDP, InstancePath(br.WebSocketURL)); k == "" || !r.cfg.Adopt[k] {
		return false
	}
	r.mu.Lock()
	r.adopted = append(r.adopted, adopted{id: id, target: br.dial()})
	r.mu.Unlock()
	return true
}

func closeAdopted(ctx context.Context, target string) error {
	c, err := cdp.Dial(ctx, target)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	err = c.Call(ctx, "", "Browser.close", nil, nil)
	var refused *cdp.Error
	if err != nil && (errors.As(err, &refused) || ctx.Err() != nil) {
		return err
	}
	return nil
}

func (r *run) foreign(e browser.Entry) bool {
	if r.cfg.Chosen || e.Endpoint == nil || e.Endpoint.Profile != "" {
		return false
	}
	key := browser.EndpointKey(e.Endpoint.CDP)
	for _, raw := range r.cfg.Browser.CDPURLs {
		if browser.EndpointKey(raw) == key {
			return false
		}
	}
	return true
}

func ProfileLabel(ep browser.Endpoint) string {
	switch {
	case ep.Browser != "":
		return "default"
	case ep.UserDataDir != "":
		return filepath.Base(ep.UserDataDir)
	}
	return ""
}

func (r *run) ensureTab(ctx context.Context) (bool, error) {
	tctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if tab := r.sevenTab(tctx); tab != "" {
		return false, nil
	}
	if err := r.client.Call(tctx, "", "Target.createTarget", map[string]any{"url": r.cfg.Page}, nil); err != nil {
		var refused *cdp.Error
		if errors.As(err, &refused) {
			return false, fmt.Errorf("open %s: %w. A browser can keep seven's pages from debugging clients: open seven there yourself and link it through seven's Link a device with slicc <join-url> follow", protect.Redact(r.cfg.Page), err)
		}
		return false, fmt.Errorf("open %s: %w", protect.Redact(r.cfg.Page), err)
	}
	r.emit(Event{Event: Status, Message: "opened " + protect.Redact(r.cfg.Page) + " in a new tab"})
	return true, nil
}

func (r *run) sevenTab(ctx context.Context) string {
	targets, err := r.client.Targets(ctx)
	if err != nil {
		return ""
	}
	for _, t := range targets {
		if t.Type == "page" && r.allowed.AllowedURL(t.URL) && r.tab(t.URL) {
			return protect.Redact(t.URL)
		}
	}
	return ""
}

func (r *run) setupExtra(ctx context.Context, e browser.Entry) error {
	e, err := r.resolveSix(ctx, e)
	if err != nil {
		return err
	}
	br := Browser{ID: e.ID, Name: e.Name, Version: e.Version}
	if e.Kind == browser.KindInstalled {
		b, err := r.launch(ctx, e, RoleExtra, "")
		if err != nil {
			return err
		}
		br.CDP, br.WebSocketURL, br.Launched, br.ep = b.CDP, b.WebSocketURL, true, b.Endpoint()
	} else {
		br.CDP, br.WebSocketURL, br.ep = e.Endpoint.CDP, e.Endpoint.WebSocketURL, e.Endpoint
		br.Launched = r.adopt(e.ID, br, e.Endpoint.WSOnly)
	}
	r.browsers = append(r.browsers, br)
	r.emit(Event{Event: Attached, Browser: e.ID, Name: e.Name, Version: e.Version, Role: RoleExtra, Launched: br.Launched, CDP: br.CDP, WebSocketURL: br.WebSocketURL, Queried: br.Queried()})
	return nil
}

func (r *run) policy(ctx context.Context) (*policy.Policy, error) {
	var given []uint16
	for _, b := range r.browsers {
		p := portOf(b.CDP)
		if p == 0 {
			return nil, fmt.Errorf("browser %s: no debugging port to deny", cdp.Redact(b.CDP))
		}
		given = append(given, p)
	}
	pol := policy.Local(uint16(r.kernel)).With(r.cfg.Allow, r.cfg.Deny)
	o := r.cfg.Browser
	o.Status = func(format string, a ...any) { r.emit(Event{Event: Status, Message: fmt.Sprintf(format, a...)}) }
	if err := browser.Guard(ctx, pol, o, given, r.cfg.Expose, r.cfg.Logf); err != nil {
		return nil, err
	}
	return pol, nil
}

func portOf(raw string) uint16 {
	hp, err := browser.HostPort(raw)
	if err != nil {
		return 0
	}
	_, port, _ := net.SplitHostPort(hp)
	p, _ := strconv.ParseUint(port, 10, 16)
	return uint16(p)
}

func (r *run) serve(ctx context.Context) error {
	for {
		again, err := r.serveLink(ctx)
		if !again {
			return err
		}
	}
}

func (r *run) serveLink(ctx context.Context) (bool, error) {
	lctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	r.kernel = 0
	if r.cfg.Kernel > 0 {
		r.kernel = kernelin.Pick(r.cfg.Kernel, func(format string, a ...any) { r.emit(Event{Event: Status, Message: fmt.Sprintf(format, a...)}) })
	}
	pol, err := r.policy(lctx)
	if err != nil {
		return false, err
	}
	n := node.New(node.Config{Name: r.cfg.Name, Host: r.cfg.Name, Version: r.cfg.Version, Mode: "local", Policy: pol, Exit: true, Logf: r.cfg.Logf, Status: r.cfg.Logf})
	if r.kernel > 0 {
		n.OnHello(kernelin.Announce(r.kernel))
	}
	caps, err := r.cfg.Register(lctx, n, pol, append([]Browser(nil), r.browsers...))
	if err != nil {
		return false, err
	}
	if caps.Release != nil {
		defer caps.Release()
	}
	q := newQueue()
	unsubscribe := n.Subscribe(q.push)
	defer r.serveKernel(n)()
	pumped := make(chan struct{})
	go func() {
		defer close(pumped)
		r.pump(q, n, pol)
	}()
	next := make(chan Relink, 1)
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		select {
		case <-lctx.Done():
		case rl, ok := <-r.cfg.Relink:
			if ok {
				next <- rl
				stop(node.Bye(RelinkReason))
			}
		}
	}()
	sig := signal.NewCDP(signal.CDPOptions{
		Client:      r.client,
		Origins:     r.allowed,
		Tab:         r.tab,
		Logf:        r.cfg.Logf,
		Status:      func(format string, a ...any) { r.emit(Event{Event: Status, Message: fmt.Sprintf(format, a...)}) },
		Waiting:     func(w signal.Waiting) { r.emit(WaitingEvent(w)) },
		Framebuster: true,
	})
	r.mu.Lock()
	r.host = sig.HostTarget
	r.mu.Unlock()
	if caps.SetHostTarget != nil {
		caps.SetHostTarget(sig.HostTarget)
	}
	for _, c := range sig.Promises() {
		n.Advertise(c)
	}
	r.emit(Event{Event: Serving, Caps: n.Caps(), Policy: pol.Summary(), Compute: r.cfg.Compute})
	defer r.watchBrowsers(lctx, caps.Live, caps.Unlisted)()
	err = n.Serve(lctx, sig)
	stop(nil)
	<-watched
	unsubscribe()
	q.close()
	<-pumped
	_ = sig.Close()
	again := false
	select {
	case rl := <-next:
		if ctx.Err() == nil {
			r.cfg.Kernel, r.cfg.Compute = rl.Kernel, rl.Compute
			again = true
		}
	default:
	}
	select {
	case <-r.client.Done():
		if ctx.Err() == nil {
			if r.reattach(ctx) {
				return true, nil
			}
			r.emit(Event{Event: Status, Message: r.browsers[0].Name + " closed"})
			return false, nil
		}
	default:
	}
	if again {
		return true, nil
	}
	_ = r.client.Close()
	return false, err
}

type Caps struct {
	Release       func()
	Live          func() map[string]bool
	Unlisted      map[string]bool
	SetHostTarget func(func() string)
}

const (
	reattachFor   = 30 * time.Second
	reattachEvery = time.Second
	reattachDial  = 5 * time.Second
)

func (r *run) hostProcess() *browser.Browser {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, l := range r.launched {
		if l.id == r.browsers[0].ID {
			return l.b
		}
	}
	return nil
}

func (r *run) reattach(ctx context.Context) bool {
	host := r.browsers[0]
	target := host.dial()
	proc := r.hostProcess()
	r.cfg.Logf("cdp connection to %s ended: %v", host.Name, r.client.Err())
	r.emit(Event{Event: Status, Message: "lost the debugging connection to " + host.Name + "; reattaching"})
	deadline := time.Now().Add(reattachFor)
	for {
		if proc != nil && proc.Exited() {
			return false
		}
		dctx, cancel := context.WithTimeout(ctx, reattachDial)
		client, err := cdp.Dial(dctx, target)
		cancel()
		if err == nil {
			_ = r.client.Close()
			r.client = client
			r.emit(Event{Event: Status, Message: "reattached to " + host.Name})
			return true
		}
		r.cfg.Logf("reattach to %s: %v", host.Name, err)
		if refused(err) || ctx.Err() != nil || time.Now().After(deadline) {
			return false
		}
		t := time.NewTimer(reattachEvery)
		select {
		case <-ctx.Done():
			t.Stop()
			return false
		case <-t.C:
		}
	}
}

const browserCheck = 2 * time.Second

func (r *run) watchBrowsers(ctx context.Context, live func() map[string]bool, unlisted map[string]bool) func() {
	if live == nil {
		return func() {}
	}
	wctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		gone := map[string]bool{}
		t := time.NewTicker(browserCheck / 2)
		defer t.Stop()
		for {
			select {
			case <-wctx.Done():
				return
			case <-t.C:
			}
			r.checkBrowsers(live(), gone, unlisted)
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

func (r *run) checkBrowsers(now, gone, unlisted map[string]bool) {
	for _, b := range r.browsers {
		switch {
		case !now[b.ID] && !gone[b.ID]:
			gone[b.ID] = true
			e := Event{Event: BrowserGone, Browser: b.ID, Name: b.Name, Role: roleOf(b)}
			if unlisted[b.ID] {
				e.Reason = NoBrowserSession
			}
			r.emit(e)
		case now[b.ID] && gone[b.ID]:
			delete(gone, b.ID)
			r.emit(Event{Event: BrowserBack, Browser: b.ID, Name: b.Name, Role: roleOf(b)})
		}
	}
}

func roleOf(b Browser) string {
	if b.Seven {
		return RoleSeven
	}
	return RoleExtra
}

func (r *run) serveKernel(n *node.Node) func() {
	if r.kernel <= 0 {
		return func() {}
	}
	status := func(format string, a ...any) { r.emit(Event{Event: Status, Message: fmt.Sprintf(format, a...)}) }
	kern := kernelin.New(kernelin.Config{Port: r.kernel, Logf: r.cfg.Logf, Status: status})
	unsubscribe := n.Subscribe(func(e node.Event) {
		if e.Kind != node.EventLinked {
			return
		}
		go func() {
			kern.Add(e.Link)
			if a, ok := kern.Addr().(*net.TCPAddr); ok {
				r.emit(Event{Event: Kernel, Kernel: kernelin.URL("<port>", a.Port)})
			}
		}()
	})
	return func() {
		unsubscribe()
		_ = kern.Close()
	}
}

func (r *run) pump(q *queue, n *node.Node, pol *policy.Policy) {
	for {
		ev, ok := q.pop()
		if !ok {
			return
		}
		switch ev.Kind {
		case node.EventConnecting:
			r.emit(Event{Event: Connecting})
		case node.EventLinked:
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			tab := r.sevenTab(ctx)
			cancel()
			r.emit(Event{Event: Linked, Peer: ev.Peer.Name, Tab: tab, Caps: n.Caps(), Policy: pol.Summary()})
			if !r.deduped {
				r.deduped = true
				r.mu.Lock()
				host := r.host
				r.mu.Unlock()
				if host != nil {
					go r.closeDuplicates(host())
				}
			}
		case node.EventLinkDown:
			e := Event{Event: LinkLost, Reason: ev.Reason}
			if ev.Err != nil {
				e.Message = ev.Err.Error()
				telemetry.ReportError(telemetry.Link, ev.Err)
			}
			r.emit(e)
		case node.EventStreamOpen:
			r.emit(Event{Event: StreamOpen, Stream: ev.Stream})
		case node.EventStreamClose:
			r.emit(Event{Event: StreamDone, Stream: ev.Stream})
		case node.EventDropped:
			r.emit(Event{Event: Dropped, Stream: ev.Stream, Count: ev.Count})
		case node.EventCredential:
			r.emit(CredentialEvent(ev.Cred))
		}
	}
}

func CredentialEvent(c *node.Credential) Event {
	return Event{Event: Credential, Op: c.Op, Provider: c.Provider, LeaseID: c.LeaseID, ExpiresAt: c.ExpiresAt, By: c.By, Upstream: c.Upstream}
}

func (r *run) cleanup() {
	if r.client != nil {
		_ = r.client.Close()
	}
	r.mu.Lock()
	list := r.launched
	adopt := r.adopted
	r.launched, r.adopted = nil, nil
	r.mu.Unlock()
	if r.cfg.Keep != nil && r.cfg.Keep() {
		kept := []string{}
		for _, a := range adopt {
			kept = append(kept, a.id)
		}
		for _, l := range list {
			kept = append(kept, l.id)
		}
		r.emit(Event{Event: Closed, Kept: kept})
		return
	}
	var ids []string
	var wg sync.WaitGroup
	errs := make([]error, len(list))
	aerrs := make([]error, len(adopt))
	for i := len(list) - 1; i >= 0; i-- {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			errs[i] = list[i].b.Close(ctx)
		}(i)
	}
	for i := range adopt {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			aerrs[i] = closeAdopted(ctx, adopt[i].target)
		}(i)
	}
	wg.Wait()
	for i, a := range adopt {
		if aerrs[i] != nil {
			r.emit(Event{Event: Error, Browser: a.id, Message: aerrs[i].Error()})
			continue
		}
		ids = append(ids, a.id)
	}
	for i, l := range list {
		if errs[i] != nil {
			r.emit(Event{Event: Error, Browser: l.id, Message: errs[i].Error()})
			continue
		}
		ids = append(ids, l.id)
	}
	r.emit(Event{Event: Closed, Browsers: ids})
}

type queue struct {
	mu     sync.Mutex
	cond   *sync.Cond
	items  []node.Event
	closed bool
}

func newQueue() *queue {
	q := &queue{}
	q.cond = sync.NewCond(&q.mu)
	return q
}

func (q *queue) push(e node.Event) {
	q.mu.Lock()
	if !q.closed {
		q.items = append(q.items, e)
	}
	q.mu.Unlock()
	q.cond.Signal()
}

func (q *queue) close() {
	q.mu.Lock()
	q.closed = true
	q.mu.Unlock()
	q.cond.Broadcast()
}

func (q *queue) pop() (node.Event, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for len(q.items) == 0 && !q.closed {
		q.cond.Wait()
	}
	if len(q.items) == 0 {
		return node.Event{}, false
	}
	e := q.items[0]
	q.items = q.items[1:]
	return e, true
}

var sixPaths = []string{"/7/", "/os/"}

func SixPageFor(page string) (string, bool) {
	u, err := url.Parse(page)
	if err != nil || browser.OriginOf(page) != browser.OriginOf(SixPage) {
		return page, false
	}
	if (u.Path == "" || u.Path == "/") && u.RawQuery == "" && u.Fragment == "" {
		return SixPage, true
	}
	for _, p := range sixPaths {
		if strings.HasPrefix(u.Path, p) {
			return page, true
		}
	}
	return page, false
}

func (r *run) tabKey(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	if r.sixHome {
		return browser.OriginOf(raw)
	}
	return browser.OriginOf(raw) + u.EscapedPath()
}

func (r *run) closeDuplicates(linked string) {
	if linked == "" || r.hostProcess() == nil {
		return
	}
	client := r.client
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	targets, err := client.Targets(ctx)
	if err != nil {
		return
	}
	key := ""
	for _, t := range targets {
		if t.TargetID == linked {
			key = r.tabKey(t.URL)
		}
	}
	if key == "" {
		return
	}
	closed := 0
	for _, t := range targets {
		if t.TargetID == linked || t.Type != "page" || !r.allowed.AllowedURL(t.URL) || !r.tab(t.URL) || r.tabKey(t.URL) != key {
			continue
		}
		if signal.Probe(ctx, client, t.TargetID).Ready {
			continue
		}
		if err := client.Call(ctx, "", "Target.closeTarget", map[string]any{"targetId": t.TargetID}, nil); err != nil {
			r.cfg.Logf("close an extra seven tab: %v", err)
			continue
		}
		closed++
	}
	switch closed {
	case 0:
	case 1:
		r.emit(Event{Event: Status, Message: "closed an extra seven tab that wasn't linked; seven runs in one tab per profile"})
	default:
		r.emit(Event{Event: Status, Message: fmt.Sprintf("closed %d extra seven tabs that weren't linked; seven runs in one tab per profile", closed)})
	}
}

func (r *run) tab(raw string) bool {
	if !r.sixHome {
		return true
	}
	u, err := url.Parse(raw)
	if err != nil || browser.OriginOf(raw) != browser.OriginOf(SixPage) {
		return false
	}
	for _, p := range sixPaths {
		if strings.HasPrefix(u.Path, p) {
			return true
		}
	}
	return false
}
