package cdp

import (
	"bytes"
	"encoding/json"

	"github.com/ai-ecoverse/slicc-cli/internal/protect"
)

const (
	maxWindowSide    = 10000000
	maxWindowPending = 4096
	maxPublished     = 4096
)

var browserControlMethods = map[string]bool{
	"Browser.close":           true,
	"Browser.setContentsSize": true,
}

var windowReadMethods = map[string]bool{
	"Browser.getWindowForTarget": true,
	"Browser.getWindowBounds":    true,
	"Browser.setWindowBounds":    true,
}

var windowStates = map[string]bool{"normal": true, "minimized": true, "maximized": true, "fullscreen": true}

func (g *guard) browserControlRuleLocked(c *command) string {
	if browserControlMethods[c.method] || windowReadMethods[c.method] && (c.session == "" || g.browserSessions[c.session]) {
		return protect.SurfaceReason()
	}
	return ""
}

func (g *guard) windowReadRule(c *command) string {
	if _, ok := g.ownWindowTargetLocked(c, g.windowBound[callKey{c.session, c.id}]); !ok {
		return protect.SurfaceReason()
	}
	return ""
}

func (g *guard) notePublished(data []byte) {
	if !bytes.Contains(data, []byte(`"Target.attachedToTarget"`)) && !bytes.Contains(data, []byte(`"result":{"sessionId":"`)) {
		return
	}
	var m struct {
		Method string `json:"method"`
		Params struct {
			SessionID string `json:"sessionId"`
		} `json:"params"`
		Result struct {
			SessionID string `json:"sessionId"`
		} `json:"result"`
	}
	if json.Unmarshal(data, &m) != nil {
		return
	}
	id := m.Result.SessionID
	if m.Method == "Target.attachedToTarget" {
		id = m.Params.SessionID
	}
	if id == "" {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	s := g.sessions[id]
	if s == nil {
		return
	}
	if g.published == nil {
		g.published = map[string]*session{}
	}
	if len(g.published) >= maxPublished {
		for k, v := range g.published {
			if g.sessions[k] != v {
				delete(g.published, k)
			}
		}
	}
	if len(g.published) < maxPublished || g.published[id] != nil {
		g.published[id] = s
	}
}

func (g *guard) bindWindowCall(data []byte) {
	if !bytes.Contains(data, []byte("Window")) {
		return
	}
	c, _, ok := parseCommand(data)
	if !ok || !windowReadMethods[c.method] || c.id >= relayIDBase {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	k := callKey{c.session, c.id}
	if g.windowBound == nil {
		g.windowBound = map[callKey]*session{}
	}
	if _, twice := g.windowBound[k]; twice || len(g.windowBound) >= maxWindowPending {
		g.windowBound[k] = nil
		return
	}
	s := g.sessions[c.session]
	if s == nil || g.published[c.session] != s {
		s = nil
	}
	g.windowBound[k] = s
}

func (g *guard) releaseWindowBindingLocked(c *command) {
	if c != nil && windowReadMethods[c.method] {
		delete(g.windowBound, callKey{c.session, c.id})
	}
}

func (g *guard) livePageTargetLocked(id string, bound *session) (*session, *target, bool) {
	if id == "" || bound == nil || g.browserSessions[id] || g.sessionRefusedLocked(id) {
		return nil, nil, false
	}
	s := g.sessions[id]
	if s == nil || s != bound || g.published[id] != s || s.refused {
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

func (g *guard) ownWindowTargetLocked(c *command, bound *session) (*session, bool) {
	s, t, ok := g.livePageTargetLocked(c.session, bound)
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

func plainInteger(raw any) (int64, bool) {
	n, ok := raw.(json.Number)
	if !ok {
		return 0, false
	}
	v, err := n.Int64()
	if err != nil || n.String() != itoa(v) {
		return 0, false
	}
	return v, true
}

func windowIDParam(params map[string]any) (int64, bool) {
	v, ok := plainInteger(params["windowId"])
	return v, ok && v > 0
}

func windowSide(raw any) (int64, bool) {
	v, ok := plainInteger(raw)
	return v, ok && v > 0 && v <= maxWindowSide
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

func lookedUpWindow(raw json.RawMessage) (int64, map[string]any, bool) {
	snap, ok := decodeObject(raw)
	if !ok || len(snap) != 2 {
		return 0, nil, false
	}
	window, ok := windowIDParam(snap)
	b, isObject := snap["bounds"].(map[string]any)
	if !ok || !isObject || len(b) != 5 {
		return 0, nil, false
	}
	bounds := map[string]any{}
	for _, key := range []string{"left", "top"} {
		v, ok := plainInteger(b[key])
		if !ok || v < -maxWindowSide || v > maxWindowSide {
			return 0, nil, false
		}
		bounds[key] = v
	}
	for _, key := range []string{"width", "height"} {
		v, ok := windowSide(b[key])
		if !ok {
			return 0, nil, false
		}
		bounds[key] = v
	}
	state, ok := b["windowState"].(string)
	if !ok || !windowStates[state] {
		return 0, nil, false
	}
	bounds["windowState"] = state
	return window, bounds, true
}

func (g *guard) windowRefusalLocked(c *command) []byte {
	g.logf("cdp: refused %s: %s", c.method, protect.SurfaceReason())
	return refusal(c.id, c.session, protect.SurfaceReason())
}

func (g *guard) startWindowLookupLocked(c *command) pageVerdict {
	k := callKey{c.session, c.id}
	s, ok := g.ownWindowTargetLocked(c, g.windowBound[k])
	if !ok || len(g.windowWork) >= maxWindowPending {
		return pageVerdict{reply: g.windowRefusalLocked(c)}
	}
	if g.windowWork == nil {
		g.windowWork = map[callKey]bool{}
	}
	g.windowWork[k] = true
	lookup := g.callbackLocked(g.relaySession, "Browser.getWindowForTarget", map[string]any{"targetId": s.target}, func(m message) [][]byte {
		delete(g.windowWork, k)
		reply, send := g.finishWindowLocked(c, s, m)
		if reply != nil {
			g.pendingPage = append(g.pendingPage, reply)
		}
		return send
	})
	return pageVerdict{send: [][]byte{lookup}}
}

func (g *guard) finishWindowLocked(c *command, bound *session, m message) ([]byte, [][]byte) {
	if m.Error != nil {
		return g.windowRefusalLocked(c), nil
	}
	if s, ok := g.ownWindowTargetLocked(c, bound); !ok || s != bound {
		return g.windowRefusalLocked(c), nil
	}
	k := callKey{c.session, c.id}
	if g.windowBound == nil {
		g.windowBound = map[callKey]*session{}
	}
	g.windowBound[k] = bound
	reason := g.checkLocked(c)
	delete(g.windowBound, k)
	if reason != "" {
		if reason == missingSessionMessage {
			return missingSession(c.id, c.session), nil
		}
		g.logf("cdp: refused %s: %s", c.method, reason)
		return refusal(c.id, c.session, reason), nil
	}
	if g.framesGateLocked(c.session) != nil || g.docConfirmWaitLocked(c.session) != nil {
		return g.windowRefusalLocked(c), nil
	}
	window, bounds, ok := lookedUpWindow(m.Result)
	if !ok {
		return g.windowRefusalLocked(c), nil
	}
	if c.method != "Browser.getWindowForTarget" {
		if want, _ := windowIDParam(c.params); want != window {
			return g.windowRefusalLocked(c), nil
		}
	}
	switch c.method {
	case "Browser.getWindowForTarget":
		return encode(map[string]any{"id": c.id, "sessionId": c.session, "result": map[string]any{"windowId": window, "bounds": bounds}}), nil
	case "Browser.getWindowBounds":
		return encode(map[string]any{"id": c.id, "sessionId": c.session, "result": map[string]any{"bounds": bounds}}), nil
	case "Browser.setWindowBounds":
		width, height, _ := sizeOnlyBounds(c.params["bounds"])
		resize := &command{id: c.id, method: c.method, session: c.session, params: map[string]any{
			"windowId": window,
			"bounds":   map[string]any{"width": width, "height": height},
		}}
		v := g.admitBrowserCommandLocked(resize)
		return nil, append(v.send, v.forward)
	}
	return g.windowRefusalLocked(c), nil
}
