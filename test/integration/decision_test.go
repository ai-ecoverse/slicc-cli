package integration

const decisionRows = 28

func decisionMutations() []unclassifiedMutation {
	m := func(name, file, anchor, replacement string, rows ...string) unclassifiedMutation {
		return unclassifiedMutation{name: name, edits: []unclassifiedEdit{{"internal/caps/cdp/" + file, anchor, replacement}}, named: rows}
	}
	return []unclassifiedMutation{
		m("GrantFromAnotherSession", "frameorigin.go", `return g.observeOwnFrameLocked(owner, id, "", c.Origin, "")`, `if t:=g.targets[id];iframeOriginRestricted(t) && g.ordinaryOwnOrigin(c.Origin){t.originUnreadable=false;g.finishIframeOriginLocked(t,true)};return g.observeOwnFrameLocked(owner,id,"",c.Origin,"")`, "Authority/client", "Authority/navigation"),
		m("ClearSealOnHint", "iframeoriginprobe.go", "t.originUnreadable = unreadable", "t.originUnreadable = unreadable && protect.Inheriting(info.URL)", "Authority/hint"),
		m("IgnoreSampleLoader", "iframeoriginprobe.go", `f.loader == "" || p.loader != "" && p.loader != f.loader ||`, "", "Loader/changed", "Loader/missing"),
		m("GateFromAnnouncement", "frameparents.go", "t.committedFrameURL = f.URL", "t.committedFrameURL = t.url", "Loader/commit-before-hint"),
		m("HoldExpiredReadCapacity", "iframeoriginprobe.go", "g.originProbeCount--", "if p.session!=\"\"{g.originProbeCount--}", "Settlement/capacity"),
		m("DropPendingPause", "iframeoriginprobe.go", "return g.sealedPauseLocked(m), true", "return browserVerdict{},true", "Settlement/Fetch.requestPaused", "Settlement/Fetch.authRequired"),
		m("PageOnlyCapturePresence", "frameparents.go", "switch target.typ {", `if target.typ!="page" {return false};switch target.typ {`, "CaptureOwner/iframe", "CaptureOwner/tab"),
		m("ForgetSampleOverlap", "paint.go", "g.paintOverlap[k] || g.paintLockedLocked(target)", "g.paintLockedLocked(target)", "Pixels/Page.captureScreenshot", "Pixels/Page.printToPDF"),
		m("ForgetDeferredIdentityOverlap", "iframeoverlap.go", "h.childOverlap = true", "h.childOverlap=false", "Deferred/identity"),
		m("ForgetDeferredExtensionOverlap", "iframeoverlap.go", "h.dirty = true", "h.dirty=false", "Deferred/extension"),
		m("SpendCastCredit", "paint.go", "if g.casting[m.SessionID] && json.Unmarshal(m.Params, &p) == nil", "if false && json.Unmarshal(m.Params,&p)==nil", "Pixels/ack-credit"),
		m("AttachForgetsDocument", "guard_browser.go", "send = append(send, g.rereadBlankLocked(g.targets[info.TargetID])...)", "if t:=g.targets[info.TargetID];t!=nil && t.originWitness!=nil {g.finishIframeOriginLocked(t,false)};send=append(send,g.rereadBlankLocked(g.targets[info.TargetID])...)", "Publication/event", "Publication/reply"),
		m("KeepOnlyDiscoveryCreation", "iframediscovery.go", "created := old.created || m.Method", `if m.Method=="Target.targetInfoChanged"{return};created := old.created || m.Method`, "Publication/subscribers"),
		m("PublishPriorMetadata", "iframediscovery.go", "e.reader != t.originWitness || p.TargetInfo.URL != t.originWitness.url", "p.TargetInfo.URL != t.originWitness.url", "Replacement"),
		m("HiddenContextLocksRoot", "iframeoverlap.go", "return iframeOriginRestricted(t) && !t.protected", "return false && iframeOriginRestricted(t) && !t.protected", "Root"),
		m("ForgetSessionAncestor", "guard_page.go", "g.sessionBelowIframeLocked(s, nil) ||", "", "Root"),
		m("MisdirectSealedSettlement", "worlds.go", `method = "Fetch.continueWithAuth"`, `method = "Fetch.continueRequest"`, "ErrorFetch/auth", "Settlement/Fetch.authRequired"),
	}
}
