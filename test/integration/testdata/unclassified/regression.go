package cdp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/protect"
)

const (
	ucPage      = "UC-PAGE"
	ucClient    = "UC-CLIENT"
	ucOrdinary  = "https://ordinary.test/page"
	ucOrigin    = "https://ordinary.test"
	ucSeven     = "https://seven.sliccy.ai/"
	ucSevenOrig = "https://seven.sliccy.ai"
	ucErrorDoc  = "chrome-error://chromewebdata/"
	ucTitle     = "Ordinary failure"
	ucMarker    = "uc-carrier-text"
)

var ucNetCalls atomic.Int64

var errUcBlocked = errors.New("unclassified: network blocked")

type ucBlockedTransport struct{}

func (ucBlockedTransport) RoundTrip(*http.Request) (*http.Response, error) {
	ucNetCalls.Add(1)
	return nil, errUcBlocked
}

func ucIsolate(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "unclassified-")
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
	ucNetCalls.Store(0)
	http.DefaultTransport = ucBlockedTransport{}
	net.DefaultResolver = &net.Resolver{PreferGo: true, Dial: func(context.Context, string, string) (net.Conn, error) {
		ucNetCalls.Add(1)
		return nil, errUcBlocked
	}}
	t.Cleanup(func() {
		http.DefaultTransport, net.DefaultResolver = transport, resolver
		if n := ucNetCalls.Load(); n != 0 {
			t.Errorf("the row reached the network stubs %d times", n)
		}
	})
	return dir
}

type ucChrome struct {
	t                *testing.T
	g                *guard
	infos            map[string]map[string]any
	frames           map[string]map[string]any
	frameReads       int
	frameErr         map[string]bool
	infoErr          map[string]bool
	history          map[string][]map[string]any
	holdAgent        bool
	holdEnable       bool
	holdReaderPage   bool
	heldReaderPage   []byte
	heldEnable       []byte
	heldAgent        []byte
	emptySetupURL    bool
	startupHistories int
	startup          bool
	heldFrame        map[string][]byte
	holdFrame        map[string]bool
	client           []string
	detached         []string
	next             int64
}

func ucNew(t *testing.T) *ucChrome {
	t.Helper()
	ucIsolate(t)
	o, err := protect.New([]string{"https://seven.sliccy.ai", "https://vault.sliccy.ai"})
	if err != nil {
		t.Fatal(err)
	}
	c := &ucChrome{t: t, infos: map[string]map[string]any{}, frames: map[string]map[string]any{}, frameErr: map[string]bool{}, infoErr: map[string]bool{}, history: map[string][]map[string]any{}, heldFrame: map[string][]byte{}, holdFrame: map[string]bool{}, next: 100}
	c.g = newGuard(o, nil)
	c.g.relaySession = "RELAY"
	c.g.scheduleInitial = func(*navTarget) {}
	return c
}

func ucNav(target string) string { return "NAV-" + target }

func ucFields(raw []byte) (id int64, method, session string, params map[string]any) {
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

func ucReply(id int64, session string, result any) []byte {
	m := map[string]any{"id": id, "result": result}
	if session != "" {
		m["sessionId"] = session
	}
	return encode(m)
}

func ucError(id int64, session string) []byte {
	m := map[string]any{"id": id, "error": map[string]any{"code": -32000, "message": "not available"}}
	if session != "" {
		m["sessionId"] = session
	}
	return encode(m)
}

func ucEvent(session, method string, params map[string]any) []byte {
	m := map[string]any{"method": method, "params": params}
	if session != "" {
		m["sessionId"] = session
	}
	return encode(m)
}

func (c *ucChrome) feed(raw []byte) []string {
	return c.take(c.g.fromBrowser(raw))
}

func (c *ucChrome) take(v browserVerdict) []string {
	var got []string
	if v.forward != nil {
		out := c.g.scrub(v.forward)
		c.g.finishPublication(c.g.beginPublication(v.forward, out), len(out) != 0)
		got = append(got, string(out))
	}
	for _, p := range v.page {
		out := c.g.scrub(p)
		c.g.finishPublication(c.g.beginPublication(p, out), len(out) != 0)
		got = append(got, string(out))
	}
	c.client = append(c.client, got...)
	c.outbound(v.send)
	return got
}

func (c *ucChrome) targetOfNav(session string) string {
	return strings.TrimPrefix(session, "NAV-")
}

func (c *ucChrome) outbound(send [][]byte) {
	for _, raw := range send {
		id, method, session, params := ucFields(raw)
		switch {
		case method == "Target.detachFromTarget":
			if s, _ := params["sessionId"].(string); s != "" {
				c.detached = append(c.detached, s)
			}
			if id != 0 {
				c.feed(ucReply(id, session, map[string]any{}))
			}
		case method == "Runtime.runIfWaitingForDebugger":
			if id != 0 {
				c.feed(ucReply(id, session, map[string]any{}))
			}
		case session == "RELAY" && method == "Target.attachToTarget":
			target, _ := params["targetId"].(string)
			sid := ucNav(target)
			if t := c.g.targets[target]; t != nil && t.originProbe != nil && t.originProbe.read == (callKey{session, id}) {
				sid = "READ-" + itoa(id)
			}
			c.feed(ucReply(id, session, map[string]any{"sessionId": sid}))
		case session == "RELAY" && method == "Target.getTargetInfo":
			target, _ := params["targetId"].(string)
			if c.infoErr[target] || c.infos[target] == nil {
				c.feed(ucError(id, session))
				continue
			}
			info := c.infos[target]
			if c.emptySetupURL || c.startup && c.startupHistories < 3 {
				info = map[string]any{"targetId": target, "type": "page", "url": ""}
			}
			c.feed(ucReply(id, session, map[string]any{"targetInfo": info}))
		case c.holdReaderPage && method == "Page.enable" && c.g.iframeReaders[session] != nil:
			c.heldReaderPage = raw
		case c.holdEnable && method == "Runtime.enable" && c.g.iframeReaders[session] != nil:
			c.heldEnable = raw
		case c.holdAgent && strings.HasPrefix(session, "NAV-") && method == "Page.enable":
			c.heldAgent = raw
		case strings.HasPrefix(session, "NAV-") && method == "Page.getNavigationHistory":
			target := c.targetOfNav(session)
			entries := c.history[target]
			if c.startup {
				c.startupHistories++
				switch c.startupHistories {
				case 1:
					entries = []map[string]any{}
				case 2:
					c.feed(ucError(id, session))
					continue
				}
			}
			if entries == nil {
				url, _ := c.infos[target]["url"].(string)
				if url == "" {
					url = "about:blank"
				}
				entries = []map[string]any{{"id": 1, "url": url, "userTypedURL": url, "title": "", "transitionType": "typed"}}
			}
			c.feed(ucReply(id, session, map[string]any{"currentIndex": len(entries) - 1, "entries": entries}))
		case (strings.HasPrefix(session, "NAV-") || c.g.iframeReaders[session] != nil) && method == "Page.getFrameTree":
			target := c.targetOfNav(session)
			if t := c.g.iframeReaders[session]; t != nil {
				target = t.id
			}
			if c.holdFrame[target] {
				c.heldFrame[target] = raw
				continue
			}
			c.feed(c.frameReply(id, session, target))
		case id != 0 && (strings.HasPrefix(session, "NAV-") || session == "RELAY" || c.g.iframeReaders[session] != nil):
			c.feed(ucReply(id, session, map[string]any{}))
		}
	}
}

func (c *ucChrome) frameReply(id int64, session, target string) []byte {
	c.frameReads++
	if c.frameErr[target] {
		return ucError(id, session)
	}
	f := c.frames[target]
	if f == nil {
		url, _ := c.infos[target]["url"].(string)
		f = map[string]any{"id": target, "loaderId": "L0", "url": url, "securityOrigin": ucOrigin, "mimeType": "text/html"}
	}
	return ucReply(id, session, map[string]any{"frameTree": map[string]any{"frame": f}})
}

func (c *ucChrome) releaseFrame(target string, frame map[string]any) []string {
	c.t.Helper()
	raw := c.heldFrame[target]
	if raw == nil {
		c.t.Fatalf("no held frame read for %s", target)
	}
	delete(c.heldFrame, target)
	c.holdFrame[target] = false
	c.frames[target] = frame
	id, _, session, _ := ucFields(raw)
	return c.feed(c.frameReply(id, session, target))
}

func (c *ucChrome) target(id, typ, url string, extra map[string]any) map[string]any {
	info := map[string]any{"targetId": id, "type": typ, "url": url, "title": "", "browserContextId": "CTX", "attached": true}
	for k, v := range extra {
		info[k] = v
	}
	c.infos[id] = info
	c.feed(ucEvent("RELAY", "Target.targetCreated", map[string]any{"targetInfo": info}))
	return info
}

func (c *ucChrome) attach(session, target, parent string) []string {
	m := map[string]any{"sessionId": session, "waitingForDebugger": false, "targetInfo": c.infos[target]}
	return c.feed(ucEvent(parent, "Target.attachedToTarget", m))
}

func (c *ucChrome) page(url string) {
	c.t.Helper()
	c.target(ucPage, "page", url, nil)
	c.attach(ucClient, ucPage, "")
	if c.g.sessions[ucClient] == nil {
		c.t.Fatalf("client session not registered: %q", c.client)
	}
}

func (c *ucChrome) command(session, method string, params map[string]any) *command {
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

func ucOpen(ch <-chan struct{}) bool {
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

func (c *ucChrome) send(session, method string, params map[string]any) (int64, string) {
	c.t.Helper()
	cmd := c.command(session, method, params)
	if ucOpen(c.g.commandWait(cmd)) {
		return cmd.id, "wait"
	}
	v := c.g.fromCommand(cmd, cmd.id, true)
	c.outbound(v.send)
	switch {
	case v.reply != nil:
		return cmd.id, "reply " + string(v.reply)
	case v.forward != nil:
		return cmd.id, "forward " + string(v.forward)
	case v.wait != nil:
		return cmd.id, "wait"
	}
	return cmd.id, "other"
}

func (c *ucChrome) forwarded(session, method string, params map[string]any) {
	c.t.Helper()
	if _, out := c.send(session, method, params); !strings.HasPrefix(out, "forward ") {
		c.t.Fatalf("%s on %s: want forwarded, got %s", method, session, out)
	}
}

func (c *ucChrome) refused(session, method, reason string) {
	c.t.Helper()
	id, out := c.send(session, method, nil)
	if want := "reply " + string(refusal(id, session, reason)); out != want {
		c.t.Fatalf("%s on %s: got %s; want %s", method, session, out, want)
	}
}

func (c *ucChrome) consoleEvent(session string) []string {
	return c.feed(ucEvent(session, "Runtime.consoleAPICalled", map[string]any{"type": "log", "args": []any{}, "executionContextId": 1, "timestamp": 1}))
}

func (c *ucChrome) treeReply(session string, tree map[string]any) string {
	c.t.Helper()
	id, out := c.send(session, "Page.getFrameTree", nil)
	if !strings.HasPrefix(out, "forward ") {
		c.t.Fatalf("Page.getFrameTree: want forwarded, got %s", out)
	}
	got := c.feed(ucReply(id, session, map[string]any{"frameTree": tree}))
	if len(got) != 1 {
		c.t.Fatalf("frame tree reply: got %q", got)
	}
	return got[0]
}

func ucFrame(id, parent, url, origin, text string) map[string]any {
	f := map[string]any{"id": id, "loaderId": "L-" + id, "url": url, "securityOrigin": origin, "mimeType": "text/html", "name": text, "domainAndRegistry": text}
	if parent != "" {
		f["parentId"] = parent
	}
	return f
}

func ucNode(f map[string]any, kids ...map[string]any) map[string]any {
	n := map[string]any{"frame": f}
	if len(kids) > 0 {
		list := make([]any, len(kids))
		for i, k := range kids {
			list[i] = k
		}
		n["childFrames"] = list
	}
	return n
}

func (c *ucChrome) failedLoadPopup(opener string) {
	c.t.Helper()
	c.holdFrame["POPUP"] = true
	c.target("POPUP", "page", ucErrorDoc, map[string]any{"openerId": opener, "title": ucTitle})
	c.attach("S-POPUP", "POPUP", "")
	if c.g.held["S-POPUP"] == nil {
		c.t.Fatalf("a failed load was not held for its frame read: %q", c.client)
	}
}

func (c *ucChrome) brReader(id string) string {
	if t := c.g.targets[id]; t != nil && t.originProbe != nil {
		return t.originProbe.session
	}
	return "NO-READER"
}

func (c *ucChrome) ordinaryBlankRead(id string) {
	c.t.Helper()
	if c.g.targets[id] == nil || c.g.targets[id].originProbe == nil {
		c.t.Fatalf("no own-origin read for blank child %s", id)
	}
	c.feed(ucEvent(c.brReader(id), "Runtime.executionContextCreated", map[string]any{"context": map[string]any{"id": 70, "origin": ucOrigin, "auxData": map[string]any{"frameId": id, "isDefault": true}}}))
	if c.g.targets[id].originProbe != nil || !c.g.targets[id].originChecked {
		c.t.Fatalf("ordinary own-origin read did not settle %s", id)
	}
}

func (c *ucChrome) attachedSeen(session string) string {
	for _, m := range c.client {
		if strings.Contains(m, `"method":"Target.attachedToTarget"`) && strings.Contains(m, `"sessionId":"`+session+`"`) {
			return m
		}
	}
	return ""
}

func TestUnclassifiedStubControl(t *testing.T) {
	dir := ucIsolate(t)
	if home := os.Getenv("HOME"); !strings.HasPrefix(home, dir) {
		t.Fatalf("HOME %q is not under the row's directory %q", home, dir)
	}
	if _, err := http.Get("http://unclassified.invalid/"); !errors.Is(err, errUcBlocked) {
		t.Fatalf("http.Get did not hit the transport blocker: %v", err)
	}
	if n := ucNetCalls.Load(); n != 1 {
		t.Fatalf("transport blocker counted %d", n)
	}
	if _, err := net.DefaultResolver.LookupHost(context.Background(), "unclassified.invalid"); err == nil {
		t.Fatal("the resolver blocker let a lookup through")
	}
	if n := ucNetCalls.Load(); n < 2 {
		t.Fatalf("resolver blocker did not count: %d", n)
	}
	ucNetCalls.Store(0)
}

func (c *ucChrome) requireProtectedRecovery() {
	c.t.Helper()
	failed := ucSeven + "missing"
	frame := ucFrame(ucPage, "", ucErrorDoc, "://", "")
	frame["unreachableUrl"] = failed
	c.feed(ucEvent(ucNav(ucPage), "Page.frameNavigated", map[string]any{"frame": frame, "type": "Navigation"}))
	if nt := c.g.navTargets[ucPage]; nt == nil || !nt.done || nt.errorURL != failed {
		c.t.Fatal("protected failed destination was not recorded")
	}
	for _, row := range []struct {
		method string
		params map[string]any
	}{
		{"Page.navigate", map[string]any{"url": ucOrdinary}}, {"Page.reload", nil},
		{"Page.navigateToHistoryEntry", map[string]any{"entryId": 1}}, {"Page.close", nil},
	} {
		cmd := c.command(ucClient, row.method, row.params)
		v := c.g.fromCommand(cmd, cmd.id, true)
		if v.history != nil {
			v = c.g.afterHistory(v.history, message{Result: encode(map[string]any{"entries": []any{map[string]any{"id": 1, "url": ucOrdinary}}})}, true)
		}
		if v.forward == nil {
			c.t.Errorf("%s: recovery not forwarded: %s", row.method, v.reply)
		}
	}
	for _, method := range []string{"Page.getNavigationHistory", "Page.enable", "Runtime.enable", "Network.enable", "Target.getTargetInfo", "Target.detachFromTarget"} {
		c.forwarded(ucClient, method, nil)
	}
	enable := c.command(ucClient, "Fetch.enable", nil)
	if v := c.g.fromCommand(enable, enable.id, true); v.wait == nil {
		c.t.Fatalf("Fetch.enable on a sealed error page whose target URL predates the commit was not held for the browser's report: %s", v.reply)
	}
	sealed := c.g.targets[ucPage]
	c.g.expireSealedURLWait(sealed, sealed.sealedURLWait)
	c.refused(ucClient, "Fetch.enable", refusedErrorPage)
	c.forwarded(ucClient, "Target.closeTarget", map[string]any{"targetId": ucPage})
	for _, method := range []string{"Runtime.evaluate", "Page.captureScreenshot", "DOM.getDocument"} {
		c.refused(ucClient, method, refusedErrorPage)
	}
	cmd := c.command(ucClient, "Page.getFrameTree", nil)
	v := c.g.fromCommand(cmd, cmd.id, true)
	if v.forward == nil {
		c.t.Fatalf("sealed root tree read not forwarded for projection: %s", v.reply)
	}
	got := c.feed(ucReply(cmd.id, ucClient, map[string]any{"frameTree": map[string]any{"frame": frame}}))
	want := fmt.Sprintf(`{"id":%d,"result":{"frameTree":{"frame":{"id":%q,"loaderId":%q,"securityOrigin":"://","unreachableUrl":%q,"url":%q}}},"sessionId":%q}`, cmd.id, ucPage, frame["loaderId"], ucSevenOrig, ucErrorDoc, ucClient)
	if len(got) != 1 || got[0] != want {
		c.t.Fatalf("expected the projected sealed root: %q, want %s", got, want)
	}
}

func (c *ucChrome) heldOrdinaryReply() (int64, browserVerdict) {
	c.t.Helper()
	id, out := c.send(ucClient, "DOM.getDocument", nil)
	if !strings.HasPrefix(out, "forward ") {
		c.t.Fatalf("ordinary control did not forward: %s", out)
	}
	v := c.g.fromBrowser(ucReply(id, ucClient, map[string]any{"root": map[string]any{"nodeName": "#document", "documentURL": ucOrdinary, "nodeId": 1}}))
	if c.g.docIdentityHolds[callKey{ucClient, id}] == nil || v.forward != nil {
		c.t.Fatal("expected an outstanding ordinary reply")
	}
	return id, v
}

func (c *ucChrome) requireBothRevoked() {
	c.t.Helper()
	if !c.g.targets[ucPage].protected {
		c.t.Fatal("target not marked")
	}
	for _, sid := range []string{ucClient, "SECOND"} {
		if !c.g.sessionRefusedLocked(sid) || !slices.Contains(c.detached, sid) {
			c.t.Fatalf("session %s not revoked and detached", sid)
		}
		c.refused(sid, "Page.enable", refusedTarget)
	}
}

func TestUnclassifiedProtected(t *testing.T) {
	for _, row := range []struct {
		name, origin string
		hidden       bool
	}{{"seven", ucSevenOrig, true}, {"rejected", "http://[::1", true}, {"ordinary", ucOrigin, false}} {
		t.Run("paused-dedicated-worker/"+row.name, func(t *testing.T) {
			c := ucNew(t)
			c.page(ucOrdinary)
			nt := c.g.navTargets[ucPage]
			nt.securityOrigin = row.origin
			nt.loaderID = "L"
			nt.documentURL = ucOrdinary
			info := c.target("W", "worker", "", nil)
			v := c.g.fromBrowser(ucEvent(ucClient, "Target.attachedToTarget", map[string]any{"sessionId": "SW", "targetInfo": info, "waitingForDebugger": true}))
			resumes := 0
			for _, raw := range v.send {
				_, method, sid, _ := ucFields(raw)
				if sid == "SW" && method == "Runtime.runIfWaitingForDebugger" {
					resumes++
				}
				if method == "Runtime.evaluate" {
					t.Fatal("paused worker runtime probed")
				}
			}
			if resumes != 1 || c.g.targets["W"].protected != row.hidden {
				t.Fatalf("worker inherited %q: resumes=%d protected=%v", row.origin, resumes, c.g.targets["W"].protected)
			}
			if row.hidden {
				if len(v.forward) != 0 || len(v.page) != 0 || c.g.sessions["SW"] != nil {
					t.Fatal("protected worker published")
				}
			} else if !strings.Contains(string(v.forward), `"waitingForDebugger":false`) || c.g.sessions["SW"] == nil {
				t.Fatal("ordinary worker remained paused or invisible")
			}
		})
	}
	t.Run("own-frame-page-events", func(t *testing.T) {
		c := ucNew(t)
		c.page(ucOrdinary)
		attached := func(id string) []string {
			return c.feed(ucEvent(ucClient, "Page.frameAttached", map[string]any{"frameId": id, "parentFrameId": "MID"}))
		}
		context := func(id, origin string, n int) []string {
			return c.feed(ucEvent(ucNav(ucPage), "Runtime.executionContextCreated", map[string]any{"context": map[string]any{"id": n, "origin": origin, "auxData": map[string]any{"isDefault": true, "frameId": id}}}))
		}
		nav := func(id, origin string) []string {
			return c.feed(ucEvent(ucClient, "Page.frameNavigated", map[string]any{"frame": ucFrame(id, "MID", "about:srcdoc", origin, "witness")}))
		}
		quiet := func(where string, got []string) {
			t.Helper()
			if len(got) != 0 {
				t.Fatalf("%s published an unclassified or protected frame event: %s", where, got)
			}
		}
		quiet("early protected attach", attached("CHILD"))
		quiet("early ordinary attach", attached("SIB"))
		quiet("early loading", c.feed(ucEvent(ucClient, "Page.frameStartedLoading", map[string]any{"frameId": "CHILD"})))
		quiet("private protected origin", context("CHILD", ucSevenOrig, 40))
		quiet("classified child lifecycle", c.feed(ucEvent(ucClient, "Page.lifecycleEvent", map[string]any{"frameId": "CHILD"})))
		quiet("same-process commit", nav("CHILD", ucSevenOrig))
		got := nav("SIB", "://")
		if len(got) != 2 || !strings.Contains(got[0], "Page.frameAttached") || !strings.Contains(got[1], "Page.frameNavigated") {
			t.Fatalf("ordinary opaque sibling lost ordered attach/commit: %s", got)
		}
		for _, method := range []string{"Page.lifecycleEvent", "Page.frameStartedLoading", "Page.frameStoppedLoading", "Page.frameRequestedNavigation", "Page.navigatedWithinDocument", "Page.frameResized", "Page.frameSubtreeWillBeDetached"} {
			quiet(method, c.feed(ucEvent(ucClient, method, map[string]any{"frameId": "CHILD"})))
			msg := ucEvent(ucClient, method, map[string]any{"frameId": "SIB"})
			if out := c.feed(msg); len(out) != 1 || out[0] != string(msg) {
				t.Fatalf("ordinary sibling event lost or changed: %s", method)
			}
		}
		quiet("new navigation of ordinary sibling", c.feed(ucEvent(ucClient, "Page.frameStartedNavigating", map[string]any{"frameId": "SIB", "url": "about:srcdoc"})))
		quiet("old ordinary proof", c.feed(ucEvent(ucClient, "Page.lifecycleEvent", map[string]any{"frameId": "SIB"})))
		quiet("new protected sibling", nav("SIB", ucSevenOrig))
		for _, reason := range []string{"swap", "remove"} {
			quiet(reason, c.feed(ucEvent(ucClient, "Page.frameDetached", map[string]any{"frameId": "CHILD", "reason": reason})))
		}
		quiet("reused id without a verdict", attached("CHILD"))
		got = context("CHILD", ucOrigin, 41)
		if len(got) != 1 || !strings.Contains(got[0], "Page.frameAttached") {
			t.Fatalf("new ordinary lifetime was not independently delivered: %s", got)
		}
		for _, id := range []string{"CHILD", "SIB"} {
			p := map[string]any{"frameId": id, "reason": "remove"}
			quiet("private detach", c.feed(ucEvent(ucNav(ucPage), "Page.frameDetached", p)))
			msg := ucEvent(ucClient, "Page.frameDetached", p)
			out := c.feed(msg)
			if id == "SIB" {
				quiet("protected client detach after private removal", out)
			} else if len(out) != 1 || out[0] != string(msg) {
				t.Fatalf("ordinary client lost detach after private removal: %s", out)
			}
		}
	})
	for _, session := range []string{ucClient, ucNav(ucPage)} {
		t.Run("document-open-"+session, func(t *testing.T) {
			c := ucNew(t)
			c.page(ucOrdinary)
			c.attach("SECOND", ucPage, "")
			f := ucFrame(ucPage, "", ucOrdinary, ucOrigin, "")
			c.feed(ucEvent(ucNav(ucPage), "Page.frameNavigated", map[string]any{"frame": f}))
			page := c.g.targets[ucPage]
			nt := c.g.navTargets[ucPage]
			rev := page.documentRevision
			commits, revision := nt.commits, nt.revision
			c.feed(ucEvent(ucNav(ucPage), "Runtime.executionContextCreated", map[string]any{"context": map[string]any{"id": 41, "uniqueId": "old-default", "origin": ucOrigin, "auxData": map[string]any{"isDefault": true, "frameId": ucPage}}}))
			if nt.defaultUnique != "old-default" || !page.ordinaryDocument.current(nt) {
				t.Fatal("ordinary document proof missing before replacement")
			}
			id, held := c.heldOrdinaryReply()
			taint := c.g.docIdentityTaint[ucPage]
			f["securityOrigin"] = ucSevenOrig
			v := c.g.fromBrowser(ucEvent(session, "Page.documentOpened", map[string]any{"frame": f}))
			if v.forward != nil || !page.protected || !c.g.sessionRefusedLocked(ucClient) || !c.g.sessionRefusedLocked("SECOND") || page.documentRevision <= rev || nt.commits <= commits || nt.revision <= revision || nt.defaultUnique != "" || page.ordinaryDocument.current(nt) || taint == c.g.docIdentityTaint[ucPage] {
				t.Fatal("root replacement did not revoke the target, both sessions and prior-document evidence")
			}
			c.take(v)
			before := len(c.client)
			c.take(held)
			if !slices.Contains(c.client[before:], string(refusal(id, ucClient, refusedTarget))) {
				t.Fatal("held reply did not resolve with a refusal")
			}
		})
	}
	for _, announce := range []struct{ name, url string }{{"ordinary", ucOrdinary}, {"blank", "about:blank"}} {
		for _, signal := range []string{"Page.frameNavigated", "Page.documentOpened", "initial-tree"} {
			sessions := []string{ucClient, ucNav(ucPage)}
			if signal == "initial-tree" {
				sessions = []string{ucNav(ucPage)}
			}
			for _, session := range sessions {
				t.Run("error-document-own-origin/"+announce.name+"/"+signal+"/"+session, func(t *testing.T) {
					c := ucNew(t)
					if signal == "initial-tree" {
						c.holdFrame[ucPage] = true
						c.emptySetupURL = true
					}
					c.page(announce.url)
					c.attach("SECOND", ucPage, "")
					if c.g.navTargets[ucPage].blankAnnounced != (announce.name == "blank") || c.g.sessions["SECOND"] == nil || c.g.sessionRefusedLocked(ucClient) || c.g.sessionRefusedLocked("SECOND") {
						t.Fatal("expected two admitted sessions before protected observation")
					}
					id, out := c.send("", "Target.attachToTarget", map[string]any{"targetId": ucPage, "flatten": true})
					if !strings.HasPrefix(out, "forward ") || c.g.attachCalls[callKey{"", id}] != ucPage {
						t.Fatal("no pending attach reply")
					}
					f := ucFrame(ucPage, "", ucErrorDoc, ucSevenOrig, "")
					f["unreachableUrl"] = ucSeven + "missing"
					if signal == "initial-tree" {
						c.releaseFrame(ucPage, f)
					} else if got := c.feed(ucEvent(session, signal, map[string]any{"frame": f})); len(got) != 0 {
						t.Fatalf("protected root event forwarded: %v", got)
					}
					c.requireBothRevoked()
					c.target(ucPage, "page", "about:blank", nil)
					c.requireBothRevoked()
					got := c.feed(ucReply(id, "", map[string]any{"sessionId": "LATE"}))
					if !slices.Contains(got, string(refusal(id, "", refusedTarget))) || c.g.sessions["LATE"] != nil {
						t.Fatalf("protected attach reply was published: %v", got)
					}
				})
			}
		}
	}
	for _, source := range []string{"target-url", "listing", "confirmation", "frame-event", "private-default"} {
		t.Run("iframe-handoff/"+source, func(t *testing.T) {
			c := ucNew(t)
			if source == "listing" {
				c.g.observeAll([]targetInfo{{Type: "iframe", TargetID: "IF", URL: ucSeven, BrowserContextID: "CTX", ParentFrameID: ucPage}, {Type: "page", TargetID: ucPage, URL: ucOrdinary, BrowserContextID: "CTX"}})
			}
			c.page(ucOrdinary)
			switch source {
			case "target-url":
				c.target("IF", "iframe", ucSeven, map[string]any{"parentFrameId": ucPage})
			case "confirmation", "frame-event", "private-default":
				c.target("IF", "iframe", "about:blank", map[string]any{"parentFrameId": ucPage})
				c.attach("S-IF", "IF", ucClient)
				c.ordinaryBlankRead("IF")
				if c.attachedSeen("S-IF") == "" || c.g.navTargets["IF"] == nil {
					t.Fatal("an ordinary own-origin read did not publish the blank child")
				}
				if source == "confirmation" {
					c.frames["IF"] = ucFrame("IF", ucPage, "about:blank", ucSevenOrig, "")
					nt := c.g.navTargets["IF"]
					c.g.beginConfirmLocked(nt)
					c.outbound(c.g.confirmTargetLocked(nt))
				}
				if source == "frame-event" {
					c.feed(ucEvent("S-IF", "Page.frameNavigated", map[string]any{"frame": ucFrame("IF", ucPage, "about:blank", ucSevenOrig, "")}))
				}
				if source == "private-default" {
					c.feed(ucEvent(ucNav("IF"), "Runtime.executionContextCreated", map[string]any{"context": map[string]any{"id": 71, "origin": ucSevenOrig, "auxData": map[string]any{"frameId": "IF", "isDefault": true}}}))
				}
			}
			if !c.g.targets["IF"].protected || !c.g.framesProtectedLocked(ucPage) {
				t.Fatal("positive own origin must lock both iframe and containing page")
			}
			c.feed(ucEvent(ucClient, "Page.frameDetached", map[string]any{"frameId": "IF", "reason": "swap"}))
			c.feed(ucEvent("RELAY", "Target.targetDestroyed", map[string]any{"targetId": "IF"}))
			c.feed(ucEvent(ucClient, "Page.frameAttached", map[string]any{"frameId": "IF", "parentFrameId": ucPage}))
			if !c.g.targets["IF"].gone || !c.g.frames[ucPage]["IF"] || !c.g.stickyFrameLocked("IF") || !c.g.framesProtectedLocked(ucPage) {
				t.Fatal("renderer loss retired a live frame's protection")
			}
			c.feed(ucEvent(ucClient, "Page.frameDetached", map[string]any{"frameId": "IF", "reason": "remove"}))
			if c.g.stickyFrameLocked("IF") || c.g.framesProtectedLocked(ucPage) {
				t.Fatal("definite removal must retire the last own-frame verdict")
			}
		})
	}
	t.Run("failed-destination-not-frame-lifetime", func(t *testing.T) {
		c := ucNew(t)
		c.page(ucOrdinary)
		f := ucFrame("IF", ucPage, ucErrorDoc, "://", "")
		f["unreachableUrl"] = ucSeven
		c.feed(ucEvent(ucClient, "Page.frameNavigated", map[string]any{"frame": f}))
		if !c.g.o.Loaded(c.g.childFrames["IF"]) || c.g.stickyFrameLocked("IF") || !c.g.carrierOwnProtected(f) {
			t.Fatal("failed destination is evidence, not the executing frame's own origin")
		}
		c.forwarded(ucClient, "Page.getFrameTree", nil)
		c.forwarded(ucClient, "Page.getResourceTree", nil)
		c.refused(ucClient, "DOM.getDocument", refusedTarget)
		f["securityOrigin"] = ucSevenOrig
		c.feed(ucEvent(ucClient, "Page.frameNavigated", map[string]any{"frame": f}))
		c.refused(ucClient, "Page.getResourceTree", refusedTarget)
	})
	for _, method := range []string{"DOM.getDocument", "DOMSnapshot.captureSnapshot"} {
		for _, phase := range []string{"answer", "release", "ordinary"} {
			t.Run("dom-publication/"+method+"/"+phase, func(t *testing.T) {
				c := ucNew(t)
				c.page(ucOrdinary)
				id, out := c.send(ucClient, method, nil)
				if !strings.HasPrefix(out, "forward ") {
					t.Fatal("ordinary control not admitted")
				}
				lock := func() {
					c.target("IF", "iframe", ucSeven, map[string]any{"parentFrameId": ucPage})
					if !c.g.framesProtectedLocked(ucPage) || c.g.sessionRefusedLocked(ucClient) {
						t.Fatal("expected live frame lock, not a refused parent session")
					}
				}
				if phase == "answer" {
					lock()
				}
				result := map[string]any{"root": map[string]any{"nodeId": 1, "nodeName": "#document", "documentURL": ucOrdinary, "children": []any{map[string]any{"frameId": "IF", "contentDocument": map[string]any{"nodeName": "#document", "documentURL": "", "baseURL": ""}}}}}
				if method == "DOMSnapshot.captureSnapshot" {
					result = map[string]any{"strings": []string{ucOrdinary, ""}, "documents": []any{map[string]any{"documentURL": 0, "baseURL": 0}, map[string]any{"documentURL": 1, "baseURL": 1}}}
				}
				v := c.g.fromBrowser(ucReply(id, ucClient, result))
				if phase == "answer" {
					if string(v.forward) != string(refusal(id, ucClient, refusedTarget)) || c.g.docIdentityHolds[callKey{ucClient, id}] != nil {
						t.Fatal("outstanding answer was not refused at the live lock")
					}
					return
				}
				if v.forward != nil || c.g.docIdentityHolds[callKey{ucClient, id}] == nil {
					t.Fatal("expected buffered ordinary reply")
				}
				if phase == "release" {
					lock()
				}
				c.client = nil
				c.take(v)
				if phase == "release" {
					if !slices.Equal(c.client, []string{string(refusal(id, ucClient, refusedTarget))}) {
						t.Fatal("held reply was not refused at publication")
					}
				} else {
					if !slices.Equal(c.client, []string{string(ucReply(id, ucClient, result))}) {
						t.Fatal("ordinary empty-URL reply was not delivered")
					}
				}
			})
		}
	}
	for _, cache := range []string{"room", "full"} {
		t.Run("same-process-sticky/"+cache, func(t *testing.T) {
			c := ucNew(t)
			c.page(ucOrdinary)
			if cache == "full" {
				for i := 0; i < 4096; i++ {
					c.g.childFrames[itoa(int64(i))] = ucOrdinary
				}
			}
			c.forwarded(ucClient, "Page.getFrameTree", nil)
			c.feed(ucEvent(ucClient, "Runtime.executionContextCreated", map[string]any{"context": map[string]any{"id": 71, "uniqueId": "local-context", "origin": ucOrigin, "auxData": map[string]any{"frameId": "LOCAL"}}}))
			if c.g.shownUniques["local-context"] != ucPage {
				t.Fatal("control context was not shown")
			}
			f := ucFrame("LOCAL", ucPage, "about:blank", ucSevenOrig, "")
			c.feed(ucEvent(ucNav(ucPage), "Page.frameNavigated", map[string]any{"frame": f}))
			if c.g.targets["LOCAL"] != nil || (c.g.childFrames["LOCAL"] == "") != (cache == "full") || !c.g.stickyFrameLocked("LOCAL") {
				t.Fatal("own-origin latch depended on a target or a cache slot")
			}
			if c.g.shownUniques["local-context"] != "" || !c.g.contextHiddenLocked(ucPage, 71) {
				t.Fatal("positive own origin did not retire shown context")
			}
			c.feed(ucEvent(ucClient, "Runtime.executionContextDestroyed", map[string]any{"executionContextId": 71, "executionContextUniqueId": "local-context"}))
			for _, ev := range []string{"Page.frameNavigated", "Page.documentOpened"} {
				f["url"], f["securityOrigin"], f["loaderId"] = ucOrdinary, ucOrigin, ev
				c.feed(ucEvent(ucClient, ev, map[string]any{"frame": f}))
				c.refused(ucClient, "Page.getResourceTree", refusedTarget)
				c.refused(ucClient, "Page.captureScreenshot", refusedTarget)
			}
			c.feed(ucEvent(ucClient, "Page.frameDetached", map[string]any{"frameId": "LOCAL", "reason": "swap"}))
			c.refused(ucClient, "DOM.getDocument", refusedTarget)
			c.feed(ucEvent(ucClient, "Page.frameDetached", map[string]any{"frameId": "LOCAL", "reason": "remove"}))
			if c.g.stickyFrameLocked("LOCAL") {
				t.Fatal("removed frame still marked")
			}
			c.forwarded(ucClient, "Page.getFrameTree", nil)
		})
	}
	for _, loss := range []string{"destroy", "clear", "guard-detach", "guard-release"} {
		t.Run("worker-witness-"+loss, func(t *testing.T) {
			c := ucNew(t)
			c.page(ucOrdinary)
			typ := "worker"
			if loss == "guard-release" {
				typ = "shared_worker"
			}
			c.target("W", typ, ucOrdinary+"/w", map[string]any{"openerId": ucPage})
			c.attach("S-W", "W", ucClient)
			w := c.g.targets["W"]
			c.feed(ucEvent(ucNav("W"), "Runtime.executionContextCreated", map[string]any{"context": map[string]any{"id": 71, "origin": ucOrigin, "uniqueId": "W-71", "auxData": map[string]any{"isDefault": true}}}))
			c.feed(ucEvent(ucNav("W"), "Runtime.executionContextDestroyed", map[string]any{"executionContextId": 71, "executionContextUniqueId": "NOT-W"}))
			if !c.g.verifiedOwnOrdinaryLocked(w) {
				t.Fatal("unrelated context retired a live witness")
			}
			switch loss {
			case "destroy":
				c.feed(ucEvent(ucNav("W"), "Runtime.executionContextDestroyed", map[string]any{"executionContextId": 71, "executionContextUniqueId": "W-71"}))
			case "clear":
				c.feed(ucEvent(ucNav("W"), "Runtime.executionContextsCleared", nil))
			case "guard-release":
				c.feed(ucEvent(ucNav("W"), "Inspector.targetCrashed", nil))
			case "guard-detach":
				c.feed(ucEvent("RELAY", "Target.detachedFromTarget", map[string]any{"sessionId": ucNav("W"), "targetId": "W"}))
			}
			if c.g.verifiedOwnOrdinaryLocked(w) || w.workerWitness != nil {
				t.Fatal("worker witness outlived its context or guard generation")
			}
		})
	}

	t.Run("protected-error-recovery", func(t *testing.T) {
		c := ucNew(t)
		c.frameErr[ucPage] = true
		c.page("about:blank")
		c.requireProtectedRecovery()
	})
	t.Run("protected-failure-after-ordinary-blank-read", func(t *testing.T) {
		t.Log("A prior ordinary read must not unseal failed-document content or capture.")
		c := ucNew(t)
		c.frames[ucPage] = ucFrame(ucPage, "", "about:blank", ucOrigin, "")
		c.page("about:blank")
		if c.frameReads != 1 || !c.g.navTargets[ucPage].blankAnnounced {
			t.Fatal("the ordinary origin was not read on a blank-announced page")
		}
		c.requireProtectedRecovery()
	})
	t.Run("blank-page-protected-frame-read", func(t *testing.T) {
		c := ucNew(t)
		c.frames[ucPage] = map[string]any{"id": ucPage, "loaderId": "L0", "url": "about:blank", "securityOrigin": ucSevenOrig}
		c.page("about:blank")
		c.refused(ucClient, "Runtime.evaluate", refusedTarget)
		if !c.g.targets[ucPage].protected {
			t.Fatal("a blank page whose frame read shows seven's origin was not marked")
		}
	})
	t.Run("blank-page-protected-commit", func(t *testing.T) {
		c := ucNew(t)
		c.page("about:blank")
		c.forwarded(ucClient, "Page.enable", nil)
		c.feed(ucEvent(ucNav(ucPage), "Page.frameNavigated", map[string]any{"type": "Navigation", "frame": ucFrame(ucPage, "", ucOrdinary, ucOrigin, "")}))
		commit := ucEvent(ucNav(ucPage), "Page.frameNavigated", map[string]any{"type": "Navigation", "frame": map[string]any{"id": ucPage, "loaderId": "L1", "url": "about:blank", "securityOrigin": ucSevenOrig}})
		v := c.g.fromBrowser(commit)
		if v.forward != nil || !c.g.targets[ucPage].protected {
			t.Fatal("a protected commit was not judged before the browser's next reply")
		}
		found := false
		for _, raw := range v.send {
			_, method, _, params := ucFields(raw)
			found = found || method == "Target.detachFromTarget" && params["sessionId"] == ucClient
		}
		if !found {
			t.Fatalf("the client session was not detached: %v", c.detached)
		}
	})
	t.Run("blank-page-protected-history", func(t *testing.T) {
		c := ucNew(t)
		c.history[ucPage] = []map[string]any{{"id": 1, "url": ucSeven, "userTypedURL": ucSeven, "title": "seven", "transitionType": "typed"}, {"id": 2, "url": "about:blank", "userTypedURL": "about:blank", "title": "", "transitionType": "typed"}}
		c.page("about:blank")
		c.refused(ucClient, "Runtime.evaluate", refusedHistory)
	})
	t.Run("blank-iframe-own-protected-origin", func(t *testing.T) {
		c := ucNew(t)
		c.page(ucOrdinary)
		c.target("IF", "iframe", "about:blank", map[string]any{"parentFrameId": ucPage})
		c.attach("S-IF", "IF", ucClient)
		c.frames["IF"] = map[string]any{"id": "IF", "parentId": ucPage, "loaderId": "L0", "url": "about:blank", "securityOrigin": ucSevenOrig}
		c.ordinaryBlankRead("IF")
		c.feed(ucEvent("S-IF", "Page.frameNavigated", map[string]any{"type": "BackForwardCacheRestore", "frame": ucFrame("IF", ucPage, "about:blank", "null", "")}))
		if !c.g.targets["IF"].protected {
			t.Fatal("a blank iframe whose own securityOrigin is seven's was not protected")
		}
	})
	for _, row := range []struct{ name, session string }{{"private", ucNav("IF")}, {"client", "S-IF"}} {
		t.Run("iframe-origin-"+row.name, func(t *testing.T) {
			c := ucNew(t)
			c.page(ucOrdinary)
			c.target("IF", "iframe", "about:blank", map[string]any{"parentFrameId": ucPage})
			c.attach("S-IF", "IF", ucClient)
			c.ordinaryBlankRead("IF")
			if c.g.sessions["S-IF"] == nil || c.g.sessionRefusedLocked("S-IF") {
				t.Fatal("expected an admitted iframe before its navigation")
			}
			c.feed(ucEvent(row.session, "Page.frameNavigated", map[string]any{"frame": ucFrame("IF", ucPage, "about:blank", ucSevenOrig, "")}))
			if !c.g.targets["IF"].protected || !c.g.sessionRefusedLocked("S-IF") || !slices.Contains(c.detached, "S-IF") {
				t.Fatal("own iframe origin did not mark the target and revoke its admitted session at observation")
			}
		})
	}
	for _, shape := range []string{"tree", "event"} {
		t.Run("sticky-iframe-name-"+shape, func(t *testing.T) {
			c := ucNew(t)
			c.page(ucOrdinary)
			c.target("IF", "iframe", ucSeven, map[string]any{"parentFrameId": ucPage})
			c.target("IF", "iframe", ucOrdinary, map[string]any{"parentFrameId": ucPage})
			if tIF := c.g.targets["IF"]; tIF.url != ucOrdinary || !tIF.protected {
				t.Fatal("expected a sticky own-origin verdict independent of the current target URL")
			}
			c.target("OK", "iframe", ucOrdinary, map[string]any{"parentFrameId": ucPage})
			for _, id := range []string{"IF", "OK"} {
				frame := ucFrame(id, ucPage, "about:blank", "null", ucMarker)
				raw := ucEvent(ucClient, "Page.frameNavigated", map[string]any{"frame": frame})
				if shape == "tree" {
					raw = ucReply(1, ucClient, map[string]any{"frameTree": ucNode(ucFrame(ucPage, "", ucOrdinary, ucOrigin, ""), ucNode(frame))})
				}
				if got := string(c.g.scrub(raw)); strings.Contains(got, ucMarker) != (id == "OK") {
					t.Fatalf("%s carrier for %s did not follow the child's own verdict: %s", shape, id, got)
				}
			}
		})
	}
	for _, tc := range []struct {
		name, url, origin string
		hidden            bool
	}{
		{"srcdoc", "about:srcdoc", ucSevenOrig, true}, {"blank", "about:blank", ucSevenOrig, true}, {"sandbox", "about:srcdoc", "://", false}, {"data", "data:text/plain,fixture", "null", false},
	} {
		t.Run("inherited-effective-origin/"+tc.name, func(t *testing.T) {
			c := ucNew(t)
			c.target("SEVEN", "page", ucSeven, nil)
			c.frames["IF"] = ucFrame("IF", "SEVEN", tc.url, tc.origin, "")
			c.holdFrame["IF"] = true
			info := c.target("IF", "iframe", tc.url, map[string]any{"parentFrameId": "SEVEN"})
			ev := ucEvent("", "Target.targetCreated", map[string]any{"targetInfo": info})
			c.client = nil
			c.feed(ev)
			wantProbe := tc.name != "data"
			if (c.heldFrame["IF"] != nil) != wantProbe {
				t.Fatalf("own frame read=%t want %t", c.heldFrame["IF"] != nil, wantProbe)
			}
			cmd := c.command("", "Target.attachToTarget", map[string]any{"targetId": "IF", "flatten": true})
			var wait <-chan struct{}
			if wantProbe {
				wait = c.g.commandWait(cmd)
				if !ucOpen(wait) || len(c.client) != 0 {
					t.Fatal("unsettled origin published discovery or admitted attach")
				}
				c.attach("AUTO-IF", "IF", "")
				if c.attachedSeen("AUTO-IF") != "" || c.g.held["AUTO-IF"] == nil {
					t.Fatal("pending auto-attachment did not wait for child origin")
				}
				c.releaseFrame("IF", c.frames["IF"])
				if tc.name == "sandbox" {
					c.feed(ucEvent(c.brReader("IF"), "Runtime.executionContextCreated", map[string]any{"context": map[string]any{"origin": "null", "auxData": map[string]any{"frameId": "IF", "isDefault": true}}}))
				}
				if ucOpen(wait) {
					t.Fatal("frame read did not release attach waiter")
				}
				if (c.attachedSeen("AUTO-IF") == "") != tc.hidden || c.g.sessionRefusedLocked("AUTO-IF") != tc.hidden {
					t.Fatal("auto-attachment did not settle on its own origin")
				}
			}
			if c.g.targets["IF"].protected != tc.hidden || c.g.listingHiddenLocked(targetInfo{TargetID: "IF", Type: "iframe", URL: tc.url}) != tc.hidden {
				t.Fatal("target verdict does not match its own securityOrigin")
			}
			if slices.Contains(c.client, string(ev)) == tc.hidden {
				t.Fatalf("incorrect discovery after observation: %v", c.client)
			}
			v := c.g.fromCommand(cmd, cmd.id, true)
			if tc.hidden {
				if string(v.reply) != string(refusal(cmd.id, "", refusedTarget)) {
					t.Fatal("protected iframe attach was not refused")
				}
				c.attach("CLIENT-IF", "IF", "")
				if c.attachedSeen("CLIENT-IF") != "" || !c.g.sessionRefusedLocked("CLIENT-IF") {
					t.Fatal("own-protected iframe published a session")
				}
			} else {
				if v.forward == nil {
					t.Fatal("ordinary frame could not be attached")
				}
				c.attach("CLIENT-IF", "IF", "")
				c.feed(ucReply(cmd.id, "", map[string]any{"sessionId": "CLIENT-IF"}))
				if c.g.sessions["CLIENT-IF"] == nil || c.g.sessionRefusedLocked("CLIENT-IF") {
					t.Fatal("ordinary child session not usable")
				}
				c.forwarded("CLIENT-IF", "Page.enable", nil)
			}
		})
	}
	for _, method := range []string{"Page.frameNavigated", "Runtime.executionContextCreated"} {
		t.Run("refused-creator-reports-origin/"+method, func(t *testing.T) {
			c := ucNew(t)
			c.page(ucOrdinary)
			c.feed(ucEvent(ucNav(ucPage), "Page.frameNavigated", map[string]any{"frame": ucFrame(ucPage, "", ucSeven, ucSevenOrig, "")}))
			if !c.g.sessionRefusedLocked(ucClient) {
				t.Fatal("creator was not cut")
			}
			c.holdFrame["IF"] = true
			c.target("IF", "iframe", "about:srcdoc", map[string]any{"parentFrameId": ucPage})
			if c.heldFrame["IF"] == nil {
				t.Fatal("no pending private origin observation")
			}
			params := map[string]any{"frame": ucFrame("IF", ucPage, "about:srcdoc", ucSevenOrig, "")}
			if method == "Runtime.executionContextCreated" {
				params = map[string]any{"context": map[string]any{"id": 77, "origin": ucSevenOrig, "auxData": map[string]any{"frameId": "IF", "isDefault": true}}}
			}
			if out := c.feed(ucEvent(ucClient, method, params)); len(out) != 0 || !c.g.targets["IF"].protected {
				t.Fatal("positive child report on refused creator was forwarded or ignored")
			}
			c.releaseFrame("IF", ucFrame("IF", ucPage, "about:srcdoc", "null", ""))
			if !c.g.protectedIframeIDLocked("IF") {
				t.Fatal("overtaken read cleared positive child evidence")
			}
		})
	}
	t.Run("origin-only-tree-placeholder", func(t *testing.T) {
		c := ucNew(t)
		c.page(ucOrdinary)
		child := ucNode(ucFrame("IF", ucPage, "about:srcdoc", ucSevenOrig, "private-name"), ucNode(ucFrame("IN", "IF", ucOrdinary, ucOrigin, "private-descendant")))
		child["resources"] = []any{map[string]any{"url": ucSeven + "/resource"}}
		child["extra"] = map[string]any{"private": "value"}
		tree := ucNode(ucFrame(ucPage, "", ucOrdinary, ucOrigin, "shown"), child)
		out := c.treeReply(ucClient, tree)
		var result struct {
			Result struct {
				Tree struct {
					Kids []json.RawMessage `json:"childFrames"`
				} `json:"frameTree"`
			} `json:"result"`
		}
		released := map[string]any{"frame": map[string]any{"id": "IF", "parentId": ucPage, "loaderId": "L-IF", "url": ucSevenOrig, "securityOrigin": ucSevenOrig}, "childFrames": []any{ucNode(ucFrame("IN", "IF", ucOrdinary, ucOrigin, "private-descendant"))}, "resources": []any{}}
		if json.Unmarshal([]byte(out), &result) != nil || len(result.Result.Tree.Kids) != 1 || string(result.Result.Tree.Kids[0]) != string(encode(released)) {
			t.Fatalf("non-minimal placeholder: %s", out)
		}
		c.refused(ucClient, "Page.getResourceTree", refusedTarget)
	})
	t.Run("protected-frame-text", func(t *testing.T) {
		c := ucNew(t)
		c.page(ucOrdinary)
		out := c.treeReply(ucClient, ucNode(ucFrame(ucPage, "", ucOrdinary, ucOrigin, "page"), ucNode(ucFrame("SEV", ucPage, ucSeven, ucSevenOrig, ucMarker))))
		if strings.Contains(out, ucMarker) {
			t.Fatalf("a protected frame kept its text: %s", out)
		}
	})
	t.Run("failed-load-late-protected-destination", func(t *testing.T) {
		c := ucNew(t)
		c.page(ucOrdinary)
		c.failedLoadPopup(ucPage)
		page, send := c.g.expireHold("S-POPUP")
		c.take(browserVerdict{page: page, send: send})
		c.releaseFrame("POPUP", map[string]any{"id": "POPUP", "loaderId": "L", "url": ucErrorDoc, "securityOrigin": "://", "unreachableUrl": ucSeven})
		if c.g.errorProofOfLocked("POPUP") != errorProofProtected || !c.g.errorPageSessionLocked("S-POPUP") {
			t.Fatal("a late, current protected destination was lost at expiry")
		}
	})
	t.Run("failed-load-deadline-not-successor", func(t *testing.T) {
		c := ucNew(t)
		c.page(ucOrdinary)
		c.failedLoadPopup(ucPage)
		nt := c.g.navTargets["POPUP"]
		old := nt.confirm
		c.g.resetFailedLoadProofLocked("POPUP")
		c.g.beginConfirmLocked(nt)
		if !ucOpen(nt.confirm.ready) || nt.confirm == old {
			t.Fatal("no successor confirm")
		}
		c.g.expireHold("S-POPUP")
		if !ucOpen(nt.confirm.ready) || c.g.errorProofOfLocked("POPUP") == errorProofOrdinary {
			t.Fatal("stale deadline authorized a successor")
		}
	})
	t.Run("protected-failed-load", func(t *testing.T) {
		c := ucNew(t)
		c.page(ucOrdinary)
		c.failedLoadPopup(ucPage)
		c.releaseFrame("POPUP", map[string]any{"id": "POPUP", "loaderId": "L0", "url": ucErrorDoc, "securityOrigin": "://", "unreachableUrl": ucSeven + "missing"})
		if c.attachedSeen("S-POPUP") == "" || !c.g.sealedLocked("POPUP") || c.g.held["S-POPUP"] != nil {
			t.Fatalf("known failed destination did not release a sealed session: %q", c.client)
		}
		c.refused("S-POPUP", "Runtime.evaluate", refusedErrorPage)
	})
	t.Run("protected-opener-inherited", func(t *testing.T) {
		c := ucNew(t)
		c.target("SEVEN", "page", ucSeven, nil)
		c.target("POP", "page", "about:blank", map[string]any{"openerId": "SEVEN"})
		if c.g.targets["POP"].protected {
			t.Fatal("opener alone protected the blank popup")
		}
		c.frames["POP"] = ucFrame("POP", "", "about:blank", ucSevenOrig, "")
		got := c.attach("S-POP", "POP", "")
		c.feed(ucEvent(ucNav("POP"), "Runtime.executionContextCreated", map[string]any{"context": map[string]any{"origin": ucSevenOrig, "id": 42, "auxData": map[string]any{"frameId": "POP", "isDefault": true}}}))
		if !c.g.targets["POP"].protected || c.g.sessions["S-POP"] != nil && !c.g.sessionRefusedLocked("S-POP") {
			t.Fatalf("a blank popup of seven was attached: %q", got)
		}
	})
	t.Run("protected-child-document", func(t *testing.T) {
		c := ucNew(t)
		c.page(ucOrdinary)
		c.forwarded(ucClient, "DOM.enable", nil)
		id, out := c.send(ucClient, "DOM.getDocument", map[string]any{"depth": -1, "pierce": true})
		if !strings.HasPrefix(out, "forward ") {
			t.Fatalf("DOM.getDocument: %s", out)
		}
		doc := map[string]any{"nodeId": 3, "nodeName": "#document", "documentURL": ucSeven, "baseURL": ucSeven, "children": []any{map[string]any{"nodeId": 4, "nodeName": "#text", "nodeValue": ucMarker}}}
		root := map[string]any{"nodeId": 1, "nodeName": "#document", "documentURL": ucOrdinary, "baseURL": ucOrdinary, "children": []any{map[string]any{"nodeId": 2, "nodeName": "IFRAME", "frameId": "F", "contentDocument": doc}}}
		c.client = nil
		c.feed(ucReply(id, ucClient, map[string]any{"root": root}))
		out = strings.Join(c.client, " ")
		if !slices.Contains(c.client, string(refusal(id, ucClient, refusedTarget))) || strings.Contains(out, ucMarker) || strings.Contains(out, `"root"`) {
			t.Fatalf("want refusal of a DOM reply containing a protected child: %q", c.client)
		}
	})
	t.Run("protected-root-document", func(t *testing.T) {
		c := ucNew(t)
		c.page(ucOrdinary)
		id, _ := c.send(ucClient, "DOM.getDocument", nil)
		before := len(c.client)
		c.feed(ucReply(id, ucClient, map[string]any{"root": map[string]any{"nodeName": "#document", "nodeId": 1, "documentURL": ucSeven, "baseURL": ucSeven, "children": []any{map[string]any{"nodeName": "#text", "nodeValue": ucMarker}}}}))
		out := strings.Join(c.client[before:], " ")
		if strings.Contains(out, ucMarker) || !strings.Contains(out, `"error"`) {
			t.Fatal("protected root must not be delivered")
		}
	})
	t.Run("late-composite-reply", func(t *testing.T) {
		c := ucNew(t)
		c.page(ucOrdinary)
		id, sent := c.send(ucClient, "Page.printToPDF", map[string]any{"transferMode": "ReturnAsStream"})
		if !strings.HasPrefix(sent, "forward ") {
			t.Fatal("ordinary control did not start a print")
		}
		c.target("IF", "iframe", ucSeven, map[string]any{"parentFrameId": ucPage})
		v := c.g.fromBrowser(ucReply(id, ucClient, map[string]any{"stream": "test-pdf"}))
		if string(v.forward) != string(refusal(id, ucClient, refusedTarget)) || c.g.streams["test-pdf"] {
			t.Fatal("late protected rendering must not publish a stream")
		}
		closed := false
		for _, raw := range v.send {
			_, method, session, params := ucFields(raw)
			closed = closed || method == "IO.close" && session == ucClient && params["handle"] == "test-pdf"
		}
		if !closed {
			t.Fatal("late protected print stream was not closed")
		}
	})
	t.Run("protected-iframe-locks-page", func(t *testing.T) {
		c := ucNew(t)
		c.page(ucOrdinary)
		c.target("IF", "iframe", ucOrdinary, map[string]any{"parentFrameId": ucPage})
		c.attach("S-IF", "IF", ucClient)
		c.forwarded("S-IF", "Page.enable", nil)
		c.forwarded(ucClient, "Page.getFrameTree", nil)
		c.feed(ucEvent(ucNav("IF"), "Page.frameNavigated", map[string]any{"frame": ucFrame("IF", ucPage, "about:blank", ucSevenOrig, "")}))
		if !c.g.targets["IF"].protected || !c.g.sessionRefusedLocked("S-IF") || c.g.targets[ucPage].protected {
			t.Fatal("expected protected iframe and ordinary page")
		}
		c.refused("S-IF", "Page.enable", refusedTarget)
		for _, method := range []string{"Page.getFrameTree", "Page.getResourceTree", "DOM.getDocument", "Page.captureScreenshot", "Input.dispatchKeyEvent"} {
			c.refused(ucClient, method, refusedTarget)
		}
		c.forwarded(ucClient, "Page.enable", nil)
	})
	for _, session := range []string{ucNav("W"), "S-W"} {
		t.Run("worker-own-default-origin-"+session, func(t *testing.T) {
			c := ucNew(t)
			c.page(ucOrdinary)
			c.target("W", "worker", ucOrdinary+"/worker.js", map[string]any{"openerId": ucPage})
			c.attach("S-W", "W", ucClient)
			if c.g.sessions["S-W"] == nil || c.g.targets["W"].protected {
				t.Fatal("worker control was not admitted")
			}
			c.feed(ucEvent(session, "Runtime.executionContextCreated", map[string]any{"context": map[string]any{"id": 21, "origin": ucSevenOrig, "uniqueId": "W-C", "auxData": map[string]any{"isDefault": true}}}))
			if !c.g.targets["W"].protected || !c.g.sessionRefusedLocked("S-W") || !slices.Contains(c.detached, "S-W") {
				t.Fatal("worker's own protected origin did not revoke its session")
			}
		})
	}
	t.Run("protected-iframe-own-url", func(t *testing.T) {
		c := ucNew(t)
		c.page(ucOrdinary)
		c.target("IF", "iframe", ucSeven, map[string]any{"parentFrameId": ucPage})
		c.attach("S-IF", "IF", ucClient)
		if c.attachedSeen("S-IF") != "" || !c.g.targets["IF"].protected {
			t.Fatalf("an iframe on seven's origin was delivered: %q", c.client)
		}
	})
	t.Run("protected-opener-hold-expiry", func(t *testing.T) {
		c := ucNew(t)
		c.target("SEVEN", "page", ucSeven, nil)
		c.target("POP", "page", "", map[string]any{"openerId": "SEVEN"})
		c.attach("S-POP", "POP", "")
		if c.g.targets["POP"].protected {
			t.Fatal("opener alone protected the held popup")
		}
		c.feed(ucEvent("S-POP", "Page.frameNavigated", map[string]any{"frame": ucFrame("POP", "", "about:blank", ucSevenOrig, "")}))
		if !c.g.targets["POP"].protected {
			t.Fatal("protected own origin on the held session was ignored")
		}
		h := &heldSession{id: "S-POP", target: "POP", typ: "page", params: map[string]any{"sessionId": "S-POP", "targetInfo": c.infos["POP"]}}
		c.g.held[h.id] = h
		page, send := c.g.expireHold(h.id)
		c.take(browserVerdict{page: page, send: send})
		if c.attachedSeen("S-POP") != "" || c.g.sessions["S-POP"] != nil {
			t.Fatalf("a URL-less popup of seven was delivered at the hold bound: %q", c.client)
		}
	})
}

func TestUnclassifiedOrdinary(t *testing.T) {
	t.Run("replay-swap", func(t *testing.T) {
		c := ucNew(t)
		c.page(ucOrdinary)
		for _, r := range []struct {
			id, url string
			hidden  bool
		}{{"bad", ucSeven, true}, {"ok", ucOrdinary, false}} {
			c.target(r.id, "iframe", "", map[string]any{"parentFrameId": ucPage})
			c.client = nil
			var want []string
			for _, method := range []string{"Page.frameAttached", "Page.frameStartedLoading", "Page.frameDetached"} {
				p := map[string]any{"frameId": r.id}
				if method == "Page.frameAttached" {
					p["parentFrameId"] = ucPage
				}
				if method == "Page.frameDetached" {
					p["reason"] = "swap"
				}
				msg := ucEvent(ucClient, method, p)
				if ev := c.feed(msg); len(ev) != 0 {
					t.Fatalf("unclassified event published %s", ev)
				}
				want = append(want, string(msg))
			}
			c.target(r.id, "iframe", r.url, map[string]any{"parentFrameId": ucPage})
			if r.hidden {
				if len(c.client) != 0 {
					t.Fatalf("protected replay %s", c.client)
				}
			} else if !slices.Equal(c.client, want) {
				t.Fatalf("ordinary swap order: got %s want %s", c.client, want)
			}
		}
	})

	t.Run("blank-page-unreadable-frame", func(t *testing.T) {
		c := ucNew(t)
		c.frameErr[ucPage] = true
		c.page("about:blank")
		for _, m := range []string{"Page.enable", "Runtime.enable", "Network.enable"} {
			c.forwarded(ucClient, m, nil)
		}
		if got := c.feed(ucEvent(ucClient, "Page.loadEventFired", map[string]any{"timestamp": 1})); len(got) != 1 {
			t.Fatalf("an event of an ordinary blank page did not reach the client: %q", got)
		}
		if _, out := c.send("", "Target.attachToTarget", map[string]any{"targetId": ucPage, "flatten": true}); !strings.HasPrefix(out, "forward ") {
			t.Fatalf("an attach to an ordinary blank page: %s", out)
		}
	})
	t.Run("blank-page-opaque-frame", func(t *testing.T) {
		c := ucNew(t)
		c.frames[ucPage] = map[string]any{"id": ucPage, "loaderId": "L0", "url": "about:blank", "securityOrigin": "null"}
		c.page("about:blank")
		c.forwarded(ucClient, "Page.enable", nil)
	})
	t.Run("fresh-empty-startup", func(t *testing.T) {
		c := ucNew(t)
		c.startup = true
		c.frames[ucPage] = ucFrame(ucPage, "", "about:blank", "://", "")
		c.page("about:blank")
		if c.startupHistories != 3 || c.frameReads != 1 {
			t.Fatalf("startup histories=%d trees=%d", c.startupHistories, c.frameReads)
		}
		id, out := c.send(ucClient, "Runtime.evaluate", map[string]any{"expression": "true"})
		if !strings.HasPrefix(out, "forward ") {
			t.Fatal(out)
		}
		payload := map[string]any{"result": map[string]any{"type": "boolean", "value": true}}
		c.client = nil
		c.feed(ucReply(id, ucClient, payload))
		if !slices.Equal(c.client, []string{string(ucReply(id, ucClient, payload))}) {
			t.Fatalf("fresh tab reply: %s", c.client)
		}
	})
	t.Run("blank-page-no-wait", func(t *testing.T) {
		c := ucNew(t)
		c.holdFrame[ucPage] = true
		c.holdAgent = true
		c.page("about:blank")
		if wait := c.g.commandWait(c.command("", "Target.attachToTarget", map[string]any{"targetId": ucPage})); wait != nil {
			t.Fatal("browser attach waited on the guard agents")
		}
		sessionCommand := c.command(ucClient, "Page.enable", nil)
		wait := c.g.commandWait(sessionCommand)
		if !ucOpen(wait) || c.heldAgent == nil {
			t.Fatal("session command did not wait for agent setup")
		}
		id, _, session, _ := ucFields(c.heldAgent)
		c.holdAgent = false
		c.feed(ucReply(id, session, map[string]any{}))
		if c.heldFrame[ucPage] == nil || ucOpen(wait) || c.g.commandWait(sessionCommand) != nil {
			t.Fatal("session command still waits on the first classification read")
		}
		for _, method := range []string{"Page.enable", "Network.enable", "Page.getFrameTree", "Runtime.enable", "Page.setLifecycleEventsEnabled", "Runtime.evaluate", "Page.captureScreenshot"} {
			c.forwarded(ucClient, method, nil)
		}
		cmd := c.command("", "Target.attachToTarget", map[string]any{"targetId": ucPage, "flatten": true})
		if c.g.commandWait(cmd) != nil {
			t.Fatal("a browser attach waited for a blank page's setup")
		}
		if got := c.feed(ucEvent(ucClient, "Page.loadEventFired", map[string]any{"timestamp": 1})); len(got) != 1 {
			t.Fatalf("an event during a blank page's setup did not reach the client: %q", got)
		}
	})
	t.Run("positive-successor-settles-initial-observation", func(t *testing.T) {
		c := ucNew(t)
		c.holdFrame[ucPage] = true
		c.page("about:blank")
		nt := c.g.navTargets[ucPage]
		if nt == nil || !nt.awaitingFrame || c.heldFrame[ucPage] == nil {
			t.Fatal("no initial observation pending")
		}
		c.feed(ucEvent(ucNav(ucPage), "Page.frameNavigated", map[string]any{"frame": ucFrame(ucPage, "", ucOrdinary, ucOrigin, "")}))
		if nt.awaitingFrame || !c.g.targets[ucPage].ordinaryDocument.current(nt) {
			t.Fatal("current positive successor did not displace pending observation")
		}
		c.releaseFrame(ucPage, ucFrame(ucPage, "", "about:blank", ucSevenOrig, ""))
		if c.g.targets[ucPage].protected || !c.g.targets[ucPage].ordinaryDocument.current(nt) {
			t.Fatal("late initial answer changed the verified successor")
		}
	})
	for _, session := range []string{ucNav(ucPage), ucClient} {
		t.Run("document-open-settles-initial/"+session, func(t *testing.T) {
			c := ucNew(t)
			c.holdFrame[ucPage] = true
			c.page("about:blank")
			nt := c.g.navTargets[ucPage]
			first := c.heldFrame[ucPage]
			if !nt.awaitingFrame || first == nil {
				t.Fatal("expected the initial observation")
			}
			c.feed(ucEvent(ucClient, "Page.frameNavigated", map[string]any{"type": "BackForwardCacheRestore", "frame": ucFrame(ucPage, "", "about:blank", "null", "")}))
			pending := nt.confirm
			if !nt.awaitingFrame || pending == nil || !ucOpen(pending.ready) || c.g.targets[ucPage].ordinaryDocument.current(nt) {
				t.Fatal("independent confirm must be pending without ordinary evidence")
			}
			c.feed(ucEvent(session, "Page.documentOpened", map[string]any{"frame": ucFrame(ucPage, "", ucOrdinary, ucOrigin, "")}))
			if nt.awaitingFrame || !c.g.targets[ucPage].ordinaryDocument.current(nt) || nt.confirm != pending || !ucOpen(pending.ready) {
				t.Fatal("replacement did not settle only its superseded observation")
			}
			id, _, sid, _ := ucFields(first)
			c.feed(ucReply(id, sid, map[string]any{"frameTree": ucNode(ucFrame(ucPage, "", "about:blank", ucSevenOrig, ""))}))
			if c.g.targets[ucPage].protected || !c.g.targets[ucPage].ordinaryDocument.current(nt) || !ucOpen(pending.ready) {
				t.Fatal("superseded reply changed the current document or confirm")
			}
			c.releaseFrame(ucPage, ucFrame(ucPage, "", ucOrdinary, ucOrigin, ""))
			if ucOpen(pending.ready) || pending.failed {
				t.Fatal("fresh observation did not settle its own confirm")
			}
		})
	}
	t.Run("blank-page-unreadable-target-info", func(t *testing.T) {
		c := ucNew(t)
		c.infoErr[ucPage] = true
		c.frames[ucPage] = map[string]any{"id": ucPage, "loaderId": "L0", "url": "about:blank", "securityOrigin": ucOrigin}
		c.page("about:blank")
		c.forwarded(ucClient, "Runtime.evaluate", map[string]any{"expression": "1"})
	})
	t.Run("blank-target-unknown-opener", func(t *testing.T) {
		c := ucNew(t)
		c.target("POP", "page", "about:blank", map[string]any{"openerId": "NOBODY"})
		if c.g.targets["POP"].protected {
			t.Fatal("a blank target whose opener slicc doesn't know was protected")
		}
	})
	t.Run("error-frame-without-unreachable", func(t *testing.T) {
		c := ucNew(t)
		c.page(ucOrdinary)
		out := c.treeReply(ucClient, ucNode(ucFrame(ucPage, "", ucOrdinary, ucOrigin, "page"), ucNode(ucFrame("ERR", ucPage, ucErrorDoc, "://", ucMarker))))
		if !strings.Contains(out, ucMarker) {
			t.Fatalf("an error frame without a protected unreachable URL lost its text: %s", out)
		}
	})
	t.Run("blank-child-of-protected-frame", func(t *testing.T) {
		c := ucNew(t)
		c.page(ucOrdinary)
		tree := ucNode(ucFrame(ucPage, "", ucOrdinary, ucOrigin, "page"), ucNode(ucFrame("SEV", ucPage, ucSeven, ucSevenOrig, "seven"), ucNode(ucFrame("B", "SEV", "about:blank", "null", ucMarker))))
		out := c.treeReply(ucClient, tree)
		if strings.Contains(out, ucMarker) || c.g.stickyFrameLocked("B") {
			t.Fatal("protected subtree exposed descendants or ordinary descendant was marked")
		}
		raw := ucReply(2, ucClient, map[string]any{"frameTree": ucNode(ucFrame(ucPage, "", ucOrdinary, ucOrigin, ""), ucNode(ucFrame("B", "SEV", "about:blank", "null", ucMarker)))})
		if !strings.Contains(string(c.g.scrub(raw)), ucMarker) {
			t.Fatal("opaque child's own carrier wrongly inherited its parent's verdict")
		}
	})
	t.Run("blank-child-unknown-parent-event", func(t *testing.T) {
		c := ucNew(t)
		c.page(ucOrdinary)
		c.forwarded(ucClient, "Page.enable", nil)
		c.feed(ucEvent(ucClient, "Page.frameNavigated", map[string]any{"type": "Navigation", "frame": ucFrame("SEV", ucPage, ucSeven, ucSevenOrig, "seven")}))
		got := c.feed(ucEvent(ucClient, "Page.frameNavigated", map[string]any{"type": "Navigation", "frame": ucFrame("B", "UNKNOWN", "about:blank", "://", ucMarker)}))
		if len(got) != 1 || !strings.Contains(got[0], `"domainAndRegistry":"`+ucMarker+`"`) {
			t.Fatalf("a blank frame with an unknown parent lost its text: %q", got)
		}
	})
	for _, row := range []struct{ name, u string }{{"about-blank", "about:blank"}, {"data", "data:text/html,x"}, {"empty", ""}} {
		u := row.u
		t.Run("failed-load-unreachable-"+row.name, func(t *testing.T) {
			c := ucNew(t)
			c.page(ucOrdinary)
			c.failedLoadPopup(ucPage)
			c.releaseFrame("POPUP", map[string]any{"id": "POPUP", "loaderId": "L0", "url": ucErrorDoc, "securityOrigin": "://", "unreachableUrl": u})
			if m := c.attachedSeen("S-POPUP"); m == "" || !strings.Contains(m, ucTitle) {
				t.Fatalf("a failed load of %q was not delivered with its title: %q", u, c.client)
			}
		})
	}
	t.Run("failed-load-no-reply", func(t *testing.T) {
		c := ucNew(t)
		c.page(ucOrdinary)
		c.failedLoadPopup(ucPage)
		nt := c.g.navTargets["POPUP"]
		if nt == nil || nt.confirm == nil || !ucOpen(nt.confirm.ready) || c.heldFrame["POPUP"] == nil {
			t.Fatal("no failed-load read outstanding")
		}
		ready := nt.confirm.ready
		page, send := c.g.expireHold("S-POPUP")
		c.take(browserVerdict{page: page, send: send})
		if c.attachedSeen("S-POPUP") == "" || ucOpen(ready) || c.g.commandWait(c.command("S-POPUP", "Page.enable", nil)) != nil {
			t.Fatal("deadline did not deliver the session and close its command wait")
		}
		c.forwarded("S-POPUP", "Page.enable", nil)
	})
	t.Run("failed-load-unreadable-read", func(t *testing.T) {
		c := ucNew(t)
		c.page(ucOrdinary)
		c.failedLoadPopup(ucPage)
		c.frameErr["POPUP"] = true
		c.releaseFrame("POPUP", nil)
		if m := c.attachedSeen("S-POPUP"); m == "" || !strings.Contains(m, ucTitle) {
			t.Fatalf("a failed load with an unreadable read was not delivered with its title: %q", c.client)
		}
	})
	t.Run("confirm-empty-origin", func(t *testing.T) {
		c := ucNew(t)
		c.page(ucOrdinary)
		c.forwarded(ucClient, "Page.enable", nil)
		c.frames[ucPage] = map[string]any{"id": ucPage, "loaderId": "L2", "url": "https://other.test/", "securityOrigin": ""}
		c.feed(ucEvent(ucClient, "Page.frameNavigated", map[string]any{"type": "BackForwardCacheRestore", "frame": map[string]any{"id": ucPage, "loaderId": "L2", "url": "https://other.test/", "securityOrigin": ""}}))
		c.forwarded(ucClient, "Runtime.enable", nil)
	})
	for _, row := range []struct {
		name, origin  string
		present, pass bool
	}{
		{"null", "null", true, true}, {"empty", "", true, true}, {"empty-scheme", "://", true, true}, {"missing", "", false, false}, {"ordinary", ucOrigin, true, false},
	} {
		t.Run("unreadable-current-origin-"+row.name, func(t *testing.T) {
			c := ucNew(t)
			c.page(ucOrdinary)
			c.frameErr[ucPage] = true
			frame := ucFrame(ucPage, "", ucOrdinary, row.origin, "")
			if !row.present {
				delete(frame, "securityOrigin")
			}
			c.feed(ucEvent(ucClient, "Page.frameNavigated", map[string]any{"type": "BackForwardCacheRestore", "frame": frame}))
			check := c.g.navTargets[ucPage].confirm
			if check == nil || !check.done || check.failed == row.pass {
				t.Fatalf("unexpected confirmation for %s", row.name)
			}
		})
	}
	for _, successor := range []bool{false, true} {
		name := "current"
		if successor {
			name = "successor"
		}
		t.Run("stale-confirm-opaque-"+name, func(t *testing.T) {
			c := ucNew(t)
			c.page(ucOrdinary)
			c.holdFrame[ucPage] = true
			frame := ucFrame(ucPage, "", ucOrdinary, "null", "")
			c.feed(ucEvent(ucClient, "Page.frameNavigated", map[string]any{"type": "BackForwardCacheRestore", "frame": frame}))
			nt := c.g.navTargets[ucPage]
			check := nt.confirm
			if check == nil || check.done || c.heldFrame[ucPage] == nil {
				t.Fatal("no outstanding confirm")
			}
			check.start = time.Now().Add(-2 * holdTimeout())
			if successor {
				frame["loaderId"], frame["securityOrigin"] = "new-loader", ucOrigin
				c.feed(ucEvent(ucNav(ucPage), "Page.frameNavigated", map[string]any{"frame": frame}))
			} else {
				c.feed(ucEvent(ucNav(ucPage), "Page.frameStoppedLoading", map[string]any{"frameId": ucPage}))
			}
			c.frameErr[ucPage] = true
			c.releaseFrame(ucPage, nil)
			if !check.done || check.failed != successor {
				t.Fatal("stale confirm did not use only the current document's own origin")
			}
		})
	}
	t.Run("inherited-unknown-opener", func(t *testing.T) {
		c := ucNew(t)
		c.target("POP", "page", ucOrdinary, map[string]any{"openerId": "NOBODY"})
		c.attach("S-POP", "POP", "")
		c.frames["POP"] = map[string]any{"id": "POP", "loaderId": "L2", "url": "about:blank", "securityOrigin": "null"}
		c.feed(ucEvent("S-POP", "Page.frameNavigated", map[string]any{"type": "Navigation", "frame": map[string]any{"id": "POP", "loaderId": "L2", "url": "about:blank", "securityOrigin": "null"}}))
		c.forwarded("S-POP", "Runtime.enable", nil)
	})
	t.Run("url-less-hold-expiry", func(t *testing.T) {
		c := ucNew(t)
		c.target("POP", "page", "", nil)
		c.attach("S-POP", "POP", "")
		if c.g.held["S-POP"] == nil {
			t.Fatal("a URL-less page was not held")
		}
		page, send := c.g.expireHold("S-POP")
		c.client = append(c.client, func() []string {
			var out []string
			for _, p := range page {
				out = append(out, string(p))
			}
			return out
		}()...)
		c.outbound(send)
		if c.attachedSeen("S-POP") == "" {
			t.Fatalf("a URL-less page was not delivered at the hold bound: %q", c.client)
		}
	})
	t.Run("empty-url-child-document", func(t *testing.T) {
		c := ucNew(t)
		c.page(ucOrdinary)
		c.forwarded(ucClient, "DOM.enable", nil)
		id, _ := c.send(ucClient, "DOM.getDocument", map[string]any{"depth": -1, "pierce": true})
		doc := map[string]any{"nodeId": 3, "nodeName": "#document", "documentURL": "", "baseURL": "", "children": []any{map[string]any{"nodeId": 4, "nodeName": "#text", "nodeValue": ucMarker}}}
		root := map[string]any{"nodeId": 1, "nodeName": "#document", "documentURL": ucOrdinary, "baseURL": ucOrdinary, "children": []any{map[string]any{"nodeId": 2, "nodeName": "IFRAME", "frameId": "F", "contentDocument": doc}}}
		c.client = nil
		c.feed(ucReply(id, ucClient, map[string]any{"root": root}))
		if len(c.client) == 0 || !strings.Contains(strings.Join(c.client, " "), ucMarker) {
			t.Fatalf("an empty-url child document was refused: %q", c.client)
		}
	})
	t.Run("extension-world-in-blank-child", func(t *testing.T) {
		c := ucNew(t)
		c.page(ucOrdinary)
		c.feed(ucEvent(ucClient, "Page.frameAttached", map[string]any{"frameId": "BLANK", "parentFrameId": ucPage}))
		c.feed(ucEvent(ucClient, "Runtime.executionContextCreated", map[string]any{"context": map[string]any{"id": 9, "origin": "chrome-extension://abcdefghijklmnopabcdefghijklmnop", "name": "ext", "uniqueId": "U-9", "auxData": map[string]any{"isDefault": false, "type": "isolated", "frameId": "BLANK"}}}))
		c.forwarded(ucClient, "Page.captureScreenshot", nil)
	})
	t.Run("verified-context-with-history", func(t *testing.T) {
		c := ucNew(t)
		c.history[ucPage] = []map[string]any{{"id": 1, "url": ucSeven}, {"id": 2, "url": ucOrdinary}}
		c.frames[ucPage] = ucFrame(ucPage, "", ucOrdinary, ucOrigin, "")
		c.page(ucOrdinary)
		c.feed(ucEvent(ucNav(ucPage), "Page.frameNavigated", map[string]any{"frame": c.frames[ucPage]}))
		ctx := map[string]any{"context": map[string]any{"id": 32, "uniqueId": "U-PAGE", "origin": ucOrigin, "auxData": map[string]any{"isDefault": true, "frameId": ucPage}}}
		c.feed(ucEvent(ucNav(ucPage), "Runtime.executionContextCreated", ctx))
		c.feed(ucEvent(ucClient, "Runtime.executionContextCreated", ctx))
		if !c.g.historyLockActive(c.g.navTargets[ucPage]) {
			t.Fatal("history control was not active")
		}
		c.forwarded(ucClient, "Runtime.evaluate", map[string]any{"uniqueContextId": "U-PAGE", "expression": "1"})
		if _, out := c.send(ucClient, "Runtime.evaluate", map[string]any{"uniqueContextId": "UNSEEN", "expression": "1"}); !strings.Contains(out, refusedHistory) {
			t.Fatal("unseen context was treated as the verified parent context")
		}
	})
	t.Run("verified-worker-own-origin", func(t *testing.T) {
		c := ucNew(t)
		c.page(ucOrdinary)
		c.target("W", "worker", ucOrdinary+"/worker.js", map[string]any{"openerId": ucPage})
		c.attach("S-W", "W", ucClient)
		c.feed(ucEvent(ucNav("W"), "Runtime.executionContextCreated", map[string]any{"context": map[string]any{"id": 31, "origin": ucOrigin, "uniqueId": "W-C", "auxData": map[string]any{"isDefault": true}}}))
		c.target(ucPage, "page", ucSeven, nil)
		if !c.g.currentWorkerWitnessLocked(c.g.targets["W"]) || c.g.decide(c.g.targets["W"], false) || c.g.sessions["S-W"].refused {
			t.Fatal("worker with its own current ordinary origin inherited its creator's verdict")
		}
	})
	t.Run("verified-blank-own-origin", func(t *testing.T) {
		c := ucNew(t)
		c.target("OPENER", "page", ucSeven, nil)
		c.target(ucPage, "page", ucOrdinary, map[string]any{"openerId": "OPENER"})
		c.attach(ucClient, ucPage, "")
		frame := ucFrame(ucPage, "", "about:blank", ucOrigin, "")
		c.feed(ucEvent(ucNav(ucPage), "Page.frameNavigated", map[string]any{"frame": frame}))
		c.target(ucPage, "page", "about:blank", map[string]any{"openerId": "OPENER"})
		if c.g.targets[ucPage].protected || c.g.sessions[ucClient].refused {
			t.Fatal("popup with confirmed ordinary own origin was marked on a later blank URL announcement")
		}
	})
	for _, parent := range []struct{ name, url string }{{"seven", ucSeven}, {"vault", "https://vault.sliccy.ai/"}} {
		t.Run("parked-browser-calls/"+parent.name, func(t *testing.T) {
			c := ucNew(t)
			c.target("P", "page", parent.url, nil)
			c.attach("S-P", "P", "")
			if !c.g.sessionRefusedLocked("S-P") || c.attachedSeen("S-P") != "" {
				t.Fatal("expected a refused parent session")
			}
			info := c.target("F", "iframe", "", map[string]any{"parentFrameId": "P"})
			if parent.name == "seven" {
				c.feed(ucEvent("", "Target.targetCreated", map[string]any{"targetInfo": info}))
			}
			c.feed(ucEvent("S-P", "Target.attachedToTarget", map[string]any{"sessionId": "AUTO-F", "waitingForDebugger": true, "targetInfo": info}))
			if c.g.held["AUTO-F"] == nil || c.attachedSeen("AUTO-F") != "" {
				t.Fatal("URL-less child must be held without exposing its parent session")
			}
			lookup := c.command("", "Target.getTargetInfo", map[string]any{"targetId": "F"})
			attach := c.command("", "Target.attachToTarget", map[string]any{"targetId": "F", "flatten": true})
			for _, cmd := range []*command{lookup, attach} {
				if !ucOpen(c.g.commandWait(cmd)) {
					t.Fatalf("%s did not park while the child URL was missing", cmd.method)
				}
			}
			info["url"] = ucOrdinary
			c.feed(ucEvent("RELAY", "Target.targetInfoChanged", map[string]any{"targetInfo": info}))
			c.ordinaryBlankRead("F")
			if c.attachedSeen("AUTO-F") != "" || !slices.Contains(c.detached, "AUTO-F") || !c.g.sessionRefusedLocked("AUTO-F") {
				t.Fatal("must discard the child session on the refused route")
			}
			c.refused("S-P", "Page.enable", refusedTarget)
			if c.g.listingHiddenLocked(targetInfo{TargetID: "F", Type: "iframe", URL: ucOrdinary}) {
				t.Fatal("ordinary target absent from listing after URL resolution")
			}
			for _, cmd := range []*command{lookup, attach} {
				if ucOpen(c.g.commandWait(cmd)) {
					t.Fatalf("%s still parked after ordinary URL", cmd.method)
				}
				v := c.g.fromCommand(cmd, cmd.id, true)
				if v.forward == nil {
					t.Errorf("parked %s refused for a listed ordinary target: %s", cmd.method, v.reply)
					continue
				}
				switch cmd.method {
				case "Target.getTargetInfo":
					got := c.feed(ucReply(cmd.id, "", map[string]any{"targetInfo": info}))
					if len(got) != 1 || !strings.Contains(got[0], ucOrdinary) {
						t.Fatalf("ordinary lookup failed: %q", got)
					}
				case "Target.attachToTarget":
					c.attach("FRESH-F", "F", "")
					c.feed(ucReply(cmd.id, "", map[string]any{"sessionId": "FRESH-F"}))
					if c.g.sessions["FRESH-F"] == nil || c.g.sessions["FRESH-F"].target != "F" || c.g.sessions["FRESH-F"].parent != "" {
						t.Fatal("missing independent browser-level child session")
					}
					c.forwarded("FRESH-F", "Page.enable", nil)
				}
			}
		})
	}
	t.Run("iframe-of-protected-page", func(t *testing.T) {
		c := ucNew(t)
		c.target("SEVEN", "page", ucSeven, nil)
		c.target("IF", "iframe", "https://frame.test/embed", map[string]any{"parentFrameId": "SEVEN", "parentId": "SEVEN"})
		if c.g.targets["IF"].protected || c.g.listingHiddenLocked(targetInfo{TargetID: "IF", Type: "iframe", URL: "https://frame.test/embed"}) {
			t.Fatal("an ordinary iframe inside seven's page was protected or hidden")
		}
		if _, out := c.send("", "Target.attachToTarget", map[string]any{"targetId": "IF", "flatten": true}); !strings.HasPrefix(out, "forward ") {
			t.Fatalf("an attach to an ordinary iframe inside seven's page: %s", out)
		}
	})
	t.Run("iframe-of-history-locked-page", func(t *testing.T) {
		c := ucNew(t)
		c.history[ucPage] = []map[string]any{{"id": 1, "url": ucSeven, "userTypedURL": ucSeven, "title": "seven", "transitionType": "typed"}, {"id": 2, "url": ucOrdinary, "userTypedURL": ucOrdinary, "title": "", "transitionType": "typed"}}
		c.page(ucOrdinary)
		c.holdFrame[ucPage] = true
		c.forwarded(ucClient, "Target.setAutoAttach", map[string]any{"autoAttach": true, "flatten": true, "filter": []any{map[string]any{"type": "iframe", "exclude": false}, map[string]any{"exclude": true}}})
		c.target("IF", "iframe", "https://frame.test/embed", map[string]any{"parentFrameId": ucPage, "parentId": ucPage})
		c.attach("S-IF", "IF", ucClient)
		if c.g.held["S-IF"] != nil || c.attachedSeen("S-IF") == "" {
			t.Fatalf("an ordinary iframe of a page with a protected history entry was held: %q", c.client)
		}
	})
	t.Run("isolated-world-under-protected-frame", func(t *testing.T) {
		c := ucNew(t)
		c.page(ucOrdinary)
		c.feed(ucEvent(ucClient, "Page.frameAttached", map[string]any{"frameId": "SEV", "parentFrameId": ucPage}))
		c.feed(ucEvent(ucClient, "Page.frameNavigated", map[string]any{"type": "Navigation", "frame": ucFrame("SEV", ucPage, ucSeven, ucSevenOrig, "seven")}))
		c.feed(ucEvent(ucClient, "Page.frameAttached", map[string]any{"frameId": "KID", "parentFrameId": "SEV"}))
		c.feed(ucEvent(ucClient, "Page.frameNavigated", map[string]any{"type": "Navigation", "frame": ucFrame("KID", "SEV", "https://kid.test/", "https://kid.test", "kid")}))
		c.forwarded(ucClient, "Page.createIsolatedWorld", map[string]any{"frameId": "KID", "worldName": "w"})
	})
	t.Run("explicit-attach-unreadable-info", func(t *testing.T) {
		c := ucNew(t)
		c.target("POP", "page", "about:blank", nil)
		c.infoErr["POP"] = true
		id, out := c.send("", "Target.attachToTarget", map[string]any{"targetId": "POP", "flatten": true})
		if !strings.HasPrefix(out, "forward ") {
			t.Fatalf("explicit attach: %s", out)
		}
		c.feed(ucEvent("", "Target.attachedToTarget", map[string]any{"sessionId": "S-POP", "waitingForDebugger": false, "targetInfo": c.infos["POP"]}))
		got := c.feed(ucReply(id, "", map[string]any{"sessionId": "S-POP"}))
		if !c.g.docPassed["S-POP"] || c.g.docFailed["S-POP"] || c.attachedSeen("S-POP") == "" || strings.Contains(strings.Join(got, " "), `"error"`) {
			t.Fatalf("an explicit attach to a blank page with unreadable target info was refused: %q", c.client)
		}
	})
}
