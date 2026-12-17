package integration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	unclassifiedFixture = "test/integration/testdata/unclassified/regression.go"
	unclassifiedTest    = "internal/caps/cdp/unclassified_test.go"
	unclassifiedRun     = "^TestUnclassified"
	unclassifiedRows    = 114
)

type unclassifiedEdit struct {
	file, anchor, replacement string
}

type unclassifiedMutation struct {
	name              string
	edits             []unclassifiedEdit
	named, incidental []string
}

func unclassifiedMutations() []unclassifiedMutation {
	const (
		cdp      = "internal/caps/cdp/"
		protectG = "internal/protect/contextorigin.go"
	)
	edit := func(file, anchor, replacement string) []unclassifiedEdit {
		return []unclassifiedEdit{{cdp + file, anchor, replacement}}
	}
	return []unclassifiedMutation{
		{name: "MislabelUnverifiedOrigin", edits: edit("sealed.go", "return refusedSealed", "return refusedTarget"), named: []string{"PopupOrigin/read-error", "PopupOrigin/timeout", "Sealed/rejected"}},
		{name: "SkipPopupOriginRead", edits: edit("popuporigin.go", "if !inheritingPopup(t) || t.protected || t.popupVerdict != popupUnknown {", "if t != nil || !inheritingPopup(t) || t.protected || t.popupVerdict != popupUnknown {"), named: []string{"PopupOrigin/seven", "PopupOrigin/vault", "PopupOrigin/read-error", "PopupOrigin/timeout", "PopupOrigin/opaque"}, incidental: []string{"Protected/protected-opener-hold-expiry"}},
		{name: "DiscardBeforeOrdinarySwap", edits: edit("frameevents.go", "k.frame == id && removed", "k.frame == id"), named: []string{"Ordinary/replay-swap"}, incidental: []string{"Protected/own-frame-page-events"}},
		{name: "EraseStructuredRedirectHeader", edits: edit("scrub.go", "ok && headers && (strings.EqualFold(k, \"refresh\") || strings.EqualFold(k, \"link\"))", "false && ok && headers"), named: []string{"RedirectExtraMetadata"}},
		{name: "IgnoreDedicatedAttachingOrigin", edits: edit("workerorigin.go", "t.attachingOrigin = g.dedicatedAttachingOriginLocked(t)", "t.attachingOrigin = \"\""), named: []string{"Protected/paused-dedicated-worker/ordinary", "Protected/paused-dedicated-worker/seven", "Protected/paused-dedicated-worker/rejected"}},
		{name: "IgnoreHeldRootOrigin", edits: edit("guard_browser.go", "!t.protected && g.heldRootProtectedLocked(t, m)", "!t.protected && false"), named: []string{"Protected/protected-opener-hold-expiry"}},
		{name: "PublishProtectedFrameEvent", edits: edit("frameevents.go", "if state != frameVisible {", "if state == frameUnsettled {"), named: []string{"Protected/own-frame-page-events"}},
		{name: "ParentSessionRefusesParkedCalls", edits: edit("hold.go", "h.typ == \"iframe\" && g.independentIframeForLookupLocked(h.target)", "false"), named: []string{"Ordinary/parked-browser-calls/seven", "Ordinary/parked-browser-calls/vault"}},
		{name: "IgnoreRefusedCreatorReport", edits: edit("guard_browser.go", "if send := g.noteRefusedChildOriginLocked(owner, m); len(send) > 0 {", "if send := [][]byte(nil); len(send)>0 {"), named: []string{"Protected/refused-creator-reports-origin/Page.frameNavigated", "Protected/refused-creator-reports-origin/Runtime.executionContextCreated"}},
		{name: "IgnoreInheritedFrameRead", edits: edit("iframeoriginprobe.go", "g.observeOwnFrameLocked(t.id, t.id, f.url, f.origin, f.unreachable)", "g.observeOwnFrameLocked(t.id,t.id,f.url,\"\",f.unreachable)"), named: []string{"Protected/inherited-effective-origin/srcdoc", "Protected/inherited-effective-origin/blank"}, incidental: []string{"Protected/blank-iframe-own-protected-origin"}},
		{name: "KeepProtectedFrameEnvelope", edits: edit("framecarrier.go", "clear(node)", "delete(node,\"frame\")"), named: []string{"Protected/origin-only-tree-placeholder"}, incidental: []string{"Ordinary/blank-child-of-protected-frame"}},
		{name: "RefusePendingStockSetup", edits: edit("guard_page.go", "if reason := g.errorPageCheckLocked(c); reason != \"\" {", "if t:=g.sessionTargetLocked(c.session);t!=nil && g.navTargets[t.id]!=nil && g.navTargets[t.id].awaitingFrame && c.method==\"Network.enable\" {return refusedGuard}; if reason := g.errorPageCheckLocked(c); reason != \"\" {"), named: []string{"Ordinary/blank-page-no-wait"}},
		{name: "DropFreshStartupHistoryRetry", edits: edit("conformance.go", "return [][]byte{g.callbackLocked(nt.session, \"Page.getNavigationHistory\", nil, func(last message)", "if nt.blankAnnounced {return nil};return [][]byte{g.callbackLocked(nt.session, \"Page.getNavigationHistory\", nil, func(last message)"), named: []string{"Ordinary/fresh-empty-startup"}},
		{name: "DropExplicitErrorOrigin", edits: edit("framecarrier.go", "return g.o.Loaded(origin) || !chromeErrorDocument(url) && g.o.Loaded(url)", "return !chromeErrorDocument(url) && (g.o.Loaded(url) || g.o.Loaded(origin))"), named: []string{"Protected/error-document-own-origin/ordinary/Page.frameNavigated/UC-CLIENT", "Protected/error-document-own-origin/ordinary/Page.frameNavigated/NAV-UC-PAGE", "Protected/error-document-own-origin/ordinary/Page.documentOpened/UC-CLIENT", "Protected/error-document-own-origin/ordinary/Page.documentOpened/NAV-UC-PAGE", "Protected/error-document-own-origin/ordinary/initial-tree/NAV-UC-PAGE", "Protected/error-document-own-origin/blank/Page.frameNavigated/UC-CLIENT", "Protected/error-document-own-origin/blank/Page.frameNavigated/NAV-UC-PAGE", "Protected/error-document-own-origin/blank/Page.documentOpened/UC-CLIENT", "Protected/error-document-own-origin/blank/Page.documentOpened/NAV-UC-PAGE", "Protected/error-document-own-origin/blank/initial-tree/NAV-UC-PAGE"}},
		{name: "KeepOvertakenObservation", edits: edit("opaqueorigin.go", "if t.ordinaryDocument.current(nt) && nt.observationAt < nt.commits {\n\t\tnt.awaitingFrame = false", "if false {\n\t\tnt.awaitingFrame = false"), named: []string{"Ordinary/positive-successor-settles-initial-observation"}, incidental: []string{"Ordinary/document-open-settles-initial/NAV-UC-PAGE", "Ordinary/document-open-settles-initial/UC-CLIENT"}},
		{name: "ReleaseKeepsWorkerWitness", edits: edit("navguard.go", "g.contextSettleSend = append(g.contextSettleSend, g.retireWorkerWitnessLocked(g.targets[targetID])...)\n\tg.forgetClientTargetLocked(targetID)", "g.forgetClientTargetLocked(targetID)"), named: []string{"Protected/worker-witness-guard-release"}},
		{name: "DeadlineIgnoresSuccessor", edits: edit("hold.go", "t.protected || h.failedCheck != nil && (h.failedCheck.failed", "t.protected || false && h.failedCheck != nil && (h.failedCheck.failed"), named: []string{"Protected/failed-load-deadline-not-successor"}},
		{name: "UnstampedNonblankIsOpaque", edits: edit("targetguard.go", "t.opaqueDocument.current(nt)", "nt.loaderID != \"\" && !protect.Inheriting(nt.documentURL)"), named: []string{"Ordinary/stale-confirm-opaque-successor", "Ordinary/unreadable-current-origin-missing", "Ordinary/unreadable-current-origin-ordinary"}},
		{name: "DropDocumentOpenReplacement", edits: edit("frameparents.go", "g.replacedRootLocked(t, f)", "g.rootDocumentLocked(t, f.LoaderID)"), named: []string{"Protected/document-open-UC-CLIENT", "Protected/document-open-NAV-UC-PAGE"}, incidental: []string{"Ordinary/document-open-settles-initial/NAV-UC-PAGE", "Ordinary/document-open-settles-initial/UC-CLIENT"}},
		{name: "IgnoreFrameLifetimeAtCapacity", edits: edit("frameorigin.go", "_, sticky := g.ownFrames[id]", "if len(g.childFrames)>=4096 {return}; _, sticky := g.ownFrames[id]"), named: []string{"Protected/same-process-sticky/full"}},
		{name: "RetireOwnOriginOnSwap", edits: edit("frameparents.go", "if p.Reason == \"remove\" {", "if p.Reason != \"\" {"), named: []string{"Protected/same-process-sticky/full", "Protected/same-process-sticky/room"}, incidental: []string{"Protected/iframe-handoff/confirmation", "Protected/iframe-handoff/frame-event", "Protected/iframe-handoff/listing", "Protected/iframe-handoff/private-default", "Protected/iframe-handoff/target-url"}},
		{name: "DropIframePageLock", edits: edit("paint.go", "g.localFrameProtectsPageLocked(target) || g.iframeProtectedLocked(target)", "g.localFrameProtectsPageLocked(target)"), named: []string{"Protected/protected-iframe-locks-page"}, incidental: []string{"Protected/dom-publication/DOM.getDocument/answer", "Protected/dom-publication/DOM.getDocument/release", "Protected/dom-publication/DOMSnapshot.captureSnapshot/answer", "Protected/dom-publication/DOMSnapshot.captureSnapshot/release", "Protected/iframe-handoff/confirmation", "Protected/iframe-handoff/frame-event", "Protected/iframe-handoff/listing", "Protected/iframe-handoff/private-default", "Protected/iframe-handoff/target-url", "Protected/late-composite-reply"}},
		{name: "DropDiscoveredFrameLifetime", edits: edit("frameorigin.go", "g.rememberFrameOriginLocked(t.id, t.id, t.url, \"\")", "return"), named: []string{"Protected/iframe-handoff/target-url", "Protected/iframe-handoff/listing"}, incidental: []string{"Ordinary/replay-swap"}},
		{name: "DropConfirmedFrameLifetime", edits: edit("targetguard.go", "g.rememberFrameOriginLocked(t.id, t.id, frame.URL, frame.SecurityOrigin)\n\t\tcheck.settle(false)", "check.settle(false)"), named: []string{"Protected/iframe-handoff/confirmation"}},
		{name: "PromoteFailedFrameDestination", edits: edit("frameorigin.go", "g.rememberFrameOriginLocked(owner, id, url, origin)", "g.rememberFrameOriginLocked(owner,id,url,origin);g.bindOwnFrameLocked(owner,id,g.ownFrameOriginProtected(failed))"), named: []string{"Protected/failed-destination-not-frame-lifetime"}},
		{name: "SkipLiveDOMAnswerLock", edits: edit("paint.go", "if frameLockedDOMMethod(method) && g.framesProtectedLocked(target) {", "if false {"), named: []string{"Protected/dom-publication/DOM.getDocument/answer", "Protected/dom-publication/DOMSnapshot.captureSnapshot/answer"}},
		{name: "SkipBufferedDOMLock", edits: edit("documentidentity.go", "framePaintMethods[h.method] || frameLockedDOMMethod(h.method)", "framePaintMethods[h.method]"), named: []string{"Protected/dom-publication/DOM.getDocument/release", "Protected/dom-publication/DOMSnapshot.captureSnapshot/release"}},
		{name: "SkipDocumentOpenOrigin", edits: edit("frameparents.go", "g.recordCommittedOriginLocked(nt, m)", "return send"), named: []string{"Ordinary/document-open-settles-initial/NAV-UC-PAGE", "Ordinary/document-open-settles-initial/UC-CLIENT"}},
		{name: "KeepWorkerProofOnContextLoss", edits: edit("workerorigin.go", "if t.workerWitness.matchesLoss(m) {", "if false && t.workerWitness.matchesLoss(m) {"), named: []string{"Protected/worker-witness-destroy", "Protected/worker-witness-clear"}},
		{name: "KeepWorkerProofOnGuardDetach", edits: edit("navguard.go", "\tg.contextSettleSend = append(g.contextSettleSend, g.retireWorkerWitnessLocked(g.targets[nt.target])...)\n\tdelete(g.navSessions, sessionID)", "\tdelete(g.navSessions, sessionID)"), named: []string{"Protected/worker-witness-guard-detach"}},
		{
			name: "EarlierOrdinaryReadWidensRecovery",
			edits: []unclassifiedEdit{
				{cdp + "navguard.go", "\tblankAnnounced     bool\n", "\tblankAnnounced     bool\n\tearlierOrdinaryRead bool\n"},
				{cdp + "conformance.go", "\tstatus := g.initialFrameStatus(frame, nt.target)\n", "\tstatus := g.initialFrameStatus(frame, nt.target)\n\tif f, ok := parseInitialFrame(frame); ok && nt.blankAnnounced && f.id == nt.target && status == historyClean && !carrierOpaqueOrigin(f.origin) {\n\t\tnt.earlierOrdinaryRead = true\n\t}\n"},
				{cdp + "navguard.go", "if g.sealedSessionLocked(c.session) != nil &&", "if nt:=g.errorPageNavLocked(c.session);nt!=nil && nt.earlierOrdinaryRead && c.method==\"Page.captureScreenshot\" {return \"\"}; if g.sealedSessionLocked(c.session) != nil &&"},
			},
			named: []string{"Protected/protected-failure-after-ordinary-blank-read"},
		},
		{
			name:  "WidenProtectedErrorRecovery",
			edits: edit("sealed.go", "result, ok := g.o.SealedTree(call.method, t.id, doc.loader, url, doc.failed, read, m.Result)", "result, ok := m.Result, url+read != \"\""),
			named: []string{"Protected/protected-error-recovery", "Protected/protected-failure-after-ordinary-blank-read"},
		},
		{
			name:       "BlankPageCommandRefusal",
			edits:      edit("navguard.go", "\tcase ok && nt.done && !nt.failed:\n", "\tcase ok && nt.done && !nt.failed:\n\t\tif nt.blankAnnounced {\n\t\t\treturn refusedGuard\n\t\t}\n"),
			named:      []string{"Ordinary/blank-page-opaque-frame", "Ordinary/blank-page-unreadable-frame", "Ordinary/blank-page-unreadable-target-info"},
			incidental: []string{"Ordinary/blank-page-no-wait", "Ordinary/fresh-empty-startup", "PopupOrigin/opaque", "PopupOrigin/read-error", "PopupOrigin/timeout", "Protected/blank-page-protected-commit", "Protected/blank-page-protected-history"},
		},
		{
			name:       "BlankPageAttachRefusal",
			edits:      edit("guard_page.go", "\tif c.method == \"Target.closeTarget\" && k == \"targetId\" {\n\t\treturn g.closeTargetReasonLocked(s)\n\t}\n", "\tif c.method == \"Target.closeTarget\" && k == \"targetId\" {\n\t\treturn g.closeTargetReasonLocked(s)\n\t}\n\tif nt := g.navTargets[s]; c.method == \"Target.attachToTarget\" && nt != nil && nt.blankAnnounced {\n\t\treturn refusedGuard\n\t}\n"),
			named:      []string{"Ordinary/blank-page-unreadable-frame"},
			incidental: []string{"PopupOrigin/opaque", "PopupOrigin/read-error", "PopupOrigin/timeout", "Protected/error-document-own-origin/blank/Page.documentOpened/NAV-UC-PAGE", "Protected/error-document-own-origin/blank/Page.documentOpened/UC-CLIENT", "Protected/error-document-own-origin/blank/Page.frameNavigated/NAV-UC-PAGE", "Protected/error-document-own-origin/blank/Page.frameNavigated/UC-CLIENT", "Protected/error-document-own-origin/blank/initial-tree/NAV-UC-PAGE"},
		},
		{
			name:  "BlankPageAttachWait",
			edits: edit("unknown.go", "\tnt := g.navTargets[id]\n\tif nt == nil || g.targetProtectedLocked(id) || nt.confirm == nil || nt.confirm.done {\n", "\tnt := g.navTargets[id]\n\tif c.method == \"Target.attachToTarget\" && nt != nil && nt.blankAnnounced && !nt.done {\n\t\treturn nt.ready\n\t}\n\tif nt == nil || g.targetProtectedLocked(id) || nt.confirm == nil || nt.confirm.done {\n"),
			named: []string{"Ordinary/blank-page-no-wait"},
		},
		{
			name:  "BlankPageEventDrop",
			edits: edit("guard_browser.go", "\tif g.unverifiedEventLocked(m) {\n", "\tif s := g.sessions[m.SessionID]; s != nil && g.navTargets[s.target] != nil && g.navTargets[s.target].blankAnnounced && m.Method == \"Page.loadEventFired\" {\n\t\treturn browserVerdict{}\n\t}\n\tif g.unverifiedEventLocked(m) {\n"),
			named: []string{"Ordinary/blank-page-no-wait", "Ordinary/blank-page-unreadable-frame"},
		},
		{
			name: "BlankPageFrameRetry",
			edits: []unclassifiedEdit{
				{cdp + "conformance.go", "nt.awaitingFrame, nt.observationAt = true, issued\n\t\tnt.settle(false)", "nt.awaitingFrame, nt.observationAt = true, issued"},
				{cdp + "conformance.go", "if !chromeErrFresh && (!nt.blankAnnounced || nt.historyLocked) {", "if !chromeErrFresh {"},
			},
			named: []string{"Ordinary/blank-page-unreadable-frame"}, incidental: []string{"Ordinary/blank-page-no-wait", "Ordinary/document-open-settles-initial/NAV-UC-PAGE", "Ordinary/document-open-settles-initial/UC-CLIENT", "Ordinary/positive-successor-settles-initial-observation", "PopupOrigin/read-error", "Protected/protected-error-recovery"},
		},
		{
			name:  "BlankPageTargetInfoLock",
			edits: edit("conformance.go", "\tif infoBad && nt.blankAnnounced && !nt.historyLocked {\n", "\tif infoBad && nt.blankAnnounced && nt.historyLocked {\n"),
			named: []string{"Ordinary/blank-page-unreadable-target-info"},
		},
		{
			name:  "UnknownOpenerProtects",
			edits: []unclassifiedEdit{{protectG, "return o.target(raw, typ, previous, opener, ev)", "if Inheriting(raw) && opener == OpenerUnknown {return true}; return o.target(raw, typ, previous, opener, ev)"}},
			named: []string{"Ordinary/blank-target-unknown-opener"},
		},
		{
			name:  "ErrorFrameWithoutUnreachable",
			edits: edit("framecarrier.go", "\tif !chromeErrorDocument(u) {\n\t\treturn false\n\t}\n\tid, _ := f[\"id\"].(string)\n", "\tif !chromeErrorDocument(u) {\n\t\treturn false\n\t}\n\tif unreachable, _ := f[\"unreachableUrl\"].(string); unreachable == \"\" {\n\t\treturn true\n\t}\n\tid, _ := f[\"id\"].(string)\n"),
			named: []string{"Ordinary/error-frame-without-unreachable"},
		},
		{
			name:       "BlankChildOfProtectedFrame",
			edits:      edit("framecarrier.go", "|| root && carrierInherits(f) && g.targetProtectedLocked(sc.target)\n", "|| carrierInherits(f) && (!root || g.targetProtectedLocked(sc.target))\n"),
			named:      []string{"Ordinary/blank-child-of-protected-frame"},
			incidental: []string{"Protected/sticky-iframe-name-tree"},
		},
		{
			name:       "BlankChildEventParent",
			edits:      edit("framecarrier.go", "\treturn parent == \"\" && carrierInherits(f) && g.targetProtectedLocked(sc.target)\n", "\treturn carrierInherits(f) && (parent != \"\" || g.targetProtectedLocked(sc.target))\n"),
			named:      []string{"Ordinary/blank-child-unknown-parent-event"},
			incidental: []string{"Protected/sticky-iframe-name-event"},
		},
		{
			name:  "FailedLoadNonHTTPHidden",
			edits: edit("errorproof.go", "\tif g.o.Loaded(frame.UnreachableURL) || (nt != nil && (g.o.Loaded(nt.errorURL) || len(nt.protectedHistory) != 0)) {\n\t\tg.setErrorProofLocked(t.id, errorProofProtected)\n", "\tif g.o.Loaded(frame.UnreachableURL) || (nt != nil && (g.o.Loaded(nt.errorURL) || len(nt.protectedHistory) != 0)) || len(frame.UnreachableURL) < 4 || frame.UnreachableURL[:4] != \"http\" {\n\t\tg.setErrorProofLocked(t.id, errorProofProtected)\n"),
			named: []string{"Ordinary/failed-load-unreachable-about-blank", "Ordinary/failed-load-unreachable-data", "Ordinary/failed-load-unreachable-empty"},
		},
		{
			name:       "UnclassifiedConfirmFails",
			edits:      edit("targetguard.go", "func (g *guard) confirmUnclassifiedLocked(nt *navTarget, t *target) bool {\n", "func (g *guard) confirmUnclassifiedLocked(nt *navTarget, t *target) bool {\n\tif nt != nil {\n\t\treturn false\n\t}\n"),
			named:      []string{"Ordinary/failed-load-unreadable-read"},
			incidental: []string{"Ordinary/stale-confirm-opaque-current", "Ordinary/unreadable-current-origin-empty", "Ordinary/unreadable-current-origin-empty-scheme", "Ordinary/unreadable-current-origin-null"},
		},
		{
			name: "IgnoreReportedOpaqueDocument", edits: edit("targetguard.go", " || t.opaqueDocument.current(nt)", ""),
			named: []string{"Ordinary/unreadable-current-origin-null", "Ordinary/unreadable-current-origin-empty", "Ordinary/unreadable-current-origin-empty-scheme", "Ordinary/stale-confirm-opaque-current"},
		},
		{
			name:  "ConfirmEmptyOriginFails",
			edits: edit("targetguard.go", "\tif errorPage {\n\t\tcheck.settle(false)\n", "\tif frame.SecurityOrigin == \"\" {\n\t\tcheck.settle(true)\n\t\treturn nil\n\t}\n\tif errorPage {\n\t\tcheck.settle(false)\n"),
			named: []string{"Ordinary/confirm-empty-origin"},
		},
		{
			name:  "InheritedUnknownParentRefused",
			edits: edit("targetguard.go", "\tparent := g.inheritedParentLocked(t, parentID)\n\tif parent == nil {\n\t\treturn false\n\t}\n", "\tparent := g.inheritedParentLocked(t, parentID)\n\tif parent == nil {\n\t\treturn true\n\t}\n"),
			named: []string{"Ordinary/inherited-unknown-opener"},
		},
		{
			name: "TimeoutLeavesConfirmWaiting", edits: edit("errorproof.go", "check.observeLate = true\n\t\tcheck.settle(false)", "check.observeLate = true"),
			named: []string{"Ordinary/failed-load-no-reply"},
		},
		{
			name: "TimeoutDropsLateProtection", edits: edit("targetguard.go", "return g.observeExpiredConfirmLocked(nt, check, revision, m)", "return nil"),
			named: []string{"Protected/failed-load-late-protected-destination"},
		},
		{
			name:       "HoldExpiryHides",
			edits:      edit("hold.go", "func (g *guard) expiryDeliversLocked(h *heldSession, t *target) bool {\n\tif t == nil || t.gone {\n", "func (g *guard) expiryDeliversLocked(h *heldSession, t *target) bool {\n\tif h != nil || t == nil || t.gone {\n"),
			named:      []string{"Ordinary/url-less-hold-expiry"},
			incidental: []string{"Ordinary/failed-load-no-reply", "Protected/failed-load-late-protected-destination"},
		},
		{
			name:       "EmptyURLChildDocumentRefused",
			edits:      edit("childdoc.go", "\t\tanyPresent = true\n\t\tif protect.Inheriting(f.u) {\n", "\t\tanyPresent = true\n\t\tif f.u == \"\" {\n\t\t\treturn false\n\t\t}\n\t\tif protect.Inheriting(f.u) {\n"),
			named:      []string{"Ordinary/empty-url-child-document"},
			incidental: []string{"Protected/dom-publication/DOM.getDocument/ordinary", "Protected/dom-publication/DOM.getDocument/release", "Protected/dom-publication/DOMSnapshot.captureSnapshot/ordinary", "Protected/dom-publication/DOMSnapshot.captureSnapshot/release"},
		},
		{
			name:  "BlankChildWorldLatch",
			edits: edit("worlds.go", "\tif _, ok := g.frameParents[frame]; ok {\n\t\treturn true\n\t}\n", ""),
			named: []string{"Ordinary/extension-world-in-blank-child"},
		},
		{
			name: "HistoryOverridesVerifiedContext", edits: edit("conformance.go", " || !nt.window.waiting && g.currentOrdinaryContextLocked(c, nt)", ""),
			named: []string{"Ordinary/verified-context-with-history"},
		},
		{
			name: "OverrideOwnOriginWithParent", edits: edit("guard.go", "t.typ != \"iframe\" && g.verifiedOwnOrdinaryLocked(t)", "t.typ == \"iframe\" && g.verifiedOwnOrdinaryLocked(t)"),
			named: []string{"Ordinary/verified-worker-own-origin"},
		},
		{
			name:  "IframeParentProtects",
			edits: edit("guard.go", "\tif g.workerFromProtectedCreatorLocked(t) {\n\t\treturn true, \"worker-creator-protected\"\n\t}\n", "\tif g.workerFromProtectedCreatorLocked(t) {\n\t\treturn true, \"worker-creator-protected\"\n\t}\n\tif p := g.targets[t.parentFrame]; t.typ == \"iframe\" && p != nil && p.protected {\n\t\treturn true, \"parent\"\n\t}\n"),
			named: []string{"Ordinary/iframe-of-protected-page"}, incidental: []string{"Ordinary/parked-browser-calls/seven", "Ordinary/parked-browser-calls/vault", "Protected/inherited-effective-origin/blank", "Protected/inherited-effective-origin/data", "Protected/inherited-effective-origin/sandbox", "Protected/inherited-effective-origin/srcdoc", "Protected/refused-creator-reports-origin/Page.frameNavigated", "Protected/refused-creator-reports-origin/Runtime.executionContextCreated"},
		},
		{
			name:  "HistoryLockedIframeHold",
			edits: edit("historyrestore.go", "\tcase \"webview\", \"other\", \"background_page\":\n", "\tcase \"iframe\", \"webview\", \"other\", \"background_page\":\n"),
			named: []string{"Ordinary/iframe-of-history-locked-page"},
		},
		{
			name:  "WorldUnderProtectedParent",
			edits: edit("worlds.go", "\tif g.creatorProtectedLocked(frame) {\n\t\treturn true\n\t}\n\tt := g.targets[frame]\n", "\tif g.creatorProtectedLocked(frame) || g.creatorProtectedLocked(g.frameParentOfLocked(frame)) {\n\t\treturn true\n\t}\n\tt := g.targets[frame]\n"),
			named: []string{"Ordinary/isolated-world-under-protected-frame"},
		},
		{
			name:  "ExplicitAttachUnreadableFails",
			edits: edit("documentconfirm.go", "\t\tif t := g.targets[dc.target]; t != nil && g.unclassifiedTargetLocked(t)", "\t\tif t := g.targets[dc.target]; t == nil && g.unclassifiedTargetLocked(t)"),
			named: []string{"Ordinary/explicit-attach-unreadable-info"},
		},
		{
			name:       "DropSetupFrameReadMark",
			edits:      edit("conformance.go", "nt.commits == issued && g.mainFrameLoaded(f.url, f.origin)", "nt.commits == issued && false"),
			named:      []string{"Protected/blank-page-protected-frame-read"},
			incidental: []string{"Protected/error-document-own-origin/blank/initial-tree/NAV-UC-PAGE", "Protected/error-document-own-origin/ordinary/initial-tree/NAV-UC-PAGE"},
		},
		{
			name:  "DropBlankCommitMark",
			edits: edit("frameparents.go", "t.typ != \"iframe\" && g.mainFrameLoaded(f.URL, f.SecurityOrigin)", "false"),
			named: []string{"Protected/blank-page-protected-commit"}, incidental: []string{"Protected/document-open-NAV-UC-PAGE", "Protected/document-open-UC-CLIENT", "Protected/error-document-own-origin/blank/Page.documentOpened/NAV-UC-PAGE", "Protected/error-document-own-origin/blank/Page.documentOpened/UC-CLIENT", "Protected/error-document-own-origin/blank/Page.frameNavigated/NAV-UC-PAGE", "Protected/error-document-own-origin/blank/Page.frameNavigated/UC-CLIENT", "Protected/error-document-own-origin/ordinary/Page.documentOpened/NAV-UC-PAGE", "Protected/error-document-own-origin/ordinary/Page.documentOpened/UC-CLIENT", "Protected/error-document-own-origin/ordinary/Page.frameNavigated/NAV-UC-PAGE", "Protected/error-document-own-origin/ordinary/Page.frameNavigated/UC-CLIENT", "Protected/refused-creator-reports-origin/Page.frameNavigated", "Protected/refused-creator-reports-origin/Runtime.executionContextCreated"},
		},
		{
			name: "DropProtectedHistory",
			edits: []unclassifiedEdit{
				{cdp + "conformance.go", "\t\tnt.protectedHistory[entry.ID.String()] = g.destinationReason(entry.URL, entry.UserTypedURL)\n\t\tnt.historyLocked = true\n", "\t\tnt.protectedHistory[entry.ID.String()] = g.destinationReason(entry.URL, entry.UserTypedURL)\n"},
				{cdp + "conformance.go", "\t\tif (e.URL != nil && g.o.Loaded(*e.URL)) || g.o.Loaded(e.UserTypedURL) {\n\t\t\treturn historyProtected\n\t\t}\n", ""},
			},
			named:      []string{"Protected/blank-page-protected-history"},
			incidental: []string{"Ordinary/verified-context-with-history"},
		},
		{
			name:       "IgnoreOwnIframeNavigationOrigin",
			edits:      edit("frameparents.go", "g.observeOwnFrameLocked(owner, f.ID, f.URL, f.SecurityOrigin, f.UnreachableURL)", "g.observeOwnFrameLocked(owner, f.ID, f.URL, \"\", f.UnreachableURL)"),
			named:      []string{"Protected/iframe-origin-client"},
			incidental: []string{"Ordinary/blank-child-unknown-parent-event", "Protected/own-frame-page-events", "Protected/failed-destination-not-frame-lifetime", "Protected/iframe-handoff/frame-event", "Protected/protected-iframe-locks-page", "Protected/same-process-sticky/full", "Protected/same-process-sticky/room"},
		},
		{
			name:  "IgnoreStickyFrameCarrier",
			edits: edit("framecarrier.go", "g.stickyFrameLocked(id) || t != nil && !t.gone && g.protectedIframeIDLocked(id)", "t != nil && !t.gone && g.targetLoadedLocked(t)"),
			named: []string{"Protected/sticky-iframe-name-tree", "Protected/sticky-iframe-name-event"},
		},
		{
			name:  "DropConfirmOwnOrigin",
			edits: edit("targetguard.go", "if g.o.Loaded(frame.URL) || g.o.Loaded(frame.SecurityOrigin) {\n\t\tg.rememberFrameOriginLocked(t.id, t.id, frame.URL, frame.SecurityOrigin)\n\t\tcheck.settle(false)", "if g.o.Loaded(frame.URL) {\n\t\tcheck.settle(false)"),
			named: []string{"Protected/iframe-handoff/confirmation"},
		},
		{
			name:  "DropProtectedFrameText",
			edits: edit("framecarrier.go", "func (g *guard) carrierOwnProtected(f map[string]any) bool {\n", "func (g *guard) carrierOwnProtected(f map[string]any) bool {\n\tif f != nil {return false}\n"),
			named: []string{"Protected/protected-frame-text"}, incidental: []string{"Ordinary/blank-child-of-protected-frame", "Protected/origin-only-tree-placeholder", "Protected/failed-destination-not-frame-lifetime", "Protected/sticky-iframe-name-event", "Protected/sticky-iframe-name-tree"},
		},
		{
			name:       "DropProtectedFailedLoad",
			edits:      edit("sealed.go", "t.sealedURL = f.UnreachableURL", "t.sealedURL = \"\""),
			named:      []string{"Protected/protected-failed-load"},
			incidental: []string{"Protected/protected-error-recovery", "Protected/protected-failure-after-ordinary-blank-read", "Sealed/protected", "Sealed/rejected"},
		},
		{
			name:       "ProtectByOpenerAlone",
			edits:      []unclassifiedEdit{{protectG, "return o.target(raw, typ, previous, opener, ev)", "if Inheriting(raw) && opener == OpenerProtected {return true}; return o.target(raw, typ, previous, opener, ev)"}},
			named:      []string{"Protected/protected-opener-hold-expiry", "Protected/protected-opener-inherited"},
			incidental: []string{"PopupOrigin/opaque", "PopupOrigin/read-error", "PopupOrigin/seven", "PopupOrigin/timeout", "PopupOrigin/vault"},
		},
		{
			name:  "KeepLatePrintHandle",
			edits: edit("paint.go", "delete(g.streams, res.Stream)", "g.streams[res.Stream] = true"),
			named: []string{"Protected/late-composite-reply"},
		},
		{
			name:       "DropProtectedChildDocument",
			edits:      edit("childdoc.go", "\t\tif o.Loaded(f.u) || protect.Unparseable(f.u) {\n", "\t\tif protect.Unparseable(f.u) {\n"),
			named:      []string{"Protected/protected-root-document"},
			incidental: []string{"Protected/protected-child-document"},
		},
		{
			name: "DropWorkerOwnContext", edits: edit("contextmark.go", " || workerTypes[t.typ] && c.AuxData.FrameID == \"\"", ""),
			named: []string{"Protected/worker-own-default-origin-NAV-W", "Protected/worker-own-default-origin-S-W"}, incidental: []string{"Ordinary/verified-worker-own-origin", "Protected/worker-witness-clear", "Protected/worker-witness-destroy", "Protected/worker-witness-guard-detach", "Protected/worker-witness-guard-release"},
		},
		{
			name:  "DropIframeOwnURL",
			edits: []unclassifiedEdit{{cdp + "guard.go", "\tif g.o.TargetWith(t.url, t.typ, previous, opener, ev) {\n", "\tif t.typ != \"iframe\" && g.o.TargetWith(t.url, t.typ, previous, opener, ev) {\n"}, {cdp + "frameorigin.go", "g.rememberFrameOriginLocked(t.id, t.id, t.url, \"\")", "return"}},
			named: []string{"Protected/protected-iframe-own-url"}, incidental: []string{"Ordinary/replay-swap", "Protected/iframe-handoff/listing", "Protected/iframe-handoff/target-url", "Protected/sticky-iframe-name-event", "Protected/sticky-iframe-name-tree"},
		},
		{
			name:  "DropExpiryProtectedHide",
			edits: edit("hold.go", "\tif g.targetProtectedLocked(h.target) {\n\t\treturn g.hideHeldPageAndTabsLocked(h, true, \"protected hide\")\n\t}\n", ""),
			named: []string{"Protected/protected-opener-hold-expiry"}, incidental: []string{"Protected/inherited-effective-origin/blank", "Protected/inherited-effective-origin/srcdoc"},
		},
	}
}

func unclassifiedSources(root string, mutation unclassifiedMutation) (map[string]string, error) {
	out := map[string]string{}
	for _, e := range mutation.edits {
		path := filepath.Join(root, e.file)
		source, ok := out[path]
		if !ok {
			data, err := os.ReadFile(path)
			if err != nil {
				return nil, err
			}
			source = string(data)
		}
		if e.anchor == "" || strings.Count(source, e.anchor) != 1 {
			return nil, fmt.Errorf("%s: anchor in %s must occur exactly once", mutation.name, e.file)
		}
		out[path] = strings.Replace(source, e.anchor, e.replacement, 1)
	}
	return out, nil
}

func unclassifiedTempFile(t *testing.T, dir, pattern string, data []byte) string {
	t.Helper()
	file, err := os.CreateTemp(dir, pattern)
	if err != nil {
		t.Fatal(err)
	}
	_, writeErr := file.Write(data)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		t.Fatal(err)
	}
	return file.Name()
}

func unclassifiedOverlay(t *testing.T, root, scratch string, sources map[string]string) string {
	t.Helper()
	replace := map[string]string{filepath.Join(root, unclassifiedTest): filepath.Join(root, unclassifiedFixture), filepath.Join(root, "internal/caps/cdp/sealed_wire_test.go"): filepath.Join(root, "test/integration/testdata/unclassified/sealed.go"), filepath.Join(root, "internal/caps/cdp/freshness_test.go"): filepath.Join(root, "test/integration/testdata/unclassified/freshness.go"), filepath.Join(root, "internal/caps/cdp/publication_test.go"): filepath.Join(root, "test/integration/testdata/unclassified/publication.go"), filepath.Join(root, "internal/caps/cdp/creator_test.go"): filepath.Join(root, "test/integration/testdata/unclassified/creator.go")}
	replace[filepath.Join(root, "internal/caps/cdp/taborders_test.go")] = filepath.Join(root, "test/integration/testdata/unclassified/taborders.go")
	replace[filepath.Join(root, "internal/caps/cdp/iframeadmission_test.go")] = filepath.Join(root, "test/integration/testdata/unclassified/iframeadmission.go")
	replace[filepath.Join(root, "internal/caps/cdp/decision_test.go")] = filepath.Join(root, "test/integration/testdata/unclassified/decision.go")
	replace[filepath.Join(root, "internal/caps/cdp/blankread_test.go")] = filepath.Join(root, "test/integration/testdata/unclassified/blankread.go")
	replace[filepath.Join(root, "internal/caps/cdp/sheetowner_test.go")] = filepath.Join(root, "test/integration/testdata/unclassified/sheetowner.go")
	replace[filepath.Join(root, "internal/caps/cdp/opaquesrcdoc_test.go")] = filepath.Join(root, "test/integration/testdata/unclassified/opaquesrcdoc.go")
	for path, source := range sources {
		replace[path] = unclassifiedTempFile(t, scratch, "source-*.go", []byte(source))
	}
	data, err := json.Marshal(map[string]any{"Replace": replace})
	if err != nil {
		t.Fatal(err)
	}
	return unclassifiedTempFile(t, scratch, "overlay-*.json", data)
}

func unclassifiedChild(t *testing.T, root, cache, overlay, run string) (string, int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	command := exec.CommandContext(ctx, "go", "test", "-count=1", "-vet=off", "-overlay", overlay, "-v", "-run", run, "./internal/caps/cdp")
	command.Dir = root
	command.Env = append(os.Environ(), "GOCACHE="+cache)
	output, err := command.CombinedOutput()
	if err == nil {
		return string(output), 0
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) || ctx.Err() != nil {
		t.Fatalf("guard test: %v, context: %v\n%s", err, ctx.Err(), output)
	}
	return string(output), exit.ExitCode()
}

var unclassifiedResult = regexp.MustCompile(`(?m)^\s*--- (PASS|FAIL|SKIP): Test(?:Unclassified|GuardOrder|Publication|Creator|TabOrder|BlankRead|Decision|Admission|SheetOwner|OpaqueSrcdoc)(\S+) \(`)

func unclassifiedRowsOf(output string) map[string]string {
	results := map[string]string{}
	parents := map[string]bool{}
	for _, match := range unclassifiedResult.FindAllStringSubmatch(output, -1) {
		name := match[2]
		if results[name] != "" {
			return nil
		}
		results[name] = match[1]
		if cut := strings.LastIndexByte(name, '/'); cut >= 0 {
			parents[name[:cut]] = true
		}
	}
	for name := range parents {
		delete(results, name)
	}
	return results
}

func unclassifiedCheck(t *testing.T, mutation unclassifiedMutation, baseline, results map[string]string) {
	t.Helper()
	expected := slices.Concat(mutation.named, mutation.incidental)
	seen := map[string]bool{}
	for _, row := range expected {
		if baseline[row] != "PASS" || seen[row] {
			t.Errorf("invalid failing row %q", row)
		}
		seen[row] = true
	}
	for row := range baseline {
		want := "PASS"
		if seen[row] {
			want = "FAIL"
		}
		if got := results[row]; got != want {
			t.Errorf("%s: got %q, want %s", row, got, want)
		}
	}
	for row, status := range results {
		if baseline[row] != "PASS" || status == "SKIP" {
			t.Errorf("unexpected row %q (%s)", row, status)
		}
	}
}

func TestCDPUnclassifiedFramesRowsAndMutants(t *testing.T) {
	cache := t.TempDir()
	t.Run("Ordering", func(t *testing.T) {
		t.Parallel()
		runGuardMatrix(t, cache, "^TestGuardOrder", 14, []unclassifiedMutation{
			{name: "RefuseWithoutFreshRead", edits: []unclassifiedEdit{{"internal/caps/cdp/guard.go", "nt.confirm.targetHint = true", "nt.confirm.targetHint = true; nt.confirm.settle(true)"}}, named: []string{"Freshness/error-before-protected-document", "Freshness/error-before-protected-origin", "Freshness/error-before-confirmed-failure", "Freshness/hint-before-confirmed-failure", "Freshness/event-during-protected-confirm", "Freshness/event-during-error-confirm"}},
			{name: "IgnoreDelayedSeal", edits: []unclassifiedEdit{{"internal/caps/cdp/guard.go", "v.loaded() || wasSealed && t.url != prevURL", "v.loaded() || wasSealed && false"}}, named: []string{"Freshness/error-before-confirmed-failure", "Freshness/hint-before-confirmed-failure", "Freshness/event-during-error-confirm"}},
			{name: "WaitForPausedBlank", edits: []unclassifiedEdit{{"internal/caps/cdp/guard_browser.go", "pausedRead := waiting && inheritingPopup(t)", "pausedRead := false && waiting && inheritingPopup(t)"}}, named: []string{"Popup/blank-success", "Popup/blank-failure", "Popup/blank-timeout", "Popup/blank-navigation-during-read"}},
			{name: "ReleaseBeforeDestination", edits: []unclassifiedEdit{{"internal/caps/cdp/hold.go", "t.popupRead != nil || inheritingPopup(t) && h.waiting && !h.hasReply && t.url == \"\"", "t.popupRead != nil"}}, named: []string{"Popup/empty-success", "Popup/empty-failure", "Popup/empty-timeout"}},
		})
	})
	t.Run("Publication", func(t *testing.T) {
		t.Parallel()
		runGuardMatrix(t, cache, "^TestPublication", 28, []unclassifiedMutation{
			{name: "RefusePlacedIframeTree", edits: []unclassifiedEdit{{"internal/caps/cdp/sealed.go", `f.ParentID != "" && (t.typ != "iframe" || f.ParentID != t.parentFrame)`, `f.ParentID != ""`}}, named: []string{"IframeSessionTree/Page.getFrameTree/placed", "IframeSessionTree/Page.getResourceTree/placed"}},
			{name: "IgnoreIframeTreeParent", edits: []unclassifiedEdit{{"internal/caps/cdp/sealed.go", `t.typ != "iframe" || f.ParentID != t.parentFrame`, `t.typ != "iframe"`}}, named: []string{"IframeSessionTree/Page.getFrameTree/wrong-parent", "IframeSessionTree/Page.getResourceTree/wrong-parent"}},
			{name: "EraseFailedChildMarker", edits: []unclassifiedEdit{{"internal/caps/cdp/framecarrier.go", `frame["url"] = url`, ""}}, named: []string{"FailedChildMarker/seven", "FailedChildMarker/vault", "FailedChildMarker/vault-x", "FailedChildMarker/preview", "FailedChildMarker/own", "FailedChildMarker/unparseable"}},
			{name: "PassFailedLeaseTree", edits: []unclassifiedEdit{{"internal/caps/cdp/guard_browser.go", "(failed || g.framesProtectedLocked(t.id))", "(failed && false || g.framesProtectedLocked(t.id))"}}, named: []string{"FailedRead/lease-root-ordinary"}},
			{name: "ForwardUnpinnedSealedRoot", edits: []unclassifiedEdit{{"internal/caps/cdp/guard_browser.go", "if g.treeRootSealedLocked(t, m.Result) {", "if false {"}}, named: []string{"FailedRead/remote-root-protected"}},
			{name: "LoseRedactedHintTitle", edits: []unclassifiedEdit{{"internal/caps/cdp/errorproof.go", "info.URL == nt.errorURL && g.o.Loaded(info.URL)", "false && info.URL == nt.errorURL && g.o.Loaded(info.URL)"}}, named: []string{"ErrorHint/Target.getTargetInfo", "ErrorHint/Target.getTargets"}},
			{name: "LoseParentCompletionOrder", edits: []unclassifiedEdit{{"internal/caps/cdp/framecompletion.go", "if !rootCompletionEvent(m) {", "if m != nil || !rootCompletionEvent(m) {"}}, named: []string{"ChildCompletion/ordinary", "ChildCompletion/protected", "ChildCompletion/removed", "ChildCompletion/retired", "ChildCompletion/deadline"}},
			{name: "KeepStaleSetupLatch", edits: []unclassifiedEdit{{"internal/caps/cdp/navguard.go", "g.confirmSetupCommitLocked(nt, m, before)", ""}}, named: []string{"SetupRecovery"}},
		})
	})
	t.Run("TabOrder", func(t *testing.T) {
		t.Parallel()
		runGuardMatrix(t, cache, "^TestTabOrder", 34, []unclassifiedMutation{
			{name: "NoAckErrorCut", edits: []unclassifiedEdit{{"internal/caps/cdp/sealedtab.go", "if r.retained != nil {\n\t\t\t\treturn browserVerdict{forward: refusal(*m.ID, m.SessionID, refusedTarget), send: g.cutSealedTabLocked(r)}", "if false {\n return browserVerdict{forward: refusal(*m.ID, m.SessionID, refusedTarget), send: g.cutSealedTabLocked(r)}"}}, named: []string{"Handshake/ack-error"}},
			{name: "StaleGateCuts", edits: []unclassifiedEdit{{"internal/caps/cdp/sealedtab.go", " && r.gate == gate", ""}}, named: []string{"Retained/stale-timer"}},
			{name: "NoSizeCap", edits: []unclassifiedEdit{{"internal/caps/cdp/sealedtabwait.go", " || len(data) > 64<<10", ""}}, named: []string{"Retained/over-limit"}},
			{name: "NoBlockConfirmed", edits: []unclassifiedEdit{{"internal/caps/cdp/sealedtabwait.go", " && nt.blockConfirmed && nt.blockedHistoryURL", " && nt.blockedHistoryURL"}}, named: []string{"Reject/pending-block"}},
			{name: "NoForgetRetained", edits: []unclassifiedEdit{{"internal/caps/cdp/sealedtab.go", "if r.retained != nil {\n\t\tdelete(g.hidden, r.retained.sid)", "if false {\n delete(g.hidden, r.retained.sid)"}}, named: []string{"Retained/parent-detach"}, incidental: []string{"Handshake/expired"}},
			{name: "NoDetachRetained", edits: []unclassifiedEdit{{"internal/caps/cdp/sealedtab.go", "if h := r.retained; h != nil && p.SessionID == h.sid {", "if h := r.retained; false && h != nil && p.SessionID == h.sid {"}}, named: []string{"Handshake/detached"}},
			{name: "OmitPrivateTabWitness", edits: []unclassifiedEdit{{"internal/caps/cdp/sealedtab.go", "t.sealWitness == nt.loaderID && ", ""}}, named: []string{"PrivateWitness"}},
			{name: "RequireSealBeforeTab", edits: []unclassifiedEdit{{"internal/caps/cdp/sealedtab.go", " || g.pendingTabPageLocked(t, tab)", ""}}, named: []string{"Handshake/precommit", "Handshake/precommit-revoked"}, incidental: []string{"Reject/ambiguous", "PrivateWitness"}},
			{name: "InvalidateMatchingSealHint", edits: []unclassifiedEdit{{"internal/caps/cdp/sealedtab.go", "r.page == t && !matches", "r.page == t && (!matches || true)"}}, named: []string{"Handshake/late-hint", "Handshake/late-hint-live"}},
			{name: "CountDuplicateSeal", edits: []unclassifiedEdit{{"internal/caps/cdp/sealedtabwait.go", `replaced := method == "Page.documentOpened"`, `replaced := method == "Page.frameNavigated" || method == "Page.documentOpened"`}}, named: []string{"Handshake/dup-private-enable", "Handshake/dup-client-stop", "Handshake/dup-client-live"}},
			{name: "CutPendingTabSetup", edits: []unclassifiedEdit{{"internal/caps/cdp/sealedtab.go", "return pageVerdict{wait: g.waitTabLocked(r)}", "return pageVerdict{reply:refusal(c.id,c.session,refusedTarget)}"}}, named: []string{"Handshake/pending-command"}, incidental: []string{"Retained/stale-timer"}},
			{name: "LosePendingTabChild", edits: []unclassifiedEdit{{"internal/caps/cdp/sealedtab.go", "if g.holdSealedChildLocked(", "if false && g.holdSealedChildLocked("}}, named: []string{"Handshake/pending-child", "Handshake/expired"}, incidental: []string{"Handshake/detached", "Retained/limit", "Retained/parent-detach", "Retained/stale-timer"}},
			{name: "CutPendingTabAck", edits: []unclassifiedEdit{{"internal/caps/cdp/sealedtab.go", "(!g.readySealedTabLocked(r) && !g.tabConfirmPendingLocked(r))", "!g.readySealedTabLocked(r)"}}, named: []string{"Handshake/pending-ack"}},
			{name: "KeepReplacedTabProof", edits: []unclassifiedEdit{{"internal/caps/cdp/sealedtabwait.go", " && r.page.sealEpoch == r.epoch", ""}}, named: []string{"Handshake/replacement"}},
		})
	})
	t.Run("Admission", func(t *testing.T) {
		t.Parallel()
		runGuardMatrix(t, cache, "^TestAdmission", admissionRows, admissionMutations())
	})
	t.Run("Decision", func(t *testing.T) {
		t.Parallel()
		runGuardMatrix(t, cache, "^TestDecision", decisionRows, decisionMutations())
	})
	t.Run("BlankRead", func(t *testing.T) {
		t.Parallel()
		runGuardMatrix(t, cache, "^TestBlankRead", blankReadRows, blankReadMutations())
	})
	t.Run("SheetOwner", func(t *testing.T) {
		t.Parallel()
		runGuardMatrix(t, cache, "^TestSheetOwner", sheetOwnerRows, sheetOwnerMutations())
	})
	t.Run("OpaqueSrcdoc", func(t *testing.T) {
		t.Parallel()
		runGuardMatrix(t, cache, "^TestOpaqueSrcdoc", opaqueSrcdocRows, opaqueSrcdocMutations())
	})
	t.Run("Creator", func(t *testing.T) {
		t.Parallel()
		runGuardMatrix(t, cache, "^TestCreator", 114, []unclassifiedMutation{
			{name: "ForgetRestoreTraffic", edits: []unclassifiedEdit{{"internal/caps/cdp/historyevents.go", "nt.window.restoreFull || nt.window.restores[rid]", "nt.window.restoreFull"}}, named: []string{"TransitionBack/client-first", "TransitionBack/private-first", "TransitionRestoreBound/late-after-lift", "TransitionRestoreBound/past-bound"}},
			{name: "KeepOldRestoreBound", edits: []unclassifiedEdit{{"internal/caps/cdp/historyevents.go", "len(h.restores) >= maxRestoreRequests", "len(h.restores) >= maxHeldAnswers"}}, named: []string{"TransitionRestoreBound/past-bound"}},
			{name: "ForgetRestoresOnLift", edits: []unclassifiedEdit{{"internal/caps/cdp/historywindow.go", "h.loader, h.url, h.origin = f.LoaderID, f.URL, f.SecurityOrigin", "h.loader, h.url, h.origin, h.restores = f.LoaderID, f.URL, f.SecurityOrigin, nil"}}, named: []string{"TransitionRestoreBound/late-after-lift", "TransitionRestoreBound/past-bound"}},
			{name: "ForgetWhenSaturated", edits: []unclassifiedEdit{{"internal/caps/cdp/historyevents.go", "\t\th.restoreFull = true\n\t\treturn\n", "\t\treturn\n"}}, named: []string{"TransitionRestoreBound/saturated"}},
			{name: "LockHistorySameDocument", edits: []unclassifiedEdit{{"internal/caps/cdp/historywindow.go", "!sameDocument[p.NavigationType]", `p.NavigationType!="sameDocument"`}}, named: []string{"TransitionSameDocument"}},
			{name: "LiftWithProtectedChild", edits: []unclassifiedEdit{{"internal/caps/cdp/historywindow.go", " || g.framesProtectedLocked(nt.target)", ""}}, named: []string{"TransitionReject/protected-child"}},
			{name: "PublishProtectedRestore", edits: []unclassifiedEdit{{"internal/caps/cdp/sealedpayload.go", "return g.protectedRestoreEventLocked(sid, method, p)", "return false && g.protectedRestoreEventLocked(sid, method, p)"}}, named: []string{"TransitionBack/client-first", "TransitionBack/private-first", "TransitionRestoreBound/late-after-lift", "TransitionRestoreBound/past-bound", "TransitionRestoreBound/saturated"}},
			{name: "IgnoreClientTraversalWindow", edits: []unclassifiedEdit{{"internal/caps/cdp/historywindow.go", "if nt.historyLocked && p.FrameID == id", "if m.SessionID==nt.session && nt.historyLocked && p.FrameID == id"}}, named: []string{"TransitionUnlock/client/requested", "TransitionUnlock/client/started", "TransitionUnlock/client/reload", "TransitionReject/old-private"}},
			{name: "KeepHistoryAfterCommit", edits: []unclassifiedEdit{{"internal/caps/cdp/historywindow.go", "nt.historyLocked && !g.ordinaryHistoryDocumentLocked(nt)", "nt.historyLocked && (true || !g.ordinaryHistoryDocumentLocked(nt))"}}, named: []string{"TransitionUnlock/client/requested", "TransitionUnlock/client/started", "TransitionUnlock/client/reload", "TransitionUnlock/private/requested", "TransitionUnlock/private/started", "TransitionUnlock/private/reload"}, incidental: []string{"TransitionRestoreBound/late-after-lift", "TransitionRestoreBound/past-bound", "TransitionRestoreBound/saturated", "TransitionSameDocument", "TransitionReject/protected-child", "RecoveredBurst/failed-block", "RecoveredBurst/ordinary-before-block", "RecoveredBurst/real-commit", "RecoveredBurst/with-history", "RecoveryDiscovery/current", "SealedTabTransport/matched", "SealedTabTransport/pending-page", "SealedTabTransport/prerender-sibling", "SubscriptionOrders/client-first", "SubscriptionOrders/late-discovery", "SubscriptionOrders/late-stop", "SubscriptionOrders/pending-confirm", "SubscriptionOrders/pending-hint", "SubscriptionOrders/private-first"}},
			{name: "HideOrdinaryHistoryMetadata", edits: []unclassifiedEdit{{"internal/caps/cdp/historyevents.go", "return g.o.Loaded(url)", "return url!=\"\""}}, named: []string{"TransitionBack/client-first", "TransitionBack/private-first"}, incidental: []string{"TransitionRestoreBound/past-bound"}},
			{name: "ForgetCheckedPreloadStamp", edits: []unclassifiedEdit{{"internal/caps/cdp/navguard.go", "if g.sealedAcks[k] && protect.SealedPreload", "if false && g.sealedAcks[k] && protect.SealedPreload"}}, named: []string{"PreloadReceipt/sealed", "PreloadReceipt/interleaved", "PreloadReceipt/recovery"}, incidental: []string{"SealedPolicy/error", "SealedPolicy/popup"}},
			{name: "SkipRecoveryWriteLock", edits: []unclassifiedEdit{{"internal/caps/cdp/sealedpayload.go", "locked := content && g.recoveryEventLocked(sid, method)", "locked := false"}}, named: []string{"RecoveryDiscovery/locked-before-write"}},
			{name: "LoseSealedTabTransport", edits: []unclassifiedEdit{{"internal/caps/cdp/sealedtab.go", "len(g.sealedTabs) >= maxHeldAnswers", "len(g.sealedTabs) >= 0"}}, named: []string{"SealedTabTransport/matched"}, incidental: []string{"SealedTabTransport/other-page", "SealedTabTransport/unknown-context", "SealedTabTransport/enable-error", "SealedTabTransport/stop-error", "SealedTabTransport/timeout", "SealedTabTransport/revoked", "SealedTabTransport/pending-page", "SealedTabTransport/unreadable-page", "SealedTabTransport/tab-changed", "SealedTabTransport/prerender", "SealedTabTransport/prerender-sibling"}},
			{name: "CutTabOnPrerenderSibling", edits: []unclassifiedEdit{{"internal/caps/cdp/sealedtab.go", "spare := !r.live && ", "spare := false && "}}, named: []string{"SealedTabTransport/prerender-sibling"}},
			{name: "LoseRecoveryDomainHold", edits: []unclassifiedEdit{{"internal/caps/cdp/sealed.go", "if t != nil && g.recoverySignalCandidate(t, g.navTargets[t.id]) {", "if false && t != nil && g.recoverySignalCandidate(t, g.navTargets[t.id]) {"}}, named: []string{"SubscriptionOrders/late-discovery", "SubscriptionOrders/late-stop"}, incidental: []string{"SubscriptionOrders/pending-confirm", "SubscriptionOrders/pending-hint"}},
			{name: "LosePrivateRecoveryContext", edits: []unclassifiedEdit{{"internal/caps/cdp/recoverysignal.go", "return d.target == nt && d.loader == nt.loaderID", "return false && d.target == nt && d.loader == nt.loaderID"}}, named: []string{"SubscriptionOrders/pending-confirm"}},
			{name: "OriginCheckEndsURLHold", edits: []unclassifiedEdit{{"internal/caps/cdp/guard.go", `g.explicit[t.id] == 0 && t.url == ""`, `g.explicit[t.id] == 0 && t.url == "" && !t.originChecked`}}, named: []string{"IframeURLHold/protected/seven", "IframeURLHold/protected/vault", "IframeURLHold/ordinary/seven", "IframeURLHold/ordinary/vault", "IframeURLHold/no-url/seven", "IframeURLHold/no-url/vault", "Iframe/empty-url"}},
			{name: "LoseRootBoundary", edits: []unclassifiedEdit{{"internal/caps/cdp/frameevents.go", "g.flushRootBoundaryLocked(m, v)", ""}}, named: []string{"RootBoundary/Page.frameStartedNavigating", "RootBoundary/Page.lifecycleEvent", "RootBoundary/Page.frameNavigated", "RootBoundary/private-first"}},
			{name: "OmitUntouchedSealProof", edits: []unclassifiedEdit{{"internal/caps/cdp/attachseal.go", "g.attachSealReads >= maxHeldAnswers", "g.attachSealReads >= 0"}}, named: []string{"HostedAttach/matching"}, incidental: []string{"HostedAttach/executing", "HostedAttach/origin", "HostedAttach/wrong-url", "HostedAttach/failed-read", "HostedAttach/timeout", "HostedAttach/stale"}},
			{name: "LoseBlockedRecovery", edits: []unclassifiedEdit{{"internal/caps/cdp/sealedpayload.go", "return nt.blockedSealed &&", "return false && nt.blockedSealed &&"}}, named: []string{"RecoveredBurst/event-only-recovery"}, incidental: []string{"SubscriptionOrders/client-first"}},
			{name: "SplitCompletionDelivery", edits: []unclassifiedEdit{{"internal/caps/cdp/framecompletion.go", "g.deliveryMu.Lock()\n\tdefer g.deliveryMu.Unlock()", ""}}, named: []string{"SharedDelivery"}},
			{name: "PassSealedPayload", edits: []unclassifiedEdit{{"internal/caps/cdp/sealedpayload.go", "r, ok := g.o.SealedPayload(method, encode(p))", "r, ok := encode(p), true"}}, named: []string{"SealedPayload/error", "SealedPayload/popup"}},
			{name: "ForgetSealedReceipt", edits: []unclassifiedEdit{{"internal/caps/cdp/sealedpayload.go", "g.sealedRequests[k] = true", "g.sealedRequests[k] = false"}}, named: []string{"SealedPayload/error", "SealedPayload/popup"}},
			{name: "PassSetupReplyPayload", edits: []unclassifiedEdit{{"internal/caps/cdp/guard_browser.go", "if meta.sealedAck &&", "if false && meta.sealedAck &&"}}, named: []string{"SealedPolicy/error", "SealedPolicy/popup"}, incidental: []string{"PreloadReceipt/extra-field"}},
			{name: "RefuseSealedSubscriptions", edits: []unclassifiedEdit{{"internal/caps/cdp/navguard.go", "if !protect.SealedCommandAllowed(c.method)", "if c.method==\"Runtime.enable\" || !protect.SealedCommandAllowed(c.method)"}}, named: []string{"SealedPolicy/error", "SealedPolicy/popup"}, incidental: []string{"RecoveryDiscovery/current", "RecoveryDiscovery/context-cleared", "RecoveryDiscovery/new-document", "RecoveryDiscovery/expired", "RecoveryDiscovery/pressure", "RecoveryDiscovery/locked-before-write", "SubscriptionOrders/private-first", "SubscriptionOrders/client-first", "SubscriptionOrders/late-discovery", "SubscriptionOrders/late-stop", "SubscriptionOrders/pending-confirm", "SubscriptionOrders/pending-hint", "SubscriptionOrders/failed-read"}},
			{name: "PassSealedRuntimeEvents", edits: []unclassifiedEdit{{"internal/caps/cdp/sealed.go", "if !protect.SealedContentEvent(m.Method) {", "if m.Method==\"Runtime.executionContextsCleared\" || !protect.SealedContentEvent(m.Method) {"}}, named: []string{"SealedPolicy/error", "SealedPolicy/popup"}},
			{name: "UnredactedSealedHistory", edits: []unclassifiedEdit{{"internal/caps/cdp/guard_browser.go", "return g.historyReplyLocked(m, data)", "return browserVerdict{forward:data}"}}, named: []string{"SealedPolicy/error", "SealedPolicy/popup"}},
			{name: "ListSealedChildren", edits: []unclassifiedEdit{{"internal/caps/cdp/guard.go", "g.iframeHeldLocked(id) || iframeOriginRestricted(g.targets[id]) ||", "g.iframeHeldLocked(id) || g.probingFrameOriginLocked(id) ||"}}, named: []string{"Iframe/context-error", "Iframe/empty-url", "Iframe/failed-attach", "Iframe/failed-frame", "Iframe/missing-origin", "Iframe/timeout", "Iframe/wrong-frame", "Iframe/wrong-url"}, incidental: []string{"IframeURLHold/no-url/seven", "IframeURLHold/no-url/vault"}},
			{name: "TrustLockedWorkerOwner", edits: []unclassifiedEdit{{"internal/caps/cdp/workerorigin.go", "!owner.gone && g.framesProtectedLocked(owner.id)", "!owner.gone && false"}}, named: []string{"Worker/protected", "Worker/ordinary", "Worker/unreadable", "Worker/lost-witness"}},
			{name: "OpenUnreadableIframe", edits: []unclassifiedEdit{{"internal/caps/cdp/iframeoriginprobe.go", "t.originUnreadable = true", "t.originUnreadable = false"}}, named: []string{"Iframe/failed-attach", "Iframe/failed-frame", "Iframe/timeout", "Iframe/wrong-frame", "Iframe/wrong-url", "Iframe/missing-origin", "Iframe/context-error", "Iframe/empty-url"}, incidental: []string{"IframeURLHold/no-url/seven", "IframeURLHold/no-url/vault", "IframeURLHold/ordinary/seven", "IframeURLHold/ordinary/vault"}},
			{name: "TrustOpaqueFrameTree", edits: []unclassifiedEdit{{"internal/caps/cdp/iframeoriginprobe.go", "return g.readIframeContextLocked(t, p)", "p.confirming=true;g.finishIframeOriginLocked(t,true);return nil"}}, named: []string{"Iframe/protected-context", "Iframe/context-error", "Iframe/ordinary", "Iframe/opaque"}, incidental: []string{"Iframe/wrong-url", "IframeURLHold/ordinary/seven", "IframeURLHold/ordinary/vault"}},
			{name: "RequireSameSessionOOPIFCommit", edits: []unclassifiedEdit{{"internal/caps/cdp/framecompletion.go", "state == frameHidden || state == frameVisible && g.liveOOPIFLocked(child)", "child == frame && state == frameHidden"}}, named: []string{"Completion/protected-oopif", "Completion/ordinary-oopif"}},
			{name: "DropFullCompletion", edits: []unclassifiedEdit{{"internal/caps/cdp/framecompletion.go", "page = append(page, raw)\n\tv.page = append(page, v.page...)", "v.page = append(page, v.page...)"}}, named: []string{"Completion/capacity", "Completion/reservation"}},
			{name: "RestoreLongCompletionHold", edits: []unclassifiedEdit{{"internal/caps/cdp/framecompletion.go", "min(holdTimeout(), parentCompletionBound)", "holdTimeout()"}}, named: []string{"Completion/deadline"}},
		})
	})
	runGuardMatrix(t, cache, unclassifiedRun, unclassifiedRows, unclassifiedMutations())
}

func runGuardMatrix(t *testing.T, cache, run string, count int, mutations []unclassifiedMutation) {
	t.Helper()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	sources := make([]map[string]string, len(mutations))
	for i, mutation := range mutations {
		sources[i], err = unclassifiedSources(root, mutation)
		if err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("checked %d mutation anchors", len(mutations))
	scratch := t.TempDir()
	output, code := unclassifiedChild(t, root, cache, unclassifiedOverlay(t, root, scratch, nil), run)
	baseline := unclassifiedRowsOf(output)
	if code != 0 || len(baseline) != count {
		t.Fatalf("guard rows: exit %d, %d rows, want %d\n%s", code, len(baseline), count, output)
	}
	for row, status := range baseline {
		if status != "PASS" {
			t.Fatalf("%s: got %s, want PASS\n%s", row, status, output)
		}
	}
	for i, mutation := range mutations {
		t.Run(mutation.name, func(t *testing.T) {
			t.Parallel()
			output, code := unclassifiedChild(t, root, cache, unclassifiedOverlay(t, root, scratch, sources[i]), run)
			if code != 1 || strings.Contains(output, "panic:") {
				t.Errorf("guard rows: exit %d, want 1", code)
			}
			unclassifiedCheck(t, mutation, baseline, unclassifiedRowsOf(output))
			if t.Failed() {
				t.Log(output)
			}
		})
	}
}
