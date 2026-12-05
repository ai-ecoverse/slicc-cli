package integration

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const guardTimingURL = "https://ordinary.test/"

func blankFrameTree(target string) string {
	return fmt.Sprintf(`{"frameTree":{"frame":{"id":%q,"loaderId":"L0","url":"about:blank","securityOrigin":"://","mimeType":"text/html"}}}`, target)
}

func guardWaitScript(networkEnable string) fakeScript {
	return guardWaitScriptAt(networkEnable, "about:blank")
}

func guardWaitScriptAt(networkEnable, url string) fakeScript {
	var sessions atomic.Int32
	var navTarget atomic.Value
	return func(method string, params json.RawMessage) (string, []string) {
		switch method {
		case "Target.createTarget":
			result := `{"targetId":"T1"}`
			events := []string{fmt.Sprintf(`{"method":"Target.targetCreated","sessionId":"RELAY","params":{"targetInfo":{"targetId":"T1","type":"page","url":%q,"title":"","attached":false}}}`, url)}
			if url != "about:blank" {
				ahead, _ := json.Marshal(events)
				return "#ahead:" + string(ahead) + "|" + result, nil
			}
			return result, events
		case "Target.attachToTarget":
			var p struct {
				TargetID string `json:"targetId"`
			}
			_ = json.Unmarshal(params, &p)
			if p.TargetID == "" {
				p.TargetID = "T1"
			}
			n := sessions.Add(1)
			parent := ""
			if n == 1 {
				navTarget.Store(p.TargetID)
				parent = `"sessionId":"RELAY",`
			}
			id := "S" + strconv.Itoa(int(n))
			return `{"sessionId":"` + id + `"}`, []string{fmt.Sprintf(`{"method":"Target.attachedToTarget",%s"params":{"sessionId":%q,"targetInfo":{"targetId":%q,"type":"page","url":%q,"title":"","attached":true},"waitingForDebugger":false}}`, parent, id, p.TargetID, url)}
		case "Page.getNavigationHistory":
			if url != "about:blank" {
				return fmt.Sprintf(`{"currentIndex":0,"entries":[{"id":1,"url":%q}]}`, url), nil
			}
		case "Target.getTargetInfo":
			if url != "about:blank" {
				return fmt.Sprintf(`{"targetInfo":{"targetId":"T1","type":"page","url":%q}}`, url), nil
			}
		case "Page.getFrameTree":
			target, _ := navTarget.Load().(string)
			if target == "" {
				target = "T1"
			}
			return blankFrameTree(target), nil
		case "Network.enable":
			return networkEnable, nil
		case "Browser.getVersion":
			return `{"product":"Chrome/154.0.8037.98","protocolVersion":"1.3"}`, nil
		case "Target.getBrowserContexts":
			return `{"browserContextIds":[]}`, nil
		}
		return "{}", nil
	}
}

func withoutFrameTree(script fakeScript) fakeScript {
	return func(method string, params json.RawMessage) (string, []string) {
		if method == "Page.getFrameTree" {
			return "{}", nil
		}
		return script(method, params)
	}
}

func TestCDPBlankPageControlAndProtectedEvidence(t *testing.T) {
	browser := launchBrowser(t)
	for _, tc := range []struct {
		name, method string
		params       map[string]any
	}{
		{"guard-timing", "Page.enable", nil},
		{"credentials", "Network.getCookies", nil},
		{"document-state", "Runtime.evaluate", map[string]any{"expression": "document.title"}},
		{"document-lifecycle", "Page.enable", nil},
		{"document-opener", "Runtime.evaluate", map[string]any{"expression": "document.title"}},
		{"document-confirmation", "DOM.getDocument", nil},
		{"document-inheritance", "Runtime.evaluate", map[string]any{"expression": "document.title"}},
		{"error-state", "Page.reload", nil},
		{"history-cache", "Page.navigateToHistoryEntry", map[string]any{"entryId": 8}},
		{"held-child", "Target.setAutoAttach", map[string]any{"autoAttach": true, "waitForDebuggerOnStart": false, "flatten": true}},
		{"capture-lifetime", "Page.captureScreenshot", nil},
		{"quarantined-tree", "Page.getResourceTree", nil},
		{"extension-frame", "Page.getLayoutMetrics", nil},
		{"view-source", "Page.getFrameTree", nil},
		{"call-bookkeeping", "Page.navigateToHistoryEntry", map[string]any{"entryId": 8}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			protected := tc.name != "guard-timing"
			env, fake := setupFakeProtectEnvOn(t, browser, nil, func(seven, _ string) fakeScript {
				base := guardWaitScript("{}")
				switch tc.name {
				case "credentials":
					base = withPage(scriptedAnswers(nil, nil))
				case "capture-lifetime":
					base = outlivedScript(seven)
				}
				return withoutFrameTree(func(method string, params json.RawMessage) (string, []string) {
					if method == "Browser.getHistogram" && protected && strings.Contains(string(params), "observe-current-origin") {
						event := fmt.Sprintf(`{"method":"Page.documentOpened","sessionId":"UNCONFIRMED","params":{"frame":{"id":"T1","loaderId":"L1","url":"about:blank","securityOrigin":%q}}}`, seven)
						ahead, _ := json.Marshal([]string{event})
						return "#ahead:" + string(ahead) + "|{}", nil
					}
					if method == "Browser.getBrowserCommandLine" {
						return "{}", []string{`{"method":"Target.attachedToTarget","params":{"sessionId":"UNCONFIRMED","targetInfo":{"targetId":"T1","type":"page","url":"about:blank"},"waitingForDebugger":false}}`}
					}
					return base(method, params)
				})
			})
			var result struct {
				Command cdpOutcome
				Attach  struct {
					cdpOutcome
					Result struct {
						SessionID string `json:"sessionId"`
					} `json:"result"`
				}
			}
			params := tc.params
			if params == nil {
				params = map[string]any{}
			}
			env.evalJSON(t, "linkTest.protect.unconfirmedPage("+jsArgs("chrome-2", tc.method, params, "about:blank", protected)+")", &result)
			for _, answer := range []cdpOutcome{result.Command, result.Attach.cdpOutcome} {
				if protected && (!answer.refused() || answer.Error.Message != refusedText) {
					t.Fatalf("%s: expected refusal for the reported protected origin, got %+v", tc.method, answer)
				}
				if !protected && !answer.OK {
					t.Fatalf("unclassified Page.enable and explicit attach must succeed: %+v", answer)
				}
			}
			if !protected && result.Attach.Result.SessionID == "" {
				t.Fatal("ordinary attach returned no session")
			}
			reads, attaches, controls, observations := 0, 0, 0, 0
			for _, raw := range fake.received() {
				var m struct {
					Method  string `json:"method"`
					Session string `json:"sessionId"`
				}
				_ = json.Unmarshal([]byte(raw), &m)
				if m.Method == "Browser.getHistogram" && strings.Contains(raw, "observe-current-origin") {
					observations++
				}
				if m.Session == "UNCONFIRMED" {
					if protected || m.Method != "Page.enable" {
						t.Fatalf("unexpected command on session: %s", m.Method)
					}
					controls++
				}
				if m.Method == "Page.getFrameTree" && m.Session == "S1" {
					reads++
				}
				if m.Method == "Target.attachToTarget" && m.Session == "" {
					attaches++
				}
			}
			if protected && (attaches != 0 || observations != 1) || !protected && (reads == 0 || attaches != 1 || controls != 1 || observations != 0) {
				t.Fatalf("protected=%t: %d setup reads, %d explicit attaches, %d controls, %d observations", protected, reads, attaches, controls, observations)
			}
		})
	}
}

type guardWaitResult struct {
	Enable struct {
		cdpOutcome
		MS int `json:"ms"`
	} `json:"enable"`
	Other struct {
		cdpOutcome
		MS int `json:"ms"`
	} `json:"other"`
}

const guardSessionEvent = `{"method":"Network.dataReceived","sessionId":"S1","params":{"requestId":"r1","timestamp":1,"dataLength":1,"encodedDataLength":1}}`

func TestCDPHoldsATargetsCommandsPastAMinuteWhileItsGuardIsLive(t *testing.T) {
	env, fake := setupFakeProtect(t, func(string, string) fakeScript { return guardWaitScriptAt("{}", guardTimingURL) })
	fake.delay("Network.enable", 90*time.Second)
	fake.every(guardSessionEvent)
	var r guardWaitResult
	env.evalJSONWithin(t, "linkTest.protect.guardWait('chrome-2')", &r, 150*time.Second)
	if !r.Enable.OK || r.Enable.MS < 89000 {
		t.Errorf("Page.enable on the target: %+v, want it to succeed once the guard is up, after about 90 s", r.Enable)
	}
	if !r.Other.OK || r.Other.MS > 10000 {
		t.Errorf("a browser command on the same stream: %+v, want it answered without waiting for the target's guard", r.Other)
	}
}

type guardHoldResult struct {
	Enable struct {
		cdpOutcome
		MS int `json:"ms"`
	} `json:"enable"`
}

func guardBounds(idle, limit string) []string {
	return []string{"SLICC_CDP_GUARD_IDLE=" + idle, "SLICC_CDP_GUARD_LIMIT=" + limit}
}

func TestCDPRefusesASilentGuardAtTheIdleBoundWhileChromeAnswersOtherCommands(t *testing.T) {
	env, fake := setupFakeProtectEnv(t, guardBounds("2s", "60s"), func(string, string) fakeScript { return guardWaitScriptAt("{}", guardTimingURL) })
	fake.delay("Network.enable", 10*time.Minute)
	var r guardWaitResult
	env.evalJSON(t, "linkTest.protect.guardWait('chrome-2')", &r)
	if !r.Enable.refused() || !strings.Contains(r.Enable.Error.Message, "its guard made no progress in 2s") || r.Enable.MS > 15000 {
		t.Errorf("Page.enable on a target whose guard is silent while the browser answers: %+v, want slicc's refusal at the 2 s idle bound", r.Enable)
	}
	if !r.Other.OK || r.Other.MS > 10000 {
		t.Errorf("a browser command on the same stream: %+v, want it answered", r.Other)
	}
}

func TestCDPRefusesAHeldTargetAtTheIdleBoundWhenChromeIsSilent(t *testing.T) {
	env, fake := setupFakeProtectEnv(t, guardBounds("2s", "60s"), func(string, string) fakeScript { return guardWaitScriptAt("{}", guardTimingURL) })
	fake.delay("Network.enable", 10*time.Minute)
	fake.delay("Browser.getVersion", 10*time.Minute)
	var r guardHoldResult
	env.evalJSON(t, "linkTest.protect.guardHold('chrome-2')", &r)
	if !r.Enable.refused() || !strings.Contains(r.Enable.Error.Message, "slicc can't keep seven's origin out of this target: its guard made no progress in 2s") || r.Enable.MS > 15000 {
		t.Errorf("Page.enable on the target: %+v, want slicc's refusal at the 2 s idle bound", r.Enable)
	}
}

func TestCDPGuardBoundsFromTheEnvironmentNeverWidenTheGuard(t *testing.T) {
	env, fake := setupFakeProtectEnv(t, guardBounds("1h", "1h"), func(string, string) fakeScript { return guardWaitScriptAt("{}", guardTimingURL) })
	fake.delay("Network.enable", 10*time.Minute)
	fake.delay("Browser.getVersion", 10*time.Minute)
	var r guardHoldResult
	env.evalJSON(t, "linkTest.protect.guardHold('chrome-2')", &r)
	if !r.Enable.refused() || !strings.HasSuffix(r.Enable.Error.Message, ": its guard made no progress in 30s") || r.Enable.MS < 29000 || r.Enable.MS > 60000 {
		t.Errorf("Page.enable on the target with %s=1h: %+v, want slicc's refusal at the default 30 s idle bound", "SLICC_CDP_GUARD_IDLE", r.Enable)
	}
}

func unannounced(script fakeScript, sessionID string) fakeScript {
	return func(method string, params json.RawMessage) (string, []string) {
		result, after := script(method, params)
		if method == "Target.attachToTarget" && strings.Contains(result, `"sessionId":"`+sessionID+`"`) {
			return result, nil
		}
		return result, after
	}
}

func TestCDPHoldsATargetsCommandsBeforeChromeAnnouncesTheirSession(t *testing.T) {
	env, fake := setupFakeProtectEnv(t, guardBounds("2s", "60s"), func(string, string) fakeScript { return unannounced(guardWaitScriptAt("{}", guardTimingURL), "S2") })
	fake.delay("Network.enable", 10*time.Minute)
	fake.delay("Browser.getVersion", 10*time.Minute)
	var r guardHoldResult
	env.evalJSON(t, "linkTest.protect.guardHold('chrome-2')", &r)
	if !r.Enable.refused() || !strings.Contains(r.Enable.Error.Message, "slicc can't keep seven's origin out of this target: its guard made no progress in 2s") || r.Enable.MS > 15000 {
		t.Errorf("Page.enable on a session Chrome answered but never announced: %+v, want it held for the target's guard and refused at the 2 s idle bound", r.Enable)
	}
}

type lateSessionResult struct {
	Enable struct {
		cdpOutcome
		MS int `json:"ms"`
	} `json:"enable"`
	Attach *cdpOutcome `json:"attach"`
}

func pageCommandsOn(fake *fakeCDPBrowser, sessionID string) []int {
	var at []int
	for i, raw := range fake.received() {
		var m struct {
			SessionID string `json:"sessionId"`
		}
		if json.Unmarshal([]byte(raw), &m) == nil && m.SessionID == sessionID {
			at = append(at, i)
		}
	}
	return at
}

func TestCDPRefusesCommandsOnASessionThatNeverRegisters(t *testing.T) {
	env, fake := setupFakeProtectEnv(t, guardBounds("2s", "60s"), func(string, string) fakeScript { return guardWaitScript("{}") })
	fake.every(`{"method":"Target.targetInfoChanged","sessionId":"RELAY","params":{"targetInfo":{"targetId":"T1","type":"page","url":"about:blank","title":"","attached":false}}}`)
	var r lateSessionResult
	env.evalJSON(t, "linkTest.protect.lateSession('chrome-2', 'NOSUCH', null)", &r)
	if r.Enable.OK || r.Enable.Error.Code != -32001 || r.Enable.Error.Message != "Session with given id not found." || r.Enable.MS < 2000 || r.Enable.MS > 3500 {
		t.Errorf("Page.enable on a session nobody attached: %+v, want Chrome missing-session (-32001, trailing period) after the test's 2s idle bound (tolerate [2s, 3.5s] for the watch ticker)", r.Enable)
	}
	if at := pageCommandsOn(fake, "NOSUCH"); len(at) > 0 {
		t.Errorf("the browser got %d commands on the unknown session", len(at))
	}
}

func missingSessionWithin(r lateSessionResult, from, to int) bool {
	return !r.Enable.OK && r.Enable.Error.Code == -32001 && r.Enable.Error.Message == "Session with given id not found." && r.Enable.MS >= from && r.Enable.MS <= to
}

func TestCDPRefusesASessionThatNeverRegistersAtThreeSecondsWithDefaultBounds(t *testing.T) {
	env, fake := setupFakeProtect(t, func(string, string) fakeScript { return guardWaitScript("{}") })
	fake.every(`{"method":"Target.targetInfoChanged","sessionId":"RELAY","params":{"targetInfo":{"targetId":"T1","type":"page","url":"about:blank","title":"","attached":false}}}`)
	var r lateSessionResult
	env.evalJSON(t, "linkTest.protect.lateSession('chrome-2', 'NOSUCH', null)", &r)
	if !missingSessionWithin(r, 3000, 3500) {
		t.Errorf("Page.enable on a session nobody attached, default bounds: %+v, want Chrome missing-session (-32001, trailing period) in [3s, 3.5s]", r.Enable)
	}
	if at := pageCommandsOn(fake, "NOSUCH"); len(at) > 0 {
		t.Errorf("the browser got %d commands on the unknown session", len(at))
	}
}

func TestCDPForwardsAHeldSessionThatRegistersBeforeItsDeadline(t *testing.T) {
	env, fake := setupFakeProtect(t, func(_, allowed string) fakeScript { return lateAttachScript(allowed) })
	fake.delay("Target.attachToTarget", 1500*time.Millisecond)
	var r lateSessionResult
	env.evalJSON(t, "linkTest.protect.lateSession('chrome-2', 'LATE', 'T9')", &r)
	at := pageCommandsOn(fake, "LATE")
	attach := -1
	for i, raw := range fake.received() {
		if strings.Contains(raw, `"Target.attachToTarget"`) && strings.Contains(raw, `"T9"`) {
			attach = i
			break
		}
	}
	if !r.Enable.OK || len(at) != 1 || attach < 0 || at[0] < attach {
		t.Errorf("Page.enable on a session that registers at 1.5s: %+v, sent at %v, the attach at %d; want it held, forwarded once the session registered, and answered", r.Enable, at, attach)
	}
}

func nudgeScript(sessionID string) fakeScript {
	base := guardWaitScript("{}")
	return func(method string, params json.RawMessage) (string, []string) {
		if method == "Target.attachToTarget" && strings.Contains(string(params), `"NUDGE"`) {
			return "!No target with given id found", []string{`{"method":"Network.dataReceived","sessionId":"` + sessionID + `","params":{"requestId":"r1","timestamp":1,"dataLength":1,"encodedDataLength":1}}`}
		}
		return base(method, params)
	}
}

func TestCDPRestartsAnUnknownSessionsDeadlineOnItsEvents(t *testing.T) {
	env, fake := setupFakeProtect(t, func(string, string) fakeScript { return nudgeScript("NOSUCH") })
	fake.delay("Target.attachToTarget", 2*time.Second)
	var r lateSessionResult
	env.evalJSON(t, "linkTest.protect.lateSession('chrome-2', 'NOSUCH', 'NUDGE')", &r)
	if !missingSessionWithin(r, 4500, 5500) {
		t.Errorf("Page.enable on an unknown session with an event on it at 2s: %+v, want Chrome missing-session (-32001, trailing period) about 3s after that event, in [4.5s, 5.5s]", r.Enable)
	}
	if at := pageCommandsOn(fake, "NOSUCH"); len(at) > 0 {
		t.Errorf("the browser got %d commands on the unknown session", len(at))
	}
}

func lateAttachScript(url string) fakeScript {
	var attaches atomic.Int32
	return func(method string, _ json.RawMessage) (string, []string) {
		switch method {
		case "Target.attachToTarget":
			if attaches.Add(1) == 1 {
				return `{"sessionId":"LATE"}`, []string{`{"method":"Target.attachedToTarget","params":{"sessionId":"LATE","targetInfo":{"targetId":"T9","type":"page","url":"` + url + `/doc","title":"","attached":true},"waitingForDebugger":false}}`}
			}
			return `{"sessionId":"NAV9"}`, nil
		case "Page.getFrameTree":
			return fmt.Sprintf(`{"frameTree":{"frame":{"id":"T9","loaderId":"L0","url":%q,"securityOrigin":%q,"mimeType":"text/html"}}}`, url+"/doc", url), nil
		case "Browser.getVersion":
			return `{"product":"Chrome/154.0.8037.98","protocolVersion":"1.3"}`, nil
		}
		return "{}", nil
	}
}

func TestCDPDecidesAHeldSessionsCommandsOnceItRegisters(t *testing.T) {
	for _, tc := range []struct {
		name      string
		protected bool
	}{
		{"on seven's origin", true},
		{"elsewhere", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, fake := setupFakeProtect(t, func(seven, allowed string) fakeScript {
				if tc.protected {
					return lateAttachScript(seven)
				}
				return lateAttachScript(allowed)
			})
			var r lateSessionResult
			env.evalJSON(t, "linkTest.protect.lateSession('chrome-2', 'LATE', 'T9')", &r)
			at := pageCommandsOn(fake, "LATE")
			if tc.protected {
				if !r.Enable.refused() || !strings.Contains(r.Enable.Error.Message, "target is on seven's origin") || len(at) > 0 {
					t.Errorf("Page.enable on a session that registers on seven's origin: %+v, %d commands reached the browser; want it refused", r.Enable, len(at))
				}
				return
			}
			attach := -1
			for i, raw := range fake.received() {
				if strings.Contains(raw, `"Target.attachToTarget"`) && strings.Contains(raw, `"T9"`) {
					attach = i
					break
				}
			}
			if !r.Enable.OK || len(at) != 1 || attach < 0 || at[0] < attach {
				t.Errorf("Page.enable on a session that registers elsewhere: %+v, sent at %v, the attach at %d; want it held until the session registered and then answered", r.Enable, at, attach)
			}
		})
	}
}

func TestCDPRefusesAHeldTargetAtTheOuterBoundWhileItsGuardIsLive(t *testing.T) {
	env, fake := setupFakeProtectEnv(t, guardBounds("2s", "8s"), func(string, string) fakeScript { return guardWaitScriptAt("{}", guardTimingURL) })
	fake.delay("Network.enable", 10*time.Minute)
	fake.every(guardSessionEvent)
	var r guardHoldResult
	env.evalJSON(t, "linkTest.protect.guardHold('chrome-2')", &r)
	if !r.Enable.refused() || !strings.Contains(r.Enable.Error.Message, "slicc can't keep seven's origin out of this target: its guard wasn't ready in 8s") || r.Enable.MS < 6000 || r.Enable.MS > 30000 {
		t.Errorf("Page.enable on the target: %+v, want it held past the 2 s idle bound and refused at the 8 s outer bound", r.Enable)
	}
}

func TestCDPCountsOnlyItsGuardSessionAsAGuardsProgress(t *testing.T) {
	targetEvent := func(id string) string {
		return `{"method":"Target.targetInfoChanged","sessionId":"RELAY","params":{"targetInfo":{"targetId":"` + id + `","type":"page","url":"` + guardTimingURL + `","title":"","attached":true}}}`
	}
	for _, tc := range []struct {
		name, event, want string
	}{
		{"an event on the guard's session", guardSessionEvent, "its guard wasn't ready in 8s"},
		{"a Target event for the target", targetEvent("T1"), "its guard made no progress in 2s"},
		{"a Target event for another target", targetEvent("T9"), "its guard made no progress in 2s"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, fake := setupFakeProtectEnv(t, guardBounds("2s", "8s"), func(string, string) fakeScript { return guardWaitScriptAt("{}", guardTimingURL) })
			fake.delay("Network.enable", 10*time.Minute)
			fake.delay("Browser.getVersion", 10*time.Minute)
			fake.every(tc.event)
			var r guardHoldResult
			env.evalJSON(t, "linkTest.protect.guardHold('chrome-2')", &r)
			if !r.Enable.refused() || !strings.HasSuffix(r.Enable.Error.Message, ": "+tc.want) || r.Enable.MS > 30000 {
				t.Errorf("Page.enable on the target: %+v, want a refusal with %q", r.Enable, tc.want)
			}
		})
	}
}

func TestCDPResetsAStreamWhoseHeldCommandsPassTheCaps(t *testing.T) {
	for _, tc := range []struct {
		name        string
		count, size int
	}{
		{"4097 commands", 4097, 0},
		{"over 64 MiB", 17, 4 << 20},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, fake := setupFakeProtect(t, func(string, string) fakeScript { return guardWaitScriptAt("{}", guardTimingURL) })
			fake.delay("Network.enable", 10*time.Minute)
			var r struct {
				Stream struct {
					Reset  string `json:"reset"`
					Detail string `json:"detail"`
				} `json:"stream"`
				Failed string `json:"failed"`
			}
			env.evalJSON(t, "linkTest.protect.guardFlood("+jsArgs("chrome-2", tc.count, tc.size)+")", &r)
			if r.Stream.Reset != "ENOBUFS" {
				t.Errorf("the stream: %+v, want RESET ENOBUFS", r)
			}
		})
	}
}

func TestCDPRefusesATargetsCommandsAtOnceWhenItsGuardFails(t *testing.T) {
	env, _ := setupFakeProtect(t, func(string, string) fakeScript { return guardWaitScript("!Network.enable failed") })
	var r guardWaitResult
	env.evalJSON(t, "linkTest.protect.guardWait('chrome-2', 'about:blank')", &r)
	if r.Enable.OK || !strings.Contains(r.Enable.Error.Message, "slicc can't keep seven's origin out of this target") || r.Enable.MS > 5000 {
		t.Errorf("Page.enable on the target: %+v, want slicc's refusal at once", r.Enable)
	}
}

func pausedServiceWorkerScript(allowed string) fakeScript {
	return func(method string, _ json.RawMessage) (string, []string) {
		switch method {
		case "Target.setAutoAttach":
			return "{}", []string{`{"method":"Target.attachedToTarget","params":{"sessionId":"PSW","targetInfo":{"targetId":"SW1","type":"service_worker","url":"` + allowed + `/sw.js","title":"","attached":true},"waitingForDebugger":true}}`}
		case "Target.attachToTarget":
			return `{"sessionId":"G1"}`, nil
		case "Browser.getVersion":
			return `{"product":"Chrome/154.0.8037.98","protocolVersion":"1.3"}`, nil
		}
		return "{}", nil
	}
}

func TestCDPLetsAPausedServiceWorkerStartBeforeItsGuard(t *testing.T) {
	for _, tc := range []struct {
		name   string
		attach time.Duration
	}{
		{"the guard attaches first", 0},
		{"the worker runs before the guard attaches", time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, fake := setupFakeProtectEnv(t, guardBounds("2s", "8s"), func(_, allowed string) fakeScript { return pausedServiceWorkerScript(allowed) })
			fake.gate("Network.enable", "Runtime.runIfWaitingForDebugger")
			if tc.attach > 0 {
				fake.delay("Target.attachToTarget", tc.attach)
			}
			var r struct {
				Out []struct {
					cdpOutcome
					Method string `json:"method"`
					MS     int    `json:"ms"`
				} `json:"out"`
			}
			env.evalJSON(t, "linkTest.protect.calls("+jsArgs("chrome-2", [][]any{
				{"Target.setAutoAttach", map[string]any{"autoAttach": true, "waitForDebuggerOnStart": true, "flatten": true}},
				{"Runtime.runIfWaitingForDebugger", map[string]any{}, "PSW"},
				{"Debugger.enable", map[string]any{}, "PSW"},
			})+")", &r)
			if len(r.Out) != 3 || !r.Out[1].OK || r.Out[1].MS > 1500 || !r.Out[2].refused() {
				t.Errorf("a service worker paused until its debugger runs it, whose guard Chrome answers only after that: %+v, want runIfWaitingForDebugger answered at once and worker Debugger refused", r.Out)
			}
			for _, raw := range fake.received() {
				var m struct {
					Method string `json:"method"`
				}
				_ = json.Unmarshal([]byte(raw), &m)
				if m.Method == "Debugger.enable" {
					t.Error("worker Debugger.enable reached Chrome")
				}
			}
		})
	}
}

func slowPageScript() fakeScript {
	script := guardWaitScriptAt("{}", guardTimingURL)
	pad := strings.Repeat("x", 64<<10)
	var flood []string
	for range 8 {
		flood = append(flood, `{"method":"Tracing.dataCollected","params":{"value":[{"pad":"`+pad+`"}]}}`)
	}
	return func(method string, params json.RawMessage) (string, []string) {
		if method == "SystemInfo.getInfo" {
			return "{}", flood
		}
		return script(method, params)
	}
}

func TestCDPLeavesTheTimeAPageTakesToReadOutOfAGuardsIdleBound(t *testing.T) {
	for _, tc := range []struct {
		name   string
		enable time.Duration
		ok     bool
	}{
		{"Chrome answers the guard while the page reads nothing", time.Second, true},
		{"Chrome never answers the guard", 10 * time.Minute, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env, fake := setupFakeProtectEnv(t, guardBounds("2s", "60s"), func(string, string) fakeScript { return slowPageScript() })
			fake.delay("Network.enable", tc.enable)
			var r struct {
				Enable struct {
					cdpOutcome
					MS int `json:"ms"`
				} `json:"enable"`
				Flood bool `json:"flood"`
			}
			env.evalJSON(t, "linkTest.protect.guardBehindSlowPage('chrome-2', 6000)", &r)
			if !r.Flood {
				t.Fatalf("the page never got the flood that fills its window: %+v", r)
			}
			if tc.ok && (!r.Enable.OK || r.Enable.MS < 5500) {
				t.Errorf("Page.enable on a target whose guard Chrome answered while slicc waited 6 s on the page: %+v, want it answered once the page reads again", r.Enable)
			}
			if !tc.ok && (!r.Enable.refused() || !strings.HasSuffix(r.Enable.Error.Message, ": its guard made no progress in 2s") || r.Enable.MS < 7000 || r.Enable.MS > 20000) {
				t.Errorf("Page.enable on a target whose guard Chrome never answers, while slicc waited 6 s on the page: %+v, want slicc's refusal at the 2 s idle bound after the page reads again", r.Enable)
			}
		})
	}
}
