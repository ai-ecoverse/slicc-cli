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

type browserRoot struct {
	state     rootState
	id        string
	call      callKey
	seen      map[string]uint64
	seenOrder []string
	seq       uint64
	asked     map[callKey]uint64
	cut       map[string]bool
	cutOrder  []string
	dedicated map[string]bool
	dedOrder  []string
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
	c.fn = func(m message) [][]byte {
		g.rootAnswerLocked(m)
		return nil
	}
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

func (g *guard) rootAnswerLocked(m message) {
	if g.root.state != rootReading || m.SessionID != "" || m.ID == nil || *m.ID != g.root.call.id {
		return
	}
	g.root.state = rootFailed
	if m.Error != nil {
		g.logf("cdp: the browser refused to name its own target on this socket; no browser target is shown")
		return
	}
	var r struct {
		TargetInfo *targetInfo `json:"targetInfo"`
	}
	if json.Unmarshal(m.Result, &r) != nil || r.TargetInfo == nil || r.TargetInfo.TargetID == "" || r.TargetInfo.Type != "browser" {
		g.logf("cdp: the browser named no browser target of its own on this socket; no browser target is shown")
		return
	}
	if t := g.targets[r.TargetInfo.TargetID]; t != nil && (t.gone || t.typ != "browser") {
		g.logf("cdp: the browser's own target on this socket contradicts its record; no browser target is shown")
		return
	}
	g.root.state, g.root.id = rootLive, r.TargetInfo.TargetID
	g.noteBrowserSeenLocked(r.TargetInfo.TargetID)
}

func (g *guard) noteBrowserSeenLocked(id string) {
	if g.root.seen == nil {
		g.root.seen = map[string]uint64{}
	}
	if id == "" || g.root.seen[id] != 0 {
		return
	}
	g.root.seq++
	g.root.seen[id] = g.root.seq
	g.root.seenOrder = append(g.root.seenOrder, id)
	if len(g.root.seenOrder) > maxTombstones {
		delete(g.root.seen, g.root.seenOrder[0])
		g.root.seenOrder = g.root.seenOrder[1:]
	}
}

func (g *guard) noteDedicatedAskLocked(k callKey) {
	if g.root.asked == nil {
		g.root.asked = map[callKey]uint64{}
	}
	for old := range g.root.asked {
		if g.pending[old] != kindBrowserSession {
			delete(g.root.asked, old)
		}
	}
	g.root.asked[k] = g.root.seq
}

func (g *guard) retireRootLocked(id, why string) {
	if g.root.state != rootLive || id == "" || id != g.root.id {
		return
	}
	g.root.state = rootRetired
	g.logf("cdp: the browser target of this socket is no longer shown why=%s", why)
}

func (g *guard) noteRootRecordLocked(info targetInfo) {
	if info.TargetID == "" {
		return
	}
	if info.Type == "browser" {
		g.noteBrowserSeenLocked(info.TargetID)
		return
	}
	if info.TargetID == g.root.id {
		g.retireRootLocked(info.TargetID, "type-change")
	}
}

func (g *guard) rootLiveLocked(id string) bool {
	if g.root.state != rootLive || id == "" || id != g.root.id {
		return false
	}
	t := g.targets[id]
	return t == nil || !t.gone && t.typ == "browser"
}

func (g *guard) browserIDLocked(id string) bool {
	if id == "" {
		return false
	}
	if t := g.targets[id]; t != nil && t.typ == "browser" {
		return true
	}
	return g.root.seen[id] != 0
}

func (g *guard) browserInfoShownLocked(info targetInfo) bool {
	return info.Type != "browser" || g.rootLiveLocked(info.TargetID)
}

func (g *guard) browserGoneShownLocked(id string) bool {
	if !g.browserIDLocked(id) {
		return true
	}
	return id == g.root.id && (g.root.state == rootLive || g.root.state == rootRetired)
}

func (g *guard) browserNameRuleLocked(c *command) string {
	if c.method == "Target.closeTarget" || c.method == "Target.detachFromTarget" {
		return ""
	}
	id := c.str("targetId")
	if g.browserIDLocked(id) && !g.rootLiveLocked(id) {
		g.logf("cdp: refused %s naming a browser target other than this socket's own", c.method)
		return protect.SurfaceReason()
	}
	return ""
}

func (g *guard) browserCutLocked(session string) bool {
	return session != "" && g.root.cut[session]
}

func (g *guard) cutBrowserSessionLocked(parent, session, target string) [][]byte {
	g.root.cut, g.root.cutOrder = boundedSet(g.root.cut, g.root.cutOrder, session)
	g.noteHiddenLocked(session, target)
	g.addRefusedLocked(session)
	delete(g.browserSessions, session)
	if s := g.sessions[session]; s != nil {
		s.refused = true
	}
	g.logf("cdp: detached a session on a browser target other than this socket's own target=%s session=%s", target, session)
	msg, _ := g.newCallLocked(parent, "Target.detachFromTarget", map[string]any{"sessionId": session}, false)
	return [][]byte{msg}
}

func (g *guard) claimDedicatedLocked(parent, session, target string) bool {
	seen := g.root.seen[target]
	for k, asked := range g.root.asked {
		if g.pending[k] != kindBrowserSession {
			delete(g.root.asked, k)
			continue
		}
		if k.session != parent || seen <= asked {
			continue
		}
		delete(g.root.asked, k)
		g.root.dedicated, g.root.dedOrder = boundedSet(g.root.dedicated, g.root.dedOrder, session)
		return true
	}
	return false
}

func (g *guard) namedAttachPendingLocked(parent, target string) bool {
	for k, t := range g.attachCalls {
		if k.session == parent && t == target {
			return true
		}
	}
	return false
}

func (g *guard) browserAttachEventLocked(parent, session string, info targetInfo) ([][]byte, bool) {
	if info.Type != "browser" || session == "" {
		return nil, false
	}
	if parent == "" && g.relaySession == "" {
		return nil, false
	}
	if g.rootLiveLocked(info.TargetID) {
		return nil, false
	}
	if !g.namedAttachPendingLocked(parent, info.TargetID) && g.claimDedicatedLocked(parent, session, info.TargetID) {
		return nil, false
	}
	return g.cutBrowserSessionLocked(parent, session, info.TargetID), true
}

func (g *guard) browserReplyLocked(kind callKind, attached string, m *message) (browserVerdict, bool) {
	if m.Error != nil || kind != kindBrowserSession && kind != kindAttach {
		return browserVerdict{}, false
	}
	res, ok := decodeObject(m.Result)
	if !ok {
		return browserVerdict{}, false
	}
	switch kind {
	case kindBrowserSession:
		return g.browserSessionReplyLocked(m, res)
	case kindAttach:
		return g.browserAttachReplyLocked(attached, m, res)
	}
	return browserVerdict{}, false
}

func (g *guard) browserSessionReplyLocked(m *message, res map[string]any) (browserVerdict, bool) {
	sid, _ := res["sessionId"].(string)
	if !g.browserCutLocked(sid) {
		return browserVerdict{}, false
	}
	return browserVerdict{forward: refusal(*m.ID, m.SessionID, protect.SurfaceReason())}, true
}

func (g *guard) browserAttachReplyLocked(attached string, m *message, res map[string]any) (browserVerdict, bool) {
	sid, _ := res["sessionId"].(string)
	if sid == "" || sid == g.relaySession {
		return browserVerdict{}, false
	}
	if !g.browserCutLocked(sid) && (!g.browserIDLocked(attached) || g.rootLiveLocked(attached)) {
		return browserVerdict{}, false
	}
	var send [][]byte
	if !g.browserCutLocked(sid) && !g.gone[sid] {
		send = g.cutBrowserSessionLocked(m.SessionID, sid, attached)
	}
	return browserVerdict{forward: refusal(*m.ID, m.SessionID, protect.SurfaceReason()), send: send}, true
}

func (g *guard) scrubBrowserRecords(m map[string]any) (replace []byte, drop, changed bool) {
	method, _ := m["method"].(string)
	params, _ := m["params"].(map[string]any)
	result, _ := m["result"].(map[string]any)
	if !browserRecordCarrier(method, params, result) {
		return nil, false, false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	switch method {
	case "Target.targetCreated", "Target.targetInfoChanged":
		info, _ := toInfo(params["targetInfo"])
		return nil, !g.browserInfoShownLocked(info), false
	case "Target.attachedToTarget":
		info, _ := toInfo(params["targetInfo"])
		sid, _ := params["sessionId"].(string)
		if g.browserInfoShownLocked(info) || g.root.dedicated[sid] && g.browserSessions[sid] && !g.browserCutLocked(sid) {
			return nil, false, false
		}
		return nil, true, false
	case "Target.targetDestroyed", "Target.targetCrashed":
		id, _ := params["targetId"].(string)
		return nil, !g.browserGoneShownLocked(id), false
	}
	if info, present := result["targetInfo"]; present {
		if ti, _ := toInfo(info); !g.browserInfoShownLocked(ti) {
			return scrubbedMissingTarget(m), false, false
		}
	}
	list, ok := result["targetInfos"].([]any)
	if !ok {
		return nil, false, false
	}
	kept := make([]any, 0, len(list))
	for _, item := range list {
		if ti, _ := toInfo(item); g.browserInfoShownLocked(ti) {
			kept = append(kept, item)
		}
	}
	if len(kept) == len(list) {
		return nil, false, false
	}
	result["targetInfos"] = kept
	return nil, false, true
}

func browserRecordCarrier(method string, params, result map[string]any) bool {
	switch method {
	case "Target.targetCreated", "Target.targetInfoChanged", "Target.attachedToTarget", "Target.targetDestroyed", "Target.targetCrashed":
		return params != nil
	case "":
		_, info := result["targetInfo"]
		_, infos := result["targetInfos"]
		return info || infos
	}
	return false
}

func scrubbedMissingTarget(m map[string]any) []byte {
	var id int64
	if n, ok := m["id"].(json.Number); ok {
		id, _ = n.Int64()
	}
	session, _ := m["sessionId"].(string)
	return missingTarget(id, session)
}
