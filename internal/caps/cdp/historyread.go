package cdp

import "time"

type historyReadWait struct {
	ready  chan struct{}
	timer  *time.Timer
	epoch  uint64
	loader string
	done   bool
}

func (g *guard) historyReadHoldLocked(nt *navTarget, c *command, explicit bool) <-chan struct{} {
	h := &nt.window
	if explicit || h.loader == "" || h.waiting || h.unique != "" || nt.loaderID != h.loader || !g.ordinaryHistoryDocumentLocked(nt) {
		return nil
	}
	if w := h.read; w != nil && w.epoch == h.epoch && w.loader == h.loader {
		if w.done {
			return nil
		}
		return w.ready
	}
	h.releaseRead(true)
	w := &historyReadWait{ready: make(chan struct{}), epoch: h.epoch, loader: h.loader}
	h.read = w
	w.timer = time.AfterFunc(holdTimeout(), func() { g.expireHistoryRead(h, w) })
	g.logf("cdp: holding a read until the browser reports the verified document's default context target=%s session=%s method=%s", nt.target, c.session, c.method)
	return w.ready
}

func (h *historyWindow) releaseRead(forget bool) {
	w := h.read
	if w == nil {
		return
	}
	if forget {
		h.read = nil
	}
	if w.done {
		return
	}
	w.done = true
	w.timer.Stop()
	close(w.ready)
}

func (g *guard) expireHistoryRead(h *historyWindow, w *historyReadWait) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if h.read != w || w.done {
		return
	}
	g.logf("cdp: the browser did not report the verified document's default context within the hold timeout")
	h.releaseRead(false)
}
