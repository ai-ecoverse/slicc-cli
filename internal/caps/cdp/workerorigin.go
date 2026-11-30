package cdp

import "encoding/json"

type workerWitness struct {
	guard        *navTarget
	guardSession string
	session      string
	client       *session
	context      int64
	unique       string
}

func (g *guard) currentWorkerWitnessLocked(t *target) bool {
	w := t.workerWitness
	if w == nil || w.guard != g.navTargets[t.id] || w.guard.failed || w.guard.session != w.guardSession || g.navSessions[w.guardSession] != w.guard {
		return false
	}
	return w.client == nil || g.sessions[w.session] == w.client && !w.client.refused
}

func (g *guard) retireWorkerWitnessLocked(t *target) [][]byte {
	if t == nil || t.workerWitness == nil {
		return nil
	}
	t.workerWitness = nil
	if !t.gone && !t.protected && g.decide(t, false) {
		t.protected = true
		return g.protectLocked(t)
	}
	return nil
}

func (g *guard) observeWorkerOriginLocked(m *message) [][]byte {
	switch m.Method {
	case "Runtime.executionContextCreated", "Runtime.executionContextDestroyed", "Runtime.executionContextsCleared":
	default:
		return nil
	}
	t := g.sessionTargetLocked(m.SessionID)
	nt := g.navSessions[m.SessionID]
	if nt != nil {
		t = g.targets[nt.target]
	}
	if t == nil || t.gone || !workerTypes[t.typ] {
		return nil
	}
	if m.Method != "Runtime.executionContextCreated" {
		if t.workerWitness.matchesLoss(m) {
			return g.retireWorkerWitnessLocked(t)
		}
		return nil
	}
	var p struct {
		Context execContext `json:"context"`
	}
	if json.Unmarshal(m.Params, &p) != nil || !defaultContextOf(p.Context, t) {
		return nil
	}
	if contextOriginProtected(g.o, p.Context.Origin) {
		t.workerWitness = nil
		return g.markLocked(t)
	}
	if nt == nil {
		if g.sessionRefusedLocked(m.SessionID) {
			return nil
		}
		nt = g.navTargets[t.id]
	}
	if nt == nil || nt.failed || nt != g.navTargets[t.id] || nt.session == "" || g.navSessions[nt.session] != nt {
		return nil
	}
	if !g.ordinaryOwnOrigin(p.Context.Origin) || p.Context.ID == 0 || m.SessionID != nt.session && p.Context.UniqueID == "" {
		return g.retireWorkerWitnessLocked(t)
	}
	t.workerWitness = &workerWitness{nt, nt.session, m.SessionID, g.sessions[m.SessionID], p.Context.ID, p.Context.UniqueID}
	if g.verifiedOwnOrdinaryLocked(t) {
		t.protected = false
	}
	return nil
}

func (w *workerWitness) matchesLoss(m *message) bool {
	if w == nil {
		return false
	}
	if m.Method == "Runtime.executionContextsCleared" {
		return m.SessionID == w.session || m.SessionID == w.guardSession
	}
	var p struct {
		ID     int64  `json:"executionContextId"`
		Unique string `json:"executionContextUniqueId"`
	}
	if json.Unmarshal(m.Params, &p) != nil {
		return false
	}
	if p.Unique != "" && w.unique != "" {
		return p.Unique == w.unique
	}
	return m.SessionID == w.session && p.ID == w.context
}
