package cdp

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

const (
	brSevenIF = "SEVEN-IF"
	brVault   = "https://vault.sliccy.ai"
)

func brSetup(t *testing.T) *ucChrome {
	t.Helper()
	c := ucNew(t)
	c.g.flushAsync = func(send, page [][]byte) { c.take(browserVerdict{send: send, page: page}) }
	c.page(ucOrdinary)
	c.target(brSevenIF, "iframe", ucSeven, map[string]any{"parentFrameId": ucPage})
	if !c.g.targets[brSevenIF].protected {
		t.Fatal("the protected sibling was not protected")
	}
	return c
}

func (c *ucChrome) brContext(session, frame string, origin any) []string {
	ctx := map[string]any{"id": 77, "uniqueId": "U-" + frame, "name": "", "auxData": map[string]any{"frameId": frame, "isDefault": true}}
	if origin != nil {
		ctx["origin"] = origin
	}
	return c.feed(ucEvent(session, "Runtime.executionContextCreated", map[string]any{"context": ctx}))
}

func brReads(send [][]byte, target string) int {
	n := 0
	for _, raw := range send {
		if _, m, s, p := ucFields(raw); m == "Target.attachToTarget" && s == "RELAY" && p["targetId"] == target {
			n++
		}
	}
	return n
}

func (c *ucChrome) brBlank(id string) map[string]any {
	return c.target(id, "iframe", "about:blank", map[string]any{"parentFrameId": ucPage})
}

func (c *ucChrome) brSettle(t *testing.T, id, verdict string) {
	t.Helper()
	tree := map[string]any{"id": id, "parentId": ucPage, "loaderId": "L-READ", "url": "about:blank", "securityOrigin": ucOrigin}
	if tg := c.g.targets[id]; tg != nil && tg.document != "" {
		tree["loaderId"] = tg.document
	}
	switch verdict {
	case "seven":
		tree["securityOrigin"] = ucSevenOrig
	case "vault":
		tree["securityOrigin"] = brVault
	case "opaque", "opaque-tree-seven-context":
		tree["securityOrigin"] = "://"
	case "frame-error":
		c.frameErr[id] = true
	}
	if c.heldFrame[id] != nil {
		c.releaseFrame(id, tree)
	} else if c.frames[id] == nil {
		c.frames[id] = ucFrame(id, ucPage, "about:blank", ucOrigin, "")
		c.frames[id]["loaderId"] = "L0"
	}
	switch verdict {
	case "ordinary":
		c.brContext(c.brReader(id), id, ucOrigin)
	case "opaque":
		c.brContext(c.brReader(id), id, "null")
	case "opaque-tree-seven-context":
		c.brContext(c.brReader(id), "OTHER", ucOrigin)
		c.brContext(c.brReader(id), id, ucSevenOrig)
	case "missing-origin":
		c.brContext(c.brReader(id), id, nil)
	case "timeout":
		if p := c.g.targets[id].originProbe; p != nil {
			c.g.expireIframeOrigin(c.g.targets[id], p)
		}
	}
}

func brClass(verdict string) string {
	switch verdict {
	case "seven", "vault", "opaque-tree-seven-context":
		return "protected"
	case "ordinary", "opaque":
		return "ordinary"
	}
	return "sealed"
}

func (c *ucChrome) brRefusedOrMissing(session, method string) {
	c.t.Helper()
	if _, out := c.send(session, method, map[string]any{"expression": "document.cookie"}); strings.HasPrefix(out, "forward ") || method != "Runtime.runIfWaitingForDebugger" && !strings.Contains(out, "error") {
		c.t.Fatalf("%s on %s was admitted: %s", method, session, out)
	}
}

func TestBlankReadWindow(t *testing.T) {
	for _, announce := range []string{"blank", "empty-then-blank"} {
		t.Run(announce, func(t *testing.T) { brWindow(t, announce) })
	}
}

func brWindow(t *testing.T, announce string) {
	for _, verdict := range []string{"seven", "vault", "opaque-tree-seven-context", "ordinary", "opaque", "frame-error", "missing-origin", "timeout"} {
		t.Run(verdict, func(t *testing.T) {
			c := brSetup(t)
			c.holdFrame["IF"] = true
			var info map[string]any
			if announce == "blank" {
				info = c.brBlank("IF")
			} else {
				info = c.target("IF", "iframe", "", map[string]any{"parentFrameId": ucPage})
				if c.heldFrame["IF"] != nil {
					t.Fatal("an empty URL started an own-origin read")
				}
				info["url"] = "about:blank"
				c.feed(ucEvent("RELAY", "Target.targetInfoChanged", map[string]any{"targetInfo": info}))
			}
			if c.heldFrame["IF"] == nil || c.g.targets["IF"].originProbe == nil {
				t.Fatal("a blank iframe with an ordinary parent and no opener was not read before publication")
			}
			c.client = nil
			discovery := ucEvent("", "Target.targetCreated", map[string]any{"targetInfo": info})
			c.feed(discovery)
			lookup := c.command("", "Target.getTargetInfo", map[string]any{"targetId": "IF"})
			attach := c.command("", "Target.attachToTarget", map[string]any{"targetId": "IF", "flatten": true})
			lookupWait, attachWait := c.g.commandWait(lookup), c.g.commandWait(attach)
			if !ucOpen(lookupWait) || !ucOpen(attachWait) {
				t.Fatal("lookup or attach did not wait for the own-origin read")
			}
			c.feed(ucEvent(ucClient, "Target.attachedToTarget", map[string]any{"sessionId": "AUTO-IF", "waitingForDebugger": true, "targetInfo": info}))
			if len(c.client) != 0 || c.g.held["AUTO-IF"] == nil {
				t.Fatalf("discovery or auto-attach published during the read: %q", c.client)
			}
			c.brRefusedOrMissing("AUTO-IF", "Runtime.evaluate")
			c.brRefusedOrMissing("AUTO-IF", "Runtime.runIfWaitingForDebugger")
			c.brSettle(t, "IF", verdict)
			if ucOpen(lookupWait) || ucOpen(attachWait) || c.g.targets["IF"].originProbe != nil {
				t.Fatal("the read did not settle")
			}
			class := brClass(verdict)
			if c.g.targets["IF"].protected != (class == "protected") {
				t.Fatalf("protected=%t for %s", c.g.targets["IF"].protected, verdict)
			}
			lv, av := c.g.fromCommand(lookup, lookup.id, true), c.g.fromCommand(attach, attach.id, true)
			c.outbound(av.send)
			if class == "ordinary" {
				if c.attachedSeen("AUTO-IF") == "" || !slices.Contains(c.client, string(discovery)) {
					t.Fatalf("an ordinary blank child was not published: %q", c.client)
				}
				if lv.forward == nil || av.forward == nil || brReads(av.send, "IF") != 0 {
					t.Fatal("an ordinary blank child was not attachable without another read")
				}
				c.forwarded("AUTO-IF", "Runtime.evaluate", map[string]any{"expression": "1"})
				return
			}
			if c.attachedSeen("AUTO-IF") != "" || !slices.Contains(c.detached, "AUTO-IF") || !c.g.sessionRefusedLocked("AUTO-IF") || slices.Contains(c.client, string(discovery)) {
				t.Fatalf("a %s blank child was published: %q", class, c.client)
			}
			if string(lv.reply) != string(missingTarget(lookup.id, "")) {
				t.Fatalf("lookup: %s", lv.reply)
			}
			if !c.g.listingHiddenLocked(targetInfo{TargetID: "IF", Type: "iframe", URL: "about:blank"}) {
				t.Fatal("listed")
			}
			if class == "protected" {
				if string(av.reply) != string(refusal(attach.id, "", refusedTarget)) {
					t.Fatalf("attach: %s", av.reply)
				}
				return
			}
			if av.wait != nil {
				if p := c.g.targets["IF"].originProbe; p != nil {
					c.g.expireIframeOrigin(c.g.targets["IF"], p)
				}
				if ucOpen(av.wait) {
					t.Fatal("retry still waiting")
				}
				av = c.g.fromCommand(attach, attach.id, true)
			}
			if av.forward != nil || string(av.reply) != string(refusal(attach.id, "", refusedSealed)) {
				t.Fatalf("sealed attach: %+v", av)
			}
		})
	}
}

func TestBlankReadOpenSession(t *testing.T) {
	for _, verdict := range []string{"ordinary", "seven", "timeout"} {
		t.Run(verdict, func(t *testing.T) {
			c := brSetup(t)
			info := c.target("IF", "iframe", "", map[string]any{"parentFrameId": ucPage})
			id, out := c.send("", "Target.attachToTarget", map[string]any{"targetId": "IF", "flatten": true})
			if !strings.HasPrefix(out, "forward ") {
				t.Fatalf("explicit attach at an empty URL: %s", out)
			}
			c.attach("S-IF", "IF", "")
			c.feed(ucReply(id, "", map[string]any{"sessionId": "S-IF"}))
			c.forwarded("S-IF", "Runtime.enable", nil)
			c.holdFrame["IF"] = true
			info["url"] = "about:blank"
			c.feed(ucEvent("RELAY", "Target.targetInfoChanged", map[string]any{"targetInfo": info}))
			if c.heldFrame["IF"] == nil {
				t.Fatal("a blank URL on an open session did not start an own-origin read")
			}
			c.brRefusedOrMissing("S-IF", "Runtime.evaluate")
			if verdict == "ordinary" {
				c.releaseFrame("IF", ucFrame("IF", ucPage, "about:blank", ucOrigin, ""))
			}
			c.client = nil
			if got := c.consoleEvent("S-IF"); len(got) != 0 {
				t.Fatalf("an event from a blank document under read was published: %q", got)
			}
			c.brSettle(t, "IF", verdict)
			switch brClass(verdict) {
			case "ordinary":
				c.forwarded("S-IF", "Runtime.evaluate", map[string]any{"expression": "1"})
			default:
				if !slices.Contains(c.detached, "S-IF") || !c.g.sessionRefusedLocked("S-IF") {
					t.Fatal("the open session survived a protected or failed read")
				}
				c.brRefusedOrMissing("S-IF", "Runtime.evaluate")
			}
		})
	}
}

func (c *ucChrome) brOrdinaryChild(t *testing.T, id string) {
	t.Helper()
	c.brBlank(id)
	c.brSettle(t, id, "ordinary")
	if tg := c.g.targets[id]; !tg.originChecked || tg.originUnreadable || tg.protected {
		t.Fatal("ordinary read did not settle")
	}
}

func (c *ucChrome) brAutoAttach(t *testing.T, session, id string) {
	t.Helper()
	c.feed(ucEvent(ucClient, "Target.attachedToTarget", map[string]any{"sessionId": session, "waitingForDebugger": false, "targetInfo": c.infos[id]}))
}

func (c *ucChrome) brWatched(t *testing.T, session, id string) {
	t.Helper()
	c.brAutoAttach(t, session, id)
	if c.attachedSeen(session) == "" || !c.g.blankWatchedLocked(c.g.targets[id]) {
		t.Fatal("ordinary blank child not published and watched")
	}
}

func TestBlankReadPerDocument(t *testing.T) {
	for _, row := range []struct{ name, session, method string }{{"new-loader/private", "NAV", "Page.frameNavigated"}, {"new-loader/client", "CLIENT", "Page.frameNavigated"}, {"document-open", "NAV", "Page.documentOpened"}} {
		t.Run(row.name, func(t *testing.T) {
			c := brSetup(t)
			c.brOrdinaryChild(t, "IF")
			c.brWatched(t, "AUTO-IF", "IF")
			c.forwarded("AUTO-IF", "Page.enable", nil)
			c.holdFrame["IF"] = true
			session := ucNav("IF")
			if row.session == "CLIENT" {
				session = "AUTO-IF"
			}
			frame := ucFrame("IF", ucPage, "about:blank", "://", "")
			frame["loaderId"] = "L-NEXT"
			c.feed(ucEvent(session, row.method, map[string]any{"frame": frame, "type": "Navigation"}))
			if c.heldFrame["IF"] == nil || c.g.targets["IF"].originProbe == nil {
				t.Fatal("a new document in the blank child was not read again")
			}
			c.brRefusedOrMissing("AUTO-IF", "Runtime.evaluate")
			c.brSettle(t, "IF", "seven")
			if !c.g.targets["IF"].protected || !slices.Contains(c.detached, "AUTO-IF") {
				t.Fatal("the new protected document was not concealed")
			}
		})
	}
	for _, verdict := range []string{"seven", "ordinary"} {
		t.Run("unwatched-attach/"+verdict, func(t *testing.T) {
			c := brSetup(t)
			c.brOrdinaryChild(t, "IF")
			w := c.g.targets["IF"].originWitness
			if w == nil {
				t.Fatal("missing observer")
			}
			c.feed(ucEvent("RELAY", "Target.detachedFromTarget", map[string]any{"sessionId": w.session}))
			if c.g.blankWatchedLocked(c.g.targets["IF"]) {
				t.Fatal("lost observer retained")
			}
			c.holdFrame["IF"] = true
			cmd := c.command("", "Target.attachToTarget", map[string]any{"targetId": "IF", "flatten": true})
			v := c.g.fromCommand(cmd, cmd.id, true)
			if v.forward != nil || !ucOpen(v.wait) || brReads(v.send, "IF") != 1 {
				t.Fatalf("an attach after an unwatched interval did not wait for a new read: %+v", v)
			}
			c.outbound(v.send)
			c.brSettle(t, "IF", verdict)
			if ucOpen(v.wait) {
				t.Fatal("attach still waiting")
			}
			after := c.g.fromCommand(cmd, cmd.id, true)
			if brReads(after.send, "IF") != 0 {
				t.Fatal("the settled attach started another read")
			}
			if verdict == "seven" {
				if string(after.reply) != string(refusal(cmd.id, "", refusedTarget)) {
					t.Fatalf("stale ordinary verdict admitted: %+v", after)
				}
				return
			}
			if after.forward == nil {
				t.Fatalf("ordinary re-read refused: %s", after.reply)
			}
		})
	}
	t.Run("sealed-until-read", func(t *testing.T) {
		c := brSetup(t)
		c.frameErr["IF"] = true
		c.brBlank("IF")
		if !c.g.targets["IF"].originUnreadable {
			t.Fatal("a failed read did not seal")
		}
		c.frameErr["IF"] = false
		c.frames["IF"] = map[string]any{"id": "IF", "parentId": ucPage, "loaderId": "L-NEXT", "url": "about:blank", "securityOrigin": ucOrigin}
		cmd := c.command("", "Target.attachToTarget", map[string]any{"targetId": "IF", "flatten": true})
		v := c.g.fromCommand(cmd, cmd.id, true)
		if v.forward != nil || !ucOpen(v.wait) || brReads(v.send, "IF") != 1 {
			t.Fatalf("attach to a sealed blank did not read again: %+v", v)
		}
		c.outbound(v.send)
		if !c.g.targets["IF"].originUnreadable {
			t.Fatal("the seal lifted before the read succeeded")
		}
		c.brContext(c.brReader("IF"), "IF", ucOrigin)
		if c.g.targets["IF"].originUnreadable || ucOpen(v.wait) {
			t.Fatal("a successful read did not lift the seal")
		}
		if after := c.g.fromCommand(cmd, cmd.id, true); after.forward == nil {
			t.Fatalf("attach after a successful read: %s", after.reply)
		}
	})
	t.Run("sealed-new-auto-attach", func(t *testing.T) {
		c := brSetup(t)
		c.frameErr["IF"] = true
		c.brBlank("IF")
		c.frameErr["IF"] = false
		c.holdFrame["IF"] = true
		c.client = nil
		c.brAutoAttach(t, "AUTO-IF", "IF")
		if c.g.held["AUTO-IF"] == nil || c.heldFrame["IF"] == nil || len(c.client) != 0 {
			t.Fatalf("an auto-attach to a sealed blank was not held for a new read: %q", c.client)
		}
		c.brSettle(t, "IF", "ordinary")
		if c.attachedSeen("AUTO-IF") == "" || c.g.sessionRefusedLocked("AUTO-IF") {
			t.Fatal("a successful new read did not publish the attachment")
		}
	})
	t.Run("watched-attach-no-reread", func(t *testing.T) {
		c := brSetup(t)
		c.brOrdinaryChild(t, "IF")
		c.brWatched(t, "AUTO-IF", "IF")
		v := c.g.fromCommand(c.command("", "Target.attachToTarget", map[string]any{"targetId": "IF", "flatten": true}), c.next, true)
		if v.forward == nil || v.wait != nil || brReads(v.send, "IF") != 0 {
			t.Fatalf("a watched blank child was read again: %+v", v)
		}
	})
}

func TestBlankReadSrcdoc(t *testing.T) {
	t.Run("ordinary-parent", func(t *testing.T) {
		c := brSetup(t)
		c.client = nil
		before := c.frameReads
		info := c.target("IF", "iframe", "about:srcdoc", map[string]any{"parentFrameId": ucPage})
		if c.g.targets["IF"].originProbe != nil || c.frameReads != before {
			t.Fatal("srcdoc with an ordinary parent was read")
		}
		ev := ucEvent("", "Target.targetCreated", map[string]any{"targetInfo": info})
		if got := c.feed(ev); len(got) != 1 {
			t.Fatalf("srcdoc discovery: %q", got)
		}
		c.forwarded("", "Target.attachToTarget", map[string]any{"targetId": "IF", "flatten": true})
	})
	for _, creator := range []string{"protected-opener", "protected-local-creator"} {
		t.Run(creator, func(t *testing.T) {
			c := brSetup(t)
			extra := map[string]any{"parentFrameId": ucPage, "openerId": brSevenIF}
			if creator == "protected-local-creator" {
				c.feed(ucEvent(ucNav(ucPage), "Page.frameNavigated", map[string]any{"frame": ucFrame("LOCAL", ucPage, ucSeven, ucSevenOrig, "")}))
				extra = map[string]any{"parentFrameId": ucPage, "openerFrameId": "LOCAL"}
			}
			c.holdFrame["IF"] = true
			c.target("IF", "iframe", "about:srcdoc", extra)
			if c.heldFrame["IF"] == nil {
				t.Fatal("srcdoc created by a protected frame was not read")
			}
			c.releaseFrame("IF", map[string]any{"id": "IF", "parentId": ucPage, "loaderId": "L-READ", "url": "about:srcdoc", "securityOrigin": ucSevenOrig})
			if !c.g.targets["IF"].protected {
				t.Fatal("srcdoc in its creator's protected origin was not protected")
			}
		})
	}
}

type brRootCall struct {
	method string
	params map[string]any
	paint  bool
	strong bool
	child  bool
}

var brRootCalls = []brRootCall{
	{method: "Runtime.evaluate", params: map[string]any{"expression": "1"}},
	{method: "Input.dispatchMouseEvent", params: map[string]any{"type": "mouseMoved", "x": 1, "y": 1}, strong: true},
	{method: "Input.dispatchKeyEvent", params: map[string]any{"type": "keyDown"}, strong: true},
	{method: "DOM.getDocument", params: map[string]any{"depth": -1, "pierce": true}, strong: true},
	{method: "Accessibility.getFullAXTree", strong: true},
	{method: "Accessibility.getFullAXTree", params: map[string]any{"frameId": "IF"}, strong: true, child: true},
	{method: "Page.captureScreenshot", paint: true, strong: true},
	{method: "Page.printToPDF", paint: true, strong: true},
	{method: "Page.startScreencast", paint: true, strong: true},
	{method: "Page.navigate", params: map[string]any{"url": ucOrdinary + "#next"}},
}

func TestBlankReadRoot(t *testing.T) {
	for _, state := range []string{"reading", "sealed", "ordinary", "protected"} {
		t.Run(state, func(t *testing.T) {
			c := ucNew(t)
			c.g.flushAsync = func(send, page [][]byte) { c.take(browserVerdict{send: send, page: page}) }
			c.page(ucOrdinary)
			switch state {
			case "reading":
				c.holdFrame["IF"] = true
				c.brBlank("IF")
			case "sealed":
				c.frameErr["IF"] = true
				c.brBlank("IF")
			case "ordinary":
				c.brOrdinaryChild(t, "IF")
			case "protected":
				c.target("IF", "iframe", ucSeven, map[string]any{"parentFrameId": ucPage})
			}
			if got := c.g.framesProtectedLocked(ucPage); got != (state == "protected") {
				t.Fatalf("root content lock=%t", got)
			}
			for _, call := range brRootCalls {
				id, out := c.send(ucClient, call.method, call.params)
				var want string
				switch {
				case state == "protected" && call.strong:
					want = "refused"
				case (state == "reading" || state == "sealed") && call.child:
					want = "refused"
				case (state == "reading" || state == "sealed") && call.paint:
					want = "reply " + string(refusal(id, ucClient, refusedSealedChild))
				default:
					want = "forward"
				}
				switch want {
				case "forward":
					if !strings.HasPrefix(out, "forward ") {
						t.Errorf("%s %v: got %s", call.method, call.params, out)
					}
				case "refused":
					if !strings.HasPrefix(out, "reply ") || !strings.Contains(out, "refused") {
						t.Errorf("%s %v: got %s", call.method, call.params, out)
					}
				default:
					if out != want {
						t.Errorf("%s %v: got %s want %s", call.method, call.params, out, want)
					}
				}
			}
			if state == "protected" {
				return
			}
			tree := c.treeReply(ucClient, ucNode(ucFrame(ucPage, "", ucOrdinary, ucOrigin, ""), ucNode(ucFrame("IF", ucPage, "about:blank", "://", ucMarker))))
			if strings.Contains(tree, ucMarker) == (state != "ordinary") {
				t.Errorf("child carrier for a %s child: %s", state, tree)
			}
		})
	}
	t.Run("screencast", func(t *testing.T) {
		c := ucNew(t)
		c.g.flushAsync = func(send, page [][]byte) { c.take(browserVerdict{send: send, page: page}) }
		c.page(ucOrdinary)
		c.forwarded(ucClient, "Page.startScreencast", nil)
		frame := func() []string {
			return c.feed(ucEvent(ucClient, "Page.screencastFrame", map[string]any{"data": "cGl4ZWxz", "sessionId": 1, "metadata": map[string]any{}}))
		}
		if len(frame()) != 1 {
			t.Fatal("control frame dropped")
		}
		c.holdFrame["IF"] = true
		c.brBlank("IF")
		if got := frame(); len(got) != 0 {
			t.Fatalf("a frame with a blank child under read was delivered: %q", got)
		}
		c.brSettle(t, "IF", "ordinary")
		if len(frame()) != 0 {
			t.Fatal("late cast frame escaped after the read")
		}
		c.forwarded(ucClient, "Page.startScreencast", nil)
		if len(frame()) != 1 {
			t.Fatal("fresh cast did not resume after an ordinary read")
		}
	})
	t.Run("capture-reply-after-child", func(t *testing.T) {
		c := ucNew(t)
		c.g.flushAsync = func(send, page [][]byte) { c.take(browserVerdict{send: send, page: page}) }
		c.page(ucOrdinary)
		id, out := c.send(ucClient, "Page.captureScreenshot", nil)
		if !strings.HasPrefix(out, "forward ") {
			t.Fatal("control capture refused")
		}
		c.frameErr["IF"] = true
		c.brBlank("IF")
		got := c.feed(ucReply(id, ucClient, map[string]any{"data": "cGl4ZWxz"}))
		if len(got) != 1 || strings.Contains(got[0], "cGl4ZWxz") {
			t.Fatalf("a capture that finished with a sealed child present was delivered: %q", got)
		}
	})
	t.Run("child-removed", func(t *testing.T) {
		c := ucNew(t)
		c.g.flushAsync = func(send, page [][]byte) { c.take(browserVerdict{send: send, page: page}) }
		c.page(ucOrdinary)
		c.frameErr["IF"] = true
		c.brBlank("IF")
		id, out := c.send(ucClient, "Page.captureScreenshot", nil)
		if out != "reply "+string(refusal(id, ucClient, refusedSealedChild)) {
			t.Fatalf("capture with a sealed child: %s", out)
		}
		c.feed(ucEvent("RELAY", "Target.targetDestroyed", map[string]any{"targetId": "IF"}))
		c.forwarded(ucClient, "Page.captureScreenshot", nil)
	})
}

func brSealedPopup(t *testing.T) *ucChrome {
	t.Helper()
	c := ucNew(t)
	c.g.flushAsync = func(send, page [][]byte) { c.take(browserVerdict{send: send, page: page}) }
	c.target("OP", "page", ucSeven, nil)
	info := c.target("POP", "page", "about:blank", map[string]any{"openerId": "OP"})
	cmd := c.command("", "Target.attachToTarget", map[string]any{"targetId": "POP", "flatten": true})
	v := c.g.fromCommand(cmd, cmd.id, true)
	if len(v.send) != 1 {
		t.Fatal("no popup origin read")
	}
	id, _, sid, _ := ucFields(v.send[0])
	c.g.fromBrowser(ucEvent("", "Target.attachedToTarget", map[string]any{"sessionId": "S-POP", "targetInfo": info}))
	c.g.fromBrowser(ucReply(id, sid, map[string]any{"sessionId": "ORIGIN-POP"}))
	c.g.expirePopupRead(c.g.targets["POP"], c.g.targets["POP"].popupRead)
	if !popupSealed(c.g.targets["POP"]) {
		t.Fatal("popup not sealed")
	}
	if after := c.g.fromCommand(cmd, cmd.id, true); after.forward == nil {
		t.Fatal("sealed popup not attachable")
	}
	c.feed(ucReply(cmd.id, "", map[string]any{"sessionId": "S-POP"}))
	return c
}

func brPaused(session, target, id, url string, response bool) []byte {
	p := map[string]any{"requestId": id, "request": map[string]any{"url": url, "method": "GET", "headers": map[string]any{}}, "frameId": target, "resourceType": "Script"}
	if response {
		p["responseStatusCode"] = 200
		p["responseHeaders"] = []any{}
	}
	return ucEvent(session, "Fetch.requestPaused", p)
}

func TestBlankReadSealedFetch(t *testing.T) { brFetchRows(t, false) }
func TestDecisionErrorFetch(t *testing.T)   { brFetchRows(t, true) }

func brFetchRows(t *testing.T, failed bool) {
	setup := func(t *testing.T) (*ucChrome, string, string, string) {
		if !failed {
			return brSealedPopup(t), "S-POP", "POP", refusedSealed
		}
		c := ucNew(t)
		c.page(ucOrdinary)
		f := ucFrame(ucPage, "", ucErrorDoc, "://", "")
		f["unreachableUrl"] = ucSeven
		c.frames[ucPage] = f
		c.feed(ucEvent(ucNav(ucPage), "Page.frameNavigated", map[string]any{"frame": f}))
		c.target(ucPage, "page", ucErrorDoc, nil)
		if c.g.sealedSessionLocked(ucClient) == nil {
			t.Fatal("error doc not sealed")
		}
		return c, ucClient, ucPage, refusedErrorPage
	}

	for _, stage := range []string{"Request", "Response"} {
		for _, dest := range []string{"ordinary", "seven"} {
			t.Run(stage+"/"+dest, func(t *testing.T) {
				c, session, target, reason := setup(t)
				enable := map[string]any{"patterns": []any{map[string]any{"urlPattern": "*", "requestStage": stage}}}
				if failed {
					id, out := c.send(session, "Fetch.enable", enable)
					if out != "reply "+string(refusal(id, session, refusedErrorPage)) {
						t.Fatalf("Fetch.enable on an error document without the failed URL as its live URL: %s", out)
					}
				} else {
					c.forwarded(session, "Fetch.enable", enable)
				}
				c.forwarded(session, "Network.enable", nil)
				url := "https://ordinary.test/app.js"
				if dest == "seven" {
					url = ucSeven + "app.js"
				}
				v := c.g.fromBrowser(brPaused(session, target, "R1", url, stage == "Response"))
				if v.forward != nil || len(v.page) != 0 || len(v.send) != 1 {
					t.Fatalf("a sealed document's pause reached the client or was not settled: %+v", v)
				}
				_, method, sid, params := ucFields(v.send[0])
				if sid != session || params["requestId"] != "R1" {
					t.Fatalf("pause settled on the wrong session: %s", v.send[0])
				}
				if method != "Fetch.continueRequest" || len(params) != 1 {
					t.Fatalf("an ordinary subresource of a sealed document was not continued unmodified: %s", v.send[0])
				}
				for _, answer := range []string{"Fetch.fulfillRequest", "Fetch.continueRequest", "Fetch.failRequest", "Fetch.continueResponse", "Fetch.getResponseBody"} {
					id, out := c.send(session, answer, map[string]any{"requestId": "R1", "responseCode": 200, "body": "YWxlcnQoMSk=", "errorReason": "Failed"})
					if out != "reply "+string(refusal(id, session, reason)) {
						t.Errorf("%s on a sealed document: %s", answer, out)
					}
				}
			})
		}
	}
	t.Run("auth", func(t *testing.T) {
		c, session, target, reason := setup(t)
		if failed {
			id, out := c.send(session, "Fetch.enable", map[string]any{"handleAuthRequests": true})
			if out != "reply "+string(refusal(id, session, refusedErrorPage)) {
				t.Fatalf("Fetch.enable on an error document without the failed URL as its live URL: %s", out)
			}
		} else {
			c.forwarded(session, "Fetch.enable", map[string]any{"handleAuthRequests": true})
		}
		v := c.g.fromBrowser(ucEvent(session, "Fetch.authRequired", map[string]any{"requestId": "A1", "request": map[string]any{"url": "https://ordinary.test/auth", "method": "GET", "headers": map[string]any{}}, "frameId": target, "resourceType": "XHR", "authChallenge": map[string]any{"source": "Server", "origin": ucOrigin, "scheme": "basic", "realm": "r"}}))
		if v.forward != nil || len(v.page) != 0 || len(v.send) != 1 {
			t.Fatalf("auth challenge reached the client: %+v", v)
		}
		_, method, sid, params := ucFields(v.send[0])
		resp, _ := params["authChallengeResponse"].(map[string]any)
		if sid != session || params["requestId"] != "A1" || len(params) != 2 || len(resp) != 1 || method != "Fetch.continueWithAuth" || resp["response"] != "Default" {
			t.Fatalf("auth challenge settled as %s", v.send[0])
		}
		id, out := c.send(session, "Fetch.continueWithAuth", map[string]any{"requestId": "A1", "authChallengeResponse": map[string]any{"response": "ProvideCredentials", "username": "u", "password": "p"}})
		if out != "reply "+string(refusal(id, session, reason)) {
			t.Fatalf("client auth answer: %s", out)
		}
	})
	t.Run("network-metadata", func(t *testing.T) {
		c, session, target, _ := setup(t)
		c.forwarded(session, "Network.enable", nil)
		got := c.feed(ucEvent(session, "Network.requestWillBeSent", map[string]any{"requestId": "N1", "loaderId": "L", "documentURL": "about:blank", "request": map[string]any{"url": "https://ordinary.test/data?secret=1", "method": "GET", "headers": map[string]any{"Cookie": "private"}}, "type": "Fetch", "frameId": target, "timestamp": 1, "wallTime": 1, "initiator": map[string]any{"type": "script"}}))
		if len(got) != 1 || strings.Contains(got[0], "private") || strings.Contains(got[0], "secret=1") {
			t.Fatalf("sealed network metadata: %q", got)
		}
		var m struct {
			Params struct {
				Request struct {
					URL string `json:"url"`
				} `json:"request"`
			} `json:"params"`
		}
		if json.Unmarshal([]byte(got[0]), &m) != nil || m.Params.Request.URL != ucOrigin {
			t.Fatalf("sealed request URL not origin-only: %s", got[0])
		}
	})
}
