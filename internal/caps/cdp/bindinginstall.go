package cdp

import (
	"encoding/json"
	"fmt"
	"slices"
	"time"
)

const maxBindingText = 1024
const maxBindings = 128

const refusedBinding = "can't verify the binding in its ordinary isolated world"

type bindingWorld struct {
	world, name string
	main        bool
}
type bindingOwner struct{ sid, name string }

type bindingRealm struct {
	id                    int64
	unique, frame, loader string
}

type bindingRequest struct {
	key     callKey
	world   bindingWorld
	session *session
	waiting int
	failed  bool
	copies  []*bindingInstall
	realms  []bindingRealm
}

type bindingInstall struct {
	owner      bindingOwner
	main       bool
	session    *session
	context    *worldCtx
	id         int64
	unique     string
	place      bindingPlace
	rule       *bindingRequest
	waiters    []*bindingRequest
	scopedSent bool
	ack        bool
	call       callKey
	timer      *time.Timer
}

func mainBinding(c *command) bool {
	_, named := c.params["executionContextName"]
	_, numbered := c.params["executionContextId"]
	return !numbered && (!named || c.str("executionContextName") == "")
}

func scopedBindingID(c *command, main bool) int64 {
	if main || c.str("executionContextName") != "" {
		return 0
	}
	n, _ := c.params["executionContextId"].(json.Number)
	id, _ := n.Int64()
	return id
}

func (g *guard) addBindingLocked(c *command) pageVerdict {
	sid := c.session
	t := g.sessionTargetLocked(sid)
	main := mainBinding(c)
	id := scopedBindingID(c, main)
	if len(g.bindingRequests) >= maxBindings || t == nil || !main && !g.bindingRootReadyLocked(t) || g.sealedSessionLocked(sid) != nil || g.lockedContentEventsLocked(sid) && !g.rootBindingAdmittedLocked(sid, id) {
		g.bindingDiagLocked("admit", sid, id)
		return pageVerdict{reply: refusal(c.id, sid, refusedBinding)}
	}
	r := &bindingRequest{key: callKey{sid, c.id}, session: g.sessions[sid], world: bindingWorld{world: c.str("executionContextName"), name: c.str("name"), main: main}}
	if r.world.world == "" && !main {
		if !g.bindingPublishableLocked(sid, id) {
			g.bindingDiagLocked("publishable", sid, id)
			return pageVerdict{reply: refusal(c.id, sid, refusedBinding)}
		}
	} else {
		if r.session.bindingWorlds[r.world] == nil {
			if len(r.session.bindingWorlds) >= maxBindings {
				return pageVerdict{reply: refusal(c.id, sid, refusedBinding)}
			}
			if r.session.bindingWorlds == nil {
				r.session.bindingWorlds = map[bindingWorld]*bindingRequest{}
			}
			r.session.bindingWorlds[r.world] = r
		}
	}
	var send [][]byte
	if s := g.shown[t.id]; s != nil {
		for cid, sc := range s.contexts {
			if !r.matches(cid, sc, id) || !g.bindingPublishableLocked(sid, cid) {
				continue
			}
			msg := g.startBindingLocked(sid, cid, sc, r.world.name, r.session.bindingWorlds[r.world], r)
			if msg != nil {
				send = append(send, msg)
			}
		}
	}
	if r.waiting == 0 {
		g.bindingDiagLocked(fmt.Sprintf("nowait failed=%t copies=%d", r.failed, len(r.copies)), sid, id)
		return pageVerdict{reply: r.reply(g)}
	}
	if g.bindingRequests == nil {
		g.bindingRequests = map[callKey]*bindingRequest{}
	}
	g.bindingRequests[r.key] = r
	return pageVerdict{send: send}
}

func (r *bindingRequest) matches(cid int64, sc *worldCtx, id int64) bool {
	switch {
	case id != 0:
		return cid == id && (sc.defaultWorld || sc.isolated)
	case r.world.main:
		return sc.defaultWorld
	}
	return sc.name == r.world.world && !sc.defaultWorld && sc.isolated
}

func (r *bindingRequest) reply(g *guard) []byte {
	delete(g.bindingRequests, r.key)
	for _, i := range r.copies {
		if !i.ack || !i.current(g) {
			r.failed = true
		}
	}
	r.copies = nil
	if r.failed {
		g.bindingDiagLocked(fmt.Sprintf("reply copies=%d", len(r.copies)), r.key.session, 0)
		if r.session.bindingWorlds[r.world] == r {
			delete(r.session.bindingWorlds, r.world)
		}
		return refusal(r.key.id, r.key.session, refusedBinding)
	}
	return acknowledgement(r.key.id, r.key.session)
}

func (g *guard) startBindingLocked(sid string, id int64, sc *worldCtx, name string, rule, request *bindingRequest) []byte {
	owner := bindingOwner{sid, name}
	prior := sc.installed[owner]
	if prior != nil && prior.current(g) {
		if request != nil {
			if g.bindingPending[prior] {
				request.waiting++
				prior.waiters = append(prior.waiters, request)
			} else if !prior.ack {
				request.failed = true
			}
			request.copies = append(request.copies, prior)
		}
		return nil
	}
	if len(g.bindingPending) >= maxBindings || prior == nil && len(sc.installed) >= maxBindings {
		if request != nil {
			request.failed = true
		}
		return nil
	}
	i := &bindingInstall{owner: owner, main: sc.defaultWorld, session: g.sessions[sid], id: id, context: sc, unique: sc.unique, place: sc.bindings[sid], rule: rule}
	if sc.installed == nil {
		sc.installed = map[bindingOwner]*bindingInstall{}
	}
	sc.installed[owner] = i
	if request != nil {
		i.waiters = append(i.waiters, request)
		request.waiting++
		request.copies = append(request.copies, i)
	}
	if g.bindingPending == nil {
		g.bindingPending = map[*bindingInstall]bool{}
	}
	g.bindingPending[i] = true
	i.timer = g.afterFunc(HistoryTimeout, func() { g.expireBinding(i) })
	return i.readDocument(g, func(g *guard, _ message) []byte {
		available := "!(" + string(encode(name)) + " in this)"
		if i.rule != nil && slices.Contains(i.rule.realms, i.realm()) {
			available += " || " + i.functionCheck()
		}
		return i.check(g, available, i.install)
	})
}

func (i *bindingInstall) target() string {
	if i.session == nil {
		return ""
	}
	return i.session.target
}

func (i *bindingInstall) current(g *guard) bool {
	s := i.session
	sid := i.owner.sid
	if g.sessions[sid] != s || !g.bindingPublishableLocked(sid, i.id) || i.rule != nil && (s.bindingWorlds[i.rule.world] != i.rule || i.context.name != i.rule.world.world) {
		return false
	}
	sc := g.shown[s.target].contexts[i.id]
	if sc != i.context || sc.defaultWorld != i.main || !i.main && !sc.isolated || sc.unique != i.unique || sc.installed[i.owner] != i {
		return false
	}
	p := sc.bindings[sid]
	if i.ack {
		p.root.url = i.place.root.url
	}
	return p == i.place
}

func (g *guard) installedBindingLocked(sid string, id int64, name string) bool {
	if !g.bindingPublishableLocked(sid, id) {
		return false
	}
	i := g.shown[g.sessions[sid].target].contexts[id].installed[bindingOwner{sid, name}]
	return i != nil && i.ack && i.current(g)
}

type bindingStep func(*guard, message) []byte

func (i *bindingInstall) probe(g *guard, method string, params any, next bindingStep) []byte {
	msg := g.callbackLocked(i.owner.sid, method, params, func(m message) [][]byte {
		if m.Error == nil && i.current(g) {
			if out := next(g, m); out != nil {
				return [][]byte{out}
			}
		}
		if !i.ack {
			g.bindingDiagLocked(fmt.Sprintf("probe %s err=%s current=%t result=%.300s", method, m.Error, i.current(g), m.Result), i.owner.sid, i.id)
		}
		g.pendingPage = append(g.pendingPage, i.finish(g)...)
		return g.startupReleasesLocked(i.target(), i.id)
	})
	i.call = callKey{i.owner.sid, g.nextID}
	return msg
}

func (i *bindingInstall) check(g *guard, expr string, next bindingStep) []byte {
	return i.probe(g, "Runtime.evaluate", map[string]any{"uniqueContextId": i.unique, "expression": expr, "returnByValue": true, "throwOnSideEffect": true, "disableBreaks": true, "silent": true}, func(g *guard, m message) []byte {
		var out struct {
			Result struct {
				Type  string
				Value bool
			}
			ExceptionDetails json.RawMessage
		}
		if json.Unmarshal(m.Result, &out) != nil || out.ExceptionDetails != nil || out.Result.Type != "boolean" || !out.Result.Value {
			return nil
		}
		return next(g, m)
	})
}

func (i *bindingInstall) realm() bindingRealm {
	loader := i.place.root.loader
	if i.place.child != nil {
		loader = i.place.child.frame.LoaderID
	}
	return bindingRealm{i.id, i.unique, i.context.frame, loader}
}

func (i *bindingInstall) acknowledge(_ *guard, _ message) []byte {
	i.ack = true
	if r := i.rule; r != nil {
		realm := i.realm()
		if index := slices.Index(r.realms, realm); index >= 0 {
			r.realms = slices.Delete(r.realms, index, index+1)
		} else if len(r.realms) == maxBindings {
			r.realms = slices.Delete(r.realms, 0, 1)
		}
		r.realms = append(r.realms, realm)
	}
	return nil
}

func (i *bindingInstall) functionCheck() string {
	return "typeof this[" + string(encode(i.owner.name)) + "] === 'function'"
}

func (i *bindingInstall) install(g *guard, _ message) []byte {
	i.scopedSent = true
	return i.probe(g, "Runtime.addBinding", map[string]any{"executionContextId": i.id, "name": i.owner.name}, func(g *guard, m message) []byte {
		obj, ok := decodeObject(m.Result)
		if !ok || len(obj) != 0 {
			return nil
		}
		return i.check(g, i.functionCheck(), func(g *guard, _ message) []byte {
			return i.readDocument(g, i.acknowledge)
		})
	})
}

type bindingTree struct {
	Frame       confirmFrame
	ChildFrames []bindingTree
}

func (i *bindingInstall) readDocument(g *guard, next bindingStep) []byte {
	return i.probe(g, "Page.getFrameTree", nil, func(g *guard, m message) []byte {
		var out struct{ FrameTree bindingTree }
		if json.Unmarshal(m.Result, &out) != nil {
			return nil
		}
		root := out.FrameTree.Frame
		g.logf("cdp: bindingdiag tree id=%t parent=%t/%q loader=%t url=%t unreach=%t origin=%t originEq=%t children=%d", root.ID == i.session.target, root.ParentID == g.frameParentOfLocked(root.ID), g.frameParentOfLocked(root.ID), root.LoaderID == i.place.root.loader, root.URL == i.place.root.url, root.UnreachableURL != "", g.ordinaryOwnOrigin(root.SecurityOrigin), root.SecurityOrigin == i.place.root.target.securityOrigin, len(out.FrameTree.ChildFrames))
		if root.ID != i.session.target || root.ParentID != g.frameParentOfLocked(root.ID) || root.LoaderID != i.place.root.loader || root.URL != i.place.root.url || root.UnreachableURL != "" || !g.ordinaryOwnOrigin(root.SecurityOrigin) || root.SecurityOrigin != i.place.root.target.securityOrigin {
			return nil
		}
		node := &out.FrameTree
		if child := i.place.child; child != nil {
			children := g.targets[root.ID].bindingChildren
			var path []*bindingChild
			for c := child; c != nil && len(path) < maxFrameAncestors; c = children[c.frame.ParentID] {
				path = append(path, c)
				if c.frame.ParentID == root.ID {
					break
				}
			}
			for j := len(path) - 1; j >= 0; j-- {
				node = node.child(path[j].frame)
				if node == nil {
					return nil
				}
			}
		}
		if node.Frame.ID != i.context.frame {
			return nil
		}
		return next(g, m)
	})
}

func (n *bindingTree) child(frame confirmFrame) *bindingTree {
	for j := range n.ChildFrames {
		if n.ChildFrames[j].Frame == frame && frame.ParentID == n.Frame.ID {
			return &n.ChildFrames[j]
		}
	}
	return nil
}

func (i *bindingInstall) cancel(g *guard) {
	delete(g.bindingPending, i)
	delete(g.relayCalls, i.call)
	i.timer.Stop()
}

func (i *bindingInstall) finish(g *guard) [][]byte {
	i.cancel(g)
	if !i.scopedSent && i.context.installed[i.owner] == i {
		delete(i.context.installed, i.owner)
	}
	var replies [][]byte
	for _, r := range i.waiters {
		if !i.ack {
			r.failed = true
		}
		r.waiting--
		if r.waiting == 0 && g.sessions[i.owner.sid] == i.session {
			replies = append(replies, r.reply(g))
		}
	}
	i.waiters = nil
	return replies
}

func (g *guard) expireBinding(i *bindingInstall) {
	g.mu.Lock()
	var replies, send [][]byte
	if g.bindingPending[i] {
		replies = i.finish(g)
		send = g.startupReleasesLocked(i.target(), i.id)
	}
	flush := g.flushAsync
	g.mu.Unlock()
	if flush != nil && len(replies)+len(send) != 0 {
		flush(send, replies)
	}
}

func (g *guard) cancelBindingSessionLocked(sid string) {
	for i := range g.bindingPending {
		if i.owner.sid == sid {
			i.cancel(g)
		}
	}
	for k := range g.bindingRequests {
		if k.session == sid {
			delete(g.bindingRequests, k)
		}
	}
}

func (g *guard) removeBindingLocked(sid, name string) {
	s := g.sessions[sid]
	if s == nil {
		return
	}
	for w := range s.bindingWorlds {
		if w.name == name {
			delete(s.bindingWorlds, w)
		}
	}
	if shown := g.shown[s.target]; shown != nil {
		for _, sc := range shown.contexts {
			delete(sc.installed, bindingOwner{sid, name})
		}
	}
}

func (w bindingWorld) matches(sc *worldCtx) bool {
	if w.main {
		return sc.defaultWorld
	}
	return !sc.defaultWorld && sc.isolated && sc.name != "" && w.world == sc.name
}

func (g *guard) futureBindingsLocked(m *message) [][]byte {
	switch m.Method {
	case "Runtime.executionContextCreated", "Page.frameNavigated", "Page.frameStoppedLoading":
	default:
		return nil
	}
	target := g.worldTargetLocked(m.SessionID)
	if nt := g.navSessions[m.SessionID]; nt != nil {
		target = nt.target
	}
	shown := g.shown[target]
	if shown == nil || shown.full {
		return nil
	}
	var send [][]byte
	for sid, s := range g.sessions {
		if s.target != target || len(s.bindingWorlds) == 0 {
			continue
		}
		for id, sc := range shown.contexts {
			if !g.bindingPublishableLocked(sid, id) {
				continue
			}
			for w, r := range s.bindingWorlds {
				if !w.matches(sc) {
					continue
				}
				if msg := g.startBindingLocked(sid, id, sc, w.name, r, nil); msg != nil {
					send = append(send, msg)
				}
			}
		}
	}
	return send
}

func (g *guard) noteWorldCallLocked(c *command) {
	s := g.sessions[c.session]
	if c.method != "Page.createIsolatedWorld" || s == nil || len(s.worldCalls) >= maxWorlds {
		return
	}
	if s.worldCalls == nil {
		s.worldCalls = map[int64]bool{}
	}
	s.worldCalls[c.id] = true
}

func (g *guard) noteWorldReplyLocked(m *message, owned bool) {
	s := g.sessions[m.SessionID]
	if s == nil || !s.worldCalls[*m.ID] {
		return
	}
	delete(s.worldCalls, *m.ID)
	var out struct {
		ExecutionContextID int64 `json:"executionContextId"`
	}
	if !owned || m.Error != nil || json.Unmarshal(m.Result, &out) != nil || len(s.createdWorlds) >= maxWorlds {
		return
	}
	shown := g.shown[s.target]
	if shown == nil {
		return
	}
	sc := shown.contexts[out.ExecutionContextID]
	if sc == nil || sc.defaultWorld || !sc.isolated || sc.unique == "" {
		return
	}
	if s.createdWorlds == nil {
		s.createdWorlds = map[string]bool{}
	}
	s.createdWorlds[sc.unique] = true
}

func (g *guard) forgetCreatedWorldLocked(target, unique string) {
	if unique == "" {
		return
	}
	for _, s := range g.sessions {
		if s.target == target {
			delete(s.createdWorlds, unique)
		}
	}
}
