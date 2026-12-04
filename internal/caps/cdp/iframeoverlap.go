package cdp

func (g *guard) onlyRestrictedChildLocked(id string) bool {
	t := g.targets[id]
	return iframeOriginRestricted(t) && !t.protected && !g.targetLoadedLocked(t) && !g.stickyFrameLocked(id)
}

func (g *guard) sessionBelowIframeLocked(s *session, t *target) bool {
	for i := 0; s != nil && s.parent != ""; i++ {
		if i >= len(g.sessions) {
			return true
		}
		s = g.sessions[s.parent]
		if s != nil {
			owner := g.targets[s.target]
			if t != nil && t.typ == "iframe" && owner == t || t == nil && iframeOriginRestricted(owner) {
				return true
			}
		}
	}
	return false
}

func (g *guard) refreshFrameParentsLocked() [][]byte {
	g.taintIframeCapturesLocked()
	return g.probeFrameParentsLocked()
}

func (g *guard) taintIframeCapturesLocked() {
	for k, method := range g.frameReplyMethods {
		if framePaintMethods[method] && g.paintLockedLocked(g.worldTargetLocked(k.session)) {
			if g.paintOverlap == nil {
				g.paintOverlap = map[callKey]bool{}
			}
			g.paintOverlap[k] = true
		}
	}
	for _, h := range g.heldExtensionPaints {
		if g.paintLockedLocked(h.target) {
			h.childOverlap = true
		}
	}
	for _, h := range g.docIdentityHolds {
		if framePaintMethods[h.method] && g.paintLockedLocked(h.target) {
			h.childOverlap = true
		}
	}
}
