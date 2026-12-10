package cdp

import (
	"encoding/json"
	"slices"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/link"
)

type recoverySignal struct {
	session       *session
	target        *target
	stamp         documentStamp
	sheetOwner    coverageOwner
	consoleRoot   *consoleFrame
	opened        *openedConsole
	childRevision uint64
	revision      uint64
	unique        string
	method        string
	data          []byte
	reservation   *link.Reservation
	timer         *time.Timer
}

func (g *guard) noteRecoveryContextLocked(m *message) {
	s := g.sessions[m.SessionID]
	if s == nil {
		return
	}
	switch m.Method {
	case "Runtime.executionContextsCleared", "Runtime.executionContextDestroyed":
		s.eventUnique = ""
	case "Runtime.executionContextCreated":
		t, nt := g.targets[s.target], g.navTargets[s.target]
		if !g.recoverySignalCandidate(t, nt) || s.eventLoader != nt.loaderID {
			return
		}
		if unique, ok := recoveryWitness(m, t, nt); ok {
			s.eventUnique = unique
		}
	}
}

func (g *guard) recoveryEventLocked(sid, method string) bool {
	return g.lockedContentEventsLocked(sid) && !g.confirmedRecoveryEventLocked(sid, method)
}

func (g *guard) confirmedRecoveryEventLocked(sid, method string) bool {
	switch method {
	case "Runtime.executionContextCreated", "DOM.documentUpdated", "CSS.styleSheetAdded", "Log.entryAdded", "Audits.issueAdded":
	default:
		return false
	}
	s := g.sessions[sid]
	if s == nil || g.gone[sid] || g.sessionRefusedLocked(sid) {
		return false
	}
	t, nt := g.targets[s.target], g.navTargets[s.target]
	if !g.recoverySignalCandidate(t, nt) || nt.confirm == nil || nt.confirm != t.eventConfirm || nt.confirm.done || nt.confirm.targetHint || g.errorPageSessionLocked(sid) {
		return false
	}
	d := t.eventStamp
	return d.target == nt && d.loader == nt.loaderID && d.navGen == nt.navGen && d.url == nt.documentURL && t.url == d.url && s.eventLoader == d.loader && nt.defaultLoader == d.loader && nt.defaultUnique != "" && s.eventUnique == nt.defaultUnique && nt.defaultOrigin == nt.securityOrigin && g.ordinaryOwnOrigin(nt.defaultOrigin) && g.verifiedOwnOrdinaryLocked(t)
}

func (g *guard) recoverySignalCandidate(t *target, nt *navTarget) bool {
	if t == nil || t.typ != "page" || t.gone || t.protected || t.executingProtected || t.contextMark != nil {
		return false
	}
	if nt == nil || nt.failed || !nt.done || nt.documentsOnly || nt.window.traversal || !nt.historyLocked || !nt.blockConfirmed || !nt.blockedSealed || nt.blockedHistoryURL == "" || nt.errorURL != "" || nt.confirm != nil && nt.confirm.done && nt.confirm.failed {
		return false
	}
	return (t.url == nt.documentURL || t.url == nt.blockedHistoryURL) && t.ordinaryDocument.committed(nt) && !g.framesProtectedLocked(t.id) && !g.frameUnderProtectedLocked(t.id)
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
	unique, ok := recoveryWitness(m, t, nt)
	if !ok {
		return
	}
	g.retainRecoverySignalLocked(s, t, m.Method, unique, data)
}

func recoveryWitness(m *message, t *target, nt *navTarget) (string, bool) {
	switch m.Method {
	case "DOM.documentUpdated":
		p, ok := decodeObject(m.Params)
		return "", ok && len(p) == 0
	case "Runtime.executionContextCreated":
		var p struct{ Context execContext }
		if json.Unmarshal(m.Params, &p) != nil {
			return "", false
		}
		return p.Context.UniqueID, defaultContextOf(p.Context, t) && p.Context.UniqueID != "" && p.Context.Origin == nt.securityOrigin
	case "CSS.styleSheetAdded":
		var p struct{ Header coverageSheetHeader }
		return "", json.Unmarshal(m.Params, &p) == nil && p.Header.FrameID == t.id && p.Header.SourceURL != nil && (*p.Header.SourceURL == nt.documentURL || p.Header.needsOwner())
	case "Log.entryAdded":
		var p struct {
			Entry struct{ URL, WorkerID, NetworkRequestID string }
		}
		return "", json.Unmarshal(m.Params, &p) == nil && p.Entry.URL == nt.documentURL && p.Entry.WorkerID == "" && p.Entry.NetworkRequestID == ""
	case "Audits.issueAdded":
		var p struct {
			Issue struct {
				Code    string
				Details struct {
					ContentSecurityPolicyIssueDetails struct {
						SourceCodeLocation struct{ URL string }
						FrameAncestor      struct{ FrameID string }
					}
				}
			}
		}
		if json.Unmarshal(m.Params, &p) != nil {
			return "", false
		}
		d := p.Issue.Details.ContentSecurityPolicyIssueDetails
		return "", p.Issue.Code == "ContentSecurityPolicyIssue" && d.SourceCodeLocation.URL == nt.documentURL && d.FrameAncestor.FrameID == t.id
	}
	return "", false
}

func (g *guard) retainRecoverySignalLocked(s *session, t *target, method, unique string, data []byte) *recoverySignal {
	if len(g.recoverySignals) >= maxHeldAnswers {
		return nil
	}
	var r *link.Reservation
	if g.tryReserveBytes != nil {
		r = g.tryReserveBytes(cap(data))
		if r == nil {
			return nil
		}
	}
	h := &recoverySignal{session: s, target: t, stamp: t.ordinaryDocument, revision: t.documentRevision, method: method, unique: unique, data: data, reservation: r}
	if method == "CSS.styleSheetAdded" {
		h.sheetOwner = frameOwner(t.console.frames[t.id])
	}
	if method == "Log.entryAdded" || method == "CSS.styleSheetAdded" {
		h.consoleRoot = t.console.frames[t.id]
		h.childRevision = t.console.childRevision
	}
	g.recoverySignals = append(g.recoverySignals, h)
	h.timer = time.AfterFunc(holdTimeout(), func() { g.expireRecoverySignal(h) })
	return h
}

func (g *guard) expireRecoverySignal(h *recoverySignal) {
	g.deliveryMu.Lock()
	defer g.deliveryMu.Unlock()
	g.mu.Lock()
	defer g.mu.Unlock()
	if i := slices.Index(g.recoverySignals, h); i >= 0 {
		h.timer.Stop()
		g.recoverySignals = slices.Delete(g.recoverySignals, i, i+1)
		h.reservation.Release()
	}
}

func (h *recoverySignal) sameDocument(nt *navTarget) bool {
	if h.method == "CSS.styleSheetAdded" && (h.sheetOwner.frame == nil || h.sheetOwner != frameOwner(h.target.console.frames[h.target.id])) {
		return false
	}
	if h.consoleRoot != nil && nt != nil {
		d := h.stamp
		d.commits = nt.commits
		return h.childRevision == h.target.console.childRevision && h.consoleRoot == h.target.console.frames[h.target.id] && d.committed(nt)
	}
	return h.target.documentRevision == h.revision && h.stamp.committed(nt)
}

func (g *guard) validRecoverySignalLocked(h *recoverySignal, m *message) bool {
	s, t := h.session, h.target
	nt := g.navTargets[t.id]
	if g.lost || g.gone[s.id] || g.sessions[s.id] != s || g.targets[t.id] != t || !h.sameDocument(nt) || s.eventLoader != h.stamp.loader || g.sessionRefusedLocked(s.id) || !g.recoverySignalCandidate(t, nt) {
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

func (g *guard) recoveredPayloadLocked(h *recoverySignal, v *browserVerdict) (data []byte, waiting bool) {
	if h.method != "CSS.styleSheetAdded" {
		return h.data, false
	}
	if g.coverageFrameLocked(h.session.id, h.target.id) == nil {
		return nil, true
	}
	var sheet message
	if json.Unmarshal(h.data, &sheet) != nil {
		return nil, false
	}
	projected := g.projectStyleSheetLocked(&sheet, h.data)
	v.send = append(v.send, projected.send...)
	return projected.forward, false
}

func (g *guard) settleRecoverySignalsLocked(m *message, v *browserVerdict) {
	var ready [][]byte
	if len(g.recoverySignals) == 0 {
		return
	}
	g.recoverySignals = slices.DeleteFunc(g.recoverySignals, func(h *recoverySignal) bool {
		if h.opened != nil {
			keep, publish := g.settleOpenedConsoleLocked(h, m)
			if keep {
				return false
			}
			if publish {
				ready = append(ready, h.data)
			}
		} else if g.validRecoverySignalLocked(h, m) {
			nt := h.stamp.target
			if !g.recoveryConsoleReadyLocked(h) || g.recoveryEventLocked(h.session.id, h.method) || (h.unique != "" && (nt.defaultUnique != h.unique || nt.defaultLoader != h.stamp.loader)) {
				return false
			}
			data, waiting := g.recoveredPayloadLocked(h, v)
			if waiting {
				return false
			}
			if data != nil {
				ready = append(ready, data)
			}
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
