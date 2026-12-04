package cdp

import (
	"context"
	"encoding/json"

	"github.com/ai-ecoverse/slicc-cli/internal/protect"
	"github.com/coder/websocket"
)

var browserControlMethods = map[string]bool{
	"Browser.close":           true,
	"Browser.setWindowBounds": true,
	"Browser.setContentsSize": true,
}

var windowReadMethods = map[string]bool{
	"Browser.getWindowForTarget": true,
	"Browser.getWindowBounds":    true,
}

func (g *guard) browserControlRuleLocked(c *command) string {
	if browserControlMethods[c.method] || windowReadMethods[c.method] && (c.session == "" || g.browserSessions[c.session]) {
		return protect.SurfaceReason()
	}
	return ""
}

func (g *guard) windowReadRule(c *command) string {
	if g.ownWindowTargetLocked(c) == "" {
		return protect.SurfaceReason()
	}
	return ""
}

func (g *guard) ownWindowTargetLocked(c *command) string {
	if c.session == "" || g.browserSessions[c.session] {
		return ""
	}
	s := g.sessions[c.session]
	if s == nil || s.refused {
		return ""
	}
	t := g.targets[s.target]
	if t == nil || t.gone || t.typ != "page" || t.id == "" {
		return ""
	}
	switch c.method {
	case "Browser.getWindowForTarget":
		for key := range c.params {
			if key != "targetId" {
				return ""
			}
		}
		if raw, present := c.params["targetId"]; present {
			if id, ok := raw.(string); !ok || id != t.id {
				return ""
			}
		}
	case "Browser.getWindowBounds":
		if _, ok := windowIDParam(c.params); !ok || len(c.params) != 1 {
			return ""
		}
	default:
		return ""
	}
	return t.id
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

func (g *guard) beginWindowRead(c *command) ([]byte, *relayCall, string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	target := g.ownWindowTargetLocked(c)
	if target == "" {
		return nil, nil, ""
	}
	msg, call := g.newCallLocked(g.relaySession, "Browser.getWindowForTarget", map[string]any{"targetId": target}, true)
	return msg, call, target
}

func (g *guard) afterWindowRead(c *command, target string, res message, ok bool) pageVerdict {
	g.mu.Lock()
	defer g.mu.Unlock()
	refused := pageVerdict{reply: refusal(c.id, c.session, protect.SurfaceReason())}
	if !ok || target == "" || g.ownWindowTargetLocked(c) != target {
		g.logf("cdp: refused %s: %s", c.method, protect.SurfaceReason())
		return refused
	}
	if reason := g.checkLocked(c); reason != "" {
		if reason == missingSessionMessage {
			return pageVerdict{reply: missingSession(c.id, c.session)}
		}
		g.logf("cdp: refused %s: %s", c.method, reason)
		return pageVerdict{reply: refusal(c.id, c.session, reason)}
	}
	if gate := g.framesGateLocked(c.session); gate != nil {
		return pageVerdict{wait: gate}
	}
	if wait := g.docConfirmWaitLocked(c.session); wait != nil {
		return pageVerdict{wait: wait}
	}
	snap, ok := decodeObject(res.Result)
	if !ok {
		return refused
	}
	window, ok := windowIDParam(snap)
	bounds, isObject := snap["bounds"].(map[string]any)
	if !ok || !isObject {
		return refused
	}
	result := map[string]any{"bounds": bounds}
	switch c.method {
	case "Browser.getWindowForTarget":
		result["windowId"] = snap["windowId"]
	case "Browser.getWindowBounds":
		if want, _ := windowIDParam(c.params); want != window {
			g.logf("cdp: refused %s: %s", c.method, protect.SurfaceReason())
			return refused
		}
	default:
		return refused
	}
	return pageVerdict{reply: encode(map[string]any{"id": c.id, "sessionId": c.session, "result": result})}
}

func (rl *relay) resolveWindowRead(c *command) pageVerdict {
	msg, call, target := rl.g.beginWindowRead(c)
	if call == nil {
		return rl.g.afterWindowRead(c, "", message{}, false)
	}
	defer rl.g.cancel(call)
	ctx, cancel := context.WithTimeout(context.Background(), HistoryTimeout)
	defer cancel()
	if err := rl.conn.Write(ctx, websocket.MessageText, msg); err != nil {
		return rl.g.afterWindowRead(c, target, message{}, false)
	}
	select {
	case m := <-call.ch:
		return rl.g.afterWindowRead(c, target, m, m.Error == nil)
	case <-ctx.Done():
	case <-rl.s.Done():
	}
	return rl.g.afterWindowRead(c, target, message{}, false)
}
