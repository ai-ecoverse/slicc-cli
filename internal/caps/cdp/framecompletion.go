package cdp

import (
	"encoding/json"
	"time"
)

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

func (g *guard) holdRootCompletionLocked(m *message, raw []byte) bool {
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
		return true
	}
	r, ok := g.holdReservation(raw)
	if !ok {
		return true
	}
	c.events = append(c.events, &heldFrameAttach{data: raw, reservation: r})
	if c.timer == nil {
		if g.frameCompletions == nil {
			g.frameCompletions = map[string]*frameCompletion{}
		}
		g.frameCompletions[s] = c
		c.timer = time.AfterFunc(holdTimeout(), func() { g.expireRootCompletion(s, c) })
	}
	return true
}

func (g *guard) finishRootCompletionLocked(s string, deliver bool) (page [][]byte) {
	c := g.frameCompletions[s]
	if c == nil {
		return nil
	}
	delete(g.frameCompletions, s)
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
		if c.children[frame] {
			state := g.frameEventStateLocked(frame)
			if state == frameHidden || frameRemoved(m) || m.SessionID == s && state == frameVisible && m.Method == "Page.frameNavigated" {
				delete(c.children, frame)
			}
		}
		if len(c.children) == 0 {
			v.page = append(v.page, g.finishRootCompletionLocked(s, true)...)
		}
	}
}

func (g *guard) expireRootCompletion(s string, c *frameCompletion) {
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
