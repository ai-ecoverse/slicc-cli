package cdp

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func hrRecovered(t *testing.T) *rnChrome {
	t.Helper()
	c := rnSettledErrorPage(t, rnProtected)
	for _, s := range rnSettle {
		c.step(s)
	}
	if got := c.verdict(c.command("Page.navigate", map[string]any{"url": rnAway})); got != "admit" {
		t.Fatalf("recovery navigate: %s", got)
	}
	c.started(rnAway, "L3")
	c.commitDocument(rnAway, "https://ordinary.test", "L3")
	c.guardCommit()
	c.clientCommit()
	c.infoChanged(rnAway, "away")
	c.stopped()
	c.answerHeld(false)
	nt := c.g.navTargets[rnTarget]
	if nt == nil || !nt.historyLocked || nt.window.loader != "L3" || nt.window.unique != "" || !c.g.ordinaryHistoryDocumentLocked(nt) {
		t.Fatalf("the recovered document is not a settled history window without a context: %+v", nt)
	}
	return c
}

func (c *rnChrome) hrContext(session string) []byte {
	return rnEvent(session, "Runtime.executionContextCreated", map[string]any{"context": map[string]any{"id": 7, "uniqueId": "RN-ORDINARY", "origin": c.origin, "auxData": map[string]any{"frameId": rnTarget, "type": "default", "isDefault": true}}})
}

func (c *rnChrome) hrAwait(t *testing.T, cmd *command, limit time.Duration, during func()) (pageVerdict, time.Duration) {
	t.Helper()
	start := time.Now()
	v := c.g.fromCommand(cmd, cmd.id, true)
	if v.wait == nil {
		t.Fatalf("%s before the default context: %s, want it held", cmd.method, rnClassify(v))
	}
	if len(v.send) != 0 {
		t.Fatalf("the hold sent %d messages to the browser", len(v.send))
	}
	released := make(chan struct{})
	go func() {
		<-v.wait
		close(released)
	}()
	if during != nil {
		during()
	}
	select {
	case <-released:
	case <-time.After(limit):
		t.Fatalf("%s was not released within %s", cmd.method, limit)
	}
	waited := time.Since(start)
	v = c.g.fromCommand(cmd, cmd.id, true)
	c.outbound(v.send)
	return v, waited
}

func hrBound(t *testing.T, v pageVerdict) {
	t.Helper()
	if v.forward == nil {
		t.Fatalf("after the default context: %s, want it admitted", rnClassify(v))
	}
	var raw struct{ Params map[string]any }
	_ = json.Unmarshal(v.forward, &raw)
	if raw.Params["uniqueContextId"] != "RN-ORDINARY" {
		t.Fatalf("the read is not bound to the reported default context: %v", raw.Params)
	}
	if _, has := raw.Params["contextId"]; has {
		t.Fatalf("the read still names a numeric context: %v", raw.Params)
	}
}

func TestHistoryReadWaitsForTheDefaultContext(t *testing.T) {
	t.Run("context-300ms-later", func(t *testing.T) {
		t.Setenv(HoldTimeoutEnv, "5s")
		c := hrRecovered(t)
		cmd := c.command("Runtime.evaluate", map[string]any{"expression": "location.href", "returnByValue": true})
		v, waited := c.hrAwait(t, cmd, 4*time.Second, func() {
			other := c.command("Page.getFrameTree", nil)
			if got := c.verdict(other); got != "admit" {
				t.Errorf("another command during the hold: %s, want admitted", got)
			}
			done := make(chan struct{})
			go func() {
				defer close(done)
				time.Sleep(300 * time.Millisecond)
				c.feed(c.hrContext(rnClient))
				c.feed(c.hrContext(rnNav))
			}()
			<-done
		})
		if waited < 250*time.Millisecond || waited > 3*time.Second {
			t.Errorf("held for %s, want about 300ms", waited)
		}
		hrBound(t, v)
	})
	t.Run("callFunctionOn-context-300ms-later", func(t *testing.T) {
		t.Setenv(HoldTimeoutEnv, "5s")
		c := hrRecovered(t)
		cmd := c.command("Runtime.callFunctionOn", map[string]any{"functionDeclaration": "() => location.href", "returnByValue": true})
		v, _ := c.hrAwait(t, cmd, 4*time.Second, func() {
			done := make(chan struct{})
			go func() {
				defer close(done)
				time.Sleep(300 * time.Millisecond)
				c.feed(c.hrContext(rnNav))
			}()
			<-done
		})
		hrBound(t, v)
	})
	t.Run("no-context-refused-at-the-timeout", func(t *testing.T) {
		t.Setenv(HoldTimeoutEnv, "1s")
		c := hrRecovered(t)
		cmd := c.command("Runtime.evaluate", map[string]any{"expression": "location.href"})
		v, waited := c.hrAwait(t, cmd, 5*time.Second, nil)
		if got := rnClassify(v); got != "refused: "+refusedHistory {
			t.Fatalf("without a default context: %s, want the history refusal", got)
		}
		if waited < 900*time.Millisecond {
			t.Errorf("refused after %s, want the 1s hold timeout", waited)
		}
		again := c.command("Runtime.evaluate", map[string]any{"expression": "location.href"})
		if got := c.verdict(again); got != "refused: "+refusedHistory {
			t.Fatalf("a second read after the hold timed out: %s, want an immediate history refusal", got)
		}
	})
	t.Run("client-context-alone-does-not-bind", func(t *testing.T) {
		t.Setenv(HoldTimeoutEnv, "1s")
		c := hrRecovered(t)
		cmd := c.command("Runtime.evaluate", map[string]any{"expression": "location.href"})
		v, _ := c.hrAwait(t, cmd, 5*time.Second, func() {
			c.feed(c.hrContext(rnClient))
		})
		if got := rnClassify(v); got != "refused: "+refusedHistory {
			t.Fatalf("after only the client's context: %s, want the history refusal", got)
		}
	})
	t.Run("window-change-rechecks", func(t *testing.T) {
		t.Setenv(HoldTimeoutEnv, "5s")
		c := hrRecovered(t)
		cmd := c.command("Runtime.evaluate", map[string]any{"expression": "location.href"})
		v, waited := c.hrAwait(t, cmd, 4*time.Second, func() {
			c.started(rnAway+"?next", "L4")
		})
		if waited > 3*time.Second {
			t.Errorf("a window change released the read after %s", waited)
		}
		if got := rnClassify(v); got == "admit" {
			t.Fatalf("after a navigation start: %s, want it not admitted", got)
		}
	})
	t.Run("explicit-context-not-held", func(t *testing.T) {
		c := hrRecovered(t)
		cmd := c.command("Runtime.evaluate", map[string]any{"expression": "location.href", "contextId": 7})
		if got := c.verdict(cmd); !strings.HasPrefix(got, "refused: ") {
			t.Fatalf("an unknown explicit context: %s, want an immediate refusal", got)
		}
	})
}
