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

func (g *guard) recordOwnTargetInfoLocked(t *target, info targetInfo) {
	verdict := g.targetVerdictLocked(t)
	if workerTypes[t.typ] && (verdict.loaded() || contextOriginProtected(g.o, info.SecurityOrigin) || contextOriginProtected(g.o, info.ContextOrigin)) {
		t.workerOwnProtected = true
	}
	if t.typ == "worker" && t.url == "" && t.attachingOrigin == "" && !t.workerNeedsWitness {
		t.attachingOrigin = g.dedicatedAttachingOriginLocked(t)
	}
	if t.typ == "iframe" && (info.SecurityOrigin != "" || info.ContextOrigin != "") {
		for _, origin := range []string{info.SecurityOrigin, info.ContextOrigin} {
			if contextOriginProtected(g.o, origin) {
				g.rememberFrameOriginLocked(t.id, t.id, t.url, origin)
			}
		}
	}
}

func (g *guard) resumeDedicatedLocked(t *target, m *message, sid string, waiting bool) ([]byte, [][]byte) {
	if t == nil || t.typ != "worker" || t.url != "" || t.attachingOrigin == "" {
		return nil, nil
	}
	if contextOriginProtected(g.o, t.attachingOrigin) {
		return nil, g.markLocked(t)
	}
	if !waiting || t.protected || g.sessionRefusedLocked(m.SessionID) {
		return nil, nil
	}
	params := decodeParams(m.Params)
	params["waitingForDebugger"] = false
	m.Params = encode(params)
	return encode(m), [][]byte{g.resumeLocked(sid, t.id)}
}

func (g *guard) dedicatedAttachingOriginLocked(t *target) string {
	owner := g.sessionOwnerLocked(g.attachParent)
	for _, id := range []string{t.openerFrame, t.parentFrame, t.opener} {
		if creator := g.targets[id]; g.ambiguousWorkerOwnerLocked(creator) {
			t.workerNeedsWitness = true
			g.invalidatePlacement()
			return ""
		}
	}
	if g.ambiguousWorkerOwnerLocked(owner) {
		t.workerNeedsWitness = true
		g.invalidatePlacement()
		return ""
	}
	if owner == nil || owner.gone || owner.ctx != t.ctx || owner.typ != "page" && owner.typ != "iframe" && owner.typ != "webview" {
		return ""
	}
	nt := g.navTargets[owner.id]
	if nt == nil || !nt.done || nt.failed || nt.unsure || nt.navigationURL != "" || len(nt.loading) != 0 || nt.loaderID == "" || chromeErrorDocument(nt.documentURL) || nt.errorURL != "" {
		return ""
	}
	for _, origin := range []string{nt.securityOrigin, nt.defaultOrigin} {
		if contextOriginProtected(g.o, origin) {
			return origin
		}
	}
	if owner.protected || g.sessionRefusedLocked(g.attachParent) {
		return ""
	}
	for _, origin := range []string{nt.securityOrigin, nt.defaultOrigin} {
		if g.ordinaryOwnOrigin(origin) {
			return origin
		}
	}
	return ""
}

func (g *guard) ambiguousWorkerOwnerLocked(owner *target) bool {
	return owner != nil && !owner.gone && g.framesProtectedLocked(owner.id)
}

func (g *guard) awaitingWorkerWitnessLocked(t *target) bool {
	return t != nil && !t.gone && !t.protected && t.typ == "worker" && t.workerNeedsWitness && !g.currentWorkerWitnessLocked(t)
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
	g.invalidatePlacement()
	if !t.gone && !t.protected && g.decide(t, false) {
		t.protected = true
		g.invalidatePlacement()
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
		g.invalidatePlacement()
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
	g.invalidatePlacement()
	if g.verifiedOwnOrdinaryLocked(t) {
		t.protected = false
		g.invalidatePlacement()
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
