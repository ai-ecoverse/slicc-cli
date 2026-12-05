package cdp

import "github.com/ai-ecoverse/slicc-cli/internal/protect"

const (
	maxContexts        = 256
	maxContextCalls    = 64
	maxDefaultContexts = 16
	maxContextDepth    = 64

	refusedContext        = "Target.disposeBrowserContext disposes only a live browser context this connection created"
	refusedContextOptions = "Target.createBrowserContext takes only disposeOnDetach, proxyServer and proxyBypassList"
	refusedContextLimit   = "this connection has too many browser contexts or calls about them"
	refusedContextAnswer  = "slicc can't check the browser's answer about browser contexts"
	refusedContextEnded   = "the session that created this browser context is ending"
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
	client  *command
	private callKey
	creator string
	target  string
	asked   uint64
	void    bool
}

type browserContexts struct {
	live     map[string]contextReceipt
	defaults map[string]bool
	parents  map[string]string
	calls    map[callKey]*contextCall
	clients  map[callKey]*contextCall
	send     [][]byte
	creating int
	seq      uint64
	full     bool
}

func (g *guard) browserRouteLocked(c *command) bool {
	return !c.sessionSet && c.session == "" || c.session != "" && g.browserSessions[c.session]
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
	return g.contexts.clients[k] != nil
}

func (g *guard) contextCommandLocked(c *command) pageVerdict {
	if reason := g.contextRule(c); reason != "" {
		return pageVerdict{reply: refusal(c.id, c.session, reason)}
	}
	cx := &g.contexts
	if len(cx.calls) >= maxContextCalls || c.method == "Target.createBrowserContext" && (cx.full || len(cx.live)+cx.creating >= maxContexts) {
		return pageVerdict{reply: refusal(c.id, c.session, refusedContextLimit)}
	}
	call := &contextCall{client: c, creator: c.session, asked: cx.seq}
	var msg []byte
	switch c.method {
	case "Target.createBrowserContext":
		params := map[string]any{}
		for k := range contextOptions {
			if v, ok := c.params[k]; ok {
				params[k] = v
			}
		}
		msg = g.contextCallLocked(call, c.method, params, g.contextCreatedLocked)
		cx.creating++
	case "Target.getBrowserContexts":
		msg = g.contextCallLocked(call, c.method, nil, g.contextsListedLocked)
	default:
		call.target = c.str("browserContextId")
		delete(cx.live, call.target)
		msg = g.contextCallLocked(call, "Target.getBrowserContexts", nil, g.disposeCheckedLocked)
	}
	return pageVerdict{send: [][]byte{msg}}
}

func (g *guard) contextCallLocked(call *contextCall, method string, params map[string]any, done func(*contextCall, message) []byte) []byte {
	cx := &g.contexts
	if cx.calls == nil {
		cx.calls, cx.clients = map[callKey]*contextCall{}, map[callKey]*contextCall{}
	}
	var p any
	if len(params) > 0 {
		p = params
	}
	msg := g.callbackLocked(call.client.session, method, p, func(m message) [][]byte {
		if cx.calls[call.private] != call {
			return nil
		}
		g.endContextCallLocked(call)
		if out := done(call, m); out != nil {
			g.pendingPage = append(g.pendingPage, out)
		}
		return g.takeContextSendLocked()
	})
	call.private = callKey{call.client.session, g.nextID}
	cx.calls[call.private] = call
	cx.clients[callKey{call.client.session, call.client.id}] = call
	return msg
}

func (g *guard) endContextCallLocked(call *contextCall) {
	cx := &g.contexts
	delete(cx.calls, call.private)
	delete(cx.clients, callKey{call.client.session, call.client.id})
	delete(g.relayCalls, call.private)
	if call.client.method == "Target.createBrowserContext" {
		cx.creating--
	}
}

func (g *guard) takeContextSendLocked() [][]byte {
	out := g.contexts.send
	g.contexts.send = nil
	return out
}

func contextError(c *command, m message) []byte {
	out := map[string]any{"id": c.id, "error": m.Error}
	if c.session != "" {
		out["sessionId"] = c.session
	}
	return encode(out)
}

func contextResult(c *command, result map[string]any) []byte {
	out := map[string]any{"id": c.id, "result": result}
	if c.session != "" {
		out["sessionId"] = c.session
	}
	return encode(out)
}

func (g *guard) contextCreatedLocked(call *contextCall, m message) []byte {
	c := call.client
	if m.Error != nil {
		return contextError(c, m)
	}
	if call.void || !g.browserRouteLocked(c) {
		return refusal(c.id, c.session, refusedContextEnded)
	}
	res, ok := decodeObject(m.Result)
	id, _ := res["browserContextId"].(string)
	if !ok || id == "" || g.contexts.defaults[id] || g.liveContextLocked(id) || g.targetContextLocked(id) {
		return refusal(c.id, c.session, refusedContextAnswer)
	}
	cx := &g.contexts
	if cx.live == nil {
		cx.live = map[string]contextReceipt{}
	}
	cx.seq++
	cx.live[id] = contextReceipt{creator: call.creator, seq: cx.seq}
	return contextResult(c, map[string]any{"browserContextId": id})
}

func (g *guard) targetContextLocked(id string) bool {
	for _, t := range g.targets {
		if t.ctx == id {
			return true
		}
	}
	return false
}

func (g *guard) inventoryLocked(call *contextCall, m message) ([]string, map[string]bool, string, bool) {
	if m.Error != nil {
		return nil, nil, "", false
	}
	res, ok := decodeObject(m.Result)
	list, isList := res["browserContextIds"].([]any)
	if !ok || !isList {
		return nil, nil, "", false
	}
	listed := make(map[string]bool, len(list))
	var order []string
	for _, item := range list {
		id, _ := item.(string)
		if id == "" {
			return nil, nil, "", false
		}
		if !listed[id] {
			order = append(order, id)
		}
		listed[id] = true
	}
	def := ""
	if raw, present := res["defaultBrowserContextId"]; present {
		if def, _ = raw.(string); def == "" {
			return nil, nil, "", false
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
	for id, r := range cx.live {
		if id == def || r.seq <= call.asked && !listed[id] {
			delete(cx.live, id)
		}
	}
	return order, listed, def, true
}

func (g *guard) contextsListedLocked(call *contextCall, m message) []byte {
	c := call.client
	order, _, def, ok := g.inventoryLocked(call, m)
	if !ok {
		if m.Error != nil {
			return contextError(c, m)
		}
		return refusal(c.id, c.session, refusedContextAnswer)
	}
	kept := []any{}
	for _, id := range order {
		if g.liveContextLocked(id) {
			kept = append(kept, id)
		}
	}
	res := map[string]any{"browserContextIds": kept}
	if def != "" {
		res["defaultBrowserContextId"] = def
	}
	return contextResult(c, res)
}

func (g *guard) disposeCheckedLocked(call *contextCall, m message) []byte {
	c := call.client
	_, listed, def, ok := g.inventoryLocked(call, m)
	if !ok || !listed[call.target] || call.target == def || !g.browserRouteLocked(c) || len(g.contexts.calls) >= maxContextCalls {
		return refusal(c.id, c.session, refusedContext)
	}
	next := &contextCall{client: c, creator: call.creator, target: call.target}
	g.contexts.send = append(g.contexts.send, g.contextCallLocked(next, "Target.disposeBrowserContext", map[string]any{"browserContextId": call.target}, g.disposedLocked))
	return nil
}

func (g *guard) disposedLocked(call *contextCall, m message) []byte {
	if m.Error != nil {
		return contextError(call.client, m)
	}
	return contextResult(call.client, map[string]any{})
}

func (g *guard) noteBrowserParentLocked(id, parent string) {
	cx := &g.contexts
	if cx.parents == nil {
		cx.parents = map[string]string{}
	}
	if _, ok := cx.parents[id]; ok || len(cx.parents) < maxTombstones {
		cx.parents[id] = parent
	}
}

func (g *guard) descendsLocked(id, from string) bool {
	for range maxContextDepth {
		if id == from {
			return true
		}
		if id == "" {
			return false
		}
		if s := g.sessions[id]; s != nil {
			id = s.parent
		} else if p, ok := g.contexts.parents[id]; ok {
			id = p
		} else {
			return true
		}
	}
	return true
}

func (g *guard) retireContextsLocked(ending func(creator string) bool) {
	cx := &g.contexts
	for id, r := range cx.live {
		if r.creator != "" && ending(r.creator) {
			delete(cx.live, id)
		}
	}
	for _, call := range cx.calls {
		if call.client.method == "Target.createBrowserContext" && call.creator != "" && ending(call.creator) {
			call.void = true
		}
	}
}

func (g *guard) retireDetachLocked(c *command) {
	if len(g.contexts.live) == 0 && g.contexts.creating == 0 {
		return
	}
	if sid := c.str("sessionId"); sid != "" {
		g.retireContextsLocked(func(creator string) bool { return g.descendsLocked(creator, sid) })
		return
	}
	if _, named := c.params["targetId"]; named {
		g.retireContextsLocked(func(string) bool { return true })
	}
}

func (g *guard) forgetSessionContextsLocked(id string) {
	cx := &g.contexts
	if id == "" {
		return
	}
	if len(cx.live) > 0 || cx.creating > 0 {
		g.retireContextsLocked(func(creator string) bool { return g.descendsLocked(creator, id) })
	}
	for _, call := range cx.calls {
		if call.client.session == id {
			g.endContextCallLocked(call)
		}
	}
	delete(cx.parents, id)
}
