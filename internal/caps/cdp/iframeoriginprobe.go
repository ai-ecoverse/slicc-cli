package cdp

import (
	"encoding/json"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/link"
	"github.com/ai-ecoverse/slicc-cli/internal/protect"
)

type iframeOriginProbe struct {
	events           []iframePacket
	ready            chan struct{}
	timer            *time.Timer
	session          string
	observing        bool
	read             callKey
	revision         uint64
	loader, url      string
	confirming       bool
	enabled, context bool
	contextID        int64
	unique           string
	enable           callKey
	contextOrigin    string
	opaque           bool
}

type iframeDiscovery struct {
	data        []byte
	reservation *link.Reservation
	created     bool
	reader      *iframeOriginProbe
}

func (p *iframeOriginProbe) matchesDocument(t *target) bool {
	return p != nil && p.revision == t.documentRevision && p.loader != "" && p.loader == t.document
}

func iframeOriginRestricted(t *target) bool {
	return t != nil && !t.gone && t.typ == "iframe" && (t.originProbe != nil || t.originUnreadable || t.originWitness != nil && !t.originWitness.matchesDocument(t))
}

func (g *guard) sealIframeOriginLocked(t *target) {
	t.originUnreadable = true
	g.invalidatePlacement()
	g.taintIframeCapturesLocked()
	g.contextSettleSend = append(g.contextSettleSend, g.cutFrameCastsLocked()...)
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
		g.invalidatePlacement()
	}
	if w := t.originWitness; w != nil {
		g.retireIframeReaderLocked(w)
		g.iframeWitnessCount--
		t.originWitness = nil
		g.invalidatePlacement()
	}
	p := t.originProbe
	if p != nil {
		t.originProbe = nil
		g.invalidatePlacement()
		p.timer.Stop()
		close(p.ready)
		g.originProbeCount--
		delete(g.relayCalls, p.enable)
		delete(g.relayCalls, p.read)
		if checked && !t.protected && !t.originUnreadable && p.confirming {
			g.iframeWitnessCount++
			t.originWitness = p
			g.invalidatePlacement()
		} else {
			g.retireIframeReaderLocked(p)
		}
	}
	if p != nil {
		g.finishIframePacketsLocked(t, p)
	}
	if checked && t.originUnreadable {
		g.compactIframeDiscoveryLocked(t)
	}
	if checked && !t.originUnreadable || t.gone || t.protected {
		g.flushIframeDiscoveryLocked(t)
	}
}

func (g *guard) retireIframeReaderLocked(p *iframeOriginProbe) {
	if p.session != "" {
		delete(g.iframeReaders, p.session)
		g.invalidatePlacement()
		g.contextSettleSend = append(g.contextSettleSend, g.closeIframeProbeLocked(p.session))
	}
}

func (g *guard) iframeReaderLostLocked(sid string) {
	t := g.iframeReaders[sid]
	if t == nil {
		return
	}
	delete(g.iframeReaders, sid)
	g.invalidatePlacement()
	if p := t.originProbe; p != nil && p.session == sid {
		p.session = ""
	}
	if p := t.originWitness; p != nil && p.session == sid {
		p.session = ""
	}
	g.sealIframeOriginLocked(t)
}

func (g *guard) closeIframeProbeLocked(sid string) []byte {
	msg, _ := g.newCallLocked(g.relaySession, "Target.detachFromTarget", map[string]any{"sessionId": sid}, false)
	delete(g.relayCalls, callKey{g.relaySession, g.nextID})
	return msg
}

func (g *guard) invalidateIframeInfoLocked(t *target, info targetInfo, parent string) {
	sameScope := t.parentFrame == parent && t.ctx == info.BrowserContextID && t.opener == info.OpenerID && t.openerFrame == info.OpenerFrameID
	if sameScope && t.url == info.URL {
		return
	}
	if sameScope && t.committedFrameURL != "" && info.URL == t.committedFrameURL {
		return
	}
	unreadable := iframeOriginRestricted(t)
	g.finishIframeOriginLocked(t, false)
	t.originUnreadable = unreadable
	g.invalidatePlacement()
	if t.url != info.URL {
		t.committedFrameURL = ""
	}
}

func (g *guard) inheritedOriginNeededLocked(t *target) bool {
	return t != nil && !t.originChecked && g.sensitiveInheritedIframeLocked(t)
}

func readsOwnOrigin(url string) bool {
	return url != "" && docConfirmURLClass(url) == "blank"
}

func (g *guard) sensitiveInheritedIframeLocked(t *target) bool {
	if t == nil || t.gone || t.frameRemoved || t.typ != "iframe" || t.protected {
		return false
	}
	url := t.url
	if t.committedFrameURL != "" {
		url = t.committedFrameURL
	}
	if t.originUnreadable || protect.Inheriting(url) && readsOwnOrigin(url) {
		return true
	}
	if !protect.Inheriting(url) {
		return false
	}
	for _, id := range []string{t.openerFrame, t.opener, g.frameParentOfLocked(t.id)} {
		if g.targetProtectedLocked(id) || g.stickyFrameLocked(id) || g.creatorProtectedLocked(id) || iframeOriginRestricted(g.targets[id]) {
			return true
		}
	}
	return false
}

func (g *guard) blankWatchedLocked(t *target) bool {
	p := t.originWitness
	return p.matchesDocument(t) && g.iframeReaders[p.session] == t
}

func (g *guard) opaqueSrcdocLocked(t *target) bool {
	if t == nil || t.gone || t.typ != "iframe" || t.protected || !t.originChecked || iframeOriginRestricted(t) || g.stickyFrameLocked(t.id) || g.targetLoadedLocked(t) {
		return false
	}
	p := t.originWitness
	return p != nil && p.opaque && protect.Redact(p.url) == "about:srcdoc" && g.blankWatchedLocked(t)
}

func (g *guard) staleBlankReadLocked(t *target) bool {
	return t != nil && !t.gone && t.typ == "iframe" && !t.protected && t.originProbe == nil && t.originChecked && t.url != "" && (t.originUnreadable || readsOwnOrigin(t.url)) && !g.blankWatchedLocked(t)
}

func (g *guard) rereadBlankLocked(t *target) [][]byte {
	if !g.staleBlankReadLocked(t) {
		return nil
	}
	t.originChecked = false
	send := g.probeInheritedFrameLocked(t)
	if p := t.originProbe; p != nil {
		p.loader = ""
	}
	return send
}

func (g *guard) blankAttachReadLocked(c *command) (pageVerdict, bool) {
	t := g.targets[c.str("targetId")]
	if c.iframeRead != nil && t != nil && t.originProbe == nil {
		return pageVerdict{}, false
	}
	if t == nil || t.originProbe == nil && !g.staleBlankReadLocked(t) {
		return pageVerdict{}, false
	}
	send := g.rereadBlankLocked(t)
	if t.originProbe == nil {
		return pageVerdict{}, false
	}
	c.iframeRead = t.originProbe
	return pageVerdict{wait: t.originProbe.ready, send: send}, true
}

func (g *guard) probeInheritedFrameLocked(t *target) [][]byte {
	if !g.inheritedOriginNeededLocked(t) || t.originProbe != nil {
		return nil
	}
	if g.relaySession == "" || g.originProbeCount >= maxHeldAnswers || g.iframeWitnessCount+g.originProbeCount >= maxIframeWitnesses {
		g.sealIframeOriginLocked(t)
		return nil
	}
	p := &iframeOriginProbe{ready: make(chan struct{}), revision: t.documentRevision, url: t.url}
	if t.committedFrameURL != "" {
		p.url = t.committedFrameURL
		p.loader = t.document
	}
	t.originProbe = p
	g.invalidatePlacement()
	g.taintIframeCapturesLocked()
	g.queueContextSettleLocked()
	g.originProbeCount++
	p.timer = g.afterFunc(min(holdTimeout(), time.Second), func() { g.expireIframeOrigin(t, p) })
	msg := g.callbackLocked(g.relaySession, "Target.attachToTarget", map[string]any{"targetId": t.id, "flatten": true}, func(m message) [][]byte {
		var r struct{ SessionID string }
		if m.Error != nil || json.Unmarshal(m.Result, &r) != nil || r.SessionID == "" {
			g.sealIframeOriginLocked(t)
			return nil
		}
		g.addRefusedLocked(r.SessionID)
		p.session = r.SessionID
		if g.iframeReaders == nil {
			g.iframeReaders = map[string]*target{}
		}
		g.iframeReaders[p.session] = t
		g.invalidatePlacement()
		return g.iframeCallLocked(t, p, "Page.enable", func(reply message) [][]byte {
			if !safeSetupReply(kindPlain, &reply) {
				g.sealIframeOriginLocked(t)
				return nil
			}
			p.observing = true
			return g.sampleIframeLocked(t, p)
		})
	})
	p.read = callKey{g.relaySession, g.nextID}
	return [][]byte{msg}
}

func (g *guard) iframeCallLocked(t *target, p *iframeOriginProbe, method string, fn func(message) [][]byte) [][]byte {
	msg := g.callbackLocked(p.session, method, nil, func(m message) [][]byte {
		if t.originProbe != p {
			return nil
		}
		return fn(m)
	})
	p.read = callKey{p.session, g.nextID}
	return [][]byte{msg}
}

func (g *guard) sampleIframeLocked(t *target, p *iframeOriginProbe) [][]byte {
	return g.iframeCallLocked(t, p, "Page.getFrameTree", func(reply message) [][]byte {
		f, ok := parseInitialFrame(reply)
		if !ok || f.id != t.id || !f.hasURL || f.url != p.url || !f.hasOrigin || f.loader == "" || p.loader != "" && p.loader != f.loader || p.revision != t.documentRevision {
			g.sealIframeOriginLocked(t)
			return nil
		}
		if g.ownFrameOriginProtected(f.origin) || g.ownFrameOriginProtected(f.url) {
			send := g.observeOwnFrameLocked(t.id, t.id, f.url, f.origin, f.unreachable)
			g.finishIframeOriginLocked(t, true)
			return send
		}
		p.loader = f.loader
		if p.confirming {
			p.opaque = f.origin != "" && opaqueConsoleOrigin(f.origin) && opaqueConsoleOrigin(p.contextOrigin)
			t.document = p.loader
			g.invalidatePlacement()
			t.committedFrameURL = p.url
			t.originUnreadable = false
			g.invalidatePlacement()
			g.finishIframeOriginLocked(t, true)
			return nil
		}
		return g.readIframeContextLocked(t, p)
	})
}

func (g *guard) readIframeContextLocked(t *target, p *iframeOriginProbe) [][]byte {
	msg := g.callbackLocked(p.session, "Runtime.enable", nil, func(m message) [][]byte {
		if t.originProbe != p {
			return nil
		}
		if !safeSetupReply(kindPlain, &m) {
			g.sealIframeOriginLocked(t)
			return nil
		}
		p.enabled = true
		return g.confirmIframeSampleLocked(t, p)
	})
	p.enable = callKey{p.session, g.nextID}
	return [][]byte{msg}
}

func (g *guard) confirmIframeSampleLocked(t *target, p *iframeOriginProbe) [][]byte {
	if t.originProbe != p || p.loader == "" || !p.context || !p.enabled || p.confirming {
		return nil
	}
	p.confirming = true
	return g.sampleIframeLocked(t, p)
}

func (p *iframeOriginProbe) lostContext(m *message) bool {
	if p == nil || !p.context {
		return false
	}
	switch m.Method {
	case "Runtime.executionContextsCleared":
		return true
	case "Runtime.executionContextDestroyed":
		var v struct {
			ExecutionContextID       int64
			ExecutionContextUniqueID string
		}
		return json.Unmarshal(m.Params, &v) != nil || p.contextID == 0 || v.ExecutionContextID == p.contextID || p.unique != "" && v.ExecutionContextUniqueID == p.unique
	}
	return false
}

func (g *guard) iframeReaderEventLocked(t *target, m *message) browserVerdict {
	p := t.originProbe
	active := p
	if active == nil {
		active = t.originWitness
	}
	if active.lostContext(m) {
		g.sealIframeOriginLocked(t)
		return browserVerdict{}
	}
	if m.Method == "Inspector.detached" || m.Method == "Inspector.targetCrashed" {
		g.iframeReaderLostLocked(m.SessionID)
		return browserVerdict{}
	}
	if m.Method == "Page.frameNavigated" || m.Method == "Page.documentOpened" {
		var v struct{ Frame confirmFrame }
		if json.Unmarshal(m.Params, &v) == nil && v.Frame.ID == t.id {
			return browserVerdict{send: g.documentFrameEventLocked(m, t.id, v.Frame)}
		}
		return browserVerdict{}
	}
	if p == nil || p.session != m.SessionID || m.Method != "Runtime.executionContextCreated" {
		if m.Method == "Runtime.executionContextCreated" {
			return g.sealedIframeContextLocked(t, m)
		}
		return browserVerdict{}
	}
	var v struct {
		Context struct {
			ID       int64
			UniqueID string
			Origin   *string
			Aux      struct {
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
	send := g.observeOwnFrameLocked(t.id, t.id, p.url, origin, "")
	p.contextOrigin = origin
	p.contextID = v.Context.ID
	p.unique = v.Context.UniqueID
	p.context = p.loader != ""
	send = append(send, g.confirmIframeSampleLocked(t, p)...)
	return browserVerdict{send: send, page: g.takePendingPageLocked()}
}

func (g *guard) restrictedIframeEventLocked(m *message, data []byte, prior frameEventState) (browserVerdict, bool) {
	t := g.sessionTargetLocked(m.SessionID)
	if !iframeOriginRestricted(t) && !g.sessionBelowIframeLocked(g.sessions[m.SessionID], nil) {
		return browserVerdict{}, false
	}
	switch m.Method {
	case "Target.detachedFromTarget", "Inspector.detached":
		return browserVerdict{}, false
	case "Fetch.requestPaused", "Fetch.authRequired", "Network.requestIntercepted":
		g.noteSealedRequestLocked(m)
		return g.sealedPauseLocked(m, data), true
	case "Runtime.executionContextCreated":
		v := g.sealedIframeContextLocked(t, m)
		v.send = append(v.send, g.queueIframePacketLocked(t, m, data, prior)...)
		return v, true
	case "Target.attachedToTarget":
		return g.hideSealedChildAttachLocked(m), true
	}
	if m.Method == "Page.screencastFrame" {
		return g.screencastFrameEvent(m, data), true
	}
	return browserVerdict{send: g.queueIframePacketLocked(t, m, data, prior)}, true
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
	g.deliveryMu.Lock()
	defer g.deliveryMu.Unlock()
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
