package cdp

import (
	"encoding/json"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/link"
)

const (
	ExtraHold        = 2 * time.Second
	maxHeldExtras    = 4096
	maxSettled       = 16384
	requestExtraInfo = "Network.requestWillBeSentExtraInfo"
)

type urlEvidence uint8

const (
	observedURL urlEvidence = iota + 1
	observedWebSocket
)

type reqLevel uint8

const (
	levelKnown reqLevel = iota + 1
	levelSettled
)

type requestKey struct {
	session string
	request string
}

type heldExtra struct {
	reservation *link.Reservation
	m           message
	data        []byte
}

func requestIDOf(m *message) string {
	var p struct {
		RequestID string `json:"requestId"`
	}
	_ = json.Unmarshal(m.Params, &p)
	return p.RequestID
}

func pausedIDOf(m *message) string {
	var p struct {
		RequestID      string `json:"requestId"`
		InterceptionID string `json:"interceptionId"`
	}
	_ = json.Unmarshal(m.Params, &p)
	if m.Method == "Network.requestIntercepted" {
		return p.InterceptionID
	}
	return p.RequestID
}

func (g *guard) extraReadyLocked(k requestKey) bool {
	return g.seen[k] >= levelSettled || g.requestMarkedLocked(k.session, k.request)
}

func (g *guard) noteURLLocked(k requestKey) {
	if k.request == "" || g.urlSeen[k] != 0 {
		return
	}
	if g.urlSeen == nil {
		g.urlSeen = map[requestKey]urlEvidence{}
	}
	g.urlSeen[k] = observedURL
	g.urlSeenOrder = append(g.urlSeenOrder, k)
	for len(g.urlSeenOrder) > maxSettled {
		delete(g.urlSeen, g.urlSeenOrder[0])
		g.urlSeenOrder = g.urlSeenOrder[1:]
	}
}

func blindExtra(m *message, p map[string]any) bool {
	lists := []string{"blockedCookies", "exemptedCookies"}
	var changed bool
	if m.Method == requestExtraInfo {
		lists = []string{"associatedCookies"}
		changed = stripHeaders(p, "headers", requestCredentials...)
	} else {
		changed = stripHeaders(p, "headers", responseCookies...)
		changed = stripHeaderLines(p, "headersText", responseCookies...) || changed
	}
	for _, k := range lists {
		if _, ok := p[k]; ok {
			p[k] = []any{}
			changed = true
		}
	}
	return changed
}

func (g *guard) filterExtraLocked(m *message, data []byte, marked bool) browserVerdict {
	return g.withParams(m, data, func(p map[string]any) (bool, bool, [][]byte) {
		k := requestKey{m.SessionID, requestIDOf(m)}
		if g.urlSeen[k] == 0 || marked && !g.requestMarkedLocked(k.session, k.request) {
			return true, blindExtra(m, p), nil
		}
		if m.Method == requestExtraInfo {
			return true, g.requestExtra(p, marked), nil
		}
		return true, g.responseExtra(p, marked), nil
	})
}

func (g *guard) extraEvent(m *message, data []byte) browserVerdict {
	k := requestKey{m.SessionID, requestIDOf(m)}
	if k.request == "" {
		return g.filterExtraLocked(m, data, true)
	}
	if g.extraReadyLocked(k) {
		return g.filterExtraLocked(m, data, g.requestMarkedLocked(k.session, k.request))
	}
	if g.heldExtraCount >= maxHeldExtras {
		g.logf("cdp: too many network extra-info events wait for their request; stripping one")
		return g.filterExtraLocked(m, data, true)
	}
	reservation, ok := g.holdReservation(data)
	if !ok {
		return browserVerdict{}
	}
	first := len(g.heldExtras[k]) == 0
	g.heldExtras[k] = append(g.heldExtras[k], heldExtra{m: *m, data: data, reservation: reservation})
	g.heldExtraCount++
	if !first {
		return browserVerdict{}
	}
	return browserVerdict{extra: []requestKey{k}}
}

func (g *guard) releaseExtrasLocked(k requestKey, expired bool) [][]byte {
	list := g.heldExtras[k]
	if len(list) == 0 {
		return nil
	}
	for _, h := range list {
		g.pendingRelease = append(g.pendingRelease, h.reservation)
	}
	delete(g.heldExtras, k)
	g.heldExtraCount -= len(list)
	if g.sessionRefusedLocked(k.session) {
		return nil
	}
	if expired {
		g.logf("cdp: a network extra-info event never met its request; stripped it")
	}
	marked := expired || g.requestMarkedLocked(k.session, k.request)
	var out [][]byte
	for i := range list {
		if v := g.filterExtraLocked(&list[i].m, list[i].data, marked); v.forward != nil {
			out = append(out, v.forward)
		}
	}
	return out
}

func (g *guard) expireExtras(k requestKey) ([][]byte, []*link.Reservation) {
	g.mu.Lock()
	defer g.mu.Unlock()
	page := g.releaseExtrasLocked(k, true)
	return page, g.takeReleasesLocked()
}

func (g *guard) settleLocked(k requestKey, level reqLevel) {
	was, ok := g.seen[k]
	if was >= level {
		return
	}
	g.seen[k] = level
	if ok {
		return
	}
	g.seenOrder = append(g.seenOrder, k)
	for len(g.seenOrder) > maxSettled {
		delete(g.seen, g.seenOrder[0])
		g.seenOrder = g.seenOrder[1:]
	}
}

func (g *guard) forgetExtrasLocked(session string) {
	for k, list := range g.heldExtras {
		if k.session == session {
			g.heldExtraCount -= len(list)
			for _, h := range list {
				h.reservation.Release()
			}
			delete(g.heldExtras, k)
		}
	}
	for k := range g.handed {
		if k.session == session {
			g.dropHandedLocked(k)
		}
	}
	for k := range g.continues {
		if k.session == session {
			delete(g.continues, k)
		}
	}
	for k := range g.seen {
		if k.session == session {
			delete(g.seen, k)
		}
	}
	for k := range g.urlSeen {
		if k.session == session {
			delete(g.urlSeen, k)
		}
	}
	g.forgetAnswersLocked(session)
}

func afterRequest(h eventHandler, level reqLevel) eventHandler {
	return afterRequestBy(h, level, requestIDOf)
}

func afterRequestBy(h eventHandler, level reqLevel, idOf func(m *message) string) eventHandler {
	return func(g *guard, m *message, data []byte) browserVerdict {
		v := h(g, m, data)
		k := requestKey{m.SessionID, idOf(m)}
		if k.request == "" {
			return v
		}
		g.settleLocked(k, level)
		if g.extraReadyLocked(k) {
			v.page = append(v.page, g.releaseExtrasLocked(k, false)...)
		}
		page, send := g.releaseAnswersLocked(k)
		v.page = append(v.page, page...)
		v.send = append(v.send, send...)
		return v
	}
}

func forwardEvent(_ *guard, _ *message, data []byte) browserVerdict {
	return browserVerdict{forward: data}
}
