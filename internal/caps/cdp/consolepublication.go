package cdp

import "encoding/json"

type consoleReceipt struct {
	session      *session
	frame        *consoleFrame
	defaultWorld bool
	origin       string
	worker       *navTarget
}

func (g *guard) consoleTargetLocked(sid string) *target {
	t := g.sessionTargetLocked(sid)
	if sid == "" || t == nil || t.gone || t.executingProtected || t.contextMark != nil || t.frameRemoved || t.originUnreadable || g.lost || g.gone[sid] || g.sessionRefusedLocked(sid) || g.sealedSessionLocked(sid) != nil || g.lockedContentEventsLocked(sid) || g.targetUnconfirmedLocked(t.id) || g.targetLoadedLocked(t) {
		return nil
	}
	nt := g.navTargets[t.id]
	if nt == nil || !nt.done || nt.failed || nt.session == "" || g.navSessions[nt.session] != nt {
		return nil
	}
	return t
}

func (g *guard) noteConsoleContextLocked(sid string, c execContext) {
	t := g.sessionTargetLocked(sid)
	if t == nil {
		return
	}
	s := g.shown[t.id]
	if s == nil || s.full {
		return
	}
	w := s.contexts[c.ID]
	if w == nil {
		return
	}
	if prior := t.console.realms[c.ID]; prior != nil && prior != w && prior.unique == w.unique {
		w.console = prior.console
	}
	if t.console.realms == nil {
		t.console.realms = map[int64]*worldCtx{}
	}
	if len(t.console.realms) >= g.maxWorlds && t.console.realms[c.ID] == nil {
		return
	}
	t.console.realms[c.ID] = w
	delete(w.console, sid)
	if c.ID <= 0 || c.UniqueID == "" || c.UniqueID != w.unique || contextOriginProtected(g.o, c.Origin) {
		return
	}
	r := consoleReceipt{session: g.sessions[sid], defaultWorld: c.AuxData.IsDefault, origin: c.Origin}
	if workerTypes[t.typ] {
		if g.navTargets[t.id] == nil {
			return
		}
		r.worker = g.navTargets[t.id]
	} else {
		r.frame = g.consoleCandidateLocked(t, c.AuxData.FrameID)
		if r.frame == nil || r.frame.navigating || c.AuxData.IsDefault && !g.consoleContextOrigin(c.Origin, r.frame, t) {
			return
		}
	}
	if w.console == nil {
		w.console = map[string]consoleReceipt{}
	}
	w.console[sid] = r
}

func (g *guard) consoleContextLocked(t *target, sid string, id int64) bool {
	s := g.shown[t.id]
	if id <= 0 || s == nil || s.full || g.contextHiddenLocked(t.id, id) {
		return false
	}
	c := t.console.realms[id]
	if c == nil {
		return false
	}
	r, ok := c.console[sid]
	if !ok || r.session != g.sessions[sid] {
		return false
	}
	if r.frame != nil && r.defaultWorld && !g.consoleContextOrigin(r.origin, r.frame, t) {
		return false
	}
	if r.worker != nil {
		return r.worker == g.navTargets[t.id] && g.consoleWorkerLocked(t)
	}
	return r.frame != nil && g.consoleFrameLocked(t, c.frame, true) == r.frame
}

func (g *guard) consoleAllFramesLocked(t *target) bool {
	if workerTypes[t.typ] {
		return g.consoleWorkerLocked(t)
	}
	if t.console.full || g.consoleFrameLocked(t, t.id, false) == nil {
		return false
	}
	for id := range t.console.frames {
		if g.consoleFrameLocked(t, id, false) == nil {
			return false
		}
	}
	for id := range g.frames[t.id] {
		if t.console.frames[id] == nil {
			return false
		}
	}
	if s := g.shown[t.id]; s != nil {
		if s.full {
			return false
		}
		for _, c := range s.contexts {
			if t.console.frames[c.frame] == nil {
				return false
			}
		}
	}
	return true
}

func consoleMethod(method string) bool {
	switch method {
	case "Runtime.consoleAPICalled", "Runtime.exceptionThrown", "Console.messageAdded", "Log.entryAdded":
		return true
	}
	return false
}

func (g *guard) consoleEventAllowedLocked(sid, method string, p map[string]any) bool {
	t := g.consoleTargetLocked(sid)
	if t == nil {
		return false
	}
	id := func(obj map[string]any) int64 {
		n, _ := obj["executionContextId"].(json.Number)
		v, _ := n.Int64()
		return v
	}
	switch method {
	case "Runtime.consoleAPICalled":
		return g.consoleContextLocked(t, sid, id(p))
	case "Runtime.exceptionThrown":
		details, _ := p["exceptionDetails"].(map[string]any)
		_, top := p["executionContextId"]
		return g.consoleContextLocked(t, sid, id(details)) && (!top || g.consoleContextLocked(t, sid, id(p)))
	case "Log.entryAdded":
		e, _ := p["entry"].(map[string]any)
		if w, ok := e["workerId"]; ok {
			id, _ := w.(string)
			worker := g.targets[id]
			if worker == nil || worker.ctx != t.ctx || worker.gone || worker.protected || !g.consoleWorkerLocked(worker) {
				return false
			}
		}
	}
	return g.consoleAllFramesLocked(t)
}
