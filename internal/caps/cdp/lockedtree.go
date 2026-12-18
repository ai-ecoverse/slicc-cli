package cdp

import (
	"bytes"
	"encoding/json"
	"strconv"

	"github.com/ai-ecoverse/slicc-browsers/engine"
	"github.com/ai-ecoverse/slicc-cli/internal/protect"
)

const maxLockedTrees = 256

type lockedTreeStamp struct {
	target   *target
	nav      *navTarget
	session  string
	loader   string
	document string
	navGen   int
	commits  int
	epoch    uint64
}

func (s lockedTreeStamp) revision() string {
	return strconv.Itoa(s.navGen) + ":" + strconv.Itoa(s.commits) + ":" + strconv.FormatUint(s.epoch, 10) + ":" + s.loader
}

type lockedTreeCall struct {
	method string
	stamp  lockedTreeStamp
}

func (g *guard) lockedTreeStampLocked(sid string) lockedTreeStamp {
	s := g.sessions[sid]
	if g.lost || s == nil || s.typ != "page" || g.gone[sid] || g.sealedSessionLocked(sid) != nil || g.errorPageSessionLocked(sid) {
		return lockedTreeStamp{}
	}
	t := g.targets[s.target]
	nt := g.navTargets[s.target]
	if t == nil || t.gone || t.typ != "page" || nt == nil || !nt.done || nt.failed || !g.historyLockActive(nt) {
		return lockedTreeStamp{}
	}
	if nt.confirm != nil && (!nt.confirm.done || nt.confirm.failed) {
		return lockedTreeStamp{}
	}
	return lockedTreeStamp{t, nt, sid, nt.loaderID, nt.documentURL, nt.navGen, nt.commits, nt.window.epoch}
}

func (g *guard) noteLockedTreeLocked(k callKey, c *command) {
	if !protect.SealedTreeRead(c.method) || len(g.lockedTrees) >= maxLockedTrees {
		return
	}
	if stamp := g.lockedTreeStampLocked(c.session); stamp.target != nil && len(c.params) == 0 {
		g.lockedTrees[k] = lockedTreeCall{c.method, stamp}
	}
}

type lockedTreeNode struct {
	Frame struct {
		ID             string
		ParentID       string
		LoaderID       string
		URL            string
		SecurityOrigin string
		UnreachableURL string
	}
	ChildFrames []*lockedTreeNode
}

func (g *guard) placeLockedTreeLocked(n *lockedTreeNode, frames *[]engine.MeasuredFrame, parent, inherited string, depth int) bool {
	if n == nil || depth > maxFrameAncestors || len(*frames) >= maxFrameTreeNodes {
		return false
	}
	f := n.Frame
	if f.ID == "" || f.LoaderID == "" || f.ParentID != parent {
		return false
	}
	frame := engine.PageFrame{ID: f.ID, ParentID: parent, LoaderID: f.LoaderID, URL: f.URL, SecurityOrigin: f.SecurityOrigin, UnreachableURL: f.UnreachableURL}
	own := ""
	fm := map[string]any{"id": f.ID, "url": f.URL, "securityOrigin": f.SecurityOrigin}
	switch {
	case parent == "":
	case inherited != "" && (protect.Inheriting(f.URL) || chromeErrorDocument(f.URL) || carrierOpaqueOrigin(f.SecurityOrigin)):
		frame.DefaultContext = &engine.FrameContext{FrameID: f.ID, LoaderID: f.LoaderID, Origin: inherited}
		own = inherited
	case g.carrierExecutesProtectedLocked(fm):
		own = g.placeholderOriginLocked(fm)
		if own == "" {
			return false
		}
		frame.URL, frame.SecurityOrigin, frame.UnreachableURL = own, own, ""
	}
	*frames = append(*frames, engine.MeasuredFrame{ReadPageFrame: frame.WithOriginRead("")})
	for _, child := range n.ChildFrames {
		if !g.placeLockedTreeLocked(child, frames, f.ID, own, depth+1) {
			return false
		}
	}
	return true
}

func (g *guard) lockedTreeOriginKnownLocked(m *message) bool {
	var tree struct {
		FrameTree *struct {
			Frame struct {
				ID             string
				SecurityOrigin string
			}
		}
	}
	if json.Unmarshal(m.Result, &tree) != nil || tree.FrameTree == nil {
		return true
	}
	origin := tree.FrameTree.Frame.SecurityOrigin
	if t := g.targets[tree.FrameTree.Frame.ID]; t != nil && t.originUnreadable {
		return false
	}
	return origin != "" && origin != "://" && origin != "null" && protect.Redact(origin) == origin
}

func (g *guard) lockedTreeReplyLocked(m *message, call lockedTreeCall) browserVerdict {
	t := call.stamp.target
	deny := browserVerdict{forward: refusal(*m.ID, m.SessionID, refusedTarget)}
	now := g.lockedTreeStampLocked(m.SessionID)
	if now.target == nil || now.target != t || now.nav != call.stamp.nav || now.session != call.stamp.session || now.document != call.stamp.document {
		g.logf("cdp: refused a locked %s answer: the lock or the session changed", call.method)
		return deny
	}
	var tree struct{ FrameTree *lockedTreeNode }
	if json.Unmarshal(m.Result, &tree) != nil || tree.FrameTree == nil || tree.FrameTree.Frame.ID != t.id || tree.FrameTree.Frame.ParentID != "" || now.loader != "" && tree.FrameTree.Frame.LoaderID != now.loader {
		return deny
	}
	protected, failed := g.treeRootVerdictLocked(t, m.Result)
	if protected {
		return browserVerdict{forward: deny.forward, send: g.markExecutingFrameLocked(t)}
	}
	if t.protected || contextOriginProtected(g.o, now.nav.securityOrigin) || contextOriginProtected(g.o, now.nav.defaultOrigin) || g.treeRootSealedLocked(t, m.Result) || g.leaseFrameReads && (failed || g.framesProtectedLocked(t.id)) {
		return deny
	}
	var frames []engine.MeasuredFrame
	if !g.placeLockedTreeLocked(tree.FrameTree, &frames, "", "", 0) {
		return deny
	}
	root := protect.LockedTreeRoot{Session: m.SessionID, Target: t.id, Loader: tree.FrameTree.Frame.LoaderID, Revision: now.revision(), Observed: call.stamp.revision()}
	result, ok := g.o.LockedTree(call.method, root, frames, m.Result)
	if !ok {
		g.logf("cdp: refused a locked %s answer: not projectable", call.method)
		return deny
	}
	g.noteFrameTreeResultLocked(t.id, m.Result)
	out := encode(message{ID: m.ID, SessionID: m.SessionID, Result: result})
	if len(g.projectedTrees) < maxLockedTrees {
		g.projectedTrees[callKey{m.SessionID, *m.ID}] = out
	}
	return browserVerdict{forward: out, page: g.takeContextSettlePageLocked(), send: g.takeContextSettleSendLocked()}
}

func (g *guard) projectedTreeReply(m map[string]any, data []byte) bool {
	num, ok := m["id"].(json.Number)
	if !ok || m["result"] == nil {
		return false
	}
	id, err := num.Int64()
	if err != nil {
		return false
	}
	session, _ := m["sessionId"].(string)
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.projectedTrees) == 0 {
		return false
	}
	k := callKey{session, id}
	out, ok := g.projectedTrees[k]
	if !ok {
		return false
	}
	delete(g.projectedTrees, k)
	return bytes.Equal(out, data)
}

func (g *guard) forgetLockedTreesLocked(session string) {
	g.forgetFramedTreesLocked(session)
	for k := range g.lockedTrees {
		if k.session == session {
			delete(g.lockedTrees, k)
		}
	}
	for k := range g.projectedTrees {
		if k.session == session {
			delete(g.projectedTrees, k)
		}
	}
}
