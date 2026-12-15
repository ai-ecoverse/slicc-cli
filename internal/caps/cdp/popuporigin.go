package cdp

import (
	"encoding/json"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/protect"
)

type popupVerdict uint8

const (
	popupUnknown popupVerdict = iota
	popupOrdinary
	popupUnreadable
	popupProtected
)

type popupRead struct {
	ready   chan struct{}
	timer   *time.Timer
	session string
	enable  callKey
}

func inheritingPopup(t *target) bool {
	return t != nil && !t.gone && t.typ == "page" && (t.opener != "" || t.openerFrame != "") && protect.Inheriting(t.url)
}

func popupSealed(t *target) bool {
	return inheritingPopup(t) && !t.protected && t.popupVerdict != popupOrdinary
}

func (g *guard) popupOriginLocked(t *target) (<-chan struct{}, [][]byte) {
	if !inheritingPopup(t) || t.protected || t.popupVerdict != popupUnknown {
		return nil, nil
	}
	if t.popupRead != nil {
		return t.popupRead.ready, nil
	}
	if g.relaySession == "" || g.popupReads >= maxHeldAnswers || g.popupOpening >= maxHeldAnswers {
		t.popupVerdict = popupUnreadable
		g.invalidatePlacement()
		return nil, nil
	}
	p := &popupRead{ready: make(chan struct{})}
	t.popupRead = p
	g.popupReads++
	g.popupOpening++
	p.timer = g.afterFunc(min(time.Second, holdTimeout()), func() { g.expirePopupRead(t, p) })
	msg := g.callbackLocked(g.relaySession, "Target.attachToTarget", map[string]any{"targetId": t.id, "flatten": true}, func(m message) [][]byte {
		g.popupOpening--
		var res struct {
			SessionID string `json:"sessionId"`
		}
		if m.Error != nil || json.Unmarshal(m.Result, &res) != nil || res.SessionID == "" {
			return g.finishPopupReadLocked(t, p, popupUnreadable)
		}
		g.addRefusedLocked(res.SessionID)
		if t.popupRead != p {
			return [][]byte{g.closeIframeProbeLocked(res.SessionID)}
		}
		p.session = res.SessionID
		if g.popupReaders == nil {
			g.popupReaders = map[string]*target{}
		}
		g.popupReaders[p.session] = t
		enable := g.callbackLocked(p.session, "Runtime.enable", nil, func(reply message) [][]byte {
			if reply.Error != nil {
				return g.finishPopupReadLocked(t, p, popupUnreadable)
			}
			return nil
		})
		p.enable = callKey{p.session, g.nextID}
		return [][]byte{enable}
	})
	return p.ready, [][]byte{msg}
}

func (g *guard) notePopupDefaultLocked(t *target, m *message, origin string) {
	if inheritingPopup(t) && t.popupRead == nil && t.popupVerdict != popupProtected {
		var evidence struct {
			Context struct {
				Origin *string `json:"origin"`
			} `json:"context"`
		}
		if json.Unmarshal(m.Params, &evidence) == nil && evidence.Context.Origin != nil && !contextOriginProtected(g.o, origin) {
			t.popupVerdict = popupOrdinary
			g.invalidatePlacement()
		}
	}
}

func (g *guard) invalidatePopupInfoLocked(t *target, info targetInfo) {
	if t.url != info.URL || t.typ != info.Type || t.opener != info.OpenerID || t.openerFrame != info.OpenerFrameID || t.ctx != info.BrowserContextID {
		g.invalidatePopupReadLocked(t)
	}
}

func (g *guard) originReaderEventLocked(m *message) (browserVerdict, bool) {
	if t := g.iframeReaders[m.SessionID]; t != nil {
		return g.iframeReaderEventLocked(t, m), true
	}
	if t, dc := g.pendingPopupSessionLocked(m.SessionID); dc != nil {
		if t != nil && g.pendingRootProtectedLocked(t, m) {
			send := g.markExecutingFrameLocked(t)
			send = append(send, g.failDocConfirmLocked(dc)...)
			return browserVerdict{send: send, page: g.takePendingPageLocked()}, true
		}
		return browserVerdict{}, true
	}
	if t := g.popupReaders[m.SessionID]; t != nil {
		return g.popupReaderEventLocked(t, m), true
	}
	return browserVerdict{}, false
}

func (g *guard) pendingPopupSessionLocked(session string) (*target, *docConfirm) {
	for id, dc := range g.docInflight {
		if dc.popup && !dc.done && dc.holds[session] != nil {
			return g.targets[id], dc
		}
	}
	return nil, nil
}

func (g *guard) popupReaderEventLocked(t *target, m *message) browserVerdict {
	p := t.popupRead
	if p == nil || p.session != m.SessionID || m.Method != "Runtime.executionContextCreated" {
		return browserVerdict{}
	}
	var v struct {
		Context struct {
			Origin *string `json:"origin"`
			Aux    struct {
				FrameID   string `json:"frameId"`
				IsDefault bool   `json:"isDefault"`
			} `json:"auxData"`
		} `json:"context"`
	}
	if json.Unmarshal(m.Params, &v) != nil || !v.Context.Aux.IsDefault || v.Context.Aux.FrameID != t.id || v.Context.Origin == nil {
		return browserVerdict{}
	}
	state := popupOrdinary
	if g.o.TargetWith(t.url, t.typ, false, protect.NoOpener, protect.Evidence{ContextOrigin: *v.Context.Origin}) {
		state = popupProtected
	}
	send := g.finishPopupReadLocked(t, p, state)
	return browserVerdict{send: send, page: g.takePendingPageLocked()}
}

func (g *guard) stopPopupReadLocked(t *target, p *popupRead) [][]byte {
	t.popupRead = nil
	g.popupReads--
	p.timer.Stop()
	close(p.ready)
	if p.session == "" {
		return nil
	}
	delete(g.popupReaders, p.session)
	delete(g.relayCalls, p.enable)
	return [][]byte{g.closeIframeProbeLocked(p.session)}
}

func (g *guard) finishPopupReadLocked(t *target, p *popupRead, state popupVerdict) [][]byte {
	if t.popupRead != p {
		return nil
	}
	send := g.stopPopupReadLocked(t, p)
	t.popupVerdict = state
	g.invalidatePlacement()
	if state == popupProtected {
		send = append(send, g.markExecutingFrameLocked(t)...)
	}
	if g.targetHeldLocked(t.id) {
		var replies []*heldSession
		for _, h := range g.held {
			if h.target == t.id && h.hasReply && !h.historyUnresolved && h.historyParent == "" {
				replies = append(replies, h)
			}
		}
		v := g.releaseLocked(t.id, nil)
		send = append(send, v.send...)
		g.pendingPage = append(g.pendingPage, v.page...)
		for _, h := range replies {
			if g.held[h.id] == nil {
				if t.protected || g.sessions[h.id] == nil {
					g.pendingPage = append(g.pendingPage, refusal(h.replyID, h.replySid, refusedTarget))
				} else {
					g.pendingPage = append(g.pendingPage, h.reply)
				}
			}
		}
	}
	if dc := g.docInflight[t.id]; dc != nil && dc.popup {
		if t.protected {
			send = append(send, g.failDocConfirmLocked(dc)...)
		} else {
			send = append(send, g.passDocConfirmLocked(dc)...)
		}
	}
	return send
}

func (g *guard) invalidatePopupReadLocked(t *target) {
	if t == nil {
		return
	}
	if p := t.popupRead; p != nil {
		if dc := g.docInflight[t.id]; dc != nil && dc.popup {
			g.contextSettleSend = append(g.contextSettleSend, g.failDocConfirmLocked(dc)...)
		}
		g.contextSettleSend = append(g.contextSettleSend, g.stopPopupReadLocked(t, p)...)
	}
	t.popupVerdict = popupUnknown
	g.invalidatePlacement()
}

func (g *guard) expirePopupRead(t *target, p *popupRead) {
	g.deliveryMu.Lock()
	defer g.deliveryMu.Unlock()
	g.mu.Lock()
	if t.popupRead != p {
		g.mu.Unlock()
		return
	}
	send := g.finishPopupReadLocked(t, p, popupUnreadable)
	page := g.takePendingPageLocked()
	flush := g.flushAsync
	g.mu.Unlock()
	if flush != nil {
		flush(send, page)
	}
}
