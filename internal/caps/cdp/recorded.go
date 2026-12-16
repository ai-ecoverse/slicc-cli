package cdp

import (
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/link"
)

type recordedQueue struct {
	events []*heldRecorded
	timer  *time.Timer
}

type heldRecorded struct {
	full, clean []byte
	remaining   int
	method      string
	marked      bool
	reservation *link.Reservation
}

func (g *guard) withRecordedParams(m *message, data []byte, fn func(map[string]any, *int) (bool, bool, [][]byte)) browserVerdict {
	var wait int
	var k requestKey
	v := g.withParams(m, data, func(p map[string]any) (bool, bool, [][]byte) {
		keep, changed, send := fn(p, &wait)
		if wait > 0 {
			id, _ := p["requestId"].(string)
			if m.Method == "Fetch.requestPaused" {
				id, _ = p["networkId"].(string)
			}
			k = requestKey{m.SessionID, id}
		}
		return keep, changed, send
	})
	return g.awaitRecordedLocked(v, m, k, wait)
}

func recordedWithoutCookie(m message) []byte {
	p, ok := decodeObject(m.Params)
	if !ok {
		return nil
	}
	var r map[string]any
	field, text := "requestHeaders", "requestHeadersText"
	switch m.Method {
	case "Network.responseReceived":
		r, _ = p["response"].(map[string]any)
	case "Network.requestWillBeSent":
		r, _ = p["redirectResponse"].(map[string]any)
	case "Fetch.requestPaused":
		r, _ = p["request"].(map[string]any)
		field, text = "headers", ""
	case "Network.signedExchangeReceived":
		info, _ := p["info"].(map[string]any)
		r, _ = info["outerResponse"].(map[string]any)
	}
	changed := false
	switch headers := r[field].(type) {
	case map[string]any:
		changed = stripHeaders(r, field, requestCookies...)
	case []any:
		kept := slices.DeleteFunc(headers, func(item any) bool {
			header, _ := item.(map[string]any)
			name, _ := header["name"].(string)
			return strings.EqualFold(name, "cookie")
		})
		changed = len(kept) != len(headers)
		r[field] = kept
	}
	if _, ok := r[text].(string); text != "" && ok {
		changed = stripHeaderLines(r, text, requestCookies...) || changed
	}
	if !changed {
		return nil
	}
	m.Params = encode(p)
	return encode(m)
}

func (g *guard) awaitRecordedLocked(v browserVerdict, m *message, k requestKey, remaining int) browserVerdict {
	if remaining == 0 || v.forward == nil {
		return v
	}
	clean := recordedWithoutCookie(*m)
	if clean == nil {
		return v
	}
	return g.queueRecordedLocked(v, k, m.Method, clean, remaining)
}

func (g *guard) orderRecordedForwardLocked(v browserVerdict, m *message) browserVerdict {
	if len(g.heldRecorded) == 0 || v.forward == nil || !strings.HasPrefix(m.Method, "Network.") && !strings.HasPrefix(m.Method, "Fetch.") {
		return v
	}
	var ids struct {
		RequestID string `json:"requestId"`
		NetworkID string `json:"networkId"`
	}
	if json.Unmarshal(m.Params, &ids) != nil {
		return v
	}
	k := requestKey{m.SessionID, ids.RequestID}
	if strings.HasPrefix(m.Method, "Fetch.") {
		k.request = ids.NetworkID
		if k.request == "" {
			k.request = g.pauseLinks[requestKey{m.SessionID, ids.RequestID}].request
		}
	}
	if g.heldRecorded[k] == nil {
		return v
	}
	return g.queueRecordedLocked(v, k, m.Method, nil, 0)
}

func prependRecorded(v browserVerdict, prefix [][]byte) browserVerdict {
	if len(prefix) != 0 {
		if v.forward != nil {
			prefix = append(prefix, v.forward)
			v.forward = nil
		}
		v.page = append(prefix, v.page...)
	}
	return v
}

func (g *guard) queueRecordedLocked(v browserVerdict, k requestKey, method string, clean []byte, remaining int) browserVerdict {
	fallback := func() browserVerdict {
		if clean != nil {
			v.forward = clean
		}
		return prependRecorded(v, g.drainRecordedLocked(k, true))
	}
	if k.request == "" || g.heldRecordedCount >= maxHeldExtras {
		return fallback()
	}
	var reservation *link.Reservation
	if g.tryReserveBytes != nil {
		reservation = g.tryReserveBytes(cap(v.forward) + cap(clean))
		if reservation == nil {
			return fallback()
		}
	}
	h := &heldRecorded{full: v.forward, clean: clean, remaining: remaining, reservation: reservation, method: method, marked: g.requestMarkedLocked(k.session, k.request)}
	q := g.heldRecorded[k]
	if q == nil {
		q = &recordedQueue{}
		if g.heldRecorded == nil {
			g.heldRecorded = map[requestKey]*recordedQueue{}
		}
		g.heldRecorded[k] = q
		q.timer = g.afterRequestHold(ExtraHold, func() { g.expireRecorded(k, q) })
	}
	q.events = append(q.events, h)
	g.heldRecordedCount++
	v.forward = nil
	return v
}

func (g *guard) drainRecordedLocked(k requestKey, fallback bool) [][]byte {
	q := g.heldRecorded[k]
	if q == nil {
		return nil
	}
	var page [][]byte
	for len(q.events) != 0 {
		h := q.events[0]
		if h.remaining != 0 && !fallback {
			break
		}
		q.events[0] = nil
		q.events = q.events[1:]
		if msg := g.finishRecordedLocked(k, h); msg != nil {
			page = append(page, msg)
		}
	}
	if len(q.events) == 0 {
		q.timer.Stop()
		delete(g.heldRecorded, k)
	}
	return page
}

func (g *guard) finishRecordedLocked(k requestKey, h *heldRecorded) []byte {
	g.heldRecordedCount--
	g.pendingRelease = append(g.pendingRelease, h.reservation)
	if g.gone[k.session] || g.sessionRefusedLocked(k.session) {
		return nil
	}
	if !h.marked && g.requestMarkedLocked(k.session, k.request) {
		switch h.method {
		case "Fetch.requestPaused", "Fetch.authRequired", "Network.requestIntercepted":
			return g.markedRecordedPauseLocked(k.session, h.method, h.full)
		case "Network.loadingFinished", "Network.loadingFailed":
			return h.full
		default:
			return nil
		}
	}
	if h.remaining != 0 {
		return h.clean
	}
	return h.full
}

func (g *guard) markedRecordedPauseLocked(session, method string, data []byte) []byte {
	m, _ := decodeObject(data)
	p, _ := m["params"].(map[string]any)
	id, _ := pausedIDs(method, p)
	g.markRequestLocked(session, id)
	req, _ := p["request"].(map[string]any)
	stripHeaders(req, "headers", requestCredentials...)
	stripHeaders(p, "responseHeaders", responseCookies...)
	return encode(m)
}

func (g *guard) decideRecordedLocked(k requestKey, hide bool) [][]byte {
	for _, h := range g.heldRecorded[k].events {
		if h.remaining > 0 {
			h.remaining--
			if h.remaining == 0 && hide {
				h.full = h.clean
			}
		}
	}
	return g.drainRecordedLocked(k, false)
}

func (g *guard) expireRecorded(k requestKey, q *recordedQueue) {
	g.deliveryMu.Lock()
	defer g.deliveryMu.Unlock()
	g.mu.Lock()
	if g.heldRecorded[k] != q {
		g.mu.Unlock()
		return
	}
	page := g.drainRecordedLocked(k, true)
	releases := g.takeReleasesLocked()
	flush := g.flushAsync
	g.mu.Unlock()
	defer releaseReservations(releases)
	if len(page) != 0 && flush != nil {
		flush(nil, page)
	}
}

func (g *guard) discardRecordedKeyLocked(k requestKey) {
	q := g.heldRecorded[k]
	q.timer.Stop()
	for _, h := range q.events {
		h.reservation.Release()
		g.heldRecordedCount--
	}
	delete(g.heldRecorded, k)
}

func (g *guard) discardRecordedLocked(session string) {
	for k := range g.heldRecorded {
		if k.session == session {
			g.discardRecordedKeyLocked(k)
		}
	}
}
