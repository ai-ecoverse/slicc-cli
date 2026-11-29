package cdp

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ai-ecoverse/slicc-cli/internal/protect"
)

const (
	boTarget         = "BO-PAGE"
	boClient         = "BO-CLIENT"
	boSecond         = "BO-CLIENT-2"
	boNav            = "BO-NAV"
	boOrdinaryPage   = "https://ordinary.test/page"
	boOrdinaryOrigin = "https://ordinary.test"
	boErrorDocument  = "chrome-error://chromewebdata/"
	boSevenPage      = "https://seven.sliccy.ai/"
	boSevenOrigin    = "https://seven.sliccy.ai"
	boUnproven       = "slicc can't keep seven's origin out of this target: its origin isn't confirmed yet"
	boProtected      = "target is on seven's origin"
	boHistory        = "the target's history may restore a protected document"
)

var boNetCalls atomic.Int64

var errBoBlocked = errors.New("blankorigin: network blocked")

type boBlockedTransport struct{}

func (boBlockedTransport) RoundTrip(*http.Request) (*http.Response, error) {
	boNetCalls.Add(1)
	return nil, errBoBlocked
}

func boIsolate(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "blankorigin-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	for _, key := range []string{"HOME", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_RUNTIME_DIR", "TMPDIR"} {
		sub, err := os.MkdirTemp(dir, strings.ToLower(key)+"-")
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv(key, sub)
	}
	transport, resolver := http.DefaultTransport, net.DefaultResolver
	boNetCalls.Store(0)
	http.DefaultTransport = boBlockedTransport{}
	net.DefaultResolver = &net.Resolver{PreferGo: true, Dial: func(context.Context, string, string) (net.Conn, error) {
		boNetCalls.Add(1)
		return nil, errBoBlocked
	}}
	t.Cleanup(func() {
		http.DefaultTransport, net.DefaultResolver = transport, resolver
		if n := boNetCalls.Load(); n != 0 {
			t.Errorf("the row reached the network stubs %d times", n)
		}
	})
	return dir
}

type boChrome struct {
	t               *testing.T
	g               *guard
	url             string
	setupInfoURL    string
	holdSetupInfo   bool
	setupInfoReply  []byte
	defaultOnEnable string
	enableError     bool
	holdNavAttach   bool
	navAttach       []byte
	frameMode       string
	frameURL        string
	frameOrigin     string
	frameID         string
	unreachable     string
	historyReads    int
	history         []map[string]any
	scheduled       []*navTarget
	held            [][]byte
	frameReads      int
	client          []string
	detached        []string
	next            int64
}

func boNew(t *testing.T, url string) *boChrome {
	t.Helper()
	boIsolate(t)
	o, err := protect.New([]string{"https://seven.sliccy.ai", "https://vault.sliccy.ai"})
	if err != nil {
		t.Fatal(err)
	}
	c := &boChrome{t: t, url: url, frameMode: "answer", frameID: boTarget, frameURL: "about:blank", frameOrigin: boOrdinaryOrigin, next: 100}
	c.g = newGuard(o, nil)
	c.g.relaySession = "RELAY"
	entry := url
	if entry == "" {
		entry = "about:blank"
	}
	c.history = []map[string]any{{"id": 1, "url": entry, "userTypedURL": entry, "title": "", "transitionType": "typed"}}
	return c
}

func (c *boChrome) scheduler() {
	c.g.scheduleInitial = func(nt *navTarget) { c.scheduled = append(c.scheduled, nt) }
}

func boFields(raw []byte) (id int64, method, session string, params map[string]any) {
	var m struct {
		ID        *int64         `json:"id"`
		Method    string         `json:"method"`
		SessionID string         `json:"sessionId"`
		Params    map[string]any `json:"params"`
	}
	_ = json.Unmarshal(raw, &m)
	if m.ID != nil {
		id = *m.ID
	}
	return id, m.Method, m.SessionID, m.Params
}

func boReply(id int64, session string, result any) []byte {
	m := map[string]any{"id": id, "result": result}
	if session != "" {
		m["sessionId"] = session
	}
	return encode(m)
}

func boEvent(session, method string, params map[string]any) []byte {
	m := map[string]any{"method": method, "params": params}
	if session != "" {
		m["sessionId"] = session
	}
	return encode(m)
}

func (c *boChrome) info() map[string]any {
	return map[string]any{"targetId": boTarget, "type": "page", "url": c.url, "title": "", "browserContextId": "CTX", "attached": true}
}

func (c *boChrome) frame() map[string]any {
	return map[string]any{"id": c.frameID, "loaderId": "L0", "url": c.frameURL, "securityOrigin": c.frameOrigin, "unreachableUrl": c.unreachable, "mimeType": "text/html"}
}

func (c *boChrome) answerFrame(id int64, session string) []byte {
	if c.frameMode == "error" {
		return encode(map[string]any{"id": id, "sessionId": session, "error": map[string]any{"code": -32000, "message": "Frame tree is not available"}})
	}
	return boReply(id, session, map[string]any{"frameTree": map[string]any{"frame": c.frame()}})
}

func (c *boChrome) take(v browserVerdict) []string {
	var got []string
	if v.forward != nil {
		got = append(got, string(v.forward))
	}
	for _, p := range v.page {
		got = append(got, string(p))
	}
	c.client = append(c.client, got...)
	c.outbound(v.send)
	return got
}

func (c *boChrome) feed(raw []byte) []string {
	return c.take(c.g.fromBrowser(raw))
}

func (c *boChrome) outbound(send [][]byte) {
	for _, raw := range send {
		id, method, session, params := boFields(raw)
		switch {
		case method == "Target.detachFromTarget":
			if s, _ := params["sessionId"].(string); s != "" {
				c.detached = append(c.detached, s)
			}
		case method == "Runtime.runIfWaitingForDebugger":
		case session == "RELAY" && method == "Target.attachToTarget":
			if params["targetId"] == boTarget {
				if c.holdNavAttach {
					c.navAttach = raw
					continue
				}
				c.feed(boReply(id, session, map[string]any{"sessionId": boNav}))
			}
		case session == "RELAY" && method == "Target.getTargetInfo":
			info := c.info()
			if c.setupInfoURL != "" {
				info["url"] = c.setupInfoURL
			}
			reply := boReply(id, session, map[string]any{"targetInfo": info})
			if c.holdSetupInfo {
				if c.setupInfoReply != nil {
					c.t.Fatal("more than one setup info reply is pending")
				}
				c.setupInfoReply = reply
				continue
			}
			c.feed(reply)
		case session == boNav && method == "Network.enable" && c.enableError:
			c.feed(encode(map[string]any{"id": id, "sessionId": session, "error": map[string]any{"code": -32000, "message": "Network.enable rejected"}}))
		case session == boNav && method == "Runtime.enable" && c.defaultOnEnable != "":
			c.feed(c.contextEvent(c.defaultOnEnable))
			c.feed(boReply(id, session, map[string]any{}))
		case session == boNav && method == "Page.getNavigationHistory":
			c.historyReads++
			c.feed(boReply(id, session, map[string]any{"currentIndex": len(c.history) - 1, "entries": c.history}))
		case session == boNav && method == "Page.getFrameTree":
			c.frameReads++
			if c.frameMode == "hold" {
				c.held = append(c.held, raw)
				continue
			}
			c.feed(c.answerFrame(id, session))
		case session == boNav && id != 0:
			c.feed(boReply(id, session, map[string]any{}))
		}
	}
}

func (c *boChrome) contextEvent(origin string) []byte {
	return boEvent(boNav, "Runtime.executionContextCreated", map[string]any{"context": map[string]any{
		"id": 1, "origin": origin, "name": "", "uniqueId": "U-1",
		"auxData": map[string]any{"isDefault": true, "type": "default", "frameId": boTarget},
	}})
}

func (c *boChrome) releaseSetupInfo() {
	c.t.Helper()
	if c.setupInfoReply == nil {
		c.t.Fatal("setup info reply is missing")
	}
	reply := c.setupInfoReply
	c.setupInfoReply, c.holdSetupInfo = nil, false
	if got := c.feed(reply); len(got) != 0 {
		c.t.Fatalf("setup info reply reached the client: %q", got)
	}
}

func (c *boChrome) releaseHeld(mode, url, origin string) []string {
	c.t.Helper()
	if len(c.held) != 1 {
		c.t.Fatalf("want one held frame read, got %d", len(c.held))
	}
	raw := c.held[0]
	c.held = nil
	c.frameMode, c.frameURL, c.frameOrigin = mode, url, origin
	id, _, session, _ := boFields(raw)
	return c.feed(c.answerFrame(id, session))
}

func (c *boChrome) drain(limit int) int {
	rounds := 0
	for len(c.scheduled) > 0 && rounds < limit {
		nt := c.scheduled[0]
		c.scheduled = c.scheduled[1:]
		rounds++
		if msg := c.g.retryInitial(nt); msg != nil {
			c.outbound([][]byte{msg})
		}
	}
	return rounds
}

func (c *boChrome) settleUnreadable() {
	c.t.Helper()
	c.drain(maxOriginReads + 5)
	nt := c.nt()
	if nt == nil || !nt.done || nt.failed || len(c.scheduled) != 0 {
		c.t.Fatalf("setup did not settle with unreadable frame reads: %+v scheduled=%d", nt, len(c.scheduled))
	}
}

func (c *boChrome) nt() *navTarget {
	return c.g.navTargets[boTarget]
}

func (c *boChrome) target() *target {
	return c.g.targets[boTarget]
}

func (c *boChrome) announce() {
	c.feed(boEvent("RELAY", "Target.targetCreated", map[string]any{"targetInfo": c.info()}))
}

func (c *boChrome) startSetup() {
	c.g.mu.Lock()
	send := c.g.touchLocked(boTarget, "page")
	c.g.mu.Unlock()
	c.outbound(send)
}

func (c *boChrome) attach(waiting bool) {
	c.t.Helper()
	c.announce()
	c.autoAttach(boClient, waiting)
	if c.g.sessions[boClient] == nil {
		c.t.Fatalf("client session not registered: %q", c.client)
	}
}

func (c *boChrome) autoAttach(session string, waiting bool) []string {
	return c.feed(boEvent("", "Target.attachedToTarget", map[string]any{"sessionId": session, "waitingForDebugger": waiting, "targetInfo": c.info()}))
}

func boOpen(ch <-chan struct{}) bool {
	if ch == nil {
		return false
	}
	select {
	case <-ch:
		return false
	default:
		return true
	}
}

func (c *boChrome) command(session, method string, params map[string]any) *command {
	c.t.Helper()
	c.next++
	m := map[string]any{"id": c.next, "method": method}
	if session != "" {
		m["sessionId"] = session
	}
	if params != nil {
		m["params"] = params
	}
	cmd, _, ok := parseCommand(encode(m))
	if !ok {
		c.t.Fatalf("parse %s", method)
	}
	return cmd
}

func (c *boChrome) send(session, method string, params map[string]any) (int64, string, pageVerdict) {
	c.t.Helper()
	cmd := c.command(session, method, params)
	id := cmd.id
	if boOpen(c.g.commandWait(cmd)) {
		return id, "wait", pageVerdict{}
	}
	v := c.g.fromCommand(cmd, id, true)
	c.outbound(v.send)
	switch {
	case v.reply != nil:
		return id, "reply " + string(v.reply), v
	case v.forward != nil:
		return id, "forward " + string(v.forward), v
	case v.wait != nil:
		return id, "wait", v
	}
	return id, "other", v
}

func boRefusal(id int64, session, reason string) string {
	return "reply " + string(refusal(id, session, reason))
}

func (c *boChrome) requireForwarded(session, method string) {
	c.t.Helper()
	id, out, _ := c.send(session, method, nil)
	if !strings.HasPrefix(out, "forward ") {
		c.t.Fatalf("%s on %s: want forwarded, got %s", method, session, out)
	}
	answer := string(boReply(id, session, map[string]any{}))
	if got := c.feed([]byte(answer)); len(got) != 1 || got[0] != answer {
		c.t.Fatalf("%s on %s: the answer did not reach the client: %q", method, session, got)
	}
}

func (c *boChrome) requireRefused(session, method, reason string) {
	c.t.Helper()
	id, out, v := c.send(session, method, nil)
	if want := boRefusal(id, session, reason); out != want {
		c.t.Fatalf("%s on %s: got %s; want %s", method, session, out, want)
	}
	if len(v.send) != 0 {
		c.t.Fatalf("%s on %s: a refused command sent %q", method, session, v.send)
	}
}

func (c *boChrome) requireWait(session, method string) {
	c.t.Helper()
	if _, out, _ := c.send(session, method, nil); out != "wait" {
		c.t.Fatalf("%s on %s: want wait, got %s", method, session, out)
	}
}

func (c *boChrome) browserAttach() (int64, string) {
	c.t.Helper()
	id, out, _ := c.send("", "Target.attachToTarget", map[string]any{"targetId": boTarget, "flatten": true})
	return id, out
}

func (c *boChrome) requireEventDropped(session string) {
	c.t.Helper()
	if got := c.feed(boEvent(session, "Runtime.consoleAPICalled", map[string]any{"type": "log", "args": []any{}, "executionContextId": 1, "timestamp": 1})); len(got) != 0 {
		c.t.Fatalf("event on %s reached the client: %q", session, got)
	}
}

func (c *boChrome) requireEventForwarded(session string) {
	c.t.Helper()
	raw := boEvent(session, "Runtime.consoleAPICalled", map[string]any{"type": "log", "args": []any{}, "executionContextId": 1, "timestamp": 1})
	if got := c.feed(raw); len(got) != 1 || got[0] != string(raw) {
		c.t.Fatalf("event on %s did not reach the client byte for byte: %q", session, got)
	}
}

func (c *boChrome) commit(session, loader, url, origin string) []string {
	return c.commitFrame(session, boTarget, "", loader, url, origin, "")
}

func (c *boChrome) commitFrame(session, frame, parent, loader, url, origin, unreachable string) []string {
	return c.feed(boEvent(session, "Page.frameNavigated", map[string]any{"type": "Navigation", "frame": map[string]any{
		"id": frame, "parentId": parent, "loaderId": loader, "url": url, "securityOrigin": origin, "unreachableUrl": unreachable, "mimeType": "text/html",
	}}))
}

func (c *boChrome) parkedAttach() (*command, <-chan struct{}) {
	c.t.Helper()
	cmd := c.command("", "Target.attachToTarget", map[string]any{"targetId": boTarget, "flatten": true})
	wait := c.g.commandWait(cmd)
	if !boOpen(wait) {
		c.t.Fatal("browser attach did not park for setup")
	}
	if _, pending := c.g.pending[callKey{"", cmd.id}]; pending {
		c.t.Fatal("parked attach is already pending on the browser")
	}
	return cmd, wait
}

func (c *boChrome) releaseAttach(cmd *command, wait <-chan struct{}) {
	c.t.Helper()
	if boOpen(wait) || c.g.commandWait(cmd) != nil {
		c.t.Fatal("setup did not release the parked attach")
	}
	v := c.g.fromCommand(cmd, cmd.id, true)
	id, method, _, _ := boFields(v.forward)
	if id != cmd.id || method != cmd.method || v.reply != nil {
		c.t.Fatalf("parked attach %d: got %s, %s", cmd.id, v.forward, v.reply)
	}
	c.outbound(v.send)
}

func (c *boChrome) requireUnproven() {
	c.t.Helper()
	if !c.g.originUnprovenLocked(c.nt()) {
		c.t.Fatalf("want the target unproven: %+v", c.nt())
	}
}

func TestBlankOriginStubControl(t *testing.T) {
	dir := boIsolate(t)
	if home := os.Getenv("HOME"); !strings.HasPrefix(home, dir) {
		t.Fatalf("HOME %q is not under the row's directory %q", home, dir)
	}
	if _, err := http.Get("http://blankorigin.invalid/"); !errors.Is(err, errBoBlocked) {
		t.Fatalf("http.Get did not hit the transport blocker: %v", err)
	}
	if n := boNetCalls.Load(); n != 1 {
		t.Fatalf("transport blocker counted %d", n)
	}
	if _, err := net.DefaultResolver.LookupHost(context.Background(), "blankorigin.invalid"); err == nil {
		t.Fatal("the resolver blocker let a lookup through")
	}
	if n := boNetCalls.Load(); n < 2 {
		t.Fatalf("resolver blocker did not count: %d", n)
	}
	boNetCalls.Store(0)
}

func boControl(t *testing.T) {
	t.Helper()
	c := boNew(t, "about:blank")
	c.attach(false)
	c.requireForwarded(boClient, "Page.enable")
	if c.frameReads != 1 {
		t.Fatalf("ordinary blank page: got %d frame reads, want 1", c.frameReads)
	}
}

func boUnreadable(t *testing.T, url string, waiting bool) *boChrome {
	t.Helper()
	c := boNew(t, url)
	c.frameMode = "error"
	c.scheduler()
	c.attach(waiting)
	return c
}

func TestBlankOriginOrdinary(t *testing.T) {
	boControl(t)
}

func TestBlankOriginContext(t *testing.T) {
	t.Run("ordinary", boControl)
	t.Run("default-context", func(t *testing.T) {
		c := boUnreadable(t, "about:blank", false)
		c.settleUnreadable()
		c.feed(c.contextEvent(boOrdinaryOrigin))
		c.requireForwarded(boClient, "Page.enable")
	})
}

func TestBlankOriginFrame(t *testing.T) {
	t.Run("ordinary", boControl)
	t.Run("frame-tree", func(t *testing.T) {
		c := boNew(t, "about:blank#frame")
		c.frameMode = "hold"
		c.attach(false)
		c.requireWait(boClient, "Page.enable")
		c.releaseHeld("answer", "about:blank#frame", boOrdinaryOrigin)
		c.requireForwarded(boClient, "Page.enable")
		if c.frameReads != 1 {
			t.Fatalf("got %d frame reads, want 1", c.frameReads)
		}
	})
}

func TestBlankOriginCommand(t *testing.T) {
	t.Run("ordinary", boControl)
	t.Run("unconfirmed", func(t *testing.T) {
		c := boUnreadable(t, "about:blank", false)
		c.settleUnreadable()
		for _, method := range []string{"Runtime.evaluate", "Page.enable", "Network.enable"} {
			c.requireRefused(boClient, method, boUnproven)
		}
		if _, out, _ := c.send("", "Target.detachFromTarget", map[string]any{"sessionId": boClient}); !strings.HasPrefix(out, "forward ") {
			t.Fatalf("detach: want forwarded, got %s", out)
		}
	})
}

func TestBlankOriginSetupOutcome(t *testing.T) {
	const guardFailure = "slicc can't keep seven's origin out of this target"
	failed := func(c *boChrome, reason string) {
		if nt := c.nt(); nt == nil || !nt.done || !nt.failed {
			c.t.Fatalf("failed setup state: %+v", nt)
		}
		c.requireRefused(boClient, "Page.enable", reason)
		if _, out := c.browserAttach(); !strings.HasPrefix(out, "forward ") {
			c.t.Fatalf("browser attach: want forwarded, got %s", out)
		}
	}
	t.Run("enable-error", func(t *testing.T) {
		c := boNew(t, "about:blank")
		c.enableError = true
		c.attach(false)
		failed(c, guardFailure)
	})
	t.Run("idle-bound", func(t *testing.T) {
		c := boNew(t, "about:blank")
		c.holdNavAttach = true
		c.attach(false)
		c.g.navWatch(c.nt().start.Add(c.g.bounds.idle))
		failed(c, guardFailure+": its guard made no progress in "+c.g.bounds.idle.String())
	})
	t.Run("unreadable-frame", func(t *testing.T) {
		c := boUnreadable(t, "about:blank", false)
		c.settleUnreadable()
		c.requireRefused(boClient, "Page.enable", boUnproven)
		id, out := c.browserAttach()
		if want := boRefusal(id, "", boUnproven); out != want {
			t.Fatalf("browser attach: got %s; want %s", out, want)
		}
	})
}

func TestBlankOriginSecondSession(t *testing.T) {
	t.Run("ordinary", boControl)
	t.Run("auto-attach", func(t *testing.T) {
		c := boUnreadable(t, "about:blank", false)
		c.settleUnreadable()
		c.autoAttach(boSecond, false)
		c.requireRefused(boSecond, "Page.enable", boUnproven)
		c.requireEventDropped(boSecond)
	})
}

func TestBlankOriginAttach(t *testing.T) {
	t.Run("ordinary", boControl)
	t.Run("unconfirmed", func(t *testing.T) {
		c := boUnreadable(t, "about:blank", false)
		c.settleUnreadable()
		id, out := c.browserAttach()
		if want := boRefusal(id, "", boUnproven); out != want {
			t.Fatalf("browser attach: got %s; want %s", out, want)
		}
	})
}

func TestBlankOriginAttachWait(t *testing.T) {
	t.Run("ordinary", boControl)
	t.Run("setup", func(t *testing.T) {
		c := boNew(t, "about:blank")
		c.frameMode = "hold"
		c.attach(false)
		cmd, wait := c.parkedAttach()
		c.releaseHeld("answer", "about:blank", boOrdinaryOrigin)
		c.releaseAttach(cmd, wait)
	})
}

func TestBlankOriginEvents(t *testing.T) {
	t.Run("ordinary", boControl)
	t.Run("unconfirmed", func(t *testing.T) {
		c := boUnreadable(t, "about:blank", false)
		c.settleUnreadable()
		c.requireEventDropped(boClient)
	})
}

func TestBlankOriginClientCommit(t *testing.T) {
	t.Run("ordinary", boControl)
	for _, tc := range []struct{ name, session string }{
		{"client-first", boClient},
		{"confirm-frame", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := boUnreadable(t, "about:blank", false)
			c.settleUnreadable()
			params := map[string]any{"frame": map[string]any{
				"id": boTarget, "loaderId": "L1", "url": boOrdinaryPage, "securityOrigin": boOrdinaryOrigin,
			}}
			if tc.session == boClient {
				if got := c.feed(boEvent(tc.session, "Page.frameNavigated", params)); len(got) != 0 {
					t.Fatalf("client commit reached the client: %q", got)
				}
			}
			nt := c.nt()
			before := nt.commits
			c.g.mu.Lock()
			send := c.g.navEventLocked(nt, &message{SessionID: tc.session, Method: "Page.frameNavigated", Params: encode(params)})
			c.g.mu.Unlock()
			c.outbound(send)
			if nt.commits != before+1 {
				t.Fatal("frame did not reach the navigation ledger")
			}
			c.requireUnproven()
			c.requireRefused(boClient, "Page.enable", boUnproven)
			c.commit(boNav, "L2", boOrdinaryPage, boOrdinaryOrigin)
			c.requireForwarded(boClient, "Page.enable")
		})
	}
}

func TestBlankOriginCommit(t *testing.T) {
	t.Run("ordinary", boControl)
	for _, tc := range []struct{ name, url string }{{"blank-document", "about:blank"}, {"ordinary-document", boOrdinaryPage}} {
		t.Run(tc.name, func(t *testing.T) {
			c := boUnreadable(t, "about:blank", false)
			c.settleUnreadable()
			c.autoAttach(boSecond, false)
			c.commit(boNav, "L1", tc.url, boOrdinaryOrigin)
			c.requireForwarded(boClient, "Page.enable")
			c.requireForwarded(boSecond, "Page.enable")
			c.requireEventForwarded(boClient)
		})
	}
}

func (c *boChrome) requireProtected(sessions ...string) {
	c.t.Helper()
	if target := c.target(); target == nil || !target.protected {
		c.t.Fatal("target was not protected in the handler")
	}
	for _, sid := range sessions {
		if !slices.Contains(c.detached, sid) || !c.g.sessionRefusedLocked(sid) {
			c.t.Fatalf("session %s was not refused and detached in the handler: %v", sid, c.detached)
		}
	}
	for _, sid := range sessions {
		c.requireRefused(sid, "Page.enable", boProtected)
		c.requireEventDropped(sid)
	}
	id, out := c.browserAttach()
	if want := boRefusal(id, "", boProtected); out != want {
		c.t.Fatalf("browser attach: got %s; want %s", out, want)
	}
}

func TestBlankOriginProtectedFrame(t *testing.T) {
	t.Run("ordinary", boControl)
	t.Run("protected-frame", func(t *testing.T) {
		c := boNew(t, "about:blank")
		c.frameOrigin = boSevenOrigin
		c.attach(false)
		c.requireProtected(boClient)
	})
	for _, stage := range []string{"target-info-url", "target-info-with-new-commit", "target-info-for-destroyed-target"} {
		t.Run(stage, func(t *testing.T) {
			c := boNew(t, "about:blank")
			c.setupInfoURL, c.holdSetupInfo = boSevenPage, true
			c.attach(false)
			nt, target := c.nt(), c.target()
			if nt.done || target.protected || c.setupInfoReply == nil {
				t.Fatal("setup did not wait for target info")
			}
			switch stage {
			case "target-info-with-new-commit":
				c.commit(boNav, "L1", boOrdinaryPage, boOrdinaryOrigin)
				if nt.commits != 1 || !nt.originProof {
					t.Fatal("ordinary document did not commit")
				}
			case "target-info-for-destroyed-target":
				c.feed(boEvent("RELAY", "Target.targetDestroyed", map[string]any{"targetId": boTarget}))
				if !target.gone || c.nt() != nil {
					t.Fatal("target was not destroyed")
				}
			}
			detaches := len(c.detached)
			c.releaseSetupInfo()
			if !nt.done || !nt.historyLocked || c.frameReads != 0 {
				t.Fatalf("target info settlement: done=%t locked=%t frame reads=%d", nt.done, nt.historyLocked, c.frameReads)
			}
			if stage == "target-info-url" {
				if len(c.detached) != detaches+1 {
					t.Fatalf("target info reply detaches: %v", c.detached[detaches:])
				}
				c.requireProtected(boClient)
				return
			}
			if target.protected || len(c.detached) != detaches {
				t.Fatalf("target info marked or detached the target: protected=%t detaches=%v", target.protected, c.detached)
			}
			if stage == "target-info-with-new-commit" && (c.nt() != nt || nt.documentURL != boOrdinaryPage || c.g.sessions[boClient] == nil) {
				t.Fatal("ordinary document or session did not survive the reply")
			}
			if stage == "target-info-for-destroyed-target" && (!target.gone || c.nt() != nil) {
				t.Fatal("target info registered a destroyed target")
			}
		})
	}
}

func TestBlankOriginProtectedCommit(t *testing.T) {
	t.Run("ordinary", boControl)
	for _, tc := range []struct{ name, url, origin string }{
		{"protected-origin", "about:blank", boSevenOrigin},
		{"protected-url", boSevenPage, boOrdinaryOrigin},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := boUnreadable(t, "about:blank", false)
			c.settleUnreadable()
			c.autoAttach(boSecond, false)
			pending := map[string]int64{}
			for _, sid := range []string{boClient, boSecond} {
				id, out, _ := c.send(sid, "Runtime.runIfWaitingForDebugger", nil)
				if _, owned := c.g.pending[callKey{sid, id}]; !owned || !strings.HasPrefix(out, "forward ") {
					t.Fatalf("resume on %s: want an owned pending command, got %s", sid, out)
				}
				pending[sid] = id
			}
			if len(c.detached) != 0 {
				t.Fatalf("sessions detached during setup: %v", c.detached)
			}
			if got := c.commit(boNav, "L1", tc.url, tc.origin); len(got) != 0 {
				t.Fatalf("protected commit reached the client: %q", got)
			}
			c.requireProtected(boClient, boSecond)
			c.requireUnproven()
			for _, sid := range []string{boClient, boSecond} {
				c.feed(boEvent("", "Target.detachedFromTarget", map[string]any{"sessionId": sid, "targetId": boTarget}))
				if !c.g.gone[sid] {
					t.Fatalf("session %s did not detach", sid)
				}
				if got := c.feed(boReply(pending[sid], sid, map[string]any{})); len(got) != 0 {
					t.Fatalf("reply on %s reached the client: %q", sid, got)
				}
			}
		})
	}
}

func TestBlankOriginOpaque(t *testing.T) {
	t.Run("ordinary", boControl)
	for _, tc := range []struct{ name, origin string }{{"empty-scheme", "://"}, {"null", "null"}} {
		t.Run(tc.name, func(t *testing.T) {
			c := boNew(t, "about:blank")
			c.frameOrigin = tc.origin
			c.attach(false)
			c.requireForwarded(boClient, "Page.enable")
		})
	}
}

func TestBlankOriginInFlight(t *testing.T) {
	t.Run("ordinary", boControl)
	t.Run("protected-document", func(t *testing.T) {
		c := boUnreadable(t, "about:blank", true)
		c.settleUnreadable()
		c.requireUnproven()
		id, out, _ := c.send(boClient, "Runtime.runIfWaitingForDebugger", nil)
		if !strings.HasPrefix(out, "forward ") {
			t.Fatalf("want forwarded, got %s", out)
		}
		if _, pending := c.g.pending[callKey{boClient, id}]; !pending {
			t.Fatal("forwarded command was not in flight")
		}
		c.commit(boNav, "L1", boSevenPage, boOrdinaryOrigin)
		c.requireProtected(boClient)
		answer := string(boReply(id, boClient, map[string]any{}))
		if got := c.feed([]byte(answer)); len(got) != 0 && (len(got) != 1 || got[0] != string(refusal(id, boClient, boProtected))) {
			t.Fatalf("in-flight reply reached the client: %q", got)
		}
	})
}

func TestBlankOriginDestroyed(t *testing.T) {
	t.Run("ordinary", boControl)
	for _, tc := range []struct{ name, url, origin string }{
		{"pending-frame", "about:blank", boOrdinaryOrigin},
		{"protected-frame", boSevenPage, boSevenOrigin},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := boNew(t, "about:blank")
			c.frameMode = "hold"
			c.attach(false)
			nt := c.nt()
			c.feed(boEvent("RELAY", "Target.targetDestroyed", map[string]any{"targetId": boTarget}))
			historyReads, detaches := c.historyReads, len(c.detached)
			if got := c.releaseHeld("answer", tc.url, tc.origin); len(got) != 0 {
				t.Fatalf("late frame reply reached the client: %q", got)
			}
			if nt.originProof || c.historyReads != historyReads || len(c.detached) != detaches {
				t.Fatalf("late reply changed proof, history reads, or detaches: %t, %d, %v", nt.originProof, c.historyReads, c.detached)
			}
			if target := c.target(); target == nil || !target.gone || target.protected || c.nt() != nil || c.g.navSessions[boNav] != nil {
				t.Fatal("late frame reply left target or session state")
			}
		})
	}
}

func TestBlankOriginWaitingForDebugger(t *testing.T) {
	t.Run("ordinary", boControl)
	t.Run("resume", func(t *testing.T) {
		c := boUnreadable(t, "about:blank", true)
		c.requireWait(boClient, "Page.enable")
		c.settleUnreadable()
		c.requireRefused(boClient, "Page.enable", boUnproven)
		c.requireForwarded(boClient, "Runtime.runIfWaitingForDebugger")
		c.feed(c.contextEvent(boOrdinaryOrigin))
		if origin := c.nt().defaultOrigin; origin != boOrdinaryOrigin {
			t.Fatalf("default origin for resumed session: %q", origin)
		}
		c.requireForwarded(boClient, "Page.enable")
	})
	t.Run("non-waiting-resume", func(t *testing.T) {
		c := boUnreadable(t, "about:blank", false)
		c.settleUnreadable()
		c.requireUnproven()
		c.requireForwarded(boClient, "Runtime.runIfWaitingForDebugger")
		for _, method := range []string{"Page.enable", "Runtime.enable", "Network.enable", "Runtime.evaluate"} {
			c.requireRefused(boClient, method, boUnproven)
		}
	})
}

func TestBlankOriginReadBound(t *testing.T) {
	t.Run("ordinary", boControl)
	for _, tc := range []struct{ name, url string }{{"blank-url", "about:blank"}, {"empty-url", ""}} {
		t.Run(tc.name, func(t *testing.T) {
			c := boNew(t, tc.url)
			c.frameMode = "error"
			c.scheduler()
			if tc.url == "" {
				c.announce()
				c.startSetup()
			} else {
				c.attach(false)
			}
			if got := c.drain(maxOriginReads + 1); got != maxOriginReads-1 || c.frameReads != maxOriginReads || len(c.scheduled) != 0 {
				t.Fatalf("got %d retries, %d frame reads, %d scheduled; want %d frame reads in total", got, c.frameReads, len(c.scheduled), maxOriginReads)
			}
			if nt := c.nt(); nt == nil || !nt.done || nt.failed {
				t.Fatalf("target setup did not settle: %+v", nt)
			}
			if tc.url == "" {
				id, out := c.browserAttach()
				if want := boRefusal(id, "", boUnproven); out != want {
					t.Fatalf("browser attach: got %s; want %s", out, want)
				}
			} else {
				c.requireRefused(boClient, "Page.enable", boUnproven)
			}
		})
	}
}

func TestBlankOriginProtectedTarget(t *testing.T) {
	t.Run("ordinary", boControl)
	t.Run("protected-url", func(t *testing.T) {
		c := boNew(t, boSevenPage)
		c.announce()
		if got := c.autoAttach(boClient, false); len(got) != 0 {
			t.Fatalf("protected target attach reached the client: %q", got)
		}
		id, out := c.browserAttach()
		if want := boRefusal(id, "", boProtected); out != want {
			t.Fatalf("browser attach: got %s; want %s", out, want)
		}
	})
	t.Run("protected-history", func(t *testing.T) {
		c := boNew(t, "about:blank")
		c.history = append([]map[string]any{{"id": 2, "url": boSevenPage, "userTypedURL": boSevenPage}}, c.history...)
		c.frameMode = "hold"
		c.attach(false)
		c.requireWait(boClient, "Page.enable")
		c.releaseHeld("answer", "about:blank", boOrdinaryOrigin)
		c.requireRefused(boClient, "Runtime.evaluate", boHistory)
	})
}

func TestBlankOriginCommitScope(t *testing.T) {
	t.Run("ordinary", boControl)
	for _, tc := range []struct{ name, frame, parent, origin string }{
		{"no-origin", boTarget, "", ""},
		{"other-frame", "BO-OTHER", "", boOrdinaryOrigin},
		{"child-frame", "BO-CHILD", boTarget, boOrdinaryOrigin},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := boUnreadable(t, "about:blank", false)
			c.settleUnreadable()
			c.commitFrame(boNav, tc.frame, tc.parent, "L1", boOrdinaryPage, tc.origin, "")
			c.requireUnproven()
			c.requireRefused(boClient, "Page.enable", boUnproven)
			c.commit(boNav, "L2", boOrdinaryPage, boOrdinaryOrigin)
			c.requireForwarded(boClient, "Page.enable")
		})
	}
}

func TestBlankOriginFrameEvidence(t *testing.T) {
	t.Run("ordinary", boControl)
	t.Run("target-info-url", func(t *testing.T) {
		c := boNew(t, "about:blank")
		c.setupInfoURL = boOrdinaryPage
		c.frameMode = "hold"
		c.attach(false)
		c.requireWait(boClient, "Page.enable")
		c.releaseHeld("answer", boOrdinaryPage, boOrdinaryOrigin)
		c.requireForwarded(boClient, "Page.enable")
		if c.frameReads != 1 {
			t.Fatalf("ordinary target info: got %d frame reads, want 1", c.frameReads)
		}
	})
	t.Run("other-frame", func(t *testing.T) {
		c := boNew(t, "about:blank")
		c.frameID = "BO-OTHER"
		c.scheduler()
		c.attach(false)
		c.settleUnreadable()
		c.requireUnproven()
		c.requireRefused(boClient, "Page.enable", boUnproven)
	})
}

func TestBlankOriginErrorDocument(t *testing.T) {
	t.Run("ordinary", boControl)
	t.Run("frame-read", func(t *testing.T) {
		c := boNew(t, "")
		c.frameURL, c.frameOrigin, c.unreachable = boErrorDocument, "://", boOrdinaryPage
		c.announce()
		c.startSetup()
		c.requireUnproven()
		id, out := c.browserAttach()
		if want := boRefusal(id, "", boUnproven); out != want {
			t.Fatalf("browser attach: got %s; want %s", out, want)
		}
	})
	t.Run("commit", func(t *testing.T) {
		c := boUnreadable(t, "about:blank", false)
		c.settleUnreadable()
		c.commitFrame(boNav, boTarget, "", "L1", boErrorDocument, "://", boOrdinaryPage)
		c.requireUnproven()
		c.requireRefused(boClient, "Page.enable", boUnproven)
	})
	t.Run("context", func(t *testing.T) {
		c := boUnreadable(t, "about:blank", false)
		c.settleUnreadable()
		c.feed(c.contextEvent(boErrorDocument))
		c.requireUnproven()
		c.requireRefused(boClient, "Page.enable", boUnproven)
	})
	t.Run("frame-protected-origin", func(t *testing.T) {
		c := boNew(t, "about:blank")
		c.frameURL, c.frameOrigin = boErrorDocument, boSevenOrigin
		c.attach(false)
		c.requireUnproven()
		if c.target().protected || len(c.detached) != 0 {
			t.Fatalf("error document marked or detached the target: %v", c.detached)
		}
		c.requireRefused(boClient, "Page.enable", boUnproven)
	})
	t.Run("protected-unreachable", func(t *testing.T) {
		c := boNew(t, "about:blank")
		c.frameURL, c.frameOrigin, c.unreachable = boErrorDocument, "://", boSevenPage
		c.attach(false)
		c.requireUnproven()
		if c.target().protected || len(c.detached) != 0 {
			t.Fatalf("unreachable URL marked or detached the target: %v", c.detached)
		}
		c.requireRefused(boClient, "Page.enable", boUnproven)
	})
	t.Run("ordinary-proof", func(t *testing.T) {
		c := boUnreadable(t, "about:blank", false)
		c.settleUnreadable()
		c.commitFrame(boNav, boTarget, "", "L1", boErrorDocument, "://", boOrdinaryPage)
		c.requireRefused(boClient, "Page.enable", boUnproven)
		c.g.setErrorProofLocked(boTarget, errorProofOrdinary)
		if !c.nt().originProof {
			t.Fatal("ordinary error proof did not record origin proof")
		}
		id, out, _ := c.send(boClient, "Page.enable", nil)
		if _, owned := c.g.pending[callKey{boClient, id}]; !owned || !strings.HasPrefix(out, "forward ") {
			t.Fatalf("ordinary error proof: want an owned pending command, got %s", out)
		}
		c.g.resetFailedLoadProofLocked(boTarget)
		if c.g.errorProofOfLocked(boTarget) != errorProofNone || c.g.originUnprovenLocked(c.nt()) {
			t.Fatal("origin proof did not survive the error proof reset")
		}
		answer := boReply(id, boClient, map[string]any{})
		if got := c.feed(answer); len(got) != 1 || got[0] != string(answer) {
			t.Fatalf("reply with reset error proof: %q", got)
		}
		c.requireForwarded(boClient, "Page.enable")
	})
}

func TestBlankOriginStickyProof(t *testing.T) {
	t.Run("ordinary", boControl)
	for _, tc := range []struct {
		name, method string
		params       map[string]any
	}{
		{"context-destroyed", "Runtime.executionContextDestroyed", map[string]any{"executionContextId": 1}},
		{"contexts-cleared", "Runtime.executionContextsCleared", nil},
		{"commit-without-origin", "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := boUnreadable(t, "about:blank", false)
			c.settleUnreadable()
			if tc.method != "" {
				c.feed(c.contextEvent(boOrdinaryOrigin))
				c.requireForwarded(boClient, "Page.enable")
				c.feed(boEvent(boNav, tc.method, tc.params))
				if c.nt().defaultOrigin != "" {
					t.Fatal("the default context is still present")
				}
			} else {
				c.commit(boNav, "L1", boOrdinaryPage, boOrdinaryOrigin)
				c.requireForwarded(boClient, "Page.enable")
				c.commit(boNav, "L2", boOrdinaryPage, "")
			}
			c.requireForwarded(boClient, "Page.enable")
		})
	}
}

func TestBlankOriginSessionEvents(t *testing.T) {
	t.Run("ordinary", boControl)
	t.Run("received-message", func(t *testing.T) {
		c := boUnreadable(t, "about:blank", false)
		c.settleUnreadable()
		raw := boEvent("", "Target.receivedMessageFromTarget", map[string]any{"sessionId": boClient, "targetId": boTarget, "message": "{}"})
		if got := c.feed(raw); len(got) != 0 {
			t.Fatalf("received message reached the client: %q", got)
		}
		c.commit(boNav, "L1", boOrdinaryPage, boOrdinaryOrigin)
		if got := c.feed(raw); len(got) != 1 || got[0] != string(raw) {
			t.Fatalf("confirmed received message did not forward: %q", got)
		}
	})
	t.Run("nested-attach-and-detach", func(t *testing.T) {
		c := boUnreadable(t, "about:blank", false)
		c.settleUnreadable()
		got := c.feed(boEvent(boClient, "Target.attachedToTarget", map[string]any{"sessionId": boSecond, "targetInfo": c.info()}))
		if s := c.g.sessions[boSecond]; len(got) != 0 || s == nil || s.parent != boClient {
			t.Fatalf("nested session registration: delivered=%q session=%+v", got, s)
		}
		c.requireRefused(boSecond, "Page.enable", boUnproven)
		c.feed(boEvent(boClient, "Target.detachedFromTarget", map[string]any{"sessionId": boSecond, "targetId": boTarget}))
		if c.g.sessions[boSecond] != nil || !c.g.gone[boSecond] {
			t.Fatal("nested detach did not retire the session")
		}
	})
}

func TestBlankOriginProvenReadBudget(t *testing.T) {
	t.Run("ordinary", boControl)
	t.Run("context-during-read", func(t *testing.T) {
		c := boNew(t, "about:blank")
		c.frameMode = "hold"
		c.scheduler()
		c.attach(false)
		c.feed(c.contextEvent(boOrdinaryOrigin))
		c.releaseHeld("error", "", "")
		if nt := c.nt(); nt.originReads != 0 || len(c.scheduled) != 1 {
			t.Fatalf("proof during frame read: count=%d scheduled=%d", nt.originReads, len(c.scheduled))
		}
		if got := c.drain(1); got != 1 || len(c.scheduled) != 0 {
			t.Fatalf("proof during frame read: ran %d retries, %d remain", got, len(c.scheduled))
		}
		c.requireForwarded(boClient, "Page.enable")
	})
}

func TestBlankOriginLeaseOrder(t *testing.T) {
	t.Run("ordinary", boControl)
	t.Run("context-during-runtime-enable", func(t *testing.T) {
		c := boNew(t, "about:blank")
		c.holdNavAttach = true
		c.defaultOnEnable = boOrdinaryOrigin
		c.announce()
		id, out, _ := c.send("", "Target.createTarget", map[string]any{"url": "about:blank"})
		if !strings.HasPrefix(out, "forward ") {
			t.Fatalf("create target: got %s", out)
		}
		if got := c.feed(boReply(id, "", map[string]any{"targetId": boTarget})); len(got) != 1 {
			t.Fatalf("create reply: got %q", got)
		}
		cmd, wait := c.parkedAttach()
		navID, method, session, _ := boFields(c.navAttach)
		if method != "Target.attachToTarget" || session != "RELAY" {
			t.Fatalf("navigation attach: %s", c.navAttach)
		}
		c.holdNavAttach = false
		c.feed(boReply(navID, session, map[string]any{"sessionId": boNav}))
		if c.frameReads != 0 {
			t.Fatalf("context during Runtime.enable: got %d setup frame reads", c.frameReads)
		}
		c.releaseAttach(cmd, wait)
		c.autoAttach(boClient, false)
		if got := c.feed(boReply(cmd.id, "", map[string]any{"sessionId": boClient})); len(got) != 1 {
			t.Fatalf("attach reply: got %q", got)
		}
		c.requireForwarded(boClient, "Page.enable")
		c.requireForwarded(boClient, "Runtime.enable")
		if _, out, _ := c.send(boClient, "Page.navigate", map[string]any{"url": boOrdinaryPage}); !strings.HasPrefix(out, "forward ") {
			t.Fatalf("navigate: got %s", out)
		}
	})
}

func TestBlankOriginFrameSequence(t *testing.T) {
	t.Run("ordinary", boControl)
	for _, tc := range []struct {
		name, firstOrigin, nextOrigin string
		protected                     bool
	}{
		{"ordinary-then-protected", boOrdinaryOrigin, boSevenOrigin, true},
		{"protected-then-ordinary", boSevenOrigin, boOrdinaryOrigin, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := boNew(t, "about:blank")
			c.frameMode = "hold"
			c.scheduler()
			c.attach(false)
			c.commit(boNav, "L1", boOrdinaryPage, "")
			c.releaseHeld("answer", "about:blank", tc.firstOrigin)
			if nt := c.nt(); nt.done || nt.originProof || c.target().protected || len(c.detached) != 0 || len(c.scheduled) != 1 {
				t.Fatalf("stale frame read changed setup: done=%t proof=%t protected=%t detaches=%v retries=%d", nt.done, nt.originProof, c.target().protected, c.detached, len(c.scheduled))
			}
			c.frameOrigin = tc.nextOrigin
			if c.drain(1) != 1 || c.frameReads != 2 || !c.nt().done {
				t.Fatalf("fresh frame read: reads=%d settled=%t", c.frameReads, c.nt().done)
			}
			if tc.protected {
				c.requireProtected(boClient)
			} else {
				c.requireForwarded(boClient, "Page.enable")
			}
		})
	}
}

func TestBlankOriginErrorRecovery(t *testing.T) {
	probes := []struct {
		method string
		label  string
		params map[string]any
	}{
		{"Page.navigate", "Page.navigate (ordinary)", map[string]any{"url": boOrdinaryPage}},
		{"Page.navigate", "Page.navigate (protected)", map[string]any{"url": boSevenPage}},
		{"Page.reload", "", nil},
		{"Page.navigateToHistoryEntry", "", map[string]any{"entryId": 1}},
		{"Page.close", "", nil},
		{"Page.getNavigationHistory", "", nil},
		{"Page.getFrameTree", "", nil},
		{"Page.getResourceTree", "", nil},
		{"Page.enable", "", nil},
		{"Runtime.enable", "", nil},
		{"Runtime.evaluate", "", map[string]any{"expression": "0"}},
		{"DOM.enable", "", nil},
		{"DOM.getDocument", "", nil},
		{"DOM.querySelector", "", map[string]any{"nodeId": 1, "selector": "body"}},
		{"Page.captureScreenshot", "", nil},
		{"Page.printToPDF", "", nil},
		{"Input.dispatchMouseEvent", "", map[string]any{"type": "mouseMoved", "x": 0, "y": 0}},
		{"Input.insertText", "", map[string]any{"text": "sample"}},
		{"Network.enable", "", nil},
		{"Fetch.enable", "", nil},
		{"Target.getTargets", "", nil},
		{"Target.getTargetInfo", "", map[string]any{"targetId": boTarget}},
		{"Target.attachToTarget", "", map[string]any{"targetId": boTarget, "flatten": true}},
		{"Target.createTarget", "", map[string]any{"url": "about:blank"}},
		{"Target.closeTarget", "", map[string]any{"targetId": boTarget}},
		{"Target.setAutoAttach", "", map[string]any{"autoAttach": true, "flatten": true, "waitForDebuggerOnStart": false}},
		{"Target.detachFromTarget", "", map[string]any{"sessionId": boClient}},
		{"Runtime.runIfWaitingForDebugger", "", nil},
		{"Page.addScriptToEvaluateOnNewDocument", "", map[string]any{"source": "0"}},
		{"Page.setLifecycleEventsEnabled", "", map[string]any{"enabled": true}},
	}
	rows := []struct {
		name      string
		blank     bool
		forwarded []string
	}{
		{"blank", true, []string{"Page.navigate (ordinary)", "Page.reload", "Page.navigateToHistoryEntry", "Page.close"}},
		{"ordinary", false, []string{
			"Page.navigate (ordinary)", "Page.reload", "Page.navigateToHistoryEntry", "Page.close",
			"Page.getNavigationHistory", "Page.getFrameTree", "Page.enable", "Runtime.enable", "Network.enable",
			"Fetch.enable", "Target.getTargetInfo", "Target.closeTarget", "Target.detachFromTarget",
		}},
	}
	observed := map[string][]string{}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			var c *boChrome
			if row.blank {
				c = boUnreadable(t, "about:blank", false)
				c.settleUnreadable()
			} else {
				c = boNew(t, boOrdinaryPage)
				c.attach(false)
			}
			failedURL := boSevenPage + "failed"
			c.commitFrame(boNav, boTarget, "", "L1", boErrorDocument, "://", failedURL)
			if nt := c.nt(); !nt.done || c.target().protected || nt.errorURL != failedURL {
				t.Fatal("error document did not enter the recovery state")
			}
			if row.blank {
				c.requireUnproven()
			}

			for _, probe := range probes {
				label := probe.label
				if label == "" {
					label = probe.method
				}
				id, _, v := c.send(boClient, probe.method, probe.params)
				if v.history != nil {
					result := map[string]any{"entries": []map[string]any{{"id": 1, "url": boOrdinaryPage}}}
					v = c.g.afterHistory(v.history, message{Result: encode(result)}, true)
				}
				if v.closeProof != nil {
					frame := map[string]any{"id": boTarget, "url": boErrorDocument, "securityOrigin": "://", "unreachableUrl": failedURL}
					result := map[string]any{"frameTree": map[string]any{"frame": frame}}
					v = c.g.afterCloseProof(v.closeProof, message{Result: encode(result)}, true)
				}
				if v.forward != nil {
					observed[row.name] = append(observed[row.name], label)
					if row.blank {
						domain, _, _ := strings.Cut(probe.method, ".")
						switch domain {
						case "Runtime", "DOM", "Input":
							t.Errorf("blank recovery forwarded %s", label)
						}
						switch probe.method {
						case "Page.captureScreenshot", "Page.printToPDF", "Page.getFrameTree", "Page.getResourceTree", "Page.getNavigationHistory":
							t.Errorf("blank recovery forwarded %s", label)
						}
					}
				} else {
					var reply message
					if err := json.Unmarshal(v.reply, &reply); err != nil || reply.Error == nil {
						t.Errorf("%s: expected a forward or refusal, got %s", label, v.reply)
					}
				}
				if probe.method == "Page.getNavigationHistory" {
					if row.blank {
						if want := refusal(id, boClient, boUnproven); string(v.reply) != string(want) {
							t.Errorf("blank history reply: got %s, want %s", v.reply, want)
						}
					} else if v.forward != nil {
						c.requireRecoveryHistoryScrub(id, failedURL)
					}
				}
			}
			if got := observed[row.name]; !slices.Equal(got, row.forwarded) {
				t.Errorf("forwarded commands: got %v, want %v", got, row.forwarded)
			}
		})
	}
	for _, label := range observed["blank"] {
		if !slices.Contains(observed["ordinary"], label) {
			t.Errorf("blank recovery forwarded %s outside the ordinary set", label)
		}
	}
}

func (c *boChrome) requireRecoveryHistoryScrub(id int64, failedURL string) {
	c.t.Helper()
	reply := func(url, unreachable, title string) []byte {
		entry := map[string]any{"id": 1, "url": url, "userTypedURL": url, "unreachableUrl": unreachable, "title": title, "transitionType": "typed"}
		return boReply(id, boClient, map[string]any{"currentIndex": 0, "entries": []map[string]any{entry}})
	}
	got := c.feed(reply(boSevenPage+"recorded", failedURL, "Example"))
	if len(got) != 1 {
		c.t.Fatalf("history reply: want one result, got %q", got)
	}
	written := c.g.scrub([]byte(got[0]))
	want := reply(boSevenOrigin, boSevenOrigin, "")
	if string(written) != string(want) {
		c.t.Fatalf("history scrub: got %s, want %s", written, want)
	}
}
