package cdp

import (
	"sort"
	"time"
)

const (
	refusedSession        = "slicc doesn't know which target this session belongs to"
	missingSessionMessage = "Session with given id not found."
)

func (g *guard) sessionKnownLocked(id string) bool {
	return id == "" || id == g.relaySession || g.sessions[id] != nil || g.held[id] != nil || g.hidden[id] || g.refused[id] || g.browserSessions[id] || g.navSessions[id] != nil || g.sealedTabs[id] != nil
}

func (g *guard) sessionWait(sessionID string) <-chan struct{} {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.sessionKnownLocked(sessionID) {
		return g.navWaitLocked(sessionID)
	}
	if g.gone[sessionID] {
		return nil
	}
	u := g.unknown[sessionID]
	if u == nil {
		u = &navTarget{ready: make(chan struct{}), start: time.Now()}
		g.ownNav(u)
		u.awayAt = g.reads.away(u.start)
		g.unknown[sessionID] = u
		g.invalidatePlacement()
		g.armUnknownLocked(sessionID, u, u.start)
		g.logf("cdp: holding commands on a session slicc doesn't know yet")
	}
	if u.done {
		return nil
	}
	return u.ready
}

func (g *guard) browserScope(sessionID string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return sessionID == "" || g.browserSessions[sessionID]
}

func (g *guard) commandWait(c *command) <-chan struct{} {
	if w := c.windowWrite; w != nil {
		select {
		case <-w.ready:
		default:
			return w.ready
		}
	}
	if g.startsUnheld(c) {
		return nil
	}
	if !g.browserScope(c.session) {
		return g.sessionWait(c.session)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	id := c.str("targetId")
	if ch := g.proofWaitLocked(c); ch != nil {
		return ch
	}
	if ch := g.heldIframeWaitLocked(c); ch != nil {
		return ch
	}
	if t := g.targets[id]; heldIframeMethods[c.method] && t != nil && t.originProbe != nil {
		return t.originProbe.ready
	}
	if exemptKeys[c.method]["targetId"] || g.sealedLocked(id) {
		return nil
	}
	nt := g.navTargets[id]
	if nt == nil || g.targetProtectedLocked(id) || nt.confirm == nil || nt.confirm.done {
		return nil
	}
	return nt.confirm.ready
}

func (g *guard) awaitCommand(c *command, ready, done <-chan struct{}) {
	for ready != nil {
		select {
		case <-ready:
			ready = g.commandWait(c)
		case <-done:
			return
		}
	}
}

func (g *guard) resolveUnknownLocked() {
	g.resolveHeldWaitsLocked()
	for id, u := range g.unknown {
		if g.sessionKnownLocked(id) {
			delete(g.unknown, id)
			g.invalidatePlacement()
			u.settle(false)
		}
	}
}

func (g *guard) forgetUnknown(sessionID string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if u := g.unknown[sessionID]; u != nil && u.done {
		delete(g.unknown, sessionID)
		g.invalidatePlacement()
	}
}

func (g *guard) unknownCheckLocked(sessionID string) string {
	if g.sessionKnownLocked(sessionID) {
		return ""
	}
	if g.gone[sessionID] {
		return missingSessionMessage
	}
	if u := g.unknown[sessionID]; u != nil {
		if !u.done {
			return ""
		}
		return missingSessionMessage
	}
	return missingSessionMessage
}

func (g *guard) goneLocked(id string) {
	if id == "" || g.gone[id] {
		return
	}
	g.gone[id] = true
	g.invalidatePlacement()
	g.goneOrder = append(g.goneOrder, id)
	if len(g.goneOrder) > maxRefused {
		delete(g.gone, g.goneOrder[0])
		g.invalidatePlacement()
		g.goneOrder = g.goneOrder[1:]
	}
}

func (g *guard) sessionHasAncestorLocked(id, ancestor string) bool {
	seen := map[string]bool{}
	for id != "" && !seen[id] {
		if id == ancestor {
			return true
		}
		seen[id] = true
		if s := g.sessions[id]; s != nil {
			id = s.parent
			continue
		}
		if h := g.held[id]; h != nil {
			id = h.parent
			continue
		}
		return false
	}
	return false
}

func (g *guard) sessionParentDepthLocked(id string) int {
	depth := 0
	seen := map[string]bool{}
	for id != "" && !seen[id] {
		seen[id] = true
		depth++
		if s := g.sessions[id]; s != nil {
			id = s.parent
			continue
		}
		if h := g.held[id]; h != nil {
			id = h.parent
			continue
		}
		break
	}
	return depth
}

func (g *guard) takePendingMissingLocked(session string) [][]byte {
	if session == "" {
		return nil
	}
	var keys []callKey
	for k := range g.pending {
		if k.session == session {
			keys = append(keys, k)
		}
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i].id < keys[j].id })
	out := make([][]byte, 0, len(keys))
	for _, k := range keys {
		out = append(out, missingSession(k.id, k.session))
	}
	return append(out, g.missingContextCallsLocked(session)...)
}

func (g *guard) detachEventLocked(id, target, envelope string) []byte {
	params := map[string]any{"sessionId": id}
	if target != "" {
		params["targetId"] = target
	}
	m := map[string]any{"method": "Target.detachedFromTarget", "params": params}
	if envelope != "" {
		m["sessionId"] = envelope
	}
	return encode(m)
}

func (g *guard) forgetOrphanLocked(id string, shown bool, target string) (page, send [][]byte) {
	if shown {
		envelope := ""
		if s := g.sessions[id]; s != nil {
			envelope = s.parent
		}
		page = append(page, g.detachEventLocked(id, target, envelope))
	}
	if h := g.held[id]; h != nil {
		delete(g.held, id)
		g.invalidatePlacement()
		send = append(send, g.hideLocked(h)...)
		if !shown {
			delete(g.refused, h.id)
			g.invalidatePlacement()
		}
	}
	if g.hidden[id] {
		delete(g.hidden, id)
		g.invalidatePlacement()
		delete(g.hiddenOwner, id)
		g.invalidatePlacement()
	}
	page = append(page, g.takePendingMissingLocked(id)...)
	g.navDetachedLocked(id)
	if u := g.unknown[id]; u != nil {
		if u.reason == "" {
			u.reason = missingSessionMessage
		}
		u.settle(true)
		delete(g.unknown, id)
		g.invalidatePlacement()
	}
	g.forgetSessionLocked(id)
	return page, send
}

func (g *guard) cascadeOrphansLocked(parent string) (page, send [][]byte) {
	if parent == "" {
		return nil, nil
	}
	type node struct {
		id     string
		depth  int
		shown  bool
		target string
	}
	var nodes []node
	seen := map[string]bool{}
	for id, s := range g.sessions {
		if id == parent || seen[id] || !g.sessionHasAncestorLocked(id, parent) {
			continue
		}
		seen[id] = true
		nodes = append(nodes, node{id: id, depth: g.sessionParentDepthLocked(id), shown: true, target: s.target})
	}
	for id, h := range g.held {
		if id == parent || seen[id] || !g.sessionHasAncestorLocked(id, parent) {
			continue
		}
		seen[id] = true
		nodes = append(nodes, node{id: id, depth: g.sessionParentDepthLocked(id), shown: false, target: h.target})
	}
	for id := range g.hidden {
		if id == parent || seen[id] || !g.sessionHasAncestorLocked(id, parent) {
			continue
		}
		seen[id] = true
		nodes = append(nodes, node{id: id, depth: g.sessionParentDepthLocked(id), shown: false})
	}
	sort.Slice(nodes, func(i, j int) bool {
		if nodes[i].depth == nodes[j].depth {
			return nodes[i].id < nodes[j].id
		}
		return nodes[i].depth > nodes[j].depth
	})
	for _, n := range nodes {
		p, s := g.forgetOrphanLocked(n.id, n.shown, n.target)
		page = append(page, p...)
		send = append(send, s...)
	}
	return page, send
}
