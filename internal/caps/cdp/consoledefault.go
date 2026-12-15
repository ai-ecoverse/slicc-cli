package cdp

import "encoding/json"

type consoleReports struct {
	guard   uint64
	clients map[*session]uint64
	max     uint64
}

func (r *consoleReports) report(s *session, private bool, limit int) bool {
	if private {
		r.guard++
		return r.guard > r.max
	}
	if s == nil {
		return true
	}
	if r.clients == nil {
		r.clients = map[*session]uint64{}
	}
	if r.clients[s] == 0 && len(r.clients) >= limit {
		r.max = ^uint64(0)
		return true
	}
	r.clients[s]++
	n := r.clients[s]
	first := n > r.max && n > r.guard
	r.max = max(r.max, n)
	return first
}

func (g *guard) retireConsoleRealmLocked(target string, id int64, unique string, created bool) {
	t := g.targets[target]
	if t == nil {
		return
	}
	r := t.console.realms[id]
	if r != nil && (!created || r.unique != unique) {
		delete(t.console.realms, id)
	}
	if !created && unique != "" {
		for cid, r := range t.console.realms {
			if r.unique == unique {
				delete(t.console.realms, cid)
			}
		}
	}
}

func (g *guard) consoleCandidateLocked(t *target, id string) *consoleFrame {
	if id == "" {
		return nil
	}
	f := t.console.frames[id]
	if f == nil && id == t.id {
		nt := g.navTargets[t.id]
		if nt != nil && nt.navigationURL == "" && !nt.unsure {
			f = &consoleFrame{frame: confirmFrame{ID: id}, guard: nt, placeholder: true}
			if t.console.frames == nil {
				t.console.frames = map[string]*consoleFrame{}
			}
			t.console.frames[id] = f
		}
	}
	return f
}

func (g *guard) consoleStopLocked(m *message) {
	nt := g.navSessions[m.SessionID]
	if nt == nil || nt != g.navTargets[nt.target] || nt.session != m.SessionID {
		return
	}
	t := g.targets[nt.target]
	if t == nil {
		return
	}
	var p struct{ FrameID, RequestID, Type string }
	if json.Unmarshal(m.Params, &p) != nil {
		return
	}
	if m.Method == "Page.frameStoppedLoading" {
		if f := t.console.frames[p.FrameID]; f != nil {
			f.navigating = false
			f.restrictedPending = false
		}
		return
	}
	if p.RequestID == "" || p.Type != "Document" {
		return
	}
	for _, f := range t.console.frames {
		if f.pendingLoader == p.RequestID {
			f.navigating = false
			f.restrictedPending = false
		}
	}
}

func (t *target) clearConsoleChildren() {
	for id := range t.console.frames {
		if id != t.id {
			delete(t.console.frames, id)
		}
	}
}

func (g *guard) consoleDocumentEventLocked(t *target, m *message, d confirmFrame, kind string) {
	if t == nil {
		return
	}
	private := g.navSessions[m.SessionID] != nil
	restore := kind == "BackForwardCacheRestore"
	if f := t.console.frames[d.ID]; f != nil && f.placeholder {
		delete(t.console.frames, d.ID)
		clear(t.console.realms)
	}
	prior := t.console.frames[d.ID]
	match := prior != nil && prior.frame == d && prior.guard == g.navTargets[t.id] && !prior.navigating
	if match && m.Method == "Page.documentOpened" {
		first := prior.open.report(g.sessions[m.SessionID], private, g.maxWorlds)
		if private && !prior.verified {
			g.recordConsoleFrameLocked(t, d, true, false, false)
		}
		if first && d.ID == t.id {
			t.clearConsoleChildren()
		}
		return
	}
	if match && restore && (prior.restore.guard != 0 || prior.restore.max != 0) && !prior.restore.report(g.sessions[m.SessionID], private, g.maxWorlds) {
		if private {
			g.recordConsoleFrameLocked(t, d, true, false, false)
		}
		return
	}
	g.consoleCommitLocked(t, m, d, private, restore)
}

func (g *guard) consoleCommitLocked(t *target, m *message, d confirmFrame, private, restore bool) {
	g.recordConsoleFrameLocked(t, d, private, restore, false)
	f := t.console.frames[d.ID]
	if f == nil || f.frame != d {
		return
	}
	if restore {
		f.restore.report(g.sessions[m.SessionID], private, g.maxWorlds)
	}
	if private && m.Method == "Page.frameNavigated" && !f.navigated {
		f.navigated = true
		if !f.verified && d.ID == t.id {
			g.recordConsoleFrameLocked(t, d, true, false, false)
		}
	}
}

func (g *guard) retainConsoleRecoveryLocked(m *message, data []byte) {
	if m.Method != "Log.entryAdded" {
		g.holdOpenedConsoleLocked(m, data)
		return
	}
	v := g.logEntryEvent(m, data)
	if v.forward != nil {
		g.holdRecoverySignalLocked(m, v.forward)
	}
}

func (g *guard) recoveryConsoleReadyLocked(h *recoverySignal) bool {
	if h.method != "Log.entryAdded" {
		return true
	}
	var m message
	if json.Unmarshal(h.data, &m) != nil {
		return false
	}
	p, _ := decodeObject(m.Params)
	return g.consoleEventAllowedLocked(h.session.id, h.method, p)
}
