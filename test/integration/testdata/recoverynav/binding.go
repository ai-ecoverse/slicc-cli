package cdp

import (
	"bytes"
	"encoding/json"
	"testing"
)

func (c *rnChrome) localCommit(session, frame, parent, loader string) {
	c.feed(rnEvent(session, "Page.frameNavigated", map[string]any{"type": "Navigation", "frame": map[string]any{"id": frame, "parentId": parent, "loaderId": loader, "url": "https://ordinary.test/child", "securityOrigin": "https://ordinary.test"}}))
}

func TestBindingPublication(t *testing.T) {
	const origin = "https://ordinary.test"
	const ctx = 61
	for _, mode := range []string{"ordinary", "unknown-context", "destroyed-context", "hidden-extension", "unplaced-frame", "missing-frame", "other-session-only", "pending-navigation", "pending-confirm", "sealed", "same-url-new-loader", "ordinary-child", "client-only-child", "child-navigation", "child-detached", "child-new-loader", "ancestor-replaced", "ordinary-grandchild", "write-after-navigation"} {
		t.Run(mode, func(t *testing.T) {
			c := rnNewChrome(t)
			c.attach()
			c.commitDocument(rnAway, origin, "L0")
			c.guardCommit()
			c.clientCommit()
			c.stopped()
			c.answerHeld(false)
			target := c.g.targets[rnTarget]
			if !c.g.verifiedOwnOrdinaryLocked(target) {
				t.Fatal("fixture: ordinary root not independently verified")
			}
			frame, realmOrigin := rnTarget, origin
			switch mode {
			case "ordinary-child", "client-only-child", "child-navigation", "child-detached", "child-new-loader", "ordinary-grandchild", "ancestor-replaced":
				frame = "LOCAL"
				session := rnNav
				if mode == "client-only-child" {
					session = rnClient
				}
				c.localCommit(session, frame, rnTarget, "CHILD-L1")
				if mode == "ordinary-grandchild" || mode == "ancestor-replaced" {
					frame = "INNER"
					c.localCommit(rnNav, frame, "LOCAL", "INNER-L1")
				}
			case "unplaced-frame":
				frame = "UNPLACED"
			case "missing-frame":
				frame = ""
			case "hidden-extension":
				realmOrigin = "chrome-extension://aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
			}
			context := map[string]any{"id": ctx, "uniqueId": "REALM-61", "origin": realmOrigin, "name": "isolated", "auxData": map[string]any{"isDefault": false, "frameId": frame}}
			if mode != "unknown-context" {
				c.feed(rnEvent(rnNav, "Runtime.executionContextCreated", map[string]any{"context": context}))
				if mode != "other-session-only" {
					c.feed(rnEvent(rnClient, "Runtime.executionContextCreated", map[string]any{"context": context}))
				}
			}
			switch mode {
			case "destroyed-context":
				c.feed(rnEvent(rnClient, "Runtime.executionContextDestroyed", map[string]any{"executionContextId": ctx, "executionContextUniqueId": "REALM-61"}))
			case "pending-navigation":
				c.started(rnAway+"/next", "L2")
				if c.g.verifiedOwnOrdinaryLocked(target) {
					t.Fatal("fixture: root still verified during navigation")
				}
			case "child-navigation":
				c.feed(rnEvent(rnNav, "Page.frameStartedNavigating", map[string]any{"frameId": frame, "loaderId": "CHILD-L2", "url": origin + "/next-child", "navigationType": "differentDocument"}))
			case "child-detached":
				c.feed(rnEvent(rnNav, "Page.frameDetached", map[string]any{"frameId": frame, "reason": "remove"}))
			case "child-new-loader", "ancestor-replaced":
				c.localCommit(rnNav, "LOCAL", rnTarget, "CHILD-L2")
			case "same-url-new-loader":
				c.started(rnAway, "L2")
				c.commitDocument(rnAway, origin, "L2")
				c.guardCommit()
				c.clientCommit()
				c.stopped()
				c.answerHeld(false)
				if !c.g.verifiedOwnOrdinaryLocked(target) {
					t.Fatal("fixture: replacement did not settle")
				}
			case "pending-confirm":
				c.hold = true
				c.infoChanged(rnProtected, "failed")
				nt := c.g.navTargets[rnTarget]
				if nt.confirm == nil || nt.confirm.done {
					t.Fatal("fixture: no pending confirmation")
				}
			case "sealed":
				c.failLoad(rnProtected)
				if c.g.sealedSessionLocked(rnClient) == nil {
					t.Fatal("fixture: root not sealed")
				}
			}
			raw := rnEvent(rnClient, "Runtime.bindingCalled", map[string]any{"executionContextId": ctx, "name": "ordinaryBinding", "payload": "test-value"})
			v := c.g.fromBrowser(raw)
			want := mode == "ordinary" || mode == "ordinary-child" || mode == "ordinary-grandchild"
			if admitted := bytes.Equal(v.forward, raw); admitted != (want || mode == "write-after-navigation") {
				t.Errorf("binding admitted=%t", admitted)
			}
			if mode == "write-after-navigation" {
				c.started(rnAway+"/next", "L2")
			}
			count := 0
			for _, msg := range append(v.page, v.forward) {
				got := c.g.scrub(msg)
				var event message
				if len(got) > 0 && json.Unmarshal(got, &event) == nil && event.Method == "Runtime.bindingCalled" {
					count++
					if !bytes.Equal(got, raw) {
						t.Errorf("binding payload changed: %s", got)
					}
				}
			}
			if want && count != 1 || !want && count != 0 {
				t.Errorf("%d binding events reached the client, want delivery=%t", count, want)
			}
		})
	}
}
