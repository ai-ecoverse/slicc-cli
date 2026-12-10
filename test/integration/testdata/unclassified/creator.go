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
					if destination == "ordinary" {
						c.releaseFrame("F", ucFrame("F", "P", info["url"].(string), ucOrigin, ""))
						c.ordinaryBlankRead("F")
					}
					if ucOpen(lookupWait) || ucOpen(attachWait) || !slices.Contains(c.detached, "AUTO-F") || c.attachedSeen("AUTO-F") != "" || !c.g.sessionRefusedLocked("AUTO-F") {
						t.Fatal("hold did not settle both calls while discarding the refused parent route")
					}
					creatorCheckIframeListing(t, c, info, destination == "ordinary")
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
							creatorCheckHiddenIframe(t, c, "F")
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

func creatorCheckHiddenIframe(t *testing.T, c *ucChrome, id string) {
	t.Helper()
	cmd := c.command("", "Target.getTargetInfo", map[string]any{"targetId": id})
	if v := c.g.fromCommand(cmd, cmd.id, true); v.forward != nil || string(v.reply) != string(missingTarget(cmd.id, "")) {
		t.Fatalf("hidden child lookup: %+v", v)
	}
	cmd = c.command("", "Target.attachToTarget", map[string]any{"targetId": id, "flatten": true})
	v := c.g.fromCommand(cmd, cmd.id, true)
	if url, _ := c.infos[id]["url"].(string); readsOwnOrigin(url) {
		if v.forward != nil || !ucOpen(v.wait) || len(v.send) != 1 {
			t.Fatalf("sealed blank child attach did not wait for a new own-origin read: %+v", v)
		}
		aid, m, sid, params := ucFields(v.send[0])
		if m != "Target.attachToTarget" || sid != "RELAY" || params["targetId"] != id {
			t.Fatalf("new own-origin read: %s", v.send[0])
		}
		c.feed(ucError(aid, sid))
		if ucOpen(v.wait) {
			t.Fatal("a failed new read did not settle the attach")
		}
		v = c.g.fromCommand(cmd, cmd.id, true)
	}
	if v.forward != nil || string(v.reply) != string(refusal(cmd.id, "", refusedSealed)) {
		t.Fatalf("hidden child attach: %+v", v)
	}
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
				if m != "Page.enable" || s != "PROBE" {
					t.Fatal("reader did not subscribe before sampling")
				}
				v = c.g.fromBrowser(ucReply(id, s, map[string]any{}))
				if len(v.send) != 1 {
					t.Fatal("missing sample")
				}
				id, m, s, _ = ucFields(v.send[0])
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
					c.frames["IF"] = f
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
							c.feed(ucReply(eid, priv, map[string]any{}))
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
				if slices.Contains(c.detached, "PROBE") == (mode == "ordinary" || mode == "opaque") {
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
			if mode == "ordinary" || mode == "opaque" {
				if c.attachedSeen("S-IF") == "" || c.g.targets["IF"].protected {
					t.Fatal("verified ordinary or opaque child not attached")
				}
				c.forwarded("S-IF", "Runtime.evaluate", nil)
				return
			}
			if c.attachedSeen("S-IF") != "" || !slices.Contains(c.detached, "S-IF") {
				t.Fatal("sealed child attachment was not discarded")
			}
			creatorCheckIframeListing(t, c, info, false)
			creatorCheckHiddenIframe(t, c, "IF")
			for _, method := range []string{"Page.enable", "Page.getFrameTree", "Runtime.evaluate", "DOM.getDocument", "Page.captureScreenshot", "Network.getCookies"} {
				if _, s := c.send("S-IF", method, nil); !strings.Contains(s, "refused") && !strings.Contains(s, "No session") {
					t.Fatalf("sealed child %s: %s", method, s)
				}
			}
			if got := c.feed(ucEvent("S-IF", "Runtime.consoleAPICalled", map[string]any{"args": []any{}})); len(got) != 0 {
				t.Fatal("sealed child event published")
			}
			tree := ucNode(ucFrame(ucPage, "", ucOrdinary, ucOrigin, ""), ucNode(ucFrame("IF", ucPage, "about:blank", "://", "private-child")))
			c.g.scrubFrameCarriers(map[string]any{"sessionId": ucClient, "result": map[string]any{"frameTree": tree}})
			kid := tree["childFrames"].([]any)[0]
			if string(encode(kid)) != `{"frame":{}}` {
				t.Fatalf("sealed child is not a placeholder: %s", encode(kid))
			}
			if mode == "failed-frame" {
				v := c.feed(ucEvent("S-IF", "Target.attachedToTarget", map[string]any{"sessionId": "GRAND", "waitingForDebugger": true, "targetInfo": map[string]any{"targetId": "G", "type": "worker"}}))
				if len(v) != 0 || !slices.Contains(c.detached, "GRAND") {
					t.Fatal("nested sealed-child route was published or stranded")
				}
				c.feed(ucEvent(ucNav(ucPage), "Page.frameNavigated", map[string]any{"frame": ucFrame("IF", ucPage, "about:blank", ucSevenOrig, "")}))
				if !c.g.targets["IF"].protected || c.attachedSeen("S-IF") != "" {
					t.Fatal("later protected own origin did not keep the child hidden")
				}
			}
			if mode == "wrong-url" {
				c.frames["IF"] = ucFrame("IF", ucPage, ucOrdinary, ucOrigin, "")
				c.target("IF", "iframe", ucOrdinary, extra)
				c.ordinaryBlankRead("IF")
				c.forwarded("", "Target.attachToTarget", map[string]any{"targetId": "IF", "flatten": true})
				c.refused("S-IF", "Runtime.evaluate", refusedTarget)
			}
		})
	}
}

func TestCreatorSealedPolicy(t *testing.T) {
	for _, row := range []string{"error", "popup", "ordinary"} {
		t.Run(row, func(t *testing.T) {
			c := ucNew(t)
			c.page(ucOrdinary)
			session := ucClient
			if row == "error" {
				f := ucFrame(ucPage, "", ucErrorDoc, "://", "")
				f["unreachableUrl"] = ucSeven + "failed?private-token"
				c.frames[ucPage] = f
				c.feed(ucEvent(ucNav(ucPage), "Page.frameNavigated", map[string]any{"frame": f}))
				c.target(ucPage, "page", ucErrorDoc, nil)
			}
			if row == "popup" {
				c.target("SEVEN", "page", ucSeven, nil)
				c.target("POP", "page", "about:blank", map[string]any{"openerId": "SEVEN"})
				cmd := c.command("", "Target.attachToTarget", map[string]any{"targetId": "POP", "flatten": true})
				v := c.g.fromCommand(cmd, cmd.id, true)
				if !ucOpen(v.wait) || len(v.send) != 1 {
					t.Fatal("missing popup origin read")
				}
				id, _, sid, _ := ucFields(v.send[0])
				c.attach("S-POP", "POP", "")
				c.feed(ucError(id, sid))
				c.forwarded("", "Target.attachToTarget", map[string]any{"targetId": "POP", "flatten": true})
				session = "S-POP"
			}
			sealed := row != "ordinary"
			if (c.g.sealedSessionLocked(session) != nil) != sealed {
				t.Fatal("wrong fixture seal")
			}
			for _, method := range []string{"Page.enable", "Runtime.enable", "Network.enable", "Log.enable", "DOM.enable", "CSS.enable", "Audits.enable", "Performance.enable", "Target.setAutoAttach", "Emulation.setDeviceMetricsOverride", "Emulation.setTouchEmulationEnabled", "Emulation.setFocusEmulationEnabled", "Emulation.setEmulatedMedia"} {
				cmd := c.command(session, method, nil)
				v := c.g.fromCommand(cmd, cmd.id, true)
				if string(v.forward) != string(cmd.bytes()) || v.reply != nil {
					t.Fatalf("stock setup %s: must forward, got %+v", method, v)
				}
				if out := c.feed(ucReply(cmd.id, session, map[string]any{})); len(out) != 1 || strings.Contains(out[0], "error") {
					t.Fatalf("stock setup %s ack: %v", method, out)
				}
			}
			if sealed {
				creatorSealedStockReplies(t, c, session)
			}
			c.forwarded(session, "Page.enable", nil)
			for _, method := range []string{"Runtime.executionContextCreated", "Runtime.executionContextsCleared", "Runtime.bindingCalled", "Log.entryAdded", "Audits.issueAdded", "Performance.metrics", "CSS.styleSheetAdded", "DOM.documentUpdated", "Accessibility.nodesUpdated", "Debugger.scriptParsed", "Page.screencastFrame"} {
				p := map[string]any{"context": map[string]any{"id": 42, "origin": ucOrigin, "name": "safe-ordinary-world", "auxData": map[string]any{"isDefault": false, "frameId": ucPage}}}
				out := c.feed(ucEvent(session, method, p))
				if sealed && c.g.scrub(ucEvent(session, method, p)) != nil {
					t.Fatalf("queued %s was not withheld at publication", method)
				}
				if sealed && len(out) != 0 {
					t.Fatalf("pre-enabled %s on sealed document: %v", method, out)
				}
				if !sealed && method == "Runtime.executionContextsCleared" && len(out) == 0 {
					t.Fatal("ordinary Runtime event lost")
				}
			}
			id, result := c.send(session, "Page.getNavigationHistory", nil)
			if !strings.HasPrefix(result, "forward") {
				t.Fatal(result)
			}
			entry := map[string]any{"id": 1, "url": ucOrdinary, "userTypedURL": ucOrdinary, "title": "private-token", "transitionType": "link"}
			res := map[string]any{"currentIndex": 0, "entries": []any{entry}}
			got := c.feed(ucReply(id, session, res))
			if sealed {
				safe := ""
				if row == "error" {
					safe = ucSevenOrig
				}
				entry["url"], entry["userTypedURL"], entry["title"] = safe, safe, ""
			}
			if len(got) != 1 {
				t.Fatalf("history reply count: %q", got)
			}
			obj, _ := decodeObject([]byte(got[0]))
			if want := ucReply(id, session, res); string(encode(obj)) != string(want) {
				t.Fatalf("history projection: got %v want %s", got, want)
			}
		})
	}
}

func creatorSealedStockReplies(t *testing.T, c *ucChrome, s string) {
	t.Helper()
	id, _ := c.send(s, "Network.enable", nil)
	got := c.feed(ucReply(id, s, map[string]any{"private": "payload"}))
	if len(got) != 1 || strings.Contains(got[0], "payload") || !strings.Contains(got[0], "refused") {
		t.Fatalf("nonempty setup answer: %q", got)
	}
	for _, source := range []string{"", "//# sourceURL=pptr:internal", "alert(1)"} {
		cmd := c.command(s, "Page.addScriptToEvaluateOnNewDocument", map[string]any{"source": source, "worldName": "utility"})
		v := c.g.fromCommand(cmd, cmd.id, true)
		if source == "alert(1)" {
			if v.forward != nil || v.reply == nil {
				t.Fatal("executable preload accepted")
			}
			continue
		}
		if v.forward == nil {
			t.Fatalf("inert preload: %s", v.reply)
		}
		out := c.feed(ucReply(cmd.id, s, map[string]any{"identifier": "SCRIPT", "source": "private-payload"}))
		if len(out) != 1 || !strings.Contains(out[0], "refused") || strings.Contains(out[0], "private-payload") {
			t.Fatal("content-bearing preload reply published")
		}
		id, _ = c.send(s, cmd.method, cmd.params)
		out = c.feed(ucReply(id, s, map[string]any{"identifier": "inert-id"}))
		if len(out) != 1 || !strings.Contains(out[0], `"identifier":"inert-id"`) || !c.g.scripts[admittedScriptKey(s, "inert-id")] {
			t.Fatalf("checked preload receipt missing: %v", out)
		}
	}
}

func TestCreatorPreloadReceipt(t *testing.T) {
	for _, mode := range []string{"sealed", "interleaved", "ordinary", "ordinary-to-sealed", "replacement", "recovery", "document-open", "pending-read", "failed-read", "revoked", "extra-field"} {
		t.Run(mode, func(t *testing.T) {
			c := ucNew(t)
			c.page(ucOrdinary)
			s := ucClient
			failed := ucSeven + "failed"
			nav := ucNav(ucPage)
			commit := func(url, origin, unreachable, loader string) {
				f := ucFrame(ucPage, "", url, origin, "")
				f["loaderId"] = loader
				if unreachable != "" {
					f["unreachableUrl"] = unreachable
				}
				c.frames[ucPage] = f
				c.feed(ucEvent(nav, "Page.frameNavigated", map[string]any{"frame": f}))
				if unreachable != "" {
					url = unreachable
				}
				c.target(ucPage, "page", url, nil)
			}
			sealed := mode != "ordinary" && mode != "ordinary-to-sealed"
			if sealed {
				commit(ucErrorDoc, "://", failed, "FAILED-1")
			}
			if (c.g.sealedSessionLocked(s) != nil) != sealed {
				t.Fatal("wrong initial seal")
			}
			cmd := c.command(s, "Page.addScriptToEvaluateOnNewDocument", map[string]any{"source": "//# sourceURL=pptr:internal", "worldName": "utility"})
			v := c.g.fromCommand(cmd, cmd.id, true)
			if v.reply != nil || string(v.forward) != string(cmd.bytes()) {
				t.Fatalf("expected the actual checked stock setup to reach Chrome: %+v", v)
			}
			switch mode {
			case "interleaved":
				c.feed(ucEvent(nav, "Page.frameStoppedLoading", map[string]any{"frameId": ucPage}))
				c.forwarded(s, "DOM.enable", nil)
			case "ordinary-to-sealed", "replacement":
				commit(ucErrorDoc, "://", failed, "FAILED-2")
			case "recovery":
				commit(ucOrdinary+"/recovered", ucOrigin, "", "ORD-2")
			case "document-open":
				c.feed(ucEvent(nav, "Page.documentOpened", map[string]any{"frame": c.frames[ucPage]}))
			case "pending-read", "failed-read":
				nt := c.g.navTargets[ucPage]
				c.holdFrame[ucPage] = true
				c.g.beginConfirmLocked(nt)
				c.outbound(c.g.confirmTargetLocked(nt))
				if mode == "failed-read" {
					c.frameErr[ucPage] = true
					c.releaseFrame(ucPage, c.frames[ucPage])
				}
			case "revoked":
				commit(failed, ucSevenOrig, "", "PROTECTED")
				if !c.g.sessionRefusedLocked(s) {
					t.Fatal("protected commit did not revoke the original session")
				}
			}
			const identifier = "browser-issued-id"
			result := map[string]any{"identifier": identifier}
			if mode == "extra-field" {
				result["unexpected"] = "not-a-receipt"
			}
			out := c.feed(ucReply(cmd.id, s, result))
			if len(out) != 1 {
				t.Fatalf("expected exactly one preload answer, got %v", out)
			}
			m, ok := decodeObject([]byte(out[0]))
			if !ok {
				t.Fatal("malformed answer")
			}
			got, _ := m["result"].(map[string]any)
			id, _, sid, _ := ucFields([]byte(out[0]))
			if id != cmd.id || sid != s {
				t.Fatalf("wrong receipt route: %s", out[0])
			}
			want := mode == "ordinary" || mode == "sealed" || mode == "interleaved"
			registered := c.g.scripts[admittedScriptKey(s, identifier)]
			if !want {
				if m["error"] == nil || got != nil || registered || strings.Contains(out[0], identifier) {
					t.Fatalf("stale or non-receipt answer admitted on %s: %s", mode, out[0])
				}
				return
			}
			if m["error"] != nil || len(got) != 1 || got["identifier"] != identifier || !registered {
				t.Fatalf("same-document checked preload lost Chrome's identifier on %s: %s", mode, out[0])
			}
			if sealed {
				c.refused(s, "Runtime.evaluate", refusedErrorPage)
			}
		})
	}
}

func TestCreatorSealedPayload(t *testing.T) {
	for _, mode := range []string{"popup", "error", "ordinary"} {
		t.Run(mode, func(t *testing.T) {
			c := ucNew(t)
			c.page(ucOrdinary)
			s := ucClient
			target := ucPage
			if mode == "popup" {
				c.target("SEVEN", "page", ucSeven, nil)
				c.target("POP", "page", "about:blank", map[string]any{"openerId": "SEVEN"})
				cmd := c.command("", "Target.attachToTarget", map[string]any{"targetId": "POP", "flatten": true})
				v := c.g.fromCommand(cmd, cmd.id, true)
				if len(v.send) != 1 {
					t.Fatal("missing private read")
				}
				id, _, sid, _ := ucFields(v.send[0])
				c.attach("SP", "POP", "")
				c.feed(ucError(id, sid))
				s, target = "SP", "POP"
			} else if mode == "error" {
				f := ucFrame(ucPage, "", ucErrorDoc, "://", "")
				f["unreachableUrl"] = ucSeven + "private"
				c.frames[ucPage] = f
				c.feed(ucEvent(ucNav(ucPage), "Page.frameNavigated", map[string]any{"frame": f}))
				c.target(ucPage, "page", ucErrorDoc, nil)
			}
			sealed := mode != "ordinary"
			if (c.g.sealedSessionLocked(s) != nil) != sealed {
				t.Fatal("incorrect fixture seal")
			}
			u := ucOrigin + "/private-marker"
			headers := map[string]any{"X-Marker": "private-marker"}
			req := map[string]any{"requestId": "rid", "frameId": target, "loaderId": "LOAD", "type": "XHR", "request": map[string]any{"url": u, "method": "POST", "headers": headers, "postData": "private-marker"}}
			resp := map[string]any{"requestId": "rid", "type": "XHR", "response": map[string]any{"url": u, "headers": headers, "securityDetails": map[string]any{"issuer": "private-marker"}}}
			extra := map[string]any{"requestId": "rid", "headers": headers, "headersText": "private-marker"}
			dialog := map[string]any{"frameId": target, "type": "prompt", "url": u, "message": "private-marker", "defaultPrompt": "private-marker"}
			for _, r := range []struct {
				m string
				p map[string]any
			}{{"Network.requestWillBeSent", req}, {"Network.responseReceived", resp}, {"Network.responseReceivedExtraInfo", extra}, {"Network.loadingFinished", map[string]any{"requestId": "rid", "timestamp": 1}}, {"Page.javascriptDialogOpening", dialog}} {
				out := c.feed(ucEvent(s, r.m, r.p))
				if len(out) == 0 {
					t.Fatalf("%s no metadata", r.m)
				}
				v := strings.Join(out, " ")
				if sealed && strings.Contains(v, "private-marker") {
					t.Fatalf("%s sealed payload leaked: %v", r.m, out)
				}
				if r.m == "Network.responseReceived" && sealed && (!strings.Contains(v, `"headers":{}`) || !strings.Contains(v, ucOrigin) || strings.Contains(v, "securityDetails")) {
					t.Fatalf("bad response metadata: %s", v)
				}
				if r.m == "Page.javascriptDialogOpening" && sealed && !strings.Contains(v, `"message":""`) {
					t.Fatalf("bad dialog metadata: %s", v)
				}
				if !sealed && r.m == "Network.requestWillBeSent" && !strings.Contains(v, "private-marker") {
					t.Fatal("ordinary payload removed")
				}
			}
			if !sealed {
				return
			}
			if v := c.feed(ucEvent(s, "Fetch.requestPaused", map[string]any{"requestId": "fid", "networkId": "rid", "request": req["request"]})); len(v) != 0 {
				t.Fatal("sealed Fetch pause was delivered")
			}
			c.forwarded(s, "Page.handleJavaScriptDialog", map[string]any{"accept": false})
			check := func() {
				for m, b := range bodyMethods {
					id := "rid"
					if b.key == "interceptionId" || strings.HasPrefix(m, "Fetch.") {
						id = "fid"
					}
					cmd := c.command(s, m, map[string]any{b.key: id})
					v := c.g.fromCommand(cmd, cmd.id, true)
					if v.forward != nil || !strings.Contains(string(v.reply), "refused") {
						t.Fatalf("%s escaped sealed request: %+v", m, v)
					}
				}
			}
			check()
			c.frames[target] = ucFrame(target, "", ucOrdinary, ucOrigin, "")
			c.feed(ucEvent(ucNav(target), "Page.frameNavigated", map[string]any{"frame": c.frames[target]}))
			c.target(target, "page", ucOrdinary, nil)
			if c.g.sealedSessionLocked(s) != nil {
				t.Fatal("ordinary recovery did not clear seal")
			}
			check()
			out := c.feed(ucEvent(s, "Network.responseReceivedExtraInfo", extra))
			if strings.Contains(strings.Join(out, " "), "private-marker") {
				t.Fatalf("late extra leaked: %q", out)
			}
		})
	}
}

func TestCreatorLockSubscriptions(t *testing.T) {
	for _, mode := range []string{"history-back", "child-lock-lifts", "ordinary"} {
		t.Run(mode, func(t *testing.T) {
			c := ucNew(t)
			if mode == "history-back" {
				c.history[ucPage] = []map[string]any{{"id": 1, "url": ucSeven}, {"id": 2, "url": ucOrdinary}}
			}
			c.page(ucOrdinary)
			if mode == "child-lock-lifts" {
				c.feed(ucEvent(ucClient, "Page.frameAttached", map[string]any{"frameId": "K", "parentFrameId": ucPage}))
				c.feed(ucEvent(ucClient, "Page.frameNavigated", map[string]any{"frame": ucFrame("K", ucPage, ucSeven, ucSevenOrig, "")}))
			}
			locked := mode != "ordinary"
			if c.g.lockedContentEventsLocked(ucClient) != locked {
				t.Fatal("unexpected lock state")
			}
			for _, m := range []string{"Page.enable", "DOM.enable", "CSS.enable", "Runtime.enable", "Network.enable", "Log.enable", "Audits.enable", "Performance.enable", "Emulation.setTouchEmulationEnabled", "Emulation.setDeviceMetricsOverride", "Emulation.setFocusEmulationEnabled", "Emulation.setEmulatedMedia"} {
				c.forwarded(ucClient, m, nil)
			}
			c.forwarded(ucClient, "Target.setAutoAttach", map[string]any{"autoAttach": true, "flatten": true, "waitForDebuggerOnStart": true, "filter": []any{map[string]any{}}})
			ev := ucEvent(ucClient, "Log.entryAdded", map[string]any{"entry": map[string]any{"text": "private-marker"}})
			if got := c.feed(ev); (len(got) == 0) != locked {
				t.Fatalf("locked=%v event=%q", locked, got)
			}
			switch mode {
			case "history-back":
				for _, optional := range []string{"Accessibility.enable", "DOMStorage.enable", "IndexedDB.enable", "DOMSnapshot.enable"} {
					c.refused(ucClient, optional, refusedHistory)
				}
				c.refused(ucClient, "Runtime.evaluate", refusedHistory)
				c.feed(ucEvent(ucNav(ucPage), "Page.frameNavigated", map[string]any{"type": "BackForwardCacheRestore", "frame": ucFrame(ucPage, "", ucSeven, ucSevenOrig, "")}))
				if !slices.Contains(c.detached, ucClient) {
					t.Fatal("Back did not revoke original session")
				}
				c.refused(ucClient, "DOM.enable", refusedTarget)
				if got := c.feed(ev); len(got) != 0 {
					t.Fatal("revoked events published")
				}
			case "child-lock-lifts":
				c.refused(ucClient, "DOM.getDocument", refusedTarget)
				c.feed(ucEvent(ucClient, "Page.frameDetached", map[string]any{"reason": "remove", "frameId": "K"}))
				if c.g.lockedContentEventsLocked(ucClient) || len(c.feed(ev)) != 1 {
					t.Fatal("content events did not resume after lock lifted")
				}
				c.forwarded(ucClient, "Runtime.evaluate", nil)
			default:
				c.forwarded(ucClient, "Runtime.evaluate", nil)
			}
		})
	}
}

func transitionSeed(t *testing.T) (*ucChrome, string) {
	t.Helper()
	c := ucNew(t)
	const seed = "data:text/html,ordinary"
	dest := ucSeven + "history"
	c.history[ucPage] = []map[string]any{{"id": 1, "url": dest, "userTypedURL": dest}, {"id": 2, "url": seed}}
	c.frames[ucPage] = ucFrame(ucPage, "", seed, "://", "")
	c.page(seed)
	c.refused(ucClient, "Runtime.evaluate", refusedHistory)
	for _, m := range []string{"Page", "Network", "Runtime", "DOM"} {
		c.forwarded(ucClient, m+".enable", nil)
	}
	return c, dest
}

func transitionContext(c *ucChrome, sid string, id int64, uid string, ordinary bool, name string) {
	c.feed(ucEvent(sid, "Runtime.executionContextCreated", map[string]any{"context": map[string]any{"id": id, "uniqueId": uid, "origin": ucOrigin, "name": name, "auxData": map[string]any{"frameId": ucPage, "type": map[bool]string{true: "default", false: "isolated"}[ordinary], "isDefault": ordinary}}}))
}
func transitionRead(c *ucChrome, sid, method, uid string, params map[string]any) {
	c.t.Helper()
	cmd := c.command(sid, method, params)
	v := c.g.fromCommand(cmd, cmd.id, true)
	_, m, s, p := ucFields(v.forward)
	if m != method || s != sid || p["uniqueContextId"] != uid || p["executionContextId"] != nil || p["contextId"] != nil || v.reply != nil {
		c.t.Fatalf("%s did not address the verified current document: %s %s", method, v.forward, v.reply)
	}
}

func TestCreatorTransitionBack(t *testing.T) {
	for _, order := range []string{"client-first", "private-first"} {
		t.Run(order, func(t *testing.T) {
			c, dest := transitionSeed(t)
			nav := ucNav(ucPage)
			restored := false
			var methods []string
			capture := func(raw []byte) {
				for _, b := range c.feed(raw) {
					_, m, s, _ := ucFields([]byte(b))
					if s == ucClient && (strings.HasPrefix(m, "Page.") || strings.HasPrefix(m, "Network.")) && (restored || strings.Contains(b, ucSevenOrig)) {
						methods = append(methods, m)
					}
				}
			}
			control := c.feed(ucEvent(ucClient, "Network.requestWillBeSent", map[string]any{"requestId": "CONTROL", "frameId": ucPage, "type": "Document", "request": map[string]any{"url": ucOrdinary}}))
			if !recoverySaw(control, ucClient, "Network.requestWillBeSent") {
				t.Fatal("ordinary document request metadata lost")
			}
			start := map[string]any{"url": dest, "frameId": ucPage, "loaderId": "BACK", "navigationType": "historyDifferentDocument"}
			sids := []string{ucClient, nav}
			if order == "private-first" {
				slices.Reverse(sids)
			}
			checkNetwork := func(method string, p map[string]any, want bool) {
				t.Helper()
				if got := recoverySaw(c.feed(ucEvent(ucClient, method, p)), ucClient, method); got != want {
					t.Errorf("%s for %v: published=%t, want %t", method, p["requestId"], got, want)
				}
			}
			extra := func(id string) map[string]any {
				host := strings.TrimPrefix(ucSevenOrig, "https://")
				return map[string]any{"requestId": id, "headers": map[string]any{"Host": host, ":authority": host}}
			}
			capture(ucEvent(sids[0], "Page.frameRequestedNavigation", map[string]any{"frameId": ucPage, "url": dest}))
			checkNetwork("Network.requestWillBeSentExtraInfo", extra("BACK"), false)
			for _, s := range sids {
				capture(ucEvent(s, "Page.frameStartedNavigating", start))
			}
			checkNetwork("Network.requestWillBeSentExtraInfo", extra("BACK"), false)
			req := map[string]any{"requestId": "BACK", "loaderId": "BACK", "frameId": ucPage, "type": "Document", "request": map[string]any{"url": dest}}
			for _, s := range sids {
				capture(ucEvent(s, "Network.requestWillBeSent", req))
			}
			checkNetwork("Network.requestWillBeSent", map[string]any{"requestId": "UNTYPED", "frameId": ucPage, "request": map[string]any{"url": dest}}, false)
			for _, id := range []string{"BACK", "UNTYPED"} {
				for _, method := range []string{"Network.requestWillBeSentExtraInfo", "Network.responseReceivedExtraInfo", "Network.dataReceived", "Network.loadingFailed", "Network.loadingFinished"} {
					checkNetwork(method, extra(id), false)
				}
			}
			checkNetwork("Network.loadingFinished", map[string]any{"requestId": "CONTROL"}, true)
			capture(ucEvent(ucClient, "Network.responseReceived", map[string]any{"requestId": "BACK", "loaderId": "BACK", "frameId": ucPage, "type": "Document", "response": map[string]any{"url": dest}}))
			f := ucFrame(ucPage, "", dest, ucSevenOrig, "")
			f["loaderId"] = "BACK"
			c.frames[ucPage] = f
			for _, s := range sids {
				capture(ucEvent(s, "Page.frameNavigated", map[string]any{"type": "BackForwardCacheRestore", "frame": f}))
			}
			restored = true
			capture(ucEvent(ucClient, "Page.frameStoppedLoading", map[string]any{"frameId": ucPage}))
			capture(ucEvent(ucClient, "Network.loadingFinished", map[string]any{"requestId": "BACK"}))
			if len(c.feed(ucEvent(ucClient, "DOM.documentUpdated", map[string]any{}))) != 0 {
				t.Error("revoked content event published")
			}
			c.target(ucPage, "page", dest, nil)
			c.refused(ucClient, "Runtime.evaluate", refusedTarget)
			_, decision := c.send("", "Target.attachToTarget", map[string]any{"targetId": ucPage, "flatten": true})
			if !strings.Contains(decision, refusedTarget) {
				t.Errorf("fresh attach not refused: %s", decision)
			}
			mid, decision := c.send("", "Target.getTargetInfo", map[string]any{"targetId": ucPage})
			if strings.HasPrefix(decision, "forward") {
				out := c.feed(ucReply(mid, "", map[string]any{"targetInfo": c.infos[ucPage]}))
				if len(out) != 1 {
					t.Fatal("no metadata reply")
				}
				x, _ := decodeObject([]byte(out[0]))
				r, _ := x["result"].(map[string]any)
				info, _ := r["targetInfo"].(map[string]any)
				if info == nil || info["url"] != ucSevenOrig || info["title"] != ucSevenOrig {
					t.Error("restored metadata not neutral")
				}
			} else if !strings.Contains(decision, "refused") {
				t.Fatalf("unexpected metadata decision: %s", decision)
			}
			if len(methods) > 0 {
				t.Errorf("published protected transition methods: %v", methods)
			}
		})
	}
}

func TestCreatorTransitionUnlock(t *testing.T) {
	for _, first := range []string{"client", "private"} {
		t.Run(first, func(t *testing.T) {
			for _, notice := range []string{"requested", "started", "reload"} {
				t.Run(notice, func(t *testing.T) {
					c, dest := transitionSeed(t)
					g := c.g
					nav := ucNav(ucPage)
					nt := g.navTargets[ucPage]
					order := []string{ucClient, nav}
					if first == "private" {
						slices.Reverse(order)
					}
					ordinary := ucOrdinary + "/unlock"
					id, v := c.send(ucClient, "Page.navigate", map[string]any{"url": ordinary})
					if !strings.HasPrefix(v, "forward") {
						t.Fatal("ordinary navigation refused")
					}
					reply := c.feed(ucReply(id, ucClient, map[string]any{"frameId": ucPage, "loaderId": "ORD"}))
					if len(reply) != 1 || strings.Contains(reply[0], "error") {
						t.Fatal("ordinary navigation reply failed")
					}
					emit := func(s, m string, params map[string]any) { c.feed(ucEvent(s, m, params)) }
					f := ucFrame(ucPage, "", ordinary, ucOrigin, "")
					f["loaderId"] = "ORD"
					c.frames[ucPage] = f
					start := func(s string) {
						emit(s, "Page.frameStartedNavigating", map[string]any{"frameId": ucPage, "loaderId": "ORD", "url": ordinary, "navigationType": "differentDocument"})
					}
					for _, s := range order {
						if first == "private" && s == ucClient {
							continue
						}
						start(s)
						if !g.historyLockActive(nt) {
							t.Fatal("URL hint unlocked the seed")
						}
					}
					c.target(ucPage, "page", ordinary, nil)
					for _, s := range order {
						if first == "private" && s == ucClient {
							start(s)
						}
						emit(s, "Page.frameNavigated", map[string]any{"frame": f})
						if first == "client" && s == ucClient && !g.historyLockActive(nt) {
							t.Fatal("client-only loader lifted history")
						}
					}
					if g.historyLockActive(nt) || len(nt.protectedHistory) == 0 {
						t.Fatal("new ordinary loader did not lift document lock with protected Back entry retained")
					}
					for _, s := range order {
						transitionContext(c, s, 7, "DEFAULT", true, "")
					}
					mark := len(c.client)
					for _, s := range order {
						transitionContext(c, s, 8, "WORLD", false, "ordinary-witness")
					}
					for _, s := range order {
						emit(s, "Page.documentOpened", map[string]any{"frame": f})
					}
					emit(ucClient, "Runtime.consoleAPICalled", map[string]any{"type": "log", "executionContextId": 7, "args": []any{map[string]any{"type": "string", "value": "ordinary-witness"}}})
					emit(ucClient, "DOM.documentUpdated", map[string]any{})
					for _, m := range []string{"Runtime.executionContextCreated", "Runtime.consoleAPICalled", "DOM.documentUpdated"} {
						if !recoverySaw(c.client[mark:], ucClient, m) {
							t.Errorf("missing ordinary %s", m)
						}
					}
					transitionRead(c, ucClient, "Runtime.evaluate", "DEFAULT", map[string]any{"expression": "document.title", "returnByValue": true})
					id, v = c.send(ucClient, "Runtime.evaluate", map[string]any{"expression": "document.title"})
					if !strings.HasPrefix(v, "forward") {
						t.Fatal(v)
					}
					m := "Page.frameStartedNavigating"
					p := map[string]any{"frameId": ucPage, "url": dest, "navigationType": "historyDifferentDocument", "loaderId": "BACK"}
					if notice == "requested" {
						m = "Page.frameRequestedNavigation"
						delete(p, "loaderId")
						delete(p, "navigationType")
						p["reason"] = "scriptInitiated"
					} else if notice == "reload" {
						p["navigationType"] = "reload"
						p["url"] = ordinary
					}
					emit(order[0], m, p)
					c.refused(ucClient, "Runtime.evaluate", refusedHistory)
					_, v = c.send(ucClient, "Runtime.evaluate", map[string]any{"uniqueContextId": "DEFAULT", "expression": "document.title"})
					if !strings.Contains(v, refusedHistory) {
						t.Error("previous unique context admitted in traversal")
					}
					if got := c.feed(ucEvent(ucClient, "DOM.documentUpdated", map[string]any{})); len(got) != 0 {
						t.Fatal("content sent during traversal")
					}
					reply = c.feed(ucReply(id, ucClient, map[string]any{"result": map[string]any{"type": "string", "value": "queued"}}))
					if len(reply) != 1 || strings.Contains(reply[0], "queued") || !strings.Contains(reply[0], "refused") {
						t.Fatalf("in-flight read crossed traversal: %v", reply)
					}
					emit(order[1], m, p)
					emit(order[1], "Page.frameNavigated", map[string]any{"frame": f})
					if !g.historyLockActive(nt) {
						t.Fatal("old loader unlocked during traversal")
					}
					if notice == "reload" {
						f = ucFrame(ucPage, "", ordinary, ucOrigin, "")
						f["loaderId"] = "BACK"
						c.frames[ucPage] = f
						for _, s := range order {
							emit(s, "Page.frameNavigated", map[string]any{"frame": f})
						}
						for _, s := range order {
							transitionContext(c, s, 9, "RELOAD", true, "")
						}
						transitionRead(c, ucClient, "Runtime.evaluate", "RELOAD", map[string]any{"expression": "document.title"})
						return
					}
					f = ucFrame(ucPage, "", dest, ucSevenOrig, "")
					f["loaderId"] = "BACK"
					c.frames[ucPage] = f
					for _, s := range order {
						emit(s, "Page.frameNavigated", map[string]any{"type": "BackForwardCacheRestore", "frame": f})
					}
					if !g.historyLockActive(nt) || !g.sessionRefusedLocked(ucClient) {
						t.Fatal("protected restore was not contained")
					}
				})
			}
		})
	}
}

func TestCreatorTransitionSameDocument(t *testing.T) {
	c, _ := transitionSeed(t)
	nav := ucNav(ucPage)
	nt := c.g.navTargets[ucPage]
	f := ucFrame(ucPage, "", ucOrdinary, ucOrigin, "")
	f["loaderId"] = "ORD"
	c.frames[ucPage] = f
	c.target(ucPage, "page", ucOrdinary, nil)
	for _, sid := range []string{nav, ucClient} {
		c.feed(ucEvent(sid, "Page.frameNavigated", map[string]any{"frame": f}))
		transitionContext(c, sid, 7, "SAME", true, "")
	}
	transitionRead(c, ucClient, "Runtime.evaluate", "SAME", map[string]any{"expression": "1"})
	epoch := nt.window.epoch
	for _, sid := range []string{ucClient, nav} {
		c.feed(ucEvent(sid, "Page.frameStartedNavigating", map[string]any{"frameId": ucPage, "url": ucOrdinary + "#next", "loaderId": "ORD", "navigationType": "historySameDocument"}))
		c.feed(ucEvent(sid, "Page.navigatedWithinDocument", map[string]any{"frameId": ucPage, "url": ucOrdinary + "#next", "navigationType": "fragment"}))
	}
	c.target(ucPage, "page", ucOrdinary+"#next", nil)
	if c.g.historyLockActive(nt) || epoch != nt.window.epoch {
		t.Fatal("same-document traversal invalidated the current loader")
	}
	transitionRead(c, ucClient, "Runtime.evaluate", "SAME", map[string]any{"expression": "1"})
	next := ucOrdinary + "/state"
	c.target(ucPage, "page", next, nil)
	if !c.g.historyLockActive(nt) {
		t.Fatal("target hint alone replaced ordinary evidence")
	}
	p := map[string]any{"frameId": ucPage, "url": next, "navigationType": "historyApi"}
	c.feed(ucEvent(ucClient, "Page.navigatedWithinDocument", p))
	if !c.g.historyLockActive(nt) {
		t.Fatal("client-only same-document event proved changed URL")
	}
	c.feed(ucEvent(nav, "Page.navigatedWithinDocument", p))
	transitionRead(c, ucClient, "Runtime.evaluate", "SAME", map[string]any{"expression": "1"})
}

func TestCreatorTransitionReject(t *testing.T) {
	for _, mode := range []string{"same-loader", "missing-loader", "missing-origin", "opaque", "wrong-frame", "failed-load", "client-only", "old-private", "protected-child"} {
		t.Run(mode, func(t *testing.T) {
			c, _ := transitionSeed(t)
			nt := c.g.navTargets[ucPage]
			nav := ucNav(ucPage)
			f := ucFrame(ucPage, "", ucOrdinary, ucOrigin, "")
			f["loaderId"] = "NEW"
			s := nav
			switch mode {
			case "same-loader":
				f["loaderId"] = nt.window.baseline
			case "missing-loader":
				delete(f, "loaderId")
			case "missing-origin":
				delete(f, "securityOrigin")
			case "opaque":
				f["securityOrigin"] = "://"
			case "wrong-frame":
				f["id"] = "CHILD"
				f["parentId"] = ucPage
			case "failed-load":
				f["unreachableUrl"] = ucSeven
			case "client-only":
				s = ucClient
			case "old-private":
				c.feed(ucEvent(ucClient, "Page.frameStartedNavigating", map[string]any{"frameId": ucPage, "loaderId": "FUTURE", "url": ucSeven, "navigationType": "historyDifferentDocument"}))
			}
			c.frames[ucPage] = f
			c.feed(ucEvent(s, "Page.frameNavigated", map[string]any{"frame": f}))
			if mode == "protected-child" {
				c.target(ucPage, "page", ucOrdinary, nil)
				transitionContext(c, nav, 7, "ROOT", true, "")
				transitionContext(c, ucClient, 7, "ROOT", true, "")
				transitionRead(c, ucClient, "Runtime.evaluate", "ROOT", map[string]any{"expression": "1"})
				c.feed(ucEvent(ucClient, "Page.frameAttached", map[string]any{"frameId": "CHILD", "parentFrameId": ucPage}))
				c.feed(ucEvent(ucClient, "Page.frameNavigated", map[string]any{"frame": ucFrame("CHILD", ucPage, ucSeven, ucSevenOrig, "")}))
				if !c.g.framesProtectedLocked(ucPage) {
					t.Fatal("protected child not observed")
				}
				next := ucOrdinary + "#child"
				c.target(ucPage, "page", next, nil)
				c.feed(ucEvent(nav, "Page.navigatedWithinDocument", map[string]any{"frameId": ucPage, "url": next}))
				if !c.g.framesProtectedLocked(ucPage) {
					t.Fatal("same-document URL change forgot the protected child")
				}
			}
			if !c.g.historyLockActive(nt) {
				t.Fatal("unproven document opened history lock")
			}
			_, decision := c.send(ucClient, "Runtime.evaluate", map[string]any{"expression": "document.title"})
			if strings.HasPrefix(decision, "forward") {
				t.Fatal("unproven document admitted read")
			}
		})
	}
}

func transitionRestore(c *ucChrome, dest, loader string) {
	for _, s := range []string{ucClient, ucNav(ucPage)} {
		c.feed(ucEvent(s, "Page.frameStartedNavigating", map[string]any{"url": dest, "frameId": ucPage, "loaderId": loader, "navigationType": "historyDifferentDocument"}))
	}
	c.feed(ucEvent(ucClient, "Network.requestWillBeSent", map[string]any{"requestId": loader, "loaderId": loader, "frameId": ucPage, "type": "Document", "request": map[string]any{"url": dest}}))
	for _, s := range []string{ucNav(ucPage), ucClient} {
		c.feed(ucEvent(s, "Network.loadingFailed", map[string]any{"requestId": loader, "type": "Document", "errorText": "net::ERR_ABORTED", "canceled": true}))
	}
}

func transitionLift(t *testing.T, c *ucChrome, loader string) string {
	t.Helper()
	ordinary := ucOrdinary + "/lift"
	id, v := c.send(ucClient, "Page.navigate", map[string]any{"url": ordinary})
	if !strings.HasPrefix(v, "forward") {
		t.Fatal("ordinary navigation refused")
	}
	c.feed(ucReply(id, ucClient, map[string]any{"frameId": ucPage, "loaderId": loader}))
	f := ucFrame(ucPage, "", ordinary, ucOrigin, "")
	f["loaderId"] = loader
	c.frames[ucPage] = f
	order := []string{ucNav(ucPage), ucClient}
	for _, s := range order {
		c.feed(ucEvent(s, "Page.frameStartedNavigating", map[string]any{"frameId": ucPage, "loaderId": loader, "url": ordinary, "navigationType": "differentDocument"}))
	}
	c.target(ucPage, "page", ordinary, nil)
	for _, s := range order {
		c.feed(ucEvent(s, "Page.frameNavigated", map[string]any{"frame": f}))
	}
	nt := c.g.navTargets[ucPage]
	if c.g.historyLockActive(nt) || len(nt.protectedHistory) == 0 || c.g.sessionRefusedLocked(ucClient) {
		t.Fatal("verified ordinary loader did not lift the history lock")
	}
	return ordinary
}

func TestCreatorTransitionRestoreBound(t *testing.T) {
	for _, mode := range []string{"past-bound", "late-after-lift", "saturated"} {
		t.Run(mode, func(t *testing.T) {
			c, dest := transitionSeed(t)
			mark := len(c.client)
			var held []string
			switch mode {
			case "late-after-lift":
				held = []string{"BACK"}
				transitionRestore(c, dest, "BACK")
			case "past-bound":
				for i := range maxHeldAnswers + 64 {
					id := fmt.Sprintf("BACK-%d", i)
					held = append(held, id)
					transitionRestore(c, dest, id)
				}
			case "saturated":
				for i := range maxRestoreRequests + 1 {
					id := fmt.Sprintf("FULL-%d", i)
					held = append(held, id)
					c.feed(ucEvent(ucClient, "Network.requestWillBeSent", map[string]any{"requestId": id, "loaderId": id, "frameId": ucPage, "type": "Document", "request": map[string]any{"url": dest}}))
				}
				held = held[len(held)-2:]
			}
			ordinary := transitionLift(t, c, "ORD")
			host := strings.TrimPrefix(ucSevenOrig, "https://")
			for _, id := range held {
				for _, m := range []string{"Network.requestWillBeSentExtraInfo", "Network.responseReceivedExtraInfo", "Network.dataReceived", "Network.loadingFailed", "Network.loadingFinished"} {
					c.feed(ucEvent(ucClient, m, map[string]any{"requestId": id, "headers": map[string]any{"Host": host}, "errorText": "net::ERR_ABORTED", "encodedDataLength": 4096}))
				}
			}
			published := map[string]bool{}
			for _, raw := range c.client[mark:] {
				_, m, sid, p := ucFields([]byte(raw))
				if id, _ := p["requestId"].(string); sid == ucClient && strings.HasPrefix(m, "Network.") {
					published[id] = true
				}
			}
			for _, id := range held {
				if published[id] {
					t.Errorf("Network event of protected restore %s published", id)
				}
			}
			if mode == "late-after-lift" {
				return
			}
			for _, e := range []struct {
				method string
				params map[string]any
			}{
				{"Network.requestWillBeSent", map[string]any{"requestId": "ORD", "loaderId": "ORD", "frameId": ucPage, "type": "Document", "request": map[string]any{"url": ordinary}}},
				{"Network.responseReceived", map[string]any{"requestId": "ORD", "loaderId": "ORD", "frameId": ucPage, "type": "Document", "response": map[string]any{"url": ordinary}}},
				{"Network.requestWillBeSent", map[string]any{"requestId": "SUB", "loaderId": "ORD", "frameId": ucPage, "type": "Script", "request": map[string]any{"url": ordinary + ".js"}}},
				{"Network.loadingFinished", map[string]any{"requestId": "SUB", "encodedDataLength": 10}},
				{"Network.loadingFinished", map[string]any{"requestId": "ORD", "encodedDataLength": 10}},
			} {
				if got := recoverySaw(c.feed(ucEvent(ucClient, e.method, e.params)), ucClient, e.method); got != (mode == "past-bound") {
					t.Errorf("ordinary %s for %v: published=%t", e.method, e.params["requestId"], got)
				}
			}
		})
	}
}

func TestCreatorHostedAttach(t *testing.T) {
	for _, mode := range []string{"executing", "origin", "wrong-url", "failed-read", "timeout", "stale", "matching"} {
		t.Run(mode, func(t *testing.T) {
			c := ucNew(t)
			id := "UNTOUCHED"
			c.target(id, "page", ucOrdinary, nil)
			failed := ucSeven + "sealed-attach/token"
			c.target(id, "page", failed, nil)
			f := ucFrame(id, "", ucErrorDoc, "://", "")
			f["unreachableUrl"] = failed
			c.frames[id] = f
			switch mode {
			case "executing":
				f["url"] = failed
			case "origin":
				f["securityOrigin"] = ucSevenOrig
			case "wrong-url":
				f["unreachableUrl"] = ucSeven + "other"
			case "failed-read":
				c.frameErr[id] = true
			}
			cmd := c.command("", "Target.attachToTarget", map[string]any{"targetId": id, "flatten": true})
			v := c.g.fromCommand(cmd, cmd.id, true)
			if v.forward != nil || !ucOpen(v.wait) || len(v.send) != 1 {
				t.Fatalf("protected hint must not attach publicly: %+v", v)
			}
			if mode == "stale" {
				c.target(id, "page", ucSeven+"changed", nil)
			} else if mode == "timeout" {
				tgt := c.g.targets[id]
				c.g.expireAttachSeal(tgt, tgt.attachSeal)
			}
			c.outbound(v.send)
			if ucOpen(v.wait) || c.g.attachSealReads != 0 || slices.Contains(c.detached, ucNav(id)) != (mode != "matching") {
				t.Fatal("private proof attachment not released")
			}
			v = c.g.fromCommand(cmd, cmd.id, true)
			if mode != "matching" {
				if v.forward != nil || !strings.Contains(string(v.reply), "refused") || c.g.navTargets[id] != nil {
					t.Fatalf("unproven target admitted or marked touched: %+v", v)
				}
				return
			}
			if v.forward == nil || !c.g.sealedLocked(id) {
				t.Fatalf("confirmed error parent not attachable: %+v", v)
			}
			c.attach("FRESH", id, "")
			c.refused("FRESH", "Runtime.evaluate", refusedErrorPage)
			c.forwarded("FRESH", "Network.enable", nil)
		})
	}
}

func TestCreatorSealedTabTransport(t *testing.T) {
	for _, mode := range []string{"matched", "other-page", "unknown-context", "enable-error", "stop-error", "timeout", "executing", "revoked", "pending-page", "unreadable-page", "tab-changed", "prerender", "prerender-sibling", "pressure"} {
		t.Run(mode, func(t *testing.T) {
			c := ucNew(t)
			g := c.g
			c.page(ucOrdinary)
			failed := ucSeven + "failed-document"
			root := ucFrame(ucPage, "", ucErrorDoc, "://", "")
			root["unreachableUrl"] = failed
			c.frames[ucPage] = root
			c.feed(ucEvent(ucNav(ucPage), "Page.frameNavigated", map[string]any{"frame": root}))
			c.target(ucPage, "page", failed, nil)
			if !g.sealedLocked(ucPage) {
				t.Fatal("missing independently sealed page")
			}
			if mode == "executing" {
				c.frames[ucPage] = ucFrame(ucPage, "", failed, ucSevenOrig, "")
				c.frames[ucPage]["loaderId"] = "PROTECTED"
				c.feed(ucEvent(ucNav(ucPage), "Page.frameNavigated", map[string]any{"frame": c.frames[ucPage]}))
			}
			const tab, sid = "TAB", "TAB-SESSION"
			info := c.target(tab, "tab", failed, nil)
			if mode == "pending-page" || mode == "unreadable-page" {
				nt := g.navTargets[ucPage]
				c.holdFrame[ucPage] = true
				g.beginConfirmLocked(nt)
				c.outbound(g.confirmTargetLocked(nt))
			} else if mode == "pressure" {
				g.tryReserveBytes = func(int) *link.Reservation { return nil }
			}
			a := func(parent, child string, ti map[string]any) browserVerdict {
				return g.fromBrowser(ucEvent(parent, "Target.attachedToTarget", map[string]any{"sessionId": child, "targetInfo": ti, "waitingForDebugger": false}))
			}
			v := a("", sid, info)
			if v.forward != nil || len(v.page) != 0 || len(v.send) != 1 {
				t.Fatalf("unverified wrapper published or no private decision: %+v", v)
			}
			id, method, session, _ := ucFields(v.send[0])
			if mode == "executing" || mode == "pressure" {
				if method != "Target.detachFromTarget" || g.sealedTabs[sid] != nil {
					t.Fatal("executing protected page must not get a tab transport")
				}
				return
			}
			if session != sid || method != "Target.setAutoAttach" || g.sealedTabs[sid] == nil {
				t.Fatal("missing scoped probe")
			}
			c.refused(sid, "Runtime.evaluate", refusedTarget)
			if mode == "timeout" {
				g.expireSealedTab(g.sealedTabs[sid])
				if g.sealedTabs[sid] != nil {
					t.Fatal("timeout retained tab")
				}
				return
			}
			if mode == "enable-error" {
				c.feed(ucError(id, sid))
				if g.sealedTabs[sid] != nil {
					t.Fatal("failed enable retained tab")
				}
				return
			}
			if mode != "matched" {
				c.feed(ucReply(id, sid, map[string]any{}))
			}
			pageInfo := map[string]any{"targetId": ucPage, "type": "page", "browserContextId": "CTX", "url": failed}
			if mode == "other-page" {
				pageInfo["targetId"] = "DIFFERENT"
			}
			if mode == "unknown-context" {
				delete(pageInfo, "browserContextId")
			} else if mode == "prerender" {
				pageInfo["subtype"] = "prerender"
			}
			v = a(sid, "PRIVATE-CHILD", pageInfo)
			if v.forward != nil || len(v.page) != 0 {
				t.Fatal("private child published")
			}
			if mode == "other-page" || mode == "unknown-context" || mode == "prerender" {
				if g.sealedTabs[sid] != nil {
					t.Fatal("URL or tab context alone granted route")
				}
				return
			}
			if mode == "matched" {
				if len(v.send) != 0 {
					t.Fatal("probe finished before Chrome accepted it")
				}
				v = g.fromBrowser(ucReply(id, sid, map[string]any{}))
			}
			if len(v.send) != 1 {
				t.Fatal("missing private stop")
			}
			id, method, session, params := ucFields(v.send[0])
			if session != sid || method != "Target.setAutoAttach" || params["autoAttach"] != false {
				t.Fatalf("wrong stop: %s", v.send[0])
			}
			if mode == "prerender-sibling" {
				sibling := a(sid, "WARMUP-SESSION", map[string]any{"targetId": "WARMUP", "type": "page", "subtype": "prerender", "browserContextId": "CTX", "url": "https://www.example.test/search/warmup.html"})
				if sibling.forward != nil || len(sibling.page) != 0 || g.sealedTabs[sid] == nil || len(sibling.send) != 1 {
					t.Fatalf("an ordinary prerender beside the sealed page cut its tab: %+v", sibling)
				}
				_, detach, parent, dp := ucFields(sibling.send[0])
				if detach != "Target.detachFromTarget" || parent != sid || dp["sessionId"] != "WARMUP-SESSION" {
					t.Fatalf("prerender not hidden: %s", sibling.send[0])
				}
				if gone := c.feed(ucEvent(sid, "Target.detachedFromTarget", map[string]any{"sessionId": "WARMUP-SESSION", "targetId": "WARMUP"})); len(gone) != 0 {
					t.Fatalf("hidden prerender detach published: %v", gone)
				}
			}
			if mode == "stop-error" {
				c.feed(ucError(id, sid))
				if g.sealedTabs[sid] != nil {
					t.Fatal("failed stop retained tab")
				}
				return
			}
			if mode == "tab-changed" {
				c.target(tab, "tab", ucOrdinary, nil)
				c.target(tab, "tab", failed, nil)
				c.feed(ucReply(id, sid, map[string]any{}))
				if g.sealedTabs[sid] != nil {
					t.Fatal("reappearing tab hint revived old proof")
				}
				return
			}
			if hidden := c.feed(ucEvent(sid, "Target.detachedFromTarget", map[string]any{"sessionId": "PRIVATE-CHILD", "targetId": ucPage})); len(hidden) != 0 {
				t.Fatalf("private detach published: %v", hidden)
			}
			tabEvent := c.feed(ucReply(id, sid, map[string]any{}))
			if mode == "pending-page" || mode == "unreadable-page" {
				if len(tabEvent) != 0 {
					t.Fatal("tab published with pending page read")
				}
				c.frameErr[ucPage] = mode == "unreadable-page"
				tabEvent = c.releaseFrame(ucPage, root)
				if mode == "unreadable-page" {
					if len(tabEvent) != 0 || g.sealedTabs[sid] != nil {
						t.Fatal("unreadable sealed page published a tab")
					}
					return
				}
			}
			if len(tabEvent) != 1 || !strings.Contains(tabEvent[0], sid) || strings.Contains(tabEvent[0], "failed-document") || strings.Contains(tabEvent[0], "PRIVATE-CHILD") {
				t.Fatalf("not a redacted tab-only attach: %v", tabEvent)
			}
			if mode == "revoked" {
				c.feed(ucEvent(ucNav(ucPage), "Page.frameNavigated", map[string]any{"frame": ucFrame(ucPage, "", failed, ucSevenOrig, "")}))
				c.refused(sid, "Runtime.runIfWaitingForDebugger", refusedTarget)
				v = a(sid, "NEW", pageInfo)
				if v.forward != nil || len(v.page) != 0 {
					t.Fatal("stale tab proof published page")
				}
				return
			}
			v = a(sid, "UNREQUESTED", pageInfo)
			if v.forward != nil || len(v.page) != 0 || g.sessions["UNREQUESTED"] != nil {
				t.Fatal("published before client requested auto-attach")
			}
			c.refused(sid, "Browser.getVersion", refusedTarget)
			c.refused(sid, "Page.getFrameTree", refusedTarget)
			c.refused(sid, "Runtime.evaluate", refusedTarget)
			c.refused(sid, "Target.setAutoAttach", refusedTarget)
			cmd := c.command(sid, "Target.setAutoAttach", map[string]any{"autoAttach": true, "flatten": true, "waitForDebuggerOnStart": true, "filter": []any{map[string]any{}}})
			if v := g.fromCommand(cmd, cmd.id, true); v.forward == nil || v.reply != nil {
				t.Fatal("stock setup not forwarded")
			}
			reply := c.feed(ucReply(cmd.id, sid, map[string]any{}))
			if len(reply) != 1 || !strings.Contains(reply[0], `"result":{}`) {
				t.Fatal("no Chrome ACK")
			}
			cmd = c.command(sid, "Runtime.runIfWaitingForDebugger", nil)
			if g.fromCommand(cmd, cmd.id, true).forward == nil {
				t.Fatal("stock resume not forwarded")
			}
			reply = c.feed(ucReply(cmd.id, sid, map[string]any{"unexpected": "forbidden"}))
			if len(reply) != 1 || !strings.Contains(reply[0], "refused") || strings.Contains(reply[0], "forbidden") {
				t.Fatal("unexpected Chrome payload published")
			}
			if len(c.consoleEvent(sid)) != 0 {
				t.Fatal("tab content event published")
			}
			v = a(sid, "STOCK", pageInfo)
			pub := c.take(v)
			if len(pub) != 1 || !recoverySaw(pub, sid, "Target.attachedToTarget") || strings.Contains(pub[0], "failed-document") {
				t.Fatalf("missing real redacted stock page: %v", pub)
			}
			if g.sessions["STOCK"] == nil || g.sessions["STOCK"].parent != sid {
				t.Fatal("real sealed page attachment not delivered on its tab")
			}
			c.refused("STOCK", "Runtime.evaluate", refusedErrorPage)
			c.forwarded("STOCK", "DOM.enable", nil)
			other := map[string]any{"targetId": "OTHER-PAGE", "url": failed, "type": "page", "browserContextId": "CTX"}
			v = a(sid, "OTHER-SESSION", other)
			if v.forward != nil || len(v.page) != 0 || g.sessions["OTHER-SESSION"] != nil {
				t.Fatal("tab transported an unrelated page")
			}
			id, _ = c.send(sid, "Runtime.runIfWaitingForDebugger", nil)
			ordinary := ucOrdinary + "/stock"
			c.forwarded("STOCK", "Page.navigate", map[string]any{"url": ordinary})
			restored := ucFrame(ucPage, "", ordinary, ucOrigin, "")
			restored["loaderId"] = "RECOVERY"
			c.frames[ucPage] = restored
			c.feed(ucEvent(ucNav(ucPage), "Page.frameNavigated", map[string]any{"frame": restored}))
			c.target(ucPage, "page", ordinary, nil)
			if g.sealedLocked(ucPage) {
				t.Fatal("ordinary page still sealed after stock recovery")
			}
			transitionContext(c, ucNav(ucPage), 7, "STOCK-ORD", true, "")
			transitionContext(c, "STOCK", 7, "STOCK-ORD", true, "")
			transitionRead(c, "STOCK", "Runtime.evaluate", "STOCK-ORD", map[string]any{"expression": "document.title"})
			transitionRead(c, "STOCK", "Runtime.callFunctionOn", "STOCK-ORD", map[string]any{"executionContextId": 7, "functionDeclaration": "function(){return true}"})
			gone := c.feed(ucEvent("", "Target.detachedFromTarget", map[string]any{"sessionId": sid}))
			if g.sealedTabs[sid] != nil || !recoverySaw(gone, "", "Target.detachedFromTarget") {
				t.Fatalf("missing carrier teardown: %v", gone)
			}
			seen := false
			for _, raw := range gone {
				seen = seen || raw == string(refusal(id, sid, refusedTarget))
			}
			if !seen {
				t.Fatalf("unanswered carrier operation: %v", gone)
			}
		})
	}
}

func TestCreatorRecoveredBurst(t *testing.T) {
	for _, mode := range []string{"with-history", "failed-block", "ordinary-before-block", "real-commit", "event-only-recovery"} {
		t.Run(mode, func(t *testing.T) {
			c := ucNew(t)
			if mode == "with-history" {
				c.history[ucPage] = []map[string]any{{"id": 1, "url": ucSeven}, {"id": 2, "url": ucOrdinary}}
			}
			c.page(ucOrdinary)
			failed := ucSeven + "denied"
			nav := ucNav(ucPage)
			if mode != "real-commit" {
				v := c.g.fromBrowser(ucEvent(nav, "Fetch.requestPaused", map[string]any{"requestId": "FAIL", "frameId": ucPage, "resourceType": "Document", "request": map[string]any{"url": failed}}))
				if len(v.send) == 0 {
					t.Fatal("failed request was not intercepted")
				}
				for _, msg := range v.send {
					id, m, s, _ := ucFields(msg)
					if m == "Fetch.failRequest" {
						if mode == "failed-block" {
							c.feed(ucError(id, s))
						} else {
							c.feed(ucReply(id, s, map[string]any{}))
						}
					} else {
						c.outbound([][]byte{msg})
					}
				}
			} else {
				c.feed(ucEvent(nav, "Page.frameNavigated", map[string]any{"frame": ucFrame(ucPage, "", failed, ucSevenOrig, "")}))
			}
			f := ucFrame(ucPage, "", ucErrorDoc, "://", "")
			f["unreachableUrl"] = failed
			c.frames[ucPage] = f
			c.feed(ucEvent(nav, "Page.frameNavigated", map[string]any{"frame": f}))
			c.target(ucPage, "page", failed, nil)
			c.attach("B", ucPage, "")
			ev := ucEvent("B", "Log.entryAdded", map[string]any{"entry": map[string]any{"text": "buffered"}})
			if got := c.feed(ev); len(got) != 0 {
				t.Fatal("sealed burst published")
			}
			ord := ucOrdinary + "/recover"
			c.frames[ucPage] = ucFrame(ucPage, "", ord, ucOrigin, "")
			if mode != "event-only-recovery" {
				c.frames[ucPage]["loaderId"] = "L-ordinary"
			}
			c.feed(ucEvent(nav, "Page.frameNavigated", map[string]any{"frame": c.frames[ucPage]}))
			c.target(ucPage, "page", ord, nil)
			c.feed(ucEvent("B", "Page.frameNavigated", map[string]any{"frame": c.frames[ucPage]}))
			out := c.feed(ev)
			if len(out) != 1 || !recoverySaw(out, "B", "Log.entryAdded") {
				t.Fatalf("recovery event %s: %v", mode, out)
			}
			if mode == "event-only-recovery" {
				c.refused("B", "Runtime.evaluate", refusedHistory)
				return
			}
			transitionContext(c, nav, 11, "ORD-B", true, "")
			transitionContext(c, "B", 11, "ORD-B", true, "")
			transitionRead(c, "B", "Runtime.evaluate", "ORD-B", map[string]any{"expression": "document.title"})
		})
	}
}

func TestCreatorRecoveryDiscovery(t *testing.T) {
	for _, mode := range []string{"current", "context-cleared", "new-document", "expired", "pressure", "locked-before-write"} {
		t.Run(mode, func(t *testing.T) {
			c := ucNew(t)
			nav := ucNav(ucPage)
			const sid = "RECOVER"
			failed, ord := ucSeven+"blocked", ucOrdinary+"/recover"
			start := "data:text/html,ordinary"
			c.frames[ucPage] = ucFrame(ucPage, "", start, "://", "")
			c.page(start)
			emit := func(s, m string, p map[string]any) { c.feed(ucEvent(s, m, p)) }
			frame := func(s string, f map[string]any) { emit(s, "Page.frameNavigated", map[string]any{"frame": f}) }
			begin := func(url, loader string) {
				emit(nav, "Page.frameStartedNavigating", map[string]any{"frameId": ucPage, "url": url, "loaderId": loader, "navigationType": "differentDocument"})
			}
			begin(failed, "FAIL")
			emit(nav, "Fetch.requestPaused", map[string]any{"requestId": "BLOCK", "frameId": ucPage, "resourceType": "Document", "request": map[string]any{"url": failed}})
			f := ucFrame(ucPage, "", ucErrorDoc, "://", "")
			f["loaderId"], f["unreachableUrl"] = "FAIL", failed
			c.frames[ucPage] = f
			frame(nav, f)
			c.target(ucPage, "page", failed, nil)
			c.attach(sid, ucPage, "")
			for _, dom := range []string{"Page", "Network", "Runtime", "Log", "DOM", "CSS", "Audits"} {
				c.forwarded(sid, dom+".enable", nil)
			}
			emit(nav, "Page.documentOpened", map[string]any{"frame": f})
			emit(sid, "Page.documentOpened", map[string]any{"frame": f})
			emit(sid, "DOM.documentUpdated", map[string]any{})
			if len(c.g.recoverySignals) != 0 {
				t.Fatal("sealed replay must not be retained")
			}
			c.forwarded(sid, "Page.navigate", map[string]any{"url": ord})
			mark := len(c.client)
			begin(ord, "ORD")
			emit(sid, "Network.requestWillBeSent", map[string]any{"requestId": "ORD", "loaderId": "ORD", "frameId": ucPage, "type": "Document", "request": map[string]any{"url": ord}})
			f = ucFrame(ucPage, "", ord, ucOrigin, "")
			f["loaderId"] = "ORD"
			c.frames[ucPage] = f
			frame(nav, f)
			frame(sid, f)
			ctx := map[string]any{"context": map[string]any{"id": 99, "uniqueId": "ORD99", "origin": ucOrigin, "auxData": map[string]any{"frameId": ucPage, "type": "default", "isDefault": true}}}
			held := 2
			if mode == "pressure" {
				held = 0
				c.g.tryReserveBytes = func(int) *link.Reservation { return nil }
			}
			emit(nav, "Runtime.executionContextCreated", ctx)
			emit(sid, "Runtime.executionContextCreated", ctx)
			emit(sid, "DOM.documentUpdated", map[string]any{})
			emit(sid, "Log.entryAdded", map[string]any{"entry": map[string]any{"text": "not-for-replay"}})
			if len(c.g.recoverySignals) != held || recoverySaw(c.client[mark:], sid, "Runtime.executionContextCreated") || recoverySaw(c.client[mark:], sid, "DOM.documentUpdated") {
				t.Fatal("must hold only two recovery signals pending independent target discovery")
			}
			switch mode {
			case "locked-before-write":
				c.checkRecoveryWriteLock(sid, ord)
				return
			case "context-cleared":
				emit(sid, "Runtime.executionContextsCleared", map[string]any{})
			case "new-document":
				begin(ucOrdinary+"/different", "DIFFERENT")
			case "expired":
				for _, h := range slices.Clone(c.g.recoverySignals) {
					c.g.expireRecoverySignal(h)
				}
			}
			c.target(ucPage, "page", ord, nil)
			if len(c.g.recoverySignals) != 0 {
				t.Fatal("recovery signals not settled")
			}
			if recoverySaw(c.client[mark:], sid, "Runtime.executionContextCreated") != (mode == "current") || recoverySaw(c.client[mark:], sid, "DOM.documentUpdated") != (mode == "current" || mode == "context-cleared") || recoverySaw(c.client[mark:], sid, "Log.entryAdded") {
				t.Fatal("wrong recovery publication after " + mode)
			}
			if mode != "current" {
				return
			}
			emit(sid, "CSS.styleSheetAdded", map[string]any{"header": map[string]any{"styleSheetId": "O", "frameId": ucPage, "sourceURL": ord, "origin": "regular", "isInline": true}})
			emit(sid, "Log.entryAdded", map[string]any{"entry": map[string]any{"url": ord, "text": "ordinary"}})
			emit(sid, "Audits.issueAdded", map[string]any{"issue": map[string]any{"code": "ContentSecurityPolicyIssue", "details": map[string]any{"contentSecurityPolicyIssueDetails": map[string]any{"blockedURL": "https://recover.invalid/"}}}})
			for _, m := range []string{"Runtime.executionContextCreated", "DOM.documentUpdated", "CSS.styleSheetAdded", "Log.entryAdded", "Audits.issueAdded", "Network.requestWillBeSent", "Page.frameNavigated"} {
				if !recoverySaw(c.client[mark:], sid, m) {
					t.Error("missing ordinary recovery witness " + m)
				}
			}
			transitionRead(c, sid, "Runtime.evaluate", "ORD99", map[string]any{"expression": "document.title"})
		})
	}
}

type recoveryWriteStream struct {
	relayStream
	writes int
}

func (s *recoveryWriteStream) Write(p []byte) (int, error) { s.writes++; return len(p), nil }
func (s *recoveryWriteStream) ReserveAllocation(n int, _ bool) *link.Reservation {
	return link.ReserveLocal(n)
}

func (c *ucChrome) checkRecoveryWriteLock(sid, ord string) {
	c.t.Helper()
	g := c.g
	info := c.infos[ucPage]
	info["url"] = ord
	v := g.fromBrowser(ucEvent("RELAY", "Target.targetInfoChanged", map[string]any{"targetInfo": info}))
	defer releaseReservations(v.releases)
	var signals [][]byte
	var methods []string
	for _, raw := range v.page {
		_, method, s, _ := ucFields(raw)
		if s == sid {
			signals = append(signals, raw)
			methods = append(methods, method)
		}
	}
	if len(g.recoverySignals) != 0 || !slices.Equal(methods, []string{"Runtime.executionContextCreated", "DOM.documentUpdated"}) {
		c.t.Fatalf("expected two released recovery notifications in order, got %v", methods)
	}
	stream := &recoveryWriteStream{}
	rl := &relay{s: stream, g: g}
	if err := rl.writePage(signals[0]); err != nil {
		c.t.Fatal(err)
	}
	if stream.writes != 1 {
		c.t.Fatal("ordinary recovery notification did not reach the wire")
	}
	c.feed(ucEvent(ucNav(ucPage), "Fetch.requestPaused", map[string]any{"frameId": ucPage, "resourceType": "Document", "requestId": "NEXT", "request": map[string]any{"url": ucSeven + "other"}}))
	if !g.lockedContentEventsLocked(sid) || g.errorPageSessionLocked(sid) || g.sessionRefusedLocked(sid) {
		c.t.Fatal("expected an independent history lock on the same live ordinary session")
	}
	if err := rl.writePage(signals[1]); err != nil {
		c.t.Fatal(err)
	}
	if stream.writes != 1 {
		c.t.Fatal("writePage sent a retained recovery signal after the history lock engaged")
	}
}

func TestCreatorSubscriptionOrders(t *testing.T) {
	for _, order := range []string{"private-first", "client-first", "late-discovery", "late-stop", "pending-confirm", "pending-hint", "failed-read"} {
		t.Run(order, func(t *testing.T) {
			c := ucNew(t)
			nav := ucNav(ucPage)
			const client = "RECOVERED"
			start, failed, ordinary := "data:text/html,ordinary", ucSeven+"blocked", ucOrdinary+"/recover"
			c.frames[ucPage] = ucFrame(ucPage, "", start, "://", "")
			c.page(start)
			emit := func(s, m string, p map[string]any) { c.feed(ucEvent(s, m, p)) }
			frame := func(s string, f map[string]any) { emit(s, "Page.frameNavigated", map[string]any{"frame": f}) }
			begin := func(url, loader string) {
				emit(nav, "Page.frameStartedNavigating", map[string]any{"frameId": ucPage, "url": url, "loaderId": loader, "navigationType": "differentDocument"})
			}
			stop := func() { emit(nav, "Page.frameStoppedLoading", map[string]any{"frameId": ucPage}) }
			begin(failed, "FAIL")
			emit(nav, "Fetch.requestPaused", map[string]any{"requestId": "DENIED", "frameId": ucPage, "resourceType": "Document", "request": map[string]any{"url": failed}})
			root := ucFrame(ucPage, "", ucErrorDoc, "://", "")
			root["loaderId"], root["unreachableUrl"] = "FAIL", failed
			c.frames[ucPage] = root
			frame(nav, root)
			c.target(ucPage, "page", failed, nil)
			stop()
			c.attach(client, ucPage, "")
			for _, domain := range []string{"Page", "Network", "Runtime", "DOM", "CSS", "Log", "Audits"} {
				c.forwarded(client, domain+".enable", nil)
			}
			context := func(origin, uid string) map[string]any {
				return map[string]any{"context": map[string]any{"id": 99, "uniqueId": uid, "origin": origin, "auxData": map[string]any{"frameId": ucPage, "type": "default", "isDefault": true}}}
			}
			content := func(url, origin, tag string) {
				emit(client, "Runtime.executionContextCreated", context(origin, tag))
				emit(client, "DOM.documentUpdated", map[string]any{})
				emit(client, "CSS.styleSheetAdded", map[string]any{"header": map[string]any{"frameId": ucPage, "styleSheetId": tag, "sourceURL": url, "origin": "regular", "isInline": true}})
				emit(client, "Log.entryAdded", map[string]any{"entry": map[string]any{"source": "security", "text": tag, "url": url}})
				emit(client, "Audits.issueAdded", map[string]any{"issue": map[string]any{"code": "ContentSecurityPolicyIssue", "details": map[string]any{"contentSecurityPolicyIssueDetails": map[string]any{"blockedURL": "https://" + tag + ".invalid", "sourceCodeLocation": map[string]any{"url": url}, "frameAncestor": map[string]any{"frameId": ucPage}}}}})
			}
			methods := []string{"Runtime.executionContextCreated", "DOM.documentUpdated", "CSS.styleSheetAdded", "Log.entryAdded", "Audits.issueAdded"}
			counts := func(mark int) map[string]int {
				r := map[string]int{}
				for _, raw := range c.client[mark:] {
					_, m, s, _ := ucFields([]byte(raw))
					if s == client {
						r[m]++
					}
				}
				return r
			}
			mark := len(c.client)
			content(ucErrorDoc, "://", "sealed")
			sealed := counts(mark)
			for _, m := range methods {
				if sealed[m] != 0 {
					t.Errorf("sealed %s published", m)
				}
			}
			c.forwarded(client, "Page.navigate", map[string]any{"url": ordinary})
			mark = len(c.client)
			if order == "late-stop" {
				begin(ordinary, "")
			} else {
				begin(ordinary, "ORD")
			}
			emit(client, "Network.requestWillBeSent", map[string]any{"requestId": "ORD", "loaderId": "ORD", "frameId": ucPage, "type": "Document", "request": map[string]any{"url": ordinary}})
			root = ucFrame(ucPage, "", ordinary, ucOrigin, "")
			root["loaderId"] = "ORD"
			c.frames[ucPage] = root
			private := func() { frame(nav, root); emit(nav, "Runtime.executionContextCreated", context(ucOrigin, "ordinary")) }
			public := func() { frame(client, root); content(ordinary, ucOrigin, "ordinary") }
			discover := func() { c.target(ucPage, "page", ordinary, nil) }
			switch order {
			case "pending-confirm", "pending-hint", "failed-read":
				c.holdFrame[ucPage] = true
				frame(nav, root)
				frame(ucClient, root)
				frame(client, root)
				discover()
				check := c.g.navTargets[ucPage].confirm
				if check == nil || check.done {
					t.Fatal("expected outstanding independent confirmation")
				}
				check.targetHint = order != "pending-confirm"
				content(ordinary, ucOrigin, "ordinary")
				for _, m := range methods {
					if counts(mark)[m] != 0 {
						t.Fatalf("%s published before private context", m)
					}
				}
				emit(nav, "Runtime.executionContextCreated", context(ucOrigin, "ordinary"))
				for _, m := range methods {
					if (counts(mark)[m] == 1) != (order == "pending-confirm" && m != "Log.entryAdded" && m != "CSS.styleSheetAdded") {
						t.Errorf("wrong pending publication for %s", m)
					}
				}
				stop()
				if order == "failed-read" {
					c.frameErr[ucPage] = true
				}
				c.releaseFrame(ucPage, root)
				if order == "failed-read" {
					for _, m := range methods {
						if counts(mark)[m] != 0 {
							t.Errorf("failed read published %s", m)
						}
					}
					return
				}
			case "private-first":
				discover()
				private()
				public()
				stop()
			case "client-first":
				discover()
				public()
				private()
				stop()
			case "late-discovery":
				private()
				public()
				discover()
				stop()
			case "late-stop":
				discover()
				private()
				public()
				stop()
			}
			out := counts(mark)
			for _, m := range slices.Concat(methods, []string{"Network.requestWillBeSent", "Page.frameNavigated"}) {
				if out[m] != 1 {
					t.Errorf("ordinary %s: got %d, want one", m, out[m])
				}
			}
			transitionRead(c, client, "Runtime.evaluate", "ordinary", map[string]any{"expression": "document.title"})
		})
	}
}

func recoverySaw(messages []string, sid, method string) bool {
	for _, s := range messages {
		_, m, id, _ := ucFields([]byte(s))
		if id == sid && m == method {
			return true
		}
	}
	return false
}

func TestCreatorSharedDelivery(t *testing.T) {
	c := ucNew(t)
	c.page(ucOrdinary)
	g := c.g
	s := ucClient
	before := ucEvent(s, "Page.domContentEventFired", map[string]any{"timestamp": 1})
	after := ucEvent(s, "Network.loadingFinished", map[string]any{"requestId": "req"})
	var sent, detached []string
	g.flushAsync = func(send, page [][]byte) {
		if g.deliveryMu.TryLock() {
			g.deliveryMu.Unlock()
			t.Error("publication escaped delivery order")
		}
		for _, b := range send {
			_, method, _, p := ucFields(b)
			sid, _ := p["sessionId"].(string)
			if method != "Target.detachFromTarget" {
				t.Fatalf("unexpected expiry send %s", method)
			}
			detached = append(detached, sid)
		}
		for _, b := range page {
			sent = append(sent, string(b))
		}
	}
	k := requestKey{s, "req"}
	q := &recordedQueue{timer: time.AfterFunc(time.Hour, func() {}), events: []*heldRecorded{{full: after, method: "Network.loadingFinished"}}}
	fc := &frameCompletion{timer: time.AfterFunc(time.Hour, func() {}), events: []*heldFrameAttach{{data: before}}}
	g.heldRecorded = map[requestKey]*recordedQueue{k: q}
	g.heldRecordedCount = 1
	g.frameCompletions = map[string]*frameCompletion{s: fc}
	g.expireRootCompletion(s, fc)
	g.expireRecorded(k, q)
	if !slices.Equal(sent, []string{string(before), string(after)}) {
		t.Fatalf("deadline order %v", sent)
	}
	p := &attachSealRead{ready: make(chan struct{}), session: "PRIVATE", timer: time.NewTimer(time.Hour)}
	tgt := &target{id: "PAGE", attachSeal: p}
	g.attachSealReads++
	g.expireAttachSeal(tgt, p)
	tab := &sealedTab{tab: &target{id: "TAB"}, page: tgt, sid: "CARRIER", timer: time.NewTimer(time.Hour)}
	g.sealedTabs = map[string]*sealedTab{tab.sid: tab}
	g.expireSealedTab(tab)
	if !slices.Equal(detached, []string{p.session, tab.sid}) {
		t.Fatalf("missing ordered expiry detaches: %v", detached)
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
