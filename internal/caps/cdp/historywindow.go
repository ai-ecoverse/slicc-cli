package cdp

import "encoding/json"

type historyIntent struct {
	seen        bool
	loader, url string
}

func (i historyIntent) matches(loader, url, kind string) bool {
	if !i.seen {
		return true
	}
	if i.loader != "" {
		return i.loader == loader || kind == "BackForwardCacheRestore" && i.url == url
	}
	return i.url == "" || i.url == url
}

type historyWindow struct {
	baseline, loader, url, origin string
	private, client               historyIntent
	waiting, traversal            bool
	epoch                         uint64
	unique                        string
	context                       int64
	restores                      map[string]bool
	restoreFull                   bool
	displaced                     documentStamp
}

func (h *historyWindow) close() {
	h.loader, h.url, h.origin, h.unique = "", "", "", ""
	h.context = 0
	h.displaced = documentStamp{}
	h.epoch++
}

func (h *historyWindow) start(url, loader string, traversal, private bool) {
	h.close()
	h.waiting = true
	h.traversal = h.traversal || traversal
	i := &h.client
	if private {
		i = &h.private
	}
	if !i.seen || loader != "" || url != i.url {
		i.loader = loader
	}
	i.seen, i.url = true, url
}

func (h *historyWindow) matches(loader, url, kind string) bool {
	return !h.waiting || (h.private.seen || h.client.loader != "") && h.private.matches(loader, url, kind) && h.client.matches(loader, url, kind)
}

func (h *historyWindow) settle() {
	h.waiting, h.traversal = false, false
	h.private, h.client = historyIntent{}, historyIntent{}
}

func (g *guard) historyLockActive(nt *navTarget) bool {
	return nt != nil && nt.historyLocked && !g.ordinaryHistoryDocumentLocked(nt)
}

func (g *guard) ordinaryHistoryDocumentLocked(nt *navTarget) bool {
	h := &nt.window
	if h.loader == "" || h.waiting || nt.loaderID != h.loader || nt.documentURL != h.url || nt.securityOrigin != h.origin || nt.errorURL != "" {
		return false
	}
	if g.lost || g.leaseFrameReads || nt.documentsOnly || !nt.done || nt.failed || nt.session == "" || g.navSessions[nt.session] != nt || g.navTargets[nt.target] != nt {
		return false
	}
	if g.targetUnconfirmedLocked(nt.target) || g.framesProtectedLocked(nt.target) || g.frameUnderProtectedLocked(nt.target) {
		return false
	}
	t := g.targets[nt.target]
	return t != nil && !t.protected && !t.executingProtected && t.contextMark == nil && !t.originUnreadable && g.verifiedOwnOrdinaryLocked(t)
}

func (g *guard) historyWindowEventLocked(m *message) {
	switch m.Method {
	case "Runtime.executionContextCreated", "Runtime.executionContextsCleared", "Runtime.executionContextDestroyed":
		if nt := g.navSessions[m.SessionID]; nt != nil && nt == g.navTargets[nt.target] && nt.session == m.SessionID && !nt.failed {
			nt.trackHistoryContext(g.targets[nt.target], m, g.logf)
		}
		return
	case "Page.navigatedWithinDocument":
		if nt := g.navSessions[m.SessionID]; nt != nil && g.navTargets[nt.target] == nt && nt.session == m.SessionID {
			g.historySameDocumentLocked(nt, m)
		}
		return
	case "Network.requestWillBeSent", "Network.responseReceived":
		g.observeRestoreRequestLocked(m)
		return
	case "Page.frameStartedNavigating", "Page.frameRequestedNavigation", "Page.frameNavigated", "Page.documentOpened":
		g.historyPageEventLocked(m)
	}
}

func (g *guard) historyPageEventLocked(m *message) {
	id := g.frameObservationOwnerLocked(m.SessionID)
	nt := g.navTargets[id]
	if nt == nil || id == "" {
		return
	}
	var p navCommitParams
	h := &nt.window
	if json.Unmarshal(m.Params, &p) != nil {
		if nt.historyLocked {
			h.start("", "", true, m.SessionID == nt.session)
		}
		return
	}
	if m.Method == "Page.frameRequestedNavigation" || m.Method == "Page.frameStartedNavigating" {
		if nt.historyLocked && p.FrameID == id && !sameDocument[p.NavigationType] {
			private := m.SessionID == nt.session
			traversal := m.Method == "Page.frameRequestedNavigation" || p.NavigationType != "differentDocument"
			if !private && !traversal && h.loader != "" && p.LoaderID == h.loader && p.URL == h.url {
				return
			}
			h.start(p.URL, p.LoaderID, traversal, private)
			if traversal && g.o.Loaded(p.URL) {
				h.rememberRestore(p.LoaderID)
			}
		}
		return
	}
	g.observeHistoryCommitLocked(nt, m, p)
}

func (g *guard) observeHistoryCommitLocked(nt *navTarget, m *message, p navCommitParams) {
	h := &nt.window
	f := p.Frame
	if f.ID != nt.target || f.ParentID != "" && !nt.iframe {
		return
	}
	ordinary := f.LoaderID != "" && f.UnreachableURL == "" && g.ordinaryOwnOrigin(f.URL) && g.ordinaryOwnOrigin(f.SecurityOrigin)
	if h.loader != "" && (!ordinary || h.loader != f.LoaderID || h.url != f.URL || h.origin != f.SecurityOrigin) {
		h.close()
	}
	if m.Method == "Page.frameNavigated" && m.SessionID == nt.session && g.navSessions[m.SessionID] == nt {
		g.privateHistoryCommitLocked(nt, f, p.Type, ordinary)
	}
}

func (g *guard) privateHistoryCommitLocked(nt *navTarget, f confirmFrame, kind string, ordinary bool) {
	h := &nt.window
	old := h.baseline
	if old == "" {
		old = nt.loaderID
	}
	h.baseline = f.LoaderID
	if !nt.historyLocked || !nt.done || nt.failed || !h.matches(f.LoaderID, f.URL, kind) {
		return
	}
	if old == "" || old == f.LoaderID {
		return
	}
	h.settle()
	if ordinary {
		h.loader, h.url, h.origin = f.LoaderID, f.URL, f.SecurityOrigin
		if t := g.targets[nt.target]; t != nil && t.typ == "page" && g.o.Loaded(g.childFrames[t.id]) {
			g.forgetChildFrameLocked(t.id)
		}
	}
}

func (g *guard) snapshotHistoryBaselineLocked(nt *navTarget, m message, issued int) {
	if nt.window.baseline != "" || issued != nt.commits || m.Error != nil {
		return
	}
	var r struct{ FrameTree struct{ Frame confirmFrame } }
	if json.Unmarshal(m.Result, &r) == nil && r.FrameTree.Frame.ID == nt.target && (r.FrameTree.Frame.ParentID == "" || nt.iframe) {
		nt.window.baseline = r.FrameTree.Frame.LoaderID
	}
}

func (nt *navTarget) trackHistoryContext(t *target, m *message, probeLog func(string, ...any)) {
	h := &nt.window
	if h.loader == "" {
		if m.Method == "Runtime.executionContextCreated" && nt.historyLocked {
			var p struct{ Context execContext }
			if json.Unmarshal(m.Params, &p) == nil && defaultContextOf(p.Context, t) {
				probeLog("probe: default context before the history window settled target=%s waiting=%t loader=%s origin=%s", nt.target, h.waiting, nt.loaderID, p.Context.Origin)
			}
		}
		return
	}
	switch m.Method {
	case "Runtime.executionContextCreated":
		var p struct{ Context execContext }
		if json.Unmarshal(m.Params, &p) == nil && defaultContextOf(p.Context, t) {
			h.unique, h.context = "", 0
			if p.Context.Origin == h.origin && p.Context.UniqueID != "" && nt.loaderID == h.loader {
				h.unique, h.context = p.Context.UniqueID, p.Context.ID
			}
		}
	case "Runtime.executionContextsCleared":
		h.unique, h.context = "", 0
	case "Runtime.executionContextDestroyed":
		var p struct {
			ID     int64  `json:"executionContextId"`
			Unique string `json:"executionContextUniqueId"`
		}
		if json.Unmarshal(m.Params, &p) != nil || p.ID == h.context || p.Unique != "" && p.Unique == h.unique {
			h.unique, h.context = "", 0
		}
	}
}

func (g *guard) bindHistoryCommandLocked(c *command) string {
	s := g.sessions[c.session]
	if s == nil {
		return ""
	}
	nt := g.navTargets[s.target]
	if nt == nil || !nt.historyLocked {
		return ""
	}
	if (c.method == "Page.reload" || c.method == "Page.navigateToHistoryEntry") && !g.historyLockActive(nt) {
		nt.window.start("", "", true, false)
		return ""
	}
	if !g.ordinaryHistoryDocumentLocked(nt) {
		return ""
	}
	return g.bindHistoryReadLocked(c, nt)
}

func (g *guard) bindHistoryReadLocked(c *command, nt *navTarget) string {
	if c.method != "Runtime.evaluate" && c.method != "Runtime.callFunctionOn" || c.str("uniqueContextId") != "" || c.method == "Runtime.callFunctionOn" && c.str("objectId") != "" {
		return ""
	}
	key := "contextId"
	if c.method == "Runtime.callFunctionOn" {
		key = "executionContextId"
	}
	h := &nt.window
	if n, has := c.params[key]; has {
		num, ok := n.(json.Number)
		if !ok {
			return refusedHistory
		}
		i, err := num.Int64()
		if err != nil {
			return refusedHistory
		}
		if i != h.context {
			shown := g.shown[nt.target]
			if shown == nil {
				return refusedHistory
			}
			sc := shown.contexts[i]
			if sc == nil || sc.unique == "" || !sc.seen[c.session] {
				return refusedHistory
			}
			delete(c.params, key)
			c.params["uniqueContextId"] = sc.unique
			return ""
		}
	}
	if h.unique == "" {
		g.logf("probe: history read refused without a recorded default context target=%s method=%s windowLoader=%s loader=%s defaultUnique=%t defaultLoader=%s commits=%d", nt.target, c.method, h.loader, nt.loaderID, nt.defaultUnique != "", nt.defaultLoader, nt.commits)
		return refusedHistory
	}
	if c.params == nil {
		c.params = map[string]any{}
	}
	delete(c.params, key)
	c.params["uniqueContextId"] = h.unique
	return ""
}
