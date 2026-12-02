package cdp

func (g *guard) observeSealedLocked(t *target, nt *navTarget, f confirmFrame) {
	if t == nil || nt == nil || t.gone || t.typ != "page" && t.typ != "tab" || nt.target != t.id || f.ID != t.id || f.ParentID != "" {
		return
	}
	if f.URL != "chrome-error://chromewebdata/" || g.mainFrameLoaded(f.URL, f.SecurityOrigin) || f.SecurityOrigin == "" && (t.executingProtected || t.contextMark != nil) {
		t.sealedURL = ""
		return
	}
	if f.UnreachableURL == "" || !g.o.Loaded(f.UnreachableURL) {
		t.sealedURL = ""
		return
	}
	t.sealedURL = f.UnreachableURL
	t.executingProtected = false
	t.ownMarked = false
	t.ownMarkedContext = nil
	forgetContextMark(t)
	forgetDefaultOrigin(nt)
	t.protected = false
	nt.documentURL = f.URL
	nt.errorURL = f.UnreachableURL
	nt.securityOrigin = f.SecurityOrigin
	nt.errorRecorded = true
	nt.errorNavGen = nt.navGen
	g.setErrorProofLocked(t.id, errorProofProtected)
}

func (g *guard) sealedLocked(id string) bool {
	nt := g.navTargets[id]
	if nt == nil || nt.confirm != nil && nt.confirm.targetHint && (!nt.confirm.done || nt.confirm.failed) {
		return false
	}
	return g.hasSealedFrameLocked(id)
}

func (g *guard) hasSealedFrameLocked(id string) bool {
	t := g.targets[id]
	nt := g.navTargets[id]
	return t != nil && !t.gone && !t.executingProtected && t.contextMark == nil && t.sealedURL != "" && nt != nil && !nt.failed && nt.documentURL == "chrome-error://chromewebdata/" && nt.errorURL == t.sealedURL && nt.errorNavGen == nt.navGen && !contextOriginProtected(g.o, nt.defaultOrigin) && !contextOriginProtected(g.o, nt.securityOrigin)
}

func (g *guard) sealedSessionLocked(sid string) *target {
	t := g.sessionTargetLocked(sid)
	if t != nil && (g.sealedLocked(t.id) || popupSealed(t) || iframeOriginRestricted(t)) {
		return t
	}
	return nil
}

func (g *guard) sealedMetadataLocked(c *command) []byte {
	t := g.sealedSessionLocked(c.session)
	if t == nil || c.method != "Page.getFrameTree" {
		return nil
	}
	if g.leaseFrameReads || g.frameLockLocked(t.id, true) {
		return refusal(c.id, c.session, refusedTarget)
	}
	frame := map[string]any{"id": t.id, "url": t.url}
	if popupSealed(t) {
		frame["url"] = "about:blank"
	} else {
		frame["url"] = "chrome-error://chromewebdata/"
		frame["unreachableUrl"] = redactURL(t.sealedURL)
	}
	return encode(map[string]any{"id": c.id, "sessionId": c.session, "result": map[string]any{"frameTree": map[string]any{"frame": frame}}})
}
