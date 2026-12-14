package framebuster

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/cdp"
	"github.com/ai-ecoverse/slicc-cli/internal/protect"
)

const (
	Cap       = "framebuster"
	Attribute = "data-slicc-framebuster"
)

const (
	lookupTimeout = 2 * time.Second
	settleTimeout = 5 * time.Second
	bodyTimeout   = 30 * time.Second
	stopTimeout   = 2 * time.Second
	disableTries  = 3
	disablePause  = 250 * time.Millisecond
	maxInFlight   = 32
	reloadTimeout = 4*lookupTimeout + 2*settleTimeout
)

var (
	tabPatterns   = map[string]any{"patterns": []map[string]string{{"resourceType": "Document", "requestStage": "Response"}, {"resourceType": "Document", "requestStage": "Request"}}}
	framePatterns = map[string]any{"patterns": []map[string]string{{"requestStage": "Response"}, {"requestStage": "Request"}}}
)

type Options struct {
	Client    *cdp.Client
	Session   *cdp.Session
	MainFrame string
	Protected func(rawURL string) bool
	Seven     func(rawURL, origin string) bool
	Logf      func(format string, args ...any)
}

type Header struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type paused struct {
	RequestID           string   `json:"requestId"`
	NetworkID           string   `json:"networkId"`
	RedirectedRequestID string   `json:"redirectedRequestId"`
	FrameID             string   `json:"frameId"`
	ResourceType        string   `json:"resourceType"`
	ResponseErrorReason string   `json:"responseErrorReason"`
	ResponseStatusCode  int      `json:"responseStatusCode"`
	ResponseStatusText  string   `json:"responseStatusText"`
	ResponseHeaders     []Header `json:"responseHeaders"`
	Request             struct {
		URL     string         `json:"url"`
		Method  string         `json:"method"`
		Headers map[string]any `json:"headers"`
	} `json:"request"`
}

func (p paused) responding() bool {
	return p.ResponseStatusCode != 0 || p.ResponseErrorReason != ""
}

type targetInfo struct {
	TargetID      string `json:"targetId"`
	Type          string `json:"type"`
	URL           string `json:"url"`
	ParentFrameID string `json:"parentFrameId"`
}

type buster struct {
	o       Options
	slots   chan struct{}
	cookies chan struct{}
	wg      sync.WaitGroup
	gate    sync.Mutex
	tab     sync.Mutex

	mu       sync.Mutex
	parents  map[string]string
	urls     map[string]string
	marked   map[string]bool
	checking map[string]bool
	again    map[string]bool
	frames   map[string]*cdp.Session
	owners   map[string]string
	seen     map[string]string
	adopt    map[string]chan struct{}
	stale    map[string]bool
	asked    map[string]bool
	expect   map[string]expectation
	chains   map[string]*chain
	decided  map[string]decision
	current  map[string]string
	loaders  map[string]string
	issued   map[string]string
	framed   map[string]bool
	opened   map[string]string
	navs     map[string]string
	extras   map[string][]extra
	hops     map[string]int
	sent     map[string]int
	refixed  map[string]bool
	held     map[string]bool
	changed  chan struct{}
	checked  map[string]markCheck
	caught   uint64
	woke     chan struct{}
	armed    bool
	owed     bool
	retrying bool
	debt     int
	away     bool
	round    int
}

func Start(ctx context.Context, o Options) (wait func()) {
	if o.Logf == nil {
		o.Logf = func(string, ...any) {}
	}
	if o.Protected == nil {
		o.Protected = func(string) bool { return true }
	}
	if o.Seven == nil {
		o.Seven = func(string, string) bool { return false }
	}
	b := &buster{
		o:        o,
		slots:    make(chan struct{}, maxInFlight),
		cookies:  make(chan struct{}, maxCookiesInFlight),
		expect:   map[string]expectation{},
		chains:   map[string]*chain{},
		decided:  map[string]decision{},
		current:  map[string]string{},
		loaders:  map[string]string{},
		issued:   map[string]string{},
		framed:   map[string]bool{},
		opened:   map[string]string{},
		navs:     map[string]string{},
		extras:   map[string][]extra{},
		hops:     map[string]int{},
		sent:     map[string]int{},
		refixed:  map[string]bool{},
		held:     map[string]bool{},
		changed:  make(chan struct{}),
		checked:  map[string]markCheck{},
		parents:  map[string]string{},
		urls:     map[string]string{},
		marked:   map[string]bool{},
		checking: map[string]bool{},
		again:    map[string]bool{},
		frames:   map[string]*cdp.Session{},
		owners:   map[string]string{},
		seen:     map[string]string{},
		adopt:    map[string]chan struct{}{},
		stale:    map[string]bool{},
		asked:    map[string]bool{},
	}
	sub := o.Client.Subscribe()
	b.caught = o.Client.Seq()
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer sub.Close()
		defer b.stop()
		b.seed(ctx)
		for {
			select {
			case ev, ok := <-sub.Events():
				if !ok {
					return
				}
				b.handle(ctx, ev)
				b.catch(ev.Seq)
			case <-ctx.Done():
				return
			}
		}
	}()
	return func() { <-done }
}

func (b *buster) call(ctx context.Context, s *cdp.Session, method string, params, result any, d time.Duration) error {
	cctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	return s.Call(cctx, method, params, result)
}

func (b *buster) catch(seq uint64) {
	b.mu.Lock()
	b.caught = max(b.caught, seq)
	w := b.woke
	b.woke = nil
	b.mu.Unlock()
	if w != nil {
		close(w)
	}
}

func (b *buster) drain(ctx context.Context) {
	want := b.o.Client.Seq()
	t := time.NewTimer(lookupTimeout)
	defer t.Stop()
	for {
		b.mu.Lock()
		if b.caught >= want {
			b.mu.Unlock()
			return
		}
		if b.woke == nil {
			b.woke = make(chan struct{})
		}
		w := b.woke
		b.mu.Unlock()
		select {
		case <-w:
		case <-t.C:
			return
		case <-ctx.Done():
			return
		}
	}
}

func (b *buster) stop() {
	b.wg.Wait()
	b.mu.Lock()
	for id := range b.framed {
		b.frameLocked(id, false)
	}
	b.mu.Unlock()
	b.mu.Lock()
	armed, owed := b.armed, b.owed
	b.mu.Unlock()
	switch {
	case armed:
		b.disarm(context.Background(), true)
	case owed:
		b.release(context.Background(), 1, disableTries)
	}
}

func (b *buster) seed(ctx context.Context) {
	var tree struct {
		FrameTree json.RawMessage `json:"frameTree"`
	}
	if err := b.call(ctx, b.o.Session, "Page.getFrameTree", nil, &tree, lookupTimeout); err == nil {
		b.mu.Lock()
		b.walk(tree.FrameTree, "")
		b.mu.Unlock()
	}
	var res struct {
		TargetInfos []targetInfo `json:"targetInfos"`
	}
	cctx, cancel := context.WithTimeout(ctx, lookupTimeout)
	err := b.o.Client.Call(cctx, "", "Target.getTargets", nil, &res)
	cancel()
	if err == nil {
		for _, t := range res.TargetInfos {
			b.target(t)
		}
	}
	b.mu.Lock()
	var children []string
	for id, parent := range b.parents {
		if parent == b.o.MainFrame {
			children = append(children, id)
		}
	}
	b.mu.Unlock()
	slices.Sort(children)
	for _, id := range children {
		b.schedule(ctx, id)
	}
}

func (b *buster) walk(raw json.RawMessage, parent string) {
	var node struct {
		Frame struct {
			ID             string `json:"id"`
			URL            string `json:"url"`
			UnreachableURL string `json:"unreachableUrl"`
		} `json:"frame"`
		ChildFrames []json.RawMessage `json:"childFrames"`
	}
	if json.Unmarshal(raw, &node) != nil || node.Frame.ID == "" {
		return
	}
	if parent != "" {
		b.parents[node.Frame.ID] = parent
		if u := pick(node.Frame.URL, node.Frame.UnreachableURL); u != "" {
			b.urls[node.Frame.ID] = u
		}
	}
	for _, c := range node.ChildFrames {
		b.walk(c, node.Frame.ID)
	}
}

func pick(u, unreachable string) string {
	switch {
	case Web(u):
		return u
	case Web(unreachable):
		return unreachable
	}
	return ""
}

func (b *buster) handle(ctx context.Context, ev cdp.Event) {
	if ev.SessionID == "" {
		switch ev.Method {
		case "Target.targetCreated", "Target.targetInfoChanged":
			var p struct {
				TargetInfo targetInfo `json:"targetInfo"`
			}
			if json.Unmarshal(ev.Params, &p) == nil && b.target(p.TargetInfo) {
				b.hurry(ctx, p.TargetInfo.TargetID)
				b.schedule(ctx, p.TargetInfo.TargetID)
			}
		case "Target.targetDestroyed":
			var p struct {
				TargetID string `json:"targetId"`
			}
			if json.Unmarshal(ev.Params, &p) == nil && b.forgetTarget(p.TargetID) {
				b.schedule(ctx, p.TargetID)
			}
		case "Target.detachedFromTarget":
			var p struct {
				SessionID string `json:"sessionId"`
			}
			if json.Unmarshal(ev.Params, &p) == nil {
				b.forgetSession(p.SessionID)
			}
		}
		return
	}
	if ev.SessionID == b.o.Session.ID {
		b.page(ctx, ev)
		return
	}
	b.mu.Lock()
	s, own := b.frames[ev.SessionID], b.owners[ev.SessionID]
	b.mu.Unlock()
	switch {
	case s == nil:
	case ev.Method == "Fetch.requestPaused":
		b.paused(ctx, s, own, ev.Params)
	default:
		b.frameEvent(ev, own)
	}
}

func (b *buster) page(ctx context.Context, ev cdp.Event) {
	switch ev.Method {
	case "Page.frameAttached":
		var p struct {
			FrameID       string `json:"frameId"`
			ParentFrameID string `json:"parentFrameId"`
		}
		if json.Unmarshal(ev.Params, &p) != nil || p.FrameID == "" {
			return
		}
		b.mu.Lock()
		b.parents[p.FrameID] = p.ParentFrameID
		b.mu.Unlock()
		if p.ParentFrameID == b.o.MainFrame {
			b.schedule(ctx, p.FrameID)
		}
	case "Page.frameDetached":
		var p struct {
			FrameID string `json:"frameId"`
			Reason  string `json:"reason"`
		}
		if json.Unmarshal(ev.Params, &p) != nil || p.FrameID == "" || p.Reason == "swap" {
			return
		}
		b.mu.Lock()
		delete(b.parents, p.FrameID)
		delete(b.urls, p.FrameID)
		delete(b.stale, p.FrameID)
		delete(b.asked, p.FrameID)
		delete(b.current, p.FrameID)
		delete(b.expect, p.FrameID)
		b.frameLocked(p.FrameID, false)
		was := b.marked[p.FrameID]
		delete(b.marked, p.FrameID)
		b.mu.Unlock()
		if was {
			b.schedule(ctx, p.FrameID)
		}
	case "Page.frameNavigated":
		b.navigated(ctx, ev)
	case "Page.frameRequestedNavigation", "Page.frameStartedNavigating":
		var p struct {
			FrameID string `json:"frameId"`
			URL     string `json:"url"`
		}
		if json.Unmarshal(ev.Params, &p) != nil || p.FrameID == "" {
			return
		}
		b.mu.Lock()
		child := b.parents[p.FrameID] == b.o.MainFrame
		if child && p.URL != "" {
			b.urls[p.FrameID] = p.URL
			b.asked[p.FrameID] = true
			if ev.Method == "Page.frameRequestedNavigation" {
				b.expectLocked(p.FrameID, p.URL)
			}
		}
		delete(b.stale, p.FrameID)
		b.mu.Unlock()
		if child {
			b.schedule(ctx, p.FrameID)
		}
	case "Page.navigatedWithinDocument":
		var p struct {
			FrameID string `json:"frameId"`
		}
		if json.Unmarshal(ev.Params, &p) == nil && p.FrameID == b.o.MainFrame {
			b.schedule(ctx, p.FrameID)
		}
	case "Fetch.requestPaused":
		b.paused(ctx, b.o.Session, "", ev.Params)
	case "Network.requestWillBeSent", "Network.responseReceivedExtraInfo", "Network.requestWillBeSentExtraInfo":
		b.tabNetwork(ev)
	}
}

func (b *buster) target(t targetInfo) bool {
	if t.Type != "iframe" || t.TargetID == "" || t.ParentFrameID != b.o.MainFrame {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.parents[t.TargetID] = t.ParentFrameID
	if b.seen[t.TargetID] == t.URL {
		return false
	}
	b.seen[t.TargetID] = t.URL
	switch {
	case b.asked[t.TargetID]:
		delete(b.asked, t.TargetID)
	case Web(t.URL):
		b.urls[t.TargetID] = t.URL
	}
	return true
}

func (b *buster) schedule(ctx context.Context, frameID string) {
	if ctx.Err() != nil {
		return
	}
	b.mu.Lock()
	if b.checking[frameID] {
		b.again[frameID] = true
		b.mu.Unlock()
		return
	}
	b.checking[frameID] = true
	b.mu.Unlock()
	b.wg.Add(1)
	go func() {
		defer b.wg.Done()
		for {
			b.check(ctx, frameID)
			b.mu.Lock()
			if !b.again[frameID] || ctx.Err() != nil {
				delete(b.checking, frameID)
				delete(b.again, frameID)
				b.mu.Unlock()
				return
			}
			delete(b.again, frameID)
			b.mu.Unlock()
		}
	}()
}

func (b *buster) check(ctx context.Context, frameID string) {
	if frameID == b.o.MainFrame {
		away := !b.seven(ctx)
		b.mu.Lock()
		b.away = away
		b.mu.Unlock()
		b.sync(ctx, "")
		return
	}
	b.mu.Lock()
	parent, live := b.parents[frameID]
	_, oop := b.seen[frameID]
	late := oop && !b.marked[frameID]
	b.mu.Unlock()
	ok, src := false, ""
	if live && parent == b.o.MainFrame {
		ok, src = b.owner(ctx, frameID)
	}
	b.mu.Lock()
	_, live = b.parents[frameID]
	b.frameLocked(frameID, ok && live)
	if ok && live {
		if _, due := b.stale[frameID]; late && !due && b.armed && !b.away && !b.attached(frameID) {
			b.stale[frameID] = false
		}
		b.marked[frameID] = true
		if b.urls[frameID] == "" && Web(src) {
			b.urls[frameID] = src
		}
	} else {
		delete(b.marked, frameID)
		delete(b.stale, frameID)
	}
	b.mu.Unlock()
	b.sync(ctx, frameID)
	if ok && live {
		b.cover(ctx, frameID)
		return
	}
	b.uncover(ctx, frameID)
}

func (b *buster) sync(ctx context.Context, trigger string) {
	b.gate.Lock()
	first := b.reconcile(ctx, trigger)
	b.gate.Unlock()
	round, due := b.due(first, trigger)
	if len(due) == 0 {
		return
	}
	rctx, cancel := context.WithTimeout(ctx, reloadTimeout)
	defer cancel()
	slots := make(chan struct{}, maxInFlight)
	var wg sync.WaitGroup
	for _, id := range due {
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case slots <- struct{}{}:
			case <-rctx.Done():
				return
			}
			defer func() { <-slots }()
			b.reload(rctx, round, id, id == first)
		}()
	}
	wg.Wait()
}

func (b *buster) due(first, trigger string) (int, []string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.armed || b.away {
		return 0, nil
	}
	var ids []string
	if first != "" {
		b.stale[first] = true
		ids = append(ids, first)
	}
	for id, claimed := range b.stale {
		if !claimed && b.marked[id] && (first != "" || id == trigger) {
			b.stale[id] = true
			ids = append(ids, id)
		}
	}
	return b.round, ids
}

func (b *buster) reconcile(ctx context.Context, trigger string) string {
	b.mu.Lock()
	armed, owed, keep := b.armed, b.owed, len(b.marked) > 0 && !b.away
	first := ""
	if !armed && keep {
		first = b.candidateLocked(trigger)
	}
	b.mu.Unlock()
	switch {
	case armed && !keep:
		b.disarm(ctx, false)
		return ""
	case first == "":
		if owed {
			b.owe(ctx, nil, false)
		}
		return ""
	}
	if !b.seven(ctx) {
		b.mu.Lock()
		b.away = true
		b.mu.Unlock()
		if owed {
			b.owe(ctx, nil, false)
		}
		return ""
	}
	if !b.arm(ctx) {
		return ""
	}
	b.mu.Lock()
	frames := make([]string, 0, len(b.marked))
	for id := range b.marked {
		frames = append(frames, id)
	}
	b.mu.Unlock()
	for _, id := range frames {
		b.cover(ctx, id)
	}
	return first
}

func (b *buster) candidateLocked(trigger string) string {
	if b.marked[trigger] && b.fit(b.urls[trigger]) {
		return trigger
	}
	ids := make([]string, 0, len(b.marked))
	for id := range b.marked {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		if b.fit(b.urls[id]) {
			return id
		}
	}
	return ""
}

func (b *buster) fit(u string) bool {
	return Web(u) && !b.o.Protected(u)
}

func (b *buster) arm(ctx context.Context) bool {
	b.mu.Lock()
	b.armed = true
	b.round++
	b.mu.Unlock()
	b.tab.Lock()
	err := b.call(ctx, b.o.Session, "Fetch.enable", tabPatterns, nil, lookupTimeout)
	if err == nil {
		b.mu.Lock()
		b.owed = false
		b.stale = map[string]bool{}
		for id, parent := range b.parents {
			if parent == b.o.MainFrame && (b.marked[id] || b.checking[id]) {
				b.stale[id] = false
			}
		}
		b.mu.Unlock()
		b.tab.Unlock()
		_ = b.call(ctx, b.o.Session, "Network.enable", map[string]any{"maxTotalBufferSize": 0, "maxResourceBufferSize": 0, "maxPostDataSize": 0}, nil, lookupTimeout)
		b.o.Logf("framebuster: a marked frame is in the seven tab; pausing its document responses")
		return true
	}
	b.tab.Unlock()
	b.o.Logf("framebuster: Fetch.enable on the seven tab: %v", err)
	b.mu.Lock()
	b.armed = false
	b.owed = true
	b.debt++
	b.round++
	b.mu.Unlock()
	b.owe(ctx, nil, false)
	return false
}

func (b *buster) owe(ctx context.Context, frames []*cdp.Session, disarmed bool) {
	b.mu.Lock()
	run := b.owed && !b.retrying
	debt := b.debt
	if run {
		b.retrying = true
	}
	b.mu.Unlock()
	if !run && len(frames) == 0 {
		return
	}
	b.wg.Add(1)
	go func() {
		defer b.wg.Done()
		if !run {
			b.drop(ctx, frames)
			return
		}
		done := b.release(ctx, 1, 1)
		b.mu.Lock()
		quiet := !b.armed
		b.mu.Unlock()
		if done && disarmed && quiet {
			b.o.Logf("framebuster: no marked frame is left in the seven tab; its document responses go through unpaused")
		}
		b.drop(ctx, frames)
		if !done {
			b.release(ctx, 2, disableTries)
		}
		for {
			b.mu.Lock()
			if !b.owed || b.debt == debt || ctx.Err() != nil {
				b.retrying = false
				b.mu.Unlock()
				return
			}
			debt = b.debt
			b.mu.Unlock()
			b.release(ctx, 1, disableTries)
		}
	}()
}

func (b *buster) release(ctx context.Context, from, to int) bool {
	for try := from; try <= to; try++ {
		if try > 1 {
			time.Sleep(disablePause)
		}
		if done, err := b.disable(ctx, try); done {
			return err == nil
		}
	}
	return false
}

func (b *buster) disable(ctx context.Context, try int) (bool, error) {
	b.tab.Lock()
	defer b.tab.Unlock()
	b.mu.Lock()
	owed := b.owed
	b.mu.Unlock()
	if !owed {
		return true, nil
	}
	err := b.call(context.WithoutCancel(ctx), b.o.Session, "Fetch.disable", nil, nil, stopTimeout)
	var ce *cdp.Error
	gone := err != nil && (b.o.Client.Err() != nil || errors.As(err, &ce) && ce.Code == -32001)
	if err == nil || gone {
		b.mu.Lock()
		b.owed = false
		b.mu.Unlock()
		if gone {
			b.o.Logf("framebuster: the seven tab's session is gone, and its Fetch interception with it")
		}
		return true, err
	}
	b.o.Logf("framebuster: Fetch.disable on the seven tab (try %d of %d): %v", try, disableTries, err)
	return false, err
}

func (b *buster) disarm(ctx context.Context, wait bool) {
	b.mu.Lock()
	b.armed = false
	b.owed = true
	b.debt++
	b.round++
	b.stale = map[string]bool{}
	frames := make([]*cdp.Session, 0, len(b.frames))
	for _, s := range b.frames {
		frames = append(frames, s)
	}
	b.frames = map[string]*cdp.Session{}
	b.owners = map[string]string{}
	b.mu.Unlock()
	if !wait {
		b.owe(ctx, frames, true)
		return
	}
	if b.release(ctx, 1, disableTries) {
		b.o.Logf("framebuster: no marked frame is left in the seven tab; its document responses go through unpaused")
	}
	b.drop(ctx, frames)
}

func (b *buster) uncover(ctx context.Context, frameID string) {
	b.mu.Lock()
	var frames []*cdp.Session
	for id, own := range b.owners {
		if own == frameID {
			frames = append(frames, b.frames[id])
			delete(b.frames, id)
			delete(b.owners, id)
		}
	}
	b.mu.Unlock()
	b.drop(ctx, frames)
}

func (b *buster) drop(ctx context.Context, frames []*cdp.Session) {
	bg := context.WithoutCancel(ctx)
	for _, s := range frames {
		_ = b.call(bg, s, "Fetch.disable", nil, nil, stopTimeout)
		dctx, cancel := context.WithTimeout(bg, stopTimeout)
		_ = s.Detach(dctx)
		cancel()
	}
}

func (b *buster) info(ctx context.Context, targetID string) (targetInfo, bool) {
	var res struct {
		TargetInfo targetInfo `json:"targetInfo"`
	}
	cctx, cancel := context.WithTimeout(ctx, lookupTimeout)
	defer cancel()
	if err := b.o.Client.Call(cctx, "", "Target.getTargetInfo", map[string]any{"targetId": targetID}, &res); err != nil || res.TargetInfo.Type != "iframe" {
		return targetInfo{}, false
	}
	return res.TargetInfo, true
}

func (b *buster) sessionLocked(frameID string) *cdp.Session {
	for id, own := range b.owners {
		if own == frameID {
			return b.frames[id]
		}
	}
	return nil
}

func (b *buster) reload(ctx context.Context, round int, frameID string, first bool) {
	t, oop := b.info(ctx, frameID)
	if oop {
		b.cover(ctx, frameID)
	}
	b.drain(ctx)
	b.mu.Lock()
	u := b.urls[frameID]
	b.mu.Unlock()
	if u == "" && oop {
		u = t.URL
	}
	b.mu.Lock()
	s := b.sessionLocked(frameID)
	tab := s == nil
	if tab {
		s = b.o.Session
	}
	if !b.armed || b.round != round || b.away || !b.marked[frameID] {
		b.mu.Unlock()
		return
	}
	_, due := b.stale[frameID]
	delete(b.stale, frameID)
	b.mu.Unlock()
	if !b.fit(u) || !first && !due {
		return
	}
	b.mu.Lock()
	b.expectLocked(frameID, u)
	fixed := b.refixed[frameID]
	b.mu.Unlock()
	var nav struct {
		LoaderID string `json:"loaderId"`
	}
	err := b.call(ctx, s, "Page.navigate", map[string]any{"frameId": frameID, "url": u}, &nav, settleTimeout)
	if err != nil && ctx.Err() == nil && !errors.Is(err, context.DeadlineExceeded) {
		b.o.Logf("framebuster: reload a marked frame: %v", err)
		return
	}
	b.o.Logf("framebuster: reloaded %s once in a marked frame, so its document is paused", protect.Redact(u))
	if tab && err == nil && nav.LoaderID != "" {
		b.follow(ctx, round, frameID, u, nav.LoaderID, fixed)
	}
}

func (b *buster) follow(ctx context.Context, round int, frameID, u, loader string, fixed bool) {
	b.drain(ctx)
	b.mu.Lock()
	paused := b.held[loader]
	b.mu.Unlock()
	if paused || ctx.Err() != nil {
		return
	}
	if t, ok := b.info(ctx, frameID); !ok || t.ParentFrameID != b.o.MainFrame {
		return
	}
	b.cover(ctx, frameID)
	b.mu.Lock()
	s := b.sessionLocked(frameID)
	again := s != nil && b.armed && b.round == round && !b.away && b.marked[frameID] && !b.held[loader] && b.refixed[frameID] == fixed
	if again {
		b.expectLocked(frameID, u)
	}
	b.mu.Unlock()
	if !again {
		return
	}
	err := b.call(ctx, s, "Page.navigate", map[string]any{"frameId": frameID, "url": u}, nil, settleTimeout)
	if err != nil && ctx.Err() == nil && !errors.Is(err, context.DeadlineExceeded) {
		b.o.Logf("framebuster: reload a marked frame on its own iframe target: %v", err)
		return
	}
	b.o.Logf("framebuster: reloaded %s once more on its own iframe target, as the frame left the seven tab's process before the reload reached it", protect.Redact(u))
}

func (b *buster) paused(ctx context.Context, s *cdp.Session, own string, raw json.RawMessage) {
	var p paused
	if json.Unmarshal(raw, &p) != nil || p.RequestID == "" {
		var id struct {
			RequestID string `json:"requestId"`
		}
		if json.Unmarshal(raw, &id) == nil && id.RequestID != "" {
			b.wg.Add(1)
			go func() {
				defer b.wg.Done()
				b.pass(ctx, s, id.RequestID)
			}()
		}
		return
	}
	if p.FrameID != "" && p.ResourceType == "Document" {
		b.mu.Lock()
		delete(b.stale, p.FrameID)
		if p.NetworkID != "" {
			bounded(b.held)
			b.held[p.NetworkID] = true
		}
		b.mu.Unlock()
	}
	if !p.responding() || p.ResourceType != "Document" {
		b.cookie(ctx, s, own, p)
		return
	}
	select {
	case b.slots <- struct{}{}:
	default:
		b.o.Logf("framebuster: too many document responses in flight; passing one through unchanged")
		b.wg.Add(1)
		go func() {
			defer b.wg.Done()
			b.pass(ctx, s, p.RequestID)
		}()
		return
	}
	b.wg.Add(1)
	go func() {
		defer b.wg.Done()
		defer func() { <-b.slots }()
		b.store(ctx, s, p)
		b.settle(ctx, s, own, p)
	}()
}

func (b *buster) pass(ctx context.Context, s *cdp.Session, id string) {
	if err := b.call(ctx, s, "Fetch.continueRequest", map[string]any{"requestId": id}, nil, settleTimeout); err != nil && ctx.Err() == nil {
		b.o.Logf("framebuster: continue a document response: %v", err)
	}
}

func (b *buster) refuse(ctx context.Context, s *cdp.Session, id string) {
	if err := b.call(ctx, s, "Fetch.failRequest", map[string]any{"requestId": id, "errorReason": "BlockedByResponse"}, nil, settleTimeout); err != nil && ctx.Err() == nil {
		b.o.Logf("framebuster: fail a framebuster frame's document: %v", err)
	}
}

func (b *buster) settle(ctx context.Context, s *cdp.Session, own string, p paused) {
	dctx, cancel := context.WithTimeout(ctx, settleTimeout)
	ok, embedder := b.eligible(dctx, own, p)
	cancel()
	if !ok {
		b.pass(ctx, s, p.RequestID)
		return
	}
	var body struct {
		Body          string `json:"body"`
		Base64Encoded bool   `json:"base64Encoded"`
	}
	if err := b.call(ctx, s, "Fetch.getResponseBody", map[string]any{"requestId": p.RequestID}, &body, bodyTimeout); err != nil {
		b.o.Logf("framebuster: read a framebuster frame's document: %v", err)
		b.refuse(ctx, s, p.RequestID)
		return
	}
	data := body.Body
	if !body.Base64Encoded {
		data = base64.StdEncoding.EncodeToString([]byte(body.Body))
	}
	params := map[string]any{"requestId": p.RequestID, "responseCode": p.ResponseStatusCode, "responseHeaders": Isolate(Lift(p.ResponseHeaders), embedder), "body": data}
	if p.ResponseStatusText != "" {
		params["responsePhrase"] = p.ResponseStatusText
	}
	if err := b.call(ctx, s, "Fetch.fulfillRequest", params, nil, bodyTimeout); err != nil {
		b.o.Logf("framebuster: fulfill a framebuster frame's document: %v", err)
		b.refuse(ctx, s, p.RequestID)
		return
	}
	b.o.Logf("framebuster: lifted the framing headers of %s in a framebuster frame", protect.Redact(p.Request.URL))
}

func (b *buster) eligible(ctx context.Context, own string, p paused) (bool, string) {
	b.mu.Lock()
	armed := b.armed
	b.mu.Unlock()
	switch {
	case !armed:
		return false, ""
	case p.ResourceType != "Document", p.ResponseErrorReason != "", p.ResponseStatusCode < 200, p.FrameID == "", p.FrameID == b.o.MainFrame:
		return false, ""
	case own != "" && p.FrameID != own:
		return false, ""
	case p.ResponseStatusCode >= 300 && p.ResponseStatusCode < 400:
		return false, ""
	case !Web(p.Request.URL) || b.o.Protected(p.Request.URL):
		return false, ""
	case !Refuses(p.ResponseHeaders) && embeds(p.ResponseHeaders) && shares(p.ResponseHeaders):
		return false, ""
	}
	if !b.seven(ctx) || !b.framebuster(ctx, p.FrameID) {
		return false, ""
	}
	embedder := b.embedder(ctx)
	if !Refuses(p.ResponseHeaders) && !Isolates(p.ResponseHeaders, embedder) {
		return false, ""
	}
	return true, embedder
}

func (b *buster) embedder(ctx context.Context) string {
	var res struct {
		Status struct {
			COEP struct {
				Value string `json:"value"`
			} `json:"coep"`
		} `json:"status"`
	}
	if err := b.call(ctx, b.o.Session, "Network.getSecurityIsolationStatus", map[string]any{"frameId": b.o.MainFrame}, &res, lookupTimeout); err != nil {
		b.o.Logf("framebuster: read the seven tab's embedder policy: %v", err)
		return RequireCorp
	}
	switch res.Status.COEP.Value {
	case "RequireCorp":
		return RequireCorp
	case "Credentialless":
		return Credentialless
	}
	return ""
}

func (b *buster) seven(ctx context.Context) bool {
	var tree struct {
		FrameTree struct {
			Frame struct {
				ID             string `json:"id"`
				URL            string `json:"url"`
				SecurityOrigin string `json:"securityOrigin"`
			} `json:"frame"`
		} `json:"frameTree"`
	}
	if err := b.call(ctx, b.o.Session, "Page.getFrameTree", nil, &tree, lookupTimeout); err != nil {
		return false
	}
	f := tree.FrameTree.Frame
	return f.ID == b.o.MainFrame && b.o.Seven(f.URL, f.SecurityOrigin)
}

func Web(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return false
	}
	s := strings.ToLower(u.Scheme)
	return s == "http" || s == "https"
}

func (b *buster) framebuster(ctx context.Context, frameID string) bool {
	if b.parent(ctx, frameID) != b.o.MainFrame {
		return false
	}
	ok, _ := b.owner(ctx, frameID)
	return ok
}

func (b *buster) parent(ctx context.Context, frameID string) string {
	b.mu.Lock()
	parent, ok := b.parents[frameID]
	b.mu.Unlock()
	if ok {
		return parent
	}
	t, ok := b.info(ctx, frameID)
	if !ok {
		return ""
	}
	return t.ParentFrameID
}

func (b *buster) owner(ctx context.Context, frameID string) (bool, string) {
	var owner struct {
		BackendNodeID int `json:"backendNodeId"`
	}
	if err := b.call(ctx, b.o.Session, "DOM.getFrameOwner", map[string]any{"frameId": frameID}, &owner, lookupTimeout); err != nil || owner.BackendNodeID == 0 {
		return false, ""
	}
	var node struct {
		Node struct {
			NodeName   string   `json:"nodeName"`
			FrameID    string   `json:"frameId"`
			BaseURL    string   `json:"baseURL"`
			Attributes []string `json:"attributes"`
		} `json:"node"`
	}
	if err := b.call(ctx, b.o.Session, "DOM.describeNode", map[string]any{"backendNodeId": owner.BackendNodeID}, &node, lookupTimeout); err != nil {
		return false, ""
	}
	if !strings.EqualFold(node.Node.NodeName, "iframe") || node.Node.FrameID != "" && node.Node.FrameID != frameID {
		return false, ""
	}
	marked, src := false, ""
	for i := 0; i+1 < len(node.Node.Attributes); i += 2 {
		switch {
		case strings.EqualFold(node.Node.Attributes[i], Attribute):
			marked = true
		case strings.EqualFold(node.Node.Attributes[i], "src"):
			src = resolve(node.Node.BaseURL, node.Node.Attributes[i+1])
		}
	}
	return marked, src
}

func resolve(base, ref string) string {
	r, err := url.Parse(strings.TrimSpace(ref))
	if err != nil || ref == "" {
		return ""
	}
	if b, err := url.Parse(base); err == nil && base != "" {
		return b.ResolveReference(r).String()
	}
	return r.String()
}

func (b *buster) cover(ctx context.Context, frameID string) {
	b.mu.Lock()
	if busy := b.adopt[frameID]; busy != nil {
		b.mu.Unlock()
		select {
		case <-busy:
		case <-ctx.Done():
		}
		return
	}
	if !b.armed || !b.marked[frameID] || b.attached(frameID) {
		b.mu.Unlock()
		return
	}
	done := make(chan struct{})
	b.adopt[frameID] = done
	round := b.round
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		delete(b.adopt, frameID)
		b.mu.Unlock()
		close(done)
	}()
	if t, ok := b.info(ctx, frameID); !ok || t.ParentFrameID != b.o.MainFrame {
		return
	}
	b.attach(ctx, frameID, round)
}

func (b *buster) attached(targetID string) bool {
	for _, own := range b.owners {
		if own == targetID {
			return true
		}
	}
	return false
}

func (b *buster) attach(ctx context.Context, targetID string, round int) {
	actx, cancel := context.WithTimeout(ctx, lookupTimeout)
	s, err := b.o.Client.Attach(actx, targetID)
	cancel()
	if err != nil {
		b.o.Logf("framebuster: attach to a framebuster frame: %v", err)
		return
	}
	b.mu.Lock()
	b.frames[s.ID] = s
	b.owners[s.ID] = targetID
	b.mu.Unlock()
	err = b.call(ctx, s, "Fetch.enable", framePatterns, nil, lookupTimeout)
	b.mu.Lock()
	current := b.armed && b.round == round && b.frames[s.ID] != nil && b.marked[targetID]
	b.mu.Unlock()
	if err == nil && current && ctx.Err() == nil {
		b.watch(ctx, s, targetID)
		return
	}
	if err != nil {
		b.o.Logf("framebuster: Fetch.enable on a framebuster frame: %v", err)
	}
	b.forgetSession(s.ID)
	dctx, dcancel := context.WithTimeout(context.WithoutCancel(ctx), stopTimeout)
	_ = s.Call(dctx, "Fetch.disable", nil, nil)
	_ = s.Detach(dctx)
	dcancel()
}

func (b *buster) forgetSession(id string) {
	b.mu.Lock()
	delete(b.frames, id)
	delete(b.owners, id)
	b.mu.Unlock()
}

func (b *buster) forgetTarget(targetID string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.seen, targetID)
	for id, own := range b.owners {
		if own == targetID {
			delete(b.frames, id)
			delete(b.owners, id)
		}
	}
	return b.marked[targetID]
}

func Refuses(headers []Header) bool {
	for _, h := range headers {
		switch strings.ToLower(h.Name) {
		case "x-frame-options":
			return true
		case "content-security-policy":
			if _, changed := LiftPolicy(h.Value); changed {
				return true
			}
		}
	}
	return false
}

var dropped = []string{"x-frame-options", "content-encoding", "content-length", "transfer-encoding"}

func Lift(headers []Header) []Header {
	out := make([]Header, 0, len(headers))
	for _, h := range headers {
		name := strings.ToLower(h.Name)
		if slices.Contains(dropped, name) {
			continue
		}
		if name == "content-security-policy" || name == "content-security-policy-report-only" {
			v, _ := LiftPolicy(h.Value)
			if v == "" {
				continue
			}
			h.Value = v
		}
		out = append(out, h)
	}
	return out
}

func LiftPolicy(value string) (string, bool) {
	changed := false
	var kept []string
	for _, line := range strings.Split(value, "\n") {
		for _, policy := range strings.Split(line, ",") {
			var directives []string
			for _, d := range strings.Split(policy, ";") {
				d = strings.Trim(d, " \t\r")
				if d == "" {
					continue
				}
				name, _, _ := strings.Cut(strings.ReplaceAll(d, "\t", " "), " ")
				if strings.EqualFold(name, "frame-ancestors") {
					changed = true
					continue
				}
				directives = append(directives, d)
			}
			if len(directives) > 0 {
				kept = append(kept, strings.Join(directives, "; "))
			}
		}
	}
	if !changed {
		return value, false
	}
	return strings.Join(kept, ", "), true
}

const (
	RequireCorp    = "require-corp"
	Credentialless = "credentialless"
)

func policy(headers []Header, name string) (string, bool) {
	value, n := "", 0
	for _, h := range headers {
		if strings.EqualFold(h.Name, name) {
			value = h.Value
			n++
		}
	}
	if n != 1 {
		return "", false
	}
	return strings.Trim(value, " \t"), true
}

func embeds(headers []Header) bool {
	v, ok := policy(headers, "cross-origin-embedder-policy")
	if !ok {
		return false
	}
	token, ok := Item(v)
	return ok && (token == RequireCorp || token == Credentialless)
}

func shares(headers []Header) bool {
	v, ok := policy(headers, "cross-origin-resource-policy")
	return ok && v == "cross-origin"
}

const (
	digits = "0123456789"
	lower  = "abcdefghijklmnopqrstuvwxyz"
	alpha  = lower + "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
)

func Item(value string) (string, bool) {
	p := strings.TrimLeft(value, " ")
	if p == "" || !strings.ContainsRune(alpha+"*", rune(p[0])) {
		return "", false
	}
	n := run(p, 1, tchars)
	token, p := p[:n], p[n:]
	for strings.HasPrefix(p, ";") {
		p = strings.TrimLeft(p[1:], " ")
		if p == "" || !strings.ContainsRune(lower+"*", rune(p[0])) {
			return "", false
		}
		p = p[run(p, 1, lower+digits+"_-.*"):]
		if strings.HasPrefix(p, "=") {
			rest, ok := bare(p[1:])
			if !ok {
				return "", false
			}
			p = rest
		}
	}
	if strings.TrimLeft(p, " ") != "" {
		return "", false
	}
	return token, true
}

func run(s string, from int, set string) int {
	i := from
	for i < len(s) && strings.IndexByte(set, s[i]) >= 0 {
		i++
	}
	return i
}

const tchars = digits + alpha + "!#$%&'*+-.^_`|~:/"

func bare(p string) (string, bool) {
	if p == "" {
		return "", false
	}
	switch c := p[0]; {
	case c == '"':
		return quoted(p)
	case c == ':':
		return binary(p)
	case c == '?':
		if len(p) < 2 || p[1] != '0' && p[1] != '1' {
			return "", false
		}
		return p[2:], true
	case c == '-' || c >= '0' && c <= '9':
		return number(strings.TrimPrefix(p, "-"))
	case strings.IndexByte(alpha+"*", c) >= 0:
		return p[run(p, 1, tchars):], true
	}
	return "", false
}

func quoted(p string) (string, bool) {
	for i := 1; i < len(p); i++ {
		switch {
		case p[i] < 0x20 || p[i] > 0x7e:
			return "", false
		case p[i] == '\\':
			if i+1 == len(p) || p[i+1] != '"' && p[i+1] != '\\' {
				return "", false
			}
			i++
		case p[i] == '"':
			return p[i+1:], true
		}
	}
	return "", false
}

func binary(p string) (string, bool) {
	end := strings.IndexByte(p[1:], ':')
	if end < 0 {
		return "", false
	}
	enc := p[1 : 1+end]
	if run(enc, 0, alpha+digits+"+/=") != len(enc) {
		return "", false
	}
	if _, err := base64.StdEncoding.DecodeString(enc); err != nil {
		if _, err := base64.RawStdEncoding.DecodeString(enc); err != nil {
			return "", false
		}
	}
	return p[end+2:], true
}

func number(q string) (string, bool) {
	whole := run(q, 0, digits)
	switch {
	case whole == 0:
		return "", false
	case whole < len(q) && q[whole] == '.':
		frac := run(q, whole+1, digits) - whole - 1
		if whole > 12 || frac < 1 || frac > 3 {
			return "", false
		}
		return q[whole+1+frac:], true
	case whole > 15:
		return "", false
	}
	return q[whole:], true
}

func Isolates(headers []Header, embedder string) bool {
	return embedder != "" && (!embeds(headers) || !shares(headers))
}

func Isolate(headers []Header, embedder string) []Header {
	if embedder == "" {
		return headers
	}
	coep, corp := embeds(headers), shares(headers)
	out := make([]Header, 0, len(headers)+2)
	for _, h := range headers {
		switch strings.ToLower(h.Name) {
		case "cross-origin-embedder-policy":
			if !coep {
				continue
			}
		case "cross-origin-resource-policy":
			if !corp {
				continue
			}
		}
		out = append(out, h)
	}
	if !coep {
		out = append(out, Header{Name: "Cross-Origin-Embedder-Policy", Value: Credentialless})
	}
	if !corp {
		out = append(out, Header{Name: "Cross-Origin-Resource-Policy", Value: "cross-origin"})
	}
	return out
}

func (b *buster) frameLocked(id string, on bool) {
	if b.framed[id] == on {
		return
	}
	if on {
		b.framed[id] = true
	} else {
		delete(b.framed, id)
	}
	frame(id, on)
}

func (b *buster) navigated(ctx context.Context, ev cdp.Event) {
	var p struct {
		Frame struct {
			ID             string `json:"id"`
			ParentID       string `json:"parentId"`
			LoaderID       string `json:"loaderId"`
			URL            string `json:"url"`
			UnreachableURL string `json:"unreachableUrl"`
			SecurityOrigin string `json:"securityOrigin"`
		} `json:"frame"`
	}
	if json.Unmarshal(ev.Params, &p) != nil || p.Frame.ID == "" {
		return
	}
	if p.Frame.ID == b.o.MainFrame {
		b.schedule(ctx, p.Frame.ID)
		return
	}
	if p.Frame.ParentID != b.o.MainFrame {
		return
	}
	b.mu.Lock()
	b.documentLocked(p.Frame.ID, p.Frame.LoaderID, p.Frame.SecurityOrigin)
	b.parents[p.Frame.ID] = p.Frame.ParentID
	b.urls[p.Frame.ID] = pick(p.Frame.URL, p.Frame.UnreachableURL)
	delete(b.asked, p.Frame.ID)
	b.mu.Unlock()
	b.schedule(ctx, p.Frame.ID)
}

func (b *buster) hurry(ctx context.Context, frameID string) {
	b.mu.Lock()
	known := b.armed && b.marked[frameID] && !b.attached(frameID)
	b.mu.Unlock()
	if !known {
		return
	}
	b.wg.Add(1)
	go func() {
		defer b.wg.Done()
		b.cover(ctx, frameID)
	}()
}
