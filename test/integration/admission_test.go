package integration

const admissionRows = 20

func admissionMutations() []unclassifiedMutation {
	m := func(name, file, anchor, replacement string, rows ...string) unclassifiedMutation {
		return unclassifiedMutation{name: name, edits: []unclassifiedEdit{{"internal/caps/cdp/" + file, anchor, replacement}}, named: rows}
	}
	return []unclassifiedMutation{
		m("ReplayWithoutLoader", "iframepackets.go", `if (p.loader != "" || p.observing) && len(data)`, "if len(data)", "Unattributed"),
		m("LoseGrantedEvents", "iframepackets.go", "if t.originWitness == p {", "if false {", "Existing/blank", "Existing/matching-hint", "Replay/retired-witness", "Replay/nested-detach", "Replay/private-first"),
		m("ReplayAfterSeal", "iframeoriginprobe.go", `g.detachTargetSessionsLocked(t, "sealed-child")`, `nil`, "Reader/lost-context"),
		m("ReplaceOnMatchingHint", "iframeoriginprobe.go", `sameScope && t.committedFrameURL != "" && info.URL == t.committedFrameURL`, `false`, "Existing/matching-hint"),
		m("KeepPartialSessionOnReplacement", "iframepackets.go", "if g.sessions[e.session.id] == e.session {", "if false {", "Existing/replaced"),
		m("KeepOverflowedSession", "iframepackets.go", "return g.cutClientSessionLocked(s.id, t.id)", "return nil", "Existing/overflow", "Unattributed"),
		m("ProbeVerifiedHint", "iframeoriginprobe.go", "unreadable := iframeOriginRestricted(t)", "unreadable := iframeOriginRestricted(t) || t.originWitness!=nil", "Existing/https-hint", "Existing/matching-hint"),
		m("ProbeVerifiedCommit", "frameparents.go", "needs := g.sensitiveInheritedIframeLocked(t) || iframeOriginRestricted(t)", "needs := g.sensitiveInheritedIframeLocked(t) || iframeOriginRestricted(t) || t.originWitness!=nil", "Existing/https-commit"),
		m("LostContextIgnored", "iframeoriginprobe.go", "if active.lostContext(m) {", "if false && active.lostContext(m) {", "Reader/lost-context"),
		m("NoEnableGate", "iframeoriginprobe.go", " || !p.enabled || ", " || ", "Reader/enable-pending"),
		m("NoClientCommitWhileRestricted", "frameparents.go", "iframeOriginRestricted(t) && !g.gone[session]", "false && iframeOriginRestricted(t)", "Reader/client-revokes"),
		m("NoBelowEventGate", "iframeoriginprobe.go", "!iframeOriginRestricted(t) && !g.sessionBelowIframeLocked(g.sessions[m.SessionID], nil)", "!iframeOriginRestricted(t)", "Reader/below-pause"),
		m("WitnessesConsumeReaderSlots", "iframeoriginprobe.go", "g.iframeWitnessCount+g.originProbeCount >= maxIframeWitnesses", "len(g.iframeReaders)>=maxHeldAnswers", "Reader/capacity"),
		m("NoRemovedFlag", "frameparents.go", "t.frameRemoved = true", "t.frameRemoved = false", "Reader/remove-before-destroy"),
		m("RetainSealedDiscoveryBytes", "iframeoriginprobe.go", "g.compactIframeDiscoveryLocked(t)", "_ = t", "Discovery/seal-budget"),
		m("NoForgetOnDetach", "guard.go", "g.forgetIframeSubscriberLocked(id)", "_ = id", "Discovery/detach"),
		m("FlushIgnoresRefused", "iframediscovery.go", " || g.sessionRefusedLocked(sid)", "", "Discovery/refused"),
		m("KeepSessionOnRetiredWitness", "iframepackets.go", "out.send = append(out.send, g.cutClientSessionLocked(s.id, s.target)...)", "_ = out", "Replay/retired-witness"),
		m("RecomputeReplayPrior", "iframepackets.go", "g.publishFrameEventLocked(&m, id, e.prior, &v)", "g.publishFrameEventLocked(&m, id, g.frameEventStateLocked(id), &v)", "Replay/nested-detach", "Replay/private-first"),
		m("RecomputeArrivalRemoval", "guard_browser.go", "prior: g.removalStateLocked(&m, subject, prior)})", "prior: prior})", "Replay/private-first"),
	}
}
