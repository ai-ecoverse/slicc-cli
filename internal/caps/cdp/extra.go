package cdp

import (
	"encoding/json"
	"slices"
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
	observedCookieSocket
)

type requestEvidence struct {
	source   urlEvidence
	sent     uint64
	ahead    int
	overflow bool
	exchange bool
	promised bool
	lost     bool
	done     bool
}

func (e requestEvidence) missing(promised bool) int {
	if promised && e.ahead <= 0 && !e.lost {
		return 1 - e.ahead
	}
	return 0
}

func (e *requestEvidence) noteExtra(withhold bool) {
	if withhold && e.ahead >= 0 {
		if e.ahead < 64 {
			e.sent |= 1 << e.ahead
		} else {
			e.overflow = true
		}
	}
	e.ahead++
}

func (e *requestEvidence) nextHop() {
	e.exchange, e.promised = false, false
	e.sent >>= 1
	e.ahead--
	if e.overflow {
		e.sent |= 1 << 63
		e.overflow = e.ahead > 64
	}
}

func (e requestEvidence) withholdCookie() bool {
	return e.lost || e.sent&1 != 0 || e.source == observedCookieSocket
}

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
	drop        associatedDrop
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
	if k.request != "" {
		e := g.trackEvidenceLocked(k)
		if e.source == 0 {
			e.source = observedURL
		}
	}
}

func (g *guard) trackEvidenceLocked(k requestKey) *requestEvidence {
	if e := g.urlSeen[k]; e != nil {
		return e
	}
	if g.urlSeen == nil {
		g.urlSeen = map[requestKey]*requestEvidence{}
	}
	e := &requestEvidence{lost: g.cookieEvidenceLostLocked(k)}
	g.urlSeen[k] = e
	g.urlSeenOrder = append(g.urlSeenOrder, k)
	for len(g.urlSeenOrder) > maxSettled {
		old := g.urlSeenOrder[0]
		if ev := g.urlSeen[old]; ev.withholdCookie() || ev.sent != 0 || ev.overflow || ev.exchange || !ev.done && (ev.ahead != 0 || ev.promised) {
			g.noteCookieLossLocked(old)
		}
		delete(g.urlSeen, old)
		g.urlSeenOrder = g.urlSeenOrder[1:]
	}
	return e
}

func (g *guard) observedRequestLocked(k requestKey) requestEvidence {
	if e := g.urlSeen[k]; e != nil {
		return *e
	}
	return requestEvidence{lost: g.cookieEvidenceLostLocked(k)}
}

func (g *guard) cookieEvidenceLostLocked(k requestKey) bool {
	if s := g.sessions[k.session]; s != nil {
		return s.cookieLossFull || g.cookieLoss[k]
	}
	return g.cookieLossFull || g.cookieLoss[k]
}

func (g *guard) noteCookieLossLocked(k requestKey) {
	if g.cookieEvidenceLostLocked(k) {
		return
	}
	if len(g.cookieLoss) >= maxSettled {
		if s := g.sessions[k.session]; s != nil {
			s.cookieLossFull = true
		} else {
			g.cookieLossFull = true
		}
		return
	}
	if g.cookieLoss == nil {
		g.cookieLoss = map[requestKey]bool{}
	}
	g.cookieLoss[k] = true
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

func (g *guard) filterExtraLocked(m *message, data []byte, marked bool, d associatedDrop) browserVerdict {
	return g.withParams(m, data, func(p map[string]any) (bool, bool, [][]byte) {
		k := requestKey{m.SessionID, requestIDOf(m)}
		if g.observedRequestLocked(k).source == 0 || marked && !g.requestMarkedLocked(k.session, k.request) {
			return true, blindExtra(m, p), nil
		}
		if m.Method == requestExtraInfo {
			return true, stripRequestExtra(p, marked, d), nil
		}
		return true, g.responseExtra(p, marked), nil
	})
}

func (g *guard) extraEvent(m *message, data []byte) (v browserVerdict) {
	k := requestKey{m.SessionID, requestIDOf(m)}
	var d associatedDrop
	if m.Method == requestExtraInfo && k.request != "" {
		if p, ok := decodeObject(m.Params); ok {
			d = g.dropAssociated(p, "associatedCookies")
			hide := d.sentSeven || d.sentAmbiguous
			e := g.trackEvidenceLocked(k)
			e.noteExtra(hide)
			if g.heldRecorded[k] != nil {
				page := g.decideRecordedLocked(k, hide || e.lost)
				defer func() { v = prependRecorded(g.orderRecordedForwardLocked(v, m), page) }()
			}
			if d.seven || d.ambiguous {
				m.Params = encode(p)
			}
		}
	}
	if k.request == "" {
		return g.filterExtraLocked(m, data, true, d)
	}
	if g.extraReadyLocked(k) {
		return g.filterExtraLocked(m, data, g.requestMarkedLocked(k.session, k.request), d)
	}
	if g.heldExtraCount >= maxHeldExtras {
		g.logf("cdp: too many network extra-info events wait for their request; stripping one")
		return g.filterExtraLocked(m, data, true, d)
	}
	reservation, ok := g.holdReservation(data)
	if !ok {
		return browserVerdict{}
	}
	first := len(g.heldExtras[k]) == 0
	g.heldExtras[k] = append(g.heldExtras[k], heldExtra{m: *m, data: data, reservation: reservation, drop: d})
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
		v := g.filterExtraLocked(&list[i].m, list[i].data, marked, list[i].drop)
		v = g.orderRecordedForwardLocked(v, &list[i].m)
		if v.forward != nil {
			out = append(out, v.forward)
		}
		out = append(out, v.page...)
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
	for k := range g.cookieLoss {
		if k.session == session {
			delete(g.cookieLoss, k)
		}
	}
	g.discardRecordedLocked(session)
	g.urlSeenOrder = slices.DeleteFunc(g.urlSeenOrder, func(k requestKey) bool { return k.session == session })
	g.forgetAnswersLocked(session)
}

func afterRequest(h eventHandler, level reqLevel) eventHandler {
	return afterRequestBy(h, level, requestIDOf)
}

func afterRequestBy(h eventHandler, level reqLevel, idOf func(m *message) string) eventHandler {
	return func(g *guard, m *message, data []byte) browserVerdict {
		v := g.orderRecordedForwardLocked(h(g, m, data), m)
		k := requestKey{m.SessionID, idOf(m)}
		if k.request == "" {
			return v
		}
		if m.Method == "Network.loadingFinished" || m.Method == "Network.loadingFailed" {
			if e := g.urlSeen[k]; e != nil {
				e.done = true
			}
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
