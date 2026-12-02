package cdp

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/link"
)

func TestCreatorWorker(t *testing.T) {
	for _, state := range []string{"protected", "unreadable", "ordinary", "lost-witness", "unlocked"} {
		t.Run(state, func(t *testing.T) {
			c := ucNew(t)
			c.page(ucOrdinary)
			c.feed(ucEvent(ucNav(ucPage), "Page.frameNavigated", map[string]any{"frame": ucFrame(ucPage, "", ucOrdinary, ucOrigin, "")}))
			if state != "unlocked" {
				c.feed(ucEvent(ucNav(ucPage), "Page.frameNavigated", map[string]any{"frame": ucFrame("LOCAL", ucPage, ucSeven, ucSevenOrig, "")}))
				if !c.g.framesProtectedLocked(ucPage) {
					t.Fatal("fixture missing page lock")
				}
			}
			info := c.target("W", "worker", "", map[string]any{"openerId": ucPage})
			v := c.g.fromBrowser(ucEvent(ucClient, "Target.attachedToTarget", map[string]any{"sessionId": "SW", "waitingForDebugger": true, "targetInfo": info}))
			c.take(v)
			if state == "unlocked" {
				c.forwarded("SW", "Runtime.evaluate", nil)
				return
			}
			if c.attachedSeen("SW") != "" {
				t.Fatal("ambiguous worker attached before own evidence")
			}
			cmd := c.command("SW", "Runtime.evaluate", nil)
			if got := c.g.fromCommand(cmd, cmd.id, true); got.forward != nil {
				t.Fatal("worker content command forwarded before own evidence")
			}
			if _, s := c.send("", "Target.attachToTarget", map[string]any{"targetId": "W", "flatten": true}); strings.HasPrefix(s, "forward") {
				t.Fatal("explicit worker attach admitted before proof")
			}
			if state == "unreadable" {
				p, s := c.g.expireHold("SW")
				c.take(browserVerdict{page: p, send: s})
				if !slices.Contains(c.detached, "SW") {
					t.Fatal("unresolved worker not detached at deadline")
				}
				return
			}
			if c.g.navTargets["W"] == nil {
				t.Fatal("no private worker observation")
			}
			origin := ucSevenOrig
			if state == "ordinary" || state == "lost-witness" {
				origin = ucOrigin
			}
			c.feed(ucEvent(ucNav("W"), "Runtime.executionContextCreated", map[string]any{"context": map[string]any{"id": 42, "uniqueId": "W-CONTEXT", "origin": origin, "auxData": map[string]any{"isDefault": true}}}))
			if state == "protected" {
				if c.attachedSeen("SW") != "" || !slices.Contains(c.detached, "SW") {
					t.Fatal("protected worker disclosed or left attached")
				}
				return
			}
			if c.attachedSeen("SW") == "" || c.g.sessions["SW"].waiting {
				t.Fatal("ordinary worker not delivered running")
			}
			c.forwarded("SW", "Runtime.evaluate", nil)
			if state == "lost-witness" {
				c.feed(ucEvent(ucNav("W"), "Runtime.executionContextsCleared", nil))
				c.refused("SW", "Runtime.evaluate", refusedTarget)
			}
		})
	}
}

func requireSealedIframeSetup(t *testing.T, c *ucChrome) {
	t.Helper()
	cmd := c.command("S-IF", "Page.getFrameTree", nil)
	v := c.g.fromCommand(cmd, cmd.id, true)
	want := ucReply(cmd.id, "S-IF", map[string]any{"frameTree": map[string]any{"frame": map[string]any{"id": "IF", "url": "about:blank"}}})
	if len(v.forward) != 0 || string(v.reply) != string(want) {
		t.Errorf("stock frame initialization needs a local root-only tree: got %s; forward %s", v.reply, v.forward)
	}
	for _, step := range []struct {
		method string
		params map[string]any
	}{
		{"Page.enable", nil}, {"Runtime.enable", nil}, {"Page.setLifecycleEventsEnabled", map[string]any{"enabled": true}}, {"Network.enable", nil}, {"Log.enable", nil}, {"Target.setAutoAttach", map[string]any{"autoAttach": true, "flatten": true, "waitForDebuggerOnStart": true}},
	} {
		if _, s := c.send("S-IF", step.method, step.params); !strings.HasPrefix(s, "forward ") {
			t.Errorf("stock setup %s: %s", step.method, s)
		}
	}
	c.g.leaseFrameReads = true
	cmd = c.command("S-IF", "Page.getFrameTree", nil)
	v = c.g.fromCommand(cmd, cmd.id, true)
	if v.forward != nil || string(v.reply) != string(refusal(cmd.id, cmd.session, refusedSealed)) {
		t.Fatalf("lease read must refuse unreadable origin, not supply metadata: %s", v.reply)
	}
	c.g.leaseFrameReads = false
}

func TestCreatorIframeURLHold(t *testing.T) {
	for _, destination := range []string{"protected", "ordinary", "no-url"} {
		t.Run(destination, func(t *testing.T) {
			for _, parent := range []string{"seven", "vault"} {
				t.Run(parent, func(t *testing.T) {
					c := ucNew(t)
					c.target("P", "page", "https://"+parent+".sliccy.ai/doc", nil)
					c.attach("S-P", "P", "")
					if !c.g.sessionRefusedLocked("S-P") {
						t.Fatal("parent session was not refused")
					}
					c.holdFrame["F"] = true
					info := c.target("F", "iframe", "", map[string]any{"parentId": "P", "parentFrameId": "P"})
					c.feed(ucEvent("", "Target.targetCreated", map[string]any{"targetInfo": info}))
					c.feed(ucEvent("S-P", "Target.attachedToTarget", map[string]any{"sessionId": "AUTO-F", "waitingForDebugger": true, "targetInfo": info}))
					missingTree := func() {
						if raw := c.heldFrame["F"]; raw != nil {
							delete(c.heldFrame, "F")
							id, _, sid, _ := ucFields(raw)
							c.feed(ucReply(id, sid, map[string]any{}))
						}
					}
					if parent == "seven" {
						missingTree()
					}
					lookup := c.command("", "Target.getTargetInfo", map[string]any{"targetId": "F"})
					attach := c.command("", "Target.attachToTarget", map[string]any{"targetId": "F", "flatten": true})
					lookupWait, attachWait := c.g.commandWait(lookup), c.g.commandWait(attach)
					if parent == "vault" {
						missingTree()
					}
					if !ucOpen(lookupWait) || !ucOpen(attachWait) {
						v := c.g.fromCommand(lookup, lookup.id, true)
						if v.forward != nil {
							t.Fatalf("lookup escaped the URL hold before targetInfoChanged: %q", c.feed(ucReply(lookup.id, "", map[string]any{"targetInfo": info})))
						}
						t.Fatalf("lookup or attach settled before targetInfoChanged: %s", v.reply)
					}
					if destination == "no-url" {
						page, send := c.g.expireHold("AUTO-F")
						c.take(browserVerdict{page: page, send: send})
					} else {
						info["url"] = ucOrigin + "/inner-" + parent
						if destination == "protected" {
							info["url"] = "https://" + parent + ".sliccy.ai/embed"
						}
						for _, sid := range []string{"RELAY", ""} {
							c.feed(ucEvent(sid, "Target.targetInfoChanged", map[string]any{"targetInfo": info}))
						}
					}
					if ucOpen(lookupWait) || ucOpen(attachWait) || !slices.Contains(c.detached, "AUTO-F") || c.attachedSeen("AUTO-F") != "" || !c.g.sessionRefusedLocked("AUTO-F") {
						t.Fatal("hold did not settle both calls while discarding the refused parent route")
					}
					creatorCheckIframeListing(t, c, info, destination != "protected")
					lv, av := c.g.fromCommand(lookup, lookup.id, true), c.g.fromCommand(attach, attach.id, true)
					if destination != "ordinary" {
						reason := refusedTarget
						if destination == "no-url" {
							reason = refusedAncestry
						}
						if string(lv.reply) != string(missingTarget(lookup.id, "")) || string(av.reply) != string(refusal(attach.id, "", reason)) {
							t.Fatalf("%s destination: lookup=%s attach=%s", destination, lv.reply, av.reply)
						}
						if destination == "no-url" {
							creatorCheckFreshSealedIframe(t, c)
						}
						return
					}
					if lv.forward == nil || av.forward == nil {
						t.Fatalf("ordinary destination: lookup=%s attach=%s", lv.reply, av.reply)
					}
					reply := ucReply(lookup.id, "", map[string]any{"targetInfo": info})
					if got := c.feed(reply); !slices.Equal(got, []string{string(reply)}) {
						t.Fatalf("ordinary target info: got %q want %s", got, reply)
					}
					c.holdFrame["F"] = false
					c.attach("FRESH-F", "F", "")
					c.feed(ucReply(attach.id, "", map[string]any{"sessionId": "FRESH-F"}))
					c.forwarded("FRESH-F", "Page.enable", nil)
				})
			}
		})
	}
}

func creatorCheckIframeListing(t *testing.T, c *ucChrome, info map[string]any, listed bool) {
	t.Helper()
	id, result := c.send("", "Target.getTargets", nil)
	if !strings.HasPrefix(result, "forward ") {
		t.Fatal(result)
	}
	list := map[string]any{"targetInfos": []any{info}}
	got := c.feed(ucReply(id, "", list))
	if !listed {
		list["targetInfos"] = []any{}
	}
	if want := ucReply(id, "", list); !slices.Equal(got, []string{string(want)}) {
		t.Fatalf("settled listing: got %q want %s", got, want)
	}
}

func creatorCheckFreshSealedIframe(t *testing.T, c *ucChrome) {
	t.Helper()
	c.holdFrame["F"] = false
	c.frameErr["F"] = true
	id, result := c.send("", "Target.attachToTarget", map[string]any{"targetId": "F", "flatten": true})
	if !strings.HasPrefix(result, "forward ") {
		t.Fatal(result)
	}
	c.attach("FRESH-F", "F", "")
	c.feed(ucReply(id, "", map[string]any{"sessionId": "FRESH-F"}))
	c.forwarded("FRESH-F", "Page.enable", nil)
	c.refused("FRESH-F", "Runtime.evaluate", refusedSealed)
}

func TestCreatorIframe(t *testing.T) {
	for _, mode := range []string{"protected-creator", "protected-local-creator", "protected-context", "empty-url", "context-error", "failed-attach", "failed-frame", "timeout", "wrong-frame", "wrong-url", "missing-origin", "ordinary", "opaque"} {
		t.Run(mode, func(t *testing.T) {
			c := ucNew(t)
			c.page(ucOrdinary)
			c.target("SEVEN", "page", ucSeven, nil)
			extra := map[string]any{"parentFrameId": "SEVEN"}
			if mode == "protected-creator" {
				extra = map[string]any{"parentFrameId": ucPage, "openerId": "SEVEN"}
			}
			if mode == "protected-local-creator" {
				c.feed(ucEvent(ucNav(ucPage), "Page.frameNavigated", map[string]any{"frame": ucFrame("LOCAL", ucPage, ucSeven, ucSevenOrig, "")}))
				extra = map[string]any{"parentFrameId": ucPage, "openerFrameId": "LOCAL"}
			}
			info := map[string]any{"targetId": "IF", "type": "iframe", "url": "about:blank", "browserContextId": "CTX", "title": "hidden-title"}
			if mode == "empty-url" {
				info["url"] = ""
			}
			for k, v := range extra {
				info[k] = v
			}
			c.infos["IF"] = info
			ev := c.g.fromBrowser(ucEvent("RELAY", "Target.targetCreated", map[string]any{"targetInfo": info}))
			var aid int64
			for _, raw := range ev.send {
				id, m, _, _ := ucFields(raw)
				if m == "Target.attachToTarget" {
					aid = id
				}
			}
			if aid == 0 {
				t.Fatal("missing child origin read for actual creator")
			}
			c.attach("S-IF", "IF", "")
			if c.attachedSeen("S-IF") != "" {
				t.Fatal("session disclosed during read")
			}
			if mode == "failed-attach" {
				c.feed(ucError(aid, "RELAY"))
			} else {
				v := c.g.fromBrowser(ucReply(aid, "RELAY", map[string]any{"sessionId": "PROBE"}))
				if len(v.send) != 1 {
					t.Fatal("missing private read")
				}
				id, m, s, _ := ucFields(v.send[0])
				if m != "Page.getFrameTree" || s != "PROBE" {
					t.Fatal("wrong private request")
				}
				f := ucFrame("IF", ucPage, "about:blank", ucSevenOrig, "")
				switch mode {
				case "failed-frame", "empty-url":
					c.feed(ucError(id, s))
				case "timeout":
					c.g.flushAsync = func(send, page [][]byte) { c.take(browserVerdict{send: send, page: page}) }
					c.g.expireIframeOrigin(c.g.targets["IF"], c.g.targets["IF"].originProbe)
					c.feed(ucReply(id, s, map[string]any{"frameTree": ucNode(ucFrame("IF", ucPage, "about:blank", ucOrigin, ""))}))
				default:
					switch mode {
					case "missing-origin":
						delete(f, "securityOrigin")
					case "wrong-frame":
						f["id"] = "OTHER"
					case "wrong-url":
						f["url"] = ucOrdinary
					case "ordinary":
						f["securityOrigin"] = ucOrigin
					case "opaque", "protected-context", "context-error":
						f["securityOrigin"] = "://"
					}
					res := c.g.fromBrowser(ucReply(id, s, map[string]any{"frameTree": ucNode(f)}))
					if mode == "ordinary" || mode == "opaque" || mode == "protected-context" || mode == "context-error" {
						if len(res.send) != 1 || c.attachedSeen("S-IF") != "" {
							t.Fatal("opaque frame-tree placeholder decided executing origin")
						}
						eid, method, priv, _ := ucFields(res.send[0])
						if method != "Runtime.enable" || priv != "PROBE" {
							t.Fatal("no private default-context subscription")
						}
						if mode == "context-error" {
							c.feed(ucError(eid, priv))
						} else {
							actual := "null"
							if mode == "ordinary" {
								actual = ucOrigin
							}
							if mode == "protected-context" {
								actual = ucSevenOrig
							}
							for _, row := range []struct {
								frame string
								def   bool
							}{{"OTHER", true}, {"IF", false}, {"IF", true}} {
								c.feed(ucEvent(priv, "Runtime.executionContextCreated", map[string]any{"context": map[string]any{"origin": actual, "auxData": map[string]any{"frameId": row.frame, "isDefault": row.def}}}))
								if row.frame != "IF" || !row.def {
									if c.attachedSeen("S-IF") != "" {
										t.Fatal("unrelated context settled child")
									}
								}
							}
						}
					} else {
						c.take(res)
					}
				}
				if !slices.Contains(c.detached, "PROBE") {
					t.Fatal("private probe not retired")
				}
			}
			if strings.HasPrefix(mode, "protected-") {
				if !c.g.targets["IF"].protected || c.attachedSeen("S-IF") != "" {
					t.Fatal("protected executing child not concealed")
				}
				return
			}
			if mode == "empty-url" {
				if c.attachedSeen("S-IF") != "" || c.g.held["S-IF"] == nil {
					t.Fatal("an unreadable origin ended the auto-attach URL hold early")
				}
				page, send := c.g.expireHold("S-IF")
				c.take(browserVerdict{page: page, send: send})
			}
			if c.attachedSeen("S-IF") == "" || c.g.targets["IF"].protected {
				t.Fatal("unprotected iframe detached or hidden")
			}
			if mode == "ordinary" || mode == "opaque" {
				c.forwarded("S-IF", "Runtime.evaluate", nil)
				return
			}
			if mode == "failed-frame" || mode == "timeout" {
				requireSealedIframeSetup(t, c)
			}
			for _, m := range []string{"Runtime.evaluate", "DOM.getDocument", "Page.captureScreenshot", "Network.getCookies"} {
				c.refused("S-IF", m, refusedSealed)
			}
			if _, s := c.send("S-IF", "Page.reload", map[string]any{"scriptToEvaluateOnLoad": "1"}); !strings.Contains(s, "refused") {
				t.Fatal("sealed iframe admitted scripted reload")
			}
			if got := c.feed(ucEvent("S-IF", "Runtime.consoleAPICalled", map[string]any{"type": "log", "args": []any{}})); len(got) != 0 {
				t.Fatal("sealed content event published")
			}
			if strings.Contains(c.attachedSeen("S-IF"), "hidden-title") {
				t.Fatal("sealed attach revealed child title")
			}
			if mode == "failed-frame" {
				v := c.feed(ucEvent("S-IF", "Target.attachedToTarget", map[string]any{"sessionId": "GRAND", "waitingForDebugger": true, "targetInfo": map[string]any{"targetId": "G", "type": "worker"}}))
				if len(v) != 0 || !slices.Contains(c.detached, "GRAND") {
					t.Fatal("nested attachment from sealed session was published or stranded")
				}
			}
			c.forwarded("S-IF", "Page.navigate", map[string]any{"url": ucOrdinary})
			c.forwarded("", "Target.closeTarget", map[string]any{"targetId": "IF"})
			c.forwarded("", "Target.attachToTarget", map[string]any{"targetId": "IF", "flatten": true})
			if c.g.listingHiddenLocked(targetInfo{TargetID: "IF", Type: "iframe", URL: "about:blank"}) {
				t.Fatal("sealed child hidden from listing")
			}
			if mode == "failed-frame" {
				c.feed(ucEvent(ucNav("IF"), "Runtime.executionContextCreated", map[string]any{"context": map[string]any{"id": 71, "origin": ucSevenOrig, "auxData": map[string]any{"frameId": "IF", "isDefault": true}}}))
				if !c.g.targets["IF"].protected || !slices.Contains(c.detached, "S-IF") {
					t.Fatal("later protected context did not revoke sealed attachment")
				}
			}
			if mode == "wrong-url" {
				c.target("IF", "iframe", ucOrdinary, extra)
				c.forwarded("S-IF", "Runtime.evaluate", nil)
			}
		})
	}
}

func creatorCompletionHeld(c *ucChrome) bool {
	c.g.mu.Lock()
	defer c.g.mu.Unlock()
	return c.g.frameCompletions[ucClient] != nil
}

func TestCreatorRootBoundary(t *testing.T) {
	for _, method := range []string{"Page.frameStartedNavigating", "Page.lifecycleEvent", "Page.frameNavigated", "private-first"} {
		t.Run(method, func(t *testing.T) {
			c := ucNew(t)
			c.page(ucOrdinary)
			synctest.Test(t, func(t *testing.T) {
				c.feed(ucEvent(ucClient, "Page.frameAttached", map[string]any{"frameId": "PENDING", "parentFrameId": ucPage}))
				old := ucEvent(ucClient, "Page.lifecycleEvent", map[string]any{"frameId": ucPage, "loaderId": "OLD", "name": "load"})
				if out := c.feed(old); len(out) != 0 || !creatorCompletionHeld(c) {
					t.Fatal("old completion was not held")
				}
				c.feed(ucEvent(ucClient, "Page.lifecycleEvent", map[string]any{"frameId": "PENDING", "loaderId": "CHILD", "name": "init"}))
				if !creatorCompletionHeld(c) {
					t.Fatal("child init flushed parent")
				}
				m := method
				p := map[string]any{"frameId": ucPage, "loaderId": "NEW"}
				switch m {
				case "Page.frameStartedNavigating":
					p["url"] = ucOrdinary
					p["navigationType"] = "differentDocument"
				case "Page.lifecycleEvent":
					p["name"] = "init"
				default:
					m = "Page.frameNavigated"
					f := ucFrame(ucPage, "", ucOrdinary, ucOrigin, "")
					f["loaderId"] = "NEW"
					p = map[string]any{"frame": f}
				}
				if method == "private-first" {
					c.feed(ucEvent(ucNav(ucPage), m, p))
					if !creatorCompletionHeld(c) {
						t.Fatal("private commit discarded another session's completion")
					}
				}
				next := ucEvent(ucClient, m, p)
				got := c.feed(next)
				if !slices.Equal(got, []string{string(old), string(next)}) || creatorCompletionHeld(c) {
					t.Fatalf("completion must precede %s on the same session: %v", m, got)
				}
			})
		})
	}
}

func TestCreatorCompletion(t *testing.T) {
	t.Run("deadline", func(t *testing.T) {
		c := ucNew(t)
		c.page(ucOrdinary)
		synctest.Test(t, func(t *testing.T) {
			done := make(chan int, 1)
			c.g.flushAsync = func(send, page [][]byte) { done <- len(page) }
			c.feed(ucEvent(ucClient, "Page.frameAttached", map[string]any{"frameId": "F", "parentFrameId": ucPage}))
			c.feed(ucEvent(ucClient, "Page.domContentEventFired", map[string]any{"timestamp": 1}))
			if !creatorCompletionHeld(c) {
				t.Fatal("completion not held before deadline")
			}
			time.Sleep(250 * time.Millisecond)
			synctest.Wait()
			select {
			case n := <-done:
				if n != 1 {
					t.Fatal("wrong number of completions")
				}
			default:
				t.Fatal("completion still held at 250 ms")
			}
		})
	})
	for _, mode := range []string{"protected-oopif", "ordinary-oopif", "capacity", "reservation"} {
		t.Run(mode, func(t *testing.T) {
			c := ucNew(t)
			c.page(ucOrdinary)
			c.client = nil
			c.feed(ucEvent(ucClient, "Page.frameAttached", map[string]any{"frameId": "F", "parentFrameId": ucPage}))
			send := func(i int) { c.feed(ucEvent(ucClient, "Page.domContentEventFired", map[string]any{"timestamp": i})) }
			send(1)
			if !creatorCompletionHeld(c) {
				t.Fatal("missing completion barrier")
			}
			switch mode {
			case "ordinary-oopif", "protected-oopif":
				u := ucOrdinary
				if mode == "protected-oopif" {
					u = ucSeven
				}
				c.target("F", "iframe", u, map[string]any{"parentFrameId": ucPage})
				if creatorCompletionHeld(c) {
					t.Fatal("OOPIF target evidence did not release parent completion")
				}
				if mode == "protected-oopif" && strings.Contains(strings.Join(c.client, ""), "frameAttached") {
					t.Fatal("protected child published")
				}
				if !strings.Contains(strings.Join(c.client, ""), "domContentEventFired") {
					t.Fatal("missing completion")
				}
			case "capacity", "reservation":
				if mode == "reservation" {
					c.g.reserveCompletion = func([]byte) (*link.Reservation, bool) { return nil, false }
				}
				for i := 2; i <= 17; i++ {
					send(i)
				}
				c.feed(ucEvent(ucClient, "Page.frameDetached", map[string]any{"frameId": "F", "reason": "remove"}))
				n := 0
				for _, raw := range c.client {
					if strings.Contains(raw, "domContentEventFired") {
						n++
						if !strings.Contains(raw, fmt.Sprintf(`"timestamp":%d}`, n)) {
							t.Fatalf("out of order: %s", raw)
						}
					}
				}
				if n != 17 {
					t.Fatalf("delivered %d/17 completions", n)
				}
			}
		})
	}
}
