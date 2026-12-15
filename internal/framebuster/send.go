package framebuster

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/cdp"
	"github.com/ai-ecoverse/slicc-cli/internal/protect"
)

const (
	maxCookiesInFlight = 256
	maxTracked         = 4096
	expectFor          = 10 * time.Second
	markFor            = time.Second
	documentWait       = 2 * time.Second
	sentWait           = 50 * time.Millisecond
)

type expectation struct {
	url string
	at  time.Time
}

type chain struct {
	browser   bool
	initiator string
}

type decision struct {
	url      string
	frame    string
	document bool
	opened   bool
}

type markCheck struct {
	marked bool
	at     time.Time
}

func header(h map[string]any, name string) string {
	for k, v := range h {
		if strings.EqualFold(k, name) {
			s, _ := v.(string)
			return s
		}
	}
	return ""
}

func safe(method string) bool {
	switch strings.ToUpper(method) {
	case "", "GET", "HEAD", "OPTIONS", "TRACE":
		return true
	}
	return false
}

func origin(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return ""
	}
	return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host)
}

func opaque(securityOrigin string) bool {
	return Site(securityOrigin) == "" || origin(securityOrigin) != strings.ToLower(strings.TrimSuffix(securityOrigin, "/"))
}

func port(u *url.URL) int {
	if n, err := strconv.Atoi(u.Port()); err == nil {
		return n
	}
	if strings.EqualFold(u.Scheme, "https") {
		return 443
	}
	return 80
}

func key(p paused) string {
	if p.NetworkID != "" {
		return p.NetworkID
	}
	return p.RequestID
}

func bounded[V any](m map[string]V) {
	if len(m) >= maxTracked {
		clear(m)
	}
}

func (b *buster) expectLocked(frameID, u string) {
	if frameID == "" || u == "" {
		return
	}
	bounded(b.expect)
	b.expect[frameID] = expectation{u, time.Now()}
}

func (b *buster) changedLocked() {
	close(b.changed)
	b.changed = make(chan struct{})
}

func (b *buster) documentLocked(frameID, loaderID, securityOrigin string) {
	if frameID == "" {
		return
	}
	bounded(b.current)
	b.current[frameID] = securityOrigin
	if loaderID != "" {
		bounded(b.loaders)
		b.loaders[loaderID] = securityOrigin
	}
	b.changedLocked()
}

func (b *buster) frameEvent(ev cdp.Event, own string) {
	switch ev.Method {
	case "Page.frameNavigated":
		var p struct {
			Frame struct {
				ID             string `json:"id"`
				LoaderID       string `json:"loaderId"`
				SecurityOrigin string `json:"securityOrigin"`
			} `json:"frame"`
		}
		if json.Unmarshal(ev.Params, &p) == nil && p.Frame.ID == own {
			b.mu.Lock()
			b.documentLocked(own, p.Frame.LoaderID, p.Frame.SecurityOrigin)
			b.mu.Unlock()
		}
	case "Network.requestWillBeSent":
		var p struct {
			RequestID string `json:"requestId"`
			LoaderID  string `json:"loaderId"`
			FrameID   string `json:"frameId"`
			Type      string `json:"type"`
		}
		if json.Unmarshal(ev.Params, &p) == nil && p.FrameID == own && p.Type != "Document" && p.RequestID != "" && p.LoaderID != "" {
			b.mu.Lock()
			bounded(b.issued)
			b.issued[p.RequestID] = p.LoaderID
			b.changedLocked()
			b.mu.Unlock()
		}
	case "Network.responseReceivedExtraInfo":
		b.extraInfo(ev.Params, false)
	case "Network.requestWillBeSentExtraInfo":
		b.sentInfo(ev.Params, false)
	}
}

func (b *buster) sentInfo(raw json.RawMessage, tab bool) {
	var p struct {
		RequestID string `json:"requestId"`
	}
	if json.Unmarshal(raw, &p) != nil || p.RequestID == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if tab && strings.Contains(p.RequestID, ".") {
		return
	}
	bounded(b.sent)
	b.sent[p.RequestID]++
	b.changedLocked()
}

type extra struct {
	Blocked []struct {
		Reasons []string `json:"blockedReasons"`
		Line    string   `json:"cookieLine"`
	} `json:"blockedCookies"`
	Headers map[string]any `json:"headers"`
}

func (b *buster) tabNetwork(ev cdp.Event) {
	switch ev.Method {
	case "Network.requestWillBeSent":
		var p struct {
			RequestID string `json:"requestId"`
			FrameID   string `json:"frameId"`
			Type      string `json:"type"`
			Request   struct {
				URL string `json:"url"`
			} `json:"request"`
		}
		if json.Unmarshal(ev.Params, &p) != nil || p.Type != "Document" || p.RequestID == "" || p.FrameID == b.o.MainFrame {
			return
		}
		b.mu.Lock()
		if b.parents[p.FrameID] == b.o.MainFrame {
			bounded(b.navs)
			b.navs[p.FrameID+" "+p.Request.URL] = p.RequestID
		}
		b.mu.Unlock()
	case "Network.responseReceivedExtraInfo":
		b.extraInfo(ev.Params, true)
	case "Network.requestWillBeSentExtraInfo":
		b.sentInfo(ev.Params, true)
	}
}

func (b *buster) extraInfo(raw json.RawMessage, tab bool) {
	var p struct {
		RequestID string `json:"requestId"`
	}
	if json.Unmarshal(raw, &p) != nil || p.RequestID == "" {
		return
	}
	var e extra
	b.mu.Lock()
	defer b.mu.Unlock()
	if tab && strings.Contains(p.RequestID, ".") || json.Unmarshal(raw, &e) != nil {
		return
	}
	bounded(b.extras)
	b.extras[p.RequestID] = append(b.extras[p.RequestID], e)
	b.changedLocked()
}

var storable = map[string]bool{
	"SameSiteLax": true, "SameSiteStrict": true, "SameSiteUnspecifiedTreatedAsLax": true,
	"SchemefulSameSiteLax": true, "SchemefulSameSiteStrict": true, "SchemefulSameSiteUnspecifiedTreatedAsLax": true,
	"UserPreferences": true, "ThirdPartyPhaseout": true, "ThirdPartyBlockedInFirstPartySet": true,
}

func (e extra) refused() []string {
	var lines []string
	for _, c := range e.Blocked {
		ok := len(c.Reasons) > 0 && c.Line != ""
		for _, r := range c.Reasons {
			ok = ok && storable[r]
		}
		if ok {
			lines = append(lines, c.Line)
		}
	}
	return lines
}

func (b *buster) hop(ctx context.Context, p paused, wait bool) (extra, bool) {
	b.mu.Lock()
	id := p.NetworkID
	if id == "" {
		id = b.navs[p.FrameID+" "+p.Request.URL]
	}
	n := b.hops[id]
	if id != "" {
		bounded(b.hops)
		b.hops[id] = n + 1
	}
	b.mu.Unlock()
	if id == "" || !wait {
		return extra{}, false
	}
	if !b.awaitFor(ctx, sentWait, func() bool { return b.sent[id] > n }) {
		return extra{}, false
	}
	var e extra
	ok := b.await(ctx, func() bool {
		list := b.extras[id]
		if len(list) <= n {
			return false
		}
		e = list[n]
		return true
	})
	return e, ok
}

func (b *buster) watch(ctx context.Context, s *cdp.Session, own string) {
	_ = b.call(ctx, s, "Page.enable", nil, nil, lookupTimeout)
	b.annotate(ctx, s)
	_ = b.call(ctx, s, "Network.enable", map[string]any{"maxTotalBufferSize": 0, "maxResourceBufferSize": 0, "maxPostDataSize": 0}, nil, lookupTimeout)
	var tree struct {
		FrameTree struct {
			Frame struct {
				ID             string `json:"id"`
				LoaderID       string `json:"loaderId"`
				URL            string `json:"url"`
				SecurityOrigin string `json:"securityOrigin"`
			} `json:"frame"`
		} `json:"frameTree"`
	}
	if err := b.call(ctx, s, "Page.getFrameTree", nil, &tree, lookupTimeout); err != nil || tree.FrameTree.Frame.ID != own {
		return
	}
	f := tree.FrameTree.Frame
	b.mu.Lock()
	if _, known := b.loaders[f.LoaderID]; !known {
		b.documentLocked(own, f.LoaderID, f.SecurityOrigin)
	}
	u := b.urls[own]
	if u == "" {
		u = f.URL
	}
	again := f.URL != "" && b.opened[own] == f.URL && !b.refixed[own] && b.armed && !b.away && b.marked[own] && b.fit(u)
	if again {
		bounded(b.refixed)
		b.refixed[own] = true
		delete(b.opened, own)
		b.expectLocked(own, u)
	}
	b.mu.Unlock()
	if !again {
		return
	}
	b.wg.Add(1)
	go func() {
		defer b.wg.Done()
		err := b.call(ctx, s, "Page.navigate", map[string]any{"frameId": own, "url": u}, nil, settleTimeout)
		if err != nil && ctx.Err() == nil && !errors.Is(err, context.DeadlineExceeded) {
			b.o.Logf("framebuster: reload a new marked frame on its iframe target: %v", err)
			return
		}
		b.o.Logf("framebuster: reloaded %s once on its new iframe target, so its first requests carry the cookies too", protect.Redact(u))
	}()
}

func (b *buster) await(ctx context.Context, ready func() bool) bool {
	return b.awaitFor(ctx, documentWait, ready)
}

func (b *buster) awaitFor(ctx context.Context, d time.Duration, ready func() bool) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	for {
		b.mu.Lock()
		ok := ready()
		ch := b.changed
		b.mu.Unlock()
		if ok {
			return true
		}
		select {
		case <-ch:
		case <-t.C:
			return false
		case <-ctx.Done():
			return false
		}
	}
}

func (b *buster) cookie(ctx context.Context, s *cdp.Session, own string, p paused) {
	select {
	case b.cookies <- struct{}{}:
	default:
		b.o.Logf("framebuster: too many requests of marked frames in flight; passing one through without added cookies")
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
		defer func() { <-b.cookies }()
		if p.responding() {
			b.store(ctx, s, p)
			b.pass(ctx, s, p.RequestID)
			return
		}
		b.ask(ctx, s, own, p)
	}()
}

func (b *buster) ask(ctx context.Context, s *cdp.Session, own string, p paused) {
	cctx, cancel := context.WithTimeout(ctx, settleTimeout)
	line, ok := b.credentials(cctx, s, own, p)
	cancel()
	if !ok {
		b.pass(ctx, s, p.RequestID)
		return
	}
	headers := make([]Header, 0, len(p.Request.Headers)+1)
	for name, v := range p.Request.Headers {
		value, isString := v.(string)
		if !isString || strings.EqualFold(name, "cookie") || strings.EqualFold(name, "referer") {
			continue
		}
		headers = append(headers, Header{Name: name, Value: value})
	}
	headers = append(headers, Header{Name: "Cookie", Value: line})
	if err := b.call(ctx, s, "Fetch.continueRequest", map[string]any{"requestId": p.RequestID, "headers": headers}, nil, settleTimeout); err != nil && ctx.Err() == nil {
		b.o.Logf("framebuster: Chrome refused the cookies for a request of a marked frame; passing it through unchanged")
		b.pass(ctx, s, p.RequestID)
	}
}

func (b *buster) credentials(ctx context.Context, s *cdp.Session, own string, p paused) (string, bool) {
	u := p.Request.URL
	if !Web(u) || b.o.Protected(u) || p.FrameID == "" || p.FrameID == b.o.MainFrame || own != "" && p.FrameID != own {
		return "", false
	}
	b.mu.Lock()
	live := b.armed && !b.away
	b.mu.Unlock()
	if !live {
		return "", false
	}
	document := p.ResourceType == "Document"
	level, doc, opened := 0, "", false
	if document {
		if !b.seven(ctx) || !b.framebuster(ctx, p.FrameID) {
			return "", false
		}
		level = b.navigation(p)
		b.mu.Lock()
		c := b.chains[key(p)]
		opened = own == "" && c != nil && c.browser && safe(p.Request.Method)
		b.mu.Unlock()
	} else {
		if own == "" || !b.stillMarked(ctx, own) {
			return "", false
		}
		if doc = b.issuer(ctx, p); doc == "" {
			return "", false
		}
		level = strictSite
	}
	credential(p.NetworkID)
	var res struct {
		Cookies []Cookie `json:"cookies"`
	}
	if err := b.call(ctx, s, "Network.getCookies", map[string]any{"urls": []string{u}}, &res, lookupTimeout); err != nil {
		b.o.Logf("framebuster: read the cookies for a request of a marked frame: the browser didn't answer")
		return "", false
	}
	native := header(p.Request.Headers, "Cookie")
	if !document && !withCredentials(p, doc, res.Cookies, native) {
		return "", false
	}
	b.mu.Lock()
	bounded(b.decided)
	b.decided[key(p)] = decision{url: u, frame: p.FrameID, document: document, opened: opened}
	b.mu.Unlock()
	return Line(res.Cookies, level, native)
}

func (b *buster) navigation(p paused) int {
	u := p.Request.URL
	id := key(p)
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.chains[id]
	if c == nil && p.RedirectedRequestID != "" {
		c = b.chains[p.RedirectedRequestID]
		delete(b.chains, p.RedirectedRequestID)
	}
	if c == nil || p.RedirectedRequestID == "" {
		c = &chain{}
		if p.RedirectedRequestID == "" {
			e, asked := b.expect[p.FrameID]
			delete(b.expect, p.FrameID)
			ref := header(p.Request.Headers, "Referer")
			cur := b.current[p.FrameID]
			switch {
			case asked && e.url == u && time.Since(e.at) < expectFor:
				c.browser = true
			case ref != "" && b.o.Seven(ref, origin(ref)):
				c.browser = true
			case ref != "" && !opaque(cur) && SameSite(ref, cur):
				c.initiator = cur
			}
		}
	}
	bounded(b.chains)
	b.chains[id] = c
	switch {
	case c.browser, c.initiator != "" && SameSite(c.initiator, u):
		return strictSite
	case safe(p.Request.Method):
		return laxSite
	}
	return crossSite
}

func (b *buster) issuer(ctx context.Context, p paused) string {
	if p.NetworkID == "" {
		return ""
	}
	doc := ""
	b.await(ctx, func() bool {
		loader := b.issued[p.NetworkID]
		if loader == "" {
			return false
		}
		var ok bool
		doc, ok = b.loaders[loader]
		return ok
	})
	if opaque(doc) || b.o.Protected(doc+"/") || !SameSite(p.Request.URL, doc) {
		return ""
	}
	if ref := header(p.Request.Headers, "Referer"); ref != "" && !SameSite(ref, doc) {
		return ""
	}
	return doc
}

func withCredentials(p paused, doc string, cookies []Cookie, native string) bool {
	for _, c := range cookies {
		if !Partitioned(c) && strings.EqualFold(c.SameSite, "none") {
			return native != ""
		}
	}
	if origin(p.Request.URL) == origin(doc) {
		return true
	}
	if header(p.Request.Headers, "Origin") != "" {
		return false
	}
	switch p.ResourceType {
	case "Image", "Media", "Script", "Stylesheet", "Ping":
		return true
	}
	return false
}

func (b *buster) stillMarked(ctx context.Context, frameID string) bool {
	b.mu.Lock()
	marked, armed := b.marked[frameID], b.armed && !b.away
	c, ok := b.checked[frameID]
	b.mu.Unlock()
	if !marked || !armed {
		return false
	}
	if ok && time.Since(c.at) < markFor {
		return c.marked
	}
	got, _ := b.owner(ctx, frameID)
	b.mu.Lock()
	bounded(b.checked)
	b.checked[frameID] = markCheck{got, time.Now()}
	b.mu.Unlock()
	return got
}

func (b *buster) store(ctx context.Context, s *cdp.Session, p paused) {
	id := key(p)
	b.mu.Lock()
	d, ok := b.decided[id]
	ok = ok && d.url == p.Request.URL && d.frame == p.FrameID
	if ok && (p.ResponseStatusCode < 300 || p.ResponseStatusCode >= 400) {
		delete(b.decided, id)
		delete(b.chains, id)
		if d.document {
			delete(b.opened, p.FrameID)
			if d.opened && p.ResponseStatusCode >= 200 && p.ResponseErrorReason == "" {
				bounded(b.opened)
				b.opened[p.FrameID] = p.Request.URL
			}
		}
	}
	b.mu.Unlock()
	u, err := url.Parse(p.Request.URL)
	ok = ok && p.ResponseErrorReason == "" && err == nil && strings.EqualFold(u.Scheme, "https")
	e, seen := b.hop(ctx, p, ok)
	if !ok || !seen {
		return
	}
	lines := e.refused()
	var server time.Time
	if t, err := http.ParseTime(header(e.Headers, "date")); err == nil {
		server = t
	}
	if len(lines) == 0 {
		return
	}
	cctx, cancel := context.WithTimeout(ctx, settleTimeout)
	defer cancel()
	now := time.Now()
	stored := 0
	for _, line := range lines {
		c, ok := ParseSetCookie(line, u, now, server)
		if !ok {
			continue
		}
		var res struct {
			Success *bool `json:"success"`
		}
		if err := b.call(cctx, s, "Network.setCookie", c.Params(port(u)), &res, lookupTimeout); err == nil && (res.Success == nil || *res.Success) {
			stored++
		}
	}
	b.o.Logf("framebuster: stored %d of the %d cookies %s set in a marked frame", stored, len(lines), protect.Redact(p.Request.URL))
}
