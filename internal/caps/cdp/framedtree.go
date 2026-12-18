package cdp

import "encoding/json"

func (g *guard) framedTreeAdmittedLocked(c *command, t *target) bool {
	if !framedTreesAdmitted() || g.leaseFrameReads || c.method != "Page.getFrameTree" || len(c.params) != 0 {
		return false
	}
	if t == nil || t.gone || t.typ != "page" || t.protected || t.executingProtected || g.targetLoadedLocked(t) || sealedRefusal(t, refusedTarget) != refusedTarget {
		return false
	}
	if g.extensionFrameContentLocked(c, t.id) != "" || g.sealedChildPaintLocked(c, t.id) != "" || g.iframeProtectedLocked(t.id) {
		return false
	}
	return g.frameLockLocked(t.id, true)
}

func (g *guard) noteFramedTreeLocked(k callKey, c *command) {
	if c.method != "Page.getFrameTree" {
		return
	}
	if t := g.sessionTargetLocked(c.session); t != nil && g.framedTreeAdmittedLocked(c, t) {
		if g.framedTrees == nil {
			g.framedTrees = map[callKey]bool{}
		}
		g.framedTrees[k] = true
	}
}

func (g *guard) forgetFramedTreesLocked(session string) {
	for k := range g.framedTrees {
		if k.session == session {
			delete(g.framedTrees, k)
		}
	}
}

func (g *guard) clientTreeResponseLocked(meta responseMeta, m *message) (browserVerdict, bool) {
	tree := g.treeResponseLocked(meta.treeCall, m)
	if tree.forward != nil {
		return tree, true
	}
	if meta.framedTree && m.Error == nil {
		return g.framedTreeReplyLocked(m, tree), true
	}
	return tree, false
}

func (g *guard) framedTreeReplyLocked(m *message, v browserVerdict) browserVerdict {
	var res struct {
		FrameTree *struct {
			Frame json.RawMessage `json:"frame"`
		} `json:"frameTree"`
	}
	if json.Unmarshal(m.Result, &res) != nil || res.FrameTree == nil || len(res.FrameTree.Frame) == 0 {
		v.forward = refusal(*m.ID, m.SessionID, refusedTarget)
		return v
	}
	if framedTreeChildrenCut() {
		m.Result = encode(map[string]any{"frameTree": map[string]any{"frame": res.FrameTree.Frame}})
	}
	g.logf("cdp: answered a frame tree read on a page that holds a protected frame with its main frame only")
	v.forward = encode(m)
	return v
}
