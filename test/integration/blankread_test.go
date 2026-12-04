package integration

const blankReadRows = 43

func blankReadMutations() []unclassifiedMutation {
	edit := func(file, anchor, replacement string) []unclassifiedEdit {
		return []unclassifiedEdit{{"internal/caps/cdp/" + file, anchor, replacement}}
	}
	window := []string{"Window/blank/seven", "Window/blank/vault", "Window/blank/opaque-tree-seven-context", "Window/blank/ordinary", "Window/blank/opaque", "Window/blank/frame-error", "Window/blank/missing-origin", "Window/blank/timeout", "Window/empty-then-blank/seven", "Window/empty-then-blank/vault", "Window/empty-then-blank/opaque-tree-seven-context", "Window/empty-then-blank/ordinary", "Window/empty-then-blank/opaque", "Window/empty-then-blank/frame-error", "Window/empty-then-blank/missing-origin", "Window/empty-then-blank/timeout"}
	watched := []string{"PerDocument/new-loader/private", "PerDocument/new-loader/client", "PerDocument/document-open", "PerDocument/watched-attach-no-reread"}
	return []unclassifiedMutation{
		{name: "OwnReadParentGated", edits: edit("iframeoriginprobe.go", `return url != "" && docConfirmURLClass(url) == "blank"`, "return false"), named: append(window, "OpenSession/ordinary", "OpenSession/seven", "OpenSession/timeout"), incidental: append(watched, "PerDocument/sealed-new-auto-attach", "PerDocument/sealed-until-read", "PerDocument/unwatched-attach/ordinary", "PerDocument/unwatched-attach/seven", "Root/capture-reply-after-child", "Root/child-removed", "Root/ordinary", "Root/reading", "Root/screencast", "Root/sealed")},
		{name: "ReadSrcdocWithoutCreator", edits: edit("iframeoriginprobe.go", `return url != "" && docConfirmURLClass(url) == "blank"`, `return url != "" && (docConfirmURLClass(url) == "blank" || docConfirmURLClass(url) == "about:srcdoc")`), named: []string{"Srcdoc/ordinary-parent"}},
		{name: "UseParentOnlyForOriginRead", edits: edit("iframeoriginprobe.go", "[]string{t.openerFrame, t.opener, g.frameParentOfLocked(t.id)}", "[]string{g.frameParentOfLocked(t.id)}"), named: []string{"Srcdoc/protected-opener", "Srcdoc/protected-local-creator"}},
		{name: "TrustUnwatchedVerdict", edits: edit("iframeoriginprobe.go", "(t.originUnreadable || readsOwnOrigin(t.url)) && !g.blankWatchedLocked(t)", "false"), named: []string{"PerDocument/unwatched-attach/ordinary", "PerDocument/unwatched-attach/seven", "PerDocument/sealed-until-read", "PerDocument/sealed-new-auto-attach"}},
		{name: "RereadWatchedChild", edits: edit("iframeoriginprobe.go", `return p.matchesDocument(t) && g.iframeReaders[p.session] == t`, "return p != nil && false"), named: []string{"PerDocument/watched-attach-no-reread", "Window/blank/ordinary", "Window/blank/opaque", "Window/empty-then-blank/ordinary", "Window/empty-then-blank/opaque"}, incidental: []string{"PerDocument/new-loader/private", "PerDocument/new-loader/client", "PerDocument/document-open"}},
		{name: "RepeatAttachRead", edits: edit("iframeoriginprobe.go", "if c.iframeRead != nil && t != nil && t.originProbe == nil {", "if false {"), named: []string{"Window/blank/frame-error", "Window/blank/missing-origin", "Window/blank/timeout", "Window/empty-then-blank/frame-error", "Window/empty-then-blank/missing-origin", "Window/empty-then-blank/timeout"}},
		{name: "SkipAutoAttachReread", edits: edit("guard_browser.go", "send = append(send, g.rereadBlankLocked(g.targets[info.TargetID])...)", ""), named: []string{"PerDocument/sealed-new-auto-attach"}},
		{name: "HideDuringReread", edits: edit("guard_browser.go", ".originUnreadable && g.targets[info.TargetID].originProbe == nil", ".originUnreadable"), named: []string{"PerDocument/sealed-new-auto-attach"}},
		{name: "KeepVerdictOnNewDocument", edits: edit("frameparents.go", `if t.typ == "iframe" && replaced &&`, `if false && replaced &&`), named: []string{"PerDocument/new-loader/private", "PerDocument/new-loader/client", "PerDocument/document-open"}},
		{name: "SealedChildLocksRoot", edits: edit("paint.go", "g.frameLockFromLocked(t.id, false, false)", "g.frameLockFromLocked(t.id, false, true)"), named: []string{"Root/reading", "Root/sealed"}, incidental: []string{"Root/screencast"}},
		{name: "CaptureWithSealedChild", edits: edit("worlds.go", `if reason := g.sealedChildPaintLocked(c, target); reason != "" {`, "if reason := \"\"; reason != \"\" {"), named: []string{"Root/reading", "Root/sealed", "Root/child-removed"}},
		{name: "CastWithSealedChild", edits: edit("paint.go", "if g.castCut[m.SessionID] || g.paintLockedLocked(target)", "if g.castCut[m.SessionID] || g.framesProtectedLocked(target)"), named: []string{"Root/screencast"}},
		{name: "CaptureReplyWithSealedChild", edits: edit("paint.go", "if paint && (g.paintOverlap[k] || g.paintLockedLocked(target)) {", "if paint && g.framesProtectedLocked(target) {"), named: []string{"Root/capture-reply-after-child"}},
		{name: "DeliverSealedPause", edits: edit("sealed.go", `if m.Method == "Fetch.requestPaused" || m.Method == "Fetch.authRequired" || m.Method == "Network.requestIntercepted" {`, "if false {"), named: []string{"SealedFetch/Request/ordinary", "SealedFetch/Response/ordinary", "SealedFetch/auth"}},
		{name: "AdmitSealedFetchAnswer", edits: edit("navguard.go", "if !protect.SealedCommandAllowed(c.method) && !protect.SealedPreload(c.method, c.params)", "if !continueOK[c.method] && !protect.SealedCommandAllowed(c.method) && !protect.SealedPreload(c.method, c.params)"), named: []string{"SealedFetch/Request/ordinary", "SealedFetch/Request/seven", "SealedFetch/Response/ordinary", "SealedFetch/Response/seven", "SealedFetch/auth"}},
	}
}
