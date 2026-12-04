package cdp

import (
	"bytes"
	"testing"
)

func (c *rnChrome) clearConsole(sid string) {
	c.feed(rnEvent(sid, "Runtime.executionContextsCleared", map[string]any{}))
}

func consoleOpenedTrace(t *testing.T) {
	for _, row := range []string{"hosted-unlock", "hosted-clear", "hosted-replaced", "hosted-session", "hosted-next-open", "hosted-expired"} {
		t.Run(row, func(t *testing.T) {
			c := rnNewChrome(t)
			c.attach()
			c.guardCommit()
			c.clientCommit()
			c.stopped()
			g := c.g
			nt := g.navTargets[rnTarget]
			nt.blockHistory(rnProtected)
			next := rnAway + "/unlock"
			start := map[string]any{"frameId": rnTarget, "url": next, "loaderId": "L1", "navigationType": "differentDocument"}
			for _, sid := range []string{rnClient, rnNav} {
				c.feed(rnEvent(sid, "Page.frameStartedNavigating", start))
			}
			for _, sid := range []string{rnClient, rnNav, rnClient} {
				c.clearConsole(sid)
			}
			c.commitDocument(next, "https://ordinary.test", "L1")
			c.clientCommit()
			c.clearConsole(rnNav)
			c.guardCommit()
			c.infoChanged(next, "ordinary")
			realm := func(sid string, id int, uid string, def bool) {
				c.feed(rnEvent(sid, "Runtime.executionContextCreated", map[string]any{"context": map[string]any{"id": id, "uniqueId": uid, "name": "", "origin": "https://ordinary.test", "auxData": map[string]any{"frameId": rnTarget, "isDefault": def}}}))
			}
			dom := func() { c.feed(rnEvent(rnClient, "DOM.documentUpdated", map[string]any{})) }
			realm(rnNav, 1, "DEFAULT", true)
			dom()
			realm(rnClient, 1, "DEFAULT", true)
			realm(rnNav, 2, "UTILITY", false)
			realm(rnClient, 2, "UTILITY", false)
			dom()
			for _, sid := range []string{rnClient, rnNav} {
				c.feed(rnEvent(sid, "Page.frameStoppedLoading", map[string]any{"frameId": rnTarget}))
			}
			realm(rnNav, 3, "ISOLATED", false)
			realm(rnClient, 3, "ISOLATED", false)
			c.contextOutput(rnClient, 1, true)
			opened := func(sid string) []byte { return rnEvent(sid, "Page.documentOpened", c.frameParams()) }
			c.feed(opened(rnClient))
			dom()
			raw := rnEvent(rnClient, "Runtime.consoleAPICalled", map[string]any{"executionContextId": 1, "type": "log", "args": []any{map[string]any{"type": "string", "value": "ordinary"}}})
			v := g.fromBrowser(raw)
			if len(v.forward) != 0 || len(v.page) != 0 || len(g.scrub(raw)) != 0 {
				t.Fatal("early publication")
			}
			switch row {
			case "hosted-clear":
				c.clearConsole(rnClient)
			case "hosted-replaced":
				c.commitDocument(next, "https://ordinary.test", "L2")
				c.clientCommit()
			case "hosted-session":
				s := *g.sessions[rnClient]
				g.sessions[rnClient] = &s
			case "hosted-next-open":
				c.feed(opened(rnClient))
			case "hosted-expired":
				if len(g.recoverySignals) != 1 {
					t.Fatal("not retained")
				}
				g.expireRecoverySignal(g.recoverySignals[0])
			}
			v = g.fromBrowser(opened(rnNav))
			if row == "hosted-unlock" {
				if len(v.page) != 1 || !bytes.Equal(v.page[0], raw) || !bytes.Equal(g.scrub(v.page[0]), raw) {
					t.Fatalf("expected original client event after private opened, got %q", v.page)
				}
			} else if len(v.page) != 0 {
				t.Fatalf("stale publication: %q", v.page)
			}
			v = g.fromBrowser(rnEvent(rnNav, "Runtime.consoleAPICalled", map[string]any{"executionContextId": 1}))
			if len(v.forward) != 0 || len(v.page) != 0 || len(g.recoverySignals) != 0 {
				t.Fatal("private event or duplicate publication")
			}
		})
	}
}

func consoleOrderRows(t *testing.T) {
	consoleOpenedTrace(t)
	const origin = "https://ordinary.test"
	for _, row := range []string{"client-first", "child-client-first", "hash-commit", "push-state", "uncommitted-stop", "uncommitted-fail", "unsafe-pending", "opened-ordinary", "restore-client-first", "restore-private-first", "blank-alone", "data-alone", "blank-ordinary-opener", "data-ordinary-opener", "data-read-only", "data-protected-opener", "unknown-opener", "protected-opener", "sealed-opener", "opaque-iframe", "opaque-iframe-parent-changed", "service_worker", "shared_worker", "unknown-worker-url", "protected-worker-url", "gate-seal", "gate-lock", "gate-protected"} {
		t.Run(row, func(t *testing.T) {
			c := rnNewChrome(t)
			c.attach()
			c.guardCommit()
			c.clientCommit()
			c.stopped()
			c.consoleRealm(rnClient, rnTarget, origin)
			c.contextOutput(rnClient, 7, true)
			g := c.g
			nt := g.navTargets[rnTarget]
			tg := g.targets[rnTarget]
			switch row {
			case "gate-seal", "gate-lock", "gate-protected":
				switch row {
				case "gate-seal":
					tg.url = "about:blank"
					tg.opener = "OPENER"
					tg.popupVerdict = popupUnreadable
				case "gate-lock":
					nt.documentsOnly = true
				case "gate-protected":
					tg.executingProtected = true
				}
				if g.consoleEventAllowedLocked(rnClient, "Runtime.consoleAPICalled", decodeParams(rnArgs(7))) {
					t.Fatal("new publication gate admitted a locked target")
				}
				c.contextOutput(rnClient, 7, false)
			case "client-first", "hash-commit":
				c.started(rnAway+"/next", "L2")
				c.commitDocument(rnAway+"/next", origin, "L2")
				c.clearConsole(rnClient)
				c.clientCommit()
				c.consoleRealm(rnClient, rnTarget, origin)
				c.contextOutput(rnClient, 7, false)
				c.clearConsole(rnNav)
				c.guardCommit()
				if row == "hash-commit" {
					c.infoChanged(c.url+"#section", "next")
				}
				c.contextOutput(rnClient, 7, true)
				c.legacyOutput(rnClient, true)
			case "child-client-first":
				c.clearConsole(rnClient)
				c.consoleChild(rnClient, "CHILD", rnTarget, "CL", rnAway, origin)
				c.consoleRealm(rnClient, "CHILD", origin)
				c.contextOutput(rnClient, 7, false)
				c.clearConsole(rnNav)
				c.consoleChild(rnNav, "CHILD", rnTarget, "CL", rnAway, origin)
				c.contextOutput(rnClient, 7, true)
			case "push-state":
				c.infoChanged(rnAway+"/state", "state")
				c.feed(rnEvent(rnNav, "Page.navigatedWithinDocument", map[string]any{"frameId": rnTarget, "url": rnAway + "/state", "navigationType": "historyApi"}))
				c.contextOutput(rnClient, 7, true)
				c.legacyOutput(rnClient, true)
			case "uncommitted-stop", "uncommitted-fail", "unsafe-pending":
				url := rnAway + "/download"
				if row == "unsafe-pending" {
					url = rnProtected
				}
				c.started(url, "L2")
				c.contextOutput(rnClient, 7, row != "unsafe-pending")
				if row == "uncommitted-fail" {
					c.loadingFailed("L2")
				} else {
					c.stopped()
				}
				c.legacyOutput(rnClient, true)
				c.consoleRealm(rnClient, rnTarget, origin)
				c.contextOutput(rnClient, 7, true)
			case "opened-ordinary":
				c.started(rnAway+"/next", "L2")
				c.commitDocument(rnAway+"/next", origin, "L2")
				c.clearConsole(rnClient)
				c.clientCommit()
				c.consoleRealm(rnClient, rnTarget, origin)
				c.clearConsole(rnNav)
				c.guardCommit()
				c.feed(rnEvent(rnNav, "Page.documentOpened", c.frameParams()))
				c.feed(rnEvent(rnClient, "Page.documentOpened", c.frameParams()))
				c.contextOutput(rnClient, 7, true)
				c.legacyOutput(rnClient, true)
			case "restore-client-first", "restore-private-first":
				p := c.frameParams()
				p["type"] = "BackForwardCacheRestore"
				a, b := rnClient, rnNav
				if row == "restore-private-first" {
					a, b = b, a
				}
				c.feed(rnEvent(a, "Page.frameNavigated", p))
				c.contextOutput(rnClient, 7, false)
				c.feed(rnEvent(b, "Page.frameNavigated", p))
				c.stopped()
				c.answerHeld(false)
				c.contextOutput(rnClient, 7, false)
				c.consoleRealm(rnClient, rnTarget, origin)
				c.contextOutput(rnClient, 7, true)
			case "service_worker", "shared_worker", "unknown-worker-url", "protected-worker-url":
				sid, wid := "WS", "WORKER"
				typ := row
				url := origin + "/w.js"
				if row == "unknown-worker-url" {
					url = ""
					typ = "service_worker"
				}
				if row == "protected-worker-url" {
					url = rnProtected
					typ = "shared_worker"
				}
				g.targets[wid] = &target{id: wid, typ: typ, url: url, ctx: tg.ctx}
				g.sessions[sid] = &session{id: sid, target: wid, typ: typ}
				wnt := &navTarget{target: wid, session: "PW", worker: true, done: true}
				g.navSessions[wnt.session] = wnt
				g.navTargets[wid] = wnt
				c.consoleRealm(wnt.session, "", origin)
				c.consoleRealm(sid, "", origin)
				want := row == typ
				c.contextOutput(sid, 7, want)
				c.legacyOutput(sid, want)
			default:
				id, sid, private := "CHILD", "CLIENT-CHILD", "PRIVATE-CHILD"
				u, typ, parent, opener := "about:blank", "page", "", rnTarget
				switch row {
				case "blank-alone":
					opener = ""
				case "data-alone":
					opener = ""
					u = "data:text/html,ok"
				case "data-ordinary-opener", "data-read-only", "data-protected-opener":
					u = "data:text/html,ok"
					if row == "data-protected-opener" {
						tg.protected = true
					}
				case "unknown-opener":
					opener = "UNKNOWN"
				case "protected-opener":
					tg.protected = true
				case "sealed-opener":
					tg.opener = "OTHER"
					tg.url = "about:blank"
					tg.popupVerdict = popupUnreadable
				case "opaque-iframe", "opaque-iframe-parent-changed":
					typ = "iframe"
					u = "https://cross.test/sandbox"
					parent = rnTarget
					opener = ""
				}
				child := &target{id: id, typ: typ, url: u, ctx: tg.ctx, opener: opener, parentFrame: parent, popupVerdict: popupOrdinary}
				g.targets[id] = child
				g.sessions[sid] = &session{id: sid, target: id, typ: typ}
				wnt := &navTarget{target: id, session: private, done: true, iframe: typ == "iframe", documentURL: u, loaderID: "C"}
				g.navSessions[private] = wnt
				g.navTargets[id] = wnt
				if row == "data-read-only" {
					g.consoleTreeLocked(child, encode(map[string]any{"frameTree": map[string]any{"frame": confirmFrame{ID: id, URL: u, LoaderID: "C", SecurityOrigin: "://"}}}))
				} else {
					c.consoleChild(private, id, parent, "C", u, "://")
				}
				c.consoleChild(sid, id, parent, "C", u, "://")
				if consoleBlank(u) && opener != "" {
					child.popupVerdict = popupOrdinary
				}
				if wnt.confirm != nil {
					wnt.confirm.settle(false)
				}
				c.consoleRealm(sid, id, "://")
				want := row != "protected-opener" && row != "unknown-opener" && row != "sealed-opener" && row != "data-read-only" && row != "data-protected-opener"
				c.contextOutput(sid, 7, want)
				if row == "opaque-iframe-parent-changed" {
					tg.protected = true
					c.contextOutput(sid, 7, false)
				}
			}
		})
	}
}

func consoleEvidenceRows(t *testing.T) {
	for _, row := range []string{"protected-root-evidence", "opaque-default-on-http", "placeholder-while-pending", "owner-lock-after-placement", "same-loader-restore-copies"} {
		t.Run(row, func(t *testing.T) {
			c := rnNewChrome(t)
			c.attach()
			c.guardCommit()
			c.clientCommit()
			c.stopped()
			g := c.g
			tg := g.targets[rnTarget]
			nt := g.navTargets[rnTarget]
			root := tg.console.frames[tg.id]
			switch row {
			case "protected-root-evidence":
				d := *root
				d.frame.URL = "about:blank"
				d.frame.SecurityOrigin = rnProtected
				if g.consoleRootEvidenceLocked(tg, &d) {
					t.Fatal("protected origin verified for a blank root")
				}
			case "opaque-default-on-http":
				c.consoleRealm(rnClient, rnTarget, "://")
				c.contextOutput(rnClient, 7, false)
			case "placeholder-while-pending":
				clear(tg.console.frames)
				c.started(rnAway+"/next", "L2")
				c.consoleRealm(rnClient, rnTarget, "https://ordinary.test")
				if tg.console.frames[rnTarget] != nil {
					t.Fatal("placeholder minted during navigation")
				}
			case "owner-lock-after-placement":
				o := &target{id: "CHILD", ctx: tg.ctx, typ: "iframe", parentFrame: tg.id, url: rnAway}
				g.targets[o.id] = o
				guard := &navTarget{target: o.id, session: "CHILD-PRIVATE", done: true, iframe: true}
				g.navTargets[o.id] = guard
				g.navSessions[guard.session] = guard
				g.recordConsoleFrameLocked(o, confirmFrame{ID: o.id, ParentID: tg.id, URL: rnAway, SecurityOrigin: "://", LoaderID: "CL"}, true, false, false)
				if g.consoleFrameLocked(o, o.id, false) == nil {
					t.Fatal("not placed")
				}
				nt.documentsOnly = true
				if g.consoleFrameLocked(o, o.id, false) != nil {
					t.Fatal("parent lock ignored")
				}
			case "same-loader-restore-copies":
				p := c.frameParams()
				p["type"] = "BackForwardCacheRestore"
				c.feed(rnEvent(rnNav, "Page.frameNavigated", p))
				c.consoleRealm(rnClient, rnTarget, "https://ordinary.test")
				c.contextOutput(rnClient, 7, true)
				c.feed(rnEvent(rnClient, "Page.frameNavigated", p))
				c.contextOutput(rnClient, 7, true)
			}
		})
	}
}

func rnArgs(id int) []byte { return encode(map[string]any{"executionContextId": id}) }
