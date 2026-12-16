package cdp

import (
	"fmt"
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
	t.Run("newer-navigation-gets-a-full-hold", func(t *testing.T) {
		t.Setenv(HoldTimeoutEnv, "1s")
		c := hsWaiting(t)
		read := map[string]any{"expression": "location.href", "returnByValue": true}
		early := c.command("Runtime.evaluate", read)
		first := c.g.fromCommand(early, early.id, true)
		if first.wait == nil {
			t.Fatalf("a read before the guard's commit: %s, want it held", rnClassify(first))
		}
		time.Sleep(600 * time.Millisecond)
		next := rnAway + "?next"
		c.started(next, "L4")
		if !rnClosed(first.wait) {
			t.Fatal("a newer navigation did not retire the older window's wait")
		}
		again := c.g.fromCommand(early, early.id, true)
		if again.wait == nil {
			t.Fatalf("the early read once a newer navigation started: %s, want it held for the newer window", rnClassify(again))
		}
		if len(again.send) != 0 {
			t.Fatalf("the renewed hold sent %d messages to the browser", len(again.send))
		}
		late := c.command("Runtime.evaluate", read)
		lv := c.g.fromCommand(late, late.id, true)
		if lv.wait == nil {
			t.Fatalf("a read in the newer window: %s, want it held", rnClassify(lv))
		}
		time.Sleep(700 * time.Millisecond)
		if rnClosed(again.wait) || rnClosed(lv.wait) {
			t.Fatal("the older window's timeout ended the newer window's hold")
		}
		if nt := c.g.navTargets[rnTarget]; nt.window.lapsed == nt.window.epoch+1 {
			t.Fatal("the older window's timeout marked the newer window lapsed")
		}
		c.commitDocument(next, "https://ordinary.test", "L4")
		c.clientCommit()
		c.guardCommit()
		if !rnClosed(again.wait) || !rnClosed(lv.wait) {
			t.Fatal("the guard's commit of the newer document did not release the reads")
		}
		for _, cmd := range []*command{early, late} {
			if got := rnClassify(c.g.fromCommand(cmd, cmd.id, true)); got != "wait" {
				t.Fatalf("after the guard's commit of the newer document: %s, want the default-context hold", got)
			}
		}
		c.infoChanged(next, "away")
		c.stopped()
		c.answerHeld(false)
		v, _ := c.hrAwait(t, early, 4*time.Second, func() { c.feed(c.hrContext(rnNav)) })
		hrBound(t, v)
		v = c.g.fromCommand(late, late.id, true)
		c.outbound(v.send)
		hrBound(t, v)
	})
	t.Run("newer-window-refused-at-its-own-timeout", func(t *testing.T) {
		t.Setenv(HoldTimeoutEnv, "1s")
		c := hsWaiting(t)
		cmd := c.command("Runtime.evaluate", map[string]any{"expression": "location.href"})
		first := c.g.fromCommand(cmd, cmd.id, true)
		if first.wait == nil {
			t.Fatalf("a read before the guard's commit: %s, want it held", rnClassify(first))
		}
		time.Sleep(600 * time.Millisecond)
		c.started(rnAway+"?next", "L4")
		v, waited := c.hrAwait(t, cmd, 5*time.Second, nil)
		if got := rnClassify(v); got != "refused: "+refusedHistory {
			t.Fatalf("without the newer window's commit: %s, want the history refusal", got)
		}
		if waited < 900*time.Millisecond {
			t.Errorf("the newer window refused after %s, want its own 1s hold timeout", waited)
		}
		again := c.command("Runtime.evaluate", map[string]any{"expression": "location.href"})
		if got := c.verdict(again); got != "refused: "+refusedHistory {
			t.Fatalf("a second read after the newer window timed out: %s, want an immediate history refusal", got)
		}
	})
	t.Run("newer-protected-navigation-stays-refused", func(t *testing.T) {
		t.Setenv(HoldTimeoutEnv, "5s")
		c := hsWaiting(t)
		cmd := c.command("Runtime.evaluate", map[string]any{"expression": "location.href"})
		first := c.g.fromCommand(cmd, cmd.id, true)
		if first.wait == nil {
			t.Fatalf("a read before the guard's commit: %s, want it held", rnClassify(first))
		}
		c.started(rnProtected, "L4")
		c.paused(rnProtected, "L4")
		c.loadingFailed("L4")
		v := c.g.fromCommand(cmd, cmd.id, true)
		if v.forward != nil {
			t.Fatal("the read was admitted while a protected navigation was under way")
		}
		if v.wait != nil {
			c.commitError(rnProtected, "L4")
			c.guardCommit()
			if !rnClosed(v.wait) {
				t.Fatal("the guard's commit of the protected error page did not release the read")
			}
			v = c.g.fromCommand(cmd, cmd.id, true)
		} else {
			c.commitError(rnProtected, "L4")
			c.guardCommit()
		}
		hsRefused(t, "the read once the protected error page committed", rnClassify(v))
		c.clientCommit()
		c.infoChanged(rnChromeError, "seven.sliccy.ai")
		c.stopped()
		c.answerHeld(false)
		hsRefused(t, "the read once the protected error page settled", c.verdict(cmd))
	})
	t.Run("repeated-navigations-end-at-the-total-limit", func(t *testing.T) {
		t.Setenv(HoldTimeoutEnv, "1s")
		c := hsWaiting(t)
		cmd := c.command("Runtime.evaluate", map[string]any{"expression": "location.href"})
		start := time.Now()
		holds := 0
		got := ""
		for i := 0; i < 12; i++ {
			v := c.g.fromCommand(cmd, cmd.id, true)
			if v.wait == nil {
				got = rnClassify(v)
				break
			}
			if len(v.send) != 0 {
				t.Fatalf("the hold sent %d messages to the browser", len(v.send))
			}
			holds++
			time.Sleep(600 * time.Millisecond)
			if rnClosed(v.wait) {
				t.Fatalf("hold %d ended before its window changed or timed out", holds)
			}
			c.started(fmt.Sprintf("%s?n=%d", rnAway, i), fmt.Sprintf("LN%d", i))
			if !rnClosed(v.wait) {
				t.Fatalf("navigation %d did not retire the older window's wait", i)
			}
		}
		held := time.Since(start)
		if got != "refused: "+refusedHistory {
			t.Fatalf("a read across %d navigations that never commit, held for %s: %q, want the history refusal", holds, held.Round(time.Millisecond), got)
		}
		if holds < 3 {
			t.Errorf("the read was held %d times before the limit, want a new hold for each early window", holds)
		}
		if limit := 3 * time.Second; held > limit {
			t.Errorf("the read was held for %s, more than the total limit %s", held.Round(time.Millisecond), limit)
		}
		fresh := c.command("Runtime.evaluate", map[string]any{"expression": "location.href"})
		if fv := c.g.fromCommand(fresh, fresh.id, true); fv.wait == nil {
			t.Fatalf("a new read in the current window: %s, want its own hold", rnClassify(fv))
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
