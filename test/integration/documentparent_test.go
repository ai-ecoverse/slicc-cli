package integration

import (
	"encoding/json"
	"fmt"
	"testing"
)

func TestCDPInheritedParentSequencing(t *testing.T) {
	env, fake := setupFakeProtect(t, func(_, ordinary string) fakeScript {
		base := guardWaitScript("{}")
		parentReleased := false
		childAttaches := 0
		return func(method string, params json.RawMessage) (string, []string) {
			switch method {
			case "Browser.getBrowserCommandLine":
				return "{}", []string{fmt.Sprintf(`{"method":"Target.attachedToTarget","params":{"sessionId":"CHILD","targetInfo":{"targetId":"T2","type":"iframe","url":%q,"parentFrameId":"T1"},"waitingForDebugger":false}}`, ordinary+"/fixture")}
			case "Target.attachToTarget":
				var p struct {
					Target string `json:"targetId"`
				}
				_ = json.Unmarshal(params, &p)
				if p.Target == "T2" {
					childAttaches++
					return fmt.Sprintf(`{"sessionId":"GUARD_CHILD_%d"}`, childAttaches), nil
				}
			case "Browser.getWindowBounds":
				return "{}", []string{`{"method":"Page.frameNavigated","sessionId":"CHILD","params":{"type":"Navigation","frame":{"id":"T2","parentId":"T1","loaderId":"loader-T2","url":"about:blank","securityOrigin":"://"}}}`}
			case "Browser.getWindowForTarget":
				parentReleased = true
			case "Page.getFrameTree":
				if parentReleased {
					return base(method, params)
				}
				return `{"frameTree":{"frame":{"id":"T2","parentId":"T1","url":"about:blank","securityOrigin":"://"}}}`, nil
			case "Runtime.evaluate":
				return `{"result":{"type":"string","value":"fixture"}}`, nil
			}
			return base(method, params)
		}
	})
	fake.observePrivateIframe(func(id, sid string) (string, string) {
		if id == "T2" && sid != "GUARD_CHILD_1" {
			return "about:blank", env.allowed
		}
		return "", ""
	})
	fake.gate("Page.getNavigationHistory", "Browser.getWindowForTarget")
	var result cdpOutcome
	env.evalJSON(t, "linkTest.protect.inheritedParentSequence('chrome-2')", &result)
	if !result.OK {
		t.Fatalf("ordinary CHILD refused: %+v", result)
	}
	for _, raw := range fake.received() {
		var m struct {
			Method  string
			Session string `json:"sessionId"`
		}
		if json.Unmarshal([]byte(raw), &m) == nil && m.Method == "Runtime.evaluate" && m.Session == "CHILD" {
			return
		}
	}
	t.Fatal("ordinary CHILD command was not forwarded")
}
