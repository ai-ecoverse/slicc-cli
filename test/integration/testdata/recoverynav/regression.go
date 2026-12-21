package cdp

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	sliccbrowsers "github.com/ai-ecoverse/slicc-browsers"
	"github.com/ai-ecoverse/slicc-browsers/engine"
	"github.com/ai-ecoverse/slicc-cli/internal/protect"
)

const (
	rnTarget      = "RN-PAGE"
	rnClient      = "RN-CLIENT"
	rnNav         = "RN-GUARD"
	rnAttachID    = 70
	rnAway        = "https://ordinary.test/away"
	rnProtected   = "https://seven.sliccy.ai/missing?q=secret#frag"
	rnVault       = "https://vault.sliccy.ai/doc"
	rnOrdinaryErr = "https://ordinary.test/missing"
	rnUnparseable = "http://exa mple.sliccy.ai/protected"
	rnChromeError = "chrome-error://chromewebdata/"
)

type rnChrome struct {
	t           *testing.T
	g           *guard
	failed      string
	url         string
	origin      string
	unreachable string
	loader      string
	info        string
	title       string
	hold        bool
	held        []int64
	next        int64
	client      []string
}

func rnNewChrome(t *testing.T) *rnChrome {
	t.Helper()
	o, err := protect.New([]string{"https://seven.sliccy.ai", "https://vault.sliccy.ai"})
	if err != nil {
		t.Fatal(err)
	}
	g := newGuard(o, nil)
	g.relaySession = "RELAY"
	return &rnChrome{t: t, g: g, url: rnAway, origin: "https://ordinary.test", loader: "L0", info: rnAway, title: "away", next: 100}
}

func rnOutbound(raw []byte) (id int64, method, session string) {
	var m struct {
		ID        *int64 `json:"id"`
		Method    string `json:"method"`
		SessionID string `json:"sessionId"`
	}
	_ = json.Unmarshal(raw, &m)
	if m.ID != nil {
		id = *m.ID
	}
	return id, m.Method, m.SessionID
}

func (c *rnChrome) take(v browserVerdict) {
	if v.forward != nil {
		c.client = append(c.client, string(v.forward))
	}
	for _, p := range v.page {
		c.client = append(c.client, string(p))
	}
	c.outbound(v.send)
}

func (c *rnChrome) outbound(send [][]byte) {
	for _, raw := range send {
		id, method, session := rnOutbound(raw)
		switch method {
		case "Page.getFrameTree":
			if c.hold {
				c.held = append(c.held, id)
				continue
			}
			c.feed(c.frameTreeAnswer(id, session))
		case "Target.getTargetInfo":
			c.feed(encode(map[string]any{"id": id, "sessionId": session, "result": map[string]any{
				"targetInfo": map[string]any{"targetId": rnTarget, "type": "page", "url": c.info, "title": c.title, "browserContextId": "CTX"},
			}}))
		}
	}
}

func (c *rnChrome) frameTreeAnswer(id int64, session string) []byte {
	frame := map[string]any{"id": rnTarget, "loaderId": c.loader, "url": c.url, "securityOrigin": c.origin, "mimeType": "text/html"}
	if c.unreachable != "" {
		frame["unreachableUrl"] = c.unreachable
	}
	m := map[string]any{"id": id, "result": map[string]any{"frameTree": map[string]any{"frame": frame}}}
	if session != "" {
		m["sessionId"] = session
	}
	return encode(m)
}

func (c *rnChrome) feed(raw []byte) {
	c.take(c.g.fromBrowser(raw))
}

func (c *rnChrome) answerHeld(fail bool) {
	for round := 0; len(c.held) > 0 && round < 16; round++ {
		held := c.held
		c.held = nil
		for _, id := range held {
			if fail {
				c.feed(encode(map[string]any{"id": id, "sessionId": rnNav, "error": map[string]any{"code": -32000, "message": "Frame tree is not available"}}))
				continue
			}
			c.feed(c.frameTreeAnswer(id, rnNav))
		}
	}
}

func rnEvent(session, method string, params map[string]any) []byte {
	m := map[string]any{"method": method, "params": params}
	if session != "" {
		m["sessionId"] = session
	}
	return encode(m)
}

func (c *rnChrome) frameParams() map[string]any {
	frame := map[string]any{"id": rnTarget, "loaderId": c.loader, "url": c.url, "securityOrigin": c.origin, "mimeType": "text/html"}
	if c.unreachable != "" {
		frame["unreachableUrl"] = c.unreachable
	}
	return map[string]any{"frame": frame, "type": "Navigation"}
}

func (c *rnChrome) targetInfo() map[string]any {
	return map[string]any{"targetInfo": map[string]any{"targetId": rnTarget, "type": "page", "url": c.info, "title": c.title, "browserContextId": "CTX", "attached": true}}
}

func (c *rnChrome) started(url, loader string) {
	p := map[string]any{"frameId": rnTarget, "loaderId": loader, "url": url, "navigationType": "differentDocument"}
	c.feed(rnEvent(rnNav, "Page.frameStartedNavigating", p))
	c.feed(rnEvent(rnClient, "Page.frameStartedNavigating", p))
}

func (c *rnChrome) paused(url, request string) {
	c.feed(rnEvent(rnNav, "Fetch.requestPaused", map[string]any{
		"requestId": "F-" + request, "networkId": request, "frameId": rnTarget, "resourceType": "Document",
		"request": map[string]any{"url": url, "method": "GET", "headers": map[string]any{}},
	}))
}

func (c *rnChrome) loadingFailed(request string) {
	p := map[string]any{"requestId": request, "type": "Document", "errorText": "net::ERR_BLOCKED_BY_CLIENT", "canceled": false}
	c.feed(rnEvent(rnNav, "Network.loadingFailed", p))
}

func (c *rnChrome) commitError(failed, loader string) {
	c.url, c.origin, c.unreachable, c.loader = rnChromeError, "://", failed, loader
}

func (c *rnChrome) commitDocument(url, origin, loader string) {
	c.url, c.origin, c.unreachable, c.loader = url, origin, "", loader
}

func (c *rnChrome) guardCommit() {
	c.feed(rnEvent(rnNav, "Page.frameNavigated", c.frameParams()))
}

func (c *rnChrome) clientCommit() {
	c.feed(rnEvent(rnClient, "Page.frameNavigated", c.frameParams()))
}

func (c *rnChrome) infoChanged(url, title string) {
	c.info, c.title = url, title
	c.feed(rnEvent("RELAY", "Target.targetInfoChanged", c.targetInfo()))
}

func (c *rnChrome) stopped() {
	p := map[string]any{"frameId": rnTarget}
	c.feed(rnEvent(rnNav, "Page.frameStoppedLoading", p))
	c.feed(rnEvent(rnClient, "Page.frameStoppedLoading", p))
}

func (c *rnChrome) attach() {
	t := c.t
	t.Helper()
	c.feed(rnEvent("RELAY", "Target.targetCreated", c.targetInfo()))
	ready := make(chan struct{})
	close(ready)
	nt := &navTarget{target: rnTarget, session: rnNav, ready: ready, done: true, fetchArmed: true, documentURL: rnAway, securityOrigin: "https://ordinary.test", loaderID: "L0"}
	c.g.navTargets[rnTarget] = nt
	c.g.navSessions[rnNav] = nt
	pv := c.g.fromCommand(&command{id: rnAttachID, method: "Target.attachToTarget", params: map[string]any{"targetId": rnTarget, "flatten": true}}, rnAttachID, true)
	if pv.reply != nil {
		t.Fatalf("client attach refused: %s", pv.reply)
	}
	c.outbound(pv.send)
	c.feed(encode(map[string]any{"method": "Target.attachedToTarget", "params": map[string]any{
		"sessionId": rnClient, "waitingForDebugger": false,
		"targetInfo": map[string]any{"targetId": rnTarget, "type": "page", "url": rnAway, "title": "away", "browserContextId": "CTX", "attached": true},
	}}))
	c.feed(encode(map[string]any{"id": rnAttachID, "result": map[string]any{"sessionId": rnClient}}))
	if c.g.sessions[rnClient] == nil {
		t.Fatalf("client session not admitted: %v", c.client)
	}
}

func (c *rnChrome) failLoad(failed string) {
	c.failed = failed
	c.started(failed, "L1")
	if c.g.o.Loaded(failed) {
		c.paused(failed, "L1")
	}
	c.loadingFailed("L1")
	c.commitError(failed, "L1")
	c.guardCommit()
	c.clientCommit()
	c.infoChanged(rnChromeError, protect.Host(failed))
	c.stopped()
	c.answerHeld(false)
}

func rnSettledErrorPage(t *testing.T, failed string) *rnChrome {
	t.Helper()
	c := rnNewChrome(t)
	c.attach()
	c.failLoad(failed)
	nt := c.g.navTargets[rnTarget]
	if nt == nil || !nt.done || nt.failed || nt.confirm == nil || !nt.confirm.done || nt.confirm.failed || nt.errorURL != failed {
		t.Fatalf("error page not settled: nt=%+v", nt)
	}
	if c.g.errorPageSessionLocked(rnClient) != c.g.o.Loaded(failed) {
		t.Fatalf("error page session = %t for %s", c.g.errorPageSessionLocked(rnClient), failed)
	}
	c.hold = true
	return c
}

func (c *rnChrome) step(name string) {
	switch name {
	case "started":
		c.started(c.failed, "L2")
	case "paused":
		if c.g.o.Loaded(c.failed) {
			c.paused(c.failed, "L2")
		}
	case "loadingFailed":
		c.loadingFailed("L2")
	case "guardCommit":
		c.commitError(c.failed, "L2")
		c.guardCommit()
	case "clientCommit":
		c.commitError(c.failed, "L2")
		c.clientCommit()
	case "clientCommitAgain":
		c.clientCommit()
	case "info":
		c.infoChanged(rnChromeError, protect.Host(c.failed))
	case "infoAgain":
		c.infoChanged(rnChromeError, protect.Host(c.failed))
	case "stopped":
		c.stopped()
	case "confirm":
		c.answerHeld(false)
	case "confirmError":
		c.answerHeld(true)
	default:
		c.t.Fatalf("unknown step %q", name)
	}
}

func (c *rnChrome) command(method string, params map[string]any) *command {
	c.next++
	m := map[string]any{"id": c.next, "method": method, "sessionId": rnClient}
	if params != nil {
		m["params"] = params
	}
	cmd, _, ok := parseCommand(encode(m))
	if !ok {
		c.t.Fatalf("parse %s", method)
	}
	return cmd
}

func rnClassify(v pageVerdict) string {
	switch {
	case v.reply != nil:
		var r struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		_ = json.Unmarshal(v.reply, &r)
		if strings.HasPrefix(r.Error.Message, "slicc: refused: ") {
			return "refused: " + strings.TrimPrefix(r.Error.Message, "slicc: refused: ")
		}
		if r.Error.Message != "" {
			return "error: " + r.Error.Message
		}
		return "reply"
	case v.history != nil:
		return "history"
	case v.closeProof != nil:
		return "close-proof"
	case v.extension != nil:
		return "extension"
	case v.wait != nil:
		return "wait"
	case v.forward != nil:
		return "admit"
	}
	return "empty"
}

func (c *rnChrome) verdict(cmd *command) string {
	v := c.g.fromCommand(cmd, cmd.id, true)
	c.outbound(v.send)
	outcome := rnClassify(v)
	_, pinned := c.g.sealedTrees[callKey{cmd.session, cmd.id}]
	expect := protect.SealedTreeRead(cmd.method) && c.fixtureSealed() && outcome == "admit"
	if pinned != expect {
		c.t.Fatalf("%s: projection pin %t, but the fixture says sealed=%t with outcome %s", cmd.method, pinned, c.fixtureSealed(), outcome)
	}
	if expect {
		c.t.Helper()
		got := c.sealedTreeReply(cmd, c.rawTree(cmd))
		if want := c.projectedTree(cmd); !reflect.DeepEqual(got, want) {
			c.t.Fatalf("sealed %s must carry only the projected root:\n got  %v\n want %v", cmd.method, got, want)
		}
	}
	return outcome
}

func (c *rnChrome) rawTree(cmd *command) map[string]any {
	frame := map[string]any{"id": rnTarget, "loaderId": c.loader, "url": c.url, "securityOrigin": c.origin, "mimeType": "text/html", "domainAndRegistry": "sliccy.ai", "secureContextType": "Secure"}
	if c.unreachable != "" {
		frame["unreachableUrl"] = c.unreachable
	}
	tree := map[string]any{"frame": frame}
	if cmd.method == "Page.getResourceTree" {
		tree["resources"] = []any{map[string]any{"url": rnProtected, "type": "Document", "mimeType": "text/html"}, map[string]any{"url": "https://seven.sliccy.ai/app.js", "type": "Script", "mimeType": "text/javascript"}}
	}
	return map[string]any{"id": cmd.id, "sessionId": cmd.session, "result": map[string]any{"frameTree": tree}}
}

func (c *rnChrome) projectedTree(cmd *command) map[string]any {
	origin := "https://seven.sliccy.ai"
	tree := map[string]any{"frame": map[string]any{"id": rnTarget, "loaderId": c.loader, "url": rnChromeError, "securityOrigin": "://", "unreachableUrl": origin}}
	if cmd.method == "Page.getResourceTree" {
		tree["resources"] = []any{}
	}
	return map[string]any{"id": float64(cmd.id), "sessionId": cmd.session, "result": map[string]any{"frameTree": tree}}
}

func (c *rnChrome) fixtureSealed() bool {
	nt := c.g.navTargets[rnTarget]
	return nt != nil && nt.documentURL == rnChromeError && nt.errorURL == rnProtected && nt.navGen == nt.errorNavGen
}

func (c *rnChrome) answers(cmd *command, from int) []map[string]any {
	var out []map[string]any
	for _, p := range c.client[from:] {
		var m map[string]any
		if json.Unmarshal([]byte(p), &m) == nil && m["id"] == float64(cmd.id) && m["sessionId"] == cmd.session {
			out = append(out, m)
		}
	}
	return out
}

func (c *rnChrome) sealedTreeReply(cmd *command, raw map[string]any) map[string]any {
	c.t.Helper()
	before := len(c.client)
	c.feed(encode(raw))
	got := c.answers(cmd, before)
	if len(got) != 1 {
		c.t.Fatalf("want exactly one answer for sealed %s, got %v", cmd.method, c.client[before:])
	}
	return got[0]
}

func (c *rnChrome) confirmOpenOrFailed() bool {
	nt := c.g.navTargets[rnTarget]
	return nt != nil && nt.confirm != nil && (!nt.confirm.done || nt.confirm.failed)
}

func rnClosed(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

type rnIssue struct {
	outcome   string
	parked    bool
	gated     bool
	confirmAt bool
	sealedAt  bool
}

func (c *rnChrome) run(script []string, at int, mode string, method string, params map[string]any) rnIssue {
	var res rnIssue
	var parked *command
	var wait <-chan struct{}
	issue := func() {
		cmd := c.command(method, params)
		res.confirmAt = c.confirmOpenOrFailed()
		nt := c.g.navTargets[rnTarget]
		res.sealedAt = nt != nil && nt.documentURL == rnChromeError && nt.errorURL == rnProtected && nt.navGen == nt.errorNavGen
		if mode == "relay" {
			if w := c.g.commandWait(cmd); w != nil {
				parked, wait, res.parked = cmd, w, true
				return
			}
		}
		if mode == "toctou" {
			if w := c.g.commandWait(cmd); w != nil {
				c.t.Fatalf("toctou row: the park check already waits at %d", at)
			}
			c.step(script[at])
			res.confirmAt = c.confirmOpenOrFailed()
		}
		res.outcome = c.verdict(cmd)
	}
	release := func() {
		for wait != nil && rnClosed(wait) {
			if w := c.g.commandWait(parked); w != nil {
				wait = w
				continue
			}
			wait = nil
			res.gated = c.confirmOpenOrFailed()
			res.outcome = c.verdict(parked)
		}
	}
	for i := 0; i <= len(script); i++ {
		if i == at {
			issue()
			if mode == "toctou" {
				continue
			}
		}
		release()
		if i < len(script) {
			c.step(script[i])
		}
	}
	release()
	if wait != nil {
		res.outcome = "parked"
	}
	return res
}

var (
	rnSettle   = []string{"started", "paused", "loadingFailed", "guardCommit", "clientCommit", "info", "stopped", "confirm"}
	rnFail     = []string{"started", "paused", "loadingFailed", "guardCommit", "clientCommit", "info", "stopped", "confirmError"}
	rnInfoLead = []string{"started", "paused", "loadingFailed", "info", "guardCommit", "clientCommit", "stopped", "confirm"}
)

var rnScripts = []struct {
	name   string
	script []string
}{
	{"settle", rnSettle},
	{"fail", rnFail},
	{"info-first", rnInfoLead},
}

func rnPosition(script []string, at int) string {
	if at == 0 {
		return "before-" + script[0]
	}
	return "after-" + script[at-1]
}

func rnAdmitted(outcome string) bool {
	return outcome == "admit" || outcome == "history" || outcome == "close-proof"
}

var rnRecovery = []struct {
	name   string
	method string
	params map[string]any
}{
	{"navigate-away", "Page.navigate", map[string]any{"url": rnAway}},
	{"reload", "Page.reload", map[string]any{}},
	{"page-close", "Page.close", nil},
}

func TestRecoveryNavOrderMatrix(t *testing.T) {
	for _, cmd := range rnRecovery {
		for _, sc := range rnScripts {
			for at := 0; at <= len(sc.script); at++ {
				for _, mode := range []string{"direct", "relay"} {
					name := fmt.Sprintf("%s/%s/%s/%s", cmd.name, sc.name, rnPosition(sc.script, at), mode)
					t.Run(name, func(t *testing.T) {
						c := rnSettledErrorPage(t, rnProtected)
						res := c.run(sc.script, at, mode, cmd.method, cmd.params)
						if !rnAdmitted(res.outcome) {
							t.Errorf("own-tab recovery %s on a protected error page was not admitted (parked=%t confirm-open-or-failed=%t gated=%t): %s", cmd.method, res.parked, res.confirmAt, res.gated, res.outcome)
						}
					})
				}
			}
		}
	}
}

func TestRecoveryNavToctouOpensConfirm(t *testing.T) {
	for _, cmd := range rnRecovery {
		t.Run(cmd.name, func(t *testing.T) {
			c := rnSettledErrorPage(t, rnProtected)
			res := c.run(rnSettle, 4, "toctou", cmd.method, cmd.params)
			if !res.confirmAt {
				t.Fatalf("the client commit did not open a confirm")
			}
			if !rnAdmitted(res.outcome) {
				t.Errorf("own-tab recovery %s that passed the park check before the client commit was refused: %s", cmd.method, res.outcome)
			}
		})
	}
}

var rnContent = []struct {
	name   string
	method string
	params map[string]any
}{
	{"evaluate", "Runtime.evaluate", map[string]any{"expression": "location.href"}},
	{"call-function", "Runtime.callFunctionOn", map[string]any{"functionDeclaration": "function() { return location.href; }"}},
	{"dom", "DOM.getDocument", map[string]any{}},
	{"outer-html", "DOM.getOuterHTML", map[string]any{}},
	{"snapshot", "DOMSnapshot.captureSnapshot", map[string]any{"computedStyles": []any{}}},
	{"screenshot", "Page.captureScreenshot", map[string]any{}},
	{"pdf", "Page.printToPDF", map[string]any{}},
	{"screencast", "Page.startScreencast", map[string]any{}},
	{"ax-tree", "Accessibility.getFullAXTree", map[string]any{}},
	{"resource-content", "Page.getResourceContent", map[string]any{"frameId": rnTarget, "url": rnProtected}},
	{"scripted-reload", "Page.reload", map[string]any{"scriptToEvaluateOnLoad": "window.__x = 1"}},
	{"debugger-pause", "Debugger.pause", map[string]any{}},
}

func TestRecoveryNavContentStaysRefused(t *testing.T) {
	for _, cmd := range rnContent {
		for _, sc := range rnScripts {
			for at := 0; at <= len(sc.script); at++ {
				name := fmt.Sprintf("%s/%s/%s", cmd.name, sc.name, rnPosition(sc.script, at))
				t.Run(name, func(t *testing.T) {
					c := rnSettledErrorPage(t, rnProtected)
					res := c.run(sc.script, at, "direct", cmd.method, cmd.params)
					if !strings.HasPrefix(res.outcome, "refused: ") {
						t.Fatalf("%s on a protected error page must stay refused: %s", cmd.method, res.outcome)
					}
					if !res.confirmAt && res.outcome != "refused: "+refusedErrorPage {
						t.Errorf("%s on a settled protected error page: want the error-page refusal, got %s", cmd.method, res.outcome)
					}
				})
			}
		}
	}
}

var rnReads = []struct {
	name    string
	method  string
	params  map[string]any
	settled string
}{
	{"frame-tree", "Page.getFrameTree", nil, "admit"},
	{"resource-tree", "Page.getResourceTree", nil, "refused: " + refusedErrorPage},
	{"navigation-history", "Page.getNavigationHistory", nil, "admit"},
	{"runtime-enable", "Runtime.enable", nil, "admit"},
	{"lifecycle", "Page.setLifecycleEventsEnabled", map[string]any{"enabled": true}, "admit"},
	{"stop-loading", "Page.stopLoading", nil, "admit"},
	{"reset-history", "Page.resetNavigationHistory", nil, "admit"},
	{"bring-to-front", "Page.bringToFront", nil, "admit"},
	{"target-info", "Target.getTargetInfo", nil, "admit"},
}

func TestRecoveryNavReadsKeepConfirmGate(t *testing.T) {
	for _, cmd := range rnReads {
		for _, sc := range rnScripts {
			for at := 0; at <= len(sc.script); at++ {
				name := fmt.Sprintf("%s/%s/%s", cmd.name, sc.name, rnPosition(sc.script, at))
				t.Run(name, func(t *testing.T) {
					c := rnSettledErrorPage(t, rnProtected)
					res := c.run(sc.script, at, "direct", cmd.method, cmd.params)
					want := cmd.settled
					if res.sealedAt && cmd.method == "Page.resetNavigationHistory" {
						want = "refused: " + refusedErrorPage
					} else if res.confirmAt && !res.sealedAt {
						want = "refused: " + refusedGuard
					} else if res.sealedAt && protect.SealedTreeRead(cmd.method) {
						want = "admit"
					}
					if res.outcome != want {
						t.Errorf("%s on a protected error page (confirm-open-or-failed=%t): want %q, got %q", cmd.method, res.confirmAt, want, res.outcome)
					}
				})
			}
		}
	}
}

func TestRecoveryNavDestinationsStayRefused(t *testing.T) {
	rows := []struct {
		name   string
		method string
		params map[string]any
		want   string
	}{
		{"navigate-protected", "Page.navigate", map[string]any{"url": rnProtected}, refusedTarget},
		{"navigate-vault", "Page.navigate", map[string]any{"url": rnVault}, refusedTarget},
		{"navigate-unparseable", "Page.navigate", map[string]any{"url": rnUnparseable}, refusedInheritedNavigation},
		{"navigate-about-blank", "Page.navigate", map[string]any{"url": "about:blank"}, refusedInheritedNavigation},
		{"navigate-javascript", "Page.navigate", map[string]any{"url": "javascript:location.href"}, "Page.navigate to a javascript: URL runs script in the page; use Runtime.evaluate"},
		{"scripted-reload", "Page.reload", map[string]any{"scriptToEvaluateOnLoad": "window.__x = 1"}, refusedErrorPage},
	}
	states := []struct {
		name   string
		script []string
		at     int
	}{
		{"settled", rnSettle, 8},
		{"confirm-open", rnSettle, 5},
		{"confirm-failed", rnFail, 8},
	}
	for _, row := range rows {
		for _, st := range states {
			t.Run(row.name+"/"+st.name, func(t *testing.T) {
				c := rnSettledErrorPage(t, rnProtected)
				res := c.run(st.script, st.at, "direct", row.method, row.params)
				if !strings.HasPrefix(res.outcome, "refused: ") {
					t.Fatalf("%s must stay refused: %s", row.name, res.outcome)
				}
				if !res.confirmAt && res.outcome != "refused: "+row.want {
					t.Errorf("%s: want %q, got %q", row.name, row.want, res.outcome)
				}
			})
		}
	}
}

func TestRecoveryNavGuardLostStaysRefused(t *testing.T) {
	for _, cmd := range rnRecovery {
		for _, st := range []struct {
			name   string
			script []string
			at     int
		}{{"settled", rnSettle, 8}, {"confirm-open", rnSettle, 5}, {"confirm-failed", rnFail, 8}} {
			t.Run(cmd.name+"/"+st.name, func(t *testing.T) {
				c := rnSettledErrorPage(t, rnProtected)
				for _, s := range st.script[:st.at] {
					c.step(s)
				}
				c.feed(rnEvent("RELAY", "Target.detachedFromTarget", map[string]any{"sessionId": rnNav, "targetId": rnTarget}))
				nt := c.g.navTargets[rnTarget]
				if nt == nil || !nt.failed {
					t.Fatalf("guard session loss did not fail the nav target: %+v", nt)
				}
				got := c.verdict(c.command(cmd.method, cmd.params))
				if got != "refused: "+refusedGuard {
					t.Errorf("%s after the guard lost the target must stay refused: %s", cmd.method, got)
				}
			})
		}
	}
}

func TestRecoveryNavRestoredProtectedStaysRefused(t *testing.T) {
	for _, cmd := range rnRecovery {
		t.Run(cmd.name, func(t *testing.T) {
			c := rnSettledErrorPage(t, rnProtected)
			c.step("started")
			c.commitDocument(rnProtected, "https://seven.sliccy.ai", "L2")
			c.guardCommit()
			c.clientCommit()
			got := c.verdict(c.command(cmd.method, cmd.params))
			if rnAdmitted(got) {
				t.Errorf("%s on a target that restored a protected document must stay refused: %s", cmd.method, got)
			}
		})
	}
}

func rnHistory(c *rnChrome) {
	nt := c.g.navTargets[rnTarget]
	raw, _ := json.Marshal(map[string]any{"currentIndex": 2, "entries": []any{
		map[string]any{"id": 1, "url": rnAway, "userTypedURL": rnAway, "title": "away"},
		map[string]any{"id": 2, "url": rnVault, "userTypedURL": rnVault, "title": "vault"},
		map[string]any{"id": 3, "url": rnProtected, "userTypedURL": rnProtected, "title": "seven.sliccy.ai"},
	}})
	c.g.rememberHistoryRefusals(nt, message{Result: raw})
}

func rnHistoryAnswer() message {
	raw, _ := json.Marshal(map[string]any{"currentIndex": 2, "entries": []any{
		map[string]any{"id": 1, "url": rnAway, "userTypedURL": rnAway, "title": "away"},
		map[string]any{"id": 2, "url": rnVault, "userTypedURL": rnVault, "title": "vault"},
		map[string]any{"id": 3, "url": rnChromeError, "userTypedURL": rnProtected, "title": "seven.sliccy.ai"},
	}})
	return message{Result: raw}
}

func TestRecoveryNavHistoryKeepsItsRules(t *testing.T) {
	states := []struct {
		name   string
		script []string
		at     int
	}{
		{"settled", rnSettle, 8},
		{"confirm-open", rnSettle, 5},
		{"confirm-failed", rnFail, 8},
	}
	for _, st := range states {
		t.Run("ordinary-entry/"+st.name, func(t *testing.T) {
			c := rnSettledErrorPage(t, rnProtected)
			rnHistory(c)
			for _, s := range st.script[:st.at] {
				c.step(s)
			}
			cmd := c.command("Page.navigateToHistoryEntry", map[string]any{"entryId": json.Number("1")})
			first := c.verdict(cmd)
			if first != "history" {
				t.Fatalf("history entry to an ordinary page was not sent to the history check: %s", first)
			}
			after := rnClassify(c.g.afterHistory(cmd, rnHistoryAnswer(), true))
			if after != "admit" {
				t.Errorf("own-tab recovery back to an ordinary entry was refused: %s", after)
			}
		})
		for _, entry := range []string{"2", "3"} {
			t.Run("protected-entry-"+entry+"/"+st.name, func(t *testing.T) {
				c := rnSettledErrorPage(t, rnProtected)
				rnHistory(c)
				for _, s := range st.script[:st.at] {
					c.step(s)
				}
				cmd := c.command("Page.navigateToHistoryEntry", map[string]any{"entryId": json.Number(entry)})
				first := c.verdict(cmd)
				if first == "history" {
					first = rnClassify(c.g.afterHistory(cmd, rnHistoryAnswer(), true))
				}
				if !strings.HasPrefix(first, "refused: ") {
					t.Errorf("history entry %s that restores a protected document must stay refused: %s", entry, first)
				}
			})
		}
	}
}

func TestRecoveryNavOrdinaryTwin(t *testing.T) {
	for _, cmd := range rnRecovery {
		t.Run("ordinary-error-page/"+cmd.name, func(t *testing.T) {
			c := rnSettledErrorPage(t, rnOrdinaryErr)
			for _, st := range []struct {
				name   string
				script []string
				at     int
				want   string
			}{
				{"confirm-open", rnSettle, 5, "refused: " + refusedGuard},
				{"confirm-unreadable", rnFail, 8, ""},
			} {
				cc := rnSettledErrorPage(t, rnOrdinaryErr)
				res := cc.run(st.script, st.at, "direct", cmd.method, cmd.params)
				if st.want == "" {
					if res.confirmAt || !rnAdmitted(res.outcome) {
						t.Errorf("%s on an ordinary error page whose confirm read was unreadable: want admitted, got %q (confirm-open-or-failed=%t)", cmd.method, res.outcome, res.confirmAt)
					}
					continue
				}
				if !res.confirmAt || res.outcome != st.want {
					t.Errorf("%s on an ordinary error page with the confirm %s: want %q, got %q (confirm-open-or-failed=%t)", cmd.method, st.name, st.want, res.outcome, res.confirmAt)
				}
			}
			res := c.run(rnSettle, 8, "direct", cmd.method, cmd.params)
			if !rnAdmitted(res.outcome) {
				t.Errorf("%s on a settled ordinary error page: %s", cmd.method, res.outcome)
			}
		})
		t.Run("ordinary-page/"+cmd.name, func(t *testing.T) {
			for _, fail := range []bool{false, true} {
				c := rnNewChrome(t)
				c.attach()
				c.hold = true
				c.started("about:blank", "L1")
				c.commitDocument("about:blank", "https://ordinary.test", "L1")
				c.guardCommit()
				c.clientCommit()
				if fail {
					c.answerHeld(true)
				}
				if c.confirmOpenOrFailed() == fail {
					t.Fatalf("ordinary page: confirm open=%t after an unreadable read=%t", !fail, fail)
				}
				got := c.verdict(c.command(cmd.method, cmd.params))
				if fail && !rnAdmitted(got) {
					t.Errorf("%s on a blank page whose confirm read was unreadable is ordinary: %s", cmd.method, got)
				}
				if !fail && got != "refused: "+refusedGuard {
					t.Errorf("%s on an ordinary page with an open confirm must keep its refusal: %s", cmd.method, got)
				}
			}
		})
	}
}

func TestRecoveryNavSameValue(t *testing.T) {
	for _, cmd := range rnRecovery {
		t.Run("repeat/"+cmd.name, func(t *testing.T) {
			c := rnSettledErrorPage(t, rnProtected)
			for _, s := range rnFail {
				c.step(s)
			}
			for i := 0; i < 3; i++ {
				if got := c.verdict(c.command(cmd.method, cmd.params)); !rnAdmitted(got) {
					t.Errorf("repeat %d of %s after a failed confirm: %s", i, cmd.method, got)
				}
			}
			if got := c.verdict(c.command("Runtime.evaluate", map[string]any{"expression": "1"})); !strings.HasPrefix(got, "refused: ") {
				t.Errorf("content after repeated recovery commands: %s", got)
			}
		})
		t.Run("replayed-events/"+cmd.name, func(t *testing.T) {
			script := []string{"started", "paused", "loadingFailed", "guardCommit", "clientCommit", "clientCommitAgain", "info", "infoAgain", "stopped", "confirm"}
			for at := 0; at <= len(script); at++ {
				c := rnSettledErrorPage(t, rnProtected)
				res := c.run(script, at, "direct", cmd.method, cmd.params)
				if !rnAdmitted(res.outcome) {
					t.Errorf("%s at %s with replayed events: %s", cmd.method, rnPosition(script, at), res.outcome)
				}
			}
		})
	}
}

func (c *rnChrome) recoverLocation() string {
	p := map[string]any{"context": map[string]any{"id": 7, "uniqueId": "RN-ORDINARY", "origin": c.origin, "auxData": map[string]any{"frameId": rnTarget, "type": "default", "isDefault": true}}}
	for _, s := range []string{rnNav, rnClient} {
		c.feed(rnEvent(s, "Runtime.executionContextCreated", p))
	}
	cmd := c.command("Runtime.evaluate", map[string]any{"expression": "location.href"})
	v := c.g.fromCommand(cmd, cmd.id, true)
	c.outbound(v.send)
	if v.forward != nil {
		var raw struct{ Params map[string]any }
		_ = json.Unmarshal(v.forward, &raw)
		if raw.Params["uniqueContextId"] != "RN-ORDINARY" {
			c.t.Fatal("recovered read not bound to the current ordinary document")
		}
	}
	return rnClassify(v)
}

func TestRecoveryNavRecoversAfterNavigate(t *testing.T) {
	for _, st := range []struct {
		name   string
		script []string
		at     int
	}{{"confirm-open", rnSettle, 5}, {"confirm-failed", rnFail, 8}, {"settled", rnSettle, 8}} {
		t.Run(st.name, func(t *testing.T) {
			c := rnSettledErrorPage(t, rnProtected)
			for _, s := range st.script[:st.at] {
				c.step(s)
			}
			if got := c.verdict(c.command("Page.navigate", map[string]any{"url": rnAway})); got != "admit" {
				t.Fatalf("recovery navigate: %s", got)
			}
			c.started(rnAway, "L3")
			c.commitDocument(rnAway, "https://ordinary.test", "L3")
			c.guardCommit()
			c.clientCommit()
			c.infoChanged(rnAway, "away")
			c.stopped()
			c.answerHeld(false)
			if c.confirmOpenOrFailed() {
				t.Fatalf("confirm still open or failed after the recovery commit: %+v", c.g.navTargets[rnTarget].confirm)
			}
			if c.g.errorPageSessionLocked(rnClient) {
				t.Fatal("still an error page after the recovery commit")
			}
			if got := c.verdict(c.command("Page.getFrameTree", nil)); got != "admit" {
				t.Errorf("frame tree after recovery: %s", got)
			}
			if got := c.verdict(c.command("Page.resetNavigationHistory", nil)); got != "admit" {
				t.Errorf("reset after recovery: %s", got)
			}
			if got := c.recoverLocation(); got != "admit" {
				c.t.Errorf("evaluate after ordinary recovery: %s", got)
			}
			for _, p := range c.client {
				if out := string(c.g.scrub([]byte(p))); strings.Contains(out, "q=secret") {
					t.Errorf("client saw the protected URL: %s", out)
				}
			}
		})
	}
}

func TestRecoveryNavLiveFixtureShape(t *testing.T) {
	for _, mode := range []string{"toctou", "relay"} {
		t.Run(mode, func(t *testing.T) {
			c := rnSettledErrorPage(t, rnProtected)
			c.hold = false
			frame := c.verdict(c.command("Page.getFrameTree", nil))
			evaluate := c.verdict(c.command("Runtime.evaluate", map[string]any{"expression": "location.href"}))
			dom := c.verdict(c.command("DOM.getDocument", map[string]any{}))
			screenshot := c.verdict(c.command("Page.captureScreenshot", map[string]any{}))
			reload := c.verdict(c.command("Page.reload", map[string]any{}))
			c.hold = true
			res := c.run(rnSettle, 4, mode, "Page.navigate", map[string]any{"url": rnAway})
			if rnAdmitted(res.outcome) {
				c.started(rnAway, "L3")
				c.commitDocument(rnAway, "https://ordinary.test", "L3")
				c.guardCommit()
				c.clientCommit()
				c.infoChanged(rnAway, "away")
				c.stopped()
				c.answerHeld(false)
			}
			reset := c.verdict(c.command("Page.resetNavigationHistory", nil))
			afterReset := c.recoverLocation()
			tuple := fmt.Sprintf("Frame=%s Evaluate=%s DOM=%s Screenshot=%s Reload=%s Navigate=%s Reset=%s AfterReset=%s", frame, evaluate, dom, screenshot, reload, res.outcome, reset, afterReset)
			refused := func(s string) bool { return strings.HasPrefix(s, "refused: ") }
			if frame != "admit" || reload != "admit" || reset != "admit" || !refused(evaluate) || !refused(dom) || !refused(screenshot) || afterReset != "admit" {
				t.Fatalf("fixture shape changed: %s", tuple)
			}
			if !rnAdmitted(res.outcome) {
				t.Errorf("trial recovery (parked=%t): %s", res.parked, tuple)
			}
		})
	}
}

func TestRecoveryNavUnknownLookup(t *testing.T) {
	cmds := append(append([]struct {
		name   string
		method string
		params map[string]any
	}{}, rnRecovery...), struct {
		name   string
		method string
		params map[string]any
	}{"history", "Page.navigateToHistoryEntry", map[string]any{"entryId": json.Number("1")}})
	rows := []struct {
		name    string
		session string
		prepare func(g *guard)
		want    string
	}{
		{"unknown-session", "RN-UNKNOWN", func(*guard) {}, `{"error":{"code":-32001,"message":"Session with given id not found."},"id":%d,"sessionId":"RN-UNKNOWN"}`},
		{"pending-session", "RN-PENDING", func(g *guard) { _ = g.sessionWait("RN-PENDING") }, "PENDING"},
		{"target-without-nav-guard", "RN-ORPHAN", func(g *guard) {
			g.targets["RN-NOWHERE"] = &target{id: "RN-NOWHERE", typ: "page", url: rnChromeError}
			g.sessions["RN-ORPHAN"] = &session{id: "RN-ORPHAN", target: "RN-NOWHERE", typ: "page"}
		}, `{"error":{"code":-32000,"message":"slicc: refused: slicc can't keep seven's origin out of this target"},"id":%d,"sessionId":"RN-ORPHAN"}`},
	}
	for _, row := range rows {
		for _, cmd := range cmds {
			t.Run(row.name+"/"+cmd.name, func(t *testing.T) {
				c := rnSettledErrorPage(t, rnProtected)
				for _, s := range rnFail {
					c.step(s)
				}
				row.prepare(c.g)
				m := map[string]any{"id": 500, "method": cmd.method, "sessionId": row.session}
				if cmd.params != nil {
					m["params"] = cmd.params
				}
				parsed, _, ok := parseCommand(encode(m))
				if !ok {
					t.Fatal("parse")
				}
				if c.g.errorPageSessionLocked(row.session) {
					t.Fatalf("%s counts as an error page", row.session)
				}
				v := c.g.fromCommand(parsed, 500, true)
				got := string(v.reply)
				if v.reply == nil {
					got = rnClassify(v)
				}
				want := fmt.Sprintf(row.want, 500)
				if row.want == "PENDING" {
					want = "admit"
					if cmd.method == "Page.navigateToHistoryEntry" {
						want = "history"
					}
				}
				if got != want {
					t.Errorf("%s %s: want %s, got %s", row.name, cmd.method, want, got)
				}
			})
		}
	}
}

func (c *rnChrome) admitSealedTree(method string, params map[string]any) *command {
	c.t.Helper()
	cmd := c.command(method, params)
	v := c.g.fromCommand(cmd, cmd.id, true)
	c.outbound(v.send)
	if got := rnClassify(v); got != "admit" {
		c.t.Fatalf("%s on the sealed root: %s", method, got)
	}
	if _, ok := c.g.sealedTrees[callKey{cmd.session, cmd.id}]; !ok {
		c.t.Fatalf("%s on the sealed root did not take the projection path", method)
	}
	return cmd
}

func rnRefusedAnswer(t *testing.T, answer map[string]any) {
	t.Helper()
	e, _ := answer["error"].(map[string]any)
	msg, _ := e["message"].(string)
	if answer["result"] != nil || !strings.HasPrefix(msg, "slicc: refused: ") || strings.Contains(fmt.Sprint(answer), "q=secret") || strings.Contains(fmt.Sprint(answer), "missing") {
		t.Fatalf("want a refusal without the failed URL, got %v", answer)
	}
}

func TestRecoveryNavProvableErrorRoot(t *testing.T) {
	for _, method := range []string{"Page.getFrameTree", "Page.getResourceTree"} {
		t.Run(method, func(t *testing.T) {
			c := rnSettledErrorPage(t, rnProtected)
			nt := c.g.navTargets[rnTarget]
			expected := engine.FailedNavigation{TargetID: c.g.sessions[rnClient].target, FrameID: nt.target, LoaderID: nt.loaderID, FailedURL: nt.errorURL}
			cmd := c.admitSealedTree(method, nil)
			answer := c.sealedTreeReply(cmd, c.rawTree(cmd))
			wire := c.g.scrub(encode(answer))
			var delivered struct {
				Result struct {
					FrameTree struct{ Frame json.RawMessage }
				}
			}
			if err := json.Unmarshal(wire, &delivered); err != nil {
				t.Fatal(err)
			}
			frame := delivered.Result.FrameTree.Frame
			if ok, err := engine.Default().VerifyErrorRoot(rnTarget, frame, expected); err != nil || !ok {
				t.Fatalf("engine did not verify the delivered root against the recorded failed navigation: %s (%v)", wire, err)
			}
			if strings.Contains(string(wire), expected.FailedURL) {
				t.Fatal("failed destination not redacted")
			}
			expected.LoaderID += "-previous"
			if ok, err := engine.Default().VerifyErrorRoot(rnTarget, frame, expected); err != nil || ok {
				t.Fatalf("wrong-loader proof: %t (%v)", ok, err)
			}
		})
	}
}

func TestRecoveryNavSealedFenceRefusal(t *testing.T) {
	want := sliccbrowsers.Default().Refusals["session.changed"]
	if want == "" {
		t.Fatal("missing session.changed catalog entry")
	}
	for _, mode := range []string{"document-changed", "ordinary-recovery", "backend-error", "frame-lock", "invalid-tree"} {
		t.Run(mode, func(t *testing.T) {
			c := rnSettledErrorPage(t, rnProtected)
			cmd := c.admitSealedTree("Page.getFrameTree", nil)
			raw := c.rawTree(cmd)
			switch mode {
			case "document-changed":
				c.feed(rnEvent(rnNav, "Page.documentOpened", map[string]any{"frame": c.frameParams()["frame"]}))
			case "ordinary-recovery":
				c.started(rnAway, "L2")
				c.commitDocument(rnAway, "https://ordinary.test", "L2")
				c.guardCommit()
				c.clientCommit()
				c.infoChanged(rnAway, "away")
				c.stopped()
				c.answerHeld(false)
			case "backend-error":
				delete(raw, "result")
				raw["error"] = map[string]any{"code": -32000, "message": want}
			case "frame-lock":
				c.g.leaseFrameReads = true
			case "invalid-tree":
				raw["result"] = map[string]any{}
			}
			answer := c.sealedTreeReply(cmd, raw)
			rnRefusedAnswer(t, answer)
			var response struct {
				Error struct {
					Code    int
					Message string
				}
			}
			if err := json.Unmarshal(c.g.scrub(encode(answer)), &response); err != nil {
				t.Fatal(err)
			}
			if e := response.Error; e.Code != -32000 || (e.Message == want) != (mode == "document-changed" || mode == "ordinary-recovery") {
				t.Fatalf("unexpected fence refusal: %+v", e)
			}
		})
	}
}

func TestRecoveryNavSealedTree(t *testing.T) {
	for _, method := range []string{"Page.getFrameTree", "Page.getResourceTree"} {
		for name, params := range map[string]map[string]any{"nil-params": nil, "empty-params": {}} {
			t.Run("projected/"+method+"/"+name, func(t *testing.T) {
				c := rnSettledErrorPage(t, rnProtected)
				cmd := c.admitSealedTree(method, params)
				got := c.sealedTreeReply(cmd, c.rawTree(cmd))
				if want := c.projectedTree(cmd); !reflect.DeepEqual(got, want) {
					t.Fatalf("got  %v\nwant %v", got, want)
				}
			})
		}
		t.Run("params-refused/"+method, func(t *testing.T) {
			for _, params := range []map[string]any{{"frameId": rnTarget}, {"depth": 1}} {
				c := rnSettledErrorPage(t, rnProtected)
				cmd := c.command(method, params)
				v := c.g.fromCommand(cmd, cmd.id, true)
				if got := rnClassify(v); !strings.HasPrefix(got, "refused: ") {
					t.Fatalf("%s with %v on the sealed root: %s", method, params, got)
				}
				if _, ok := c.g.sealedTrees[callKey{cmd.session, cmd.id}]; ok {
					t.Fatalf("%s with %v took the projection path", method, params)
				}
			}
		})
		for _, reply := range []string{"old", "new"} {
			t.Run("loader-change/"+reply+"/"+method, func(t *testing.T) {
				c := rnSettledErrorPage(t, rnProtected)
				cmd := c.admitSealedTree(method, nil)
				old := c.rawTree(cmd)
				c.commitError(rnProtected, "L9")
				c.guardCommit()
				c.clientCommit()
				raw := old
				if reply == "new" {
					raw = c.rawTree(cmd)
				}
				rnRefusedAnswer(t, c.sealedTreeReply(cmd, raw))
			})
		}
		t.Run("backend-error/"+method, func(t *testing.T) {
			c := rnSettledErrorPage(t, rnProtected)
			cmd := c.admitSealedTree(method, nil)
			rnRefusedAnswer(t, c.sealedTreeReply(cmd, map[string]any{"id": cmd.id, "sessionId": cmd.session, "error": map[string]any{"code": -32000, "message": "Frame tree for " + rnProtected + " missing"}}))
		})
		t.Run("child-frame/"+method, func(t *testing.T) {
			c := rnSettledErrorPage(t, rnProtected)
			cmd := c.admitSealedTree(method, nil)
			raw := c.rawTree(cmd)
			tree := raw["result"].(map[string]any)["frameTree"].(map[string]any)
			child := map[string]any{"frame": map[string]any{"id": "RN-CHILD", "parentId": rnTarget, "loaderId": "LC", "url": "https://ordinary.test/missing", "securityOrigin": "https://ordinary.test", "mimeType": "text/html"}}
			if method == "Page.getResourceTree" {
				child["resources"] = []any{}
			}
			tree["childFrames"] = []any{child}
			rnRefusedAnswer(t, c.sealedTreeReply(cmd, raw))
		})
		t.Run("unsealed/"+method, func(t *testing.T) {
			c := rnSettledErrorPage(t, rnProtected)
			c.step("started")
			if c.g.sealedSessionLocked(rnClient) != nil || !c.g.errorPageSessionLocked(rnClient) {
				t.Fatal("fixture: the protected error page is not unsealed mid-navigation")
			}
			cmd := c.command(method, nil)
			v := c.g.fromCommand(cmd, cmd.id, true)
			c.outbound(v.send)
			if _, ok := c.g.sealedTrees[callKey{cmd.session, cmd.id}]; ok {
				t.Fatalf("%s on an unsealed root took the sealed projection path", method)
			}
			want := "admit"
			if method == "Page.getResourceTree" {
				want = "refused: " + refusedErrorPage
			}
			if got := rnClassify(v); got != want {
				t.Fatalf("%s on an unsealed protected error page: %s, want %s", method, got, want)
			}
		})
	}
}

func TestRecoveryNavSealedTreeNotInPlainForward(t *testing.T) {
	for _, method := range []string{"Page.getFrameTree", "Page.getResourceTree"} {
		if !slices.Contains(sliccbrowsers.Default().ProtectedOrigins.SealedAllowed, method) || !slices.Contains(sliccbrowsers.Default().ProtectedOrigins.DocumentLock.ProjectedTreeReads, method) {
			t.Errorf("fixture: the catalog no longer lists %s as a projected sealed read", method)
		}
		if protect.SealedCommandAllowed(method) || !protect.SealedTreeRead(method) {
			t.Errorf("%s is in the plain sealed forward", method)
		}
	}
}

func TestRecoveryNavTreeAnswerEvidence(t *testing.T) {
	t.Run("unpinned-sealed-root-refused", func(t *testing.T) {
		c := rnSettledErrorPage(t, rnProtected)
		c.step("started")
		cmd := c.command("Page.getFrameTree", nil)
		v := c.g.fromCommand(cmd, cmd.id, true)
		c.outbound(v.send)
		if got := rnClassify(v); got != "admit" {
			t.Fatalf("fixture: the unsealed read was not forwarded: %s", got)
		}
		c.commitError(rnProtected, "L2")
		got := c.sealedTreeReply(cmd, c.rawTree(cmd))
		rnRefusedAnswer(t, got)
		if strings.Contains(fmt.Sprint(got), "chromewebdata") {
			t.Fatalf("the unpinned sealed root reached the client: %v", got)
		}
	})
	t.Run("unpinned-ordinary-root-forwarded", func(t *testing.T) {
		c := rnSettledErrorPage(t, rnProtected)
		c.step("started")
		cmd := c.command("Page.getFrameTree", nil)
		v := c.g.fromCommand(cmd, cmd.id, true)
		c.outbound(v.send)
		c.commitDocument(rnAway, "https://ordinary.test", "L2")
		got := c.sealedTreeReply(cmd, c.rawTree(cmd))
		if got["result"] == nil {
			t.Fatalf("an ordinary root answer was refused: %v", got)
		}
	})
	t.Run("pinned-protected-origin-consumed", func(t *testing.T) {
		c := rnSettledErrorPage(t, rnProtected)
		cmd := c.admitSealedTree("Page.getFrameTree", nil)
		raw := c.rawTree(cmd)
		raw["result"].(map[string]any)["frameTree"].(map[string]any)["frame"].(map[string]any)["securityOrigin"] = "https://seven.sliccy.ai"
		rnRefusedAnswer(t, c.sealedTreeReply(cmd, raw))
		if tg := c.g.targets[rnTarget]; tg == nil || !tg.executingProtected {
			t.Fatalf("the protected executing origin in the answer was not recorded: %+v", tg)
		}
	})
}

func TestRecoveryNavSealedTreeCorroboration(t *testing.T) {
	for _, order := range []string{"client", "guard", "both"} {
		t.Run(order, func(t *testing.T) {
			c := rnSettledErrorPage(t, rnProtected)
			cmd := c.admitSealedTree("Page.getResourceTree", nil)
			switch order {
			case "client":
				c.clientCommit()
			case "guard":
				c.guardCommit()
			case "both":
				c.guardCommit()
				c.clientCommit()
				c.stopped()
			}
			got := c.sealedTreeReply(cmd, c.rawTree(cmd))
			if want := c.projectedTree(cmd); !reflect.DeepEqual(got, want) {
				t.Fatalf("a repeated report of the same commit refused the read:\n got  %v\n want %v", got, want)
			}
		})
	}
}

func TestRecoveryNavSealedTreeTeardown(t *testing.T) {
	t.Run("session-detached", func(t *testing.T) {
		c := rnSettledErrorPage(t, rnProtected)
		cmd := c.admitSealedTree("Page.getFrameTree", nil)
		c.feed(rnEvent("", "Target.detachedFromTarget", map[string]any{"sessionId": rnClient, "targetId": rnTarget}))
		for k := range c.g.sealedTrees {
			if k.session == rnClient {
				t.Fatalf("a sealed tree pin outlived its session: %+v", k)
			}
		}
		for k := range c.g.treeCalls {
			if k.session == rnClient {
				t.Fatalf("a tree call outlived its session: %+v", k)
			}
		}
		before := len(c.client)
		c.feed(encode(c.rawTree(cmd)))
		if got := c.answers(cmd, before); len(got) != 0 {
			t.Fatalf("a late answer reached the client after teardown: %v", got)
		}
	})
	t.Run("bounded", func(t *testing.T) {
		c := rnSettledErrorPage(t, rnProtected)
		for range maxSealedTrees {
			c.admitSealedTree("Page.getFrameTree", nil)
		}
		cmd := c.command("Page.getFrameTree", nil)
		v := c.g.fromCommand(cmd, cmd.id, true)
		if got := rnClassify(v); !strings.HasPrefix(got, "refused: ") || len(c.g.sealedTrees) != maxSealedTrees {
			t.Fatalf("read past the pin bound: %s with %d pins", got, len(c.g.sealedTrees))
		}
	})
}

func TestRecoveryNavSealedTreeFrameLock(t *testing.T) {
	const child = "RN-CHILD"
	for _, method := range []string{"Page.getFrameTree", "Page.getResourceTree"} {
		t.Run(method, func(t *testing.T) {
			c := rnSettledErrorPage(t, rnProtected)
			if c.g.frames[rnTarget] == nil {
				c.g.frames[rnTarget] = map[string]bool{}
			}
			c.g.frames[rnTarget][child] = true
			c.g.childFrames[child] = rnVault
			c.g.failedFrameURLs[child] = true
			cmd := c.command(method, nil)
			v := c.g.fromCommand(cmd, cmd.id, true)
			if got := rnClassify(v); !strings.HasPrefix(got, "refused: ") || len(v.send) != 0 {
				t.Fatalf("%s with a sealed same-process child: %s, sent %d", method, got, len(v.send))
			}
		})
	}
}

func TestRecoveryNavStorageKeyReply(t *testing.T) {
	var set struct {
		Vectors []struct {
			ID     string          `json:"id"`
			Method string          `json:"method"`
			Params map[string]any  `json:"params"`
			Result map[string]any  `json:"result"`
			Expect json.RawMessage `json:"expect"`
		} `json:"rows"`
	}
	if err := json.Unmarshal(sliccbrowsers.EngineVectorsJSON(), &set); err != nil {
		t.Fatal(err)
	}
	var published map[string]any
	for _, v := range set.Vectors {
		if v.ID == "storage-key.plain.reply.malformed" && v.Method == "Storage.getStorageKeyForFrame" && strings.Contains(string(v.Expect), `"refuse"`) {
			published = v.Result
		}
	}
	if published == nil {
		t.Fatal("fixture: the published malformed storage-key reply row is gone")
	}
	for _, row := range []struct {
		name    string
		result  map[string]any
		refused bool
	}{
		{"published-malformed", published, true},
		{"protected", map[string]any{"storageKey": "https://vault.sliccy.ai/"}, true},
		{"missing", map[string]any{}, true},
		{"not-a-string", map[string]any{"storageKey": 7}, true},
		{"ordinary", map[string]any{"storageKey": "https://ordinary.test/"}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			c := rnNewChrome(t)
			c.attach()
			cmd := c.command("Storage.getStorageKeyForFrame", map[string]any{"frameId": rnTarget})
			v := c.g.fromCommand(cmd, cmd.id, true)
			c.outbound(v.send)
			if got := rnClassify(v); got != "admit" {
				t.Fatalf("fixture: the frame's storage key read was not forwarded: %s", got)
			}
			before := len(c.client)
			c.feed(encode(map[string]any{"id": cmd.id, "sessionId": rnClient, "result": row.result}))
			got := c.answers(cmd, before)
			if len(got) != 1 {
				t.Fatalf("want exactly one answer, got %v", c.client[before:])
			}
			if _, refused := got[0]["error"]; refused != row.refused || refused && got[0]["result"] != nil {
				t.Fatalf("storage key reply %v: got %v, want refused=%t", row.result, got[0], row.refused)
			}
		})
	}
}

func TestRecoveryNavSealedTreeReplacement(t *testing.T) {
	for _, row := range []struct {
		name          string
		before, after []string
		projected     bool
	}{
		{"guard-first", []string{rnNav}, []string{rnClient}, true},
		{"client-first", []string{rnClient}, []string{rnNav}, true},
		{"both-before", []string{rnNav, rnClient}, nil, true},
		{"second-replacement", []string{rnNav, rnClient}, []string{rnNav, rnClient}, false},
		{"replacement-after-read", nil, []string{rnNav, rnClient}, false},
		{"client-only-after-read", nil, []string{rnClient}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			c := rnSettledErrorPage(t, rnProtected)
			opened := func(sessions []string) {
				for _, s := range sessions {
					c.feed(rnEvent(s, "Page.documentOpened", map[string]any{"frame": c.frameParams()["frame"]}))
				}
			}
			opened(row.before)
			cmd := c.admitSealedTree("Page.getFrameTree", nil)
			opened(row.after)
			got := c.sealedTreeReply(cmd, c.rawTree(cmd))
			if !row.projected {
				rnRefusedAnswer(t, got)
				return
			}
			if want := c.projectedTree(cmd); !reflect.DeepEqual(got, want) {
				t.Fatalf("one replacement reported on two sessions refused the read:\n got  %v\n want %v", got, want)
			}
		})
	}
}

func rnFreshFailure(t *testing.T) *rnChrome {
	t.Helper()
	c := rnNewChrome(t)
	c.attach()
	c.failed = rnProtected
	c.started(rnProtected, "L1")
	c.paused(rnProtected, "L1")
	c.loadingFailed("L1")
	c.commitError(rnProtected, "L1")
	return c
}

func (c *rnChrome) rootReport(session, failed, navigationType string) {
	frame := c.frameParams()["frame"].(map[string]any)
	frame["unreachableUrl"] = failed
	c.feed(rnEvent(session, "Page.frameNavigated", map[string]any{"frame": frame, "type": navigationType}))
}

func TestRecoveryNavSealedTreeGeneration(t *testing.T) {
	t.Run("snapshot-then-first-commit", func(t *testing.T) {
		c := rnFreshFailure(t)
		c.infoChanged(rnProtected, protect.Host(rnProtected))
		if c.g.sealedSessionLocked(rnClient) == nil {
			t.Fatal("fixture: the private snapshot did not seal the error page")
		}
		cmd := c.admitSealedTree("Page.getFrameTree", nil)
		c.guardCommit()
		c.clientCommit()
		got := c.sealedTreeReply(cmd, c.rawTree(cmd))
		if want := c.projectedTree(cmd); !reflect.DeepEqual(got, want) {
			t.Fatalf("the first commit report of the snapshotted document refused the read:\n got  %v\n want %v", got, want)
		}
	})
	t.Run("same-loader-restore", func(t *testing.T) {
		c := rnSettledErrorPage(t, rnProtected)
		cmd := c.admitSealedTree("Page.getFrameTree", nil)
		c.rootReport(rnNav, rnProtected, "BackForwardCacheRestore")
		c.rootReport(rnClient, rnProtected, "BackForwardCacheRestore")
		rnRefusedAnswer(t, c.sealedTreeReply(cmd, c.rawTree(cmd)))
	})
	t.Run("seal-a-b-a", func(t *testing.T) {
		c := rnSettledErrorPage(t, rnProtected)
		cmd := c.admitSealedTree("Page.getFrameTree", nil)
		c.rootReport(rnNav, rnVault, "Navigation")
		c.rootReport(rnNav, rnProtected, "Navigation")
		rnRefusedAnswer(t, c.sealedTreeReply(cmd, c.rawTree(cmd)))
	})
	t.Run("answer-contradicts-pin", func(t *testing.T) {
		c := rnSettledErrorPage(t, rnProtected)
		cmd := c.admitSealedTree("Page.getFrameTree", nil)
		raw := c.rawTree(cmd)
		raw["result"].(map[string]any)["frameTree"].(map[string]any)["frame"].(map[string]any)["unreachableUrl"] = "https://seven.sliccy.ai"
		rnRefusedAnswer(t, c.sealedTreeReply(cmd, raw))
	})
}

func TestRecoveryNavSealedTreeUnplaceable(t *testing.T) {
	for _, row := range []struct {
		name   string
		mangle func(tree map[string]any)
	}{
		{"other-root", func(tree map[string]any) { tree["frame"].(map[string]any)["id"] = "RN-OTHER" }},
		{"undecodable-children", func(tree map[string]any) { tree["childFrames"] = "not-a-list" }},
	} {
		t.Run("unpinned/"+row.name, func(t *testing.T) {
			c := rnSettledErrorPage(t, rnProtected)
			c.step("started")
			cmd := c.command("Page.getFrameTree", nil)
			v := c.g.fromCommand(cmd, cmd.id, true)
			c.outbound(v.send)
			c.commitError(rnProtected, "L2")
			raw := c.rawTree(cmd)
			row.mangle(raw["result"].(map[string]any)["frameTree"].(map[string]any))
			got := c.sealedTreeReply(cmd, raw)
			rnRefusedAnswer(t, got)
		})
		t.Run("pinned/"+row.name, func(t *testing.T) {
			c := rnSettledErrorPage(t, rnProtected)
			cmd := c.admitSealedTree("Page.getFrameTree", nil)
			raw := c.rawTree(cmd)
			row.mangle(raw["result"].(map[string]any)["frameTree"].(map[string]any))
			rnRefusedAnswer(t, c.sealedTreeReply(cmd, raw))
		})
	}
}

func TestRecoveryNavSealedTreeReverification(t *testing.T) {
	for _, row := range []struct {
		name      string
		fail      bool
		detach    bool
		projected bool
	}{
		{"confirmed", false, false, true},
		{"confirm-failed", true, false, false},
		{"detached-while-held", false, true, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			c := rnFreshFailure(t)
			c.guardCommit()
			c.clientCommit()
			cmd := c.admitSealedTree("Page.getFrameTree", nil)
			c.hold = true
			c.infoChanged(rnProtected, protect.Host(rnProtected))
			if c.g.sealedSessionLocked(rnClient) != nil {
				t.Fatal("fixture: the target hint did not start a re-verification")
			}
			before := len(c.client)
			c.feed(encode(c.rawTree(cmd)))
			if got := c.answers(cmd, before); len(got) != 0 || len(c.g.sealedTreeHolds) != 1 {
				t.Fatalf("the answer was not held during re-verification: %v holds=%d", got, len(c.g.sealedTreeHolds))
			}
			if row.detach {
				c.feed(rnEvent("", "Target.detachedFromTarget", map[string]any{"sessionId": rnClient, "targetId": rnTarget}))
			}
			c.stopped()
			c.answerHeld(row.fail)
			got := c.answers(cmd, before)
			if len(c.g.sealedTreeHolds) != 0 {
				t.Fatalf("a held answer outlived its re-verification: %d", len(c.g.sealedTreeHolds))
			}
			switch {
			case row.detach:
				if len(got) != 0 {
					t.Fatalf("a held answer reached a detached session: %v", got)
				}
			case row.projected:
				if len(got) != 1 || !reflect.DeepEqual(got[0], c.projectedTree(cmd)) {
					t.Fatalf("the re-verified answer: %v", got)
				}
			default:
				if len(got) != 1 {
					t.Fatalf("want exactly one refusal, got %v", got)
				}
				rnRefusedAnswer(t, got[0])
			}
		})
	}
}

func TestRecoveryNavSealedTreeLockAfterAdmission(t *testing.T) {
	const child = "RN-CHILD"
	c := rnSettledErrorPage(t, rnProtected)
	cmd := c.admitSealedTree("Page.getResourceTree", nil)
	if c.g.frames[rnTarget] == nil {
		c.g.frames[rnTarget] = map[string]bool{}
	}
	c.g.frames[rnTarget][child] = true
	c.g.childFrames[child] = rnVault
	c.g.failedFrameURLs[child] = true
	rnRefusedAnswer(t, c.sealedTreeReply(cmd, c.rawTree(cmd)))
}

const rnRoute = "https://ordinary.test/doc?n=route-lag"

func rnRouteChrome(t *testing.T, route bool) *rnChrome {
	t.Helper()
	c := rnNewChrome(t)
	c.attach()
	if route {
		enable := c.command("Fetch.enable", map[string]any{"patterns": []any{map[string]any{"urlPattern": rnRoute}}})
		if got := c.verdict(enable); got != "admit" {
			t.Fatalf("Fetch.enable on the ordinary page: %s", got)
		}
		c.feed(encode(map[string]any{"id": enable.id, "sessionId": rnClient, "result": map[string]any{}}))
	}
	c.failed = rnProtected
	c.started(rnProtected, "L1")
	c.paused(rnProtected, "L1")
	c.loadingFailed("L1")
	c.commitError(rnProtected, "L1")
	c.guardCommit()
	c.clientCommit()
	c.stopped()
	c.answerHeld(false)
	if _, ok := c.g.recoveryRootLocked(rnClient); !ok || c.g.targets[rnTarget].url == rnProtected {
		t.Fatalf("expected a sealed error page whose target report still lags: url=%s", c.g.targets[rnTarget].url)
	}
	c.hold = true
	return c
}

func (c *rnChrome) navigateLagged(url string, report bool, expire <-chan struct{}) pageVerdict {
	c.t.Helper()
	nav := c.command("Page.navigate", map[string]any{"url": url})
	v := c.g.fromCommand(nav, nav.id, true)
	c.outbound(v.send)
	if report {
		c.infoChanged(rnProtected, protect.Host(rnProtected))
	}
	for v.wait != nil {
		if !rnClosed(v.wait) {
			c.answerHeld(false)
		}
		if !rnClosed(v.wait) && expire != nil {
			<-expire
		}
		if !rnClosed(v.wait) {
			c.t.Fatalf("Page.navigate waits on nothing the browser will answer")
		}
		v = c.g.fromCommand(nav, nav.id, true)
		c.outbound(v.send)
	}
	return v
}

func (c *rnChrome) routePaused() (shown, continued bool) {
	c.started(rnRoute, "L2")
	c.feed(rnEvent(rnNav, "Network.requestWillBeSent", map[string]any{"requestId": "N2", "loaderId": "L2", "frameId": rnTarget, "type": "Document", "documentURL": rnRoute, "request": map[string]any{"url": rnRoute, "method": "GET", "headers": map[string]any{}}}))
	before := len(c.client)
	v := c.g.fromBrowser(rnEvent(rnClient, "Fetch.requestPaused", map[string]any{"requestId": "interception-job-9.0", "networkId": "N2", "frameId": rnTarget, "resourceType": "Document", "request": map[string]any{"url": rnRoute, "method": "GET", "headers": map[string]any{}}}))
	c.take(v)
	for _, raw := range v.send {
		if _, method, session := rnOutbound(raw); session == rnClient && strings.HasPrefix(method, "Fetch.continue") {
			continued = true
		}
	}
	for _, m := range c.client[before:] {
		if strings.Contains(m, `"Fetch.requestPaused"`) && strings.Contains(m, rnRoute) {
			shown = true
		}
	}
	c.answerHeld(false)
	return shown, continued
}

func TestRecoveryNavRouteSeesNavigationAfterLaggingReport(t *testing.T) {
	c := rnRouteChrome(t, true)
	v := c.navigateLagged(rnRoute, true, nil)
	if v.forward == nil {
		t.Fatalf("Page.navigate from the sealed page was not forwarded: %s", rnClassify(v))
	}
	shown, continued := c.routePaused()
	if !shown || continued {
		t.Fatalf("the client's route missed its navigation after the browser reported the failed URL: shown=%t continued=%t client=%v", shown, continued, c.client)
	}
	for _, m := range c.client {
		if strings.Contains(m, `"Fetch.requestPaused"`) && strings.Contains(m, "seven.sliccy.ai") {
			t.Fatalf("the shown pause names the failed URL: %s", m)
		}
	}
}

func TestRecoveryNavRouteWaitsOnlyForALaggingReport(t *testing.T) {
	t.Run("no-route", func(t *testing.T) {
		c := rnRouteChrome(t, false)
		nav := c.command("Page.navigate", map[string]any{"url": rnRoute})
		if v := c.g.fromCommand(nav, nav.id, true); v.forward == nil {
			t.Fatalf("a session without Fetch must navigate at once: %s", rnClassify(v))
		}
	})
	t.Run("reported", func(t *testing.T) {
		c := rnRouteChrome(t, true)
		c.infoChanged(rnProtected, protect.Host(rnProtected))
		c.answerHeld(false)
		nav := c.command("Page.navigate", map[string]any{"url": rnRoute})
		if v := c.g.fromCommand(nav, nav.id, true); v.forward == nil {
			t.Fatalf("a reported sealed page must navigate at once: %s", rnClassify(v))
		}
		if shown, continued := c.routePaused(); !shown || continued {
			t.Fatalf("route missed its navigation: shown=%t continued=%t", shown, continued)
		}
	})
	t.Run("protected-destination", func(t *testing.T) {
		c := rnRouteChrome(t, true)
		nav := c.command("Page.navigate", map[string]any{"url": rnVault})
		if got := rnClassify(c.g.fromCommand(nav, nav.id, true)); !strings.HasPrefix(got, "refused: ") {
			t.Fatalf("a protected destination must be refused at once, got %s", got)
		}
	})
	t.Run("never-reported", func(t *testing.T) {
		t.Setenv(HoldTimeoutEnv, "50ms")
		c := rnRouteChrome(t, true)
		nav := c.command("Page.navigate", map[string]any{"url": rnRoute})
		v := c.g.fromCommand(nav, nav.id, true)
		if v.wait == nil {
			t.Fatalf("a lagging report must hold the navigation: %s", rnClassify(v))
		}
		<-v.wait
		if v = c.g.fromCommand(nav, nav.id, true); v.forward == nil {
			t.Fatalf("the navigation must go ahead when no report arrives in time: %s", rnClassify(v))
		}
		if shown, continued := c.routePaused(); !shown || continued {
			t.Fatalf("route missed its navigation: shown=%t continued=%t", shown, continued)
		}
	})
}

func TestRecoveryNavFetchEnableBeforeLaggingReport(t *testing.T) {
	c := rnNewChrome(t)
	c.attach()
	c.failed = rnProtected
	c.started(rnProtected, "L1")
	c.paused(rnProtected, "L1")
	c.loadingFailed("L1")
	c.commitError(rnProtected, "L1")
	c.guardCommit()
	c.clientCommit()
	enable := c.command("Fetch.enable", map[string]any{"patterns": []any{map[string]any{"urlPattern": "*"}}})
	if w := c.g.commandWait(enable); w != nil {
		t.Fatalf("the park check already waits after the client's commit")
	}
	c.hold = true
	c.infoChanged(rnProtected, protect.Host(rnProtected))
	v := c.g.fromCommand(enable, enable.id, true)
	c.outbound(v.send)
	for v.wait != nil {
		c.answerHeld(false)
		if !rnClosed(v.wait) {
			t.Fatalf("Fetch.enable waits on nothing the browser will answer")
		}
		v = c.g.fromCommand(enable, enable.id, true)
		c.outbound(v.send)
	}
	if v.forward == nil {
		t.Fatalf("Fetch.enable on the sealed error page after the browser reported the failed URL: %s", rnClassify(v))
	}
	c.answerHeld(false)
	if _, ok := c.g.recoveryRootLocked(rnClient); !ok {
		t.Fatalf("the reported failed URL unsealed the error page")
	}
	if got := c.verdict(c.command("Runtime.evaluate", map[string]any{"expression": "location.href"})); got != "refused: "+refusedErrorPage {
		t.Fatalf("content on the sealed error page: %s, want the error-page refusal", got)
	}
}
