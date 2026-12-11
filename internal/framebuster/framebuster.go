package framebuster

import (
	"context"
	"encoding/base64"
	"encoding/json"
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
	maxInFlight   = 32
)

var patterns = map[string]any{"patterns": []map[string]string{{"resourceType": "Document", "requestStage": "Response"}}}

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
	FrameID             string   `json:"frameId"`
	ResourceType        string   `json:"resourceType"`
	ResponseErrorReason string   `json:"responseErrorReason"`
	ResponseStatusCode  int      `json:"responseStatusCode"`
	ResponseStatusText  string   `json:"responseStatusText"`
	ResponseHeaders     []Header `json:"responseHeaders"`
	Request             struct {
		URL string `json:"url"`
	} `json:"request"`
}

type targetInfo struct {
	TargetID      string `json:"targetId"`
	Type          string `json:"type"`
	URL           string `json:"url"`
	ParentFrameID string `json:"parentFrameId"`
}

type buster struct {
	o     Options
	slots chan struct{}
	wg    sync.WaitGroup

	mu      sync.Mutex
	parents map[string]string
	frames  map[string]*cdp.Session
	owners  map[string]string
	seen    map[string]string
	adopt   map[string]bool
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
		o:       o,
		slots:   make(chan struct{}, maxInFlight),
		parents: map[string]string{},
		frames:  map[string]*cdp.Session{},
		owners:  map[string]string{},
		seen:    map[string]string{},
		adopt:   map[string]bool{},
	}
	sub := o.Client.Subscribe()
	if err := b.call(ctx, o.Session, "Fetch.enable", patterns, nil, lookupTimeout); err != nil {
		sub.Close()
		o.Logf("framebuster: Fetch.enable on the seven tab: %v", err)
		return func() {}
	}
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

func (b *buster) stop() {
	b.wg.Wait()
	ctx, cancel := context.WithTimeout(context.Background(), stopTimeout)
	defer cancel()
	b.mu.Lock()
	frames := make([]*cdp.Session, 0, len(b.frames))
	for _, s := range b.frames {
		frames = append(frames, s)
	}
	b.frames = map[string]*cdp.Session{}
	b.owners = map[string]string{}
	b.mu.Unlock()
	for _, s := range frames {
		_ = s.Detach(ctx)
	}
	_ = b.o.Session.Call(ctx, "Fetch.disable", nil, nil)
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
	defer cancel()
	if err := b.o.Client.Call(cctx, "", "Target.getTargets", nil, &res); err != nil {
		return
	}
	for _, t := range res.TargetInfos {
		b.consider(ctx, t)
	}
}

func (b *buster) walk(raw json.RawMessage, parent string) {
	var node struct {
		Frame struct {
			ID string `json:"id"`
		} `json:"frame"`
		ChildFrames []json.RawMessage `json:"childFrames"`
	}
	if json.Unmarshal(raw, &node) != nil || node.Frame.ID == "" {
		return
	}
	if parent != "" {
		b.parents[node.Frame.ID] = parent
	}
	for _, c := range node.ChildFrames {
		b.walk(c, node.Frame.ID)
	}
}

func (b *buster) handle(ctx context.Context, ev cdp.Event) {
	if ev.SessionID == "" {
		switch ev.Method {
		case "Target.targetCreated", "Target.targetInfoChanged":
			var p struct {
				TargetInfo targetInfo `json:"targetInfo"`
			}
			if json.Unmarshal(ev.Params, &p) == nil {
				b.consider(ctx, p.TargetInfo)
			}
		case "Target.targetDestroyed":
			var p struct {
				TargetID string `json:"targetId"`
			}
			if json.Unmarshal(ev.Params, &p) == nil {
				b.forgetTarget(p.TargetID)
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
		switch ev.Method {
		case "Page.frameAttached":
			var p struct {
				FrameID       string `json:"frameId"`
				ParentFrameID string `json:"parentFrameId"`
			}
			if json.Unmarshal(ev.Params, &p) == nil && p.FrameID != "" {
				b.mu.Lock()
				b.parents[p.FrameID] = p.ParentFrameID
				b.mu.Unlock()
			}
		case "Page.frameDetached":
			var p struct {
				FrameID string `json:"frameId"`
				Reason  string `json:"reason"`
			}
			if json.Unmarshal(ev.Params, &p) == nil && p.Reason != "swap" {
				b.mu.Lock()
				delete(b.parents, p.FrameID)
				b.mu.Unlock()
			}
		case "Fetch.requestPaused":
			b.paused(ctx, b.o.Session, "", ev.Params)
		}
		return
	}
	if ev.Method != "Fetch.requestPaused" {
		return
	}
	b.mu.Lock()
	s, own := b.frames[ev.SessionID], b.owners[ev.SessionID]
	b.mu.Unlock()
	if s != nil {
		b.paused(ctx, s, own, ev.Params)
	}
}

func (b *buster) paused(ctx context.Context, s *cdp.Session, own string, raw json.RawMessage) {
	var p paused
	if json.Unmarshal(raw, &p) != nil || p.RequestID == "" {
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
	if !b.eligible(ctx, own, p) {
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
	params := map[string]any{"requestId": p.RequestID, "responseCode": p.ResponseStatusCode, "responseHeaders": Lift(p.ResponseHeaders), "body": data}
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

func (b *buster) eligible(ctx context.Context, own string, p paused) bool {
	switch {
	case p.ResponseErrorReason != "", p.ResponseStatusCode < 200, p.FrameID == "", p.FrameID == b.o.MainFrame:
		return false
	case own != "" && p.FrameID != own:
		return false
	case p.ResponseStatusCode >= 300 && p.ResponseStatusCode < 400:
		return false
	case !Refuses(p.ResponseHeaders):
		return false
	case !Web(p.Request.URL) || b.o.Protected(p.Request.URL):
		return false
	}
	return b.seven(ctx) && b.framebuster(ctx, p.FrameID)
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
	return b.parent(ctx, frameID) == b.o.MainFrame && b.marked(ctx, frameID)
}

func (b *buster) parent(ctx context.Context, frameID string) string {
	b.mu.Lock()
	parent, ok := b.parents[frameID]
	b.mu.Unlock()
	if ok {
		return parent
	}
	var res struct {
		TargetInfo targetInfo `json:"targetInfo"`
	}
	cctx, cancel := context.WithTimeout(ctx, lookupTimeout)
	defer cancel()
	if err := b.o.Client.Call(cctx, "", "Target.getTargetInfo", map[string]any{"targetId": frameID}, &res); err != nil || res.TargetInfo.Type != "iframe" {
		return ""
	}
	return res.TargetInfo.ParentFrameID
}

func (b *buster) marked(ctx context.Context, frameID string) bool {
	var owner struct {
		BackendNodeID int `json:"backendNodeId"`
	}
	if err := b.call(ctx, b.o.Session, "DOM.getFrameOwner", map[string]any{"frameId": frameID}, &owner, lookupTimeout); err != nil || owner.BackendNodeID == 0 {
		return false
	}
	var node struct {
		Node struct {
			NodeName   string   `json:"nodeName"`
			FrameID    string   `json:"frameId"`
			Attributes []string `json:"attributes"`
		} `json:"node"`
	}
	if err := b.call(ctx, b.o.Session, "DOM.describeNode", map[string]any{"backendNodeId": owner.BackendNodeID}, &node, lookupTimeout); err != nil {
		return false
	}
	if !strings.EqualFold(node.Node.NodeName, "iframe") || node.Node.FrameID != "" && node.Node.FrameID != frameID {
		return false
	}
	for i := 0; i+1 < len(node.Node.Attributes); i += 2 {
		if strings.EqualFold(node.Node.Attributes[i], Attribute) {
			return true
		}
	}
	return false
}

func (b *buster) consider(ctx context.Context, t targetInfo) {
	if t.Type != "iframe" || t.TargetID == "" || t.ParentFrameID != b.o.MainFrame || t.URL == "" || !Web(t.URL) {
		return
	}
	b.mu.Lock()
	if b.adopt[t.TargetID] || b.seen[t.TargetID] == t.URL || b.attached(t.TargetID) {
		b.mu.Unlock()
		return
	}
	b.seen[t.TargetID] = t.URL
	b.adopt[t.TargetID] = true
	b.mu.Unlock()
	b.wg.Add(1)
	go func() {
		defer b.wg.Done()
		defer func() {
			b.mu.Lock()
			delete(b.adopt, t.TargetID)
			b.mu.Unlock()
		}()
		if ctx.Err() != nil || !b.marked(ctx, t.TargetID) {
			return
		}
		b.attach(ctx, t.TargetID)
	}()
}

func (b *buster) attached(targetID string) bool {
	for _, own := range b.owners {
		if own == targetID {
			return true
		}
	}
	return false
}

func (b *buster) attach(ctx context.Context, targetID string) {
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
	if err := b.call(ctx, s, "Fetch.enable", patterns, nil, lookupTimeout); err != nil {
		b.o.Logf("framebuster: Fetch.enable on a framebuster frame: %v", err)
		b.forgetSession(s.ID)
		dctx, cancel := context.WithTimeout(context.Background(), stopTimeout)
		_ = s.Detach(dctx)
		cancel()
		return
	}
	if ctx.Err() != nil {
		dctx, cancel := context.WithTimeout(context.Background(), stopTimeout)
		_ = s.Detach(dctx)
		cancel()
	}
}

func (b *buster) forgetSession(id string) {
	b.mu.Lock()
	delete(b.frames, id)
	delete(b.owners, id)
	b.mu.Unlock()
}

func (b *buster) forgetTarget(targetID string) {
	b.mu.Lock()
	delete(b.seen, targetID)
	delete(b.parents, targetID)
	for id, own := range b.owners {
		if own == targetID {
			delete(b.frames, id)
			delete(b.owners, id)
		}
	}
	b.mu.Unlock()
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
