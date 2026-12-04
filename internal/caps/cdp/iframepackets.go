package cdp

import (
	"encoding/json"

	"github.com/ai-ecoverse/slicc-cli/internal/link"
)

const maxIframeWitnesses = maxFrameTreeNodes

type iframeWalk struct {
	event, drop bool
	out         []byte
	st          *childDocStripState
	prior       frameEventState
}

type iframePacket struct {
	data        []byte
	session     *session
	witness     *iframeOriginProbe
	reservation *link.Reservation
	prior       frameEventState
}

func (g *guard) queueIframePacketLocked(t *target, m *message, data []byte, prior frameEventState) [][]byte {
	s := g.sessions[m.SessionID]
	if t == nil || t.originProbe == nil || t.protected || s == nil || s.refused || g.refused[s.id] || g.held[s.id] != nil {
		return nil
	}
	p := t.originProbe
	if (p.loader != "" || p.observing) && len(data) <= 64<<10 && g.iframePacketCount < maxHeldAnswers && g.iframePacketBytes+len(data) <= maxParkedBytes {
		if r, ok := g.holdReservation(data); ok {
			g.iframePacketCount++
			g.iframePacketBytes += len(data)
			p.events = append(p.events, iframePacket{data: append([]byte(nil), data...), reservation: r, session: s, witness: p, prior: prior})
			return nil
		}
	}
	return g.cutClientSessionLocked(s.id, t.id)
}

func (g *guard) releaseIframePacketLocked(e iframePacket) {
	g.iframePacketCount--
	g.iframePacketBytes -= len(e.data)
	if e.reservation != nil {
		g.pendingRelease = append(g.pendingRelease, e.reservation)
	}
}

func (g *guard) finishIframePacketsLocked(t *target, p *iframeOriginProbe) {
	if t.originWitness == p {
		g.iframeReplay = append(g.iframeReplay, p.events...)
	} else {
		for _, e := range p.events {
			if g.sessions[e.session.id] == e.session {
				g.contextSettleSend = append(g.contextSettleSend, g.cutClientSessionLocked(e.session.id, t.id)...)
			}
			g.releaseIframePacketLocked(e)
		}
	}
	p.events = nil
}

func (g *guard) completeIframeDeliveryLocked(m *message, id string, prior frameEventState, v *browserVerdict) {
	g.publishFrameEventLocked(m, id, prior, v)
	events := g.iframeReplay
	g.iframeReplay = nil
	for _, e := range events {
		g.replayIframePacketLocked(e, v)
		g.releaseIframePacketLocked(e)
	}
}

func (g *guard) replayIframePacketLocked(e iframePacket, out *browserVerdict) {
	s := e.session
	if g.sessions[s.id] != s || g.gone[s.id] || g.sessionRefusedLocked(s.id) {
		return
	}
	var m message
	if t := g.targets[s.target]; t == nil || t.originWitness != e.witness || json.Unmarshal(e.data, &m) != nil {
		out.send = append(out.send, g.cutClientSessionLocked(s.id, s.target)...)
		return
	}
	id := g.frameEventSubjectLocked(&m)
	v := g.checkedIframePacketLocked(&m, e.data, e.prior)
	g.publishFrameEventLocked(&m, id, e.prior, &v)
	out.appendIframeVerdict(v)
}

func (g *guard) checkedIframePacketLocked(m *message, data []byte, prior frameEventState) browserVerdict {
	if v, handled := g.subscriptionEventLocked(m, data); handled {
		return v
	}
	walk := iframeWalk{prior: prior}
	if childDocEventWalkMethods[m.Method] && childDocEventsStrip() && (m.Method != "DOM.childNodeInserted" || childDocChildInsertedStrip()) {
		walk.event = true
		walk.out, walk.drop, walk.st = applyChildDocOnSnapshot(data, m.Method, g.snapshotChildDocLocked(m.SessionID), nil)
	}
	return g.clientEventLocked(m, data, walk)
}

func (v *browserVerdict) appendIframeVerdict(p browserVerdict) {
	if p.forward != nil {
		v.page = append(v.page, p.forward)
	}
	v.page = append(v.page, p.page...)
	v.send = append(v.send, p.send...)
	v.extra = append(v.extra, p.extra...)
	v.hold = append(v.hold, p.hold...)
	v.answers = append(v.answers, p.answers...)
	v.pauses = append(v.pauses, p.pauses...)
	v.extensionPaints = append(v.extensionPaints, p.extensionPaints...)
	v.debuggerDeadlines = append(v.debuggerDeadlines, p.debuggerDeadlines...)
	v.debuggerReads = append(v.debuggerReads, p.debuggerReads...)
	v.lost = v.lost || p.lost
}
