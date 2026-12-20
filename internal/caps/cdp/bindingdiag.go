package cdp

import "fmt"

func (g *guard) bindingDiagLocked(where, sid string, id int64) {
	t := g.sessionTargetLocked(sid)
	out := fmt.Sprintf("cdp: bindingdiag %s sid=%t id=%d", where, sid != "", id)
	if t == nil {
		g.logf("%s target=nil", out)
		return
	}
	nt := g.navTargets[t.id]
	out += fmt.Sprintf(" typ=%s gone=%t protected=%t execProt=%t frameRemoved=%t ownMarked=%t mark=%t loadedT=%t", t.typ, t.gone, t.protected, t.executingProtected, t.frameRemoved, t.ownMarked, t.contextMark != nil, g.targetLoadedLocked(t))
	if nt != nil {
		d := t.ordinaryDocument
		out += fmt.Sprintf(" nt.done=%t failed=%t unsure=%t loading=%d navURL=%t commits=%d/%d navGen=%d/%d loaderEq=%t urlEq=%t stampNT=%t confirm=%t unconfirmed=%t hist=%t docsOnly=%t errPage=%t errURL=%t", nt.done, nt.failed, nt.unsure, len(nt.loading), nt.navigationURL != "", d.commits, nt.commits, d.navGen, nt.navGen, d.loader != "" && d.loader == nt.loaderID, d.url == nt.documentURL, d.target == nt, nt.confirm != nil, g.targetUnconfirmedLocked(t.id), g.historyLockActive(nt), nt.documentsOnly, g.errorPageSessionLocked(sid), nt.errorURL != "")
		out += fmt.Sprintf(" committed=%t current=%t verified=%t rootReady=%t", d.committed(nt), d.current(nt), g.verifiedOwnOrdinaryLocked(t), g.bindingRootReadyLocked(t))
	} else {
		out += " nt=nil"
	}
	out += fmt.Sprintf(" lost=%t goneSid=%t refused=%t sealed=%t lockedContent=%t lockedDoc=%t framesProt=%t admitted=%t", g.lost, g.gone[sid], g.sessionRefusedLocked(sid), g.sealedSessionLocked(sid) != nil, g.lockedContentEventsLocked(sid), g.lockedDocumentEventsLocked(sid), g.framesProtectedLocked(t.id), g.rootBindingAdmittedLocked(sid, id))
	s := g.shown[t.id]
	if s == nil {
		g.logf("%s shown=nil", out)
		return
	}
	out += fmt.Sprintf(" full=%t contexts=%d", s.full, len(s.contexts))
	c := s.contexts[id]
	if c == nil {
		g.logf("%s ctx=nil", out)
		return
	}
	bound, ok := c.bindings[sid]
	place := g.bindingPlaceLocked(t, c.frame)
	out += fmt.Sprintf(" ctx.def=%t iso=%t rootFrame=%t unique=%t origin=%t bound=%t boundRoot=%t placeRoot=%t eq=%t rootEq=%t childEq=%t seen=%t publishable=%t", c.defaultWorld, c.isolated, c.frame == t.id, c.unique != "", g.ordinaryOwnOrigin(c.origin), ok, bound.root.target != nil, place.root.target != nil, bound == place, bound.root == place.root, bound.child == place.child, c.seen[sid], g.bindingPublishableLocked(sid, id))
	if ok {
		out += fmt.Sprintf(" b.loaderEq=%t b.urlEq=%t b.navGen=%d/%d b.gen=%d/%d", bound.root.loader == place.root.loader, bound.root.url == place.root.url, bound.root.navGen, place.root.navGen, bound.root.generation, place.root.generation)
	}
	g.logf("%s", out)
}
