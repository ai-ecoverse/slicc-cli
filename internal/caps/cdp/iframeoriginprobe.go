package cdp

import (
	"encoding/json"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/link"
	"github.com/ai-ecoverse/slicc-cli/internal/protect"
)

type iframeOriginProbe struct {
	ready        chan struct{}
	timer        *time.Timer
	event        []byte
	eventSession string
	reservation  *link.Reservation
	session      string
	read         callKey
	revision     uint64
}

func iframeOriginRestricted(t *target) bool {
	return t != nil && !t.gone && t.typ == "iframe" && (t.originProbe != nil || t.originUnreadable)
}

func (g *guard) sealIframeOriginLocked(t *target) {
	t.originUnreadable = true
	g.contextSettleSend = append(g.contextSettleSend, g.detachTargetSessionsLocked(t, "sealed-child")...)
	g.finishIframeOriginLocked(t, true)
}

func (g *guard) probingFrameOriginLocked(id string) bool {
	t := g.targets[id]
	return t != nil && t.originProbe != nil
}

func (g *guard) finishIframeOriginLocked(t *target, checked bool) {
	t.originChecked = checked
	if !checked {
		t.originUnreadable = false
	}
	p := t.originProbe
	if p == nil {
		return
	}
	t.originProbe = nil
	p.timer.Stop()
	close(p.ready)
	if checked && !t.gone && !t.protected && !t.originUnreadable && len(p.event) != 0 && !g.gone[p.eventSession] && !g.sessionRefusedLocked(p.eventSession) {
		g.pendingPage = append(g.pendingPage, p.event)
		t.shown = true
	}
	p.event = nil
	if p.reservation != nil {
		g.pendingRelease = append(g.pendingRelease, p.reservation)
		p.reservation = nil
	}
	if p.session != "" {
		delete(g.iframeReaders, p.session)
		delete(g.relayCalls, p.read)
		g.contextSettleSend = append(g.contextSettleSend, g.closeIframeProbeLocked(p.session))
		g.originProbeCount--
	}
}

func (g *guard) closeIframeProbeLocked(sid string) []byte {
	msg, _ := g.newCallLocked(g.relaySession, "Target.detachFromTarget", map[string]any{"sessionId": sid}, false)
	return msg
}

func (g *guard) invalidateIframeInfoLocked(t *target, info targetInfo, parent string) {
	if t.url != info.URL || t.parentFrame != parent || t.ctx != info.BrowserContextID || t.opener != info.OpenerID || t.openerFrame != info.OpenerFrameID {
		unreadable := iframeOriginRestricted(t)
		g.finishIframeOriginLocked(t, false)
		t.originUnreadable = unreadable && protect.Inheriting(info.URL)
	}
}

func (g *guard) inheritedOriginNeededLocked(t *target) bool {
	return t != nil && !t.originChecked && g.sensitiveInheritedIframeLocked(t)
}

func readsOwnOrigin(url string) bool {
	return url != "" && docConfirmURLClass(url) == "blank"
}

func (g *guard) sensitiveInheritedIframeLocked(t *target) bool {
	if t == nil || t.gone || t.typ != "iframe" || t.protected || !protect.Inheriting(t.url) {
		return false
	}
	if readsOwnOrigin(t.url) {
		return true
	}
	for _, id := range []string{t.openerFrame, t.opener, g.frameParentOfLocked(t.id)} {
		if g.targetProtectedLocked(id) || g.stickyFrameLocked(id) || g.creatorProtectedLocked(id) || iframeOriginRestricted(g.targets[id]) {
			return true
		}
	}
	return false
}

func (g *guard) blankWatchedLocked(t *target) bool {
	nt := g.navTargets[t.id]
	return nt != nil && nt.session != "" && !nt.failed && !g.gone[nt.session]
}

func (g *guard) staleBlankReadLocked(t *target) bool {
	return t != nil && !t.gone && t.typ == "iframe" && !t.protected && t.originProbe == nil && t.originChecked && readsOwnOrigin(t.url) && !g.blankWatchedLocked(t)
}

func (g *guard) rereadBlankLocked(t *target) [][]byte {
	if !g.staleBlankReadLocked(t) {
		return nil
	}
	t.originChecked = false
	return g.probeInheritedFrameLocked(t)
}

func (g *guard) blankAttachReadLocked(c *command) (pageVerdict, bool) {
	t := g.targets[c.str("targetId")]
	k := callKey{c.session, c.id}
	if g.blankAttachReads[k] {
		delete(g.blankAttachReads, k)
		return pageVerdict{}, false
	}
	if t == nil || t.originProbe == nil && !g.staleBlankReadLocked(t) {
		return pageVerdict{}, false
	}
	if len(g.blankAttachReads) >= maxHeldAnswers {
		return pageVerdict{reply: refusal(c.id, c.session, refusedSealed)}, true
	}
	send := g.rereadBlankLocked(t)
	if t.originProbe == nil {
		return pageVerdict{send: send}, false
	}
	if g.blankAttachReads == nil {
		g.blankAttachReads = map[callKey]bool{}
	}
	g.blankAttachReads[k] = true
	return pageVerdict{wait: t.originProbe.ready, send: send}, true
}

func (g *guard) probeInheritedFrameLocked(t *target) [][]byte {
	if !g.inheritedOriginNeededLocked(t) || t.originProbe != nil {
		return nil
	}
	if g.relaySession == "" || g.originProbeCount >= maxHeldAnswers {
		g.sealIframeOriginLocked(t)
		return nil
	}
	p := &iframeOriginProbe{ready: make(chan struct{}), revision: t.documentRevision}
	t.originProbe = p
	g.queueContextSettleLocked()
	g.originProbeCount++
	p.timer = time.AfterFunc(min(holdTimeout(), time.Second), func() { g.expireIframeOrigin(t, p) })
	return [][]byte{g.callbackLocked(g.relaySession, "Target.attachToTarget", map[string]any{"targetId": t.id, "flatten": true}, func(m message) [][]byte {
		var r struct {
			SessionID string `json:"sessionId"`
		}
		if m.Error != nil || json.Unmarshal(m.Result, &r) != nil || r.SessionID == "" {
			g.originProbeCount--
			if t.originProbe == p {
				g.sealIframeOriginLocked(t)
			}
			return nil
		}
		g.addRefusedLocked(r.SessionID)
		if t.originProbe != p {
			g.originProbeCount--
			return [][]byte{g.closeIframeProbeLocked(r.SessionID)}
		}
		p.session = r.SessionID
		msg := g.callbackLocked(p.session, "Page.getFrameTree", nil, func(reply message) [][]byte {
			if t.originProbe != p {
				return nil
			}
			var send [][]byte
			if f, ok := parseInitialFrame(reply); ok && f.id == t.id && f.hasURL && f.url == t.url && f.hasOrigin && p.revision == t.documentRevision {
				if !g.ownFrameOriginProtected(f.origin) {
					return g.readIframeContextLocked(t, p)
				}
				t.originUnreadable = false
				send = g.observeOwnFrameLocked(t.id, t.id, f.url, f.origin, f.unreachable)
				g.finishIframeOriginLocked(t, true)
			} else {
				g.sealIframeOriginLocked(t)
			}
			return send
		})
		p.read = callKey{p.session, g.nextID}
		return [][]byte{msg}
	})}
}

func (g *guard) readIframeContextLocked(t *target, p *iframeOriginProbe) [][]byte {
	if g.iframeReaders == nil {
		g.iframeReaders = map[string]*target{}
	}
	g.iframeReaders[p.session] = t
	msg := g.callbackLocked(p.session, "Runtime.enable", nil, func(reply message) [][]byte {
		if t.originProbe == p && reply.Error != nil {
			g.sealIframeOriginLocked(t)
		}
		return nil
	})
	p.read = callKey{p.session, g.nextID}
	return [][]byte{msg}
}

func (g *guard) iframeReaderEventLocked(t *target, m *message) browserVerdict {
	p := t.originProbe
	if p == nil || p.session != m.SessionID || m.Method != "Runtime.executionContextCreated" {
		return browserVerdict{}
	}
	var v struct {
		Context struct {
			Origin *string
			Aux    struct {
				FrameID   string
				IsDefault bool
			} `json:"auxData"`
		}
	}
	if json.Unmarshal(m.Params, &v) != nil || !v.Context.Aux.IsDefault || v.Context.Aux.FrameID != t.id {
		return browserVerdict{}
	}
	if p.revision != t.documentRevision || v.Context.Origin == nil {
		g.sealIframeOriginLocked(t)
		return browserVerdict{page: g.takePendingPageLocked()}
	}
	origin := *v.Context.Origin
	if origin == "" {
		origin = "null"
	}
	send := g.observeOwnFrameLocked(t.id, t.id, t.url, origin, "")
	t.originUnreadable = false
	g.finishIframeOriginLocked(t, true)
	return browserVerdict{send: send, page: g.takePendingPageLocked()}
}

func (g *guard) restrictedIframeEventLocked(m *message) (browserVerdict, bool) {
	t := g.sessionTargetLocked(m.SessionID)
	if !iframeOriginRestricted(t) {
		return browserVerdict{}, false
	}
	switch m.Method {
	case "Target.detachedFromTarget", "Inspector.detached":
		return browserVerdict{}, false
	case "Runtime.executionContextCreated":
		return g.sealedIframeContextLocked(t, m), true
	case "Target.attachedToTarget":
		return g.hideSealedChildAttachLocked(m), true
	}
	return browserVerdict{}, true
}

func (g *guard) hideSealedChildAttachLocked(m *message) browserVerdict {
	var p struct {
		SessionID          string
		TargetInfo         targetInfo
		WaitingForDebugger bool
	}
	if json.Unmarshal(m.Params, &p) != nil || p.SessionID == "" {
		return browserVerdict{}
	}
	h := &heldSession{id: p.SessionID, parent: m.SessionID, target: p.TargetInfo.TargetID, typ: p.TargetInfo.Type, waiting: p.WaitingForDebugger}
	return browserVerdict{send: g.detachHeldSessionLocked(h)}
}

func (g *guard) sealedIframeContextLocked(t *target, m *message) browserVerdict {
	var p struct{ Context execContext }
	if json.Unmarshal(m.Params, &p) != nil || !defaultContextOf(p.Context, t) {
		return browserVerdict{}
	}
	return browserVerdict{send: g.observeFrameDefaultLocked(t.id, p.Context)}
}

func (g *guard) expireIframeOrigin(t *target, p *iframeOriginProbe) {
	g.mu.Lock()
	if t.originProbe != p {
		g.mu.Unlock()
		return
	}
	g.sealIframeOriginLocked(t)
	v := g.settleHeldWorkersLocked()
	g.resolveUnknownLocked()
	send := append(v.send, g.takeContextSettleSendLocked()...)
	page := append(g.takePendingPageLocked(), v.page...)
	flush := g.flushAsync
	releases := g.takeReleasesLocked()
	g.mu.Unlock()
	defer releaseReservations(releases)
	if flush != nil {
		flush(send, page)
	}
}
