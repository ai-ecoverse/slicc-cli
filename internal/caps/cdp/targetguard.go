package cdp

import (
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/protect"
)

func (g *guard) beginConfirmLocked(nt *navTarget) {
	if t := g.targets[nt.target]; t != nil {
		t.eventConfirm = nil
	}
	if nt.confirm == nil || nt.confirm.done {
		nt.confirming = false
		nt.confirm = &navTarget{ready: make(chan struct{}), start: time.Now(), failedLoadGen: g.errorProofGenOfLocked(nt.target)}
		g.ownNav(nt.confirm)
		g.invalidatePlacement()
		nt.confirm.awayAt = g.reads.away(nt.confirm.start)
	}
	if nt.failed {
		nt.confirm.settle(true)
	}
}

func (g *guard) confirmTargetLocked(nt *navTarget) [][]byte {
	check := nt.confirm
	if check == nil || check.done || nt.confirming || nt.session == "" || nt.failed {
		return nil
	}
	nt.confirming = true
	g.confirmSeq++
	issued := g.confirmSeq
	check.issuedSeq = issued
	check.observationAt = nt.commits
	revision := nt.revision
	g.noteHistoryHoldConfirmIssuedLocked(nt.target, issued)
	observe := g.consoleTreeObserver(nt)
	return [][]byte{g.callbackLocked(nt.session, "Page.getFrameTree", nil, func(m message) [][]byte {
		if nt.confirm == check && !check.done && nt.revision == revision {
			observe(m)
		}
		return g.confirmedTargetLocked(nt, check, revision, issued, m)
	})}
}

func (g *guard) confirmedTargetLocked(nt, check *navTarget, revision int, issuedSeq int64, m message) [][]byte {
	if g.navTargets[nt.target] != nt {
		return nil
	}
	if nt.confirm != check {
		return g.confirmTargetLocked(nt)
	}
	nt.confirming = false
	if check.done {
		return g.observeExpiredConfirmLocked(nt, check, revision, m)
	}
	if revision != nt.revision {
		if time.Since(check.start) >= holdTimeout() {
			g.logf("cdp: confirm retries hit the hold bound target=%s", nt.target)
			if t := g.targets[nt.target]; g.confirmUnclassifiedLocked(nt, t) {
				return g.passUnclassifiedConfirmLocked(nt, check, t, issuedSeq)
			}
			check.settle(true)
			return nil
		}
		return g.confirmTargetLocked(nt)
	}
	var result struct {
		FrameTree struct {
			Frame json.RawMessage `json:"frame"`
		} `json:"frameTree"`
	}
	var frame confirmFrame
	if m.Error != nil || json.Unmarshal(m.Result, &result) != nil || json.Unmarshal(result.FrameTree.Frame, &frame) != nil || frame.ID != nt.target || (frame.ParentID != "" && !nt.iframe) {
		if t := g.targets[nt.target]; g.confirmUnclassifiedLocked(nt, t) {
			return g.passUnclassifiedConfirmLocked(nt, check, t, issuedSeq)
		}
		check.settle(true)
		hide := g.releaseHistoryHoldsForConfirmLocked(nt.target, false, issuedSeq)
		if check.failedLoadGen != g.errorProofGenOfLocked(nt.target) {
			return hide
		}
		t := g.targets[nt.target]
		if t != nil && !nt.iframe && chromeErrorDocument(t.url) && g.heldFailedLoadLocked(t.id) {
			g.setErrorProofLocked(t.id, errorProofFailed)
			return append(hide, g.finishFailedLoadHeldLocked(t.id, true)...)
		}
		return hide
	}
	t := g.targets[nt.target]
	if t == nil || t.gone {
		check.settle(true)
		return g.releaseHistoryHoldsForConfirmLocked(nt.target, false, issuedSeq)
	}
	var send [][]byte
	if nt.iframe && frame.ParentID != "" {
		send = g.noteFrameParentLocked(t.id, frame.ParentID)
	}
	send = append(send, g.confirmFrameDocumentLocked(nt, check, t, frame, result.FrameTree.Frame, issuedSeq)...)
	if check.failedLoadGen != g.errorProofGenOfLocked(nt.target) {
		return send
	}
	return append(send, g.finishFailedLoadAfterConfirmLocked(t, frame)...)
}

func (g *guard) observeExpiredConfirmLocked(nt, check *navTarget, revision int, m message) [][]byte {
	if !check.observeLate || nt.revision != revision || check.failedLoadGen != g.errorProofGenOfLocked(nt.target) || m.Error != nil {
		return nil
	}
	var reply struct {
		Tree struct {
			Frame confirmFrame `json:"frame"`
		} `json:"frameTree"`
	}
	if json.Unmarshal(m.Result, &reply) != nil {
		return nil
	}
	frame := reply.Tree.Frame
	t := g.targets[nt.target]
	if t == nil || t.gone || frame.ID != nt.target || frame.ParentID != "" || frame.URL == "" {
		return nil
	}
	knownDestination := frame.UnreachableURL != "" && !protect.Inheriting(frame.UnreachableURL)
	if !chromeErrorDocument(frame.URL) && !protect.Inheriting(frame.URL) || knownDestination || g.ordinaryOwnOrigin(frame.SecurityOrigin) {
		check.observeLate = false
	}
	g.noteErrorPageSnapshotLocked(nt, frame.URL, frame.SecurityOrigin, frame.UnreachableURL)
	g.observeSealedLocked(t, nt, frame)
	if g.o.Loaded(frame.URL) || g.o.Loaded(frame.SecurityOrigin) {
		g.rememberFrameOriginLocked(t.id, t.id, frame.URL, frame.SecurityOrigin)
		return g.markExecutingFrameLocked(t)
	}
	if g.o.Loaded(frame.UnreachableURL) {
		g.setErrorProofLocked(t.id, errorProofProtected)
	}
	return nil
}

type confirmFrame struct {
	ID             string `json:"id"`
	ParentID       string `json:"parentId"`
	URL            string `json:"url"`
	LoaderID       string `json:"loaderId"`
	SecurityOrigin string `json:"securityOrigin"`
	UnreachableURL string `json:"unreachableUrl"`
}

func (g *guard) confirmFrameDocumentLocked(nt, check *navTarget, t *target, frame confirmFrame, raw json.RawMessage, issuedSeq int64) [][]byte {
	g.noteSetupProtectedConfirmLocked(nt, t, frame)
	g.noteFrameKeptLocked(nt, frame.URL, frame.SecurityOrigin)
	if frame.LoaderID != "" {
		nt.loaderID = frame.LoaderID
		g.invalidatePlacement()
	}
	g.recordConfirmedOriginLocked(t, nt, frame, raw)
	g.observeSealedLocked(t, nt, frame)
	t.noteTabWitness(frame)
	g.contextMarkBaselineLocked(t, frame.ID, frame.LoaderID)
	g.noteErrorPageSnapshotLocked(nt, frame.URL, frame.SecurityOrigin, frame.UnreachableURL)
	if g.o.Loaded(frame.URL) || g.o.Loaded(frame.SecurityOrigin) {
		g.rememberFrameOriginLocked(t.id, t.id, frame.URL, frame.SecurityOrigin)
		check.settle(false)
		send := g.markExecutingFrameLocked(t)
		return append(send, g.releaseHistoryHoldsForConfirmLocked(nt.target, false, issuedSeq)...)
	}
	ev := protect.Evidence{DocumentURL: frame.URL, UnreachableURL: frame.UnreachableURL}
	errorPage := protect.ErrorPage(frame.UnreachableURL, ev) && !protect.Inheriting(frame.UnreachableURL)
	if g.hasSealedFrameLocked(t.id) {
		errorPage = true
	}
	if frame.UnreachableURL != "" && g.o.Loaded(frame.UnreachableURL) && !errorPage {
		check.settle(true)
		return g.releaseHistoryHoldsForConfirmLocked(nt.target, false, issuedSeq)
	}
	if !errorPage && protect.Inheriting(frame.URL) {
		if !g.verifiedOwnOrdinaryLocked(t) && (g.o.Target(frame.URL, t.protected, g.openerState(t)) || g.inheritedParentProtectedLocked(t, frame.ParentID)) {
			check.reason = g.frameParentReasonLocked(t, frame.ParentID)
			check.settle(true)
			return g.releaseHistoryHoldsForConfirmLocked(nt.target, false, issuedSeq)
		}
		check.settle(false)
		g.stampHistoryHoldReadIdentityLocked(nt.target, frame)
		g.clearSetupProtectedLocked(nt, issuedSeq)
		return g.releaseHistoryHoldsForConfirmLocked(nt.target, true, issuedSeq)
	}
	if errorPage {
		check.settle(false)
		return g.navEventLocked(nt, &message{Method: "Page.frameNavigated", Params: encode(map[string]any{"frame": raw})})
	}
	check.settle(false)
	g.stampHistoryHoldReadIdentityLocked(nt.target, frame)
	g.clearSetupProtectedLocked(nt, issuedSeq)
	return g.releaseHistoryHoldsForConfirmLocked(nt.target, true, issuedSeq)
}

func (g *guard) confirmUnclassifiedLocked(nt *navTarget, t *target) bool {
	if nt == nil || t == nil || t.gone || t.protected || nt.historyLocked || g.o.Loaded(nt.errorURL) || g.o.Loaded(t.url) || g.o.Loaded(nt.documentURL) || g.o.Loaded(nt.navigationURL) || contextOriginProtected(g.o, nt.defaultOrigin) || g.errorProofOfLocked(t.id) == errorProofProtected {
		return false
	}
	if chromeErrorDocument(nt.documentURL) && g.o.Loaded(nt.securityOrigin) {
		return false
	}
	if g.unclassifiedTargetLocked(t) || t.opaqueDocument.current(nt) {
		return true
	}
	return nt.documentURL != "" && (protect.Inheriting(nt.documentURL) || chromeErrorDocument(nt.documentURL))
}

func (g *guard) unclassifiedTargetLocked(t *target) bool {
	return t != nil && !t.gone && !t.protected && (protect.Inheriting(t.url) || chromeErrorDocument(t.url))
}

func (g *guard) passUnclassifiedConfirmLocked(nt, check *navTarget, t *target, issuedSeq int64) [][]byte {
	g.logf("cdp: treating an unclassified document as ordinary target=%s", nt.target)
	check.settle(false)
	send := g.releaseHistoryHoldsForConfirmLocked(nt.target, true, issuedSeq)
	if check.failedLoadGen != g.errorProofGenOfLocked(nt.target) || nt.iframe || !chromeErrorDocument(t.url) || !g.heldFailedLoadLocked(t.id) {
		return send
	}
	return append(send, g.deliverOrdinaryFailedLoadLocked(t.id)...)
}

func inheritedParentID(t *target, parentID string) string {
	if parentID != "" || t.typ == "iframe" {
		return parentID
	}
	if t.openerFrame != "" {
		return t.openerFrame
	}
	return t.opener
}

func (g *guard) inheritedParentLocked(t *target, parentID string) *target {
	id := inheritedParentID(t, parentID)
	if parent := g.targets[id]; parent != nil {
		return parent
	}
	return g.frameOwnerLocked(id, t.ctx)
}

func (g *guard) frameParentReasonLocked(t *target, parentID string) string {
	parent := g.inheritedParentLocked(t, parentID)
	if parent == nil && t.openerFrame != "" && inheritedParentID(t, parentID) == t.openerFrame {
		if opener := g.targets[t.opener]; opener != nil && opener.gone {
			parent = opener
		}
	}
	if parent != nil && parent.gone {
		return "inherited document has a gone opener or parent"
	}
	if parent == nil || g.navTargets[parent.id] == nil {
		return "inherited document has an unknown opener or parent; slicc never confirmed it"
	}
	return ""
}

func (g *guard) inheritedParentProtectedLocked(t *target, parentID string) bool {
	id := inheritedParentID(t, parentID)
	if id == "" || t.typ == "iframe" {
		return false
	}
	if g.stickyFrameLocked(id) || g.targets[id] == nil && g.o.Loaded(g.childFrames[id]) {
		return true
	}
	parent := g.inheritedParentLocked(t, parentID)
	if parent == nil {
		return false
	}
	if parent.protected || !parent.gone && g.decide(parent, parent.protected) {
		return true
	}
	nt := g.navTargets[parent.id]
	return g.historyLockActive(nt)
}

func (g *guard) confirmReasonLocked(nt *navTarget) string {
	if nt.confirm.reason != "" {
		return refusedGuard + ": " + nt.confirm.reason
	}
	return refusedGuard
}

func (g *guard) targetReasonLocked(id string) string {
	if t := g.targets[id]; t != nil && !t.gone && !t.protected && t.originUnreadable {
		return refusedSealed
	}
	if g.targetProtectedLocked(id) || g.workerConcealedLocked(id) || g.iframeConcealedLocked(id) {
		return refusedTarget
	}
	if !g.sealedLocked(id) && g.targetUnconfirmedLocked(id) {
		return g.confirmReasonLocked(g.navTargets[id])
	}
	return ""
}

type touchReservation struct {
	target string
	seq    int
}

const closeProofPending = "\x00close-proof"

func (g *guard) closeTargetReasonLocked(id string) string {
	if id == "" {
		return ""
	}
	if g.hostTargetLocked(id) {
		g.logf("cdp: closeTarget refused target=%s why=host", id)
		return refusedTarget
	}
	t := g.targets[id]
	if t == nil || t.gone {
		return g.targetReasonLocked(id)
	}
	switch t.typ {
	case "page", "tab":
		if popupSealed(t) {
			return ""
		}
		if g.targetProtectedLocked(id) && !g.streamClosableLocked(id) {
			why := "not-touched-or-opened"
			if g.openedIneligible[id] {
				why = "opened-ineligible"
			} else if _, ok := g.openedSeenAt[id]; ok {
				why = "seen-not-opened"
			}
			g.logf("cdp: closeTarget refused target=%s type=%s why=%s touched=%t opened=%t seenAt=%d touchSeq=%d opener=%s openerFrame=%s", id, t.typ, why, g.navTargets[id] != nil, g.opened[id], g.openedSeenAt[id], g.touchSeq, t.opener, t.openerFrame)
			return refusedTarget
		}
		if g.closeNeedsProofLocked(id) {
			return closeProofPending
		}
		return g.closeTargetFinalLocked(id)
	case "browser":
		g.logf("cdp: closeTarget refused target=%s why=browser", id)
		return refusedTarget
	}
	g.logf("cdp: closeTarget refused target=%s type=%s why=non-page", id, t.typ)
	return g.targetReasonLocked(id)
}

func (g *guard) closeTargetFinalLocked(id string) string {
	if g.keptCloseLocked(id) {
		g.logf("cdp: closeTarget refused target=%s type=%s why=kept", id, g.targets[id].typ)
		return refusedTarget
	}
	return ""
}

func (g *guard) streamClosableLocked(id string) bool {
	return g.navTargets[id] != nil || g.opened[id]
}

func (g *guard) closeNeedsProofLocked(id string) bool {
	nt := g.navTargets[id]
	if nt == nil || nt.session == "" {
		return false
	}
	navigating := nt.mayCommitInFlight()
	if !navigating || nt.navigationURL != "" {
		return false
	}
	t := g.targets[id]
	documentURL := ""
	if t != nil {
		documentURL = t.url
	}
	if nt.documentURL != "" {
		documentURL = nt.documentURL
	}
	if g.recordedProtectedErrorPageLocked(nt, documentURL) {
		return false
	}
	return true
}

func (g *guard) keptCloseLocked(id string) bool {
	t := g.targets[id]
	if t == nil || t.gone {
		return false
	}
	nt := g.navTargets[id]
	documentURL := t.url
	if nt != nil && nt.documentURL != "" {
		documentURL = nt.documentURL
	}
	if g.recordedProtectedErrorPageLocked(nt, documentURL) && !g.navigationAfterErrorLocked(nt) {
		return false
	}
	navigating := nt != nil && nt.mayCommitInFlight()
	if navigating && (nt.navigationURL == "" || g.o.Kept(nt.navigationURL)) {
		return true
	}
	if g.o.Kept(t.url) || g.o.Kept(documentURL) {
		return true
	}
	return g.keptInheritedLocked(t, documentURL)
}

func (g *guard) recordedProtectedErrorPageLocked(nt *navTarget, documentURL string) bool {
	if chromeErrorDocument(documentURL) {
		return true
	}
	return nt != nil && nt.errorURL != "" && g.o.Loaded(nt.errorURL)
}

func (g *guard) navigationAfterErrorLocked(nt *navTarget) bool {
	if nt == nil || !nt.errorRecorded {
		return false
	}
	return nt.navGen > nt.errorNavGen && nt.mayCommitInFlight()
}

func (nt *navTarget) noteBlockedLoader(frame, loader string) {
	if frame != nt.target || loader == "" {
		return
	}
	if _, ok := nt.loading[loader]; !ok {
		return
	}
	if nt.blockedLoaders == nil {
		nt.blockedLoaders = map[string]bool{}
	}
	for l := range nt.blockedLoaders {
		if _, ok := nt.loading[l]; !ok {
			delete(nt.blockedLoaders, l)
		}
	}
	nt.blockedLoaders[loader] = true
}

func (nt *navTarget) mayCommitInFlight() bool {
	if nt.unsure {
		return true
	}
	for l := range nt.loading {
		if !nt.blockedLoaders[l] {
			return true
		}
	}
	return false
}

func (g *guard) noteErrorPageSnapshotLocked(nt *navTarget, url, origin, unreachable string) {
	if nt == nil {
		return
	}
	if !chromeErrorDocument(url) && (unreachable == "" || !g.o.Loaded(unreachable)) {
		return
	}
	if url != "" {
		nt.documentURL = url
	}
	if origin != "" {
		nt.securityOrigin = origin
	}
	if unreachable != "" {
		nt.errorURL = unreachable
		g.invalidatePlacement()
	}
	nt.errorRecorded = true
	nt.errorNavGen = nt.navGen
}

func (g *guard) applyCloseProofLocked(id string, m message, gen, rev int) bool {
	nt := g.navTargets[id]
	if nt == nil || m.Error != nil || nt.navGen != gen || nt.revision != rev {
		return false
	}
	var result struct {
		FrameTree struct {
			Frame struct {
				ID             string `json:"id"`
				ParentID       string `json:"parentId"`
				URL            string `json:"url"`
				SecurityOrigin string `json:"securityOrigin"`
				UnreachableURL string `json:"unreachableUrl"`
			} `json:"frame"`
		} `json:"frameTree"`
	}
	if json.Unmarshal(m.Result, &result) != nil {
		return false
	}
	frame := result.FrameTree.Frame
	if frame.ID != nt.target || (frame.ParentID != "" && !nt.iframe) {
		return false
	}
	if nt.navGen != gen || nt.revision != rev {
		return false
	}
	g.noteFrameKeptLocked(nt, frame.URL, frame.SecurityOrigin)
	if chromeErrorDocument(frame.URL) || frame.UnreachableURL != "" && g.o.Loaded(frame.UnreachableURL) {
		if frame.URL != "" {
			nt.documentURL = frame.URL
		}
		if frame.SecurityOrigin != "" {
			nt.securityOrigin = frame.SecurityOrigin
		}
		if frame.UnreachableURL != "" {
			nt.errorURL = frame.UnreachableURL
			g.invalidatePlacement()
		}
		nt.errorRecorded = true
		nt.errorNavGen = gen
	}
	return true
}

func chromeErrorDocument(raw string) bool {
	return strings.HasPrefix(raw, "chrome-error:") || raw == "chrome-error://chromewebdata/"
}

func (g *guard) keptInheritedLocked(t *target, documentURL string) bool {
	if t == nil {
		return false
	}
	inheriting := protect.Inheriting(documentURL) || opaqueOrNonHTTPDocument(documentURL)
	nt := g.navTargets[t.id]
	if nt != nil {
		for _, origin := range []string{nt.securityOrigin, nt.keptOrigin} {
			if origin != "" && (g.o.KeptInherited(documentURL, origin) || g.o.KeptInherited(t.url, origin)) {
				return true
			}
		}
	}
	if g.keptURLLatch[t.id] && inheriting {
		return true
	}
	if !inheriting && documentURL != "" && !protect.Inheriting(t.url) && t.url != "" {
		return false
	}
	for _, id := range []string{t.opener, t.openerFrame} {
		if id == "" {
			continue
		}
		c := g.targets[id]
		if c == nil || c.gone {
			continue
		}
		if g.o.KeptInherited(documentURL, c.url) || g.o.KeptInherited(t.url, c.url) {
			return true
		}
	}
	return false
}

func opaqueOrNonHTTPDocument(raw string) bool {
	return protect.Inheriting(raw) || raw == "" || strings.HasPrefix(raw, "about:") || (!strings.HasPrefix(raw, "http:") && !strings.HasPrefix(raw, "https:") && raw != "")
}

func (g *guard) noteFrameKeptLocked(nt *navTarget, url, origin string) {
	if nt == nil {
		return
	}
	if origin != "" {
		nt.securityOrigin = origin
	}
	if url != "" {
		nt.documentURL = url
	}
	g.noteKeptLatchLocked(nt)
}

func (g *guard) noteKeptLatchLocked(nt *navTarget) {
	if nt == nil {
		return
	}
	doc := nt.documentURL
	origin := nt.securityOrigin
	if chromeErrorDocument(doc) {
		return
	}
	if g.o.Kept(doc) || g.o.Kept(origin) || origin != "" && g.o.KeptInherited(doc, origin) {
		if origin != "" {
			nt.keptOrigin = origin
		}
		g.keptURLLatch[nt.target] = true
		return
	}
	if doc == "" || protect.Inheriting(doc) || opaqueOrNonHTTPDocument(doc) {
		return
	}
	nt.keptOrigin = ""
	delete(g.keptURLLatch, nt.target)
}

func openedSeenBound() int {
	n, err := strconv.Atoi(strings.TrimSpace(os.Getenv(OpenedSeenBoundEnv)))
	if err != nil || n <= 0 {
		return maxOpenedSeen
	}
	return min(n, maxOpenedSeen)
}

func (g *guard) noteStreamOpenedLocked(info targetInfo) {
	if info.TargetID == "" || g.listed[info.TargetID] || g.opened[info.TargetID] || g.openedIneligible[info.TargetID] {
		return
	}
	typ := info.Type
	if typ == "" {
		if t := g.targets[info.TargetID]; t != nil {
			typ = t.typ
		}
	}
	if typ != "page" && typ != "tab" {
		return
	}
	first := false
	if _, seen := g.openedSeenAt[info.TargetID]; !seen {
		if g.targets[info.TargetID] != nil {
			g.openedIneligible[info.TargetID] = true
			delete(g.openedWait, info.TargetID)
			g.logf("cdp: stream-opened ineligible known-without-sight target=%s type=%s touchSeq=%d", info.TargetID, typ, g.touchSeq)
			return
		}
		if !g.markOpenedSeenLocked(info.TargetID) {
			g.openedIneligible[info.TargetID] = true
			delete(g.openedWait, info.TargetID)
			g.logf("cdp: stream-opened ineligible sight-bound target=%s type=%s touchSeq=%d bound=%d", info.TargetID, typ, g.touchSeq, openedSeenBound())
			return
		}
		first = true
	}
	parent := info.OpenerID
	if parent == "" {
		parent = info.OpenerFrameID
	}
	if parent == "" {
		if first {
			g.logf("cdp: stream-opened first sight target=%s type=%s opener= openerFrame= seenAt=%d touchSeq=%d openerTouched=false", info.TargetID, typ, g.openedSeenAt[info.TargetID], g.touchSeq)
		}
		return
	}
	parentTouch, ok := g.touchedAt[parent]
	if first {
		g.logf("cdp: stream-opened first sight target=%s type=%s opener=%s openerFrame=%s seenAt=%d touchSeq=%d openerTouched=%t parentTouch=%d", info.TargetID, typ, info.OpenerID, info.OpenerFrameID, g.openedSeenAt[info.TargetID], g.touchSeq, ok, parentTouch)
	}
	if !ok {
		g.openedWait[info.TargetID] = parent
		return
	}
	if parentTouch > g.openedSeenAt[info.TargetID] {
		g.openedIneligible[info.TargetID] = true
		delete(g.openedWait, info.TargetID)
		g.logf("cdp: stream-opened ineligible target=%s opener=%s seenAt=%d parentTouch=%d", info.TargetID, parent, g.openedSeenAt[info.TargetID], parentTouch)
		return
	}
	delete(g.openedWait, info.TargetID)
	g.markStreamOpenedLocked(info.TargetID)
	g.logf("cdp: stream-opened marked target=%s opener=%s seenAt=%d parentTouch=%d", info.TargetID, parent, g.openedSeenAt[info.TargetID], parentTouch)
}

func (g *guard) forgetOpenedSeenLocked(id string) {
	if id == "" {
		return
	}
	delete(g.openedSeenAt, id)
	delete(g.openedIneligible, id)
	delete(g.openedWait, id)
	kept := g.openedSeenOrder[:0]
	for _, old := range g.openedSeenOrder {
		if old != id {
			kept = append(kept, old)
		}
	}
	g.openedSeenOrder = kept
}

func (g *guard) trimOpenedSeenLocked() {
	kept := g.openedSeenOrder[:0]
	for _, old := range g.openedSeenOrder {
		t := g.targets[old]
		if t != nil && !t.gone {
			kept = append(kept, old)
			continue
		}
		delete(g.openedSeenAt, old)
		delete(g.openedIneligible, old)
		delete(g.openedWait, old)
	}
	g.openedSeenOrder = kept
}

func (g *guard) markOpenedSeenLocked(id string) bool {
	if id == "" {
		return false
	}
	if _, ok := g.openedSeenAt[id]; ok {
		return true
	}
	g.trimOpenedSeenLocked()
	if len(g.openedSeenOrder) >= openedSeenBound() {
		return false
	}
	g.openedSeenAt[id] = g.touchSeq
	g.openedSeenOrder = append(g.openedSeenOrder, id)
	return true
}

func (g *guard) trimTouchedLocked() {
	kept := g.touchedOrder[:0]
	for _, old := range g.touchedOrder {
		t := g.targets[old]
		if t != nil && !t.gone {
			kept = append(kept, old)
			continue
		}
		delete(g.touchedAt, old)
	}
	g.touchedOrder = kept
}

func (g *guard) noteWireTouchLocked(k callKey, id string) {
	if id == "" {
		return
	}
	if _, ok := g.touchedAt[id]; ok {
		return
	}
	if _, ok := g.pendingTouch[k]; ok {
		return
	}
	g.touchSeq++
	g.pendingTouch[k] = touchReservation{target: id, seq: g.touchSeq}
}

func (g *guard) dropPendingTouchLocked(k callKey) {
	delete(g.pendingTouch, k)
}

func (g *guard) pendingTouchSeqLocked(id string) (int, bool) {
	best := 0
	found := false
	for _, r := range g.pendingTouch {
		if r.target != id {
			continue
		}
		if !found || r.seq < best {
			best = r.seq
			found = true
		}
	}
	return best, found
}

func (g *guard) clearPendingTouchForTargetLocked(id string) {
	for k, r := range g.pendingTouch {
		if r.target == id {
			delete(g.pendingTouch, k)
		}
	}
}

func (g *guard) preserveOpenedSeenLocked(id string) bool {
	seenAt, ok := g.openedSeenAt[id]
	if !ok {
		return false
	}
	parent, waiting := g.openedWait[id]
	if !waiting || parent == "" {
		return false
	}
	if seq, ok := g.pendingTouchSeqLocked(parent); ok && seq <= seenAt {
		return true
	}
	if touch, ok := g.touchedAt[parent]; ok && touch <= seenAt {
		return true
	}
	return false
}

func (g *guard) markTouchedLocked(id string) {
	if id == "" {
		return
	}
	seq, pending := g.pendingTouchSeqLocked(id)
	g.clearPendingTouchForTargetLocked(id)
	if _, ok := g.touchedAt[id]; ok {
		return
	}
	if !pending {
		g.touchSeq++
		seq = g.touchSeq
	}
	g.trimTouchedLocked()
	g.touchedAt[id] = seq
	g.touchedOrder = append(g.touchedOrder, id)
	g.logf("cdp: stream touch target=%s touchSeq=%d", id, seq)
	g.recheckOpenedWaitLocked(id, seq)
}

func (g *guard) recheckOpenedWaitLocked(opener string, parentTouch int) {
	for id, wait := range g.openedWait {
		if wait != opener || g.opened[id] || g.openedIneligible[id] {
			continue
		}
		seenAt := g.openedSeenAt[id]
		if parentTouch > seenAt {
			g.openedIneligible[id] = true
			delete(g.openedWait, id)
			g.logf("cdp: stream-opened ineligible on touch target=%s opener=%s seenAt=%d parentTouch=%d", id, opener, seenAt, parentTouch)
			continue
		}
		delete(g.openedWait, id)
		g.markStreamOpenedLocked(id)
		g.logf("cdp: stream-opened marked on touch target=%s opener=%s seenAt=%d parentTouch=%d", id, opener, seenAt, parentTouch)
	}
}

func (g *guard) markStreamOpenedLocked(id string) {
	if id == "" || g.opened[id] {
		return
	}
	g.markTouchedLocked(id)
	g.opened[id] = true
	g.openedOrder = append(g.openedOrder, id)
	g.latchOpenedKeptLocked(id)
	for len(g.openedOrder) > maxTombstones {
		old := g.openedOrder[0]
		g.openedOrder = g.openedOrder[1:]
		delete(g.opened, old)
		delete(g.keptURLLatch, old)
	}
}

func (g *guard) latchOpenedKeptLocked(id string) {
	t := g.targets[id]
	if t == nil {
		return
	}
	if g.o.Kept(t.url) {
		g.keptURLLatch[id] = true
		return
	}
	if !protect.Inheriting(t.url) && t.url != "" && !opaqueOrNonHTTPDocument(t.url) {
		return
	}
	for _, oid := range []string{t.openerFrame, t.opener} {
		if oid == "" {
			continue
		}
		c := g.targets[oid]
		if c == nil || c.gone {
			continue
		}
		origin := c.url
		if ont := g.navTargets[oid]; ont != nil {
			if ont.keptOrigin != "" {
				origin = ont.keptOrigin
			} else if ont.securityOrigin != "" {
				origin = ont.securityOrigin
			} else if ont.documentURL != "" {
				origin = ont.documentURL
			}
		}
		if g.o.Kept(origin) || g.o.Kept(c.url) || g.keptURLLatch[oid] || g.o.KeptInherited(t.url, origin) || g.o.KeptInherited(t.url, c.url) {
			g.keptURLLatch[id] = true
			if nt := g.navTargets[id]; nt != nil {
				nt.keptOrigin = origin
			}
			return
		}
	}
}

func (g *guard) sessionUnconfirmedLocked(id string) bool {
	s := g.sessions[id]
	return s != nil && g.targetUnconfirmedLocked(s.target)
}

func (g *guard) targetUnconfirmedLocked(id string) bool {
	nt := g.navTargets[id]
	return nt != nil && nt.confirm != nil && (!nt.confirm.done || nt.confirm.failed)
}
