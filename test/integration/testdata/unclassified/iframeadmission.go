package cdp

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func zrChild(t *testing.T) *ucChrome {
	t.Helper()
	c := ucNew(t)
	c.page(ucOrdinary)
	c.brOrdinaryChild(t, "IF")
	c.brWatched(t, "SI", "IF")
	c.forwarded("SI", "Page.enable", nil)
	c.forwarded("SI", "Runtime.enable", nil)
	return c
}
func zrCommit(c *ucChrome, sid, url, origin string) []byte {
	f := ucFrame("IF", ucPage, url, origin, "")
	f["loaderId"] = "NEXT"
	return ucEvent(sid, "Page.frameNavigated", map[string]any{"frame": f, "type": "Navigation"})
}
func zrContext(origin string) []byte {
	return ucEvent("SI", "Runtime.executionContextCreated", map[string]any{"context": map[string]any{"id": 91, "uniqueId": "EVENT-91", "origin": origin, "auxData": map[string]any{"isDefault": true, "frameId": "IF"}}})
}
func zrPublished(c *ucChrome) []string {
	var out []string
	for _, raw := range c.client {
		_, m, sid, _ := ucFields([]byte(raw))
		if sid == "SI" && (m == "Runtime.executionContextCreated" || m == "Page.loadEventFired" || m == "Page.frameNavigated") {
			out = append(out, m)
		}
	}
	return out
}
func TestAdmissionExisting(t *testing.T) {
	for _, mode := range []string{"blank", "https-commit", "https-hint", "seal", "overflow", "replaced", "matching-hint"} {
		t.Run(mode, func(t *testing.T) {
			c := zrChild(t)
			if mode == "matching-hint" {
				c.target("IF", "iframe", ucOrdinary, map[string]any{"parentFrameId": ucPage})
			}
			url, origin := "about:blank", "://"
			ordinary := strings.HasPrefix(mode, "https")
			if ordinary {
				url, origin = ucOrdinary, ucOrigin
			}
			if mode == "https-hint" {
				c.target("IF", "iframe", ucOrdinary, map[string]any{"parentFrameId": ucPage})
				if c.g.targets["IF"].originProbe != nil {
					t.Fatal("verified child re-read on a non-inheriting hint")
				}
			}
			if mode == "https-commit" {
				w := c.g.targets["IF"].originWitness
				c.feed(zrCommit(c, w.session, url, origin))
				if c.g.targets["IF"].originProbe != nil || c.g.targets["IF"].originWitness != nil || c.g.iframeWitnessCount != 0 {
					t.Fatal("ordinary commit kept or renewed a witness")
				}
			}
			c.holdFrame["IF"] = true
			c.client = nil
			c.feed(zrCommit(c, "SI", url, origin))
			if mode == "matching-hint" {
				c.target("IF", "iframe", url, map[string]any{"parentFrameId": ucPage})
			}
			c.feed(zrContext(ucOrigin))
			c.feed(ucEvent("SI", "Page.loadEventFired", map[string]any{"timestamp": 1}))
			if c.g.iframePacketCount != 0 && ordinary {
				t.Fatal("ordinary commit was buffered")
			}
			if !ordinary {
				if len(zrPublished(c)) != 0 || c.g.targets["IF"].originProbe == nil {
					t.Fatal("client learned pending document")
				}
				switch mode {
				case "replaced":
					f := ucFrame("IF", ucPage, "about:blank", "://", "")
					f["loaderId"] = "THIRD"
					c.feed(ucEvent(c.brReader("IF"), "Page.frameNavigated", map[string]any{"frame": f}))
					c.brSettle(t, "IF", "ordinary")
				case "overflow":
					c.feed(ucEvent("SI", "Page.lifecycleEvent", map[string]any{"name": strings.Repeat("a", 64<<10)}))
					c.brSettle(t, "IF", "ordinary")
				case "seal":
					c.brSettle(t, "IF", "frame-error")
				default:
					c.brSettle(t, "IF", "ordinary")
				}
			}
			got := zrPublished(c)
			if mode == "seal" || mode == "overflow" || mode == "replaced" {
				if !slices.Contains(c.detached, "SI") || len(got) != 0 {
					t.Fatalf("unusable or partial session published: %q", got)
				}
			} else {
				if !slices.Equal(got, []string{"Page.frameNavigated", "Runtime.executionContextCreated", "Page.loadEventFired"}) {
					t.Fatalf("published out of order: %q", got)
				}
				c.forwarded("SI", "Runtime.evaluate", nil)
			}
			if c.g.iframePacketCount != 0 || c.g.iframePacketBytes != 0 {
				t.Fatal("event budget not returned")
			}
		})
	}
}

func TestAdmissionUnattributed(t *testing.T) {
	c := ucNew(t)
	c.page(ucOrdinary)
	info := c.target("IF", "iframe", ucOrdinary, map[string]any{"parentFrameId": ucPage})
	c.attach("SI", "IF", ucClient)
	c.holdReaderPage = true
	c.holdFrame["IF"] = true
	info["url"] = "about:blank"
	c.feed(ucEvent("RELAY", "Target.targetInfoChanged", map[string]any{"targetInfo": info}))
	c.client = nil
	c.feed(zrContext(ucOrigin))
	if c.heldReaderPage == nil {
		t.Fatal("reader page subscription not held")
	}
	id, _, sid, _ := ucFields(c.heldReaderPage)
	c.feed(ucReply(id, sid, map[string]any{}))
	c.brSettle(t, "IF", "ordinary")
	if !slices.Contains(c.detached, "SI") || len(zrPublished(c)) != 0 {
		t.Fatal("event with no loader was replayed or session left incomplete")
	}
}

func TestAdmissionReader(t *testing.T) {
	t.Run("lost-context", func(t *testing.T) {
		c := zrChild(t)
		w := c.g.targets["IF"].originWitness
		c.feed(ucEvent(w.session, "Runtime.executionContextDestroyed", map[string]any{"executionContextId": w.contextID + 1}))
		if !c.g.blankWatchedLocked(c.g.targets["IF"]) {
			t.Fatal("unrelated context revoked witness")
		}
		c.feed(ucEvent(w.session, "Runtime.executionContextDestroyed", map[string]any{"executionContextId": w.contextID}))
		if !c.g.targets["IF"].originUnreadable || !slices.Contains(c.detached, "SI") {
			t.Fatal("lost default context did not seal and cut session")
		}
	})
	t.Run("enable-pending", func(t *testing.T) {
		c := ucNew(t)
		c.page(ucOrdinary)
		c.holdEnable = true
		c.brBlank("IF")
		p := c.g.targets["IF"].originProbe
		if p == nil || c.heldEnable == nil {
			t.Fatal("no pending enable")
		}
		c.brContext(p.session, "IF", ucOrigin)
		if !ucOpen(p.ready) || c.g.blankWatchedLocked(c.g.targets["IF"]) {
			t.Fatal("context granted before enable ACK")
		}
		id, _, sid, _ := ucFields(c.heldEnable)
		c.feed(ucReply(id, sid, map[string]any{}))
		if !c.g.blankWatchedLocked(c.g.targets["IF"]) {
			t.Fatal("ordinary context and enable ACK did not grant")
		}
	})
	t.Run("client-revokes", func(t *testing.T) {
		c := zrChild(t)
		c.holdFrame["IF"] = true
		c.feed(zrCommit(c, ucNav("IF"), "about:blank", "://"))
		c.feed(zrCommit(c, "SI", "about:blank", ucSevenOrig))
		if !c.g.targets["IF"].protected || !slices.Contains(c.detached, "SI") {
			t.Fatal("positive commit on restricted client session ignored")
		}
	})
	t.Run("below-pause", func(t *testing.T) {
		c := zrChild(t)
		c.target("INNER", "iframe", ucOrdinary, map[string]any{"parentFrameId": "IF"})
		c.attach("SUB", "INNER", "SI")
		c.forwarded("SUB", "Fetch.enable", nil)
		c.holdFrame["IF"] = true
		c.feed(zrCommit(c, "SI", "about:blank", "://"))
		v := c.g.fromBrowser(brPaused("SUB", "INNER", "REQ", ucOrdinary, false))
		if v.forward != nil || len(v.page) != 0 || len(v.send) != 1 {
			t.Fatal("descendant pause stranded or published")
		}
		_, m, sid, p := ucFields(v.send[0])
		if m != "Fetch.continueRequest" || sid != "SUB" || string(encode(p)) != `{"requestId":"REQ"}` {
			t.Fatalf("bad settlement: %s", v.send[0])
		}
	})
	t.Run("capacity", func(t *testing.T) {
		c := ucNew(t)
		c.page(ucOrdinary)
		for i := 0; i < maxHeldAnswers; i++ {
			c.brOrdinaryChild(t, "IF-"+itoa(int64(i)))
		}
		if c.g.iframeWitnessCount != maxHeldAnswers || c.g.originProbeCount != 0 {
			t.Fatal("witness accounting wrong")
		}
		c.brOrdinaryChild(t, "LAST")
		if c.g.targets["LAST"].originWitness == nil {
			t.Fatal("idle witnesses exhausted the reader slots")
		}
	})
	t.Run("remove-before-destroy", func(t *testing.T) {
		c := zrChild(t)
		c.holdFrame["IF"] = true
		c.feed(zrCommit(c, "SI", "about:blank", "://"))
		if !c.g.sealedChildPresentLocked(ucPage) {
			t.Fatal("child absent")
		}
		c.feed(ucEvent(ucClient, "Page.frameDetached", map[string]any{"frameId": "IF", "reason": "remove"}))
		if c.g.targets["IF"].gone || c.g.sealedChildPresentLocked(ucPage) {
			t.Fatal("removed child still blocks page pixels")
		}
		c.forwarded(ucClient, "Page.captureScreenshot", nil)
	})
}

func TestAdmissionDiscovery(t *testing.T) {
	for _, mode := range []string{"seal-budget", "detach", "refused"} {
		t.Run(mode, func(t *testing.T) {
			c := ucNew(t)
			c.page(ucOrdinary)
			c.g.browserSessions["SUBSCRIBER"] = true
			c.holdFrame["IF"] = true
			info := c.brBlank("IF")
			info["title"] = "old-private-title"
			c.feed(ucEvent("SUBSCRIBER", "Target.targetCreated", map[string]any{"targetInfo": info}))
			tg := c.g.targets["IF"]
			if c.g.iframeEventCount != 1 || len(tg.iframeEvents["SUBSCRIBER"].data) == 0 {
				t.Fatal("no saved discovery")
			}
			switch mode {
			case "detach":
				c.feed(ucEvent("", "Target.detachedFromTarget", map[string]any{"sessionId": "SUBSCRIBER"}))
				if _, ok := tg.iframeEvents["SUBSCRIBER"]; ok {
					t.Fatal("detached subscriber retained")
				}
			case "refused":
				c.g.addRefusedLocked("SUBSCRIBER")
			case "seal-budget":
				c.brSettle(t, "IF", "frame-error")
				e, ok := tg.iframeEvents["SUBSCRIBER"]
				if !ok || !e.created || e.reader != nil || len(e.data) != 0 || e.reservation != nil || c.g.iframeEventCount != 0 {
					t.Fatal("seal retained more than publication bits")
				}
				c.frameErr["IF"] = false
				c.holdFrame["IF"] = true
				c.brAutoAttach(t, "SI", "IF")
			}
			c.client = nil
			c.brSettle(t, "IF", "ordinary")
			count := 0
			for _, raw := range c.client {
				var m message
				_ = json.Unmarshal([]byte(raw), &m)
				if m.SessionID == "SUBSCRIBER" {
					if strings.Contains(raw, "old-private-title") || m.Method != "Target.targetCreated" {
						t.Fatalf("stale metadata: %s", raw)
					}
					count++
				}
			}
			if (count == 1) != (mode == "seal-budget") || count > 1 || c.g.iframeEventCount != 0 {
				t.Fatalf("publication count %d, retained %d", count, c.g.iframeEventCount)
			}
		})
	}
}

func zrNestedDetached(c *ucChrome) bool {
	for _, raw := range c.client {
		_, m, sid, p := ucFields([]byte(raw))
		if sid == "SI" && m == "Page.frameDetached" && p["frameId"] == "NESTED" {
			return true
		}
	}
	return false
}

func TestAdmissionReplay(t *testing.T) {
	t.Run("retired-witness", func(t *testing.T) {
		c := zrChild(t)
		c.holdFrame["IF"] = true
		c.client = nil
		c.feed(zrCommit(c, "SI", "about:blank", "://"))
		c.feed(zrContext(ucOrigin))
		tg := c.g.targets["IF"]
		p := tg.originProbe
		if p == nil || len(p.events) != 2 || p.loader == "" {
			t.Fatal("pending document events not held")
		}
		tg.document, tg.committedFrameURL, tg.originUnreadable, p.confirming = p.loader, p.url, false, true
		c.g.finishIframeOriginLocked(tg, true)
		if tg.originWitness != p || len(c.g.iframeReplay) != 2 {
			t.Fatal("grant did not stage replay")
		}
		c.g.finishIframeOriginLocked(tg, false)
		var v browserVerdict
		c.g.completeIframeDeliveryLocked(&message{}, "", frameUnsettled, &v)
		c.take(v)
		if !slices.Contains(c.detached, "SI") || len(zrPublished(c)) != 0 {
			t.Fatal("session kept running without its held events")
		}
		if c.g.iframePacketCount != 0 || c.g.iframePacketBytes != 0 {
			t.Fatal("event budget not returned")
		}
	})
	for _, row := range []string{"nested-detach", "private-first"} {
		t.Run(row, func(t *testing.T) {
			c := zrChild(t)
			c.feed(ucEvent("SI", "Page.frameAttached", map[string]any{"frameId": "NESTED", "parentFrameId": "IF"}))
			c.feed(ucEvent("SI", "Page.frameNavigated", map[string]any{"frame": ucFrame("NESTED", "IF", ucOrdinary, ucOrigin, ""), "type": "Navigation"}))
			if c.g.frameEventStateLocked("NESTED") != frameVisible {
				t.Fatal("nested frame not published")
			}
			c.holdFrame["IF"] = true
			c.client = nil
			c.feed(zrCommit(c, "SI", "about:blank", "://"))
			c.feed(ucEvent("SI", "Page.frameStoppedLoading", map[string]any{"frameId": "NESTED"}))
			detach := map[string]any{"frameId": "NESTED", "reason": "remove"}
			if row == "private-first" {
				c.feed(ucEvent(ucNav("IF"), "Page.frameDetached", detach))
				if !c.g.ordinaryRemovals["NESTED"] || c.g.frameEventStateLocked("NESTED") != frameUnsettled {
					t.Fatal("private removal not recorded first")
				}
			}
			c.feed(ucEvent("SI", "Page.frameDetached", detach))
			c.feed(zrContext(ucOrigin))
			if zrNestedDetached(c) {
				t.Fatal("detach published before the document was read")
			}
			c.brSettle(t, "IF", "ordinary")
			if !zrNestedDetached(c) || slices.Contains(c.detached, "SI") {
				t.Fatal("held nested frame removal was swallowed")
			}
			if c.g.iframePacketCount != 0 || c.g.iframePacketBytes != 0 {
				t.Fatal("event budget not returned")
			}
		})
	}
}
