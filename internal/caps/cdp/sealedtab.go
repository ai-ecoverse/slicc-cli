package cdp

import (
	"encoding/json"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/link"
)

type sealedTab struct {
	tab, page                                 *target
	nav                                       *navTarget
	revision                                  uint64
	generation                                int
	parent, sid, url, loader, context         string
	attach                                    []byte
	reservation                               *link.Reservation
	timer                                     *time.Timer
	enabled, stopping, stopped, live, waiting bool
	child, public                             string
	requested, invalid                        bool
	replies                                   map[int64]string
	call                                      callKey
}

func (g *guard) sealedTabPageLocked(t *target, tab *target) bool {
	if t == nil || tab == nil || t.gone || tab.gone || t.typ != "page" || tab.typ != "tab" || !tab.protected || t.protected || t.ctx == "" || tab.ctx != t.ctx || g.hostTargetLocked(t.id) || g.hostTargetLocked(tab.id) {
		return false
	}
	nt := g.navTargets[t.id]
	return t.sealedURL != "" && t.sealedURL == tab.url && nt != nil && nt.done && !nt.failed && nt.loaderID != "" && nt.navigationURL == "" && !nt.unsure && len(nt.loading) == 0 && (nt.confirm == nil || !nt.confirm.done || !nt.confirm.failed) && g.hasSealedFrameLocked(t.id)
}

func (g *guard) trySealedTabLocked(m *message, sid string, info targetInfo, waiting bool) ([]byte, bool) {
	if info.Type != "tab" || !g.browserRootSessionLocked(m.SessionID) || g.lost || g.explicit[info.TargetID] != 0 || len(g.sealedTabs) >= maxHeldAnswers || g.sessionRefusedLocked(sid) || g.gone[sid] || g.sessionRefusedLocked(m.SessionID) {
		return nil, false
	}
	tab := g.targets[info.TargetID]
	if tab == nil || !tab.protected {
		return nil, false
	}
	var candidate *target
	for _, t := range g.targets {
		if g.sealedTabPageLocked(t, tab) {
			if candidate != nil {
				return nil, false
			}
			candidate = t
		}
	}
	if candidate == nil {
		return nil, false
	}
	p := decodeParams(m.Params)
	obj, _ := p["targetInfo"].(map[string]any)
	if obj == nil {
		return nil, false
	}
	safe := redactURL(tab.url)
	obj["url"], obj["title"] = safe, safe
	event := *m
	event.Params = encode(p)
	data := encode(event)
	var res *link.Reservation
	if g.tryReserveBytes != nil {
		res = g.tryReserveBytes(cap(data))
		if res == nil {
			return nil, false
		}
	}
	nt := g.navTargets[candidate.id]
	r := &sealedTab{tab: tab, page: candidate, nav: nt, revision: candidate.documentRevision, generation: nt.navGen, context: tab.ctx, url: tab.url, loader: nt.loaderID, sid: sid, parent: m.SessionID, waiting: waiting, attach: data, reservation: res, replies: map[int64]string{}}
	if g.sealedTabs == nil {
		g.sealedTabs = map[string]*sealedTab{}
	}
	g.sealedTabs[sid] = r
	g.addRefusedLocked(sid)
	g.noteAttachCutLocked(sid)
	r.timer = time.AfterFunc(holdTimeout(), func() { g.expireSealedTab(r) })
	params := map[string]any{"autoAttach": true, "flatten": true, "waitForDebuggerOnStart": false, "filter": []any{map[string]any{"type": "page"}, map[string]any{"exclude": true}}}
	msg := g.callbackLocked(sid, "Target.setAutoAttach", params, func(a message) [][]byte {
		if !g.validSealedTabLocked(r) || !safeSetupReply(kindPlain, &a) {
			return g.cutSealedTabLocked(r)
		}
		r.enabled = true
		return g.finishTabProbeLocked(r)
	})
	r.call = callKey{sid, g.nextID}
	return msg, true
}

func (g *guard) invalidateSealedTabLocked(t *target, info targetInfo) {
	if len(g.sealedTabs) == 0 || t.url == info.URL && t.typ == info.Type && t.ctx == info.BrowserContextID {
		return
	}
	for _, r := range g.sealedTabs {
		if r.tab == t || r.page == t {
			r.invalid = true
		}
	}
}

func (g *guard) validSealedTabLocked(r *sealedTab) bool {
	return !r.invalid && !g.lost && g.sealedTabs[r.sid] == r && g.targets[r.tab.id] == r.tab && g.targets[r.page.id] == r.page && g.navTargets[r.page.id] == r.nav && r.loader != "" && r.nav.loaderID == r.loader && r.page.documentRevision == r.revision && r.nav.navGen == r.generation && r.tab.url == r.url && r.tab.ctx == r.context && !g.gone[r.sid] && g.sealedTabPageLocked(r.page, r.tab)
}

func (g *guard) failTabRepliesLocked(r *sealedTab) {
	if r == nil {
		return
	}
	for id := range r.replies {
		g.pendingPage = append(g.pendingPage, refusal(id, r.sid, refusedTarget))
	}
	clear(r.replies)
}

func (g *guard) readySealedTabLocked(r *sealedTab) bool {
	return g.validSealedTabLocked(r) && !g.targetUnconfirmedLocked(r.page.id) && g.sealedLocked(r.page.id)
}

func (g *guard) forgetSealedTabLocked(r *sealedTab) {
	if r == nil {
		return
	}
	delete(g.sealedTabs, r.sid)
	if g.hidden[r.child] {
		delete(g.hidden, r.child)
		delete(g.hiddenOwner, r.child)
		g.goneLocked(r.child)
	}
	delete(g.relayCalls, r.call)
	r.timer.Stop()
	r.reservation.Release()
	r.reservation = nil
	r.attach = nil
}

func (g *guard) cutSealedTabLocked(r *sealedTab) [][]byte {
	if r == nil || g.sealedTabs[r.sid] != r {
		return nil
	}
	g.failTabRepliesLocked(r)
	g.forgetSealedTabLocked(r)
	if r.live {
		msg, _ := g.newCallLocked(r.parent, "Target.detachFromTarget", map[string]any{"sessionId": r.sid}, false)
		return [][]byte{msg}
	}
	return g.hideLocked(&heldSession{id: r.sid, target: r.tab.id, parent: r.parent, waiting: r.waiting})
}

func (g *guard) expireSealedTab(r *sealedTab) {
	g.deliveryMu.Lock()
	defer g.deliveryMu.Unlock()
	g.mu.Lock()
	var send [][]byte
	if !r.live {
		send = g.cutSealedTabLocked(r)
	}
	flush := g.flushAsync
	g.mu.Unlock()
	if len(send) != 0 && flush != nil {
		flush(send, nil)
	}
}

func (g *guard) finishTabProbeLocked(r *sealedTab) [][]byte {
	if !r.enabled || r.child == "" || r.stopping {
		return nil
	}
	r.stopping = true
	msg := g.callbackLocked(r.sid, "Target.setAutoAttach", map[string]any{"autoAttach": false, "flatten": true, "waitForDebuggerOnStart": false}, func(a message) [][]byte {
		if !g.validSealedTabLocked(r) || !safeSetupReply(kindPlain, &a) {
			return g.cutSealedTabLocked(r)
		}
		r.stopped = true
		return nil
	})
	r.call = callKey{r.sid, g.nextID}
	return [][]byte{msg}
}

func (g *guard) settleSealedTabsLocked(v *browserVerdict) {
	for _, r := range g.sealedTabs {
		if r.live || !r.stopped {
			continue
		}
		if !g.validSealedTabLocked(r) {
			v.send = append(v.send, g.cutSealedTabLocked(r)...)
			continue
		}
		if !g.readySealedTabLocked(r) {
			continue
		}
		r.live = true
		r.timer.Stop()
		g.sessions[r.sid] = &session{id: r.sid, target: r.tab.id, parent: r.parent, typ: "tab", refused: true, at: time.Now()}
		v.page = append(v.page, r.attach)
		r.attach = nil
		g.pendingRelease = append(g.pendingRelease, r.reservation)
		r.reservation = nil
	}
}

func (g *guard) sealedTabEdgeLocked(r *sealedTab, info targetInfo) bool {
	return g.validSealedTabLocked(r) && info.TargetID == r.page.id && info.Type == "page" && info.ParentFrameID == "" && (info.ParentID == "" || info.ParentID == r.tab.id) && info.BrowserContextID == r.context && (info.URL == r.url || chromeErrorDocument(info.URL))
}

func (g *guard) sealedTabEventLocked(m *message, data []byte) (browserVerdict, bool) {
	r := g.sealedTabs[m.SessionID]
	if r == nil {
		return browserVerdict{}, false
	}
	if m.Method == "Target.detachedFromTarget" {
		var p struct{ SessionID string }
		_ = json.Unmarshal(m.Params, &p)
		if s := g.sessions[p.SessionID]; g.hidden[p.SessionID] || r.live && s != nil && s.parent == r.sid {
			return g.detachedEvent(m, data), true
		}
	}
	if m.Method != "Target.attachedToTarget" {
		return browserVerdict{}, true
	}
	var p struct {
		SessionID  string
		TargetInfo struct {
			targetInfo
			Subtype string
		}
		WaitingForDebugger bool
	}
	if json.Unmarshal(m.Params, &p) != nil || p.SessionID == "" {
		return browserVerdict{}, true
	}
	info := p.TargetInfo.targetInfo
	proven := p.TargetInfo.Subtype == "" && g.sealedTabEdgeLocked(r, info)
	if r.live && r.requested && proven && g.readySealedTabLocked(r) && r.public == "" && p.SessionID != r.child && !g.sessionRefusedLocked(p.SessionID) {
		r.public = p.SessionID
		return g.attachedEvent(m, data), true
	}
	if !r.live && proven && !p.WaitingForDebugger && r.child == "" {
		r.child = p.SessionID
		g.noteHiddenLocked(r.child, r.page.id)
		g.noteAttachCutLocked(r.child)
		g.addRefusedLocked(r.child)
		return browserVerdict{send: g.finishTabProbeLocked(r)}, true
	}
	h := &heldSession{id: p.SessionID, target: info.TargetID, parent: r.sid, waiting: p.WaitingForDebugger}
	send := g.hideLocked(h)
	if !r.live || !g.validSealedTabLocked(r) {
		send = append(send, g.cutSealedTabLocked(r)...)
	}
	return browserVerdict{send: send}, true
}

func (g *guard) sealedTabCommandLocked(c *command, r *sealedTab) pageVerdict {
	allowed := c.method == "Target.setAutoAttach" && stockHistorySubscription(c) || c.method == "Runtime.runIfWaitingForDebugger" && len(c.params) == 0
	if !r.live || !allowed || !g.readySealedTabLocked(r) || c.id >= relayIDBase || len(r.replies) >= maxHeldAnswers || r.replies[c.id] != "" {
		return pageVerdict{reply: refusal(c.id, c.session, refusedTarget)}
	}
	r.replies[c.id] = c.method
	if c.method == "Target.setAutoAttach" {
		r.requested = true
	}
	return pageVerdict{forward: c.bytes(), cmd: c}
}

func (g *guard) sealedTabReplyLocked(r *sealedTab, m *message) browserVerdict {
	method := r.replies[*m.ID]
	if method == "" {
		return browserVerdict{}
	}
	delete(r.replies, *m.ID)
	if !g.readySealedTabLocked(r) || !safeSetupReply(kindPlain, m) {
		if method == "Target.setAutoAttach" {
			r.requested = false
		}
		return browserVerdict{forward: refusal(*m.ID, m.SessionID, refusedTarget)}
	}
	return browserVerdict{forward: encode(message{ID: m.ID, SessionID: m.SessionID, Result: m.Result})}
}
