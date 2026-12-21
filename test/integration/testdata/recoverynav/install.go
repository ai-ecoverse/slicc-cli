package cdp

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

const biName = "ordinaryBinding"
const biWorld = "puppeteer:isolated_world:test"

type biWire struct {
	*rnChrome
	replyID   int64
	announced bool
}

func biNew(t *testing.T) *biWire {
	c := rnNewChrome(t)
	c.attach()
	c.guardCommit()
	c.clientCommit()
	c.stopped()
	c.answerHeld(false)
	t.Cleanup(c.g.releaseAllocations)
	return &biWire{rnChrome: c}
}
func biLate(t *testing.T, mode string) *biWire {
	c := rnNewChrome(t)
	c.attach()
	t.Cleanup(c.g.releaseAllocations)
	nt := c.g.navTargets[rnTarget]
	nt.done, nt.ready, nt.documentURL, nt.loaderID, nt.securityOrigin = false, make(chan struct{}), "", "", ""
	if c.g.bindingRootReadyLocked(c.g.targets[rnTarget]) {
		t.Fatal("fixture: the root is ready before the attach-time read")
	}
	switch mode {
	case "late-protected-origin", "late-context-first-protected-origin":
		c.origin = "https://seven.sliccy.ai"
	case "late-unreachable":
		c.unreachable = rnProtected
	}
	if mode == "late-error" || mode == "late-raced" || strings.HasPrefix(mode, "late-context-first") {
		c.hold = true
	}
	var info message
	if json.Unmarshal(encode(map[string]any{"id": 1, "result": c.targetInfo()}), &info) != nil {
		t.Fatal("fixture: target info")
	}
	c.outbound(c.g.initialTargetInfoLocked(nt, info, historyClean, false, nt.commits))
	announced := false
	switch mode {
	case "late-context-first", "late-context-first-protected-origin":
		(&biWire{rnChrome: c}).realm(rnClient, 61, "U", rnTarget, "", true)
		if c.g.bindingRootReadyLocked(c.g.targets[rnTarget]) || c.g.bindingPublishableLocked(rnClient, 61) {
			t.Fatal("fixture: the root context was placed before the attach-time read answered")
		}
		c.hold = false
		c.answerHeld(false)
		announced = true
	case "late-error":
		c.answerHeld(true)
	case "late-raced":
		held := c.held
		c.held, c.hold = nil, false
		old := *c
		(&biWire{rnChrome: c}).ordinaryNext()
		for _, id := range held {
			c.feed(old.frameTreeAnswer(id, rnNav))
		}
	}
	ready := mode == "late" || mode == "late-raced" || mode == "late-context-first"
	committed := map[bool]string{true: c.loader}[mode == "late-raced"]
	if nt.loaderID != committed || !nt.done || c.g.bindingRootReadyLocked(c.g.targets[rnTarget]) != ready || c.g.targets[rnTarget].ordinaryDocument.committed(nt) != (mode == "late-raced") {
		t.Fatalf("fixture: %s left the root at loader %q, ready=%t", mode, nt.loaderID, !ready)
	}
	return &biWire{rnChrome: c, announced: announced}
}
func (c *biWire) realm(sid string, id int64, unique, frame, world string, def bool) browserVerdict {
	kind := "isolated"
	if def && world == "" {
		kind = "default"
	}
	return c.g.fromBrowser(rnEvent(sid, "Runtime.executionContextCreated", map[string]any{"context": map[string]any{"id": id, "uniqueId": unique, "origin": "https://ordinary.test", "name": world, "auxData": map[string]any{"type": kind, "frameId": frame, "isDefault": def}}}))
}
func (c *biWire) register(params map[string]any) pageVerdict {
	cmd := c.command("Runtime.addBinding", params)
	c.replyID = cmd.id
	return c.g.fromCommand(cmd, cmd.id, true)
}
func biNamed() map[string]any { return map[string]any{"name": biName, "executionContextName": biWorld} }
func (c *biWire) place(id int64, frame string) {
	c.t.Helper()
	cmd := c.command("Page.createIsolatedWorld", map[string]any{"frameId": frame, "worldName": biWorld})
	v := c.g.fromCommand(cmd, cmd.id, true)
	if v.forward == nil || v.reply != nil {
		c.t.Fatalf("createIsolatedWorld not forwarded: %s", v.reply)
	}
	if a := c.answer(v.forward, map[string]any{"executionContextId": id}); a.forward == nil {
		c.t.Fatalf("createIsolatedWorld answer dropped: %+v", a)
	}
}
func (c *biWire) answer(wire []byte, result map[string]any) browserVerdict {
	id, _, sid := rnOutbound(wire)
	return c.g.fromBrowser(encode(map[string]any{"id": id, "sessionId": sid, "result": result}))
}
func biBool(v bool) map[string]any {
	return map[string]any{"result": map[string]any{"type": "boolean", "value": v}}
}
func (c *biWire) checkWire(send [][]byte, method string, params map[string]any) []byte {
	c.t.Helper()
	if len(send) != 1 {
		c.t.Fatalf("want one private %s, got %s", method, send)
	}
	var m message
	if json.Unmarshal(send[0], &m) != nil || m.Method != method || m.ID == nil || *m.ID < relayIDBase || m.SessionID != rnClient {
		c.t.Fatalf("unexpected wire %s", send[0])
	}
	if params != nil {
		p, ok := decodeObject(m.Params)
		if !ok || !reflect.DeepEqual(p, params) {
			c.t.Fatalf("%s params: %s, want %+v", method, m.Params, params)
		}
	}
	return send[0]
}
func (c *biWire) tree(msg []byte, child bool) browserVerdict {
	id, _, sid := rnOutbound(msg)
	if !child {
		return c.g.fromBrowser(c.frameTreeAnswer(id, sid))
	}
	frame := confirmFrame{ID: "LOCAL", ParentID: rnTarget, LoaderID: "CL", URL: "https://ordinary.test/child", SecurityOrigin: "https://ordinary.test"}
	return c.answer(msg, map[string]any{"frameTree": map[string]any{"frame": c.frameParams()["frame"], "childFrames": []any{map[string]any{"frame": frame}}}})
}
func (c *biWire) checkProbe(send [][]byte, unique, expr string) []byte {
	c.t.Helper()
	return c.checkWire(send, "Runtime.evaluate", map[string]any{"uniqueContextId": unique, "expression": expr, "returnByValue": true, "throwOnSideEffect": true, "disableBreaks": true, "silent": true})
}
func (c *biWire) delivered(sid string, id int64, name string, want bool) {
	c.t.Helper()
	e := rnEvent(sid, "Runtime.bindingCalled", map[string]any{"executionContextId": id, "name": name, "payload": "test"})
	v := c.g.fromBrowser(e)
	w := c.g.scrub(e)
	if len(v.page) != 0 || want && (!bytes.Equal(e, v.forward) || !bytes.Equal(e, w)) || !want && (len(v.forward) != 0 || len(w) != 0) {
		c.t.Fatalf("callback %s/%d/%s: want %t, received %s, written %s", sid, id, name, want, v.forward, w)
	}
}
func (c *biWire) finishInstall(send [][]byte, id int64, unique string, child bool, mode string) browserVerdict {
	c.t.Helper()
	step := func(v browserVerdict) [][]byte {
		c.t.Helper()
		if len(v.forward) != 0 || len(v.page) != 0 {
			c.t.Fatalf("early client answer: %s %s", v.forward, v.page)
		}
		return v.send
	}
	tree := c.checkWire(send, "Page.getFrameTree", nil)
	if mode == "wrong-pre-loader" {
		c.loader = "OLD"
		return c.tree(tree, child)
	}
	preflight := step(c.tree(tree, child))
	expr := `!("ordinaryBinding" in this)`
	available := true
	if mode == "renew" {
		var probe message
		if len(preflight) != 1 || json.Unmarshal(preflight[0], &probe) != nil {
			c.t.Fatalf("missing name probe: %s", preflight)
		}
		params, _ := decodeObject(probe.Params)
		available = params["expression"] != expr
		if available {
			expr += ` || typeof this["ordinaryBinding"] === 'function'`
		}
	}
	name := c.checkProbe(preflight, unique, expr)
	switch mode {
	case "occupied":
		return c.answer(name, biBool(false))
	case "pending-before-install":
		c.started(rnProtected, "P")
		return c.answer(name, biBool(true))
	case "removed-before-install":
		c.remove()
		return c.answer(name, biBool(true))
	}
	bind := c.checkWire(step(c.answer(name, biBool(available))), "Runtime.addBinding", map[string]any{"executionContextId": json.Number(fmt.Sprint(id)), "name": biName})
	c.delivered(rnClient, id, biName, false)
	switch mode {
	case "error":
		n, _, s := rnOutbound(bind)
		return c.g.fromBrowser(encode(map[string]any{"id": n, "sessionId": s, "error": map[string]any{"message": "gone"}}))
	case "malformed-ack":
		return c.answer(bind, map[string]any{"ignored": true})
	case "reuse":
		c.realm(rnClient, id, "REPLACEMENT", rnTarget, "other", false)
		return c.answer(bind, map[string]any{})
	case "replaced":
		c.ordinaryNext()
		return c.answer(bind, map[string]any{})
	case "same-loader-restore":
		p := c.frameParams()
		p["type"] = "BackForwardCacheRestore"
		c.feed(rnEvent(rnNav, "Page.frameNavigated", p))
		return c.answer(bind, map[string]any{})
	}
	live := c.checkProbe(step(c.answer(bind, map[string]any{})), unique, `typeof this["ordinaryBinding"] === 'function'`)
	c.delivered(rnClient, id, biName, false)
	if mode == "realm-missing" {
		return c.answer(live, biBool(false))
	}
	tree = c.checkWire(step(c.answer(live, biBool(true))), "Page.getFrameTree", nil)
	c.delivered(rnClient, id, biName, false)
	switch mode {
	case "wrong-post-loader":
		c.loader = "WRONG"
	case "wrong-post-origin":
		c.origin = "https://different.test"
	case "wrong-child":
		return c.tree(tree, false)
	case "sealed-after-ack":
		c.failLoad(rnProtected)
	}
	return c.tree(tree, child)
}
func (c *biWire) ordinaryNext() {
	c.started(rnAway+"/next", "L1")
	c.commitDocument(rnAway+"/next", "https://ordinary.test", "L1")
	c.guardCommit()
	c.clientCommit()
	c.stopped()
}
func (c *biWire) populate(protected bool) {
	c.t.Helper()
	c.feed(rnEvent("RELAY", "Target.targetCreated", map[string]any{"targetInfo": map[string]any{"targetId": "MIDDLE", "type": "iframe", "url": "https://log.example.test/oopif-mid", "parentFrameId": rnTarget, "browserContextId": "CTX"}}))
	for _, s := range []string{rnNav, rnClient} {
		c.feed(rnEvent(s, "Page.frameAttached", map[string]any{"frameId": "MIDDLE", "parentFrameId": rnTarget}))
	}
	if protected {
		c.g.rememberFrameLocked("MIDDLE", "PROTECTED")
		c.g.childFrames["PROTECTED"] = rnProtected
	}
	if c.g.lockedContentEventsLocked(rnClient) != protected {
		c.t.Fatalf("fixture: content lock with a protected child = %t, want %t", !protected, protected)
	}
}
func (c *biWire) consoleWithheld() {
	c.t.Helper()
	e := rnEvent(rnClient, "Runtime.consoleAPICalled", map[string]any{"type": "log", "args": []any{}, "executionContextId": 61})
	if v := c.g.fromBrowser(e); len(v.forward) != 0 || len(c.g.scrub(e)) != 0 {
		c.t.Fatalf("root console published beside a protected child: %s", v.forward)
	}
}
func (c *biWire) remove() {
	cmd := c.command("Runtime.removeBinding", map[string]any{"name": biName})
	v := c.g.fromCommand(cmd, cmd.id, true)
	if v.forward == nil {
		c.t.Fatalf("remove not sent: %s", v.reply)
	}
}
func (c *biWire) checkedReply(reply []byte, ok bool) {
	c.t.Helper()
	var m message
	if json.Unmarshal(reply, &m) != nil || m.ID == nil || *m.ID != c.replyID || m.SessionID != rnClient || ok && (string(m.Result) != "{}" || m.Error != nil) || !ok && !strings.Contains(string(m.Error), "slicc: refused:") {
		c.t.Fatalf("want success=%t id=%d: %s", ok, c.replyID, reply)
	}
}

func TestBindingInstallScope(t *testing.T) {
	for _, mode := range []string{"late-protected-origin", "late-unreachable", "late-error", "late-context-first-protected-origin", "late-then-protected", "late-then-history", "late-then-navigating", "unscoped", "empty", "main-replaced", "main-pending", "main-protected", "main-sealed", "populated-unscoped", "populated-named", "populated-isolated-id", "populated-child-id", "populated-protected-id", "populated-locked", "populated-unknown", "unclassified-id", "foreign-id", "foreign-replaced", "both", "empty-and-id", "reserved", "unknown", "private-only", "pending"} {
		t.Run(mode, func(t *testing.T) {
			var c *biWire
			if then, ok := strings.CutPrefix(mode, "late-then-"); ok {
				c = biLate(t, "late")
				c.realm(rnClient, 61, "MAIN", rnTarget, "", true)
				nt := c.g.navTargets[rnTarget]
				switch then {
				case "protected":
					c.g.targets[rnTarget].protected = true
				case "history":
					nt.historyLocked = true
				case "navigating":
					c.started(rnAway+"/next", "L1")
				}
				params := map[string]any{"name": biName, "executionContextId": 61}
				v := c.register(params)
				if v.forward != nil || len(v.send) != 0 {
					t.Fatalf("reached wire: %s %s", v.forward, v.send)
				}
				c.checkedReply(v.reply, false)
				return
			}
			if strings.HasPrefix(mode, "late-") {
				c = biLate(t, mode)
			} else {
				c = biNew(t)
			}
			params := map[string]any{"name": biName}
			switch mode {
			case "late-protected-origin", "late-unreachable", "late-error", "late-context-first-protected-origin":
				if !c.announced {
					c.realm(rnClient, 61, "MAIN", rnTarget, "", true)
				}
				params["executionContextId"] = 61
				c.populate(true)
			case "empty":
				params["executionContextName"] = ""
			case "unclassified-id":
				c.feed(rnEvent(rnClient, "Runtime.executionContextCreated", map[string]any{"context": map[string]any{"id": 61, "uniqueId": "UNTYPED", "name": biWorld, "auxData": map[string]any{"frameId": rnTarget}}}))
				params["executionContextId"] = 61
			case "foreign-id", "foreign-replaced":
				c.realm(rnClient, 61, "U", rnTarget, biWorld, false)
				if mode == "foreign-replaced" {
					c.place(61, rnTarget)
					c.realm(rnClient, 61, "FOREIGN", rnTarget, biWorld, false)
				}
				params["executionContextId"] = 61
			case "main-replaced", "main-pending", "main-protected", "main-sealed":
				c.realm(rnClient, 61, "MAIN", rnTarget, "", true)
				params["executionContextId"] = 61
				switch mode {
				case "main-replaced":
					c.ordinaryNext()
				case "main-pending":
					c.started(rnProtected, "LP")
				case "main-protected":
					c.started(rnProtected, "LP")
					c.commitDocument(rnProtected, "https://seven.sliccy.ai", "LP")
					c.guardCommit()
					c.clientCommit()
				case "main-sealed":
					c.failLoad(rnProtected)
				}
			case "populated-unscoped", "populated-named", "populated-isolated-id", "populated-child-id", "populated-protected-id", "populated-locked", "populated-unknown":
				params["executionContextId"] = 61
				switch mode {
				case "populated-unscoped":
					delete(params, "executionContextId")
				case "populated-named":
					c.realm(rnClient, 61, "U", rnTarget, biWorld, false)
					params = biNamed()
				case "populated-isolated-id":
					c.realm(rnClient, 61, "U", rnTarget, biWorld, false)
					c.place(61, rnTarget)
				case "populated-child-id":
					c.feed(rnEvent(rnNav, "Page.frameNavigated", map[string]any{"frame": confirmFrame{ID: "LOCAL", ParentID: rnTarget, LoaderID: "CL", URL: "https://ordinary.test/child", SecurityOrigin: "https://ordinary.test"}}))
					c.realm(rnClient, 61, "CHILD", "LOCAL", "", true)
				case "populated-protected-id":
					c.realm(rnClient, 61, "SEALED", "PROTECTED", "", true)
				case "populated-locked":
					c.realm(rnClient, 61, "MAIN", rnTarget, "", true)
				}
				if !c.g.bindingPublishableLocked(rnClient, 61) && (mode == "populated-isolated-id" || mode == "populated-child-id") {
					t.Fatalf("fixture: %s is not publishable before the tab is populated", mode)
				}
				c.populate(true)
				if mode == "populated-locked" {
					c.g.navTargets[rnTarget].documentsOnly = true
				}
			case "both", "empty-and-id":
				c.realm(rnClient, 61, "U", rnTarget, biWorld, false)
				params = biNamed()
				if mode == "empty-and-id" {
					params["executionContextName"] = ""
				}
				params["executionContextId"] = 61
			case "reserved":
				params = biNamed()
				params["name"] = "AbortController"
			case "unknown", "private-only":
				params["executionContextId"] = 61
				if mode == "private-only" {
					c.realm(rnNav, 61, "U", rnTarget, biWorld, false)
				}
			case "pending":
				c.started(rnProtected, "P")
				params = biNamed()
			}
			v := c.register(params)
			if v.forward != nil || len(v.send) != 0 {
				t.Fatalf("reached wire: %s %s", v.forward, v.send)
			}
			c.checkedReply(v.reply, mode == "unscoped" || mode == "empty")
		})
	}
}

func TestBindingInstallReceipt(t *testing.T) {
	for _, mode := range []string{"current", "placed-id", "wrong-pre-loader", "occupied", "pending-before-install", "removed-before-install", "error", "malformed-ack", "reuse", "same-loader-restore", "realm-missing", "wrong-post-loader", "wrong-post-origin", "wrong-child", "sealed-after-ack", "placed-after-churn", "main-id", "main-replaced", "main-pending", "main-sealed", "main-populated", "main-populated-replaced", "main-populated-sealed", "main-ordinary-middle", "main-late", "main-late-populated", "main-late-raced", "main-late-context-first"} {
		t.Run(mode, func(t *testing.T) {
			var c *biWire
			if late, ok := strings.CutPrefix(mode, "main-late"); ok {
				c = biLate(t, "late"+strings.TrimSuffix(late, "-populated"))
			} else {
				c = biNew(t)
			}
			child := mode == "wrong-child"
			step, main := strings.CutPrefix(mode, "main-")
			frame := rnTarget
			if child {
				frame = "LOCAL"
				c.feed(rnEvent(rnNav, "Page.frameNavigated", map[string]any{"frame": confirmFrame{ID: frame, ParentID: rnTarget, LoaderID: "CL", URL: "https://ordinary.test/child", SecurityOrigin: "https://ordinary.test"}}))
			}
			world := biWorld
			if main {
				world = ""
			}
			populated := strings.HasPrefix(step, "populated")
			switch {
			case populated:
				c.populate(true)
				step = strings.TrimPrefix(strings.TrimPrefix(step, "populated"), "-")
				if step == "" {
					step = "id"
				}
			case step == "ordinary-middle":
				c.populate(false)
				step = "id"
			case step == "late" || step == "late-raced" || step == "late-context-first":
				step = "id"
			case step == "late-populated":
				c.populate(true)
				step = "id"
			}
			if !c.announced {
				c.realm(rnClient, 61, "U", frame, world, main)
			}
			p := biNamed()
			if mode == "placed-id" || mode == "placed-after-churn" || main {
				p = map[string]any{"name": biName, "executionContextId": 61}
			}
			if mode == "placed-after-churn" {
				for n := int64(1000); n < 1000+maxWorlds+1; n++ {
					unique := fmt.Sprint("CHURN-", n)
					c.realm(rnClient, n, unique, frame, biWorld, false)
					c.place(n, frame)
					c.feed(rnEvent(rnClient, "Runtime.executionContextDestroyed", map[string]any{"executionContextId": n, "executionContextUniqueId": unique}))
				}
				step = "current"
			}
			if mode == "placed-id" || mode == "placed-after-churn" {
				c.place(61, frame)
			}
			v := c.register(p)
			if v.reply != nil || v.forward != nil {
				t.Fatalf("raw or early: %s %s", v.reply, v.forward)
			}
			switch step {
			case "id":
				step = "current"
			case "pending":
				step = "pending-before-install"
			case "sealed":
				step = "sealed-after-ack"
			}
			last := c.finishInstall(v.send, 61, "U", child, step)
			if len(last.page) != 1 || last.forward != nil || len(last.send) != 0 {
				t.Fatalf("unexpected terminal verdict: %+v", last)
			}
			ok := mode == "current" || mode == "placed-id" || mode == "placed-after-churn" || mode == "main-id" || mode == "main-populated" || mode == "main-ordinary-middle" || strings.HasPrefix(mode, "main-late")
			c.checkedReply(last.page[0], ok)
			c.delivered(rnClient, 61, biName, ok)
			c.delivered(rnClient, 61, "otherBinding", false)
			if populated && mode != "main-populated-sealed" || strings.HasSuffix(mode, "late-populated") {
				c.consoleWithheld()
			}
			if ok {
				c.remove()
				c.delivered(rnClient, 61, biName, false)
				if v := c.realm(rnClient, 62, "U2", rnTarget, biWorld, false); len(v.send) != 0 {
					t.Fatalf("removed registration reapplied: %s", v.send)
				}
			}
		})
	}
}

func TestBindingInstallFuture(t *testing.T) {
	for _, mode := range []string{"ordinary", "child-client-first", "pending", "protected-forward", "protected-back", "protected-cache", "sealed", "private-only", "wrong-world", "default", "missing-frame"} {
		t.Run(mode, func(t *testing.T) {
			c := biNew(t)
			v := c.register(biNamed())
			if v.forward != nil || len(v.send) != 0 {
				t.Fatalf("raw registration: %s %s", v.forward, v.send)
			}
			c.checkedReply(v.reply, true)
			sid, frame, world, def := rnClient, rnTarget, biWorld, false
			switch mode {
			case "ordinary":
				c.started(rnAway+"/next", "L1")
				c.commitDocument(rnAway+"/next", "https://ordinary.test", "L1")
				c.guardCommit()
				c.clientCommit()
				c.stopped()
			case "pending":
				c.started(rnProtected, "L1")
			case "sealed":
				c.failLoad(rnProtected)
			case "protected-forward", "protected-back", "protected-cache":
				c.started(rnProtected, "LP")
				c.commitDocument(rnProtected, "https://seven.sliccy.ai", "LP")
				p := c.frameParams()
				if mode == "protected-cache" {
					p["type"] = "BackForwardCacheRestore"
				} else if mode == "protected-back" {
					c.feed(rnEvent(rnNav, "Page.frameStartedNavigating", map[string]any{"frameId": rnTarget, "loaderId": "LP", "url": rnProtected, "navigationType": "historyDifferentDocument"}))
				}
				c.feed(rnEvent(rnNav, "Page.frameNavigated", p))
			case "child-client-first":
				frame = "LOCAL"
				c.feed(rnEvent(rnClient, "Page.frameNavigated", map[string]any{"frame": confirmFrame{ID: frame, ParentID: rnTarget, LoaderID: "CL", URL: "https://ordinary.test/child", SecurityOrigin: "https://ordinary.test"}}))
			case "private-only":
				sid = rnNav
			case "wrong-world":
				world = "other"
			case "default":
				def = true
			case "missing-frame":
				frame = ""
			}
			announced := c.realm(sid, 62, "NEW", frame, world, def)
			child := mode == "child-client-first"
			if child {
				if len(announced.send) != 0 {
					t.Fatal("installed before corroboration")
				}
				announced = c.g.fromBrowser(rnEvent(rnNav, "Page.frameNavigated", map[string]any{"frame": confirmFrame{ID: frame, ParentID: rnTarget, LoaderID: "CL", URL: "https://ordinary.test/child", SecurityOrigin: "https://ordinary.test"}}))
			}
			if mode != "ordinary" && !child {
				for _, out := range announced.send {
					_, m, _ := rnOutbound(out)
					if m == "Runtime.addBinding" || m == "Runtime.evaluate" || m == "Page.getFrameTree" {
						t.Fatalf("install in %s: %s", mode, out)
					}
				}
				c.delivered(rnClient, 62, biName, false)
				return
			}
			last := c.finishInstall(announced.send, 62, "NEW", child, "ok")
			if last.forward != nil || len(last.page) != 0 || len(last.send) != 0 {
				t.Fatalf("redundant client reply: %+v", last)
			}
			c.delivered(rnClient, 62, biName, true)
			if again := c.realm(sid, 62, "NEW", frame, world, false); len(again.send) != 0 {
				t.Fatalf("duplicate install: %s", again.send)
			}
		})
	}
}

type biAfter struct {
	held, client, commits             int
	setup, locked, protected, ready   bool
	loader, url, origin, documentLoad string
	contentLock, documentLock         bool
}

func (c *biWire) after() biAfter {
	nt := c.g.navTargets[rnTarget]
	t := c.g.targets[rnTarget]
	return biAfter{len(c.held), len(c.client), nt.commits, nt.setupProtectedSeen, nt.historyLocked, t.protected, c.g.bindingRootReadyLocked(t), nt.loaderID, nt.documentURL, nt.securityOrigin, t.ordinaryDocument.loader, c.g.lockedContentEventsLocked(rnClient), c.g.lockedDocumentEventsLocked(rnClient)}
}

func TestBindingInstallLateAttachKeepsOtherReads(t *testing.T) {
	for _, mode := range []string{"setup-recovery", "blank-page", "protected-commit"} {
		t.Run(mode, func(t *testing.T) {
			var got [2]biAfter
			for i, late := range []string{"late", "late-error"} {
				c := biLate(t, late)
				c.hold = true
				nt := c.g.navTargets[rnTarget]
				switch mode {
				case "setup-recovery":
					nt.historyLocked = true
					c.paused(rnProtected, "R1")
					if !nt.setupProtectedSeen {
						t.Fatal("fixture: the blocked start did not latch setup")
					}
					c.commitDocument(rnAway+"/next", "https://ordinary.test", "L1")
					c.guardCommit()
				case "blank-page":
					c.started("about:blank", "LB")
					c.commitDocument("about:blank", "https://ordinary.test", "LB")
					c.guardCommit()
					c.clientCommit()
					c.stopped()
				case "protected-commit":
					c.started(rnProtected, "LP")
					c.commitDocument(rnProtected, "https://seven.sliccy.ai", "LP")
					c.guardCommit()
					c.clientCommit()
				}
				got[i] = c.after()
			}
			if got[0] != got[1] {
				t.Fatalf("the attach-time root read changed what the guard does next:\nread   %+v\nunread %+v", got[0], got[1])
			}
			if mode == "setup-recovery" && (got[0].held == 0 || !got[0].setup) {
				t.Fatalf("the ordinary commit did not wait for a fresh setup read: %+v", got[0])
			}
			if mode == "blank-page" && got[0].held == 0 {
				t.Fatalf("the blank page took no frame read: %+v", got[0])
			}
			if got[0].ready && mode == "protected-commit" {
				t.Fatalf("the root stayed ready after a protected commit: %+v", got[0])
			}
		})
	}
}
