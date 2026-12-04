package cdp

import (
	"strings"

	"github.com/ai-ecoverse/slicc-cli/internal/protect"
)

func consoleURL(raw string) string { url, _, _ := strings.Cut(raw, "#"); return url }
func consoleBlank(raw string) bool { return consoleURL(raw) == "about:blank" }
func opaqueConsoleOrigin(raw string) bool {
	return raw == "://" || raw == "null" || raw == "" || raw == "about://"
}

func (g *guard) consoleContextOrigin(origin string, f *consoleFrame, t *target) bool {
	if g.ordinaryOwnOrigin(origin) {
		return true
	}
	if !opaqueConsoleOrigin(origin) {
		return false
	}
	return f.placeholder || f.frame.ID != t.id || t.typ == "iframe" || consoleBlank(f.frame.URL) || protect.Scheme(f.frame.URL) == "data"
}

func (g *guard) consoleRootEvidenceLocked(t *target, f *consoleFrame) bool {
	d := f.frame
	if d.LoaderID == "" || f.guard == nil || d.ParentID != "" && !f.guard.iframe || contextOriginProtected(g.o, d.SecurityOrigin) {
		return false
	}
	if t.typ == "iframe" && !g.ordinaryOwnOrigin(d.SecurityOrigin) {
		return opaqueConsoleOrigin(d.SecurityOrigin) && g.bindConsoleOwnerLocked(t, f, d.ParentID)
	}
	if consoleBlank(d.URL) || protect.Scheme(d.URL) == "data" {
		if t.typ != "page" {
			return false
		}
		if t.opener == "" && t.openerFrame == "" {
			return true
		}
		if protect.Scheme(d.URL) == "data" && !f.navigated {
			return false
		}
		return g.bindConsoleOwnerLocked(t, f, t.opener, t.openerFrame)
	}
	return g.ordinaryOwnOrigin(d.SecurityOrigin) && !protect.Inheriting(d.URL)
}

func (g *guard) bindConsoleOwnerLocked(t *target, f *consoleFrame, ids ...string) bool {
	var owner *target
	var placed *consoleFrame
	for _, id := range ids {
		if id == "" {
			continue
		}
		o := g.frameOwnerLocked(id, t.ctx)
		if o == nil || o == t || owner != nil && owner != o || !g.consoleOwnerUsableLocked(o) {
			return false
		}
		p := g.consoleFrameLocked(o, id, false)
		if p == nil {
			return false
		}
		owner, placed = o, p
	}
	if owner == nil {
		return false
	}
	f.ownerTarget, f.owner = owner, placed
	return true
}

func (g *guard) consoleOwnerUsableLocked(o *target) bool {
	nt := g.navTargets[o.id]
	return nt != nil && nt.done && !nt.failed && nt.session != "" && g.navSessions[nt.session] == nt && !o.gone && !o.protected && !o.executingProtected && o.contextMark == nil && !o.originUnreadable && !g.targetLoadedLocked(o) && !popupSealed(o) && !g.sealedLocked(o.id) && !g.targetUnconfirmedLocked(o.id) && !g.historyLockActive(nt) && !nt.documentsOnly && !g.framesProtectedLocked(o.id)
}
