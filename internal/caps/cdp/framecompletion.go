package cdp

import (
	"encoding/json"
	"time"
)

const parentCompletionBound = 250 * time.Millisecond

type frameCompletion struct {
	children map[string]bool
	events   []*heldFrameAttach
	timer    *time.Timer
}

func rootCompletionEvent(m *message) bool {
	switch m.Method {
	case "Page.domContentEventFired", "Page.loadEventFired", "Page.frameStoppedLoading":
		return true
	case "Page.lifecycleEvent":
		var p struct{ Name string }
		return json.Unmarshal(m.Params, &p) == nil && (p.Name == "DOMContentLoaded" || p.Name == "load" || p.Name == "networkAlmostIdle" || p.Name == "networkIdle")
	}
	return false
}

func (g *guard) holdRootCompletionLocked(m *message, v *browserVerdict) bool {
	raw := v.forward
	if !rootCompletionEvent(m) {
		return false
	}
	s := m.SessionID
	c := g.frameCompletions[s]
	if c == nil {
		if len(g.frameAttaches) == 0 || len(g.frameCompletions) >= maxHeldAnswers {
			return false
		}
		children := map[string]bool{}
		for k := range g.frameAttaches {
			if k.session == s {
				children[k.frame] = true
			}
		}
		if len(children) == 0 {
			return false
		}
		c = &frameCompletion{children: children}
	}
	if len(c.events) >= 8 {
		g.flushFullCompletionLocked(s, raw, v)
		return true
	}
	reserve := g.reserveCompletion
	if reserve == nil {
		reserve = g.holdReservation
	}
	r, ok := reserve(raw)
	if !ok {
		g.flushFullCompletionLocked(s, raw, v)
		return true
	}
	c.events = append(c.events, &heldFrameAttach{data: raw, reservation: r})
	if c.timer == nil {
		if g.frameCompletions == nil {
			g.frameCompletions = map[string]*frameCompletion{}
		}
		g.frameCompletions[s] = c
		g.invalidatePlacement()
		c.timer = g.afterFunc(min(holdTimeout(), parentCompletionBound), func() { g.expireRootCompletion(s, c) })
	}
	return true
}

func (g *guard) flushRootBoundaryLocked(m *message, v *browserVerdict) {
	if g.frameCompletions[m.SessionID] == nil {
		return
	}
	t := g.sessionTargetLocked(m.SessionID)
	if t == nil || t.gone || g.sessionRefusedLocked(m.SessionID) || !rootDocumentBoundary(m, t.id) {
		return
	}
	page := g.finishRootCompletionLocked(m.SessionID, true)
	if v.forward != nil {
		page = append(page, v.forward)
		v.forward = nil
	}
	v.page = append(page, v.page...)
}

func rootDocumentBoundary(m *message, root string) bool {
	switch m.Method {
	case "Page.frameStartedNavigating", "Page.lifecycleEvent":
		var p struct{ FrameID, Name string }
		return json.Unmarshal(m.Params, &p) == nil && p.FrameID == root && (m.Method == "Page.frameStartedNavigating" || p.Name == "init")
	case "Page.frameNavigated":
		var p struct{ Frame struct{ ID string } }
		return json.Unmarshal(m.Params, &p) == nil && p.Frame.ID == root
	}
	return false
}

func (g *guard) flushFullCompletionLocked(s string, raw []byte, v *browserVerdict) {
	page := g.finishRootCompletionLocked(s, true)
	page = append(page, raw)
	v.page = append(page, v.page...)
}

func (g *guard) finishRootCompletionLocked(s string, deliver bool) (page [][]byte) {
	c := g.frameCompletions[s]
	if c == nil {
		return nil
	}
	delete(g.frameCompletions, s)
	g.invalidatePlacement()
	c.timer.Stop()
	for _, h := range c.events {
		if deliver {
			page = append(page, h.data)
			g.pendingRelease = append(g.pendingRelease, h.reservation)
		} else {
			h.reservation.Release()
		}
	}
	return page
}

func (g *guard) settleRootCompletionsLocked(m *message, frame string, v *browserVerdict) {
	for s, c := range g.frameCompletions {
		if g.gone[s] || g.sessionRefusedLocked(s) || g.sessions[s] == nil {
			g.finishRootCompletionLocked(s, false)
			continue
		}
		for child := range c.children {
			state := g.frameEventStateLocked(child)
			if state == frameHidden || state == frameVisible && g.liveOOPIFLocked(child) || child == frame && (frameRemoved(m) || m.SessionID == s && state == frameVisible && m.Method == "Page.frameNavigated") {
				delete(c.children, child)
			}
		}
		if len(c.children) == 0 {
			v.page = append(v.page, g.finishRootCompletionLocked(s, true)...)
		}
	}
}

func (g *guard) liveOOPIFLocked(id string) bool {
	t := g.targets[id]
	return t != nil && !t.gone && t.typ == "iframe"
}

func (g *guard) expireRootCompletion(s string, c *frameCompletion) {
	g.deliveryMu.Lock()
	defer g.deliveryMu.Unlock()
	g.mu.Lock()
	if g.frameCompletions[s] != c {
		g.mu.Unlock()
		return
	}
	page := g.finishRootCompletionLocked(s, g.sessions[s] != nil && !g.gone[s] && !g.sessionRefusedLocked(s))
	release := g.takeReleasesLocked()
	flush := g.flushAsync
	g.mu.Unlock()
	if flush != nil {
		flush(nil, page)
	}
	releaseReservations(release)
}
