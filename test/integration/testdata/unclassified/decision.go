package cdp

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestDecisionAuthority(t *testing.T) {
	for _, route := range []string{"client", "navigation"} {
		t.Run(route, func(t *testing.T) {
			c := ucNew(t)
			c.page(ucOrdinary)
			info := c.target("IF", "iframe", ucOrdinary, map[string]any{"parentFrameId": ucPage})
			c.attach("SI", "IF", ucClient)
			c.forwarded("SI", "Runtime.enable", nil)
			c.holdFrame["IF"] = true
			info["url"] = "about:blank"
			c.feed(ucEvent("RELAY", "Target.targetInfoChanged", map[string]any{"targetInfo": info}))
			p := c.g.targets["IF"].originProbe
			if p == nil {
				t.Fatal("no pending decision")
			}
			sid := "SI"
			if route == "navigation" {
				sid = ucNav("IF")
			}
			c.brContext(sid, "IF", ucOrigin)
			if c.g.targets["IF"].originProbe != p || !ucOpen(p.ready) {
				t.Fatal("non-reader granted")
			}
			c.brRefusedOrMissing("SI", "Runtime.evaluate")
			c.brSettle(t, "IF", "ordinary")
			c.forwarded("SI", "Runtime.evaluate", nil)
		})
	}
	t.Run("hint", func(t *testing.T) {
		c := ucNew(t)
		c.page(ucOrdinary)
		c.frameErr["IF"] = true
		info := c.brBlank("IF")
		c.holdFrame["IF"] = true
		c.frameErr["IF"] = false
		info["url"] = ucOrdinary
		c.feed(ucEvent("RELAY", "Target.targetInfoChanged", map[string]any{"targetInfo": info}))
		if !iframeOriginRestricted(c.g.targets["IF"]) {
			t.Fatal("hint lifted seal")
		}
		c.releaseFrame("IF", ucFrame("IF", ucPage, ucOrdinary, ucOrigin, ""))
		c.ordinaryBlankRead("IF")
		c.forwarded("", "Target.attachToTarget", map[string]any{"targetId": "IF", "flatten": true})
	})
}

func TestDecisionLoader(t *testing.T) {
	for _, loader := range []string{"changed", "missing", "same"} {
		t.Run(loader, func(t *testing.T) {
			c := ucNew(t)
			c.page(ucOrdinary)
			c.brBlank("IF")
			p := c.g.targets["IF"].originProbe
			if p == nil || p.loader == "" {
				t.Fatal("missing sampled loader")
			}
			c.holdFrame["IF"] = true
			c.brContext(p.session, "IF", ucOrigin)
			if c.heldFrame["IF"] == nil || !ucOpen(p.ready) {
				t.Fatal("published without loader confirmation")
			}
			f := ucFrame("IF", ucPage, "about:blank", ucOrigin, "")
			f["loaderId"] = p.loader
			switch loader {
			case "changed":
				f["loaderId"] = "NEXT"
			case "missing":
				delete(f, "loaderId")
			}
			c.releaseFrame("IF", f)
			target := c.g.targets["IF"]
			if loader == "same" {
				if !c.g.blankWatchedLocked(target) || target.originWitness != p {
					t.Fatal("no continuous observer")
				}
			} else if !target.originUnreadable || target.originWitness != nil {
				t.Fatal("stale read granted")
			}
		})
	}
	t.Run("commit-before-hint", func(t *testing.T) {
		c := ucNew(t)
		c.page(ucOrdinary)
		c.target("IF", "iframe", ucOrdinary, map[string]any{"parentFrameId": ucPage})
		c.attach("SI", "IF", ucClient)
		c.holdFrame["IF"] = true
		f := ucFrame("IF", ucPage, "about:blank", "://", "")
		c.feed(ucEvent(ucNav("IF"), "Page.frameNavigated", map[string]any{"frame": f}))
		if p := c.g.targets["IF"].originProbe; p == nil || p.url != "about:blank" || p.loader != f["loaderId"] {
			t.Fatal("committed blank URL did not start a loader-bound read")
		}
		c.brRefusedOrMissing("SI", "Runtime.evaluate")
		c.releaseFrame("IF", f)
		c.ordinaryBlankRead("IF")
		c.forwarded("SI", "Runtime.evaluate", nil)
	})
}

func TestDecisionSettlement(t *testing.T) {
	t.Run("capacity", func(t *testing.T) {
		c := ucNew(t)
		c.page(ucOrdinary)
		c.g.originProbeCount = maxHeldAnswers - 1
		info := map[string]any{"targetId": "IF", "type": "iframe", "url": "about:blank", "parentFrameId": ucPage}
		v := c.g.fromBrowser(ucEvent("RELAY", "Target.targetCreated", map[string]any{"targetInfo": info}))
		if brReads(v.send, "IF") != 1 {
			t.Fatal("missing last slot")
		}
		p := c.g.targets["IF"].originProbe
		c.g.expireIframeOrigin(c.g.targets["IF"], p)
		if c.g.originProbeCount != maxHeldAnswers-1 || c.g.relayCalls[p.read] != nil {
			t.Fatal("expired reader retained capacity or callback")
		}
		v = c.g.fromBrowser(ucReply(p.read.id, "RELAY", map[string]any{"sessionId": "LATE"}))
		if len(v.send) != 1 {
			t.Fatal("late attach not cleaned")
		}
		_, m, _, args := ucFields(v.send[0])
		if m != "Target.detachFromTarget" || args["sessionId"] != "LATE" {
			t.Fatal("wrong late session")
		}
		c.brBlank("NEXT")
		c.ordinaryBlankRead("NEXT")
	})
	for _, method := range []string{"Fetch.requestPaused", "Fetch.authRequired"} {
		t.Run(method, func(t *testing.T) {
			c := ucNew(t)
			c.page(ucOrdinary)
			info := c.target("IF", "iframe", ucOrdinary, map[string]any{"parentFrameId": ucPage})
			c.attach("SI", "IF", ucClient)
			c.forwarded("SI", "Fetch.enable", nil)
			info["url"] = "about:blank"
			c.feed(ucEvent("RELAY", "Target.targetInfoChanged", map[string]any{"targetInfo": info}))
			v := c.g.fromBrowser(ucEvent("SI", method, map[string]any{"requestId": "R", "request": map[string]any{"url": ucOrdinary}, "frameId": "IF", "resourceType": "Script"}))
			if v.forward != nil || len(v.page) != 0 || len(v.send) != 1 {
				t.Fatal("pending pause was not settled privately")
			}
			_, m, s, args := ucFields(v.send[0])
			want := "Fetch.continueRequest"
			params := map[string]any{"requestId": "R"}
			if method == "Fetch.authRequired" {
				want = "Fetch.continueWithAuth"
				params["authChallengeResponse"] = map[string]any{"response": "Default"}
			}
			if s != "SI" || m != want || string(encode(args)) != string(encode(params)) {
				t.Fatalf("wrong settlement: %s", v.send[0])
			}
			c.ordinaryBlankRead("IF")
			c.forwarded("SI", "Runtime.evaluate", nil)
		})
	}
}

func TestDecisionPixels(t *testing.T) {
	for _, method := range []string{"Page.captureScreenshot", "Page.printToPDF"} {
		t.Run(method, func(t *testing.T) {
			c := ucNew(t)
			c.page(ucOrdinary)
			id, out := c.send(ucClient, method, map[string]any{})
			if !strings.HasPrefix(out, "forward ") {
				t.Fatal(out)
			}
			c.frameErr["IF"] = true
			c.brBlank("IF")
			c.feed(ucEvent("RELAY", "Target.targetDestroyed", map[string]any{"targetId": "IF"}))
			v := c.g.fromBrowser(ucReply(id, ucClient, map[string]any{"data": "PIXELS", "stream": "HANDLE"}))
			if !strings.Contains(string(v.forward), "refused") {
				t.Fatal("overlapping capture delivered")
			}
			if method == "Page.printToPDF" {
				closed := false
				for _, m := range v.send {
					_, method, s, p := ucFields(m)
					closed = closed || method == "IO.close" && s == ucClient && p["handle"] == "HANDLE"
				}
				if !closed {
					t.Fatal("stream was not closed")
				}
			}
			c.forwarded(ucClient, method, nil)
		})
	}
	t.Run("cast-cut", func(t *testing.T) {
		c := ucNew(t)
		c.page(ucOrdinary)
		c.forwarded(ucClient, "Page.startScreencast", nil)
		info := map[string]any{"targetId": "IF", "type": "iframe", "url": "about:blank", "parentFrameId": ucPage, "browserContextId": "CTX"}
		v := c.g.fromBrowser(ucEvent("RELAY", "Target.targetCreated", map[string]any{"targetInfo": info}))
		stops := 0
		for _, raw := range v.send {
			_, method, sid, _ := ucFields(raw)
			if method == "Page.stopScreencast" && sid == ucClient {
				stops++
			}
		}
		if stops != 1 || !c.g.castCut[ucClient] {
			t.Fatal("browser was not told to cut this cast")
		}
		c.feed(ucEvent("RELAY", "Target.targetDestroyed", map[string]any{"targetId": "IF"}))
		frame := ucEvent(ucClient, "Page.screencastFrame", map[string]any{"sessionId": 17, "data": "PIXELS"})
		if got := c.feed(frame); len(got) != 0 {
			t.Fatalf("late frame on cut cast delivered: %q", got)
		}
		c.forwarded(ucClient, "Page.startScreencast", nil)
		if len(c.feed(frame)) != 1 {
			t.Fatal("explicit fresh cast stayed cut")
		}
	})
	t.Run("reader-loss", func(t *testing.T) {
		c := ucNew(t)
		c.page(ucOrdinary)
		c.brOrdinaryChild(t, "IF")
		c.forwarded(ucClient, "Page.startScreencast", nil)
		w := c.g.targets["IF"].originWitness
		if w == nil || w.session == "" {
			t.Fatal("no witness")
		}
		v := c.g.fromBrowser(ucEvent("RELAY", "Target.detachedFromTarget", map[string]any{"sessionId": w.session}))
		stops := 0
		for _, raw := range v.send {
			_, method, sid, _ := ucFields(raw)
			if method == "Page.stopScreencast" && sid == ucClient {
				stops++
			}
		}
		c.take(v)
		if !c.g.targets["IF"].originUnreadable || stops != 1 || !c.g.castCut[ucClient] {
			t.Fatal("reader loss sealed the child without cutting the cast")
		}
		c.feed(ucEvent("RELAY", "Target.targetDestroyed", map[string]any{"targetId": "IF"}))
		if got := c.feed(ucEvent(ucClient, "Page.screencastFrame", map[string]any{"sessionId": 18, "data": "PIXELS"})); len(got) != 0 {
			t.Fatalf("frame from the sealed interval delivered: %q", got)
		}
	})
}

func TestDecisionCaptureOwner(t *testing.T) {
	for _, kind := range []string{"tab", "iframe"} {
		t.Run(kind, func(t *testing.T) {
			c := ucNew(t)
			c.page(ucOrdinary)
			extra := map[string]any{"parentFrameId": ucPage}
			c.target("SURFACE", kind, ucOrdinary, extra)
			c.frameErr["IF"] = true
			c.brBlank("IF")
			if !c.g.sealedChildPresentLocked("SURFACE") {
				t.Fatal("capture surface did not resolve child presence")
			}
			c.feed(ucEvent("RELAY", "Target.targetDestroyed", map[string]any{"targetId": "IF"}))
			if c.g.sealedChildPresentLocked("SURFACE") {
				t.Fatal("removed child still blocks capture")
			}
		})
	}
}

func TestDecisionDeferred(t *testing.T) {
	for _, layer := range []string{"identity", "extension"} {
		t.Run(layer, func(t *testing.T) {
			c := ucNew(t)
			c.page(ucOrdinary)
			id := int64(45)
			k := callKey{ucClient, id}
			data := ucReply(id, ucClient, map[string]any{"data": "PIXELS"})
			h := &docIdentityHold{target: ucPage, session: ucClient, id: id, method: "Page.captureScreenshot", data: data}
			if layer == "identity" {
				c.g.docIdentityHolds[k] = h
			} else {
				c.g.heldExtensionPaints[k] = &heldExtensionPaint{m: message{ID: &id}, session: ucClient, target: ucPage, data: data, deadline: time.Now().Add(time.Minute)}
			}
			c.frameErr["IF"] = true
			c.brBlank("IF")
			c.feed(ucEvent("RELAY", "Target.targetDestroyed", map[string]any{"targetId": "IF"}))
			if layer == "identity" {
				c.g.deliverDocIdentityDataLocked(h)
			} else {
				c.g.finishExtensionPaintLocked(k, false, true)
			}
			out := c.g.takePendingPageLocked()
			if len(out) != 1 || !strings.Contains(string(out[0]), "refused") || layer == "extension" && string(out[0]) != string(refusal(id, ucClient, refusedSealedChild)) {
				t.Fatalf("buffered pixels released: %q", out)
			}
		})
	}
}

func TestDecisionPublication(t *testing.T) {
	for _, first := range []string{"event", "reply"} {
		t.Run(first, func(t *testing.T) {
			c := ucNew(t)
			c.page(ucOrdinary)
			c.holdFrame["IF"] = true
			c.brBlank("IF")
			cmd := c.command("", "Target.attachToTarget", map[string]any{"targetId": "IF", "flatten": true})
			id := cmd.id
			waiting := c.g.fromCommand(cmd, id, true)
			if waiting.forward != nil || !ucOpen(waiting.wait) {
				t.Fatal("explicit attach did not join pending decision")
			}
			c.brSettle(t, "IF", "ordinary")
			w := c.g.targets["IF"].originWitness
			if w == nil || ucOpen(waiting.wait) {
				t.Fatal("missing confirmed document")
			}
			admit := c.g.fromCommand(cmd, id, true)
			if admit.forward == nil || len(admit.send) != 0 {
				t.Fatal("attach did not use confirmed document")
			}
			c.client = nil
			reply := ucReply(id, "", map[string]any{"sessionId": "SI"})
			if first == "reply" {
				c.feed(reply)
			}
			c.attach("SI", "IF", "")
			if first == "event" {
				c.feed(reply)
			}
			n, events := 0, 0
			for _, raw := range c.client {
				var m message
				_ = json.Unmarshal([]byte(raw), &m)
				if m.Method == "Target.attachedToTarget" {
					var v struct{ SessionID string }
					if json.Unmarshal(m.Params, &v) == nil && v.SessionID == "SI" {
						events++
					}
				}
				if m.ID != nil && *m.ID == id && strings.Contains(string(m.Result), "SI") {
					n++
				}
			}
			if n != 1 || events != 1 || c.g.targets["IF"].originWitness != w || w.session == ucNav("IF") {
				t.Fatalf("attach did not complete once: %q", c.client)
			}
			c.forwarded("SI", "Runtime.evaluate", nil)
		})
	}
	t.Run("subscribers", func(t *testing.T) {
		c := ucNew(t)
		c.page(ucOrdinary)
		info := c.target("IF", "iframe", "", map[string]any{"parentFrameId": ucPage})
		c.feed(ucEvent("", "Target.targetCreated", map[string]any{"targetInfo": info}))
		info["url"] = "about:blank"
		c.holdFrame["IF"] = true
		c.feed(ucEvent("RELAY", "Target.targetInfoChanged", map[string]any{"targetInfo": info}))
		c.client = nil
		change := ucEvent("", "Target.targetInfoChanged", map[string]any{"targetInfo": info})
		creation := ucEvent(ucClient, "Target.targetCreated", map[string]any{"targetInfo": info})
		c.feed(change)
		c.feed(creation)
		if len(c.client) != 0 {
			t.Fatal("pending discovery published")
		}
		c.brSettle(t, "IF", "ordinary")
		counts := map[string]int{}
		for _, m := range c.client {
			counts[m]++
		}
		if counts[string(change)] != 1 || counts[string(creation)] != 1 {
			t.Fatalf("lost or duplicate discovery: %q", c.client)
		}
	})
}

func TestDecisionReplacement(t *testing.T) {
	c := ucNew(t)
	c.page(ucOrdinary)
	c.holdFrame["IF"] = true
	info := c.brBlank("IF")
	info["title"] = "previous-document"
	c.feed(ucEvent("", "Target.targetCreated", map[string]any{"targetInfo": info}))
	p := c.g.targets["IF"].originProbe
	f := ucFrame("IF", ucPage, "about:blank", "://", "")
	c.feed(ucEvent(p.session, "Page.frameNavigated", map[string]any{"frame": f}))
	if c.g.targets["IF"].originProbe == p {
		t.Fatal("replacement reused read")
	}
	c.client = nil
	c.releaseFrame("IF", f)
	c.ordinaryBlankRead("IF")
	out := strings.Join(c.client, "")
	if !strings.Contains(out, "Target.targetCreated") || strings.Contains(out, "previous-document") {
		t.Fatalf("stale discovery: %q", out)
	}
}

func TestDecisionRoot(t *testing.T) {
	c := ucNew(t)
	c.page(ucOrdinary)
	info := c.target("IF", "iframe", ucOrdinary, map[string]any{"parentFrameId": ucPage})
	c.attach("SI", "IF", ucClient)
	c.brContext(ucClient, "IF", ucOrigin)
	c.target("INNER", "iframe", ucOrdinary, map[string]any{"parentFrameId": "IF"})
	c.attach("SUB", "INNER", "SI")
	c.forwarded("SUB", "Page.enable", nil)
	c.holdFrame["IF"] = true
	info["url"] = "about:blank"
	c.feed(ucEvent("RELAY", "Target.targetInfoChanged", map[string]any{"targetInfo": info}))
	c.forwarded(ucClient, "Input.dispatchMouseEvent", map[string]any{"type": "mouseMoved", "x": 0, "y": 0})
	c.brRefusedOrMissing("SUB", "Runtime.evaluate")
	c.brSettle(t, "IF", "frame-error")
	if !c.g.sessions["SUB"].refused {
		t.Fatal("descendant session survived seal")
	}
	c.forwarded(ucClient, "Input.dispatchMouseEvent", map[string]any{"type": "mouseMoved", "x": 0, "y": 0})
}
