package cdp

import (
	"strings"

	"github.com/ai-ecoverse/slicc-cli/internal/protect"
)

var targetCreateKeys = commandSet("url", "browserContextId", "left", "top", "width", "height", "windowState", "enableBeginFrameControl", "newWindow", "background", "forTab", "hidden", "focus")

func (g *guard) targetScopeRule(c *command) string {
	switch c.method {
	case "Target.autoAttachRelated":
		return protect.SurfaceReason()
	case "Target.createTarget":
		return g.createTargetRule(c)
	case "Target.setDiscoverTargets", "Target.getTargets":
		if !g.browserRouteLocked(c) {
			return protect.SurfaceReason()
		}
	case "Target.getTargetInfo":
		return g.targetInfoScopeRule(c)
	case "Target.closeTarget", "Target.activateTarget":
		id := c.str("targetId")
		if g.lost || id == "" || len(c.params) != 1 {
			return protect.SurfaceReason()
		}
		t := g.targets[id]
		if g.browserRouteLocked(c) {
			if t == nil || t.gone || t.typ != "page" && t.typ != "tab" {
				return refusedTarget
			}
			return ""
		}
		if !g.controlsAttachedPageLocked(c, id) {
			return protect.SurfaceReason()
		}
	}
	return ""
}

func (g *guard) targetInfoScopeRule(c *command) string {
	if g.browserRouteLocked(c) {
		return ""
	}
	s := g.sessions[c.session]
	if s == nil || g.browserSessions[c.session] || g.gone[c.session] || s.target == "" || g.targets[s.target] == nil || g.targets[s.target].gone {
		return protect.SurfaceReason()
	}
	if len(c.params) != 0 && (len(c.params) != 1 || c.str("targetId") != s.target) {
		return protect.SurfaceReason()
	}
	return ""
}

func (g *guard) createTargetRule(c *command) string {
	if !g.browserRouteLocked(c) {
		return protect.SurfaceReason()
	}
	for key := range c.params {
		if key != "url" && strings.EqualFold(key, "url") {
			delete(c.params, key)
			continue
		}
		if !targetCreateKeys[key] {
			return protect.SurfaceReason()
		}
	}
	if _, selected := c.params["browserContextId"]; selected && !g.liveContextLocked(c.str("browserContextId")) {
		return protect.SurfaceReason()
	}
	return ""
}

func (g *guard) liveTabRouteLocked(s *session) bool {
	if s == nil || s.typ != "tab" || g.gone[s.id] || g.sessionRefusedLocked(s.id) {
		return false
	}
	t := g.targets[s.target]
	return t != nil && t.typ == "tab" && !t.gone && (s.parent == "" || g.directBrowserLocked(s.parent) && !g.contexts.ending[s.parent])
}

func (g *guard) liveTargetPageLocked(s *session, id string) bool {
	if !s.publishedPage() || s.target != id || g.gone[s.id] || g.sessionRefusedLocked(s.id) {
		return false
	}
	t, nt := g.targets[id], g.navTargets[id]
	return t != nil && !t.gone && t.typ == "page" && !t.protected && nt != nil && nt.done && !nt.failed && (nt.confirm == nil || nt.confirm.done && !nt.confirm.failed)
}

func (g *guard) controlsAttachedPageLocked(c *command, id string) bool {
	s := g.sessions[c.session]
	if s == nil || g.gone[s.id] || g.sessionRefusedLocked(s.id) {
		return false
	}
	if s.typ == "page" && s.target == id {
		return g.liveTargetPageLocked(s, id) && (s.parent == "" || g.directBrowserLocked(s.parent) && !g.contexts.ending[s.parent] || g.liveTabRouteLocked(g.sessions[s.parent]))
	}
	if c.method != "Target.closeTarget" || !g.liveTabRouteLocked(s) {
		return false
	}
	for _, child := range g.sessions {
		if child.parent == s.id && g.liveTargetPageLocked(child, id) {
			t := g.targets[id]
			return t.ctx != "" && t.ctx == g.targets[s.target].ctx
		}
	}
	return false
}
