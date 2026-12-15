package cdp

import "encoding/json"

type consoleReceipt struct {
	session      *session
	frame        *consoleFrame
	defaultWorld bool
	origin       string
	worker       *navTarget
}

func (g *guard) consoleWithheldLocked(check string) bool {
	if g.consoleCheck == "" {
		g.consoleCheck = check
	}
	return false
}

func (g *guard) logConsoleWithheldLocked(method string) {
	check := g.consoleCheck
	if check == "" {
		check = "unnamed"
	}
	g.logf("cdp: a console event was withheld method=%s check=%s", method, check)
}

func (g *guard) consoleTargetLocked(sid string) *target {
	t := g.sessionTargetLocked(sid)
	if sid == "" || t == nil || t.gone || g.lost || g.gone[sid] {
		g.consoleWithheldLocked("session")
		return nil
	}
	if t.contextMark != nil || t.executingProtected {
		g.consoleWithheldLocked("protected-document")
		return nil
	}
	if t.frameRemoved || t.originUnreadable {
		g.consoleWithheldLocked("frame-origin")
		return nil
	}
	if g.sessionRefusedLocked(sid) || g.sealedSessionLocked(sid) != nil || g.lockedContentEventsLocked(sid) {
		g.consoleWithheldLocked("refused-sealed-or-locked")
		return nil
	}
	if g.targetUnconfirmedLocked(t.id) || g.targetLoadedLocked(t) {
		g.consoleWithheldLocked("unconfirmed-or-protected-target")
		return nil
	}
	nt := g.navTargets[t.id]
	if nt == nil || !nt.done || nt.failed || nt.session == "" || g.navSessions[nt.session] != nt {
		g.consoleWithheldLocked("setup")
		return nil
	}
	return t
}

func consoleReceiptCheck(f *consoleFrame) string {
	switch {
	case f == nil:
		return "frame-unrecorded"
	case f.navigating:
		return "frame-navigating"
	}
	return "default-origin"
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
			g.logf("cdp: a console context got no receipt root=%t check=%s", c.AuxData.FrameID == t.id, consoleReceiptCheck(r.frame))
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
	if id <= 0 || s == nil || s.full {
		return g.consoleWithheldLocked("context-untracked")
	}
	if g.contextHiddenLocked(t.id, id) {
		return g.consoleWithheldLocked("context-hidden")
	}
	c := t.console.realms[id]
	if c == nil {
		return g.consoleWithheldLocked("realm-unrecorded")
	}
	r, ok := c.console[sid]
	if !ok || r.session != g.sessions[sid] {
		return g.consoleWithheldLocked("receipt-missing")
	}
	if r.frame != nil && r.defaultWorld && !g.consoleContextOrigin(r.origin, r.frame, t) {
		return g.consoleWithheldLocked("default-origin")
	}
	if r.worker != nil {
		return r.worker == g.navTargets[t.id] && g.consoleWorkerLocked(t) || g.consoleWithheldLocked("worker")
	}
	return r.frame != nil && g.consoleFrameLocked(t, c.frame, true) == r.frame || g.consoleWithheldLocked("receipt-stale")
}

func (g *guard) consoleAllFramesLocked(t *target) bool {
	if workerTypes[t.typ] {
		return g.consoleWorkerLocked(t) || g.consoleWithheldLocked("worker")
	}
	if t.console.full || g.consoleFrameLocked(t, t.id, false) == nil {
		return g.consoleWithheldLocked("frame-table")
	}
	for id := range t.console.frames {
		if g.consoleFrameLocked(t, id, false) == nil {
			return g.consoleWithheldLocked("frame-table")
		}
	}
	for id := range g.frames[t.id] {
		if t.console.frames[id] == nil {
			return g.consoleWithheldLocked("frame-unrecorded")
		}
	}
	if s := g.shown[t.id]; s != nil {
		if s.full {
			return g.consoleWithheldLocked("context-untracked")
		}
		for _, c := range s.contexts {
			if t.console.frames[c.frame] == nil {
				return g.consoleWithheldLocked("context-frame-unrecorded")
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
	g.consoleCheck = ""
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
				return g.consoleWithheldLocked("worker-entry")
			}
		}
	}
	return g.consoleAllFramesLocked(t)
}
