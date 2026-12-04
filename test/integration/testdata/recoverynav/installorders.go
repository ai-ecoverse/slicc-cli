package cdp

import (
	"strconv"
	"testing"
)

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
