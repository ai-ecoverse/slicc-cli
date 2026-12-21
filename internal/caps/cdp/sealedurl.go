package cdp

import "time"

type sealedURLWait struct {
	ready chan struct{}
	timer *time.Timer
	key   sealedURLKey
	done  bool
}

type sealedURLKey struct {
	sealed, reported, loader string
	commits, navGen          int
}

func (g *guard) sealedURLHoldLocked(c *command, reason string) (pageVerdict, bool) {
	if !c.sealedHeld && (c.method == "Fetch.enable" || networkSettingMethods[c.method]) && g.errorPageNavLocked(c.session) != nil && g.navWaitLocked(c.session) != nil {
		c.sealedHeld = true
	}
	if !c.sealedHeld && (reason != refusedErrorPage || c.method != "Fetch.enable" && !networkSettingMethods[c.method]) {
		return pageVerdict{}, false
	}
	return g.sealedURLWaitLocked(c)
}

func (g *guard) sealedURLNavigationHoldLocked(c *command) (pageVerdict, bool) {
	if c.method != "Page.navigate" || !c.sealedHeld && !g.fetchSessions[c.session] {
		return pageVerdict{}, false
	}
	return g.sealedURLWaitLocked(c)
}

func (g *guard) sealedURLWaitLocked(c *command) (pageVerdict, bool) {
	if c.sealedHeld {
		if wait := g.navWaitLocked(c.session); wait != nil {
			return pageVerdict{wait: wait}, true
		}
		return pageVerdict{}, false
	}
	t, key, ok := g.sealedURLLagLocked(c.session)
	if !ok {
		return pageVerdict{}, false
	}
	if w := t.sealedURLWait; w != nil && w.key == key {
		if w.done {
			return pageVerdict{}, false
		}
		c.sealedHeld = true
		return pageVerdict{wait: w.ready}, true
	}
	g.endSealedURLWaitLocked(t)
	w := &sealedURLWait{ready: make(chan struct{}), key: key}
	t.sealedURLWait = w
	w.timer = g.afterFunc(holdTimeout(), func() { g.expireSealedURLWait(t, w) })
	c.sealedHeld = true
	g.logf("cdp: holding a recovery command until the browser reports the sealed page's URL target=%s session=%s method=%s", t.id, c.session, c.method)
	return pageVerdict{wait: w.ready}, true
}

func (g *guard) sealedURLLagLocked(sid string) (*target, sealedURLKey, bool) {
	s := g.sessions[sid]
	if s == nil || g.errorPageNavLocked(sid) == nil {
		return nil, sealedURLKey{}, false
	}
	if _, ok := g.recoveryRootLocked(sid); !ok {
		return nil, sealedURLKey{}, false
	}
	t, nt := g.targets[s.target], g.navTargets[s.target]
	if !nt.done || t.url == t.sealedURL || t.reports != t.sealReports || nt.navigationURL != "" || nt.unsure || len(nt.loading) != 0 || !g.sealedLocked(t.id) {
		return nil, sealedURLKey{}, false
	}
	return t, sealedURLKey{sealed: t.sealedURL, reported: t.url, loader: nt.loaderID, commits: nt.commits, navGen: nt.navGen}, true
}

func (g *guard) reportedSealedURLLocked(t *target) {
	t.reports++
	g.endSealedURLWaitLocked(t)
}

func (g *guard) endSealedURLWaitLocked(t *target) {
	w := t.sealedURLWait
	if w == nil || w.done {
		return
	}
	w.done = true
	w.timer.Stop()
	close(w.ready)
}

func (g *guard) expireSealedURLWait(t *target, w *sealedURLWait) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if t.sealedURLWait != w || w.done {
		return
	}
	g.logf("cdp: the browser did not report the sealed page's URL within the hold timeout target=%s", t.id)
	g.endSealedURLWaitLocked(t)
}
