package cdp

import (
	"encoding/json"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/protect"
)

const (
	refusedGuard     = "slicc can't keep seven's origin out of this target"
	refusedErrorPage = "the target shows Chrome's error page for a protected URL, which names it; slicc only lets a page navigate, reload or close it"
	refusedOutlived  = "the target committed Chrome's error page for a protected URL while this command ran, so slicc dropped its answer"
)

var slowGuard = 2 * time.Second

var navTypes = map[string]bool{"page": true, "iframe": true, "background_page": true, "webview": true}

var sameDocument = map[string]bool{"sameDocument": true, "historySameDocument": true}

const (
	maxLoading = 64
	maxFailed  = 16
)

var workerTypes = map[string]bool{"worker": true, "shared_worker": true, "service_worker": true}

var unheldStart = map[string]bool{"shared_worker": true, "service_worker": true}

func guarded(typ string) bool {
	return navTypes[typ] || workerTypes[typ]
}

func (g *guard) startsUnheldLocked(c *command) bool {
	s, ok := g.sessions[c.session]
	if !ok || c.method != "Runtime.runIfWaitingForDebugger" {
		return false
	}
	if unheldStart[s.typ] {
		return true
	}
	return g.resumeBeforeDecideLocked(s)
}

func (g *guard) resumeBeforeDecideLocked(s *session) bool {
	if s == nil || !s.waiting {
		return false
	}
	if g.held[s.id] != nil {
		return false
	}
	nt := g.navTargets[s.target]
	if nt == nil {
		return true
	}
	return !nt.done || (nt.confirm != nil && !nt.confirm.done)
}

func (g *guard) startsUnheld(c *command) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.startsUnheldLocked(c)
}

type navTarget struct {
	target             string
	session            string
	start              time.Time
	progress           time.Time
	awayAt             time.Duration
	reason             string
	ready              chan struct{}
	pending            int
	done               bool
	failed             bool
	loading            map[string]int
	blockedLoaders     map[string]bool
	started            int
	unsure             bool
	errorURL           string
	documentURL        string
	loaderID           string
	defaultOrigin      string
	defaultContext     int64
	defaultUnique      string
	defaultLoader      string
	navigationURL      string
	securityOrigin     string
	keptOrigin         string
	failedURLs         []string
	commits            int
	failCommit         int
	navGen             int
	errorNavGen        int
	errorRecorded      bool
	closeProofGen      int
	closeProofRev      int
	closeProofPending  bool
	worker             bool
	iframe             bool
	shared             bool
	historyLocked      bool
	window             historyWindow
	blockedHistoryURL  string
	blockedSealed      bool
	blockConfirmed     bool
	sealSetup          bool
	protectedHistory   map[string]string
	setupProtectedSeen bool
	setupProtectedSeq  int64
	initialUnknowns    int
	confirm            *navTarget
	confirming         bool
	targetHint         bool
	issuedSeq          int64
	failedLoadGen      int
	observeLate        bool
	awaitingFrame      bool
	observationAt      int
	revision           int
	documentsOnly      bool
	documentsAsked     bool
	fetchArmed         bool
	armReplies         []armReply
	framesGate         chan struct{}
	framesReads        int
	wake               *time.Timer
	blankAnnounced     bool
	placementDirty     *placementFlag
}

func (nt *navTarget) settle(failed bool) {
	if failed {
		nt.fetchArmed = false
		if nt.confirm != nil {
			if !nt.confirm.done && nt.confirm.reason == "" {
				nt.confirm.reason = nt.reason
			}
			nt.confirm.settle(true)
		}
	}
	if nt.wake != nil {
		nt.wake.Stop()
	}
	if nt.done {
		return
	}
	nt.done, nt.failed = true, failed
	placementNavMark(nt)
	close(nt.ready)
}

func (g *guard) protectedRequestPatterns() []any {
	var out []any
	for _, pattern := range g.o.DocumentPatterns() {
		out = append(out, map[string]any{"urlPattern": pattern, "requestStage": "Request"})
	}
	return out
}

func (g *guard) callbackLocked(sessionID, method string, params any, fn func(m message) [][]byte) []byte {
	msg, c := g.newCallLocked(sessionID, method, params, false)
	c.fn = fn
	return msg
}

func (g *guard) touchLocked(targetID, typ string) [][]byte {
	if targetID == "" {
		return nil
	}
	g.markTouchedLocked(targetID)
	if !guarded(typ) || g.relaySession == "" {
		return nil
	}
	if _, ok := g.navTargets[targetID]; ok {
		return nil
	}
	nt := &navTarget{target: targetID, ready: make(chan struct{}), start: time.Now(), worker: workerTypes[typ], shared: typ == "shared_worker", iframe: typ == "iframe"}
	g.ownNav(nt)
	if t := g.targets[targetID]; typ == "page" && (t == nil || docConfirmAnnounceBlank(docConfirmURLClass(t.url))) {
		nt.blankAnnounced = true
	}
	if t := g.targets[targetID]; t != nil && navTypes[typ] && strings.HasPrefix(t.url, "chrome-error:") {
		g.beginConfirmLocked(nt)
	}
	nt.awayAt = g.reads.away(nt.start)
	g.navTargets[targetID] = nt
	g.invalidatePlacement()
	sent := time.Now()
	msg := g.callbackLocked(g.relaySession, "Target.attachToTarget", map[string]any{"targetId": targetID, "flatten": true}, func(m message) [][]byte {
		if took := time.Since(sent); took > slowGuard {
			g.logf("cdp: attaching a target's navigation guard took %s", took.Round(time.Millisecond))
		}
		return g.navAttachedLocked(nt, m)
	})
	return [][]byte{msg}
}

func (g *guard) navAttachedLocked(nt *navTarget, m message) [][]byte {
	var res struct {
		SessionID string `json:"sessionId"`
	}
	if m.Error != nil || json.Unmarshal(m.Result, &res) != nil || res.SessionID == "" {
		g.logf("cdp: couldn't guard a target's navigations: %s", m.Error)
		nt.settle(true)
		g.releaseArmRepliesLocked(nt)
		return nil
	}
	g.contextSettleSend = append(g.contextSettleSend, g.retireWorkerWitnessLocked(g.targets[nt.target])...)
	nt.session = res.SessionID
	g.invalidatePlacement()
	g.movedLocked(nt, time.Now())
	g.navSessions[res.SessionID] = nt
	g.invalidatePlacement()
	if t := g.targets[nt.target]; t != nil {
		g.openedReports[res.SessionID] = t.replaced
	}
	sent := time.Now()
	step := func(method string) func(m message) [][]byte {
		return func(m message) [][]byte {
			if took := time.Since(sent); took > slowGuard {
				g.logf("cdp: %s for a target's navigation guard took %s", method, took.Round(time.Millisecond))
			}
			return nt.stepLocked(g, m)
		}
	}
	type call struct {
		method string
		params any
	}
	network := call{"Network.enable", map[string]any{"maxTotalBufferSize": 0, "maxResourceBufferSize": 0, "maxPostDataSize": 0}}
	calls := []call{
		{"Fetch.enable", map[string]any{"patterns": g.patterns}},
		network,
		{"Network.setBypassServiceWorker", map[string]any{"bypass": true}},
		{"Runtime.enable", nil},
		{"Page.enable", nil},
	}
	if nt.worker {
		calls = []call{network, {"Runtime.enable", nil}}
	}
	nt.pending = len(calls)
	out := make([][]byte, 0, len(calls))
	for _, c := range calls {
		answer := step(c.method)
		if c.method == "Fetch.enable" {
			answer = g.fetchStepLocked(nt, res.SessionID, answer)
		}
		out = append(out, g.callbackLocked(res.SessionID, c.method, c.params, answer))
	}
	if nt.confirm != nil {
		out = append(out, g.confirmTargetLocked(nt)...)
	}
	return out
}

func (nt *navTarget) stepLocked(g *guard, m message) [][]byte {
	if m.Error != nil {
		g.logf("cdp: couldn't guard a target's navigations: %s", m.Error)
		nt.settle(true)
		return nil
	}
	if nt.pending--; nt.pending == 0 {
		if nt.worker || (g.targets[nt.target] != nil && g.targets[nt.target].typ == "iframe") {
			nt.settle(false)
			if nt.iframe && g.targets[nt.target].originWitness == nil && !protect.Inheriting(g.targets[nt.target].url) {
				return g.sampleConsoleTreeLocked(nt)
			}
			return nil
		}
		return g.readFramesLocked(nt, func() [][]byte {
			return [][]byte{g.callbackLocked(nt.session, "Page.getNavigationHistory", nil, func(res message) [][]byte {
				return g.initialHistoryLocked(nt, res)
			})}
		})
	}
	return nil
}

func (g *guard) noteDocIdentityNavEventLocked(nt *navTarget, m *message) {
	if nt == nil || m == nil {
		return
	}
	switch m.Method {
	case "Page.frameNavigated":
		g.noteKeptLatchLocked(nt)
		g.noteOrdinaryDocIdentityFromNavLocked(nt)
	case "Page.frameStartedNavigating":
		var started struct {
			FrameID        string `json:"frameId"`
			URL            string `json:"url"`
			NavigationType string `json:"navigationType"`
		}
		if json.Unmarshal(m.Params, &started) == nil && started.FrameID == nt.target && !sameDocument[started.NavigationType] {
			g.noteDocIdentityStartedNavigatingLocked(nt.target, started.URL)
		}
	}
}

func (g *guard) navEventLocked(nt *navTarget, m *message) [][]byte {
	if nt.shared && m.Method == "Inspector.targetCrashed" {
		return g.navReleaseLocked(nt)
	}
	send := g.navWorldLocked(nt, m)
	send = append(send, g.startupNavEventLocked(nt, m)...)
	g.noteFulfilledCommitLocked(nt.target, m)
	before := nt.commits
	nt.commitLocked(m)
	if nt.commits != before {
		g.recordCommittedOriginLocked(nt, m)
	}
	send = append(send, g.contextMarkNavLocked(nt, m)...)
	g.noteDocIdentityNavEventLocked(nt, m)
	g.resetFailedLoadProofOnNavLocked(nt, m.Method)
	if m.Method == "Page.frameStartedNavigating" || m.Method == "Page.frameNavigated" || m.Method == "Page.frameStoppedLoading" {
		nt.revision++
		g.invalidatePlacement()
	}
	g.confirmSetupCommitLocked(nt, m, before)
	if nt.confirm != nil && !nt.confirm.done {
		send = append(send, g.confirmTargetLocked(nt)...)
	}
	send = append(send, g.noteHistoryLockedCommitLocked(nt, before)...)
	if nt.commits != before && g.o.Loaded(nt.errorURL) {
		nt.failCommit = nt.commits
	}
	send = append(send, g.docConfirmObserveAfterCommitLocked(nt, before)...)
	send = append(send, g.commitFramesLocked(nt, m)...)
	if g.o.Loaded(nt.errorURL) && !slices.Contains(nt.failedURLs, nt.errorURL) {
		nt.failedURLs = append(nt.failedURLs, nt.errorURL)
		if len(nt.failedURLs) > maxFailed {
			nt.failedURLs = nt.failedURLs[1:]
		}
	}
	if m.Method != "Fetch.requestPaused" {
		g.noteSetupProtectedNavLocked(nt, m)
		return send
	}
	var p struct {
		NetworkID    string `json:"networkId"`
		RequestID    string `json:"requestId"`
		FrameID      string `json:"frameId"`
		ResourceType string `json:"resourceType"`
		Request      struct {
			URL string `json:"url"`
		} `json:"request"`
	}
	if json.Unmarshal(m.Params, &p) != nil || p.RequestID == "" {
		g.noteSetupProtectedNavLocked(nt, m)
		return send
	}
	if g.o.Loaded(p.Request.URL) && (p.ResourceType == "Document" || g.clientOwnedLocked(nt.target, p.NetworkID) || g.fulfilledDocumentLocked(nt.target, p.FrameID, p.ResourceType)) {
		if p.ResourceType == "Document" {
			if nt.documentLocks(p.FrameID) {
				nt.blockHistory(p.Request.URL)
			}
			send = append(send, g.blockChildLocked(nt.target, p.FrameID)...)
			nt.noteBlockedLoader(p.FrameID, p.NetworkID)
		}
		g.logf("cdp: failed a protected document or client-issued request in a target this stream touched target=%s session=%s frame=%s", nt.target, nt.session, p.FrameID)
		msg := g.failGuardedRequestLocked(nt, p.RequestID, p.Request.URL, p.NetworkID)
		g.noteSetupProtectedNavLocked(nt, m)
		return append(send, msg)
	}
	msg, _ := g.newCallLocked(nt.session, "Fetch.continueRequest", map[string]any{"requestId": p.RequestID}, false)
	g.noteSetupProtectedNavLocked(nt, m)
	return append(send, msg)
}

func (nt *navTarget) keepBlockedURL(url string) {
	if nt.blockedHistoryURL != url {
		nt.blockedHistoryURL = ""
		nt.blockedSealed = false
	}
}
func (nt *navTarget) blockHistory(url string) {
	nt.window.close()
	nt.keepBlockedURL(url)
	if !nt.historyLocked {
		nt.blockedHistoryURL = url
		nt.blockedSealed = false
		nt.blockConfirmed = false
	}
	nt.historyLocked = true
}
func (g *guard) failGuardedRequestLocked(nt *navTarget, id, url, loader string) []byte {
	return g.callbackLocked(nt.session, "Fetch.failRequest", map[string]any{"requestId": id, "errorReason": "BlockedByClient"}, func(reply message) [][]byte {
		if reply.Error != nil {
			delete(nt.blockedLoaders, loader)
		}
		if nt.blockedHistoryURL == url {
			nt.blockConfirmed = reply.Error == nil
			if !nt.blockConfirmed {
				nt.keepBlockedURL("")
			}
		}
		return nil
	})
}

func (g *guard) navDetachedLocked(sessionID string) {
	nt, ok := g.navSessions[sessionID]
	if !ok {
		return
	}
	g.contextSettleSend = append(g.contextSettleSend, g.retireWorkerWitnessLocked(g.targets[nt.target])...)
	delete(g.navSessions, sessionID)
	g.invalidatePlacement()
	delete(g.openedReports, sessionID)
	if !nt.done {
		g.logf("cdp: lost the session guarding a target's navigations before it was ready")
	}
	nt.session = ""
	g.invalidatePlacement()
	nt.fetchArmed = false
	nt.blockedLoaders = nil
	nt.settle(true)
	nt.failed = true
	g.invalidatePlacement()
	nt.openFramesGate()
	if nt.confirm != nil {
		nt.confirm.settle(true)
	}
	g.releaseArmRepliesLocked(nt)
}

type armReply struct {
	session  string
	id       int64
	replySid string
	reply    []byte
}

func (g *guard) parkUntilArmedLocked(target, session string, h *docHold) bool {
	nt := g.navTargets[target]
	if !attachReplyAfterNavFetch() || nt == nil || nt.worker || nt.done || nt.fetchArmed {
		return false
	}
	nt.armReplies = append(nt.armReplies, armReply{session: session, id: h.replyID, replySid: h.replySid, reply: h.reply})
	return true
}

func (g *guard) releaseArmRepliesLocked(nt *navTarget) {
	for _, r := range nt.armReplies {
		if s := g.sessions[r.session]; g.refused[r.session] || s != nil && s.refused {
			g.answerHeldLocked(refusal(r.id, r.replySid, refusedTarget))
			continue
		}
		g.answerHeldLocked(r.reply)
	}
	nt.armReplies = nil
}

func (g *guard) navReleaseLocked(nt *navTarget) [][]byte {
	sid := nt.session
	g.logf("cdp: let go of the session guarding a shared worker that ended")
	g.navForgetLocked(nt.target)
	msg, _ := g.newCallLocked(g.relaySession, "Target.detachFromTarget", map[string]any{"sessionId": sid}, false)
	return [][]byte{msg}
}

func (g *guard) navForgetLocked(targetID string) {
	nt, ok := g.navTargets[targetID]
	if !ok {
		return
	}
	g.contextSettleSend = append(g.contextSettleSend, g.retireWorkerWitnessLocked(g.targets[targetID])...)
	g.forgetClientTargetLocked(targetID)
	delete(g.navTargets, targetID)
	g.invalidatePlacement()
	g.forgetFulfilledTargetLocked(targetID)
	delete(g.keptURLLatch, targetID)
	delete(g.tainted, targetID)
	delete(g.sheetTainted, targetID)
	delete(g.clean, targetID)
	if nt.session != "" {
		delete(g.navSessions, nt.session)
		g.invalidatePlacement()
		delete(g.openedReports, nt.session)
	}
	nt.window.endSettling()
	nt.settle(true)
	if nt.confirm != nil {
		nt.confirm.settle(true)
	}
	g.releaseArmRepliesLocked(nt)
}

func (g *guard) frameProtected(url, origin, unreachable string) bool {
	return g.o.Loaded(url) || g.o.Loaded(origin) || g.o.Loaded(unreachable)
}

func (g *guard) navWaitLocked(sessionID string) <-chan struct{} {
	s, ok := g.sessions[sessionID]
	if !ok || !guarded(s.typ) {
		return nil
	}
	nt, ok := g.navTargets[s.target]
	if !ok {
		return nil
	}
	if g.sealedLocked(s.target) && nt.done {
		return nil
	}
	if !nt.done {
		return nt.ready
	}
	if nt.confirm != nil && !nt.confirm.done {
		return nt.confirm.ready
	}
	if nt.framesGate != nil {
		return nt.framesGate
	}
	return nil
}

func (g *guard) navCheckLocked(sessionID string) string {
	s, ok := g.sessions[sessionID]
	if !ok || !guarded(s.typ) {
		return ""
	}
	nt, ok := g.navTargets[s.target]
	if ok && nt.done && g.sealedLocked(s.target) {
		return ""
	}
	if ok && nt.confirm != nil && (!nt.confirm.done || nt.confirm.failed) {
		return g.confirmReasonLocked(nt)
	}
	switch {
	case ok && nt.done && !nt.failed:
		if g.blankProtectedRecoveryLocked(nt) && !g.sealedLocked(nt.target) {
			return refusedGuard + ": its origin isn't confirmed yet"
		}
		return ""
	case !ok:
		g.logf("cdp: refused a command on a target whose navigations aren't guarded")
	case !nt.done:
		g.logf("cdp: refused a command on a target whose navigation guard isn't ready")
	case nt.reason != "":
		return refusedGuard + ": " + nt.reason
	}
	return refusedGuard
}

type navCommitParams struct {
	FrameID        string       `json:"frameId"`
	LoaderID       string       `json:"loaderId"`
	RequestID      string       `json:"requestId"`
	NavigationType string       `json:"navigationType"`
	Type           string       `json:"type"`
	URL            string       `json:"url"`
	Frame          confirmFrame `json:"frame"`
}

func (nt *navTarget) commitLocked(m *message) {
	switch m.Method {
	case "Page.frameStartedNavigating", "Page.frameNavigated", "Page.frameStoppedLoading", "Network.loadingFailed":
	default:
		return
	}
	var p navCommitParams
	if json.Unmarshal(m.Params, &p) != nil {
		nt.unsure = true
		return
	}
	switch m.Method {
	case "Page.frameStartedNavigating":
		nt.commitStartedNavigatingLocked(p)
	case "Network.loadingFailed":
		delete(nt.loading, p.RequestID)
	case "Page.frameStoppedLoading":
		if p.FrameID == nt.target {
			clear(nt.loading)
			nt.unsure = false
			nt.navigationURL = ""
		}
	case "Page.frameNavigated":
		nt.commitFrameNavigatedLocked(p)
	}
}

func (nt *navTarget) commitStartedNavigatingLocked(p navCommitParams) {
	if p.FrameID != nt.target || sameDocument[p.NavigationType] {
		return
	}
	nt.navGen++
	placementNavMark(nt)
	nt.navigationURL = p.URL
	if nt.loading == nil {
		nt.loading = map[string]int{}
	}
	if p.LoaderID == "" || len(nt.loading) >= maxLoading {
		nt.unsure = true
		return
	}
	nt.started++
	nt.loading[p.LoaderID] = nt.started
}

func (nt *navTarget) commitFrameNavigatedLocked(p navCommitParams) {
	if p.Frame.ID != nt.target || (p.Frame.ParentID != "" && !nt.iframe) {
		return
	}
	if p.Type == "BackForwardCacheRestore" {
		clear(nt.loading)
		nt.unsure = false
	}
	if n, ok := nt.loading[p.Frame.LoaderID]; ok {
		for l, m := range nt.loading {
			if m <= n {
				delete(nt.loading, l)
			}
		}
	}
	sameError := chromeErrorDocument(nt.documentURL) && chromeErrorDocument(p.Frame.URL) && nt.navigationURL == "" && (nt.loaderID == "" || nt.loaderID == p.Frame.LoaderID)
	if p.Frame.UnreachableURL != "" || !sameError {
		nt.errorURL = p.Frame.UnreachableURL
		placementNavMark(nt)
	}
	nt.documentURL = p.Frame.URL
	nt.loaderID = p.Frame.LoaderID
	placementNavMark(nt)
	if p.Frame.SecurityOrigin != "" {
		nt.securityOrigin = p.Frame.SecurityOrigin
	}
	nt.navigationURL = ""
	nt.commits++
	if chromeErrorDocument(p.Frame.URL) || p.Frame.UnreachableURL != "" {
		nt.errorRecorded = true
		nt.errorNavGen = nt.navGen
	}
}

func (g *guard) evidenceLocked(t *target) protect.Evidence {
	nt, ok := g.navTargets[t.id]
	if !ok {
		return protect.Evidence{}
	}
	if !nt.done || nt.failed || nt.errorURL == "" {
		return protect.Evidence{ContextOrigin: nt.defaultOrigin}
	}
	return protect.Evidence{DocumentURL: nt.documentURL, UnreachableURL: nt.errorURL, Navigating: nt.unsure || len(nt.loading) > 0, ContextOrigin: nt.defaultOrigin}
}

var errorPageMethods = map[string]bool{
	"Page.navigate": true, "Page.reload": true, "Page.stopLoading": true, "Page.close": true, "Page.bringToFront": true,
	"Page.navigateToHistoryEntry": true, "Page.getNavigationHistory": true, "Page.resetNavigationHistory": true,
	"Page.getFrameTree": true, "Page.setLifecycleEventsEnabled": true, "Page.removeScriptToEvaluateOnNewDocument": true,
	"Runtime.runIfWaitingForDebugger": true,
	"Target.setAutoAttach":            true, "Target.detachFromTarget": true, "Target.closeTarget": true,
	"Target.getTargetInfo": true, "Target.activateTarget": true,
}

var errorPageDomains = map[string]bool{"Page": true, "Runtime": true, "Target": true, "Inspector": true, "Network": true, "Log": true, "Fetch": true}

var errorPageEvents = map[string]bool{
	"Runtime.executionContextCreated": true, "Runtime.executionContextDestroyed": true, "Runtime.executionContextsCleared": true,
	"Page.frameNavigated": true, "Page.frameStartedNavigating": true, "Page.frameRequestedNavigation": true,
	"Page.frameScheduledNavigation": true, "Page.frameClearedScheduledNavigation": true, "Page.navigatedWithinDocument": true,
	"Page.frameStartedLoading": true, "Page.frameStoppedLoading": true, "Page.frameAttached": true, "Page.frameDetached": true,
	"Page.frameSubtreeWillBeDetached": true, "Page.frameResized": true, "Page.lifecycleEvent": true, "Page.loadEventFired": true,
	"Page.domContentEventFired": true, "Page.documentOpened": true, "Page.backForwardCacheNotUsed": true, "Page.windowOpen": true,
	"Page.downloadWillBegin": true, "Page.downloadProgress": true, "Page.interstitialShown": true, "Page.interstitialHidden": true,
	"Page.screencastVisibilityChanged": true,
}

func (g *guard) blankProtectedRecoveryLocked(nt *navTarget) bool {
	return nt.blankAnnounced && (g.o.Loaded(nt.errorURL) || chromeErrorDocument(nt.documentURL) && (g.o.Loaded(nt.securityOrigin) || len(nt.protectedHistory) != 0))
}

func (g *guard) errorPageNavLocked(sessionID string) *navTarget {
	s, ok := g.sessions[sessionID]
	if !ok {
		return nil
	}
	nt, ok := g.navTargets[s.target]
	if !ok || (!g.o.Loaded(nt.errorURL) && !g.blankProtectedRecoveryLocked(nt)) {
		return nil
	}
	return nt
}

func (g *guard) errorPageSessionLocked(sessionID string) bool {
	t := g.sessionTargetLocked(sessionID)
	return g.errorPageNavLocked(sessionID) != nil || popupSealed(t)
}

var errorPageRecovery = map[string]bool{"Page.navigate": true, "Page.reload": true, "Page.navigateToHistoryEntry": true, "Page.close": true}

func (g *guard) errorPageRecoveryLocked(c *command) bool {
	if !errorPageRecovery[c.method] {
		return false
	}
	nt := g.errorPageNavLocked(c.session)
	return nt != nil && nt.done && !nt.failed
}

func (g *guard) errorPageCheckLocked(c *command) string {
	if !g.errorPageSessionLocked(c.session) {
		return ""
	}
	if reason, handled := g.recoveryCommandRuleLocked(c); handled {
		return reason
	}
	if protect.SealedTreeRead(c.method) && g.sealedSessionLocked(c.session) != nil {
		return ""
	}
	if g.sealedSessionLocked(c.session) != nil && c.method != "Page.getFrameTree" {
		if !protect.SealedCommandAllowed(c.method) && !protect.SealedPreload(c.method, c.params) || c.method == "Page.reload" && c.params["scriptToEvaluateOnLoad"] != nil {
			return refusedErrorPage
		}
		return ""
	}
	if c.method == "Page.reload" && c.params["scriptToEvaluateOnLoad"] != nil {
		return refusedErrorPage
	}
	if errorPageMethods[c.method] || continueOK[c.method] {
		return ""
	}
	domain, verb, _ := strings.Cut(c.method, ".")
	if errorPageDomains[domain] && (verb == "enable" || verb == "disable") {
		return ""
	}
	return refusedErrorPage
}

func errorPageEvent(method string) bool {
	domain, _, _ := strings.Cut(method, ".")
	switch domain {
	case "Target", "Inspector", "Network", "Fetch":
		return true
	}
	return errorPageEvents[method]
}

type commitMark struct {
	historyEpoch    uint64
	preload         *sealedPreloadDocument
	sealedSensitive bool
	nt              *navTarget
	commits         int
	historyLocked   bool
}

type failedForm struct {
	form     string
	redacted string
}

func (g *guard) failedFormsLocked(sessionID string) []failedForm {
	s, ok := g.sessions[sessionID]
	if !ok {
		return nil
	}
	nt, ok := g.navTargets[s.target]
	if !ok {
		return nil
	}
	var forms []failedForm
	for _, u := range nt.failedURLs {
		r := redactURL(u)
		for _, f := range []string{u, url.QueryEscape(u), url.PathEscape(u)} {
			forms = append(forms, failedForm{f, r})
		}
		if d, err := url.QueryUnescape(u); err == nil {
			forms = append(forms, failedForm{d, r})
		}
		if d, err := url.PathUnescape(u); err == nil {
			forms = append(forms, failedForm{d, r})
		}
	}
	slices.SortStableFunc(forms, func(a, b failedForm) int { return len(b.form) - len(a.form) })
	return forms
}

func (g *guard) noteCommitLocked(k callKey, c *command) {
	if (errorPageMethods[c.method] || continueOK[c.method]) && (protect.SealedCommandAllowed(c.method) || c.method == "Page.getFrameTree") || recoveryReplyMethod(c.method) {
		return
	}
	s, ok := g.sessions[c.session]
	if !ok {
		return
	}
	if nt, ok := g.navTargets[s.target]; ok {
		mark := commitMark{nt: nt, commits: nt.commits, historyLocked: g.historyLockActive(nt), historyEpoch: nt.window.epoch, sealedSensitive: !protect.SealedCommandAllowed(c.method)}
		if g.sealedAcks[k] && protect.SealedPreload(c.method, c.params) && g.sealedSessionLocked(c.session) != nil {
			doc := g.sealedPreloadDocumentLocked(c.session)
			mark.preload = &doc
		}
		g.commitMarks[k] = mark
	}
}

func (g *guard) outlivedLocked(k callKey) bool {
	mk, ok := g.commitMarks[k]
	delete(g.commitMarks, k)
	return ok && (g.sealChangedLocked(k.session, mk) || mk.nt.failCommit > mk.commits || mk.historyEpoch != mk.nt.window.epoch || (!mk.historyLocked && g.historyLockActive(mk.nt)) || (mk.nt.confirm != nil && (!mk.nt.confirm.done || mk.nt.confirm.failed)))
}
