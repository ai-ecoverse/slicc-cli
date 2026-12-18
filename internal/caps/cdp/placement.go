package cdp

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"hash/maphash"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

const (
	placementVersion = 1
	placementMessage = 1
	placementBarrier = 2
	stampFresh       = 1
	stampLate        = 2
	stampUnbound     = 3
	placementHead    = 1 + 16 + 8 + 8
	messageHead      = placementHead + 2
	flagUnmodified   = 1
	barrierFrame     = 4 + placementHead
	maxFrameLoaders  = maxFrameTreeNodes
	maxCarried       = 64
	carriedMethod    = "DOM.getDocument"
	treeMethod       = "Page.getFrameTree"
)

type frameLoader struct {
	loader, parent, session string
}

type placementState struct {
	dirty   atomic.Bool
	on      bool
	nonce   [16]byte
	gen     uint64
	print   [3]uint64
	seeds   [2]maphash.Seed
	buf     []byte
	loaders map[string]frameLoader
	pass    *ingressStamp
	admits  map[callKey]bool
	holds   map[callKey]*ingressStamp
	carried []*ingressStamp
	frames  [3]uint64
	warm    bool
	trees   map[string]bool
}

type ingressStamp struct {
	data   []byte
	raw    []byte
	gen    uint64
	status byte
}

func (s *ingressStamp) claim(msg []byte) (*ingressStamp, bool) {
	if s == nil || len(msg) == 0 || len(msg) != len(s.data) || &msg[0] != &s.data[0] {
		return nil, false
	}
	s.data = nil
	return s, true
}

var lifecycleMethods = map[string]bool{
	"Target.targetCreated":              true,
	"Target.targetInfoChanged":          true,
	"Target.targetDestroyed":            true,
	"Target.targetCrashed":              true,
	"Target.attachedToTarget":           true,
	"Target.detachedFromTarget":         true,
	"Page.frameAttached":                true,
	"Page.frameDetached":                true,
	"Page.frameNavigated":               true,
	"Page.documentOpened":               true,
	"Page.frameStartedNavigating":       true,
	"Runtime.executionContextCreated":   true,
	"Runtime.executionContextDestroyed": true,
	"Runtime.executionContextsCleared":  true,
	"Inspector.detached":                true,
}

type placementFlag = atomic.Bool

func (g *guard) ownNav(nt *navTarget) {
	if nt != nil {
		nt.placementDirty = &g.placement.dirty
	}
}

func placementNavMark(nt *navTarget) {
	if nt.placementDirty != nil {
		nt.placementDirty.Store(true)
	}
}

func (g *guard) frameEdit() {
	g.placement.warm = false
	g.invalidatePlacement()
}

func (g *guard) invalidatePlacement() {
	if !g.placement.on || g.placement.dirty.Load() {
		return
	}
	if p := g.placementPrintLocked(); p != g.placement.print {
		g.placement.print = p
		g.placement.dirty.Store(true)
	}
}

func (g *guard) afterFunc(d time.Duration, f func()) *time.Timer {
	return g.timerFunc(d, f, true)
}

func (g *guard) afterRequestHold(d time.Duration, f func()) *time.Timer {
	return g.timerFunc(d, f, false)
}

func (g *guard) timerFunc(d time.Duration, f func(), advance bool) *time.Timer {
	return time.AfterFunc(d, func() {
		f()
		g.mu.Lock()
		if advance {
			g.placement.dirty.Store(true)
		}
		g.notePlacementLocked()
		g.mu.Unlock()
	})
}

func (g *guard) beginPassLocked(raw []byte, gen uint64, status byte) {
	if g.placement.on {
		g.placement.pass = &ingressStamp{raw: raw, gen: gen, status: status}
	}
}

func (g *guard) notePlacementAdmitLocked(k callKey, method string) {
	if !g.placement.on || method != carriedMethod {
		g.dropPlacementAdmitLocked(k)
		return
	}
	if g.placement.admits == nil || len(g.placement.admits) >= maxCarried*4 {
		g.placement.admits = map[callKey]bool{}
	}
	g.placement.admits[k] = true
}

func (g *guard) placementAdmittedLocked(k callKey) bool {
	return g.placement.on && g.placement.admits[k]
}

func (g *guard) dropPlacementAdmitLocked(k callKey) {
	delete(g.placement.admits, k)
}

func (g *guard) clearPlacementAdmitsLocked() {
	clear(g.placement.admits)
	clear(g.placement.holds)
	g.placement.carried = nil
}

func (g *guard) forgetPlacementSessionLocked(session string) {
	for k := range g.placement.admits {
		if k.session == session {
			delete(g.placement.admits, k)
		}
	}
	for k := range g.placement.holds {
		if k.session == session {
			delete(g.placement.holds, k)
		}
	}
	delete(g.placement.trees, session)
}

func (g *guard) learnTreeFirstLocked(c *command, v pageVerdict) pageVerdict {
	if !g.placement.on || c.method != treeMethod || v.forward == nil || g.placement.trees[c.session] || !g.sessionOrdinaryLocked(c.session) {
		return v
	}
	if g.placement.trees == nil || len(g.placement.trees) >= maxCarried*4 {
		g.placement.trees = map[string]bool{}
	}
	g.placement.trees[c.session] = true
	v.send = append(v.send, g.callbackLocked(c.session, treeMethod, nil, g.learnTreeLocked))
	return v
}

func (g *guard) learnTreeLocked(m message) [][]byte {
	if m.ID == nil || !g.sessionOrdinaryLocked(m.SessionID) {
		return nil
	}
	v := g.treeResponseLocked(true, &m)
	g.pendingPage = append(g.pendingPage, v.page...)
	return v.send
}

func (g *guard) holdPlacementLocked(k callKey, document bool) {
	if !g.placement.on || !document || g.placement.pass == nil {
		return
	}
	if g.placement.holds == nil || len(g.placement.holds) >= maxCarried*4 {
		g.placement.holds = map[callKey]*ingressStamp{}
	}
	p := g.placement.pass
	g.placement.holds[k] = &ingressStamp{raw: p.raw, gen: p.gen, status: p.status}
}

func (g *guard) carryDocumentStampLocked(k callKey, method string, data []byte) {
	st := g.placement.holds[k]
	delete(g.placement.holds, k)
	if method != carriedMethod || st == nil || g.placement.pass == nil || st.status != stampFresh || len(data) == 0 || !g.sessionOrdinaryLocked(k.session) {
		return
	}
	st.data = data
	if len(g.placement.carried) >= maxCarried {
		g.placement.carried = g.placement.carried[1:]
	}
	g.placement.carried = append(g.placement.carried, st)
}

func (g *guard) claimCarried(msg []byte) (*ingressStamp, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for i, st := range g.placement.carried {
		if got, ok := st.claim(msg); ok {
			g.placement.carried = append(g.placement.carried[:i], g.placement.carried[i+1:]...)
			return got, true
		}
	}
	return nil, false
}

func (g *guard) endIngressLocked(m *message) {
	if !g.placement.on {
		return
	}
	g.placement.pass = nil
	g.observeLoaderLocked(m)
	if lifecycleMethods[m.Method] {
		g.placement.dirty.Store(true)
	}
	g.notePlacementLocked()
}

func (g *guard) ingressStampLocked(raw, forward []byte, gen uint64, status byte) *ingressStamp {
	if !g.placement.on || forward == nil {
		return nil
	}
	return &ingressStamp{data: forward, raw: raw, gen: gen, status: status}
}

func placementRequested(open json.RawMessage) bool {
	var req struct {
		Placement json.RawMessage `json:"placement"`
	}
	return json.Unmarshal(open, &req) == nil && string(req.Placement) == strconv.Itoa(placementVersion)
}

func (g *guard) enablePlacement() ([16]byte, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if _, err := rand.Read(g.placement.nonce[:]); err != nil {
		return [16]byte{}, false
	}
	g.placement.seeds = [2]maphash.Seed{maphash.MakeSeed(), maphash.MakeSeed()}
	g.placement.loaders = map[string]frameLoader{}
	g.placement.trees = map[string]bool{}
	g.placement.on = true
	g.placement.gen = 0
	g.placement.dirty.Store(false)
	g.placement.print = g.placementPrintLocked()
	return g.placement.nonce, true
}

func (g *guard) notePlacementLocked() uint64 {
	if !g.placement.on {
		return 0
	}
	p := g.placementPrintLocked()
	if g.placement.dirty.Swap(false) || p != g.placement.print {
		g.placement.print = p
		g.placement.gen++
	}
	return g.placement.gen
}

func (g *guard) currentPlacementLocked() uint64 {
	if g.placement.on && g.placement.dirty.Swap(false) {
		g.placement.gen++
	}
	return g.placement.gen
}

func (g *guard) placementGen(sample bool) uint64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	if sample {
		return g.notePlacementLocked()
	}
	return g.currentPlacementLocked()
}

func (g *guard) observeLoaderLocked(m *message) {
	if !g.placement.on {
		return
	}
	switch m.Method {
	case "Page.frameNavigated", "Page.documentOpened", "Page.frameAttached", "Page.frameDetached":
	case "Target.detachedFromTarget":
		var p struct {
			SessionID string `json:"sessionId"`
		}
		if json.Unmarshal(m.Params, &p) == nil && p.SessionID != "" {
			for id, l := range g.placement.loaders {
				if l.session == p.SessionID {
					delete(g.placement.loaders, id)
					g.frameEdit()
				}
			}
		}
		return
	default:
		return
	}
	var p struct {
		FrameID       string `json:"frameId"`
		ParentFrameID string `json:"parentFrameId"`
		Reason        string `json:"reason"`
		Frame         struct {
			ID       string `json:"id"`
			ParentID string `json:"parentId"`
			LoaderID string `json:"loaderId"`
		} `json:"frame"`
	}
	if json.Unmarshal(m.Params, &p) != nil {
		return
	}
	switch m.Method {
	case "Page.frameDetached":
		if p.Reason != "swap" {
			delete(g.placement.loaders, p.FrameID)
			g.frameEdit()
			return
		}
		l := g.placement.loaders[p.FrameID]
		l.session = m.SessionID + "\x00swap"
		g.setLoaderLocked(p.FrameID, l)
	case "Page.frameAttached":
		l := g.placement.loaders[p.FrameID]
		l.parent, l.session = p.ParentFrameID, m.SessionID
		g.setLoaderLocked(p.FrameID, l)
	default:
		if p.Frame.ID != "" {
			g.setLoaderLocked(p.Frame.ID, frameLoader{loader: p.Frame.LoaderID, parent: p.Frame.ParentID, session: m.SessionID})
		}
	}
}

func (g *guard) setLoaderLocked(id string, l frameLoader) {
	if id == "" {
		return
	}
	if _, ok := g.placement.loaders[id]; !ok && len(g.placement.loaders) >= maxFrameLoaders {
		g.placement.loaders = map[string]frameLoader{}
	}
	g.placement.loaders[id] = l
	g.frameEdit()
}

type placementSum struct {
	g     *guard
	sum   [2]uint64
	count uint64
}

func (p *placementSum) entry(kind byte, parts ...string) {
	buf := append(p.g.placement.buf[:0], kind)
	for _, s := range parts {
		buf = binary.AppendUvarint(buf, uint64(len(s)))
		buf = append(buf, s...)
	}
	p.g.placement.buf = buf
	p.sum[0] += maphash.Bytes(p.g.placement.seeds[0], buf)
	p.sum[1] += maphash.Bytes(p.g.placement.seeds[1], buf)
	p.count++
}

func flag(b bool) string {
	if b {
		return "1"
	}
	return "0"
}

func num[N ~int | ~uint64 | ~uint8](n N) string {
	return strconv.FormatUint(uint64(n), 10)
}

func targetIDOf(t *target) string {
	if t == nil {
		return ""
	}
	return t.id + "\x00" + flag(t.gone)
}

func ownerID(t *target) string {
	if t == nil {
		return ""
	}
	return t.id
}

func (g *guard) placementPrintLocked() [3]uint64 {
	p := &placementSum{g: g}
	for id, s := range g.sessions {
		p.entry('s', id, s.target, s.parent, s.typ, flag(s.refused), flag(s.waiting), flag(g.sessionRefusedLocked(id)), flag(g.sessionUnconfirmedLocked(id)), flag(g.errorPageSessionLocked(id)), flag(g.gone[id]), flag(g.browserSessions[id]))
	}
	for id, t := range g.targets {
		v := g.targetVerdictLocked(t)
		p.entry('t', id, t.typ, t.parentFrame, t.opener, t.openerFrame, flag(t.gone), flag(t.protected), flag(v.protected), flag(v.unparseable), flag(v.extensionFrame), t.document, num(t.documentRevision), flag(iframeOriginRestricted(t)), flag(t.frameRemoved), targetIDOf(t.framePage), flag(t.originProbe != nil), flag(t.originUnreadable), num(t.popupVerdict), num(g.frameEventStateLocked(id)))
	}
	for id, h := range g.held {
		p.entry('h', id, h.target, h.parent, h.typ, flag(h.waiting), flag(h.resumed))
	}
	for id := range g.hidden {
		p.entry('H', id, g.hiddenOwner[id])
	}
	for id := range g.refused {
		p.entry('r', id)
	}
	for id, u := range g.unknown {
		p.entry('u', id, flag(u.done), flag(u.failed))
	}
	for id := range g.sealedTabs {
		p.entry('S', id)
	}
	for id, t := range g.iframeReaders {
		p.entry('i', id, targetIDOf(t))
	}
	for id, nt := range g.navSessions {
		p.entry('n', id, nt.target)
	}
	for k := range g.frameAttaches {
		p.entry('a', k.session, k.frame, num(k.order))
	}
	for id := range g.frameCompletions {
		p.entry('c', id)
	}
	for id, nt := range g.navTargets {
		confirm := "-"
		if nt.confirm != nil {
			confirm = flag(nt.confirm.done) + flag(nt.confirm.failed)
		}
		p.entry('N', id, nt.session, flag(nt.done), flag(nt.failed), num(nt.navGen), num(nt.revision), nt.loaderID, flag(nt.iframe), confirm)
	}
	p.entry('L', flag(g.lost), g.relaySession)
	f := g.framePrintLocked()
	return [3]uint64{p.sum[0] + f[0], p.sum[1] + f[1], p.count + f[2]}
}

func (g *guard) framePrintLocked() [3]uint64 {
	if g.placement.warm {
		return g.placement.frames
	}
	p := &placementSum{g: g}
	for id, owner := range g.eventFrames {
		p.entry('e', id, ownerID(owner))
	}
	for id, parent := range g.frameParents {
		p.entry('p', id, parent)
	}
	for id, f := range g.ownFrames {
		p.entry('o', id, ownerID(f.owner), f.document, f.context, f.origin)
	}
	for id, v := range g.blockedChildren {
		p.entry('b', id, v)
	}
	for id, v := range g.childFrames {
		p.entry('C', id, v)
	}
	for id := range g.opaqueFrames {
		p.entry('n', id)
	}
	for id, l := range g.placement.loaders {
		p.entry('l', id, l.loader, l.parent, l.session)
	}
	g.placement.frames = [3]uint64{p.sum[0], p.sum[1], p.count}
	g.placement.warm = true
	return g.placement.frames
}

func (g *guard) targetOrdinaryLocked(t *target) bool {
	return t != nil && !t.gone && !t.protected && !g.targetLoadedLocked(t) && !iframeOriginRestricted(t) && !g.targetUnconfirmedLocked(t.id) && !popupSealed(t) && !g.awaitingWorkerWitnessLocked(t)
}

func (g *guard) sessionOrdinaryLocked(id string) bool {
	s := g.sessions[id]
	if s == nil || s.refused || s.waiting || g.gone[id] || g.unknown[id] != nil && !g.unknown[id].done {
		return false
	}
	if g.sessionRefusedLocked(id) || g.sessionUnconfirmedLocked(id) || g.errorPageSessionLocked(id) {
		return false
	}
	return g.targetOrdinaryLocked(g.targets[s.target])
}

func (g *guard) ingressStatusLocked(m *message, subject string, prior frameEventState) byte {
	if !g.placement.on {
		return 0
	}
	if m.SessionID == "" || g.browserSessions[m.SessionID] {
		return g.browserIngressLocked(m)
	}
	if !g.sessionOrdinaryLocked(m.SessionID) {
		return stampUnbound
	}
	t := g.sessionTargetLocked(m.SessionID)
	if subject != "" && (subject != t.id || t.typ == "iframe") && prior != frameVisible {
		return stampUnbound
	}
	if m.ID == nil && !strings.HasPrefix(m.Method, "Page.") {
		if f := eventFrameID(m.Params); f != "" && f != t.id && g.frameEventStateLocked(f) != frameVisible {
			return stampUnbound
		}
	}
	return stampFresh
}

func (g *guard) browserIngressLocked(m *message) byte {
	if m.ID != nil {
		if bytes.Contains(m.Result, []byte(`"sessionId"`)) {
			var r struct {
				SessionID string `json:"sessionId"`
			}
			if json.Unmarshal(m.Result, &r) != nil || r.SessionID != "" && !g.sessionOrdinaryLocked(r.SessionID) {
				return stampUnbound
			}
		}
		return stampFresh
	}
	if !strings.HasPrefix(m.Method, "Target.") {
		return stampUnbound
	}
	var p struct {
		TargetID   string `json:"targetId"`
		SessionID  string `json:"sessionId"`
		TargetInfo struct {
			TargetID string `json:"targetId"`
		} `json:"targetInfo"`
	}
	if json.Unmarshal(m.Params, &p) != nil {
		return stampUnbound
	}
	id := p.TargetInfo.TargetID
	if id == "" {
		id = p.TargetID
	}
	if id == "" || !g.targetOrdinaryLocked(g.targets[id]) {
		return stampUnbound
	}
	if p.SessionID != "" && !g.sessionOrdinaryLocked(p.SessionID) {
		return stampUnbound
	}
	return stampFresh
}

func eventFrameID(params json.RawMessage) string {
	if len(params) == 0 {
		return ""
	}
	var p struct {
		FrameID string `json:"frameId"`
		Context struct {
			AuxData struct {
				FrameID string `json:"frameId"`
			} `json:"auxData"`
		} `json:"context"`
	}
	if json.Unmarshal(params, &p) != nil {
		return "\x00"
	}
	if p.FrameID != "" {
		return p.FrameID
	}
	return p.Context.AuxData.FrameID
}
