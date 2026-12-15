package cdp

import (
	"encoding/json"

	"github.com/ai-ecoverse/slicc-cli/internal/protect"
)

type consoleFrame struct {
	frame             confirmFrame
	parent            *consoleFrame
	guard             *navTarget
	verified          bool
	navigating        bool
	restrictedPending bool
	pendingLoader     string
	open, restore     consoleReports
	placeholder       bool
	navigated         bool
	owner             *consoleFrame
	ownerTarget       *target
}

type consoleFrames struct {
	frames        map[string]*consoleFrame
	realms        map[int64]*worldCtx
	full          bool
	revision      uint64
	childRevision uint64
	reads         int
}

const maxConsoleTreeReads = 64

func (f *consoleFrame) currentRoot(t *target, nt *navTarget, allowPending bool) bool {
	if nt == nil {
		return false
	}
	return t.url != "" && (nt.loaderID == "" || nt.loaderID == f.frame.LoaderID) && (!nt.unsure || allowPending && f.navigating)
}

func (g *guard) consoleFrameCheckLocked(t *target, nt *navTarget, current *consoleFrame, allowPending bool) string {
	d := current.frame
	switch {
	case !current.verified:
		return "unverified"
	case current.open.max > current.open.guard || current.restore.max > current.restore.guard:
		return "open-report"
	case current.guard != nt || t.console.frames[d.ID] != current:
		return "replaced"
	case current.navigating && (!allowPending || current.restrictedPending):
		return "navigating"
	case g.frameUnderProtectedLocked(d.ID) || g.probingFrameOriginLocked(d.ID):
		return "protected-or-probing"
	}
	return ""
}

func (g *guard) consoleFrameLocked(t *target, id string, allowPending bool) *consoleFrame {
	f := t.console.frames[id]
	nt := g.navTargets[t.id]
	if f == nil {
		g.consoleWithheldLocked("frame-unrecorded")
	}
	for current, depth := f, 0; current != nil && depth < maxFrameAncestors; depth++ {
		d := current.frame
		if check := g.consoleFrameCheckLocked(t, nt, current, allowPending); check != "" {
			level := "child-"
			if d.ID == t.id {
				level = "root-"
			}
			g.consoleWithheldLocked(level + check)
			return nil
		}
		if d.ID == t.id {
			if !current.currentRoot(t, nt, allowPending) {
				g.consoleWithheldLocked("root-document")
				return nil
			}
			if current.ownerTarget == nil {
				return f
			}
			t = current.ownerTarget
			if !g.consoleOwnerUsableLocked(t) {
				g.consoleWithheldLocked("owner")
				return nil
			}
			nt = g.navTargets[t.id]
			current = current.owner
			continue
		}
		if (g.frameParentOfLocked(d.ID) != "" && g.frameParentOfLocked(d.ID) != d.ParentID) || current.parent == nil || current.parent.frame.ID != d.ParentID || g.targets[d.ID] != nil && !g.targets[d.ID].gone {
			g.consoleWithheldLocked("child-parent")
			return nil
		}
		current = current.parent
	}
	g.consoleWithheldLocked("frame-depth")
	return nil
}

func (book *consoleFrames) place(t *target, nt *navTarget, d confirmFrame, replace, attach bool, limit int) *consoleFrame {
	if book.frames == nil {
		book.frames = map[string]*consoleFrame{}
	}
	parent := book.frames[d.ParentID]
	prior := book.frames[d.ID]
	if parent != nil && parent.frame.ID == d.ID {
		parent = nil
	}
	if attach && prior != nil && prior.frame.LoaderID != "" {
		book.frames[d.ID] = &consoleFrame{frame: prior.frame, guard: nt, parent: parent}
		return nil
	}
	if prior != nil && prior.parent == nil && parent != nil && !replace && prior.frame == d && prior.guard == nt && !prior.navigating {
		prior.parent = parent
	}
	if prior == nil || replace || prior.frame != d || prior.guard != nt || prior.parent != parent || prior.navigating {
		if d.ID == t.id {
			clear(book.realms)
			clear(book.frames)
			book.full = false
			book.reads = 0
			parent = nil
		} else if prior == nil && len(book.frames) >= limit {
			book.full = true
			return nil
		}
		prior = &consoleFrame{frame: d, guard: nt, parent: parent}
		book.frames[d.ID] = prior
	}
	return prior
}

func (g *guard) recordConsoleFrameLocked(t *target, d confirmFrame, private, replace, attach bool) {
	if t == nil || d.ID == "" {
		return
	}
	nt := g.navTargets[t.id]
	prior := t.console.frames[d.ID]
	if prior != nil && prior.placeholder && !replace && !prior.navigating && prior.guard == nt && prior.frame.ID == t.id {
		prior.frame = d
		prior.placeholder = false
	} else {
		prior = t.console.place(t, nt, d, replace, attach, g.maxWorlds)
	}
	if prior == nil {
		return
	}
	if !private || nt == nil || nt.failed || d.URL == "" || g.o.Loaded(d.URL) || d.UnreachableURL != "" || chromeErrorDocument(d.URL) {
		return
	}
	if d.ID == t.id {
		prior.verified = g.consoleRootEvidenceLocked(t, prior)
		if prior.verified {
			t.console.reads = 0
		}
		return
	}
	opaque := d.SecurityOrigin == "://" || d.SecurityOrigin == "null"
	prior.verified = d.ParentID != "" && prior.parent != nil && (attach || d.LoaderID != "" && (g.ordinaryOwnOrigin(d.SecurityOrigin) || opaque))
}

func (t *target) noteConsoleRevision(ids ...string) {
	t.console.revision++
	for _, id := range ids {
		if id != "" && id != t.id {
			t.console.childRevision++
			return
		}
	}
}

func (g *guard) consoleFrameStartLocked(m *message) {
	if m.Method == "Page.frameStoppedLoading" || m.Method == "Network.loadingFailed" {
		g.consoleStopLocked(m)
		return
	}
	if m.Method != "Page.frameStartedNavigating" {
		return
	}
	var p struct{ FrameID, NavigationType, LoaderID, URL string }
	if json.Unmarshal(m.Params, &p) != nil || sameDocument[p.NavigationType] {
		return
	}
	if t := g.targets[g.frameObservationOwnerLocked(m.SessionID)]; t != nil {
		t.noteConsoleRevision(p.FrameID)
		if f := t.console.frames[p.FrameID]; f != nil {
			if nt := g.navTargets[t.id]; nt != nil && m.SessionID != nt.session && nt.historyLocked && nt.window.loader != "" && !nt.window.waiting && nt.window.loader == p.LoaderID && nt.window.url == p.URL && f.verified && f.frame.LoaderID == p.LoaderID && p.FrameID == t.id {
				return
			}
			f.navigating = true
			f.pendingLoader = p.LoaderID
			f.restrictedPending = p.URL == "" || g.o.Loaded(p.URL)
		}
	}
}

func (g *guard) consoleTreeObserver(nt *navTarget) func(message) [][]byte {
	t := g.targets[nt.target]
	if t == nil {
		return func(message) [][]byte { return nil }
	}
	revision := t.console.revision
	sid := nt.session
	return func(m message) [][]byte {
		live := m.Error == nil && m.SessionID == sid && !t.gone && g.targets[t.id] == t && nt == g.navTargets[t.id] && nt == g.navSessions[sid] && !nt.failed
		if live && t.console.revision == revision {
			g.consoleTreeLocked(t, m.Result)
			return nil
		}
		if !live || nt.navigationURL != "" || nt.unsure || t.console.reads >= maxConsoleTreeReads {
			return nil
		}
		t.console.reads++
		g.logf("cdp: a console frame read raced a frame change; reading again target=%s", t.id)
		return g.sampleConsoleTreeLocked(nt)
	}
}

func (g *guard) sampleConsoleTreeLocked(nt *navTarget) [][]byte {
	t := g.targets[nt.target]
	if t == nil || !g.ordinaryOwnOrigin(t.url) && protect.Scheme(t.url) != "data" && (!nt.iframe || !consoleBlank(t.url)) || t.console.frames[t.id] != nil && !t.console.frames[t.id].placeholder {
		return nil
	}
	observe := g.consoleTreeObserver(nt)
	return [][]byte{g.callbackLocked(nt.session, "Page.getFrameTree", nil, observe)}
}

func (g *guard) consoleTreeLocked(t *target, raw json.RawMessage) {
	var r struct{ FrameTree *consoleTreeNode }
	if json.Unmarshal(raw, &r) != nil || r.FrameTree == nil {
		return
	}
	root := r.FrameTree.Frame
	if root.ID != t.id {
		return
	}
	g.recordConsoleFrameLocked(t, root, true, false, false)
	budget := maxFrameTreeNodes
	var visit func(*consoleTreeNode, int)
	visit = func(n *consoleTreeNode, depth int) {
		for _, c := range n.ChildFrames {
			if c == nil || c.Frame.ParentID != n.Frame.ID || c.Frame.ID == "" || depth >= maxFrameAncestors || budget == 0 {
				t.console.full = true
				return
			}
			budget--
			g.recordConsoleFrameLocked(t, c.Frame, true, false, false)
			visit(c, depth+1)
		}
	}
	visit(r.FrameTree, 1)
}

type consoleTreeNode struct {
	Frame       confirmFrame
	ChildFrames []*consoleTreeNode
}

func (g *guard) consoleWorkerLocked(t *target) bool {
	if !workerTypes[t.typ] || t.workerOwnProtected || !g.verifiedOwnOrdinaryLocked(t) || (t.url == "" && t.attachingOrigin == "") || g.o.Loaded(t.url) {
		return false
	}
	if t.typ != "worker" {
		return g.ordinaryOwnOrigin(t.url)
	}
	if t.opener == "" && t.parentFrame == "" && t.openerFrame == "" || g.workerFromProtectedCreatorLocked(t) {
		return false
	}
	for _, id := range []string{t.opener, t.openerFrame, t.parentFrame} {
		if id == "" {
			continue
		}
		owner := g.frameOwnerLocked(id, t.ctx)
		if owner == nil || g.consoleFrameLocked(owner, id, true) == nil || !g.consoleOwnerUsableLocked(owner) {
			return false
		}
	}
	return t.url != "" && !protect.Inheriting(t.url) || g.ordinaryOwnOrigin(t.attachingOrigin)
}
