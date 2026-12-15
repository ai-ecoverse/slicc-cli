package cdp

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/link"
	"github.com/ai-ecoverse/slicc-cli/internal/protect"
	"github.com/coder/websocket"
)

type debuggerLifetime int

const (
	debuggerUnknown debuggerLifetime = iota
	debuggerPersistent
	debuggerDocument
	debuggerCleanup
	debuggerControl
)

var debuggerLifetimes = map[string]debuggerLifetime{
	"Debugger.enable":                       debuggerPersistent,
	"Debugger.setInstrumentationBreakpoint": debuggerPersistent,
	protect.ScriptSource:                    debuggerDocument,
	"Debugger.setSkipAllPauses":             debuggerPersistent,
	"Debugger.setBreakpointsActive":         debuggerPersistent,
	"Debugger.evaluateOnCallFrame":          debuggerDocument,
	"Debugger.disable":                      debuggerCleanup,
	"Debugger.removeBreakpoint":             debuggerCleanup,
	"Debugger.resume":                       debuggerControl,
}

const refusedDebugger = "debugger methods other than enable, disable, setInstrumentationBreakpoint, removeBreakpoint and resume could read or run code in seven's pages or an extension's world, so the guard doesn't allow them"

const debuggerReadLimit = 2 * time.Second
const debuggerPauseLimit = 5 * time.Second
const debuggerBytesLimit = 64 << 20

func debuggerBudgetFromEnv() int {
	bytes, err := strconv.Atoi(strings.TrimSpace(os.Getenv("SLICC_CDP_DEBUGGER_BYTES")))
	if err != nil || bytes <= 0 {
		return debuggerBytesLimit
	}
	return min(bytes, debuggerBytesLimit)
}

type debuggerScript struct {
	receipt     *scriptReceipt
	reservation *link.Reservation
	context     int64
	unique      string
	data        []byte
}

type debuggerScriptInfo struct {
	reservation *link.Reservation
	context     int64
	evaluate    bool
}

type debuggerState struct {
	owner             string
	target            string
	generation        uint64
	revocation        uint64
	enabled           bool
	full              bool
	scripts           map[string]debuggerScript
	scriptInfo        map[string]debuggerScriptInfo
	publishedContexts map[int64]string
	breakpoints       map[string]bool
	pause             *debuggerPause
	resuming          *debuggerPause
}

type debuggerPause struct {
	reservation     *link.Reservation
	cancel          context.CancelFunc
	document        string
	state           *debuggerState
	generation      uint64
	deadline        time.Time
	instrumentation bool
	verifying       bool
	published       bool
	data            []byte
	frames          map[string]bool
	scripts         map[string]bool
	contexts        map[int64]string
}

type debuggerReply struct {
	script     string
	receipt    *scriptReceipt
	state      *debuggerState
	method     string
	generation uint64
	revocation uint64
}

func debuggerDomain(method string) bool {
	return strings.HasPrefix(method, "Debugger.") || strings.HasPrefix(method, "DOMDebugger.") || strings.HasPrefix(method, "EventBreakpoints.")
}

func (g *guard) debuggerAdmissionLocked(c *command) string {
	t := g.sessionTargetLocked(c.session)
	if t == nil || t.gone || !navTypes[t.typ] || g.targetLoadedLocked(t) || g.lockedContentEventsLocked(c.session) {
		return refusedTarget
	}
	if reason := g.frameContentCheckLocked(&command{method: "Page.getFrameTree", params: map[string]any{}}, t.id); reason != "" {
		return reason
	}
	if w := g.worlds[t.id]; w != nil && (w.full || len(w.contexts) != 0) {
		return refusedWorld
	}
	return g.navCheckLocked(c.session)
}

func pauseSetting(c *command) bool {
	return c.method == "Debugger.setSkipAllPauses" && c.params["skip"] == true || c.method == "Debugger.setBreakpointsActive" && c.params["active"] == false
}

func (g *guard) debuggerCheckLocked(c *command) string {
	if !debuggerDomain(c.method) {
		return ""
	}
	class := debuggerLifetimes[c.method]
	s := g.debuggers[c.session]
	if c.method == protect.ScriptSource {
		id := c.str("scriptId")
		if len(c.params) != 1 || s == nil || !g.currentScriptLocked(s, id, s.scripts[id].receipt) {
			return refusedDebugger
		}
		return ""
	}
	if class == debuggerUnknown || class == debuggerDocument {
		return refusedDebugger
	}
	if reason := g.debuggerAdmissionLocked(c); reason != "" {
		return reason
	}
	if s != nil && s.full {
		return refusedTarget
	}
	return g.debuggerOwnerCheckLocked(c, s, class)
}

func (g *guard) debuggerOwnerCheckLocked(c *command, s *debuggerState, class debuggerLifetime) string {
	if c.method == "Debugger.enable" {
		for owner, other := range g.debuggers {
			if owner != c.session && other.target == g.sessions[c.session].target {
				return refusedTarget
			}
		}
		return ""
	}
	if c.method == "Debugger.setSkipAllPauses" || c.method == "Debugger.setBreakpointsActive" {
		if s == nil || len(c.params) != 1 || !pauseSetting(c) {
			return refusedDebugger
		}
		return ""
	}
	if s == nil || !s.enabled || s.generation != g.targets[s.target].documentRevision || s.full {
		return refusedTarget
	}
	if class == debuggerControl {
		p := s.pause
		if p == nil || !p.published || !g.debuggerContextsLocked(s, p) || p.generation != s.generation || !time.Now().Before(p.deadline) {
			return refusedTarget
		}
	}
	if c.method == "Debugger.removeBreakpoint" && !s.breakpoints[c.str("breakpointId")] {
		return refusedTarget
	}
	return ""
}

func (g *guard) noteDebuggerLocked(k callKey, c *command) {
	if !debuggerDomain(c.method) {
		return
	}
	s := g.debuggers[c.session]
	if s == nil {
		t := g.sessionTargetLocked(c.session)
		s = &debuggerState{owner: c.session, target: t.id, generation: t.documentRevision, scripts: map[string]debuggerScript{}, scriptInfo: map[string]debuggerScriptInfo{}, publishedContexts: map[int64]string{}, breakpoints: map[string]bool{}}
		g.debuggers[c.session] = s
	}
	r := debuggerReply{state: s, method: c.method, generation: s.generation, revocation: s.revocation}
	if c.method == protect.ScriptSource {
		r.script = c.str("scriptId")
		r.receipt = s.scripts[r.script].receipt
	}
	g.debuggerReplies[k] = r
	if c.method == "Debugger.resume" {
		g.releaseDebuggerPauseLocked(s.resuming)
		g.releaseDebuggerPauseLocked(s.pause)
		s.resuming = s.pause
		s.pause = nil
	}
	if c.method == "Debugger.removeBreakpoint" {
		delete(s.breakpoints, c.str("breakpointId"))
	}
}

func (g *guard) debuggerReplyLocked(k callKey, m *message) bool {
	r, ok := g.debuggerReplies[k]
	delete(g.debuggerReplies, k)
	if !ok {
		return true
	}
	s := r.state
	if g.debuggers[s.owner] != s || s.revocation != r.revocation || (s.generation != r.generation && debuggerLifetimes[r.method] != debuggerPersistent) {
		return false
	}
	switch r.method {
	case protect.ScriptSource:
		return s.scripts[r.script].receipt == r.receipt && g.currentScriptLocked(s, r.script, r.receipt)
	case "Debugger.enable":
		s.enabled = m.Error == nil
		if !s.enabled {
			g.dropDebuggerLocked(s)
		}
	case "Debugger.disable":
		g.dropDebuggerLocked(s)
	case "Debugger.setInstrumentationBreakpoint":
		var result struct {
			BreakpointID string `json:"breakpointId"`
		}
		if m.Error == nil && json.Unmarshal(m.Result, &result) == nil && result.BreakpointID != "" {
			s.breakpoints[result.BreakpointID] = true
		}
	}
	return true
}

func (g *guard) debuggerEventLocked(m *message, data []byte) (browserVerdict, bool) {
	if nt := g.navSessions[m.SessionID]; nt != nil && m.SessionID != "" {
		if !strings.HasPrefix(m.Method, "Debugger.") {
			return browserVerdict{}, false
		}
		return browserVerdict{send: g.startupNavEventLocked(nt, m)}, true
	}
	switch m.Method {
	case "Debugger.paused":
		return g.holdDebuggerLocked(m, data), true
	case "Debugger.scriptParsed", "Debugger.scriptFailedToParse":
		return g.debuggerScriptLocked(m, data), true
	case "Debugger.resumed":
		return g.debuggerResumedLocked(m, data), true
	}
	return browserVerdict{}, strings.HasPrefix(m.Method, "Debugger.")
}

func (g *guard) clearDebuggerScriptsLocked(s *debuggerState) {
	for id, info := range s.scriptInfo {
		info.reservation.Release()
		g.debuggerBytes -= len(id)
	}
	for _, script := range s.scripts {
		script.reservation.Release()
		g.debuggerBytes -= len(script.data)
	}
	clear(s.scriptInfo)
	clear(s.scripts)
}

func (g *guard) releaseDebuggerPauseLocked(p *debuggerPause) {
	if p != nil {
		if p.cancel != nil {
			p.cancel()
		}
		g.debuggerBytes -= len(p.data)
		p.data = nil
		p.reservation.Release()
		p.reservation = nil
	}
}

func (g *guard) dropDebuggerLocked(s *debuggerState) {
	g.clearDebuggerScriptsLocked(s)
	g.releaseDebuggerPauseLocked(s.pause)
	g.releaseDebuggerPauseLocked(s.resuming)
	delete(g.debuggers, s.owner)
}

func (g *guard) fullDebuggerLocked(s *debuggerState) [][]byte {
	s.full = true
	g.clearDebuggerScriptsLocked(s)
	if s.pause == nil {
		return nil
	}
	resume := g.resumeDebuggerLocked(s)
	s.resuming = nil
	return [][]byte{resume}
}

func (g *guard) keepDebuggerScriptLocked(s *debuggerState, session, id string, withheld bool) bool {
	if !withheld {
		return g.debuggerAdmissionLocked(&command{session: session}) == ""
	}
	if old, ok := s.scripts[id]; ok {
		old.reservation.Release()
		g.debuggerBytes -= len(old.data)
		delete(s.scripts, id)
	}
	return false
}

type parsedScript struct {
	ScriptID     string  `json:"scriptId"`
	Context      int64   `json:"executionContextId"`
	URL          *string `json:"url"`
	EmbedderName *string `json:"embedderName"`
	Hash         string  `json:"hash"`
}

func (p parsedScript) evaluation() bool {
	return p.URL != nil && *p.URL == "" && p.EmbedderName != nil && *p.EmbedderName == ""
}

func (g *guard) withheldScriptLocked(m *message) bool {
	redirected := g.noteScriptLocked(m)
	var p parsedScript
	return redirected || json.Unmarshal(m.Params, &p) == nil && g.startupPrivateLocked(p.Hash)
}

func (g *guard) debuggerScriptLocked(m *message, data []byte) browserVerdict {
	redirected := g.withheldScriptLocked(m)
	s := g.debuggers[m.SessionID]
	if s == nil || s.full {
		return browserVerdict{}
	}
	var p parsedScript
	if json.Unmarshal(m.Params, &p) != nil || p.ScriptID == "" || p.Context == 0 || (p.URL != nil && *p.URL != "" && g.o.Loaded(*p.URL)) || len(s.scriptInfo) >= maxWorlds || len(data) > 1<<20 {
		return browserVerdict{send: g.fullDebuggerLocked(s)}
	}
	if old := s.scripts[p.ScriptID]; old.receipt != nil {
		old.receipt = nil
		s.scripts[p.ScriptID] = old
	}
	keep := g.keepDebuggerScriptLocked(s, m.SessionID, p.ScriptID, redirected)
	added := 0
	if _, known := s.scriptInfo[p.ScriptID]; !known {
		added += len(p.ScriptID)
	}
	if keep {
		added += len(data) - len(s.scripts[p.ScriptID].data)
	}
	if added > g.debuggerLimit-g.debuggerBytes {
		return browserVerdict{send: g.fullDebuggerLocked(s)}
	}
	idReservation := s.scriptInfo[p.ScriptID].reservation
	id := p.ScriptID
	if _, known := s.scriptInfo[id]; !known {
		var ok bool
		idReservation, ok = g.holdBytes(len(id))
		if !ok {
			return browserVerdict{}
		}
		id = strings.Clone(id)
	}
	var reservation *link.Reservation
	if keep {
		var ok bool
		reservation, ok = g.holdBytes(len(data))
		if !ok {
			if _, known := s.scriptInfo[id]; !known {
				idReservation.Release()
			}
			return browserVerdict{}
		}
	}
	g.debuggerBytes += added
	s.scriptInfo[id] = debuggerScriptInfo{reservation: idReservation, context: p.Context, evaluate: p.evaluation()}
	if !keep {
		return browserVerdict{}
	}
	unique := ""
	if shown := g.shown[s.target]; shown != nil && shown.contexts[p.Context] != nil {
		unique = shown.contexts[p.Context].unique
	}
	copyData := make([]byte, len(data))
	copy(copyData, data)
	s.scripts[id].reservation.Release()
	receipt := g.verifyScriptLocked(s, id, p.Context, p.URL, p.EmbedderName, m.Params)
	s.scripts[id] = debuggerScript{receipt: receipt, reservation: reservation, context: p.Context, unique: unique, data: copyData}
	if receipt != nil && len(s.breakpoints) == 0 {
		return publicScriptEvent(m)
	}
	return browserVerdict{}
}

func (g *guard) resumeDebuggerLocked(s *debuggerState) []byte {
	g.releaseDebuggerPauseLocked(s.resuming)
	g.releaseDebuggerPauseLocked(s.pause)
	s.resuming = nil
	t := g.targets[s.target]
	if s.pause != nil && s.pause.published && t != nil && s.generation == t.documentRevision && g.debuggerContextsLocked(s, s.pause) && g.debuggerAdmissionLocked(&command{session: s.owner}) == "" {
		s.resuming = s.pause
	}
	s.pause = nil
	msg, _ := g.newCallLocked(s.owner, "Debugger.resume", nil, false)
	return msg
}

func (g *guard) debuggerResumedLocked(m *message, data []byte) browserVerdict {
	s := g.debuggers[m.SessionID]
	if s == nil || s.resuming == nil {
		return browserVerdict{}
	}
	p := s.resuming
	s.resuming = nil
	if p.published && p.generation == s.generation && g.debuggerContextsLocked(s, p) && g.debuggerAdmissionLocked(&command{session: s.owner}) == "" {
		return browserVerdict{forward: data}
	}
	return browserVerdict{}
}

func (g *guard) privateDebuggerInstrumentationLocked(s *debuggerState, id string) bool {
	info, ok := s.scriptInfo[id]
	if !ok {
		return false
	}
	if info.evaluate {
		return true
	}
	shown := g.shown[s.target]
	if shown == nil {
		return false
	}
	context := shown.contexts[info.context]
	return context != nil && context.unique != "" && context.defaultWorld && context.frame == s.target && s.publishedContexts[info.context] == context.unique
}

func (g *guard) holdDebuggerLocked(m *message, data []byte) browserVerdict {
	s := g.debuggers[m.SessionID]
	if s == nil {
		msg, _ := g.newCallLocked(m.SessionID, "Debugger.resume", nil, false)
		return browserVerdict{send: [][]byte{msg}}
	}
	if !s.enabled || s.full || len(data) > 1<<20 || g.sessionRefusedLocked(m.SessionID) || g.debuggerAdmissionLocked(&command{session: m.SessionID}) != "" {
		return browserVerdict{send: [][]byte{g.resumeDebuggerLocked(s)}}
	}
	var event struct {
		Reason string `json:"reason"`
		Data   struct {
			ScriptID string `json:"scriptId"`
		} `json:"data"`
		CallFrames []struct {
			Location struct {
				ScriptID string `json:"scriptId"`
			} `json:"location"`
		} `json:"callFrames"`
	}
	if json.Unmarshal(m.Params, &event) != nil {
		return browserVerdict{send: [][]byte{g.resumeDebuggerLocked(s)}}
	}
	if event.Reason == "instrumentation" {
		script := event.Data.ScriptID
		if script == "" && len(event.CallFrames) != 0 {
			script = event.CallFrames[0].Location.ScriptID
		}
		if g.privateDebuggerInstrumentationLocked(s, script) {
			resume := g.resumeDebuggerLocked(s)
			s.resuming = nil
			return browserVerdict{send: [][]byte{resume}}
		}
	}
	p := s.pause
	if p == nil {
		p = &debuggerPause{state: s, generation: s.generation, deadline: time.Now().Add(debuggerPauseLimit)}
		s.pause = p
	}
	if p.published || p.verifying || p.generation != s.generation || !time.Now().Before(p.deadline) {
		return browserVerdict{send: [][]byte{g.resumeDebuggerLocked(s)}}
	}
	if event.Reason == "instrumentation" {
		if p.instrumentation || len(s.breakpoints) == 0 {
			return browserVerdict{send: [][]byte{g.resumeDebuggerLocked(s)}}
		}
		p.instrumentation = true
		msg := g.callbackLocked(s.owner, "Debugger.pause", nil, func(answer message) [][]byte {
			if s.pause != p || p.generation != s.generation {
				return nil
			}
			if answer.Error != nil || !time.Now().Before(p.deadline) || g.debuggerAdmissionLocked(&command{session: s.owner}) != "" {
				return [][]byte{g.resumeDebuggerLocked(s)}
			}
			resume, _ := g.newCallLocked(s.owner, "Debugger.resume", nil, false)
			return [][]byte{resume}
		})
		return browserVerdict{send: [][]byte{msg}, debuggerDeadlines: []*debuggerPause{p}}
	}
	return g.holdDebuggerDataLocked(p, data)
}

func (g *guard) holdDebuggerDataLocked(p *debuggerPause, data []byte) browserVerdict {
	if len(data) > g.debuggerLimit-g.debuggerBytes {
		return browserVerdict{send: g.fullDebuggerLocked(p.state)}
	}
	reservation, ok := g.holdBytes(len(data))
	if !ok {
		return browserVerdict{}
	}
	p.verifying = true
	g.debuggerBytes += len(data)
	p.reservation = reservation
	p.data = make([]byte, len(data))
	copy(p.data, data)
	return browserVerdict{debuggerReads: []*debuggerPause{p}, debuggerDeadlines: []*debuggerPause{p}}
}

func (g *guard) debuggerTreeLocked(s *debuggerState, m message) bool {
	if m.Error != nil || g.debuggerAdmissionLocked(&command{session: s.owner}) != "" || g.sessionRefusedLocked(s.owner) {
		return false
	}
	var result struct {
		FrameTree map[string]any `json:"frameTree"`
	}
	if json.Unmarshal(m.Result, &result) != nil {
		return false
	}
	frame, _ := result.FrameTree["frame"].(map[string]any)
	t := g.targets[s.target]
	if frame["id"] != s.target || frame["loaderId"] != t.document || t.document == "" || t.documentRevision != s.generation {
		return false
	}
	pending := []map[string]any{result.FrameTree}
	for len(pending) != 0 {
		node := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		f, _ := node["frame"].(map[string]any)
		url, _ := f["url"].(string)
		origin, _ := f["securityOrigin"].(string)
		unreachable, _ := f["unreachableUrl"].(string)
		if (protect.Scheme(url) != "http" && protect.Scheme(url) != "https") || (protect.Scheme(origin) != "http" && protect.Scheme(origin) != "https") || g.o.Loaded(url) || g.o.Loaded(origin) || unreachable != "" {
			return false
		}
		children, _ := node["childFrames"].([]any)
		for _, child := range children {
			if child, ok := child.(map[string]any); ok {
				pending = append(pending, child)
			} else {
				return false
			}
		}
	}
	return true
}

func (g *guard) debuggerContextsLocked(s *debuggerState, p *debuggerPause) bool {
	shown := g.shown[s.target]
	if shown == nil || shown.full || len(p.contexts) == 0 {
		return false
	}
	for id, unique := range p.contexts {
		context := shown.contexts[id]
		if unique == "" || context == nil || context.unique != unique || !context.defaultWorld || context.frame != s.target {
			return false
		}
	}
	return true
}

func (g *guard) debuggerIDsLocked(s *debuggerState, p *debuggerPause, root any) bool {
	pending := []any{root}
	for len(pending) != 0 {
		value := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		switch object := value.(type) {
		case map[string]any:
			for key, value := range object {
				id, _ := value.(string)
				switch {
				case key == "scriptId":
					script, ok := s.scripts[id]
					context := g.shown[s.target].contexts[script.context]
					if !ok || context == nil || script.unique == "" || context.unique != script.unique || !context.defaultWorld || context.frame != s.target {
						return false
					}
					p.scripts[id] = true
					p.contexts[script.context] = script.unique
				case key == "callFrameId":
					if !p.frames[id] {
						return false
					}
				case key == "objectId" || strings.HasSuffix(key, "ObjectId"):
					id, ok := remoteContext(id)
					context := g.shown[s.target].contexts[id]
					if !ok || context == nil || p.contexts[id] == "" || p.contexts[id] != context.unique || !context.defaultWorld || context.frame != s.target {
						return false
					}
				}
				pending = append(pending, value)
			}
		case []any:
			pending = append(pending, object...)
		}
	}
	return true
}

func (g *guard) publishDebugger(p *debuggerPause, m message) browserVerdict {
	g.mu.Lock()
	defer g.mu.Unlock()
	s := p.state
	if g.debuggers[s.owner] != s || s.pause != p {
		return browserVerdict{}
	}
	if p.generation != s.generation || !time.Now().Before(p.deadline) || !g.debuggerTreeLocked(s, m) {
		return browserVerdict{send: [][]byte{g.resumeDebuggerLocked(s)}}
	}
	var event struct {
		Params struct {
			CallFrames []struct {
				ID       string `json:"callFrameId"`
				Location struct {
					Script string `json:"scriptId"`
				} `json:"location"`
			} `json:"callFrames"`
		} `json:"params"`
	}
	shown := g.shown[s.target]
	if json.Unmarshal(p.data, &event) != nil || len(event.Params.CallFrames) == 0 || shown == nil || shown.full {
		return browserVerdict{send: [][]byte{g.resumeDebuggerLocked(s)}}
	}
	p.document = g.targets[s.target].document
	p.frames = map[string]bool{}
	p.scripts = map[string]bool{}
	p.contexts = map[int64]string{}
	for _, frame := range event.Params.CallFrames {
		script, ok := s.scripts[frame.Location.Script]
		context := shown.contexts[script.context]
		id, placed := remoteContext(frame.ID)
		if !ok || !placed || id != script.context || context == nil || script.unique == "" || context.unique != script.unique || !context.defaultWorld || context.frame != s.target || frame.ID == "" {
			return browserVerdict{send: [][]byte{g.resumeDebuggerLocked(s)}}
		}
		p.frames[frame.ID] = true
		p.contexts[id] = script.unique
		p.scripts[frame.Location.Script] = true
	}
	root, ok := decodeObject(p.data)
	if !ok || !g.debuggerIDsLocked(s, p, root) {
		return browserVerdict{send: [][]byte{g.resumeDebuggerLocked(s)}}
	}
	page := make([][]byte, 0, len(p.scripts)+1)
	for _, id := range slices.Sorted(maps.Keys(p.scripts)) {
		page = append(page, s.scripts[id].data)
	}
	page = append(page, p.data)
	var reservations []*link.Reservation
	for _, data := range page {
		reservation, ok := g.holdReservation(data)
		if !ok {
			releaseReservations(reservations)
			return browserVerdict{}
		}
		reservations = append(reservations, reservation)
	}
	return browserVerdict{page: page, releases: reservations}
}

func (g *guard) recheckDebuggersLocked() [][]byte {
	var send [][]byte
	for owner, s := range g.debuggers {
		t := g.targets[s.target]
		if t == nil || g.sessions[owner] == nil {
			g.dropDebuggerLocked(s)
			continue
		}
		revoked := g.debuggerAdmissionLocked(&command{session: owner}) != "" || (s.pause != nil && (s.pause.published || s.pause.cancel != nil) && !g.debuggerContextsLocked(s, s.pause))
		if revoked {
			s.revocation++
		}
		if s.generation != t.documentRevision || revoked {
			if s.pause != nil {
				send = append(send, g.resumeDebuggerLocked(s))
			}
			g.clearDebuggerScriptsLocked(s)
			g.releaseDebuggerPauseLocked(s.resuming)
			clear(s.publishedContexts)
			s.resuming = nil
			s.full = false
			s.generation = t.documentRevision
		}
	}
	return send
}

func (g *guard) expireDebugger(p *debuggerPause) []byte {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.debuggers[p.state.owner] != p.state || p.state.pause != p {
		return nil
	}
	return g.resumeDebuggerLocked(p.state)
}

func (g *guard) debuggerPlacementPending(p *debuggerPause, m message) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	s := p.state
	if g.debuggers[s.owner] != s || s.pause != p || p.generation != s.generation || !time.Now().Before(p.deadline) || m.Error != nil || g.debuggerAdmissionLocked(&command{session: s.owner}) != "" || g.sessionRefusedLocked(s.owner) {
		return false
	}
	var result struct {
		FrameTree map[string]any `json:"frameTree"`
	}
	if json.Unmarshal(m.Result, &result) != nil {
		return false
	}
	frame, _ := result.FrameTree["frame"].(map[string]any)
	t := g.targets[s.target]
	if frame["id"] != s.target || frame["loaderId"] != t.document || t.document == "" || t.documentRevision != s.generation {
		return false
	}
	return g.debuggerUnsettledTreeLocked(s.target, result.FrameTree)
}

func (g *guard) debuggerUnsettledTreeLocked(target string, tree map[string]any) bool {
	pending := []map[string]any{tree}
	waiting := false
	for len(pending) != 0 {
		node := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		f, _ := node["frame"].(map[string]any)
		id, valid := f["id"].(string)
		if !valid || id == "" {
			return false
		}
		url, _ := f["url"].(string)
		origin, _ := f["securityOrigin"].(string)
		unreachable, _ := f["unreachableUrl"].(string)
		if g.o.Loaded(url) || g.o.Loaded(origin) || unreachable != "" {
			return false
		}
		ordinary := (protect.Scheme(url) == "http" || protect.Scheme(url) == "https") && (protect.Scheme(origin) == "http" || protect.Scheme(origin) == "https")
		if !ordinary {
			if f["id"] == target || (url != "" && url != "about:blank") || (origin != "" && origin != "://") {
				return false
			}
			waiting = true
		}
		children, _ := node["childFrames"].([]any)
		for _, child := range children {
			child, ok := child.(map[string]any)
			if !ok {
				return false
			}
			pending = append(pending, child)
		}
	}
	return waiting
}

func (g *guard) waitDebuggerPlacement(p *debuggerPause, read func() message, done <-chan struct{}) message {
	answer := read()
	for g.debuggerPlacementPending(p, answer) {
		timer := time.NewTimer(min(25*time.Millisecond, time.Until(p.deadline)))
		select {
		case <-done:
			timer.Stop()
			return message{Error: json.RawMessage(`{"code":-32000}`)}
		case <-timer.C:
		}
		if !time.Now().Before(p.deadline) {
			return message{Error: json.RawMessage(`{"code":-32000}`)}
		}
		answer = read()
	}
	return answer
}

func (rl *relay) debuggerRead(p *debuggerPause) message {
	ctx, cancel := context.WithTimeout(context.Background(), min(debuggerReadLimit, time.Until(p.deadline)))
	defer cancel()
	msg, call := rl.g.call(p.state.owner, "Page.getFrameTree", nil)
	defer rl.g.cancel(call)
	if rl.conn.Write(ctx, websocket.MessageText, msg) == nil {
		select {
		case answer := <-call.ch:
			return answer
		case <-ctx.Done():
		case <-rl.s.Done():
		}
	}
	return message{Error: json.RawMessage(`{"code":-32000}`)}
}

func (rl *relay) writeDebugger(msg []byte) bool {
	if rl.sendDebugger(msg) {
		return true
	}
	rl.kill("ECONNRESET: browser socket closed")
	return false
}

func (rl *relay) sendDebugger(msg []byte) bool {
	ctx, cancel := context.WithTimeout(context.Background(), debuggerReadLimit)
	defer cancel()
	if rl.conn.Write(ctx, websocket.MessageText, msg) != nil {
		rl.browserWriteFailed()
		return false
	}
	return true
}

func (rl *relay) verifyDebugger(p *debuggerPause) {
	v := rl.g.publishDebugger(p, rl.g.waitDebuggerPlacement(p, func() message { return rl.debuggerRead(p) }, rl.s.Done()))
	defer releaseReservations(v.releases)
	for _, msg := range v.send {
		rl.sendDebugger(msg)
	}
	if len(v.page) == 0 {
		return
	}
	if resume := rl.publishDebuggerFrames(p, v.page); resume != nil {
		rl.sendDebugger(resume)
	}
}

func (rl *relay) publishDebuggerFrames(p *debuggerPause, page [][]byte) []byte {
	total := 0
	for i, msg := range page {
		page[i] = rl.g.scrub(msg)
		if page[i] == nil {
			return rl.g.cancelDebuggerPublication(p)
		}
		if len(page[i]) > link.AllocationLimit-total-4 {
			rl.kill(errAllocation.Error())
			return nil
		}
		total += 4 + len(page[i])
	}
	if total > link.Window {
		return rl.g.cancelDebuggerPublication(p)
	}
	total += debuggerOverhead(rl.placed.Load(), len(page))
	reservation := rl.s.ReserveAllocation(total, false)
	if reservation == nil {
		rl.kill(errAllocation.Error())
		return nil
	}
	defer reservation.Release()
	frames := make([]byte, total-debuggerOverhead(rl.placed.Load(), len(page)))
	offset := 0
	for _, msg := range page {
		binary.BigEndian.PutUint32(frames[offset:], uint32(len(msg)))
		copy(frames[offset+4:], msg)
		offset += 4 + len(msg)
	}
	ctx, cancel := context.WithDeadline(context.Background(), p.deadline)
	defer cancel()
	rl.g.mu.Lock()
	p.cancel = cancel
	rl.g.mu.Unlock()
	if ok, failed := rl.tryDebuggerFrames(p, page, frames, nil); ok {
		return nil
	} else if failed {
		return rl.g.cancelDebuggerPublication(p)
	}
	for {
		if rl.s.WaitWritable(ctx, total) != nil {
			return rl.g.cancelDebuggerPublication(p)
		}
		tree := rl.g.waitDebuggerPlacement(p, func() message { return rl.debuggerRead(p) }, rl.s.Done())
		if ok, failed := rl.tryDebuggerFrames(p, page, frames, &tree); ok {
			return nil
		} else if failed {
			return rl.g.cancelDebuggerPublication(p)
		}
	}
}

func (rl *relay) tryDebuggerFrames(p *debuggerPause, page [][]byte, frames []byte, tree *message) (bool, bool) {
	if !rl.pageMu.TryLock() {
		return false, false
	}
	defer rl.pageMu.Unlock()
	rl.g.mu.Lock()
	defer rl.g.mu.Unlock()
	s := p.state
	t := rl.g.targets[s.target]
	valid := rl.g.debuggers[s.owner] == s && s.pause == p && s.generation == p.generation && t != nil && t.documentRevision == p.generation && t.document == p.document && time.Now().Before(p.deadline) && rl.g.debuggerContextsLocked(s, p) && rl.g.debuggerAdmissionLocked(&command{session: s.owner}) == "" && !rl.g.sessionRefusedLocked(s.owner)
	if !valid || (tree != nil && !rl.g.debuggerTreeLocked(s, *tree)) {
		return false, true
	}
	ok, err := rl.s.TryWrite(rl.debuggerFramesLocked(page, frames))
	if ok && err == nil {
		rl.wroteLocked(rl.pendingDebugger, nil)
		p.published = true
		p.cancel = nil
		for id, unique := range p.contexts {
			s.publishedContexts[id] = unique
		}
	}
	return ok && err == nil, err != nil
}

func (g *guard) cancelDebuggerPublication(p *debuggerPause) []byte {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.debuggers[p.state.owner] == p.state && p.state.pause == p {
		return g.resumeDebuggerLocked(p.state)
	}
	return nil
}

func (rl *relay) expireDebuggerLater(p *debuggerPause) {
	rl.g.afterFunc(time.Until(p.deadline), func() {
		if msg := rl.g.expireDebugger(p); msg != nil {
			rl.sendDebugger(msg)
		}
	})
}
