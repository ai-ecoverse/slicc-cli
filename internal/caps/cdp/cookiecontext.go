package cdp

const (
	refusedCookieContext = "a cookie command may name only a live browser context this connection created, or the browser's current default context for a read or write, on the root connection or a browser session it attached"
	refusedCookieBatch   = "a cookie batch must be an array of cookie objects"
	refusedCookieAnswer  = "slicc can't check the browser's answer about cookies"
	refusedCookieChanged = "the browser context this cookie read named stopped being this connection's before the answer arrived"
)

var cookieContextMethods = commandSet(
	"Storage.getCookies", "Storage.setCookies", "Storage.clearCookies",
	"Network.getCookies", "Network.getAllCookies", "Network.setCookie", "Network.setCookies",
	"Network.deleteCookies", "Network.clearBrowserCookies", "Page.getCookies", "Page.deleteCookie",
)

var cookieDefaultMethods = commandSet(
	"Storage.getCookies", "Storage.setCookies", "Network.getCookies", "Network.getAllCookies", "Network.setCookie", "Network.setCookies",
)

type cookieRead struct {
	ctx string
	seq uint64
	gen uint64
	def bool
}

func (g *guard) cookieContextRuleLocked(c *command) string {
	if !cookieContextMethods[c.method] {
		return ""
	}
	raw, named := c.params["browserContextId"]
	if !named {
		return ""
	}
	id, _ := raw.(string)
	if !g.browserRouteLocked(c) {
		return refusedCookieContext
	}
	if id != "" && cookieDefaultMethods[c.method] && g.contexts.current == id {
		return ""
	}
	if !g.liveContextLocked(id) {
		return refusedCookieContext
	}
	return ""
}

func (g *guard) noteCookieReadLocked(k callKey, c *command) {
	delete(g.cookieReads, k)
	id, named := c.params["browserContextId"].(string)
	if resultKind(c.method) != kindCookies || !named {
		return
	}
	r := cookieRead{ctx: id}
	if live, ok := g.contexts.live[id]; ok && id != "" {
		r.seq = live.seq
	} else {
		r.def, r.gen = true, g.contexts.defGen
	}
	if g.cookieReads == nil {
		g.cookieReads = map[callKey]cookieRead{}
	}
	g.cookieReads[k] = r
}

func (g *guard) cookieReadAnswerLocked(k callKey, m *message) string {
	r, ok := g.cookieReads[k]
	delete(g.cookieReads, k)
	if !ok || m.Error != nil {
		return ""
	}
	if g.lost {
		return refusedLost
	}
	route := &command{session: k.session, sessionSet: k.session != ""}
	held := r.def && g.contexts.current == r.ctx && g.contexts.defGen == r.gen || !r.def && g.contexts.live[r.ctx].seq == r.seq && g.liveContextLocked(r.ctx)
	if !held || !g.browserRouteLocked(route) {
		return refusedCookieChanged
	}
	return ""
}

func (g *guard) scopedAnswerLocked(meta responseMeta, m *message, cookieReason string) []byte {
	switch {
	case meta.kind == kindSheetRead && m.Error == nil:
		a, ok := g.publicAssetLocked(m.SessionID, meta.sheet.key)
		if !ok || a != meta.sheet.asset {
			return refusal(*m.ID, m.SessionID, refusedBody)
		}
		return encode(m)
	case coverageKeys[meta.kind] != "" && m.Error == nil:
		return g.coverageReplyLocked(m, coverageKeys[meta.kind]).forward
	case meta.kind == kindCacheNames:
		return g.cacheNamesResponseLocked(m, meta.cacheNames).forward
	case meta.kind == kindDispose:
		return g.disposeAnswerLocked(m)
	case cookieReason != "":
		return refusal(*m.ID, m.SessionID, cookieReason)
	}
	return nil
}

func undecodedAnswer(kind callKind, m *message, data []byte) []byte {
	if kind == kindCookies {
		return refusal(*m.ID, m.SessionID, refusedCookieAnswer)
	}
	return data
}

func (g *guard) routeScopeRuleLocked(c *command) string {
	if reason := g.targetScopeRule(c); reason != "" {
		return reason
	}
	return g.cookieContextRuleLocked(c)
}
