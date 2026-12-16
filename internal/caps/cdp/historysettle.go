package cdp

import "time"

type historySettleWait struct {
	ready chan struct{}
	timer *time.Timer
	done  bool
}

func contextFreeRead(c *command) bool {
	switch c.method {
	case "Runtime.evaluate":
		_, named := c.params["contextId"]
		_, unique := c.params["uniqueContextId"]
		return !named && !unique
	case "Runtime.callFunctionOn":
		_, named := c.params["executionContextId"]
		_, unique := c.params["uniqueContextId"]
		_, object := c.params["objectId"]
		return !named && !unique && !object
	}
	return false
}

func (g *guard) historySettleHoldLocked(c *command, reason string) (pageVerdict, bool) {
	if reason != refusedHistory || c.settleHeld || g.lost || !contextFreeRead(c) {
		return pageVerdict{}, false
	}
	s := g.sessions[c.session]
	if s == nil || !navTypes[s.typ] {
		return pageVerdict{}, false
	}
	nt := g.navTargets[s.target]
	if nt == nil || !nt.historyLocked || !nt.done || nt.failed || nt.session == "" || g.navSessions[nt.session] != nt {
		return pageVerdict{}, false
	}
	h := &nt.window
	if !h.waiting || h.traversal || h.lapsed == h.epoch+1 {
		return pageVerdict{}, false
	}
	w := h.settling
	if w == nil {
		w = &historySettleWait{ready: make(chan struct{})}
		h.settling = w
		w.timer = g.afterFunc(holdTimeout(), func() { g.expireHistorySettle(h, w) })
		g.logf("cdp: holding a read until the guard sees the history window's commit target=%s session=%s method=%s", nt.target, c.session, c.method)
	}
	c.settleHeld = true
	return pageVerdict{wait: w.ready}, true
}

func (h *historyWindow) endSettling() {
	w := h.settling
	if w == nil {
		return
	}
	h.settling = nil
	w.done = true
	w.timer.Stop()
	close(w.ready)
}

func (g *guard) expireHistorySettle(h *historyWindow, w *historySettleWait) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if h.settling != w || w.done {
		return
	}
	g.logf("cdp: the guard did not see the history window's commit within the hold timeout")
	h.lapsed = h.epoch + 1
	h.endSettling()
}
