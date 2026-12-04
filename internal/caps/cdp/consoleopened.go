package cdp

import "encoding/json"

type openedConsole struct {
	frame *consoleFrame
	realm *worldCtx
	id    int64
	epoch uint64
}

func (g *guard) holdOpenedConsoleLocked(m *message, data []byte) {
	if m.Method != "Runtime.consoleAPICalled" && m.Method != "Runtime.exceptionThrown" {
		return
	}
	t := g.consoleTargetLocked(m.SessionID)
	if t == nil {
		return
	}
	p, _ := decodeObject(m.Params)
	if m.Method == "Runtime.exceptionThrown" {
		if _, extra := p["executionContextId"]; extra {
			return
		}
		p, _ = p["exceptionDetails"].(map[string]any)
	}
	n, _ := p["executionContextId"].(json.Number)
	id, err := n.Int64()
	if err != nil || id <= 0 {
		return
	}
	root := t.console.frames[t.id]
	if root == nil || !root.verified || root.restore.max > root.restore.guard || root.open.max != root.open.guard+1 || root.open.clients[g.sessions[m.SessionID]] != root.open.max {
		return
	}
	realm := t.console.realms[id]
	if realm == nil {
		return
	}
	r := realm.console[m.SessionID]
	if r.frame != root || r.session != g.sessions[m.SessionID] || root.navigating || g.contextHiddenLocked(t.id, id) {
		return
	}
	if h := g.retainRecoverySignalLocked(r.session, t, m.Method, realm.unique, data); h != nil {
		h.opened = &openedConsole{root, realm, id, root.open.max}
	}
}

func (g *guard) settleOpenedConsoleLocked(h *recoverySignal, m *message) (keep, publish bool) {
	o := h.opened
	t := g.consoleTargetLocked(h.session.id)
	if t != h.target || g.sessions[h.session.id] != h.session || t.console.frames[t.id] != o.frame || t.console.realms[o.id] != o.realm || o.realm.console[h.session.id].frame != o.frame || o.frame.navigating || o.frame.open.max != o.epoch || g.contextHiddenLocked(t.id, o.id) {
		return false, false
	}
	if o.frame.open.guard < o.epoch {
		return true, false
	}
	if m.Method != "Page.documentOpened" || g.navSessions[m.SessionID] != o.frame.guard || m.SessionID != o.frame.guard.session || o.frame.open.guard != o.epoch {
		return false, false
	}
	return false, g.consoleContextLocked(t, h.session.id, o.id)
}
