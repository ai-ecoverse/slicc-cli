package cdp

import (
	"bytes"
	"context"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/ai-ecoverse/slicc-browsers/engine"
	"github.com/ai-ecoverse/slicc-cli/internal/link"
	"github.com/ai-ecoverse/slicc-cli/internal/protect"
	"github.com/coder/websocket"
)

const (
	maxCacheNamesCalls  = 64
	maxCacheNamesTree   = 256 << 10
	maxCacheNamesParams = 16 << 10
)

func (g *guard) ordinaryPartitionKey(key string) bool {
	first, site, ok := strings.Cut(key, "^0")
	if !ok || g.o.StorageKey(key) {
		return false
	}
	_, cutFirst := g.cutEmbeddedKind(first, "text")
	_, cutSite := g.cutEmbeddedKind(site, "text")
	return !cutFirst && !cutSite
}

type cacheNamesStamp struct {
	session                 *session
	target                  *target
	nav                     *navTarget
	private, loader, url    string
	gen, rev                int
	document, layout, epoch uint64
	mixed                   bool
}

type cacheNamesRead struct {
	cmd    *command
	stamp  cacheNamesStamp
	params json.RawMessage
}

type cacheNamesCall struct {
	stamp       cacheNamesStamp
	proof       *protect.CacheNamesProof
	reservation *link.Reservation
}

func (g *guard) cacheNamesStampLocked(sid string) cacheNamesStamp {
	s := g.sessions[sid]
	t := g.sessionTargetLocked(sid)
	if s == nil || t == nil || t.gone || g.gone[sid] || g.lost || g.sessionRefusedLocked(sid) || g.sealedSessionLocked(sid) != nil {
		return cacheNamesStamp{}
	}
	nt := g.navTargets[t.id]
	if nt == nil || nt.failed || !nt.done || nt.session == "" || g.navSessions[nt.session] != nt || nt.navigationURL != "" || nt.unsure || len(nt.loading) != 0 || g.targetUnconfirmedLocked(t.id) {
		return cacheNamesStamp{}
	}
	return cacheNamesStamp{s, t, nt, nt.session, nt.loaderID, nt.documentURL, nt.navGen, nt.revision, t.documentRevision, t.cacheLayout, g.cacheNamesEpoch, g.paintLockedLocked(t.id)}
}

func (g *guard) cacheLayoutChangedLocked(t *target) {
	for depth := 0; t != nil && depth < maxFrameAncestors; depth++ {
		t.cacheLayout++
		if t.typ != "iframe" {
			return
		}
		t = g.frameOwnerLocked(t.parentFrame, t.ctx)
	}
	g.cacheNamesEpoch++
}

func (g *guard) cacheTargetEventLocked(m *message) {
	var p struct {
		TargetInfo          targetInfo
		TargetID, SessionID string
	}
	if json.Unmarshal(m.Params, &p) != nil {
		g.cacheNamesEpoch++
		return
	}
	if info := p.TargetInfo; info.TargetID != "" {
		t := g.targets[info.TargetID]
		if t != nil {
			g.cacheLayoutChangedLocked(t)
		}
		if info.Type == "iframe" {
			g.cacheLayoutChangedLocked(g.frameOwnerLocked(parentFrameOf(info), info.BrowserContextID))
		}
		return
	}
	t := g.targets[p.TargetID]
	if t == nil && p.SessionID != "" {
		t = g.sessionOwnerLocked(p.SessionID)
	}
	g.cacheLayoutChangedLocked(t)
}

func (g *guard) noteCacheNamesEventLocked(m *message) {
	switch m.Method {
	case "Target.targetCreated", "Target.targetInfoChanged", "Target.targetDestroyed", "Target.attachedToTarget", "Target.detachedFromTarget", "Target.targetCrashed":
		g.cacheTargetEventLocked(m)
	case "Page.frameAttached", "Page.frameDetached", "Page.frameStartedNavigating", "Page.frameNavigated", "Page.documentOpened", "Page.navigatedWithinDocument", "Runtime.executionContextCreated", "Runtime.executionContextsCleared", "Runtime.executionContextDestroyed", "Inspector.targetCrashed":
		t := g.sessionTargetLocked(m.SessionID)
		if nt := g.navSessions[m.SessionID]; nt != nil {
			t = g.targets[nt.target]
		}
		g.cacheLayoutChangedLocked(t)
	}
}

func (g *guard) beginCacheNamesLocked(c *command) pageVerdict {
	s := g.cacheNamesStampLocked(c.session)
	params := encode(c.params)
	if s.target == nil || len(params) > maxCacheNamesParams || len(g.cacheNamesCalls) >= maxCacheNamesCalls {
		return pageVerdict{reply: refusal(c.id, c.session, refusedTarget)}
	}
	return pageVerdict{cacheNames: &cacheNamesRead{c, s, params}}
}

func (rl *relay) resolveCacheNames(r *cacheNamesRead) pageVerdict {
	msg, call := rl.g.call(r.stamp.private, "Page.getFrameTree", nil)
	defer rl.g.cancel(call)
	ctx, cancel := context.WithTimeout(context.Background(), HistoryTimeout)
	defer cancel()
	if err := rl.conn.Write(ctx, websocket.MessageText, msg); err == nil {
		select {
		case m := <-call.ch:
			if m.Error == nil {
				return rl.g.afterCacheNamesRead(r, m.Result)
			}
		case <-ctx.Done():
		case <-rl.s.Done():
		}
	}
	return pageVerdict{reply: refusal(r.cmd.id, r.cmd.session, refusedTarget)}
}

type cacheNamesNode struct {
	Frame struct {
		ID, ParentID, LoaderID, URL, UnreachableURL string
		SecurityOrigin                              *string
	}
	ChildFrames []*cacheNamesNode
}

func (n *cacheNamesNode) place(page *engine.MeasuredPage, parent string, depth int) bool {
	if n == nil || depth > maxFrameAncestors || len(page.Frames) >= maxFrameTreeNodes {
		return false
	}
	f := n.Frame
	if f.ID == "" || f.LoaderID == "" || f.URL == "" || f.SecurityOrigin == nil || f.ParentID != parent {
		return false
	}
	frame := engine.PageFrame{ID: f.ID, ParentID: f.ParentID, LoaderID: f.LoaderID, URL: f.URL, SecurityOrigin: *f.SecurityOrigin, UnreachableURL: f.UnreachableURL}
	page.Frames = append(page.Frames, engine.MeasuredFrame{ReadPageFrame: frame.WithOriginRead("")})
	for _, child := range n.ChildFrames {
		if !child.place(page, f.ID, depth+1) {
			return false
		}
	}
	return true
}

func (g *guard) cacheNamesProofLocked(r *cacheNamesRead, tree json.RawMessage) (*protect.CacheNamesProof, bool) {
	var snapshot struct{ FrameTree *cacheNamesNode }
	if len(tree) > maxCacheNamesTree || json.Unmarshal(tree, &snapshot) != nil || snapshot.FrameTree == nil {
		return nil, false
	}
	f := snapshot.FrameTree.Frame
	s := r.stamp
	if f.ID != s.target.id || (f.ParentID != "" && (s.target.typ != "iframe" || f.ParentID != s.target.parentFrame)) || (s.loader != "" && f.LoaderID != s.loader) || (s.url != "" && f.URL != s.url) {
		return nil, false
	}
	page := engine.MeasuredPage{Revision: strconv.FormatUint(g.docIdentitySeq, 10)}
	if !snapshot.FrameTree.place(&page, f.ParentID, 0) {
		return nil, false
	}
	return g.o.AdmitCacheNames(page, r.cmd.session, r.params, s.mixed)
}

func (g *guard) afterCacheNamesRead(r *cacheNamesRead, tree json.RawMessage) pageVerdict {
	g.mu.Lock()
	defer g.mu.Unlock()
	c := r.cmd
	deny := pageVerdict{reply: refusal(c.id, c.session, refusedTarget)}
	if r.stamp != g.cacheNamesStampLocked(c.session) || len(g.cacheNamesCalls) >= maxCacheNamesCalls || g.checkLocked(c) != "" {
		return deny
	}
	if !bytes.Equal(r.params, encode(c.params)) {
		return deny
	}
	proof, ok := g.cacheNamesProofLocked(r, tree)
	if !ok {
		return deny
	}
	reservation, ok := g.holdBytes(len(tree) + len(r.params))
	if !ok {
		return deny
	}
	g.cacheNamesCalls[callKey{c.session, c.id}] = &cacheNamesCall{r.stamp, proof, reservation}
	return g.admitBrowserCommandLocked(c)
}

func (g *guard) cacheNamesResponseLocked(m *message, call *cacheNamesCall) browserVerdict {
	deny := browserVerdict{forward: refusal(*m.ID, m.SessionID, refusedTarget)}
	if call == nil || g.cacheNamesStampLocked(m.SessionID) != call.stamp {
		return deny
	}
	r, ok := g.o.CacheNamesReply(call.proof, m.Result, m.Error)
	if !ok {
		return deny
	}
	return browserVerdict{forward: encode(message{ID: m.ID, SessionID: m.SessionID, Result: r.Result})}
}
