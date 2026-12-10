package integration

import (
	"encoding/json"
	"fmt"
	"strconv"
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

type unreadOutcome struct {
	Attach  cdpOutcome `json:"attach"`
	Session string     `json:"session"`
	Enable  *struct {
		cdpOutcome
		MS int `json:"ms"`
	} `json:"enable"`
	Other *cdpOutcome `json:"other"`
}

type unreadWire struct {
	private       map[string]bool
	history       int
	historyBefore int
	clientEnables int
	clientEnabled bool
}

func readUnreadWire(fake *fakeCDPBrowser, client string) unreadWire {
	w := unreadWire{private: map[string]bool{}}
	attaches := 0
	for _, raw := range fake.received() {
		var m struct {
			Method    string `json:"method"`
			SessionID string `json:"sessionId"`
		}
		if json.Unmarshal([]byte(raw), &m) != nil {
			continue
		}
		switch {
		case m.Method == "Target.attachToTarget":
			attaches++
			if m.SessionID == "RELAY" {
				w.private["S"+strconv.Itoa(attaches)] = true
			}
		case m.Method == "Page.getNavigationHistory" && w.private[m.SessionID]:
			w.history++
			if !w.clientEnabled {
				w.historyBefore++
			}
		case m.Method == "Page.enable" && m.SessionID != "" && !w.private[m.SessionID]:
			w.clientEnables++
			w.clientEnabled = w.clientEnabled || m.SessionID == client
		}
	}
	return w
}

func TestCDPLetsGoOfAnOrdinaryPageWhoseHistoryChromeWontRead(t *testing.T) {
	env, fake := setupFakeProtectEnv(t, guardBounds("10s", "10s"), func(string, string) fakeScript {
		return unreadableHistoryScript(guardTimingURL, "https://ordinary.test")
	})
	var r unreadOutcome
	env.evalJSON(t, "linkTest.protect.guardWaitOutcome('chrome-2')", &r)
	if !r.Attach.OK || r.Session == "" || r.Enable == nil {
		t.Fatalf("attaching to an ordinary page: %+v, want the attach to succeed", r)
	}
	if !r.Enable.OK || r.Enable.MS > 5000 {
		t.Errorf("Page.enable on an ordinary page whose navigation history Chrome refuses to read, as it does for a prerendered page: %+v, want it answered within 5 s", *r.Enable)
	}
	if r.Other == nil || !r.Other.OK {
		t.Errorf("a browser command on the same stream: %+v, want it answered", r.Other)
	}
	w := readUnreadWire(fake, r.Session)
	if len(w.private) == 0 || !w.clientEnabled || w.historyBefore < 3 {
		t.Errorf("the guard (sessions %v) asked Chrome for the page's history %d times before the client's Page.enable reached Chrome (sent=%v); want it to retry at least 3 times and then let go", w.private, w.historyBefore, w.clientEnabled)
	}
}

func TestCDPKeepsRefusingAPageOnAProtectedOriginWhoseHistoryChromeWontRead(t *testing.T) {
	env, fake := setupFakeProtectEnv(t, guardBounds("10s", "10s"), func(protected, _ string) fakeScript {
		return unreadableHistoryScript(protected+"/", protected)
	})
	var r unreadOutcome
	env.evalJSON(t, "linkTest.protect.guardWaitOutcome('chrome-2')", &r)
	switch {
	case !r.Attach.OK:
		if !r.Attach.refused() {
			t.Errorf("attaching to a page whose frame is on a protected origin: %+v, want either slicc's refusal or an attach whose commands are refused", r.Attach)
		}
	case r.Enable == nil || r.Enable.OK:
		t.Errorf("Page.enable on a page whose frame is on a protected origin and whose history Chrome refuses to read: %+v, want it refused", r.Enable)
	}
	w := readUnreadWire(fake, r.Session)
	if w.clientEnables != 0 {
		t.Errorf("the client's Page.enable on a page on a protected origin reached Chrome %d times (attach ok=%v)", w.clientEnables, r.Attach.OK)
	}
	if len(w.private) == 0 || w.history == 0 {
		t.Errorf("the guard (sessions %v) asked Chrome for the page's history %d times; want the refusal to come after the history-read path ran", w.private, w.history)
	}
}
