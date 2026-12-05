package cdp

import (
	"encoding/json"
	"math"
	"sort"

	"github.com/ai-ecoverse/slicc-cli/internal/protect"
)

const (
	maxContexts        = 256
	maxContextCalls    = 64
	maxDefaultContexts = 16
	maxContextIDBytes  = 256
	maxWireID          = math.MaxInt32

	refusedContext        = "Target.disposeBrowserContext disposes only a live browser context this connection created"
	refusedContextOptions = "Target.createBrowserContext takes only disposeOnDetach, proxyServer and proxyBypassList"
	refusedContextLimit   = "this connection has too many browser contexts or calls about them"
	refusedContextAnswer  = "slicc can't check the browser's answer about browser contexts"
	refusedContextEnded   = "the session that created this browser context is ending"
	refusedContextClosed  = "the browser closed its connection before answering"
)

var contextMethods = commandSet("Target.createBrowserContext", "Target.disposeBrowserContext", "Target.getBrowserContexts")

var contextOptions = map[string]func(any) bool{
	"disposeOnDetach": func(v any) bool { _, ok := v.(bool); return ok },
	"proxyServer":     func(v any) bool { _, ok := v.(string); return ok },
	"proxyBypassList": func(v any) bool { _, ok := v.(string); return ok },
}

type contextReceipt struct {
	creator string
	seq     uint64
}

type contextCall struct {
	id      int64
	session string
	private int64
	create  bool
	asked   uint64
	order   uint64
}

type browserContexts struct {
	live     map[string]contextReceipt
	defaults map[string]bool
	direct   map[string]bool
	ending   map[string]bool
	calls    map[callKey]*contextCall
	creating int
	listings uint64
	current  string
	latest   uint64
	defGen   uint64
	seq      uint64
	full     bool
	closed   bool
}

func (g *guard) browserRouteLocked(c *command) bool {
	if c.session == "" {
		return !c.sessionSet
	}
	return g.directBrowserLocked(c.session) && !g.contexts.ending[c.session]
}

func (g *guard) directBrowserLocked(id string) bool {
	if !g.browserSessions[id] {
		return false
	}
	if s := g.sessions[id]; s != nil {
		return s.parent == ""
	}
	return g.contexts.direct[id]
}

func (g *guard) liveContextLocked(id string) bool {
	_, ok := g.contexts.live[id]
	return id != "" && ok
}

func (g *guard) contextRule(c *command) string {
	if !g.browserRouteLocked(c) {
		return protect.SurfaceReason()
	}
	switch c.method {
	case "Target.createBrowserContext":
		for k, v := range c.params {
			if valid := contextOptions[k]; valid == nil || !valid(v) {
				return refusedContextOptions
			}
		}
	case "Target.disposeBrowserContext":
		id, ok := c.params["browserContextId"].(string)
		if !ok || len(c.params) != 1 || !g.liveContextLocked(id) {
			return refusedContext
		}
	}
	return ""
}

func (g *guard) contextCallBusyLocked(k callKey) bool {
	return g.contexts.calls[k] != nil
}

func (g *guard) contextCommandLocked(c *command) pageVerdict {
	if reason := g.contextRule(c); reason != "" {
		return pageVerdict{reply: refusal(c.id, c.session, reason)}
	}
	cx := &g.contexts
	if c.method == "Target.disposeBrowserContext" {
		delete(cx.live, c.str("browserContextId"))
		return g.admitBrowserCommandLocked(c)
	}
	if cx.closed {
		return pageVerdict{}
	}
	create := c.method == "Target.createBrowserContext"
	if len(cx.calls) >= maxContextCalls || create && (cx.full || len(cx.live)+cx.creating >= maxContexts) {
		return pageVerdict{reply: refusal(c.id, c.session, refusedContextLimit)}
	}
	if g.nextID >= maxWireID {
		g.logf("cdp: the guard ran out of call ids")
		g.lost = true
		return pageVerdict{reply: refusal(c.id, c.session, refusedLost)}
	}
	var params any
	if create {
		p := map[string]any{}
		for k := range contextOptions {
			if v, ok := c.params[k]; ok {
				p[k] = v
			}
		}
		if len(p) > 0 {
			params = p
		}
		cx.creating++
	}
	call := &contextCall{id: c.id, session: c.session, create: create, asked: cx.seq}
	if !create {
		cx.listings++
		call.order = cx.listings
	}
	if cx.calls == nil {
		cx.calls = map[callKey]*contextCall{}
	}
	msg := g.callbackLocked(c.session, c.method, params, func(m message) [][]byte {
		if cx.calls[callKey{call.session, call.id}] != call {
			return nil
		}
		g.endContextCallLocked(call)
		g.pendingPage = append(g.pendingPage, g.contextAnswerLocked(call, m))
		return nil
	})
	call.private = g.nextID
	cx.calls[callKey{c.session, c.id}] = call
	return pageVerdict{send: [][]byte{msg}}
}

func (g *guard) endContextCallLocked(call *contextCall) {
	delete(g.contexts.calls, callKey{call.session, call.id})
	delete(g.relayCalls, callKey{call.session, call.private})
	if call.create {
		g.contexts.creating--
	}
}

func (g *guard) settleContextCallsLocked(ends func(*contextCall) bool, answer func(*contextCall) []byte) [][]byte {
	var due []*contextCall
	for _, call := range g.contexts.calls {
		if ends(call) {
			due = append(due, call)
		}
	}
	sort.Slice(due, func(i, j int) bool {
		if due[i].session != due[j].session {
			return due[i].session < due[j].session
		}
		return due[i].id < due[j].id
	})
	out := make([][]byte, 0, len(due))
	for _, call := range due {
		g.endContextCallLocked(call)
		out = append(out, answer(call))
	}
	return out
}

func (g *guard) missingContextCallsLocked(session string) [][]byte {
	if session == "" || len(g.contexts.calls) == 0 {
		return nil
	}
	return g.settleContextCallsLocked(func(call *contextCall) bool {
		return call.session == session
	}, func(call *contextCall) []byte { return missingSession(call.id, call.session) })
}

func (g *guard) lostContextCallsLocked() [][]byte {
	return g.endContextCallsLocked(refusedLost)
}

func (g *guard) endContextCallsLocked(reason string) [][]byte {
	return g.settleContextCallsLocked(func(*contextCall) bool { return true }, func(call *contextCall) []byte {
		return refusal(call.id, call.session, reason)
	})
}

func (g *guard) closedContextCalls() [][]byte {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.contexts.closed = true
	return g.endContextCallsLocked(refusedContextClosed)
}

func contextEnvelope(call *contextCall, key string, value any) []byte {
	out := map[string]any{"id": call.id, key: value}
	if call.session != "" {
		out["sessionId"] = call.session
	}
	return encode(out)
}

func (g *guard) contextAnswerLocked(call *contextCall, m message) []byte {
	switch {
	case g.lost:
		return refusal(call.id, call.session, refusedLost)
	case g.documentsOnly:
		if m.Error != nil {
			if e, ok := contextError(m.Error); ok {
				return contextEnvelope(call, "error", map[string]any{"code": e["code"], "message": e["message"]})
			}
		}
		return refusal(call.id, call.session, refusedDocumentsCommand)
	case m.Error != nil:
		if e, ok := contextError(m.Error); ok {
			return contextEnvelope(call, "error", e)
		}
		return refusal(call.id, call.session, refusedContextAnswer)
	case call.create:
		return g.contextCreatedLocked(call, m)
	}
	return g.contextsListedLocked(call, m)
}

func contextError(raw json.RawMessage) (map[string]any, bool) {
	e, ok := decodeObject(raw)
	if !ok {
		return nil, false
	}
	code, isNumber := e["code"].(json.Number)
	_, isText := e["message"].(string)
	if _, err := code.Int64(); !isNumber || err != nil || !isText {
		return nil, false
	}
	return e, true
}

func (g *guard) contextCreatedLocked(call *contextCall, m message) []byte {
	cx := &g.contexts
	if call.session != "" && (!g.directBrowserLocked(call.session) || cx.ending[call.session]) {
		return refusal(call.id, call.session, refusedContextEnded)
	}
	res, ok := decodeObject(m.Result)
	id, _ := res["browserContextId"].(string)
	if !ok || id == "" || len(id) > maxContextIDBytes || cx.defaults[id] || g.liveContextLocked(id) || g.targetContextLocked(id) {
		return refusal(call.id, call.session, refusedContextAnswer)
	}
	if cx.full {
		return refusal(call.id, call.session, refusedContextLimit)
	}
	if cx.live == nil {
		cx.live = map[string]contextReceipt{}
	}
	cx.seq++
	cx.live[id] = contextReceipt{creator: call.session, seq: cx.seq}
	return contextEnvelope(call, "result", map[string]any{"browserContextId": id})
}

func (g *guard) targetContextLocked(id string) bool {
	for _, t := range g.targets {
		if t.ctx == id {
			return true
		}
	}
	return false
}

func (g *guard) contextsListedLocked(call *contextCall, m message) []byte {
	res, ok := decodeObject(m.Result)
	list, isList := res["browserContextIds"].([]any)
	if !ok || !isList {
		return refusal(call.id, call.session, refusedContextAnswer)
	}
	listed := make(map[string]bool, len(list))
	var order []string
	for _, item := range list {
		id, _ := item.(string)
		if id == "" {
			return refusal(call.id, call.session, refusedContextAnswer)
		}
		if !listed[id] {
			order = append(order, id)
		}
		listed[id] = true
	}
	def := ""
	if raw, present := res["defaultBrowserContextId"]; present {
		if def, _ = raw.(string); def == "" || len(def) > maxContextIDBytes {
			return refusal(call.id, call.session, refusedContextAnswer)
		}
	}
	cx := &g.contexts
	if def != "" && !cx.defaults[def] {
		if len(cx.defaults) >= maxDefaultContexts {
			cx.full = true
		} else {
			if cx.defaults == nil {
				cx.defaults = map[string]bool{}
			}
			cx.defaults[def] = true
		}
	}
	g.noteCurrentDefaultLocked(call, def)
	for id, r := range cx.live {
		if id == def || r.seq <= call.asked && !listed[id] {
			delete(cx.live, id)
		}
	}
	kept := []any{}
	for _, id := range order {
		if g.liveContextLocked(id) {
			kept = append(kept, id)
		}
	}
	out := map[string]any{"browserContextIds": kept}
	if def != "" {
		out["defaultBrowserContextId"] = def
	}
	return contextEnvelope(call, "result", out)
}

func (g *guard) noteCurrentDefaultLocked(call *contextCall, def string) {
	cx := &g.contexts
	if call.order <= cx.latest {
		return
	}
	next := ""
	if def != "" && cx.defaults[def] {
		next = def
	}
	if next != cx.current {
		cx.defGen++
	}
	cx.latest, cx.current = call.order, next
}

func (g *guard) noteBrowserParentLocked(id, parent string) {
	cx := &g.contexts
	if parent != "" || len(cx.direct) >= maxTombstones {
		return
	}
	if cx.direct == nil {
		cx.direct = map[string]bool{}
	}
	cx.direct[id] = true
}

func (g *guard) retireContextsLocked(ending func(creator string) bool) {
	for id, r := range g.contexts.live {
		if r.creator != "" && ending(r.creator) {
			delete(g.contexts.live, id)
		}
	}
}

func (g *guard) markEndingLocked(id string) {
	if !g.directBrowserLocked(id) {
		return
	}
	if g.contexts.ending == nil {
		g.contexts.ending = map[string]bool{}
	}
	g.contexts.ending[id] = true
}

func (g *guard) retireDetachLocked(c *command) {
	if sid := c.str("sessionId"); sid != "" {
		g.markEndingLocked(sid)
		g.retireContextsLocked(func(creator string) bool { return creator == sid })
		return
	}
	if _, named := c.params["targetId"]; named {
		for id := range g.browserSessions {
			g.markEndingLocked(id)
		}
		g.retireContextsLocked(func(string) bool { return true })
	}
}

func (g *guard) forgetSessionContextsLocked(id string) {
	if id == "" {
		return
	}
	cx := &g.contexts
	g.retireContextsLocked(func(creator string) bool { return creator == id })
	g.contextSettlePage = append(g.contextSettlePage, g.missingContextCallsLocked(id)...)
	delete(cx.direct, id)
	delete(cx.ending, id)
	for k := range g.cookieReads {
		if k.session == id {
			delete(g.cookieReads, k)
		}
	}
}

func (g *guard) disposeAnswerLocked(m *message) []byte {
	call := &contextCall{id: *m.ID, session: m.SessionID}
	if m.Error != nil {
		e, ok := contextError(m.Error)
		switch {
		case !ok:
			return refusal(call.id, call.session, refusedContextAnswer)
		case g.documentsOnly:
			return contextEnvelope(call, "error", map[string]any{"code": e["code"], "message": e["message"]})
		}
		return contextEnvelope(call, "error", e)
	}
	if res, ok := decodeObject(m.Result); !ok || len(res) != 0 {
		return refusal(call.id, call.session, refusedContextAnswer)
	}
	return contextEnvelope(call, "result", map[string]any{})
}
