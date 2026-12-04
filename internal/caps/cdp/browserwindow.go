package cdp

import (
	"context"
	"encoding/json"

	"github.com/ai-ecoverse/slicc-cli/internal/protect"
	"github.com/coder/websocket"
)

const maxWindowSide = 10000000

var browserControlMethods = map[string]bool{
	"Browser.close":           true,
	"Browser.setContentsSize": true,
}

var windowReadMethods = map[string]bool{
	"Browser.getWindowForTarget": true,
	"Browser.getWindowBounds":    true,
	"Browser.setWindowBounds":    true,
}

func (g *guard) browserControlRuleLocked(c *command) string {
	if browserControlMethods[c.method] || windowReadMethods[c.method] && (c.session == "" || g.browserSessions[c.session]) {
		return protect.SurfaceReason()
	}
	return ""
}

func (g *guard) windowReadRule(c *command) string {
	if _, ok := g.ownWindowTargetLocked(c); !ok {
		return protect.SurfaceReason()
	}
	return ""
}

func (g *guard) livePageTargetLocked(id string) (*session, *target, bool) {
	if id == "" || g.browserSessions[id] || g.sessionRefusedLocked(id) {
		return nil, nil, false
	}
	s := g.sessions[id]
	if s == nil || s.refused {
		return nil, nil, false
	}
	t := g.targets[s.target]
	if t == nil || t.gone || t.protected || t.typ != "page" || t.id == "" {
		return nil, nil, false
	}
	nt := g.navTargets[t.id]
	if nt == nil || !nt.done || nt.failed || nt.confirm != nil && (!nt.confirm.done || nt.confirm.failed) || g.sealedLocked(t.id) {
		return nil, nil, false
	}
	return s, t, true
}

func (g *guard) ownWindowTargetLocked(c *command) (*session, bool) {
	s, t, ok := g.livePageTargetLocked(c.session)
	if !ok {
		return nil, false
	}
	switch c.method {
	case "Browser.getWindowForTarget":
		for key := range c.params {
			if key != "targetId" {
				return nil, false
			}
		}
		if raw, present := c.params["targetId"]; present {
			if id, isString := raw.(string); !isString || id != t.id {
				return nil, false
			}
		}
	case "Browser.getWindowBounds":
		if _, ok := windowIDParam(c.params); !ok || len(c.params) != 1 {
			return nil, false
		}
	case "Browser.setWindowBounds":
		if _, ok := windowIDParam(c.params); !ok || len(c.params) != 2 {
			return nil, false
		}
		if _, _, ok := sizeOnlyBounds(c.params["bounds"]); !ok {
			return nil, false
		}
	default:
		return nil, false
	}
	return s, true
}

func windowIDParam(params map[string]any) (string, bool) {
	n, ok := params["windowId"].(json.Number)
	if !ok {
		return "", false
	}
	if _, err := n.Int64(); err != nil {
		return "", false
	}
	return n.String(), true
}

func windowSide(raw any) (int64, bool) {
	n, ok := raw.(json.Number)
	if !ok {
		return 0, false
	}
	v, err := n.Int64()
	if err != nil || v <= 0 || v > maxWindowSide || n.String() != itoa(v) {
		return 0, false
	}
	return v, true
}

func sizeOnlyBounds(raw any) (int64, int64, bool) {
	b, ok := raw.(map[string]any)
	if !ok || len(b) != 2 {
		return 0, 0, false
	}
	width, ok := windowSide(b["width"])
	if !ok {
		return 0, 0, false
	}
	height, ok := windowSide(b["height"])
	if !ok {
		return 0, 0, false
	}
	return width, height, true
}

type windowLookup struct {
	session *session
	target  string
}

func (g *guard) beginWindowRead(c *command) ([]byte, *relayCall, windowLookup) {
	g.mu.Lock()
	defer g.mu.Unlock()
	s, ok := g.ownWindowTargetLocked(c)
	if !ok {
		return nil, nil, windowLookup{}
	}
	msg, call := g.newCallLocked(g.relaySession, "Browser.getWindowForTarget", map[string]any{"targetId": s.target}, true)
	return msg, call, windowLookup{session: s, target: s.target}
}

func (g *guard) windowRefusedLocked(c *command) pageVerdict {
	g.logf("cdp: refused %s: %s", c.method, protect.SurfaceReason())
	return pageVerdict{reply: refusal(c.id, c.session, protect.SurfaceReason())}
}

func (g *guard) afterWindowRead(c *command, l windowLookup, res message, ok bool) pageVerdict {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !ok || l.session == nil {
		return g.windowRefusedLocked(c)
	}
	if s, live := g.ownWindowTargetLocked(c); !live || s != l.session || s.target != l.target {
		return g.windowRefusedLocked(c)
	}
	if reason := g.checkLocked(c); reason != "" {
		if reason == missingSessionMessage {
			return pageVerdict{reply: missingSession(c.id, c.session)}
		}
		g.logf("cdp: refused %s: %s", c.method, reason)
		return pageVerdict{reply: refusal(c.id, c.session, reason)}
	}
	if g.framesGateLocked(c.session) != nil || g.docConfirmWaitLocked(c.session) != nil {
		return g.windowRefusedLocked(c)
	}
	snap, ok := decodeObject(res.Result)
	if !ok {
		return g.windowRefusedLocked(c)
	}
	window, ok := windowIDParam(snap)
	bounds, isObject := snap["bounds"].(map[string]any)
	if !ok || !isObject {
		return g.windowRefusedLocked(c)
	}
	if c.method != "Browser.getWindowForTarget" {
		if want, _ := windowIDParam(c.params); want != window {
			return g.windowRefusedLocked(c)
		}
	}
	switch c.method {
	case "Browser.getWindowForTarget":
		return pageVerdict{reply: encode(map[string]any{"id": c.id, "sessionId": c.session, "result": map[string]any{"windowId": snap["windowId"], "bounds": bounds}})}
	case "Browser.getWindowBounds":
		return pageVerdict{reply: encode(map[string]any{"id": c.id, "sessionId": c.session, "result": map[string]any{"bounds": bounds}})}
	case "Browser.setWindowBounds":
		width, height, _ := sizeOnlyBounds(c.params["bounds"])
		resize := &command{id: c.id, method: c.method, session: c.session, params: map[string]any{
			"windowId": snap["windowId"],
			"bounds":   map[string]any{"width": json.Number(itoa(width)), "height": json.Number(itoa(height))},
		}}
		return g.admitBrowserCommandLocked(resize)
	}
	return g.windowRefusedLocked(c)
}

func (rl *relay) resolveWindowRead(c *command) pageVerdict {
	msg, call, lookup := rl.g.beginWindowRead(c)
	if call == nil {
		return rl.g.afterWindowRead(c, windowLookup{}, message{}, false)
	}
	defer rl.g.cancel(call)
	ctx, cancel := context.WithTimeout(context.Background(), HistoryTimeout)
	defer cancel()
	if err := rl.conn.Write(ctx, websocket.MessageText, msg); err != nil {
		return rl.g.afterWindowRead(c, lookup, message{}, false)
	}
	select {
	case m := <-call.ch:
		return rl.g.afterWindowRead(c, lookup, m, m.Error == nil)
	case <-ctx.Done():
	case <-rl.s.Done():
	}
	return rl.g.afterWindowRead(c, lookup, message{}, false)
}
