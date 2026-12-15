package cdp

import (
	"encoding/json"
	"time"
)

type attachSealRead struct {
	ready   chan struct{}
	timer   *time.Timer
	url     string
	session string
	read    callKey
}

func (g *guard) changedAttachSealLocked(t *target, info targetInfo) [][]byte {
	var send [][]byte
	if t.attachSeal != nil {
		send = g.finishAttachSealLocked(t, t.attachSeal)
	}
	t.sealCandidate = t.typ == "page" && !t.protected && g.navTargets[t.id] == nil && g.ordinaryOwnOrigin(t.url) && g.o.Loaded(info.URL)
	g.invalidatePlacement()
	return send
}

func (g *guard) readAttachSealLocked(c *command) (pageVerdict, bool) {
	if c.method != "Target.attachToTarget" || !g.browserRootSessionLocked(c.session) || g.relaySession == "" || g.lost {
		return pageVerdict{}, false
	}
	id := c.str("targetId")
	t := g.targets[id]
	if c.id >= relayIDBase || c.params["flatten"] != true || t == nil || t.gone || !t.protected || !t.sealCandidate || t.ownMarked || t.executingProtected || t.contextMark != nil || t.typ != "page" || g.hostTargetLocked(id) || g.navTargets[id] != nil {
		return pageVerdict{}, false
	}
	if p := t.attachSeal; p != nil {
		return pageVerdict{wait: p.ready}, true
	}
	if g.attachSealReads >= maxHeldAnswers {
		return pageVerdict{}, false
	}
	p := &attachSealRead{ready: make(chan struct{}), url: t.url}
	t.attachSeal = p
	g.attachSealReads++
	p.timer = g.afterFunc(holdTimeout(), func() { g.expireAttachSeal(t, p) })
	msg := g.callbackLocked(g.relaySession, "Target.attachToTarget", map[string]any{"targetId": id, "flatten": true}, func(m message) [][]byte { return g.attachSealSessionLocked(t, p, m) })
	return pageVerdict{send: [][]byte{msg}, wait: p.ready}, true
}

func (g *guard) attachSealSessionLocked(t *target, p *attachSealRead, m message) [][]byte {
	g.attachSealReads--
	var r struct{ SessionID string }
	if m.Error != nil || json.Unmarshal(m.Result, &r) != nil || r.SessionID == "" {
		return g.finishAttachSealLocked(t, p)
	}
	g.addRefusedLocked(r.SessionID)
	if t.attachSeal != p {
		return [][]byte{g.closeIframeProbeLocked(r.SessionID)}
	}
	g.attachSealReads++
	p.session = r.SessionID
	enable := g.callbackLocked(p.session, "Page.enable", nil, func(m message) [][]byte {
		if t.attachSeal != p {
			return nil
		}
		if m.Error != nil {
			return g.finishAttachSealLocked(t, p)
		}
		read := g.callbackLocked(p.session, "Page.getFrameTree", nil, func(m message) [][]byte { return g.answerAttachSealLocked(t, p, m) })
		p.read = callKey{p.session, g.nextID}
		return [][]byte{read}
	})
	p.read = callKey{p.session, g.nextID}
	return [][]byte{enable}
}

func (g *guard) finishAttachSealLocked(t *target, p *attachSealRead) [][]byte {
	if t.attachSeal != p {
		return nil
	}
	t.attachSeal = nil
	t.sealCandidate = false
	g.invalidatePlacement()
	p.timer.Stop()
	if p.session != "" {
		g.attachSealReads--
	}
	close(p.ready)
	if p.session == "" {
		return nil
	}
	delete(g.relayCalls, p.read)
	return [][]byte{g.closeIframeProbeLocked(p.session)}
}

func (g *guard) expireAttachSeal(t *target, p *attachSealRead) {
	g.deliveryMu.Lock()
	defer g.deliveryMu.Unlock()
	g.mu.Lock()
	send := g.finishAttachSealLocked(t, p)
	flush := g.flushAsync
	g.mu.Unlock()
	if flush != nil && len(send) > 0 {
		flush(send, nil)
	}
}

func (g *guard) answerAttachSealLocked(t *target, p *attachSealRead, m message) [][]byte {
	if t.attachSeal != p {
		return nil
	}
	t.sealCandidate = false
	g.invalidatePlacement()
	var r struct{ FrameTree struct{ Frame confirmFrame } }
	if t.gone || !t.protected || t.ownMarked || t.executingProtected || t.contextMark != nil || g.navTargets[t.id] != nil || g.hostTargetLocked(t.id) || m.Error != nil || json.Unmarshal(m.Result, &r) != nil {
		return g.finishAttachSealLocked(t, p)
	}
	f := r.FrameTree.Frame
	if f.ID != t.id || f.ParentID != "" || f.LoaderID == "" || f.URL != "chrome-error://chromewebdata/" || f.SecurityOrigin != "://" || f.UnreachableURL != p.url || p.url != t.url {
		return g.finishAttachSealLocked(t, p)
	}
	if !g.o.SealedErrorDocument(f.URL, f.UnreachableURL, f.SecurityOrigin) {
		return g.finishAttachSealLocked(t, p)
	}
	sid := p.session
	t.attachSeal = nil
	p.timer.Stop()
	g.attachSealReads--
	close(p.ready)
	nt := &navTarget{target: t.id, ready: make(chan struct{}), start: time.Now(), sealSetup: true}
	g.ownNav(nt)
	nt.awayAt = g.reads.away(nt.start)
	g.navTargets[t.id] = nt
	g.invalidatePlacement()
	g.observeSealedLocked(t, nt, f)
	t.noteTabWitness(f)
	return g.navAttachedLocked(nt, message{Result: encode(map[string]any{"sessionId": sid})})
}
