package cdp

import (
	"bytes"
	"encoding/json"
	"testing"
)

func (c *rnChrome) localCommit(session, frame, parent, loader string) {
	c.feed(rnEvent(session, "Page.frameNavigated", map[string]any{"type": "Navigation", "frame": map[string]any{"id": frame, "parentId": parent, "loaderId": loader, "url": "https://ordinary.test/child", "securityOrigin": "https://ordinary.test"}}))
}

func bindingEvidenceRows(t *testing.T) {
	for _, hazard := range []string{"opaque-origin", "protected-origin", "protected-url", "error-url", "unreachable", "root-not-current", "frame-protected", "wrong-parent", "default-opaque", "root-not-ready", "guard-failed", "pending-confirm-receipt", "lock-receipt", "seal-receipt"} {
		t.Run(hazard, func(t *testing.T) {
			c := rnNewChrome(t)
			c.attach()
			c.guardCommit()
			c.clientCommit()
			c.stopped()
			g := c.g
			tg, nt := g.targets[rnTarget], g.navTargets[rnTarget]
			f := confirmFrame{ID: "CHILD", ParentID: rnTarget, LoaderID: "CL", URL: rnAway, SecurityOrigin: "https://ordinary.test"}
			switch hazard {
			case "protected-origin", "opaque-origin", "protected-url", "error-url", "unreachable", "root-not-current":
				switch hazard {
				case "protected-origin":
					f.SecurityOrigin = "https://seven.sliccy.ai"
				case "opaque-origin":
					f.SecurityOrigin = "://"
				case "protected-url":
					f.URL = rnProtected
				case "error-url":
					f.URL = rnChromeError
				case "unreachable":
					f.UnreachableURL = rnProtected
				case "root-not-current":
					nt.unsure = true
				}
				c.feed(rnEvent(rnNav, "Page.frameNavigated", map[string]any{"frame": f}))
				if tg.bindingChildren[f.ID] != nil {
					t.Fatalf("%s minted a child receipt", hazard)
				}
			case "frame-protected", "wrong-parent":
				c.localCommit(rnNav, f.ID, rnTarget, f.LoaderID)
				if g.bindingPlaceLocked(tg, f.ID).root.target == nil {
					t.Fatal("child not placed")
				}
				if hazard == "frame-protected" {
					g.childFrames[f.ID] = rnProtected
				} else {
					g.frameParents[f.ID] = "OTHER"
				}
				if g.bindingPlaceLocked(tg, f.ID).root.target != nil {
					t.Fatal("contradictory frame still placed")
				}
			case "default-opaque":
				c.feed(rnEvent(rnClient, "Runtime.executionContextCreated", map[string]any{"context": map[string]any{"id": 61, "uniqueId": "OPAQUE", "origin": "://", "name": "", "auxData": map[string]any{"frameId": rnTarget, "isDefault": true}}}))
				if g.bindingPublishableLocked(rnClient, 61) {
					t.Fatal("opaque default has ordinary placement")
				}
				c.bindingDelivery(rnClient, false)
			default:
				c.bindingRealm(rnClient, rnTarget)
				if !g.bindingPublishableLocked(rnClient, 61) {
					t.Fatal("no ordinary binding receipt")
				}
				switch hazard {
				case "root-not-ready":
					nt.done = false
				case "guard-failed":
					nt.failed = true
				case "pending-confirm-receipt":
					nt.confirm = &navTarget{}
				case "lock-receipt":
					nt.documentsOnly = true
				case "seal-receipt":
					tg.url = "about:blank"
					tg.opener = "OPENER"
					tg.popupVerdict = popupUnreadable
				}
				if g.bindingPublishableLocked(rnClient, 61) {
					t.Fatal("binding receipt survived " + hazard)
				}
			}
		})
	}
}

func (c *rnChrome) bindingRealm(sid, frame string) {
	c.feed(rnEvent(sid, "Runtime.executionContextCreated", map[string]any{"context": map[string]any{"id": 61, "uniqueId": "ORDER-61", "origin": "https://ordinary.test", "name": "utility", "auxData": map[string]any{"isDefault": false, "frameId": frame}}}))
}

func (c *rnChrome) assumeInstalled(sid string) {
	g := c.g
	s := g.shown[rnTarget]
	if s == nil || s.contexts[61] == nil {
		return
	}
	sc := s.contexts[61]
	owner := bindingOwner{sid, "ordinaryBinding"}
	if sc.installed == nil {
		sc.installed = map[bindingOwner]*bindingInstall{}
	}
	sc.isolated = !sc.defaultWorld
	sc.installed[owner] = &bindingInstall{owner: owner, session: g.sessions[sid], id: 61, context: sc, unique: sc.unique, place: sc.bindings[sid], ack: true}
}

func (c *rnChrome) bindingDelivery(sid string, want bool) {
	c.assumeInstalled(sid)
	c.t.Helper()
	raw := rnEvent(sid, "Runtime.bindingCalled", map[string]any{"executionContextId": 61, "name": "ordinaryBinding", "payload": "test-value"})
	v := c.g.fromBrowser(raw)
	written := c.g.scrub(raw)
	if len(v.page) != 0 || want && (!bytes.Equal(v.forward, raw) || !bytes.Equal(written, raw)) || !want && (len(v.forward) != 0 || len(written) != 0) {
		c.t.Fatalf("%s: expected binding at receipt and write=%t, got %s", sid, want, v.forward)
	}
}

func (c *rnChrome) secondBindingSession() string {
	const sid = "SECOND"
	cmd := &command{id: 71, method: "Target.attachToTarget", params: map[string]any{"targetId": rnTarget, "flatten": true}}
	v := c.g.fromCommand(cmd, cmd.id, true)
	if v.reply != nil {
		c.t.Fatalf("second attach: %s", v.reply)
	}
	c.outbound(v.send)
	c.feed(rnEvent("", "Target.attachedToTarget", map[string]any{"sessionId": sid, "targetInfo": c.targetInfo()["targetInfo"]}))
	c.feed(encode(map[string]any{"id": cmd.id, "result": map[string]any{"sessionId": sid}}))
	if c.g.sessions[sid] == nil {
		c.t.Fatal("second session not attached")
	}
	return sid
}

func (c *rnChrome) historySuccessor(loader string) {
	c.t.Helper()
	nt := c.g.navTargets[rnTarget]
	nt.blockHistory(rnProtected)
	c.started(rnAway, loader)
	c.commitDocument(rnAway, "https://ordinary.test", loader)
	c.guardCommit()
	c.clientCommit()
	if c.info != rnAway {
		c.infoChanged(rnAway, "away")
	}
	c.stopped()
	c.answerHeld(false)
	if !nt.historyLocked || c.g.historyLockActive(nt) || nt.window.loader != loader {
		c.t.Fatal("fixture: history-locked successor not verified")
	}
}

func (c *rnChrome) sameDocument(url string, sessions ...string) {
	kind := "fragment"
	if url == rnAway+"/state" {
		kind = "historyApi"
	}
	for _, sid := range sessions {
		c.feed(rnEvent(sid, "Page.frameStartedNavigating", map[string]any{"frameId": rnTarget, "loaderId": c.loader, "url": url, "navigationType": "sameDocument"}))
		c.feed(rnEvent(sid, "Page.navigatedWithinDocument", map[string]any{"frameId": rnTarget, "url": url, "navigationType": kind}))
	}
}

func bindingConfirmedHistory(t *testing.T) {
	for _, frame := range []string{rnTarget, "LOCAL"} {
		t.Run("history-api-two-clients-"+frame, func(t *testing.T) {
			c := rnNewChrome(t)
			c.attach()
			c.guardCommit()
			c.clientCommit()
			c.stopped()
			second := c.secondBindingSession()
			c.historySuccessor("L1")
			if frame != rnTarget {
				c.localCommit(rnNav, frame, rnTarget, "CL")
			}
			for _, sid := range []string{rnClient, second} {
				c.bindingRealm(sid, frame)
				c.bindingDelivery(sid, true)
			}
			next := rnAway + "/state"
			c.commitDocument(next, "https://ordinary.test", "L1")
			c.infoChanged(next, "away")
			c.feed(rnEvent(rnClient, "Target.attachedToTarget", map[string]any{"sessionId": "WORKER", "targetInfo": map[string]any{"targetId": "W", "type": "worker", "url": "https://ordinary.test/worker.js", "openerId": rnTarget, "browserContextId": "CTX"}}))
			if d := c.g.targets[rnTarget].ordinaryDocument; d.url != next || !d.current(c.g.navTargets[rnTarget]) {
				t.Fatalf("fixture: worker did not confirm updated URL: %+v", d)
			}
			c.sameDocument(next, rnClient, second)
			c.bindingDelivery(rnClient, false)
			c.bindingDelivery(second, false)
			c.sameDocument(next, rnNav)
			c.bindingDelivery(rnClient, true)
			c.bindingDelivery(second, true)
		})
	}
}

func bindingHistoryRows(t *testing.T) {
	bindingConfirmedHistory(t)
	for _, mode := range []string{"history-same-document-root", "history-same-document-child", "history-same-document-hint-first", "history-same-document-client-only", "history-same-document-stale"} {
		t.Run(mode, func(t *testing.T) {
			c := rnNewChrome(t)
			c.attach()
			c.guardCommit()
			c.clientCommit()
			c.stopped()
			c.answerHeld(false)
			c.historySuccessor("L1")
			nt := c.g.navTargets[rnTarget]
			frame := rnTarget
			if mode == "history-same-document-child" {
				frame = "LOCAL"
				c.localCommit(rnNav, frame, rnTarget, "CL")
			}
			c.bindingRealm(rnClient, frame)
			c.bindingDelivery(rnClient, true)
			switch mode {
			case "history-same-document-hint-first":
				c.infoChanged(rnAway+"#next", "away")
				c.bindingDelivery(rnClient, false)
				c.sameDocument(rnAway+"#next", rnNav, rnClient)
			case "history-same-document-client-only":
				c.sameDocument(rnAway+"#next", rnClient)
				if nt.documentURL != rnAway {
					t.Fatal("client-only same-document event moved the ordinary document")
				}
				c.bindingDelivery(rnClient, true)
				c.infoChanged(rnAway+"#next", "away")
				c.bindingDelivery(rnClient, false)
				return
			case "history-same-document-stale":
				c.historySuccessor("L2")
				c.bindingDelivery(rnClient, false)
				c.sameDocument(rnAway+"#next", rnNav, rnClient)
				c.infoChanged(rnAway+"#next", "away")
				if nt.documentURL != rnAway+"#next" {
					t.Fatal("fixture: same-document change not verified")
				}
				c.bindingDelivery(rnClient, false)
				return
			default:
				c.sameDocument(rnAway+"#next", rnNav, rnClient)
				c.infoChanged(rnAway+"#next", "away")
			}
			if nt.documentURL != rnAway+"#next" || c.g.historyLockActive(nt) {
				t.Fatal("fixture: same-document change not verified")
			}
			c.bindingDelivery(rnClient, true)
			c.sameDocument(rnAway+"/state", rnClient, rnNav)
			c.infoChanged(rnAway+"/state", "away")
			c.bindingDelivery(rnClient, true)
			c.historySuccessor("L2")
			c.bindingDelivery(rnClient, false)
		})
	}
}

func bindingOrderRows(t *testing.T) {
	for _, order := range []string{"root-client-first", "two-clients", "same-loader-restore", "root-url-roundtrip", "child-client-first", "child-client-contradicts", "same-document-start", "child-start-and-corroborate", "pending-context-needs-new-announcement", "child-opened-needs-new-announcement"} {
		t.Run(order, func(t *testing.T) {
			c := rnNewChrome(t)
			c.attach()
			c.guardCommit()
			c.clientCommit()
			c.stopped()
			const child = "LOCAL"
			switch order {
			case "root-client-first", "two-clients":
				second := ""
				if order == "two-clients" {
					second = c.secondBindingSession()
				}
				c.started(rnAway+"/next", "L1")
				c.commitDocument(rnAway+"/next", "https://ordinary.test", "L1")
				c.clientCommit()
				c.bindingRealm(rnClient, rnTarget)
				c.guardCommit()
				c.bindingRealm(rnNav, rnTarget)
				if second != "" {
					c.feed(rnEvent(second, "Page.frameNavigated", c.frameParams()))
					c.bindingRealm(second, rnTarget)
				}
				c.stopped()
				c.bindingDelivery(rnClient, true)
				if second != "" {
					c.bindingDelivery(second, true)
				}
			case "same-loader-restore", "root-url-roundtrip":
				c.bindingRealm(rnClient, rnTarget)
				c.bindingDelivery(rnClient, true)
				if order == "same-loader-restore" {
					p := c.frameParams()
					p["type"] = "BackForwardCacheRestore"
					c.feed(rnEvent(rnNav, "Page.frameNavigated", p))
				} else {
					c.commitDocument(rnAway+"/new", "https://ordinary.test", "L0")
					c.guardCommit()
					c.commitDocument(rnAway, "https://ordinary.test", "L0")
					c.guardCommit()
				}
				c.stopped()
				c.answerHeld(false)
				c.bindingDelivery(rnClient, false)
				c.bindingRealm(rnClient, rnTarget)
				c.bindingDelivery(rnClient, true)
			case "child-client-first":
				c.localCommit(rnClient, child, rnTarget, "CL")
				c.bindingRealm(rnClient, child)
				c.bindingDelivery(rnClient, false)
				c.localCommit(rnNav, child, rnTarget, "CL")
				c.bindingDelivery(rnClient, true)
			case "child-client-contradicts":
				c.localCommit(rnNav, child, rnTarget, "CL")
				c.bindingRealm(rnClient, child)
				c.bindingDelivery(rnClient, true)
				c.localCommit(rnClient, child, rnTarget, "OTHER")
				c.bindingDelivery(rnClient, false)
				c.localCommit(rnNav, child, rnTarget, "OTHER")
				c.bindingDelivery(rnClient, false)
			case "same-document-start", "child-start-and-corroborate":
				c.localCommit(rnNav, child, rnTarget, "CL")
				c.bindingRealm(rnClient, child)
				typ := "sameDocument"
				if order != "same-document-start" {
					typ = "differentDocument"
				}
				c.feed(rnEvent(rnClient, "Page.frameStartedNavigating", map[string]any{"frameId": child, "loaderId": "CL", "navigationType": typ, "url": rnAway + "#anchor"}))
				if typ == "differentDocument" {
					c.localCommit(rnNav, child, rnTarget, "CL")
				}
				c.bindingDelivery(rnClient, typ == "sameDocument")
			case "pending-context-needs-new-announcement":
				c.started(rnAway+"/next", "L1")
				c.bindingRealm(rnClient, rnTarget)
				c.bindingDelivery(rnClient, false)
				c.commitDocument(rnAway+"/next", "https://ordinary.test", "L1")
				c.guardCommit()
				c.clientCommit()
				c.stopped()
				c.bindingDelivery(rnClient, false)
				c.bindingRealm(rnClient, rnTarget)
				c.bindingDelivery(rnClient, true)
			case "child-opened-needs-new-announcement":
				c.localCommit(rnNav, child, rnTarget, "CL")
				c.bindingRealm(rnClient, child)
				c.feed(rnEvent(rnNav, "Page.documentOpened", map[string]any{"frame": map[string]any{"id": child, "parentId": rnTarget, "loaderId": "CL", "url": "https://ordinary.test/child", "securityOrigin": "https://ordinary.test"}}))
				c.bindingDelivery(rnClient, false)
				c.bindingRealm(rnClient, child)
				c.bindingDelivery(rnClient, true)
			}
		})
	}
}

func TestBindingPublication(t *testing.T) {
	bindingOrderRows(t)
	bindingEvidenceRows(t)
	bindingHistoryRows(t)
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
			c.assumeInstalled(rnClient)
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
