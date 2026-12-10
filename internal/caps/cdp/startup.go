package cdp

import (
	"cmp"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	sliccbrowsers "github.com/ai-ecoverse/slicc-browsers"
	"github.com/ai-ecoverse/slicc-cli/internal/protect"
)

const (
	maxStartupScripts   = 128
	maxStartupSource    = 8 << 20
	maxStartupRuns      = 256
	maxStartupResponses = 4096
	maxStartupRetired   = 4096
	startupRelease      = `function(s,o){"use strict";this(s,o)}`
	startupLookup       = `Object.getOwnPropertyDescriptor(globalThis,%s)?.value`
)

type startupScript struct {
	sid     string
	session *session
	target  string
	hook    string
	secret  string
	hashes  [2]string
	key     string
}

type startupResponse struct {
	loader string
	keyed  bool
}

type startupState struct {
	calls     map[callKey]*startupScript
	scripts   map[string]*startupScript
	runs      map[*startupRun]bool
	debugger  map[string]bool
	responses map[string]startupResponse
	seq       uint64
	retired   map[string]bool
	gates     map[string]chan struct{}
}

type startupRun struct {
	script   *startupScript
	nav      *navTarget
	navSid   string
	target   string
	context  int64
	unique   string
	scriptID string
	frame    string
	ctx      *worldCtx
	place    bindingPlace
	object   string
	active   bool
	verified bool
	parked   bool
	sent     bool
	seq      uint64
	tried    map[bindingOwner]bool
	stage    string
	why      string
	done     bool
	born     time.Time
	deadline time.Time
	timer    *time.Timer
	call     callKey
}

func startupSource(c *command) (string, bool) {
	source, ok := c.params["source"].(string)
	if !ok || noCodeSource.MatchString(source) || len(source) > maxStartupSource || !utf8.ValidString(source) {
		return "", false
	}
	for k, v := range c.params {
		switch k {
		case "source":
		case "worldName":
			if w, ok := v.(string); !ok || w != "" {
				return "", false
			}
		case "runImmediately", "includeCommandLineAPI":
			if _, ok := v.(bool); !ok {
				return "", false
			}
		default:
			return "", false
		}
	}
	return source, true
}

func (g *guard) startupEligibleLocked(c *command) bool {
	if !startupScriptsEnabled() || c.method != "Page.addScriptToEvaluateOnNewDocument" || c.session == "" || !g.pageSessionLocked(c.session) || g.sealedSessionLocked(c.session) != nil {
		return false
	}
	if _, ok := startupSource(c); !ok {
		return false
	}
	if t := g.sessionTargetLocked(c.session); t == nil || startupSharedDocument(t.url) {
		return false
	}
	return len(g.startup.scripts)+len(g.startup.calls) < maxStartupScripts
}

func startupID() (string, bool) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", false
	}
	return hex.EncodeToString(b[:]), true
}

func startupHashes(text string) [2]string {
	a := sha256.Sum256([]byte(text))
	units := utf16.Encode([]rune(text))
	wide := make([]byte, 2*len(units))
	for i, u := range units {
		wide[2*i], wide[2*i+1] = byte(u), byte(u>>8)
	}
	b := sha256.Sum256(wide)
	return [2]string{hex.EncodeToString(a[:]), hex.EncodeToString(b[:])}
}

func (g *guard) admitStartupLocked(c *command) pageVerdict {
	source, _ := startupSource(c)
	hook, ok1 := startupID()
	secret, ok2 := startupID()
	t := g.sessionTargetLocked(c.session)
	if !ok1 || !ok2 || hook == secret || t == nil {
		return pageVerdict{reply: refusal(c.id, c.session, refusedLaterDocuments)}
	}
	wrapped := source
	if startupWrapEnabled() {
		var err error
		wrapped, err = sliccbrowsers.StartupScript(source, sliccbrowsers.StartupOptions{Hook: hook, Secret: secret, ExtraOrigins: startupGateOrigins(g.o)})
		if err != nil {
			return pageVerdict{reply: refusal(c.id, c.session, refusedLaterDocuments)}
		}
	}
	s := &startupScript{sid: c.session, session: g.sessions[c.session], target: t.id, hook: hook, secret: secret, hashes: startupHashes(wrapped)}
	if g.startup.calls == nil {
		g.startup.calls = map[callKey]*startupScript{}
	}
	g.startup.calls[callKey{c.session, c.id}] = s
	c.params = map[string]any{"source": wrapped}
	v := g.admitBrowserCommandLocked(c)
	v.send = append(v.send, g.startupDebuggerLocked(t.id)...)
	return v
}

func (g *guard) startupAnsweredLocked(k callKey, m *message) {
	s := g.startup.calls[k]
	if s == nil {
		return
	}
	delete(g.startup.calls, k)
	var r struct {
		Identifier string `json:"identifier"`
	}
	if m.Error != nil || json.Unmarshal(m.Result, &r) != nil || r.Identifier == "" || g.sessions[s.sid] != s.session {
		return
	}
	s.key = admittedScriptKey(s.sid, r.Identifier)
	if prior := g.startup.scripts[s.key]; prior != nil {
		g.dropStartupLocked(prior)
	}
	if g.startup.scripts == nil {
		g.startup.scripts = map[string]*startupScript{}
	}
	g.startup.scripts[s.key] = s
}

func (g *guard) dropStartupLocked(s *startupScript) {
	if g.startup.scripts[s.key] == s {
		delete(g.startup.scripts, s.key)
	}
	if g.startup.retired == nil || len(g.startup.retired) >= maxStartupRetired {
		g.startup.retired = map[string]bool{}
	}
	g.startup.retired[s.hashes[0]], g.startup.retired[s.hashes[1]] = true, true
	for r := range g.startup.runs {
		if r.script == s {
			g.finishStartupLocked(r)
		}
	}
}

func (g *guard) removeStartupLocked(sid, identifier string) {
	if s := g.startup.scripts[admittedScriptKey(sid, identifier)]; s != nil {
		g.dropStartupLocked(s)
	}
}

func (g *guard) forgetStartupSessionLocked(sid string) {
	for k := range g.startup.calls {
		if k.session == sid {
			delete(g.startup.calls, k)
		}
	}
	for _, s := range g.startup.scripts {
		if s.sid == sid {
			g.dropStartupLocked(s)
		}
	}
}

func (g *guard) startupDebuggerLocked(target string) [][]byte {
	nt := g.navTargets[target]
	if nt == nil || nt.session == "" || nt.worker || g.startup.debugger[nt.session] {
		return nil
	}
	if g.startup.debugger == nil {
		g.startup.debugger = map[string]bool{}
	}
	g.startup.debugger[nt.session] = true
	sid := nt.session
	return [][]byte{
		g.callbackLocked(sid, "Debugger.enable", nil, func(m message) [][]byte {
			if m.Error != nil {
				delete(g.startup.debugger, sid)
			}
			return nil
		}),
		g.callbackLocked(sid, "Debugger.setSkipAllPauses", map[string]any{"skip": true}, nil),
		g.callbackLocked(sid, "Debugger.setBreakpointsActive", map[string]any{"active": false}, nil),
	}
}

func (g *guard) privateStartupSourceLocked(source string) {
	if g.startup.retired == nil || len(g.startup.retired) >= maxStartupRetired {
		g.startup.retired = map[string]bool{}
	}
	for _, h := range startupHashes(source) {
		g.startup.retired[h] = true
	}
	for _, h := range startupHashes("(" + source + ")") {
		g.startup.retired[h] = true
	}
}

func (g *guard) startupPrivateLocked(hash string) bool {
	if hash == "" || !startupWrapEnabled() || !startupWithholdEnabled() {
		return false
	}
	if g.startup.retired[hash] {
		return true
	}
	for _, s := range g.startup.scripts {
		if s.hashes[0] == hash || s.hashes[1] == hash {
			return true
		}
	}
	for _, s := range g.startup.calls {
		if s.hashes[0] == hash || s.hashes[1] == hash {
			return true
		}
	}
	return false
}

func (g *guard) startupScriptByHashLocked(target, hash string) *startupScript {
	if hash == "" {
		return nil
	}
	for _, s := range g.startup.scripts {
		if s.target == target && (s.hashes[0] == hash || s.hashes[1] == hash) {
			return s
		}
	}
	return nil
}

func (g *guard) startupNavEventLocked(nt *navTarget, m *message) [][]byte {
	switch m.Method {
	case "Debugger.paused":
		msg, _ := g.newCallLocked(m.SessionID, "Debugger.resume", nil, false)
		return [][]byte{msg}
	case "Network.responseReceived":
		g.noteStartupResponseLocked(m)
	case "Debugger.scriptParsed":
		return g.startupParsedLocked(nt, m)
	}
	return nil
}

func (g *guard) noteStartupResponseLocked(m *message) {
	var p struct {
		Type     string `json:"type"`
		FrameID  string `json:"frameId"`
		LoaderID string `json:"loaderId"`
		Response struct {
			Headers map[string]any `json:"headers"`
		} `json:"response"`
	}
	if json.Unmarshal(m.Params, &p) != nil || p.Type != "Document" || p.FrameID == "" || p.LoaderID == "" {
		return
	}
	keyed := p.Response.Headers != nil
	for k, v := range p.Response.Headers {
		if strings.EqualFold(k, "origin-agent-cluster") {
			text, _ := v.(string)
			if strings.TrimSpace(text) != "?1" {
				keyed = false
			}
		}
	}
	if g.startup.responses == nil {
		g.startup.responses = map[string]startupResponse{}
	}
	if _, known := g.startup.responses[p.FrameID]; !known && len(g.startup.responses) >= maxStartupResponses {
		clear(g.startup.responses)
	}
	g.startup.responses[p.FrameID] = startupResponse{loader: p.LoaderID, keyed: keyed}
}

func (g *guard) startupParsedLocked(nt *navTarget, m *message) [][]byte {
	var p struct {
		ScriptID string `json:"scriptId"`
		Context  int64  `json:"executionContextId"`
		Hash     string `json:"hash"`
		Aux      struct {
			IsDefault bool   `json:"isDefault"`
			FrameID   string `json:"frameId"`
		} `json:"executionContextAuxData"`
	}
	if json.Unmarshal(m.Params, &p) != nil || p.ScriptID == "" {
		return nil
	}
	send := g.expireStartupsLocked(time.Now())
	s := g.startupScriptByHashLocked(nt.target, p.Hash)
	if s == nil {
		return send
	}
	if !p.Aux.IsDefault || p.Aux.FrameID == "" || p.Context <= 0 || len(g.startup.runs) >= maxStartupRuns {
		return send
	}
	g.startup.seq++
	r := &startupRun{script: s, nav: nt, navSid: m.SessionID, target: nt.target, context: p.Context, scriptID: p.ScriptID, frame: p.Aux.FrameID, seq: g.startup.seq, stage: "parsed", born: time.Now(), deadline: time.Now().Add(HistoryTimeout)}
	if g.startup.runs == nil {
		g.startup.runs = map[*startupRun]bool{}
	}
	g.startup.runs[r] = true
	return append(send, g.tryStartupLocked(r)...)
}

func (g *guard) startupRetryLocked(m *message) [][]byte {
	if len(g.startup.runs) == 0 {
		return g.startupDebuggersLocked()
	}
	switch m.Method {
	case "Runtime.executionContextCreated", "Page.frameNavigated", "Page.frameStoppedLoading", "Page.lifecycleEvent", "Network.responseReceived":
	default:
		if m.ID == nil {
			return g.startupDebuggersLocked()
		}
	}
	var send [][]byte
	now := time.Now()
	for _, r := range g.startupRunsLocked() {
		if r.active || !g.startup.runs[r] {
			continue
		}
		if now.After(r.deadline) {
			send = append(send, g.finishStartupLocked(r)...)
			continue
		}
		send = append(send, g.tryStartupLocked(r)...)
	}
	return append(send, g.startupDebuggersLocked()...)
}

func (g *guard) startupRunsLocked() []*startupRun {
	runs := make([]*startupRun, 0, len(g.startup.runs))
	for r := range g.startup.runs {
		runs = append(runs, r)
	}
	slices.SortFunc(runs, func(a, b *startupRun) int { return cmp.Compare(a.seq, b.seq) })
	return runs
}

func (g *guard) startupDebuggersLocked() [][]byte {
	var send [][]byte
	for _, s := range g.startup.calls {
		send = append(send, g.startupDebuggerLocked(s.target)...)
	}
	for _, s := range g.startup.scripts {
		send = append(send, g.startupDebuggerLocked(s.target)...)
	}
	return send
}

func (g *guard) startupContextLocked(r *startupRun) *worldCtx {
	s := g.shown[r.target]
	if s == nil || s.full {
		return nil
	}
	sc := s.contexts[r.context]
	if sc == nil || !sc.defaultWorld || sc.unique == "" || sc.frame != r.frame || !sc.seen[r.navSid] {
		return nil
	}
	return sc
}

func (g *guard) startupSessionLiveLocked(r *startupRun) string {
	s := r.script
	sid := s.sid
	switch {
	case g.startup.scripts[s.key] != s || g.sessions[sid] != s.session || g.lost || g.gone[sid]:
		return "gone"
	case g.sessionRefusedLocked(sid):
		return "refused"
	case g.sealedSessionLocked(sid) != nil:
		return "sealed"
	case g.lockedContentEventsLocked(sid):
		return "locked"
	case g.navSessions[r.navSid] != r.nav || r.nav.session != r.navSid || g.sessionTargetLocked(sid) == nil || g.sessionTargetLocked(sid).id != r.target:
		return "nav"
	}
	return ""
}

func (g *guard) startupPlaceLocked(r *startupRun) (bindingPlace, *worldCtx, bool) {
	place, sc, why := g.startupPlaceWhyLocked(r)
	r.why = why
	return place, sc, why == ""
}

func (g *guard) startupPlaceWhyLocked(r *startupRun) (bindingPlace, *worldCtx, string) {
	if !startupVerifyEnabled() {
		if g.startup.scripts[r.script.key] != r.script {
			return bindingPlace{}, nil, "gone"
		}
		return bindingPlace{root: bindingDocument{target: r.nav}}, &worldCtx{}, ""
	}
	if why := g.startupSessionLiveLocked(r); why != "" {
		return bindingPlace{}, nil, why
	}
	sc := g.startupContextLocked(r)
	switch {
	case sc == nil:
		return bindingPlace{}, nil, "context"
	case r.ctx != nil && (sc != r.ctx || sc.unique != r.unique):
		return bindingPlace{}, nil, "replaced"
	case !g.ordinaryOwnOrigin(sc.origin) || g.frameUnderProtectedLocked(sc.frame):
		return bindingPlace{}, nil, "origin"
	}
	t := g.targets[r.target]
	if t != nil && !g.bindingRootReadyLocked(t) {
		return bindingPlace{}, nil, "root"
	}
	place := g.bindingPlaceLocked(t, sc.frame)
	if place.root.target == nil || (place.child == nil) != (sc.frame == r.target) || place.child != nil && place.child.frame.ID != sc.frame {
		return bindingPlace{}, nil, "place"
	}
	if protect.StartupSharedSite(protect.Host(sc.origin)) {
		loader := place.root.loader
		if place.child != nil {
			loader = place.child.frame.LoaderID
		}
		if resp, ok := g.startup.responses[sc.frame]; !ok || resp.loader != loader || !resp.keyed {
			return bindingPlace{}, nil, "shared"
		}
	}
	return place, sc, ""
}

func (g *guard) tryStartupLocked(r *startupRun) [][]byte {
	place, sc, ok := g.startupPlaceLocked(r)
	if !ok {
		return nil
	}
	r.ctx, r.unique, r.place, r.active = sc, sc.unique, place, true
	r.deadline = time.Now().Add(HistoryTimeout)
	r.timer = time.AfterFunc(HistoryTimeout, func() { g.expireStartup(r) })
	g.openStartupGateLocked(r.target)
	expr := strings.Replace(startupLookup, "%s", string(encode("__sliccStartup"+r.script.hook)), 1)
	g.privateStartupSourceLocked(expr)
	g.privateStartupSourceLocked(startupRelease)
	params := map[string]any{"expression": expr, "silent": true, "returnByValue": false, "includeCommandLineAPI": false, "disableBreaks": true, "throwOnSideEffect": true}
	if r.unique != "" {
		params["uniqueContextId"] = r.unique
	} else {
		params["contextId"] = r.context
	}
	return [][]byte{r.step(g, "Runtime.evaluate", params, r.located)}
}

func (g *guard) expireStartup(r *startupRun) {
	g.mu.Lock()
	send := g.finishStartupLocked(r)
	flush := g.flushAsync
	g.mu.Unlock()
	if flush != nil && len(send) != 0 {
		flush(send, nil)
	}
}

func (r *startupRun) step(g *guard, method string, params any, next func(*guard, message) []byte) []byte {
	r.stage = method
	msg := g.callbackLocked(r.navSid, method, params, func(m message) [][]byte {
		if !g.startup.runs[r] {
			return nil
		}
		if _, _, ok := g.startupPlaceLocked(r); m.Error == nil && ok && (!startupVerifyEnabled() || g.startupStillLocked(r)) {
			out := next(g, m)
			if out != nil {
				return [][]byte{out}
			}
			if r.parked {
				return g.startupReleasesLocked(r.target, r.context)
			}
		}
		return g.finishStartupLocked(r)
	})
	r.call = callKey{r.navSid, g.nextID}
	return msg
}

func (g *guard) startupStillLocked(r *startupRun) bool {
	place, sc, ok := g.startupPlaceLocked(r)
	return ok && sc == r.ctx && place == r.place
}

func (r *startupRun) located(g *guard, m message) []byte {
	var out struct {
		Result struct {
			Type     string `json:"type"`
			ObjectID string `json:"objectId"`
		} `json:"result"`
		ExceptionDetails json.RawMessage `json:"exceptionDetails"`
	}
	if json.Unmarshal(m.Result, &out) != nil || out.ExceptionDetails != nil || out.Result.Type != "function" || out.Result.ObjectID == "" {
		return nil
	}
	r.object = out.Result.ObjectID
	return r.step(g, "Runtime.getProperties", map[string]any{"objectId": r.object, "ownProperties": true}, r.owned)
}

func (r *startupRun) owned(g *guard, m message) []byte {
	var out struct {
		Internal []struct {
			Name  string `json:"name"`
			Value struct {
				Value struct {
					ScriptID string `json:"scriptId"`
				} `json:"value"`
			} `json:"value"`
		} `json:"internalProperties"`
	}
	if json.Unmarshal(m.Result, &out) != nil {
		return nil
	}
	found := false
	for _, p := range out.Internal {
		if p.Name == "[[FunctionLocation]]" {
			found = p.Value.Value.ScriptID == r.scriptID
		}
	}
	if !found && startupVerifyEnabled() {
		return nil
	}
	return r.step(g, "Page.getFrameTree", nil, r.placed)
}

func (r *startupRun) placed(g *guard, m message) []byte {
	if startupVerifyEnabled() && !g.placeInTreeLocked(r.target, r.place, r.frame, m.Result) {
		return nil
	}
	r.verified, r.parked = true, true
	return nil
}

func (g *guard) startupReleasesLocked(target string, context int64) [][]byte {
	var send [][]byte
	for _, r := range g.startupRunsLocked() {
		if r.target != target || r.context != context || !r.active {
			continue
		}
		if r.sent || !r.verified {
			return send
		}
		installs, settled := g.startupBindingsLocked(r)
		send = append(send, installs...)
		if !settled {
			return send
		}
		if _, _, ok := g.startupPlaceLocked(r); !ok || (startupVerifyEnabled() && !g.startupStillLocked(r)) {
			send = append(send, g.finishStartupLocked(r)...)
			continue
		}
		r.sent, r.parked = true, false
		send = append(send, r.step(g, "Runtime.callFunctionOn", map[string]any{"objectId": r.object, "functionDeclaration": startupRelease, "arguments": []any{map[string]any{"value": r.script.secret}, map[string]any{"value": false}}, "silent": true, "returnByValue": true}, r.released))
		return send
	}
	return send
}

func (g *guard) startupBindingsLocked(r *startupRun) ([][]byte, bool) {
	if r.ctx == nil || !startupVerifyEnabled() {
		return nil, true
	}
	var send [][]byte
	settled := true
	for sid, s := range g.sessions {
		if s.target != r.target || !r.ctx.seen[sid] || !g.bindingPublishableLocked(sid, r.context) {
			continue
		}
		for w, rule := range s.bindingWorlds {
			if !w.main {
				continue
			}
			owner := bindingOwner{sid, w.name}
			if r.ctx.installed[owner] == nil && !r.tried[owner] {
				if r.tried == nil {
					r.tried = map[bindingOwner]bool{}
				}
				r.tried[owner] = true
				if msg := g.startBindingLocked(sid, r.context, r.ctx, w.name, rule, nil); msg != nil {
					send = append(send, msg)
				}
			}
			if i := r.ctx.installed[owner]; i != nil && g.bindingPending[i] {
				settled = false
			}
		}
	}
	return send, settled
}

func (r *startupRun) released(g *guard, m message) []byte {
	r.done = true
	var out struct {
		ExceptionDetails json.RawMessage `json:"exceptionDetails"`
	}
	if json.Unmarshal(m.Result, &out) == nil && out.ExceptionDetails != nil {
		g.logf("cdp: a client startup script didn't run in its verified ordinary document")
	}
	return nil
}

func (g *guard) placeInTreeLocked(target string, place bindingPlace, frame string, raw json.RawMessage) bool {
	var out struct{ FrameTree bindingTree }
	if json.Unmarshal(raw, &out) != nil {
		return false
	}
	root := out.FrameTree.Frame
	if root.ID != target || root.ParentID != g.frameParentOfLocked(root.ID) || root.LoaderID != place.root.loader || root.URL != place.root.url || root.UnreachableURL != "" || !g.ordinaryOwnOrigin(root.SecurityOrigin) || place.root.target == nil || root.SecurityOrigin != place.root.target.securityOrigin {
		return false
	}
	node := &out.FrameTree
	if child := place.child; child != nil {
		t := g.targets[root.ID]
		if t == nil {
			return false
		}
		var path []*bindingChild
		for c := child; c != nil && len(path) < maxFrameAncestors; c = t.bindingChildren[c.frame.ParentID] {
			path = append(path, c)
			if c.frame.ParentID == root.ID {
				break
			}
		}
		for j := len(path) - 1; j >= 0; j-- {
			node = node.child(path[j].frame)
			if node == nil {
				return false
			}
		}
	}
	return node.Frame.ID == frame
}

func (g *guard) finishStartupLocked(r *startupRun) [][]byte {
	if !g.startup.runs[r] {
		return nil
	}
	delete(g.startup.runs, r)
	delete(g.relayCalls, r.call)
	g.logf("cdp: startup run ended stage=%s active=%v released=%v why=%s after=%s", r.stage, r.active, r.done, r.why, time.Since(r.born).Round(time.Millisecond))
	if r.timer != nil {
		r.timer.Stop()
	}
	var send [][]byte
	if r.object != "" && g.navSessions[r.navSid] == r.nav {
		msg, _ := g.newCallLocked(r.navSid, "Runtime.releaseObject", map[string]any{"objectId": r.object}, false)
		send = append(send, msg)
	}
	if r.active {
		g.closeStartupGateLocked(r.target)
		send = append(send, g.startupReleasesLocked(r.target, r.context)...)
	}
	return send
}

func (g *guard) openStartupGateLocked(target string) {
	if g.startup.gates == nil {
		g.startup.gates = map[string]chan struct{}{}
	}
	if g.startup.gates[target] == nil {
		g.startup.gates[target] = make(chan struct{})
	}
}

func (g *guard) closeStartupGateLocked(target string) {
	for r := range g.startup.runs {
		if r.active && r.target == target {
			return
		}
	}
	if ch := g.startup.gates[target]; ch != nil {
		close(ch)
		delete(g.startup.gates, target)
	}
}

func (g *guard) commandWaitLocked(sid string) <-chan struct{} {
	if wait := g.docConfirmWaitLocked(sid); wait != nil {
		return wait
	}
	return g.startupWaitLocked(sid)
}

func (g *guard) startupWaitLocked(sid string) <-chan struct{} {
	s := g.sessions[sid]
	if s == nil || len(g.startup.gates) == 0 {
		return nil
	}
	if ch := g.startup.gates[s.target]; ch != nil {
		return ch
	}
	return nil
}

func (g *guard) expireStartupsLocked(now time.Time) [][]byte {
	var send [][]byte
	for r := range g.startup.runs {
		if !r.active && now.After(r.deadline) {
			send = append(send, g.finishStartupLocked(r)...)
		}
	}
	return send
}
