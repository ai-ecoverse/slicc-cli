package cdp

import "encoding/json"

func (g *guard) iframeDiscoveryCommandLocked(c *command) {
	if c.method == "Target.setDiscoverTargets" && c.params["discover"] == false {
		g.forgetIframeSubscriberLocked(c.session)
	}
}

func (g *guard) releaseIframeEventLocked(t *target, sid string) {
	if e, ok := t.iframeEvents[sid]; ok {
		if e.reservation != nil {
			g.pendingRelease = append(g.pendingRelease, e.reservation)
		}
		delete(t.iframeEvents, sid)
		if e.data != nil {
			g.iframeEventCount--
		}
	}
}

func (g *guard) forgetIframeSubscriberLocked(sid string) {
	for _, t := range g.targets {
		g.releaseIframeEventLocked(t, sid)
	}
}

func (g *guard) retainIframeDiscoveryLocked(t *target, m *message, data []byte) {
	old := t.iframeEvents[m.SessionID]
	created := old.created || m.Method == "Target.targetCreated"
	g.releaseIframeEventLocked(t, m.SessionID)
	if len(data) > 64<<10 || g.iframeEventCount >= maxHeldAnswers {
		return
	}
	if r, ok := g.holdReservation(data); ok {
		if t.iframeEvents == nil {
			t.iframeEvents = map[string]iframeDiscovery{}
		}
		g.iframeEventCount++
		t.iframeEvents[m.SessionID] = iframeDiscovery{data: append([]byte(nil), data...), created: created, reservation: r, reader: t.originProbe}
	}
}

func (g *guard) compactIframeDiscoveryLocked(t *target) {
	for sid, e := range t.iframeEvents {
		g.releaseIframeEventLocked(t, sid)
		t.iframeEvents[sid] = iframeDiscovery{created: e.created}
	}
}

func (g *guard) flushIframeDiscoveryLocked(t *target) {
	for sid, e := range t.iframeEvents {
		g.releaseIframeEventLocked(t, sid)
		if t.originWitness == nil || t.gone || t.protected || t.originUnreadable || g.gone[sid] || g.sessionRefusedLocked(sid) {
			continue
		}
		raw := e.data
		if e.reader != t.originWitness || len(raw) == 0 {
			method := "Target.targetInfoChanged"
			if e.created {
				method = "Target.targetCreated"
			}
			m := message{SessionID: sid, Method: method, Params: encode(map[string]any{"targetInfo": map[string]any{"type": t.typ, "targetId": t.id, "url": t.originWitness.url, "title": "", "attached": true, "browserContextId": t.ctx, "parentFrameId": t.parentFrame}})}
			raw = encode(m)
		} else {
			var m message
			var p struct{ TargetInfo targetInfo }
			if json.Unmarshal(raw, &m) != nil || json.Unmarshal(m.Params, &p) != nil || !g.listedLocked(p.TargetInfo) || p.TargetInfo.URL != t.originWitness.url {
				continue
			}
			if e.created && m.Method != "Target.targetCreated" {
				m.Method = "Target.targetCreated"
				raw = encode(m)
			}
		}
		g.pendingPage = append(g.pendingPage, raw)
		t.shown = true
	}
	t.iframeEvents = nil
}
