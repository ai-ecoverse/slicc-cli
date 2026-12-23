package cdp

import (
	"encoding/json"
	"reflect"
	"testing"
)

const (
	cbNext    = "https://ordinary.test/next"
	cbCurrent = "CB-CURRENT"
	cbLater   = "CB-LATER"
	cbWorld   = "CB-WORLD"
	cbFrame   = "CB-FRAME"
)

func (c *rnChrome) cbContext(id int64, unique, frame string, main bool) {
	kind := "default"
	if !main {
		kind = "isolated"
	}
	for _, session := range []string{rnClient, rnNav} {
		c.feed(rnEvent(session, "Runtime.executionContextCreated", map[string]any{"context": map[string]any{
			"id": id, "uniqueId": unique, "origin": c.origin, "auxData": map[string]any{"frameId": frame, "type": kind, "isDefault": main},
		}}))
	}
}

func (c *rnChrome) cbCleared() {
	for _, session := range []string{rnClient, rnNav} {
		c.feed(rnEvent(session, "Runtime.executionContextsCleared", map[string]any{}))
	}
}

func cbPage(t *testing.T) *rnChrome {
	t.Helper()
	c := rnNewChrome(t)
	c.attach()
	return c
}

func cbSettled(t *testing.T) *rnChrome {
	t.Helper()
	c := cbPage(t)
	c.cbContext(1, cbCurrent, rnTarget, true)
	c.cbContext(2, cbWorld, rnTarget, false)
	c.cbContext(3, cbFrame, "CB-CHILD", true)
	if nt := c.g.navTargets[rnTarget]; nt.historyLocked {
		t.Fatal("the page is history-locked")
	}
	return c
}

func (c *rnChrome) cbForwarded(method string, params map[string]any) map[string]any {
	c.t.Helper()
	cmd := c.command(method, params)
	v := c.g.fromCommand(cmd, cmd.id, true)
	c.outbound(v.send)
	if v.forward == nil {
		c.t.Fatalf("%s %v: %s, want it admitted", method, params, rnClassify(v))
	}
	var sent struct {
		Method string
		Params map[string]any
	}
	if err := json.Unmarshal(v.forward, &sent); err != nil || sent.Method != method {
		c.t.Fatalf("%s forwarded as %s: %v", method, v.forward, err)
	}
	return sent.Params
}

func (c *rnChrome) cbUnchanged(what, method string, params map[string]any) {
	c.t.Helper()
	var want map[string]any
	_ = json.Unmarshal(encode(params), &want)
	if got := c.cbForwarded(method, params); !reflect.DeepEqual(got, want) {
		c.t.Fatalf("%s: forwarded %v, want %v", what, got, want)
	}
}

func (c *rnChrome) cbBound(what, unique string) {
	c.t.Helper()
	want := map[string]any{"expression": "location.href", "returnByValue": true, "uniqueContextId": unique}
	if got := c.cbForwarded("Runtime.evaluate", cbRead()); !reflect.DeepEqual(got, want) {
		c.t.Fatalf("%s: forwarded %v, want %v", what, got, want)
	}
}

func cbRead() map[string]any {
	return map[string]any{"expression": "location.href", "returnByValue": true}
}

func (c *rnChrome) cbNavigate(answer map[string]any) {
	c.t.Helper()
	cmd := c.command("Page.navigate", map[string]any{"url": cbNext})
	if got := c.verdict(cmd); got != "admit" {
		c.t.Fatalf("navigate: %s", got)
	}
	c.started(cbNext, "L1")
	before := len(c.client)
	c.feed(encode(map[string]any{"id": cmd.id, "sessionId": rnClient, "result": answer}))
	if len(c.client) != before+1 {
		c.t.Fatalf("the navigate answer did not reach the client: %v", c.client[before:])
	}
}

func (c *rnChrome) cbCommit() {
	c.commitDocument(cbNext, "https://ordinary.test", "L1")
	c.cbCleared()
	c.clientCommit()
	c.guardCommit()
}

func TestContextlessEvaluationIsBoundToItsDocument(t *testing.T) {
	t.Run("current-document", func(t *testing.T) {
		c := cbSettled(t)
		c.cbBound("a context-less evaluation", cbCurrent)
		c.cbUnchanged("the same context named by the client", "Runtime.evaluate", map[string]any{"expression": "1", "uniqueContextId": cbCurrent})
		c.started(cbNext, "L1")
		c.cbBound("once another document is loading", cbCurrent)
	})
	t.Run("next-document", func(t *testing.T) {
		c := cbSettled(t)
		c.started(cbNext, "L1")
		c.cbCommit()
		c.cbUnchanged("after the commit and before the new context", "Runtime.evaluate", cbRead())
		c.cbContext(4, cbLater, rnTarget, true)
		c.cbBound("once the new context is known", cbLater)
	})
	t.Run("unknown-context", func(t *testing.T) {
		c := cbPage(t)
		c.cbUnchanged("no context reported", "Runtime.evaluate", cbRead())
		c.cbContext(1, cbCurrent, rnTarget, true)
		c.g.navTargets[rnTarget].loaderID = "L9"
		c.cbUnchanged("a context of another loader", "Runtime.evaluate", cbRead())
		c.g.navTargets[rnTarget].loaderID = "L0"
		c.cbBound("the context of the current loader", cbCurrent)
		c.cbCleared()
		c.cbUnchanged("the contexts cleared", "Runtime.evaluate", cbRead())
	})
	t.Run("named-context", func(t *testing.T) {
		c := cbSettled(t)
		for _, id := range []int{1, 2, 3} {
			c.cbUnchanged("a numeric context", "Runtime.evaluate", map[string]any{"expression": "1", "contextId": id})
		}
		for _, unique := range []string{cbWorld, cbFrame} {
			c.cbUnchanged("a unique context", "Runtime.evaluate", map[string]any{"expression": "1", "uniqueContextId": unique})
		}
	})
	t.Run("call-function-on", func(t *testing.T) {
		c := cbSettled(t)
		c.cbUnchanged("an object", "Runtime.callFunctionOn", map[string]any{"functionDeclaration": "() => 1", "objectId": "5.1.9"})
		c.cbUnchanged("a numeric context", "Runtime.callFunctionOn", map[string]any{"functionDeclaration": "() => 1", "executionContextId": 1})
		c.cbUnchanged("neither", "Runtime.callFunctionOn", map[string]any{"functionDeclaration": "() => 1"})
	})
	t.Run("answered-navigation", func(t *testing.T) {
		c := cbSettled(t)
		c.cbNavigate(map[string]any{"frameId": rnTarget, "loaderId": "L1"})
		c.cbUnchanged("after the navigation's answer and before its commit", "Runtime.evaluate", cbRead())
		c.cbCommit()
		c.cbContext(4, cbLater, rnTarget, true)
		c.cbBound("once the new context is known", cbLater)
	})
	t.Run("failed-navigation", func(t *testing.T) {
		c := cbSettled(t)
		c.cbNavigate(map[string]any{"frameId": rnTarget, "loaderId": "L1", "errorText": "net::ERR_ABORTED"})
		c.cbBound("after an aborted navigation", cbCurrent)
	})
	t.Run("other-target-types", func(t *testing.T) {
		for _, typ := range []string{"iframe", "webview", "worker"} {
			c := cbSettled(t)
			c.g.sessions[rnClient].typ = typ
			c.cbUnchanged("a session on a "+typ, "Runtime.evaluate", cbRead())
		}
	})
	t.Run("tab-loaded-before-the-guard", func(t *testing.T) {
		c := cbPage(t)
		nt := c.g.navTargets[rnTarget]
		nt.loaderID, nt.documentURL, nt.securityOrigin = "", "", ""
		c.cbContext(1, cbCurrent, rnTarget, true)
		c.cbUnchanged("before the root document is read", "Runtime.evaluate", cbRead())
		c.outbound(c.g.attachedDocumentLocked(nt))
		if nt.loaderID != "" {
			t.Fatalf("the root read recorded a commit: %+v", nt)
		}
		c.cbBound("once the root document is read", cbCurrent)
	})
}
