package integration

import (
	"encoding/json"
	"fmt"
	"testing"
)

const historyRefusedByChrome = "!Not attached to an active page"

func unreadableHistoryScript(frameURL, frameOrigin string) fakeScript {
	base := guardWaitScriptAt("{}", guardTimingURL)
	return func(method string, params json.RawMessage) (string, []string) {
		switch method {
		case "Page.getNavigationHistory":
			return historyRefusedByChrome, nil
		case "Page.getFrameTree":
			return fmt.Sprintf(`{"frameTree":{"frame":{"id":"T1","loaderId":"L1","url":%q,"securityOrigin":%q,"mimeType":"text/html"}}}`, frameURL, frameOrigin), nil
		}
		return base(method, params)
	}
}

func TestCDPLetsGoOfAnOrdinaryPageWhoseHistoryChromeWontRead(t *testing.T) {
	env, fake := setupFakeProtectEnv(t, guardBounds("10s", "10s"), func(string, string) fakeScript {
		return unreadableHistoryScript(guardTimingURL, "https://ordinary.test")
	})
	var r guardWaitResult
	env.evalJSON(t, "linkTest.protect.guardWait('chrome-2')", &r)
	if !r.Enable.OK || r.Enable.MS > 5000 {
		t.Errorf("Page.enable on an ordinary page whose navigation history Chrome refuses to read, as it does for a prerendered page: %+v, want it answered within 5 s", r.Enable)
	}
	if !r.Other.OK {
		t.Errorf("a browser command on the same stream: %+v, want it answered", r.Other)
	}
	history, enabled := guardHistoryReads(fake)
	if enabled < 0 || history < 3 {
		t.Errorf("the guard asked Chrome for the page's history %d times before the client's Page.enable reached Chrome (sent=%v); want it to retry at least 3 times and then let go", history, enabled >= 0)
	}
}

func TestCDPKeepsRefusingAPageOnAProtectedOriginWhoseHistoryChromeWontRead(t *testing.T) {
	env, fake := setupFakeProtectEnv(t, guardBounds("10s", "10s"), func(protected, _ string) fakeScript { return unreadableHistoryScript(protected+"/", protected) })
	var r guardWaitResult
	env.evalJSON(t, "linkTest.protect.guardWait('chrome-2')", &r)
	if r.Enable.OK {
		t.Errorf("Page.enable on a page whose frame is on a protected origin and whose history Chrome refuses to read: %+v, want it refused", r.Enable)
	}
	if _, enabled := guardHistoryReads(fake); enabled >= 0 {
		t.Errorf("the client's Page.enable on a page on a protected origin reached Chrome")
	}
}

func guardHistoryReads(fake *fakeCDPBrowser) (history, enabled int) {
	enabled = -1
	for i, raw := range fake.received() {
		var m struct {
			Method    string `json:"method"`
			SessionID string `json:"sessionId"`
		}
		if json.Unmarshal([]byte(raw), &m) != nil {
			continue
		}
		if m.SessionID == "S1" && m.Method == "Page.getNavigationHistory" && enabled < 0 {
			history++
		}
		if m.SessionID == "S2" && m.Method == "Page.enable" && enabled < 0 {
			enabled = i
		}
	}
	return history, enabled
}
