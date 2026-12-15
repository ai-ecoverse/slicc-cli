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
	maxTargetProofs = 64
	maxProofID      = 256
)

type targetProof struct {
	id    string
	key   callKey
	ready chan struct{}
	timer *time.Timer
	done  bool
	ended bool
}

type browserRoot struct {
	state    rootState
	id       string
	call     callKey
	envelope bool
	ended    map[string]bool
	overflow bool
	sessions map[string]bool
	revoked  map[string]bool
	revOrder []string
	proofs   map[string]*targetProof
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
	g.root.ended = nil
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
	ended, overflow := g.root.ended, g.root.overflow
	g.root.ended = nil
	if m.Error != nil || g.root.envelope || m.SessionID != "" || overflow {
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
	if t := g.targets[id]; t != nil && (t.gone || t.typ != "browser") || ended[id] {
		g.logf("cdp: the browser's own target on this socket contradicts its record; no browser target is shown")
		return nil
	}
	g.root.state, g.root.id = rootLive, id
	return g.observeLocked(*r.TargetInfo)
}

func (g *guard) retireRootLocked(id, why string) {
	if id == "" {
		return
	}
	if p := g.root.proofs[id]; p != nil {
		p.ended = true
	}
	if g.root.state == rootReading {
		if len(g.root.ended) >= maxTombstones {
			g.root.overflow = true
			return
		}
		if g.root.ended == nil {
			g.root.ended = map[string]bool{}
		}
		g.root.ended[id] = true
		return
	}
	if g.root.state != rootLive || id != g.root.id {
		return
	}
	g.root.state = rootRetired
	for sid := range g.root.sessions {
		g.revokeRootSessionLocked(sid)
	}
	g.logf("cdp: the browser target of this socket is no longer shown why=%s", why)
}

func (g *guard) revokeRootSessionLocked(sid string) {
	for child, s := range g.sessions {
		if s.parent == sid && child != sid && (g.browserSessions[child] || s.typ == "browser") && !g.root.revoked[child] {
			g.revokeRootSessionLocked(child)
		}
	}
	delete(g.browserSessions, sid)
	g.invalidatePlacement()
	delete(g.root.sessions, sid)
	if s := g.sessions[sid]; s != nil {
		s.refused = true
		g.invalidatePlacement()
	}
	if g.root.revoked == nil {
		g.root.revoked = map[string]bool{}
	}
	if !g.root.revoked[sid] {
		g.root.revoked[sid] = true
		g.root.revOrder = append(g.root.revOrder, sid)
		if len(g.root.revOrder) > maxTombstones {
			delete(g.root.revoked, g.root.revOrder[0])
			g.root.revOrder = g.root.revOrder[1:]
		}
	}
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

func (g *guard) browserRecordLocked(id string) bool {
	t := g.targets[id]
	return id != "" && (id == g.root.id || t != nil && t.typ == "browser")
}

func (g *guard) publishableIDLocked(id string) bool {
	if id == "" || g.rootLiveLocked(id) {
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

func (g *guard) browserGoneShownLocked(id string) bool {
	t := g.targets[id]
	return id != g.root.id && t != nil && t.typ != "" && t.typ != "browser"
}

func (g *guard) browserNameRuleLocked(c *command) string {
	id := c.str("targetId")
	if id == "" || g.rootLiveLocked(id) {
		return ""
	}
	if g.browserRecordLocked(id) {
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
	t := g.targets[id]
	if p := c.proof; p != nil && p.done {
		if t != nil && t.typ != "" && !t.gone {
			return pageVerdict{}, false
		}
		return pageVerdict{reply: missingTarget(c.id, c.session)}, true
	}
	if t != nil && t.typ != "" {
		if t.gone {
			return pageVerdict{reply: missingTarget(c.id, c.session)}, true
		}
		return pageVerdict{}, false
	}
	if p := g.root.proofs[id]; p != nil {
		c.proof = p
		return pageVerdict{wait: p.ready}, true
	}
	if len(id) > maxProofID || g.relaySession == "" || g.lost || len(g.root.proofs) >= maxTargetProofs {
		return pageVerdict{reply: refusal(c.id, c.session, protect.SurfaceReason())}, true
	}
	return g.startTargetProofLocked(c, id)
}

func (g *guard) startTargetProofLocked(c *command, id string) (pageVerdict, bool) {
	if g.root.proofs == nil {
		g.root.proofs = map[string]*targetProof{}
	}
	p := &targetProof{id: id, ready: make(chan struct{})}
	g.root.proofs[id] = p
	c.proof = p
	msg, call := g.newCallLocked(g.relaySession, "Target.getTargetInfo", map[string]any{"targetId": id}, false)
	p.key = callKey{g.relaySession, g.nextID}
	call.fn = func(m message) [][]byte {
		var r struct {
			TargetInfo *targetInfo `json:"targetInfo"`
		}
		if m.Error != nil || json.Unmarshal(m.Result, &r) != nil || r.TargetInfo == nil || r.TargetInfo.TargetID != id || r.TargetInfo.Type == "" {
			return g.settleTargetProofLocked(p, nil)
		}
		return g.settleTargetProofLocked(p, r.TargetInfo)
	}
	p.timer = g.afterFunc(HistoryTimeout, func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.settleTargetProofLocked(p, nil)
	})
	return pageVerdict{wait: p.ready, send: [][]byte{msg}}, true
}

func (g *guard) settleTargetProofLocked(p *targetProof, info *targetInfo) [][]byte {
	if p.done {
		return nil
	}
	p.done = true
	close(p.ready)
	if p.timer != nil {
		p.timer.Stop()
	}
	if g.root.proofs[p.id] == p {
		delete(g.root.proofs, p.id)
	}
	if _, waiting := g.relayCalls[p.key]; waiting {
		delete(g.relayCalls, p.key)
		g.retireCallLocked(p.key, time.Now())
	}
	if info == nil || p.ended || g.targets[p.id] != nil {
		return nil
	}
	return g.observeLocked(*info)
}

func (g *guard) proofWaitLocked(c *command) <-chan struct{} {
	if p := c.proof; p != nil {
		if p.done {
			return nil
		}
		return p.ready
	}
	id := c.str("targetId")
	if t := g.targets[id]; id == "" || t != nil && t.typ != "" {
		return nil
	}
	if p := g.root.proofs[id]; p != nil {
		c.proof = p
		return p.ready
	}
	return nil
}

func (g *guard) closeTargetProofsLocked() {
	for _, p := range g.root.proofs {
		g.settleTargetProofLocked(p, nil)
	}
}

func (g *guard) grantRootSessionLocked(sid string) {
	g.browserSessions[sid] = true
	g.invalidatePlacement()
	if g.root.sessions == nil {
		g.root.sessions = map[string]bool{}
	}
	g.root.sessions[sid] = true
}

func (g *guard) browserRevokedLocked(session string) bool {
	return session != "" && g.root.revoked[session]
}

func (g *guard) forgetRootSessionLocked(id string) {
	delete(g.root.sessions, id)
}

func (g *guard) liveBrowserParentLocked(parent string) bool {
	if g.lost {
		return false
	}
	if parent == "" {
		return true
	}
	return g.browserSessions[parent] && !g.gone[parent] && !g.sessionRefusedLocked(parent) && !g.root.revoked[parent]
}

type binding int

const (
	bindConflict binding = iota
	bindFresh
	bindSame
)

func (g *guard) reservedLocked(sid string) bool {
	for _, dc := range g.docInflight {
		if dc != nil && dc.holds[sid] != nil {
			return true
		}
	}
	return false
}

func (g *guard) sessionSpentLocked(sid string) bool {
	return g.gone[sid] || g.hidden[sid] || g.refused[sid] || g.held[sid] != nil || g.docFailed[sid] || g.reservedLocked(sid)
}

func (g *guard) browserInvolvedLocked(sid, target, typ string) bool {
	s := g.sessions[sid]
	t := g.targets[target]
	return typ == "browser" || g.browserSessions[sid] || g.root.sessions[sid] || s != nil && s.typ == "browser" || t != nil && !t.gone && t.typ == "browser"
}

func (g *guard) bindingLocked(sid, parent, target, typ string) binding {
	if sid == "" || sid == g.relaySession || g.navSessions[sid] != nil || g.sealedTabs[sid] != nil || g.iframeReaders[sid] != nil {
		return bindConflict
	}
	if !g.browserInvolvedLocked(sid, target, typ) {
		return bindFresh
	}
	t := g.targets[target]
	if typ != "browser" || t != nil && !t.gone && t.typ != "browser" {
		return bindConflict
	}
	if g.sessionSpentLocked(sid) || !g.liveBrowserParentLocked(parent) {
		return bindConflict
	}
	s := g.sessions[sid]
	if s == nil {
		if g.browserSessions[sid] {
			return bindConflict
		}
		return bindFresh
	}
	if s.typ == "browser" && s.parent == parent && !s.refused && g.browserSessions[sid] && (target == "" || s.target == target) {
		return bindSame
	}
	return bindConflict
}

func (g *guard) issuedSessionLocked(sid string) bool {
	return sid != "" && !g.hidden[sid] && (g.sessions[sid] != nil || g.browserSessions[sid] || g.sealedTabs[sid] != nil)
}

func (g *guard) unownedEnvelopeLocked(m *message) bool {
	if m.ID != nil || m.SessionID == "" || m.SessionID == g.relaySession || g.navSessions[m.SessionID] != nil || m.Method == "Target.detachedFromTarget" {
		return false
	}
	return !g.sessionKnownLocked(m.SessionID) && g.iframeReaders[m.SessionID] == nil
}

func (g *guard) browserAnnouncementLocked(m *message, sid string, waiting bool, info targetInfo, data []byte, send [][]byte) browserVerdict {
	if g.relaySession == "" || !g.rootLiveLocked(info.TargetID) {
		return browserVerdict{send: send}
	}
	switch g.bindingLocked(sid, m.SessionID, info.TargetID, "browser") {
	case bindFresh:
		g.sessions[sid] = &session{id: sid, target: info.TargetID, parent: m.SessionID, typ: "browser", waiting: waiting, at: time.Now()}
		g.invalidatePlacement()
		g.grantRootSessionLocked(sid)
		send = append(send, g.touchLocked(info.TargetID, info.Type)...)
	case bindSame:
	default:
		g.logf("cdp: dropped an announcement of this socket's browser target with a session that is already bound session=%s", sid)
		return browserVerdict{send: send}
	}
	return browserVerdict{forward: data, send: send}
}

func (g *guard) browserReplyLocked(kind callKind, k callKey, attached string, m *message) (browserVerdict, bool) {
	if m.Error != nil || kind != kindBrowserSession && kind != kindAttach {
		return browserVerdict{}, false
	}
	res, ok := decodeObject(m.Result)
	if !ok {
		return browserVerdict{}, false
	}
	sid, _ := res["sessionId"].(string)
	refuse := browserVerdict{forward: refusal(*m.ID, m.SessionID, protect.SurfaceReason())}
	if kind == kindAttach {
		typ := ""
		if t := g.targets[attached]; t != nil {
			typ = t.typ
		}
		if g.browserRecordLocked(attached) {
			typ = "browser"
			if !g.rootLiveLocked(attached) {
				return refuse, true
			}
		}
		if g.bindingLocked(sid, m.SessionID, attached, typ) == bindConflict {
			return refuse, true
		}
		return browserVerdict{}, false
	}
	switch g.bindingLocked(sid, k.session, "", "browser") {
	case bindFresh:
		g.sessions[sid] = &session{id: sid, parent: k.session, typ: "browser", at: time.Now()}
		g.invalidatePlacement()
	case bindSame:
	default:
		return refuse, true
	}
	return browserVerdict{}, false
}

func (g *guard) browserGrantLocked(target, parent string) bool {
	return g.rootLiveLocked(target) && g.liveBrowserParentLocked(parent)
}

func (g *guard) browserTypedLocked(target, typ string) bool {
	t := g.targets[target]
	return typ == "browser" || t != nil && t.typ == "browser"
}

func (g *guard) heldBrowserRefusedLocked(h *heldSession) bool {
	if g.bindingLocked(h.id, h.parent, h.target, h.typ) == bindConflict {
		return true
	}
	if !g.browserTypedLocked(h.target, h.typ) {
		return false
	}
	t := g.targets[h.target]
	return t == nil || t.typ != h.typ || !g.browserGrantLocked(h.target, h.parent)
}

func (g *guard) docConfirmBrowserLocked(dc *docConfirm) bool {
	for _, h := range dc.holds {
		if g.browserTypedLocked(dc.target, h.typ) {
			return true
		}
	}
	return g.browserTypedLocked(dc.target, "")
}

func (g *guard) docHoldConflictLocked(dc *docConfirm, sid string, h *docHold) bool {
	typ := h.typ
	if t := g.targets[dc.target]; t != nil && t.typ != "" {
		typ = t.typ
	}
	if g.bindingLocked(sid, h.parent, dc.target, typ) != bindConflict {
		return false
	}
	g.logf("cdp: dropped a held attachment whose session is bound otherwise session=%s", sid)
	if h.hasReply {
		g.pendingPage = append(g.pendingPage, refusal(h.replyID, h.replySid, protect.SurfaceReason()))
	}
	return true
}

func (g *guard) heldHiddenLocked(h *heldSession) bool {
	if t := g.targets[h.target]; t != nil && t.originUnreadable {
		return true
	}
	return g.heldBrowserRefusedLocked(h)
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
		return nil, !g.browserGoneShownLocked(id), false
	case "Target.detachedFromTarget":
		return nil, false, g.scrubIdentityLocked(params, "targetId")
	case "Target.receivedMessageFromTarget":
		return g.scrubNestedLocked(params, depth)
	}
	if result == nil {
		return nil, false, false
	}
	if sid, _ := result["sessionId"].(string); g.browserRevokedLocked(sid) {
		return scrubbedRefusal(m), false, false
	}
	if id, _ := result["targetId"].(string); id != "" && g.browserRecordLocked(id) && !g.rootLiveLocked(id) {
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
	if method, _ := inner["method"].(string); ok && method == "Target.attachedToTarget" {
		return nil, true, false
	}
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
		for _, key := range []string{"targetInfo", "targetInfos", "sessionId", "targetId"} {
			if _, ok := result[key]; ok {
				return true
			}
		}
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
