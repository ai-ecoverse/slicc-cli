package cdp

import (
	"bytes"
	"encoding/json"
	"strings"
	"time"
	"weak"

	"github.com/ai-ecoverse/slicc-cli/internal/protect"
)

const (
	maxWindowSide    = 10000000
	maxWindowPending = 4096
)

var browserControlMethods = commandSet(
	"Browser.close", "Browser.setContentsSize", "Browser.crash", "Browser.crashGpuProcess", "Browser.executeBrowserCommand", "Browser.setDockTile",
	"Browser.getBrowserCommandLine", "Browser.getHistograms", "Browser.getHistogram",
	"SystemInfo.getInfo", "SystemInfo.getProcessInfo",
	"Security.setIgnoreCertificateErrors", "Security.setOverrideCertificateErrors",
	"PWA.changeAppUserSettings", "PWA.install", "PWA.launch", "PWA.launchFilesInApp", "PWA.openCurrentPageInApp", "PWA.uninstall",
	"Target.setRemoteLocations",
	"Memory.setPressureNotificationsSuppressed", "Memory.simulatePressureNotification", "Memory.forciblyPurgeJavaScriptMemory",
	"Memory.prepareForLeakDetection", "Memory.getDOMCountersForLeakDetection",
	"Memory.startSampling", "Memory.stopSampling", "Memory.getBrowserSamplingProfile", "Memory.getSamplingProfile", "Memory.getAllTimeSamplingProfile",
	"Tracing.requestMemoryDump",
)

func browserControlMethod(method string) bool {
	return browserControlMethods[method] || strings.HasPrefix(method, "Tethering.") || strings.HasPrefix(method, "Extensions.")
}

var windowReadMethods = map[string]bool{
	"Browser.getWindowForTarget": true,
	"Browser.getWindowBounds":    true,
	"Browser.setWindowBounds":    true,
}

var windowStates = map[string]bool{"normal": true, "minimized": true, "maximized": true, "fullscreen": true}

func (g *guard) browserControlRuleLocked(c *command) string {
	if browserControlMethod(c.method) || windowReadMethods[c.method] && (c.session == "" || g.browserSessions[c.session]) {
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

type publicationWrite struct {
	page      *session
	target    string
	ready     chan struct{}
	published bool
}

type attachmentPublication struct {
	writing      *publicationWrite
	event, reply weak.Pointer[byte]
	target       string
}

func (s *session) issueAnnouncement(data []byte, reply bool) {
	if s == nil || s.typ != "page" || len(data) == 0 {
		return
	}
	if reply {
		s.publication.reply = weak.Make(&data[0])
	} else {
		s.publication.event = weak.Make(&data[0])
	}
}

func (g *guard) beginPublication(original, delivered []byte) *publicationWrite {
	if !bytes.Contains(original, []byte("Target.attachedToTarget")) && !bytes.Contains(original, []byte(`"result":{"sessionId":`)) {
		return nil
	}
	var m struct {
		ID                *int64
		Method, SessionID string
		Params            struct {
			SessionID  string
			TargetInfo targetInfo
		}
		Result struct{ SessionID string }
	}
	if json.Unmarshal(delivered, &m) != nil {
		return nil
	}
	reply := m.ID != nil && m.Method == ""
	sid := m.Result.SessionID
	if !reply {
		if m.Method != "Target.attachedToTarget" {
			return nil
		}
		sid = m.Params.SessionID
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	s := g.sessions[sid]
	if s == nil || s.typ != "page" || s.parent != m.SessionID || s.publishedPage() {
		return nil
	}
	p := &s.publication
	issued := weak.Make(&original[0])
	if reply && p.reply == issued || !reply && p.event == issued && s.target == m.Params.TargetInfo.TargetID && m.Params.TargetInfo.Type == "page" {
		w := &publicationWrite{page: s, target: s.target, ready: make(chan struct{})}
		p.writing = w
		return w
	}
	return nil
}

func (g *guard) finishPublication(w *publicationWrite, written bool) {
	if w == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	s := w.page
	if s.publication.writing == w {
		s.publication.writing = nil
		if written && g.sessions[s.id] == s && s.target == w.target && s.typ == "page" {
			s.publication.target = w.target
			s.publication.event, s.publication.reply = weak.Pointer[byte]{}, weak.Pointer[byte]{}
			w.published = true
		}
	}
	close(w.ready)
}

func (s *session) publishedPage() bool {
	return s != nil && s.typ == "page" && s.target != "" && s.publication.target == s.target
}

func (g *guard) bindWindowCall(c *command) {
	if c == nil || !windowReadMethods[c.method] {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if s := g.sessions[c.session]; s.publishedPage() {
		c.windowPage = s
	} else if s != nil && s.publication.writing != nil {
		c.windowPage, c.windowWrite = s, s.publication.writing
	}
}

func (g *guard) livePageTargetLocked(id string, bound *session) (*session, *target, bool) {
	if id == "" || bound == nil || g.browserSessions[id] || g.sessionRefusedLocked(id) {
		return nil, nil, false
	}
	s := g.sessions[id]
	if s != bound || !s.publishedPage() || s.refused {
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
	if w := c.windowWrite; w != nil && !w.published {
		return nil, false
	}
	s, t, ok := g.livePageTargetLocked(c.session, c.windowPage)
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

type windowLookup struct {
	command  *command
	private  callKey
	timer    *time.Timer
	deadline time.Time
}
type windowAnswer struct {
	lookup *windowLookup
	result message
}

func (g *guard) startWindowLookupLocked(c *command) pageVerdict {
	s, ok := g.ownWindowTargetLocked(c)
	if !ok || len(g.windowWork) >= maxWindowPending || g.relaySession == "" {
		return pageVerdict{reply: g.windowRefusalLocked(c)}
	}
	if g.windowWork == nil {
		g.windowWork = map[callKey]*windowLookup{}
	}
	msg, call := g.newCallLocked(g.relaySession, "Browser.getWindowForTarget", map[string]any{"targetId": s.target}, false)
	w := &windowLookup{command: c, private: callKey{g.relaySession, g.nextID}, deadline: time.Now().Add(HistoryTimeout)}
	call.window = w
	g.windowWork[callKey{c.session, c.id}] = w
	w.timer = time.AfterFunc(time.Until(w.deadline), func() { g.expireWindow(w) })
	return pageVerdict{send: [][]byte{msg}}
}
func (g *guard) endWindowLocked(w *windowLookup) bool {
	k := callKey{w.command.session, w.command.id}
	if g.windowWork[k] != w {
		return false
	}
	delete(g.windowWork, k)
	delete(g.relayCalls, w.private)
	w.timer.Stop()
	return true
}
func (g *guard) expireWindow(w *windowLookup) {
	g.deliveryMu.Lock()
	defer g.deliveryMu.Unlock()
	g.mu.Lock()
	if !g.endWindowLocked(w) {
		g.mu.Unlock()
		return
	}
	reply := g.windowRefusalLocked(w.command)
	flush := g.flushAsync
	g.mu.Unlock()
	if flush != nil {
		flush(nil, [][]byte{reply})
	}
}
func (rl *relay) deliverWindow(a *windowAnswer) bool {
	v := rl.g.windowVerdict(a)
	if v.forward != nil {
		if err := rl.forward(a.lookup.command.id, v.forward); err != nil {
			rl.kill("ECONNRESET: browser socket closed")
			return false
		}
	} else if v.reply != nil {
		if err := rl.writePage(v.reply); err != nil {
			_ = rl.conn.CloseNow()
			return false
		}
	}
	return true
}
func (g *guard) windowVerdict(a *windowAnswer) pageVerdict {
	g.mu.Lock()
	defer g.mu.Unlock()
	w := a.lookup
	if !g.endWindowLocked(w) {
		return pageVerdict{}
	}
	c := w.command
	if time.Now().After(w.deadline) || a.result.Error != nil {
		return pageVerdict{reply: g.windowRefusalLocked(c)}
	}
	if reason := g.checkLocked(c); reason != "" {
		return pageVerdict{reply: refusal(c.id, c.session, reason)}
	}
	if g.framesGateLocked(c.session) != nil || g.docConfirmWaitLocked(c.session) != nil {
		return pageVerdict{reply: g.windowRefusalLocked(c)}
	}
	window, bounds, ok := lookedUpWindow(a.result.Result)
	if !ok {
		return pageVerdict{reply: g.windowRefusalLocked(c)}
	}
	result := map[string]any{"bounds": bounds}
	if c.method == "Browser.getWindowForTarget" {
		result["windowId"] = window
	} else if want, _ := windowIDParam(c.params); want != window {
		return pageVerdict{reply: g.windowRefusalLocked(c)}
	}
	if c.method == "Browser.setWindowBounds" {
		width, height, _ := sizeOnlyBounds(c.params["bounds"])
		resize := &command{id: c.id, method: c.method, session: c.session, params: map[string]any{"windowId": window, "bounds": map[string]any{"width": width, "height": height}}}
		return g.admitBrowserCommandLocked(resize)
	}
	return pageVerdict{reply: encode(map[string]any{"id": c.id, "sessionId": c.session, "result": result})}
}
