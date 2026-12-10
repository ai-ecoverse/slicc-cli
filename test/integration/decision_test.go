package integration

const decisionRows = 29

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
		m("DropPendingPause", "iframeoriginprobe.go", "return g.sealedPauseLocked(m, data), true", "return browserVerdict{},true", "Settlement/Fetch.requestPaused", "Settlement/Fetch.authRequired"),
		m("PageOnlyCapturePresence", "frameparents.go", "switch target.typ {", `if target.typ!="page" {return false};switch target.typ {`, "CaptureOwner/iframe", "CaptureOwner/tab"),
		m("ForgetSampleOverlap", "paint.go", "g.paintOverlap[k] || g.paintLockedLocked(target)", "g.paintLockedLocked(target)", "Pixels/Page.captureScreenshot", "Pixels/Page.printToPDF"),
		m("ForgetDeferredIdentityOverlap", "documentidentity.go", "if h.childOverlap || sealed != nil", "if sealed != nil", "Deferred/identity"),
		m("ForgetDeferredExtensionOverlap", "iframeoverlap.go", "h.childOverlap = true\n\t\t}\n\t}\n\tfor _, h := range g.docIdentityHolds", "h.childOverlap=false\n}\n}\nfor _, h := range g.docIdentityHolds", "Deferred/extension"),
		m("SkipCastStop", "paint.go", "(!g.paintLockedLocked(target) && !g.extensionFramesPresentLocked(target))", "(!g.framesProtectedLocked(target) && !g.extensionFramesPresentLocked(target))", "Pixels/cast-cut", "Pixels/reader-loss"),
		m("KeepCastOnReaderSeal", "iframeoriginprobe.go", "g.contextSettleSend = append(g.contextSettleSend, g.cutFrameCastsLocked()...)", "", "Pixels/reader-loss"),
		m("AttachForgetsDocument", "guard_browser.go", "send = append(send, g.rereadBlankLocked(g.targets[info.TargetID])...)", "if t:=g.targets[info.TargetID];t!=nil && t.originWitness!=nil {g.finishIframeOriginLocked(t,false)};send=append(send,g.rereadBlankLocked(g.targets[info.TargetID])...)", "Publication/event", "Publication/reply"),
		m("KeepOnlyDiscoveryCreation", "iframediscovery.go", "created := old.created || m.Method", `if m.Method=="Target.targetInfoChanged"{return};created := old.created || m.Method`, "Publication/subscribers"),
		m("PublishPriorMetadata", "iframediscovery.go", "e.reader != t.originWitness || len(raw) == 0", "len(raw)==0", "Replacement"),
		m("HiddenContextLocksRoot", "iframeoverlap.go", "return iframeOriginRestricted(t) && !t.protected", "return false && iframeOriginRestricted(t) && !t.protected", "Root"),
		m("ForgetSessionAncestor", "guard_page.go", "g.sessionBelowIframeLocked(s, nil) ||", "", "Root"),
		m("MisdirectSealedSettlement", "worlds.go", `method = "Fetch.continueWithAuth"`, `method = "Fetch.continueRequest"`, "ErrorFetch/auth", "Settlement/Fetch.authRequired"),
	}
}
