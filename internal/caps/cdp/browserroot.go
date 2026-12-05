package cdp

import (
	"encoding/json"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/protect"
)

type rootState int

const (
	rootUnread rootState = iota
	rootReading
	rootLive
	rootRetired
	rootFailed
)

const (
	maxRootWork = 64
	maxLiveCuts = 256
)

type dedicatedCandidate struct {
	parent string
	target string
}

type targetProof struct {
	ready chan struct{}
	done  bool
}

type browserRoot struct {
	state      rootState
	id         string
	call       callKey
	envelope   bool
	ended      map[string]bool
	endedOrder []string
	terminal   map[string]bool
	asks       map[callKey]bool
	candidates map[string]dedicatedCandidate
	issued     map[string]string
	sessions   map[string]bool
	revoked    map[string]bool
	revOrder   []string
	cut        map[string]bool
	cutOrder   []string
	liveCuts   int
	held       map[string][]byte
	proofs     map[string]*targetProof
}

func boundedSet(set map[string]bool, order []string, id string) (map[string]bool, []string) {
	if set == nil {
		set = map[string]bool{}
	}
	if id == "" || set[id] {
		return set, order
	}
	set[id] = true
	order = append(order, id)
	if len(order) > maxTombstones {
		delete(set, order[0])
		order = order[1:]
	}
	return set, order
}

func (g *guard) beginRootRead() []byte {
	g.mu.Lock()
	defer g.mu.Unlock()
	msg, c := g.newCallLocked("", "Target.getTargetInfo", nil, false)
	g.root.call = callKey{"", g.nextID}
	g.root.state = rootReading
	c.fn = g.rootAnswerLocked
	return msg
}

func (g *guard) endRootRead() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.root.state != rootReading {
		return
	}
	g.root.state = rootFailed
	if _, ok := g.relayCalls[g.root.call]; ok {
		delete(g.relayCalls, g.root.call)
		g.retireCallLocked(g.root.call, time.Now())
	}
	g.logf("cdp: the browser didn't name its own target on this socket; no browser target is shown")
}

func (g *guard) noteRootEnvelopeLocked(m *message, data []byte) {
	if g.root.state != rootReading || m.ID == nil || *m.ID != g.root.call.id {
		return
	}
	var top map[string]json.RawMessage
	if json.Unmarshal(data, &top) == nil {
		_, g.root.envelope = top["sessionId"]
	}
}

func (g *guard) rootAnswerLocked(m message) [][]byte {
	if g.root.state != rootReading || m.ID == nil || *m.ID != g.root.call.id {
		return nil
	}
	g.root.state = rootFailed
	if m.Error != nil || g.root.envelope || m.SessionID != "" {
		g.logf("cdp: the browser didn't name its own target on this socket; no browser target is shown")
		return nil
	}
	var r struct {
		TargetInfo *targetInfo `json:"targetInfo"`
	}
	if json.Unmarshal(m.Result, &r) != nil || r.TargetInfo == nil || r.TargetInfo.TargetID == "" || r.TargetInfo.Type != "browser" {
		g.logf("cdp: the browser named no browser target of its own on this socket; no browser target is shown")
		return nil
	}
	id := r.TargetInfo.TargetID
	if t := g.targets[id]; t != nil && (t.gone || t.typ != "browser") || g.root.ended[id] {
		g.logf("cdp: the browser's own target on this socket contradicts its record; no browser target is shown")
		return nil
	}
	g.root.state, g.root.id = rootLive, id
	g.root.ended, g.root.endedOrder = nil, nil
	return g.observeLocked(*r.TargetInfo)
}

func (g *guard) retireRootLocked(id, why string) {
	if id == "" {
		return
	}
	if g.root.state == rootReading {
		g.root.ended, g.root.endedOrder = boundedSet(g.root.ended, g.root.endedOrder, id)
		return
	}
	if g.root.state != rootLive || id != g.root.id {
		return
	}
	g.root.state = rootRetired
	g.root.terminal = map[string]bool{"Target.targetDestroyed": true, "Target.targetCrashed": true}
	for sid := range g.root.sessions {
		g.revokeRootSessionLocked(sid)
	}
	g.logf("cdp: the browser target of this socket is no longer shown why=%s", why)
}

func (g *guard) revokeRootSessionLocked(sid string) {
	delete(g.browserSessions, sid)
	delete(g.root.sessions, sid)
	if s := g.sessions[sid]; s != nil {
		s.refused = true
	}
	g.root.revoked, g.root.revOrder = boundedSet(g.root.revoked, g.root.revOrder, sid)
}

func (g *guard) noteRootRecordLocked(info targetInfo) {
	if info.TargetID != "" && info.TargetID == g.root.id && info.Type != "browser" {
		g.retireRootLocked(info.TargetID, "type-change")
	}
}

func (g *guard) rootLiveLocked(id string) bool {
	if g.lost || g.root.state != rootLive || id == "" || id != g.root.id {
		return false
	}
	t := g.targets[id]
	return t == nil || !t.gone && t.typ == "browser"
}

func (g *guard) visibleRootLocked(id string) bool {
	return !g.lost && id != "" && id == g.root.id && (g.root.state == rootLive || g.root.state == rootRetired)
}

func (g *guard) publishableIDLocked(id string) bool {
	if id == "" || g.visibleRootLocked(id) {
		return true
	}
	t := g.targets[id]
	return id != g.root.id && t != nil && t.typ != "" && t.typ != "browser"
}

func (g *guard) browserInfoShownLocked(info targetInfo) bool {
	if info.Type == "browser" {
		return g.rootLiveLocked(info.TargetID)
	}
	if info.TargetID != "" && info.TargetID == g.root.id {
		return false
	}
	t := g.targets[info.TargetID]
	return t == nil || t.typ != "browser"
}

func (g *guard) browserGoneShownLocked(method, id string, consume bool) bool {
	if id != "" && id == g.root.id {
		if g.lost || g.root.state != rootRetired || !g.root.terminal[method] {
			return false
		}
		if consume {
			delete(g.root.terminal, method)
		}
		return true
	}
	t := g.targets[id]
	return t != nil && t.typ != "" && t.typ != "browser"
}

func (g *guard) browserNameRuleLocked(c *command) string {
	id := c.str("targetId")
	if id == "" || g.rootLiveLocked(id) {
		return ""
	}
	if t := g.targets[id]; id == g.root.id || t != nil && t.typ == "browser" {
		g.logf("cdp: refused %s naming a browser target other than this socket's own", c.method)
		return protect.SurfaceReason()
	}
	return ""
}

func (g *guard) targetProofLocked(c *command) (pageVerdict, bool) {
	id := c.str("targetId")
	if id == "" || g.rootLiveLocked(id) {
		return pageVerdict{}, false
	}
	if t := g.targets[id]; t != nil && t.typ != "" {
		if t.gone {
			return pageVerdict{reply: missingTarget(c.id, c.session)}, true
		}
		return pageVerdict{}, false
	}
	if p := g.root.proofs[id]; p != nil {
		if !p.done {
			return pageVerdict{wait: p.ready}, true
		}
		delete(g.root.proofs, id)
		return pageVerdict{reply: missingTarget(c.id, c.session)}, true
	}
	if g.relaySession == "" || g.lost || len(g.root.proofs) >= maxRootWork {
		return pageVerdict{reply: refusal(c.id, c.session, protect.SurfaceReason())}, true
	}
	if g.root.proofs == nil {
		g.root.proofs = map[string]*targetProof{}
	}
	p := &targetProof{ready: make(chan struct{})}
	g.root.proofs[id] = p
	msg, call := g.newCallLocked(g.relaySession, "Target.getTargetInfo", map[string]any{"targetId": id}, false)
	k := callKey{g.relaySession, g.nextID}
	call.fn = func(m message) [][]byte {
		if p.done {
			return nil
		}
		p.done = true
		close(p.ready)
		var r struct {
			TargetInfo *targetInfo `json:"targetInfo"`
		}
		if m.Error != nil || json.Unmarshal(m.Result, &r) != nil || r.TargetInfo == nil || r.TargetInfo.TargetID != id || r.TargetInfo.Type == "" {
			return nil
		}
		return g.observeLocked(*r.TargetInfo)
	}
	time.AfterFunc(HistoryTimeout, func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		if !p.done {
			p.done = true
			close(p.ready)
			delete(g.relayCalls, k)
			g.retireCallLocked(k, time.Now())
		}
	})
	return pageVerdict{wait: p.ready, send: [][]byte{msg}}, true
}

func (g *guard) dedicatedRuleLocked() string {
	for k := range g.root.asks {
		if g.pending[k] != kindBrowserSession {
			delete(g.root.asks, k)
		}
	}
	if len(g.root.asks) >= maxRootWork {
		return "this connection has too many browser session requests outstanding"
	}
	return ""
}

func (g *guard) noteDedicatedAskLocked(k callKey) {
	if g.root.asks == nil {
		g.root.asks = map[callKey]bool{}
	}
	g.root.asks[k] = true
}

func (g *guard) askingLocked(parent string) bool {
	for k := range g.root.asks {
		if k.session == parent {
			return true
		}
	}
	return false
}

func (g *guard) grantRootSessionLocked(sid string) {
	g.browserSessions[sid] = true
	if g.root.sessions == nil {
		g.root.sessions = map[string]bool{}
	}
	g.root.sessions[sid] = true
}

func (g *guard) browserCutLocked(session string) bool {
	return session != "" && (g.root.cut[session] || g.root.revoked[session])
}

func (g *guard) cutBrowserSessionLocked(parent, session, target string) [][]byte {
	if session == "" || g.root.cut[session] || g.hidden[session] {
		return nil
	}
	g.root.cut, g.root.cutOrder = boundedSet(g.root.cut, g.root.cutOrder, session)
	g.root.liveCuts++
	g.noteHiddenLocked(session, target)
	g.addRefusedLocked(session)
	delete(g.browserSessions, session)
	delete(g.root.candidates, session)
	if s := g.sessions[session]; s != nil {
		s.refused = true
	}
	if g.root.liveCuts > maxLiveCuts {
		g.lost = true
		g.logf("cdp: too many browser attachments to detach; slicc stops watching this browser")
	}
	g.logf("cdp: detached a session on a browser target other than this socket's own target=%s session=%s", target, session)
	msg, _ := g.newCallLocked(parent, "Target.detachFromTarget", map[string]any{"sessionId": session}, false)
	return [][]byte{msg}
}

func (g *guard) forgetRootSessionLocked(id string) {
	if g.root.cut[id] && g.hidden[id] {
		g.root.liveCuts--
	}
	delete(g.root.candidates, id)
	delete(g.root.issued, id)
	delete(g.root.sessions, id)
	delete(g.root.held, id)
	for k := range g.root.asks {
		if k.session == id {
			delete(g.root.asks, k)
		}
	}
	for sid, c := range g.root.candidates {
		if c.parent == id {
			delete(g.root.candidates, sid)
		}
	}
}

func (g *guard) browserAttachEventLocked(parent, sid string, info targetInfo) ([][]byte, bool) {
	if info.Type != "browser" || sid == "" {
		return nil, false
	}
	if parent == "" && g.relaySession == "" {
		return nil, false
	}
	if g.browserGrantLocked(info.TargetID, parent) {
		return nil, false
	}
	if _, issued := g.root.issued[sid]; issued || g.browserSessions[sid] && !g.root.sessions[sid] {
		if g.sessions[sid] == nil {
			g.sessions[sid] = &session{id: sid, target: info.TargetID, parent: g.root.issued[sid], typ: "browser", at: time.Now()}
		}
		return nil, true
	}
	if !g.rootLiveLocked(info.TargetID) && g.askingLocked(parent) && len(g.root.candidates) < maxRootWork && !g.root.cut[sid] {
		if g.root.candidates == nil {
			g.root.candidates = map[string]dedicatedCandidate{}
		}
		g.root.candidates[sid] = dedicatedCandidate{parent: parent, target: info.TargetID}
		return nil, true
	}
	return g.cutBrowserSessionLocked(parent, sid, info.TargetID), true
}

func (g *guard) sweepCandidatesLocked(parent string) [][]byte {
	if g.askingLocked(parent) {
		return nil
	}
	var send [][]byte
	for sid, c := range g.root.candidates {
		if c.parent == parent {
			send = append(send, g.cutBrowserSessionLocked(c.parent, sid, c.target)...)
		}
	}
	return send
}

func (g *guard) browserReplyLocked(kind callKind, k callKey, attached string, m *message) (browserVerdict, bool) {
	if kind != kindBrowserSession && kind != kindAttach {
		return browserVerdict{}, false
	}
	res, ok := decodeObject(m.Result)
	sid, _ := res["sessionId"].(string)
	if kind == kindBrowserSession {
		delete(g.root.asks, k)
		v, refused := g.dedicatedReplyLocked(k, m, sid, m.Error == nil && ok)
		g.contextSettleSend = append(g.contextSettleSend, g.sweepCandidatesLocked(k.session)...)
		return v, refused
	}
	if m.Error != nil || !ok || sid == "" || sid == g.relaySession {
		return browserVerdict{}, false
	}
	return g.browserAttachReplyLocked(attached, m, sid)
}

func (g *guard) dedicatedReplyLocked(k callKey, m *message, sid string, success bool) (browserVerdict, bool) {
	if !success || sid == "" {
		return browserVerdict{}, false
	}
	refuse := browserVerdict{forward: refusal(*m.ID, m.SessionID, protect.SurfaceReason())}
	if g.browserCutLocked(sid) || g.root.sessions[sid] || g.gone[sid] {
		return refuse, true
	}
	if c, ok := g.root.candidates[sid]; ok {
		delete(g.root.candidates, sid)
		if c.parent != k.session {
			refuse.send = g.cutBrowserSessionLocked(c.parent, sid, c.target)
			return refuse, true
		}
		g.sessions[sid] = &session{id: sid, target: c.target, parent: k.session, typ: "browser", at: time.Now()}
	}
	if g.root.issued == nil {
		g.root.issued = map[string]string{}
	}
	g.root.issued[sid] = k.session
	return browserVerdict{}, false
}

func (g *guard) browserAttachReplyLocked(attached string, m *message, sid string) (browserVerdict, bool) {
	refuse := browserVerdict{forward: refusal(*m.ID, m.SessionID, protect.SurfaceReason())}
	if g.browserCutLocked(sid) {
		return refuse, true
	}
	t := g.targets[attached]
	if g.rootLiveLocked(attached) || attached != g.root.id && (t == nil || t.typ != "browser") {
		return browserVerdict{}, false
	}
	if !g.gone[sid] {
		refuse.send = g.cutBrowserSessionLocked(m.SessionID, sid, attached)
	}
	return refuse, true
}

func (g *guard) browserGrantLocked(target, parent string) bool {
	return g.rootLiveLocked(target) && (parent == "" || g.browserSessions[parent] && !g.sessionRefusedLocked(parent))
}

func (g *guard) browserTypedLocked(target, typ string) bool {
	t := g.targets[target]
	return typ == "browser" || t != nil && t.typ == "browser"
}

func (g *guard) heldBrowserRefusedLocked(h *heldSession) bool {
	if !g.browserTypedLocked(h.target, h.typ) {
		return false
	}
	t := g.targets[h.target]
	return t == nil || t.typ != h.typ || !g.browserGrantLocked(h.target, h.parent)
}

func (g *guard) heldHiddenLocked(h *heldSession) bool {
	if t := g.targets[h.target]; t != nil && t.originUnreadable {
		return true
	}
	return g.heldBrowserRefusedLocked(h)
}

func (g *guard) announceAttachReplyLocked(newAttach bool, target, sid string, out []byte) bool {
	if !newAttach {
		return false
	}
	g.sessions[sid].issueAnnouncement(out, true)
	return g.holdRootReplyLocked(target, sid, out)
}

func (g *guard) holdRootReplyLocked(target, sid string, out []byte) bool {
	if !g.rootLiveLocked(target) || sid == "" || len(g.root.held) >= maxRootWork {
		return false
	}
	if g.root.held == nil {
		g.root.held = map[string][]byte{}
	}
	g.root.held[sid] = out
	time.AfterFunc(LostGrace, func() {
		g.mu.Lock()
		out, ok := g.root.held[sid]
		delete(g.root.held, sid)
		flush := g.flushAsync
		g.mu.Unlock()
		if ok && flush != nil {
			flush(nil, [][]byte{out})
		}
	})
	return true
}

func (g *guard) takeRootReplyLocked(sid string) [][]byte {
	out, ok := g.root.held[sid]
	if !ok {
		return nil
	}
	delete(g.root.held, sid)
	return [][]byte{out}
}

func (g *guard) scrubBrowserRecords(m map[string]any) (replace []byte, drop, changed bool) {
	if !browserRecordCarrier(m) {
		return nil, false, false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.scrubBrowserLocked(m, 0)
}

func (g *guard) scrubIdentityLocked(obj map[string]any, keys ...string) bool {
	changed := false
	for _, key := range keys {
		if id, ok := obj[key].(string); ok && !g.publishableIDLocked(id) {
			delete(obj, key)
			changed = true
		}
	}
	return changed
}

func (g *guard) scrubInfoLocked(v any) (shown, changed bool) {
	obj, _ := v.(map[string]any)
	if obj == nil {
		return true, false
	}
	info, _ := toInfo(obj)
	if !g.browserInfoShownLocked(info) {
		return false, false
	}
	return true, g.scrubIdentityLocked(obj, "openerId", "parentId")
}

func (g *guard) scrubBrowserLocked(m map[string]any, depth int) (replace []byte, drop, changed bool) {
	method, _ := m["method"].(string)
	params, _ := m["params"].(map[string]any)
	result, _ := m["result"].(map[string]any)
	switch method {
	case "Target.targetCreated", "Target.targetInfoChanged", "Target.attachedToTarget":
		shown, edited := g.scrubInfoLocked(params["targetInfo"])
		return nil, !shown, edited
	case "Target.targetDestroyed", "Target.targetCrashed":
		id, _ := params["targetId"].(string)
		return nil, !g.browserGoneShownLocked(method, id, true), false
	case "Target.detachedFromTarget":
		return nil, false, g.scrubIdentityLocked(params, "targetId")
	case "Target.receivedMessageFromTarget":
		return g.scrubNestedLocked(params, depth)
	}
	if result == nil {
		return nil, false, false
	}
	if sid, _ := result["sessionId"].(string); g.browserCutLocked(sid) {
		return scrubbedRefusal(m), false, false
	}
	if info, present := result["targetInfo"]; present {
		shown, edited := g.scrubInfoLocked(info)
		if !shown {
			return scrubbedMissingTarget(m), false, false
		}
		changed = edited
	}
	list, ok := result["targetInfos"].([]any)
	if !ok {
		return nil, false, changed
	}
	kept := make([]any, 0, len(list))
	for _, item := range list {
		shown, edited := g.scrubInfoLocked(item)
		if shown {
			kept = append(kept, item)
		}
		changed = changed || edited
	}
	if len(kept) != len(list) {
		result["targetInfos"] = kept
		changed = true
	}
	return nil, false, changed
}

func (g *guard) scrubNestedLocked(params map[string]any, depth int) (replace []byte, drop, changed bool) {
	changed = g.scrubIdentityLocked(params, "targetId")
	raw, _ := params["message"].(string)
	inner, ok := decodeObject([]byte(raw))
	if !ok || depth > 4 || !browserRecordCarrier(inner) {
		return nil, depth > 4, changed
	}
	out, drop, edited := g.scrubBrowserLocked(inner, depth+1)
	switch {
	case drop:
		return nil, true, false
	case out != nil:
		params["message"] = string(out)
		return nil, false, true
	case edited:
		params["message"] = string(encode(inner))
		return nil, false, true
	}
	return nil, false, changed
}

func browserRecordCarrier(m map[string]any) bool {
	method, _ := m["method"].(string)
	params, _ := m["params"].(map[string]any)
	result, _ := m["result"].(map[string]any)
	switch method {
	case "Target.targetCreated", "Target.targetInfoChanged", "Target.attachedToTarget", "Target.targetDestroyed", "Target.targetCrashed", "Target.detachedFromTarget", "Target.receivedMessageFromTarget":
		return params != nil
	case "":
		_, info := result["targetInfo"]
		_, infos := result["targetInfos"]
		_, sid := result["sessionId"]
		return info || infos || sid
	}
	return false
}

func scrubbedID(m map[string]any) (int64, string) {
	var id int64
	if n, ok := m["id"].(json.Number); ok {
		id, _ = n.Int64()
	}
	session, _ := m["sessionId"].(string)
	return id, session
}

func scrubbedMissingTarget(m map[string]any) []byte {
	return missingTarget(scrubbedID(m))
}

func scrubbedRefusal(m map[string]any) []byte {
	id, session := scrubbedID(m)
	return refusal(id, session, protect.SurfaceReason())
}
