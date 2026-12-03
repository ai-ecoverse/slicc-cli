package cdp

import (
	"encoding/json"
	"slices"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/link"
)

type recoverySignal struct {
	session     *session
	target      *target
	stamp       documentStamp
	revision    uint64
	unique      string
	data        []byte
	reservation *link.Reservation
	timer       *time.Timer
}

func (g *guard) recoverySignalCandidate(t *target, nt *navTarget) bool {
	if t == nil || t.typ != "page" || t.gone || t.protected || t.executingProtected || t.contextMark != nil {
		return false
	}
	if nt == nil || nt.failed || !nt.done || nt.documentsOnly || !nt.historyLocked || !nt.blockConfirmed || !nt.blockedSealed || nt.blockedHistoryURL == "" || nt.errorURL != "" {
		return false
	}
	return (t.url == nt.documentURL || t.url == nt.blockedHistoryURL) && t.ordinaryDocument.current(nt) && !g.framesProtectedLocked(t.id) && !g.frameUnderProtectedLocked(t.id)
}

func (g *guard) holdRecoverySignalLocked(m *message, data []byte) {
	s := g.sessions[m.SessionID]
	if s == nil || len(g.recoverySignals) >= maxHeldAnswers || g.sessionRefusedLocked(s.id) {
		return
	}
	t, nt := g.targets[s.target], g.navTargets[s.target]
	if !g.recoverySignalCandidate(t, nt) || s.eventLoader != nt.loaderID {
		return
	}
	unique := ""
	switch m.Method {
	case "DOM.documentUpdated":
		p, ok := decodeObject(m.Params)
		if !ok || len(p) != 0 {
			return
		}
	case "Runtime.executionContextCreated":
		var p struct{ Context execContext }
		if json.Unmarshal(m.Params, &p) != nil || !defaultContextOf(p.Context, t) || p.Context.UniqueID == "" || p.Context.Origin != nt.securityOrigin {
			return
		}
		unique = p.Context.UniqueID
	default:
		return
	}
	var r *link.Reservation
	if g.tryReserveBytes != nil {
		r = g.tryReserveBytes(cap(data))
		if r == nil {
			return
		}
	}
	h := &recoverySignal{session: s, target: t, stamp: t.ordinaryDocument, revision: t.documentRevision, unique: unique, data: data, reservation: r}
	g.recoverySignals = append(g.recoverySignals, h)
	h.timer = time.AfterFunc(holdTimeout(), func() { g.expireRecoverySignal(h) })
}

func (g *guard) expireRecoverySignal(h *recoverySignal) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if i := slices.Index(g.recoverySignals, h); i >= 0 {
		h.timer.Stop()
		g.recoverySignals = slices.Delete(g.recoverySignals, i, i+1)
		h.reservation.Release()
	}
}

func (g *guard) validRecoverySignalLocked(h *recoverySignal, m *message) bool {
	s, t := h.session, h.target
	nt := g.navTargets[t.id]
	if g.lost || g.gone[s.id] || g.sessions[s.id] != s || g.targets[t.id] != t || t.documentRevision != h.revision || !h.stamp.current(nt) || s.eventLoader != h.stamp.loader || g.sessionRefusedLocked(s.id) || !g.recoverySignalCandidate(t, nt) {
		return false
	}
	if m.SessionID != s.id {
		return true
	}
	switch m.Method {
	case "Runtime.executionContextDestroyed", "Runtime.executionContextsCleared":
		return h.unique == ""
	case "Page.frameStartedNavigating", "Page.documentOpened":
		return false
	}
	return true
}

func (g *guard) settleRecoverySignalsLocked(m *message, v *browserVerdict) {
	var ready [][]byte
	if len(g.recoverySignals) == 0 {
		return
	}
	g.recoverySignals = slices.DeleteFunc(g.recoverySignals, func(h *recoverySignal) bool {
		if g.validRecoverySignalLocked(h, m) {
			nt := h.stamp.target
			if g.lockedContentEventsLocked(h.session.id) || (h.unique != "" && (nt.defaultUnique != h.unique || nt.defaultLoader != h.stamp.loader)) {
				return false
			}
			ready = append(ready, h.data)
		}
		h.timer.Stop()
		g.pendingRelease = append(g.pendingRelease, h.reservation)
		return true
	})
	if len(ready) > 0 {
		if v.forward != nil {
			ready = append(ready, v.forward)
			v.forward = nil
		}
		v.page = append(ready, v.page...)
	}
}
