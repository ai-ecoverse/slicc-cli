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
}

func (g *guard) probingFrameOriginLocked(id string) bool {
	t := g.targets[id]
	return t != nil && t.originProbe != nil
}

func (g *guard) finishIframeOriginLocked(t *target, checked bool) {
	t.originChecked = checked
	p := t.originProbe
	if p == nil {
		return
	}
	t.originProbe = nil
	p.timer.Stop()
	close(p.ready)
	if checked && !t.gone && !t.protected && len(p.event) != 0 && !g.gone[p.eventSession] && !g.sessionRefusedLocked(p.eventSession) {
		g.pendingPage = append(g.pendingPage, p.event)
		t.shown = true
	}
	p.event = nil
	if p.reservation != nil {
		g.pendingRelease = append(g.pendingRelease, p.reservation)
		p.reservation = nil
	}
	if p.session != "" {
		delete(g.relayCalls, p.read)
		g.contextSettleSend = append(g.contextSettleSend, g.closeIframeProbeLocked(p.session))
		g.originProbeCount--
	}
}

func (g *guard) closeIframeProbeLocked(sid string) []byte {
	msg, _ := g.newCallLocked(g.relaySession, "Target.detachFromTarget", map[string]any{"sessionId": sid}, false)
	return msg
}

func (g *guard) inheritedOriginNeededLocked(t *target) bool {
	if g.relaySession == "" || t == nil || t.gone || t.typ != "iframe" || t.protected || t.originChecked || t.url == "" || !protect.Inheriting(t.url) {
		return false
	}
	parent := g.frameParentOfLocked(t.id)
	return g.targetProtectedLocked(parent) || g.stickyFrameLocked(parent) || g.creatorProtectedLocked(parent)
}

func (g *guard) probeInheritedFrameLocked(t *target) [][]byte {
	if !g.inheritedOriginNeededLocked(t) || t.originProbe != nil || g.originProbeCount >= maxHeldAnswers {
		return nil
	}
	p := &iframeOriginProbe{ready: make(chan struct{})}
	t.originProbe = p
	g.originProbeCount++
	p.timer = time.AfterFunc(holdTimeout(), func() { g.expireIframeOrigin(t, p) })
	return [][]byte{g.callbackLocked(g.relaySession, "Target.attachToTarget", map[string]any{"targetId": t.id, "flatten": true}, func(m message) [][]byte {
		var r struct {
			SessionID string `json:"sessionId"`
		}
		if m.Error != nil || json.Unmarshal(m.Result, &r) != nil || r.SessionID == "" {
			g.originProbeCount--
			if t.originProbe == p {
				g.finishIframeOriginLocked(t, true)
			}
			return nil
		}
		g.addRefusedLocked(r.SessionID)
		if t.originProbe != p {
			g.originProbeCount--
			return [][]byte{g.closeIframeProbeLocked(r.SessionID)}
		}
		p.session = r.SessionID
		rev := t.documentRevision
		msg := g.callbackLocked(p.session, "Page.getFrameTree", nil, func(reply message) [][]byte {
			if t.originProbe != p {
				return nil
			}
			var send [][]byte
			if f, ok := parseInitialFrame(reply); ok && f.id == t.id && f.url == t.url && rev == t.documentRevision {
				send = g.observeOwnFrameLocked(t.id, t.id, f.url, f.origin, f.unreachable)
			}
			g.finishIframeOriginLocked(t, true)
			return send
		})
		p.read = callKey{p.session, g.nextID}
		return [][]byte{msg}
	})}
}

func (g *guard) expireIframeOrigin(t *target, p *iframeOriginProbe) {
	g.mu.Lock()
	if t.originProbe != p {
		g.mu.Unlock()
		return
	}
	g.finishIframeOriginLocked(t, true)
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
