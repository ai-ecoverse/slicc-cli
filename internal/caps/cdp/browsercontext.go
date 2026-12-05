package cdp

import "github.com/ai-ecoverse/slicc-cli/internal/protect"

const refusedContext = "Target.disposeBrowserContext disposes only a live browser context this connection created"

type browserContexts struct {
	live     map[string]string
	defaults map[string]bool
}

func (g *guard) browserRouteLocked(session string) bool {
	return session == "" || g.browserSessions[session]
}

func (g *guard) liveContextLocked(id string) bool {
	_, ok := g.contexts.live[id]
	return id != "" && ok
}

func (g *guard) contextCreatedLocked(session string, res map[string]any) {
	id, _ := res["browserContextId"].(string)
	if id == "" || g.contexts.defaults[id] || !g.browserRouteLocked(session) || g.liveContextLocked(id) {
		return
	}
	for _, t := range g.targets {
		if t.ctx == id {
			return
		}
	}
	if g.contexts.live == nil {
		g.contexts.live = map[string]string{}
	}
	g.contexts.live[id] = session
}

func (g *guard) contextsListedLocked(res map[string]any) {
	def, ok := res["defaultBrowserContextId"].(string)
	for k := range res {
		if k != "browserContextIds" {
			delete(res, k)
		}
	}
	if ok && def != "" {
		if g.contexts.defaults == nil {
			g.contexts.defaults = map[string]bool{}
		}
		if len(g.contexts.defaults) < maxTombstones {
			g.contexts.defaults[def] = true
		}
		delete(g.contexts.live, def)
		res["defaultBrowserContextId"] = def
	}
	list, _ := res["browserContextIds"].([]any)
	kept := make([]any, 0, len(list))
	for _, item := range list {
		if id, _ := item.(string); g.liveContextLocked(id) {
			kept = append(kept, id)
		}
	}
	res["browserContextIds"] = kept
}

func (g *guard) disposeContextRule(c *command) string {
	if !g.browserRouteLocked(c.session) {
		return protect.SurfaceReason()
	}
	id, ok := c.params["browserContextId"].(string)
	if !ok || len(c.params) != 1 || !g.liveContextLocked(id) {
		return refusedContext
	}
	return ""
}

func (g *guard) beginDisposeLocked(c *command) string {
	if reason := g.disposeContextRule(c); reason != "" {
		return reason
	}
	delete(g.contexts.live, c.str("browserContextId"))
	return ""
}

func (g *guard) forgetSessionContextsLocked(session string) {
	if session == "" {
		return
	}
	for id, creator := range g.contexts.live {
		if creator == session {
			delete(g.contexts.live, id)
		}
	}
}
