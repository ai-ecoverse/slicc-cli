package cdp

import (
	"slices"
	"testing"
)

func TestGuardOrderPopup(t *testing.T) {
	for _, url := range []string{"", "about:blank"} {
		label := "empty"
		if url != "" {
			label = "blank"
		}
		for _, outcome := range []string{"success", "failure", "timeout", "navigation-during-read"} {
			t.Run(label+"-"+outcome, func(t *testing.T) {
				c := ucNew(t)
				c.g.flushAsync = func(send, page [][]byte) { c.take(browserVerdict{send: send, page: page}) }
				c.target("OP", "page", ucOrdinary, nil)
				extra := map[string]any{"openerId": "OP"}
				info := c.target("POP", "page", url, extra)
				v := c.g.fromBrowser(ucEvent("", "Target.attachedToTarget", map[string]any{"targetInfo": info, "sessionId": "CLIENT", "waitingForDebugger": true}))
				resumed := 0
				var ask int64
				for _, raw := range v.send {
					id, method, sid, _ := ucFields(raw)
					switch {
					case method == "Runtime.runIfWaitingForDebugger" && sid == "CLIENT":
						resumed++
						c.feed(ucReply(id, sid, map[string]any{}))
					case method == "Target.attachToTarget" && sid == "RELAY":
						ask = id
					}
				}
				if resumed != 1 || ask == 0 || v.forward != nil || len(v.page) != 0 {
					t.Fatal("paused target not resumed privately before the slow read")
				}
				const private = "ORIGIN"
				enable := c.g.fromBrowser(ucReply(ask, "RELAY", map[string]any{"sessionId": private}))
				if len(enable.send) != 1 {
					t.Fatal("missing private Runtime subscription")
				}
				eid, method, sid, _ := ucFields(enable.send[0])
				if method != "Runtime.enable" || sid != private {
					t.Fatal("wrong private subscription")
				}
				switch outcome {
				case "success":
					c.feed(ucEvent(private, "Runtime.executionContextCreated", map[string]any{"context": map[string]any{"id": 1, "origin": ucOrigin, "auxData": map[string]any{"frameId": "POP", "isDefault": true}}}))
				case "failure":
					c.take(c.g.fromBrowser(ucError(eid, private)))
				case "timeout":
					c.g.expirePopupRead(c.g.targets["POP"], c.g.targets["POP"].popupRead)
				case "navigation-during-read":
					c.target("POP", "page", ucOrdinary, extra)
				}
				if c.g.popupReads != 0 || !slices.Contains(c.detached, private) {
					t.Fatal("private reader survived settlement")
				}
				if outcome != "navigation-during-read" {
					if url == "" && (c.attachedSeen("CLIENT") != "" || c.g.navTargets["POP"] != nil) {
						t.Fatal("empty URL announced and guarded before the destination was known")
					}
					if url != "" && outcome != "success" {
						c.refused("CLIENT", "Runtime.evaluate", refusedErrorPage)
					}
					c.target("POP", "page", ucOrdinary, extra)
				}
				if c.attachedSeen("CLIENT") == "" || c.g.sessions["CLIENT"] == nil || c.g.sessions["CLIENT"].waiting {
					t.Fatal("ordinary destination not delivered running")
				}
				c.forwarded("CLIENT", "Page.enable", nil)
				c.forwarded("CLIENT", "Page.addScriptToEvaluateOnNewDocument", map[string]any{"source": ""})
				c.refused("CLIENT", "Page.setBypassCSP", refusedLaterDocuments)
			})
		}
	}
}

func TestGuardOrderFreshness(t *testing.T) {
	for _, row := range []struct {
		name, url, origin  string
		prior, during, cut bool
	}{
		{"error-before-protected-document", ucSeven, ucSevenOrig, true, false, true},
		{"error-before-protected-origin", ucErrorDoc, ucSevenOrig, true, false, true},
		{"error-before-confirmed-failure", ucErrorDoc, "://", true, false, false},
		{"hint-before-confirmed-failure", ucErrorDoc, "://", false, false, false},
		{"event-during-protected-confirm", ucSeven, ucSevenOrig, false, true, true},
		{"event-during-error-confirm", ucErrorDoc, "://", false, true, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			c := ucNew(t)
			c.page("about:blank")
			errorFrame := ucFrame(ucPage, "", ucErrorDoc, "://", "")
			errorFrame["unreachableUrl"] = ucSeven
			if row.prior {
				c.feed(ucEvent(ucNav(ucPage), "Page.frameNavigated", map[string]any{"frame": errorFrame}))
			}
			c.holdFrame[ucPage] = true
			c.target(ucPage, "page", ucSeven, nil)
			if row.during {
				c.feed(ucEvent(ucNav(ucPage), "Page.frameNavigated", map[string]any{"frame": errorFrame}))
			}
			if c.heldFrame[ucPage] == nil || !ucOpen(c.g.commandWait(c.command(ucClient, "Page.reload", nil))) {
				t.Fatal("new target hint did not wait for a fresh root snapshot")
			}
			f := ucFrame(ucPage, "", row.url, row.origin, "")
			if row.url == ucErrorDoc {
				f["unreachableUrl"] = ucSeven
			}
			c.releaseFrame(ucPage, f)
			if !row.cut {
				old := map[string]any{"type": "page", "targetId": ucPage, "url": "about:blank"}
				c.feed(ucEvent("", "Target.attachedToTarget", map[string]any{"sessionId": "FRESH", "targetInfo": old}))
			}
			if c.g.sessionRefusedLocked(ucClient) != row.cut || c.g.sealedLocked(ucPage) == row.cut {
				t.Fatalf("fresh decision: refused=%t sealed=%t detached=%v", c.g.sessionRefusedLocked(ucClient), c.g.sealedLocked(ucPage), c.detached)
			}
		})
	}
}
