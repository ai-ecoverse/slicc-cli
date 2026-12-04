package cdp

import (
	"strconv"
	"testing"
)

func TestBindingInstallRenewal(t *testing.T) {
	for _, mode := range []string{"restore", "document-open", "interrupted-restore", "other-realm", "other-id", "other-loader", "removed", "same-document-url"} {
		t.Run(mode, func(t *testing.T) {
			c := biNew(t)
			if mode == "same-document-url" {
				c.historySuccessor("L1")
			}
			c.realm(rnClient, 61, "U", rnTarget, biWorld, false)
			first := c.register(biNamed())
			last := c.finishInstall(first.send, 61, "U", false, "ok")
			if len(last.page) != 1 {
				t.Fatalf("missing acknowledgement: %+v", last)
			}
			c.checkedReply(last.page[0], true)
			c.delivered(rnClient, 61, biName, true)
			if mode == "same-document-url" {
				next := rnAway + "/state"
				c.sameDocument(next, rnNav, rnClient)
				c.infoChanged(next, "away")
				c.delivered(rnClient, 61, biName, true)
				return
			}
			if mode == "removed" {
				c.remove()
				v := c.register(biNamed())
				last = c.finishInstall(v.send, 61, "U", false, "occupied")
				if len(last.page) != 1 {
					t.Fatalf("missing refusal: %+v", last)
				}
				c.checkedReply(last.page[0], false)
				c.delivered(rnClient, 61, biName, false)
				return
			}
			replace := func() {
				p := c.frameParams()
				method := "Page.frameNavigated"
				p["type"] = "BackForwardCacheRestore"
				if mode == "document-open" {
					method = "Page.documentOpened"
					delete(p, "type")
				}
				c.feed(rnEvent(rnNav, method, p))
				c.stopped()
				c.answerHeld(false)
				c.delivered(rnClient, 61, biName, false)
			}
			if mode == "other-loader" {
				c.started(rnAway, "L2")
				c.commitDocument(rnAway, "https://ordinary.test", "L2")
			}
			replace()
			id, unique, step := int64(61), "U", "renew"
			switch mode {
			case "other-realm":
				unique, step = "NEW", "occupied"
			case "other-id":
				id, step = 62, "occupied"
			case "other-loader":
				step = "occupied"
			}
			next := c.realm(rnClient, id, unique, rnTarget, biWorld, false)
			if mode == "interrupted-restore" {
				tree := c.checkWire(next.send, "Page.getFrameTree", nil)
				replace()
				stale := c.tree(tree, false)
				if len(stale.send) != 0 || stale.forward != nil || len(stale.page) != 0 {
					t.Fatalf("old install continued: %+v", stale)
				}
				next = c.realm(rnClient, 61, unique, rnTarget, biWorld, false)
			}
			c.delivered(rnClient, id, biName, false)
			last = c.finishInstall(next.send, id, unique, false, step)
			if len(last.page) != 0 || len(last.send) != 0 || last.forward != nil {
				t.Fatalf("unexpected future install output: %+v", last)
			}
			c.delivered(rnClient, id, biName, step == "renew")
		})
	}
}

func TestBindingInstallUnverifiedRenewal(t *testing.T) {
	c := biNew(t)
	r := c.register(biNamed())
	c.checkedReply(r.reply, true)
	v := c.realm(rnClient, 61, "U", rnTarget, biWorld, false)
	c.finishInstall(v.send, 61, "U", false, "realm-missing")
	c.delivered(rnClient, 61, biName, false)
	p := c.frameParams()
	p["type"] = "BackForwardCacheRestore"
	c.feed(rnEvent(rnNav, "Page.frameNavigated", p))
	c.stopped()
	c.answerHeld(false)
	v = c.realm(rnClient, 61, "U", rnTarget, biWorld, false)
	c.finishInstall(v.send, 61, "U", false, "occupied")
	c.delivered(rnClient, 61, biName, false)
}

func TestBindingInstallRenewalBound(t *testing.T) {
	c := biNew(t)
	r := c.register(biNamed())
	c.checkedReply(r.reply, true)
	for id := int64(1); id <= maxBindings+1; id++ {
		unique := strconv.FormatInt(id, 10)
		v := c.realm(rnClient, id, unique, rnTarget, biWorld, false)
		last := c.finishInstall(v.send, id, unique, false, "ok")
		if last.forward != nil || len(last.page)+len(last.send) != 0 {
			t.Fatalf("unexpected result: %+v", last)
		}
		c.delivered(rnClient, id, biName, true)
		c.feed(rnEvent(rnClient, "Runtime.executionContextDestroyed", map[string]any{"executionContextId": id, "executionContextUniqueId": unique}))
	}
	v := c.realm(rnClient, 1, "1", rnTarget, biWorld, false)
	c.finishInstall(v.send, 1, "1", false, "occupied")
	c.delivered(rnClient, 1, biName, false)
}

func TestBindingInstallOrders(t *testing.T) {
	for _, mode := range []string{"all-current", "first-superseded", "puppeteer-reregisters", "timeout", "detach", "pending-bound"} {
		t.Run(mode, func(t *testing.T) {
			c := biNew(t)
			if mode == "puppeteer-reregisters" {
				v := c.register(biNamed())
				c.checkedReply(v.reply, true)
				announced := c.realm(rnClient, 61, "U", rnTarget, biWorld, false)
				dup := c.register(biNamed())
				if len(dup.send) != 0 || dup.reply != nil || dup.forward != nil {
					t.Fatalf("second registration did not join install: %+v", dup)
				}
				last := c.finishInstall(announced.send, 61, "U", false, "ok")
				if len(last.page) != 1 {
					t.Fatalf("missing second registration reply: %+v", last)
				}
				c.checkedReply(last.page[0], true)
				return
			}
			c.realm(rnClient, 61, "U", rnTarget, biWorld, false)
			if mode == "all-current" || mode == "first-superseded" {
				c.realm(rnClient, 62, "V", rnTarget, biWorld, false)
				c.realm(rnClient, 63, "OTHER", rnTarget, "different", false)
				c.realm(rnNav, 64, "PRIVATE", rnTarget, biWorld, false)
				v := c.register(biNamed())
				if len(v.send) != 2 || v.forward != nil || v.reply != nil {
					t.Fatalf("current worlds: %+v", v)
				}
				ids := map[int64]string{61: "U", 62: "V"}
				for j, msg := range v.send {
					call, _, _ := rnOutbound(msg)
					var id int64
					for i := range c.g.bindingPending {
						if i.call.id == call {
							id = i.id
						}
					}
					u := ids[id]
					if u == "" {
						t.Fatalf("unexpected or duplicate install %d", id)
					}
					delete(ids, id)
					last := c.finishInstall([][]byte{msg}, id, u, false, "ok")
					if j == 0 {
						if len(last.page) != 0 {
							t.Fatal("first copy acknowledged entire registration")
						}
						if mode == "first-superseded" {
							c.realm(rnClient, id, "OTHER", rnTarget, "different", false)
						}
					} else {
						if len(last.page) != 1 {
							t.Fatal("missing final reply")
						}
						c.checkedReply(last.page[0], mode == "all-current")
					}
				}
				for _, id := range []int64{61, 62} {
					c.delivered(rnClient, id, biName, mode == "all-current")
				}
				return
			}
			if mode == "pending-bound" {
				for j := range maxBindings {
					p := biNamed()
					p["name"] = "binding" + strconv.Itoa(j)
					v := c.register(p)
					if len(v.send) != 1 {
						t.Fatalf("refused before bound: %d", j)
					}
				}
				v := c.register(biNamed())
				if v.forward != nil || len(v.send) != 0 {
					t.Fatal("wire past bound")
				}
				c.checkedReply(v.reply, false)
				return
			}
			v := c.register(biNamed())
			tree := c.checkWire(v.send, "Page.getFrameTree", nil)
			var pages [][]byte
			if mode == "detach" {
				c.g.forgetSessionLocked(rnClient)
			} else {
				c.g.flushAsync = func(_ [][]byte, p [][]byte) { pages = append(pages, p...) }
				for i := range c.g.bindingPending {
					c.g.expireBinding(i)
				}
				if len(pages) != 1 {
					t.Fatal("missing timeout refusal")
				}
				c.checkedReply(pages[0], false)
			}
			late := c.tree(tree, false)
			if late.forward != nil || len(late.page) != 0 || len(late.send) != 0 || len(c.g.bindingPending) != 0 || len(c.g.bindingRequests) != 0 {
				t.Fatalf("late reply after %s: %+v", mode, late)
			}
		})
	}
}
