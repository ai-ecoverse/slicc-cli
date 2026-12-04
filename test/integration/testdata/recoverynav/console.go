package cdp

import (
	"bytes"
	"encoding/json"
	"testing"
)

func (c *rnChrome) consoleRealm(sid, frame, origin string) {
	c.feed(rnEvent(sid, "Runtime.executionContextCreated", map[string]any{"context": map[string]any{"id": 7, "uniqueId": "REALM", "origin": origin, "auxData": map[string]any{"frameId": frame, "isDefault": true}}}))
}

func (c *rnChrome) requireConsole(sid, method string, p map[string]any, want bool) {
	c.t.Helper()
	raw := rnEvent(sid, method, p)
	v := c.g.fromBrowser(raw)
	write := c.g.scrub(raw)
	if want && (!bytes.Equal(v.forward, raw) || !bytes.Equal(write, raw)) || !want && (len(v.forward) != 0 || len(write) != 0) || len(v.page) != 0 {
		c.t.Fatalf("%s: want delivery=%t, dispatch=%s page=%q write=%s", method, want, v.forward, v.page, write)
	}
}

func (c *rnChrome) contextOutput(sid string, id int, want bool) {
	c.t.Helper()
	c.requireConsole(sid, "Runtime.consoleAPICalled", map[string]any{"type": "log", "args": []any{map[string]any{"value": "ordinary"}}, "executionContextId": id}, want)
	c.requireConsole(sid, "Runtime.exceptionThrown", map[string]any{"exceptionDetails": map[string]any{"executionContextId": id, "text": "Uncaught"}}, want)
}

func (c *rnChrome) legacyOutput(sid string, want bool) {
	c.t.Helper()
	c.requireConsole(sid, "Console.messageAdded", map[string]any{"message": map[string]any{"url": rnAway, "text": "ordinary"}}, want)
	c.requireConsole(sid, "Log.entryAdded", map[string]any{"entry": map[string]any{"url": rnAway, "text": "ordinary"}}, want)
}

func (c *rnChrome) consoleChild(sid, id, parent, loader, url, origin string) {
	c.feed(rnEvent(sid, "Page.frameNavigated", map[string]any{"type": "Navigation", "frame": map[string]any{"id": id, "parentId": parent, "loaderId": loader, "url": url, "securityOrigin": origin}}))
}

func TestConsolePublication(t *testing.T) {
	consoleOrderRows(t)
	consoleEvidenceRows(t)
	const origin = "https://ordinary.test"
	for _, row := range []string{"root", "opened-current", "opened-after-clear", "opened-client-first", "unannounced", "zero", "missing-frame", "unplaced", "private-only", "destroyed", "cleared", "different-session", "replaced-session", "missing-details", "unknown-details", "unknown-top", "setup", "seal", "pending-confirm", "old-document", "new-context-during-navigation", "commit", "write-after-commit", "initial-blank", "client-attach-only", "sandbox", "data", "client-commit-only", "child-unload", "child-commit", "parent-replaced", "foreign-target", "child-protected", "legacy-ordinary", "legacy-incomplete", "legacy-overflow", "legacy-missing-frame", "worker", "unknown-owner", "protected-worker", "lost-worker", "worker-entry", "sessionless"} {
		t.Run(row, func(t *testing.T) {
			c := rnNewChrome(t)
			c.attach()
			c.guardCommit()
			c.clientCommit()
			c.stopped()
			c.answerHeld(false)
			g := c.g
			nt := g.navTargets[rnTarget]
			tg := g.targets[rnTarget]
			sid, frame, o := rnClient, rnTarget, origin
			switch row {
			case "opened-current", "opened-after-clear", "opened-client-first":
				c.historySuccessor("L2")
				c.consoleRealm(rnNav, frame, o)
			case "missing-frame":
				frame = ""
			case "unplaced", "legacy-missing-frame":
				frame = "UNKNOWN"
			case "private-only":
				sid = rnNav
			case "setup":
				nt.done = false
			case "initial-blank", "client-attach-only", "legacy-incomplete":
				frame = "CHILD"
				s := rnNav
				if row != "initial-blank" {
					s = rnClient
				}
				c.feed(rnEvent(s, "Page.frameAttached", map[string]any{"frameId": frame, "parentFrameId": rnTarget}))
			case "sandbox", "data", "client-commit-only", "child-unload", "child-commit", "parent-replaced", "foreign-target", "child-protected", "legacy-ordinary":
				frame = "CHILD"
				s := rnNav
				if row == "client-commit-only" {
					s = rnClient
				}
				u := rnAway
				if row == "data" {
					u = "data:text/html,test"
				}
				if row == "sandbox" || row == "data" {
					o = "://"
				}
				if row == "child-protected" {
					u = rnProtected
				}
				c.consoleChild(s, frame, rnTarget, "CL", u, o)
				if row == "parent-replaced" {
					c.consoleChild(rnNav, "INNER", frame, "IL", rnAway, origin)
					frame = "INNER"
				}
				if row == "foreign-target" {
					g.targets[frame] = &target{id: frame, typ: "iframe", url: rnAway}
				}
			case "new-context-during-navigation":
				c.started(rnAway+"/next", "L1")
			case "worker", "unknown-owner", "protected-worker", "lost-worker", "worker-entry":
				wid := "WORKER"
				sid = "WS"
				frame = ""
				g.targets[wid] = &target{id: wid, typ: "worker", url: origin + "/w.js", opener: rnTarget, ctx: tg.ctx}
				g.sessions[sid] = &session{id: sid, target: wid, typ: "worker"}
				wnt := &navTarget{target: wid, session: "PRIVATE-W", worker: true, done: true}
				g.navSessions[wnt.session] = wnt
				g.navTargets[wid] = wnt
				if row == "unknown-owner" {
					g.targets[wid].opener = "UNPLACED"
				}
				c.consoleRealm(wnt.session, frame, o)
			}
			if row != "unannounced" {
				c.consoleRealm(sid, frame, o)
			}
			want := false
			id := 7
			if sid == rnNav {
				sid = rnClient
			}
			switch row {
			case "root", "initial-blank", "data", "sandbox", "worker":
				want = true
			case "opened-current", "opened-after-clear", "opened-client-first":
				c.contextOutput(sid, 7, true)
				if row == "opened-after-clear" {
					c.feed(rnEvent(sid, "Runtime.executionContextsCleared", map[string]any{}))
				}
				if row == "opened-client-first" {
					c.feed(rnEvent(sid, "Page.documentOpened", c.frameParams()))
					c.contextOutput(sid, 7, false)
				}
				c.feed(rnEvent(rnNav, "Page.documentOpened", c.frameParams()))
				if row != "opened-client-first" {
					c.feed(rnEvent(sid, "Page.documentOpened", c.frameParams()))
				}
				want = row != "opened-after-clear"
			case "zero":
				id = 0
			case "different-session":
				sid = c.secondBindingSession()
			case "replaced-session":
				replacement := *g.sessions[sid]
				g.sessions[sid] = &replacement
			case "destroyed":
				c.feed(rnEvent(sid, "Runtime.executionContextDestroyed", map[string]any{"executionContextId": 7, "executionContextUniqueId": "REALM"}))
			case "cleared":
				c.feed(rnEvent(sid, "Runtime.executionContextsCleared", map[string]any{}))
			case "pending-confirm":
				c.hold = true
				c.infoChanged(rnProtected, "confirm")
			case "seal":
				c.failLoad(rnProtected)
			case "old-document":
				c.started(rnAway+"/next", "L1")
				want = true
			case "child-unload":
				c.feed(rnEvent(rnNav, "Page.frameStartedNavigating", map[string]any{"frameId": "CHILD", "url": rnAway, "loaderId": "CL2", "navigationType": "differentDocument"}))
				want = true
			case "child-commit", "parent-replaced":
				c.consoleChild(rnNav, "CHILD", rnTarget, "CL2", rnAway, origin)
			case "commit", "write-after-commit":
				raw := rnEvent(sid, "Runtime.consoleAPICalled", map[string]any{"executionContextId": id})
				if !bytes.Equal(g.fromBrowser(raw).forward, raw) {
					t.Fatal("missing ordinary event")
				}
				c.commitDocument(rnAway, origin, "L1")
				c.clientCommit()
				if row == "write-after-commit" {
					if len(g.scrub(raw)) != 0 {
						t.Fatal("late write passed")
					}
					return
				}
				c.guardCommit()
			case "missing-details", "unknown-details", "unknown-top":
				p := map[string]any{"executionContextId": 7, "exceptionDetails": map[string]any{}}
				if row == "unknown-details" {
					p["exceptionDetails"] = map[string]any{"executionContextId": 8}
				}
				if row == "unknown-top" {
					p["executionContextId"] = 8
					p["exceptionDetails"] = map[string]any{"executionContextId": 7}
				}
				c.requireConsole(sid, "Runtime.exceptionThrown", p, false)
				return
			case "legacy-incomplete", "legacy-missing-frame", "legacy-overflow", "legacy-ordinary":
				if row == "legacy-overflow" {
					tg.console.full = true
				}
				c.legacyOutput(sid, row == "legacy-ordinary")
				return
			case "sessionless":
				c.legacyOutput("", false)
				return
			case "protected-worker":
				g.targets["WORKER"].workerOwnProtected = true
			case "lost-worker":
				g.targets["WORKER"].workerWitness = nil
			case "worker-entry":
				c.requireConsole(rnClient, "Log.entryAdded", map[string]any{"entry": map[string]any{"workerId": "WORKER"}}, true)
				c.requireConsole(rnClient, "Log.entryAdded", map[string]any{"entry": map[string]any{"workerId": "OTHER"}}, false)
				return
			}
			c.contextOutput(sid, id, want)
		})
	}
}

func TestConsoleSetupTree(t *testing.T) {
	for _, row := range []string{"existing", "changed"} {
		t.Run(row, func(t *testing.T) {
			c := rnNewChrome(t)
			c.attach()
			nt := c.g.navTargets[rnTarget]
			c.hold = true
			c.consoleRealm(rnClient, rnTarget, "https://ordinary.test")
			c.contextOutput(rnClient, 7, false)
			c.outbound(c.g.sampleConsoleTreeLocked(nt))
			if len(c.held) != 1 {
				t.Fatal("no private setup read")
			}
			if row == "changed" {
				c.feed(rnEvent(rnNav, "Page.frameAttached", map[string]any{"frameId": "CHILD", "parentFrameId": rnTarget}))
			}
			var f map[string]any
			_ = json.Unmarshal(c.frameTreeAnswer(c.held[0], rnNav), &f)
			c.feed(encode(f))
			c.contextOutput(rnClient, 7, row == "existing")
		})
	}
}
