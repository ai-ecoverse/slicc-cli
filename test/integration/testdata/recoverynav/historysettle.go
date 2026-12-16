package cdp

import (
	"strings"
	"testing"
	"time"
)

func hsWaiting(t *testing.T) *rnChrome {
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
	c.clientCommit()
	nt := c.g.navTargets[rnTarget]
	if nt == nil || !nt.historyLocked || !nt.window.waiting || c.g.ordinaryHistoryDocumentLocked(nt) {
		t.Fatalf("the recovery is not a waiting history window: %+v", nt)
	}
	return c
}

func (c *rnChrome) hsLater(d time.Duration, steps func()) func() {
	return func() {
		done := make(chan struct{})
		go func() {
			defer close(done)
			time.Sleep(d)
			steps()
		}()
		<-done
	}
}

func hsRefused(t *testing.T, what, got string) {
	t.Helper()
	if !strings.HasPrefix(got, "refused: ") {
		t.Fatalf("%s: %s, want a refusal", what, got)
	}
}

func TestHistoryReadWaitsForTheWindowCommit(t *testing.T) {
	for _, read := range []struct {
		name   string
		method string
		params map[string]any
	}{
		{"evaluate", "Runtime.evaluate", map[string]any{"expression": "location.href", "returnByValue": true}},
		{"callFunctionOn", "Runtime.callFunctionOn", map[string]any{"functionDeclaration": "() => location.href", "returnByValue": true}},
	} {
		t.Run(read.name+"-before-the-guard-commit", func(t *testing.T) {
			t.Setenv(HoldTimeoutEnv, "5s")
			c := hsWaiting(t)
			cmd := c.command(read.method, read.params)
			v, waited := c.hrAwait(t, cmd, 4*time.Second, c.hsLater(300*time.Millisecond, c.guardCommit))
			if waited < 250*time.Millisecond || waited > 3*time.Second {
				t.Errorf("held for %s, want about 300ms", waited)
			}
			if got := rnClassify(v); got != "wait" {
				t.Fatalf("after the guard's commit and before the default context: %s, want the default-context hold", got)
			}
			c.infoChanged(rnAway, "away")
			c.stopped()
			c.answerHeld(false)
			v, _ = c.hrAwait(t, cmd, 4*time.Second, func() { c.feed(c.hrContext(rnNav)) })
			hrBound(t, v)
		})
	}
	t.Run("protected-commit-stays-refused", func(t *testing.T) {
		t.Setenv(HoldTimeoutEnv, "5s")
		c := hsWaiting(t)
		cmd := c.command("Runtime.evaluate", map[string]any{"expression": "location.href"})
		v, waited := c.hrAwait(t, cmd, 4*time.Second, c.hsLater(300*time.Millisecond, func() {
			c.started(rnProtected, "L4")
			c.paused(rnProtected, "L4")
			c.loadingFailed("L4")
			c.commitError(rnProtected, "L4")
			c.guardCommit()
		}))
		if waited > 3*time.Second {
			t.Errorf("the protected commit released the read after %s", waited)
		}
		hsRefused(t, "after the guard committed a protected error page", rnClassify(v))
		c.clientCommit()
		c.infoChanged(rnChromeError, "seven.sliccy.ai")
		c.stopped()
		c.answerHeld(false)
		hsRefused(t, "the held read once the protected error page settled", c.verdict(cmd))
		hsRefused(t, "a fresh read on the protected error page", c.verdict(c.command("Runtime.evaluate", map[string]any{"expression": "location.href"})))
	})
	t.Run("no-guard-commit-refused-at-the-timeout", func(t *testing.T) {
		t.Setenv(HoldTimeoutEnv, "1s")
		c := hsWaiting(t)
		cmd := c.command("Runtime.evaluate", map[string]any{"expression": "location.href"})
		v, waited := c.hrAwait(t, cmd, 5*time.Second, nil)
		if got := rnClassify(v); got != "refused: "+refusedHistory {
			t.Fatalf("without the guard's commit: %s, want the history refusal", got)
		}
		if waited < 900*time.Millisecond {
			t.Errorf("refused after %s, want the 1s hold timeout", waited)
		}
		again := c.command("Runtime.evaluate", map[string]any{"expression": "location.href"})
		if got := c.verdict(again); got != "refused: "+refusedHistory {
			t.Fatalf("a second read after the hold timed out: %s, want an immediate history refusal", got)
		}
	})
	t.Run("explicit-context-not-held", func(t *testing.T) {
		c := hsWaiting(t)
		cmd := c.command("Runtime.evaluate", map[string]any{"expression": "location.href", "contextId": 7})
		if got := c.verdict(cmd); !strings.HasPrefix(got, "refused: ") {
			t.Fatalf("an explicit context before the guard's commit: %s, want an immediate refusal", got)
		}
	})
	t.Run("traversal-not-held", func(t *testing.T) {
		c := hrRecovered(t)
		p := map[string]any{"frameId": rnTarget, "loaderId": "L2", "url": rnChromeError, "navigationType": "historyDifferentDocument"}
		c.feed(rnEvent(rnNav, "Page.frameStartedNavigating", p))
		c.feed(rnEvent(rnClient, "Page.frameStartedNavigating", p))
		cmd := c.command("Runtime.evaluate", map[string]any{"expression": "location.href"})
		if got := c.verdict(cmd); got != "refused: "+refusedHistory {
			t.Fatalf("a read after a Back start: %s, want an immediate history refusal", got)
		}
	})
	t.Run("other-content-not-held", func(t *testing.T) {
		c := hsWaiting(t)
		cmd := c.command("DOM.getOuterHTML", map[string]any{})
		if got := c.verdict(cmd); got != "refused: "+refusedHistory {
			t.Fatalf("DOM content before the guard's commit: %s, want an immediate history refusal", got)
		}
	})
}
