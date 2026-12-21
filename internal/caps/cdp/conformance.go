package cdp

import (
	"encoding/json"
	"reflect"
	"strings"

	"github.com/ai-ecoverse/slicc-cli/internal/protect"
)

const refusedHistory = "the target's history may restore a protected document"

var navigationControls = map[string]bool{
	"Page.navigate": true, "Page.reload": true, "Page.stopLoading": true,
	"Page.close": true, "Page.bringToFront": true, "Page.navigateToHistoryEntry": true,
	"Page.getNavigationHistory": true, "Page.resetNavigationHistory": true,
	"Page.getFrameTree": true, "Page.getResourceTree": true,
	"Target.detachFromTarget": true, "Target.closeTarget": true,
	"Target.getTargetInfo": true, "Target.activateTarget": true,
}

func (g *guard) conformanceLocked(c *command) string {
	s := g.sessions[c.session]
	if s == nil || !navTypes[s.typ] {
		return ""
	}
	nt := g.navTargets[s.target]
	if !g.historyLockActive(nt) {
		return ""
	}
	if stockHistorySubscription(c) || g.sealedSessionLocked(c.session) != nil && (sealedSetup(c) || c.method == "Page.handleJavaScriptDialog") {
		return ""
	}
	if networkSettingMethods[c.method] && (g.errorPageNavLocked(c.session) != nil || networkSettingClears(c)) {
		return ""
	}
	if navigationControls[c.method] && (c.method != "Page.reload" || c.params["scriptToEvaluateOnLoad"] == nil) {
		return ""
	}
	domain, verb, _ := strings.Cut(c.method, ".")
	if continueOK[c.method] || (errorPageDomains[domain] && (verb == "enable" || verb == "disable")) {
		return ""
	}
	if g.historySetupLocked(c, s, nt) && (!nt.window.waiting || c.method != "DOM.getDocument") || !nt.window.waiting && g.currentOrdinaryContextLocked(c, nt) {
		return ""
	}
	return refusedHistory
}

func (g *guard) currentOrdinaryContextLocked(c *command, nt *navTarget) bool {
	if c.method != "Runtime.evaluate" || nt.documentsOnly || nt.defaultUnique == "" || nt.defaultLoader == "" || nt.defaultLoader != nt.loaderID {
		return false
	}
	if _, competing := c.params["contextId"]; competing {
		return false
	}
	return c.str("uniqueContextId") == nt.defaultUnique && g.shownUniques[nt.defaultUnique] == nt.target && g.ordinaryOwnOrigin(nt.defaultOrigin) && g.verifiedOwnOrdinaryLocked(g.targets[nt.target])
}

var historySetupKeys = map[string]map[string]bool{
	"Network.setBypassServiceWorker": {"bypass": true},
	"Target.setAutoAttach":           {"autoAttach": true, "flatten": true, "waitForDebuggerOnStart": true, "filter": true},
	"DOM.getDocument":                {"depth": true, "pierce": true},
	"DOM.disable":                    {},
}

var historySetupFilter = []any{map[string]any{"type": "iframe", "exclude": false}, map[string]any{"exclude": true}}

func (g *guard) noteSetupProtectedLocked(nt *navTarget) {
	if nt == nil || !historySetupLatchEnabled() {
		return
	}
	nt.setupProtectedSeen = true
	nt.setupProtectedSeq = g.confirmSeq
}

func (g *guard) noteSetupProtectedFromTargetLocked(nt *navTarget, t *target, v urlVerdict) {
	if nt == nil || t == nil || !navTypes[t.typ] || nt.failed {
		return
	}
	if v.unparseable || g.o.Loaded(t.url) {
		g.noteSetupProtectedLocked(nt)
	}
}

func (g *guard) confirmSetupCommitLocked(nt *navTarget, m *message, before int) {
	if nt.commits == before || m.SessionID != nt.session || !nt.historyLocked || !nt.setupProtectedSeen || nt.errorURL != "" {
		return
	}
	if g.ordinaryHistoryDocumentLocked(nt) {
		return
	}
	if t := g.targets[nt.target]; t != nil && !t.protected && t.ordinaryDocument.target == nt && t.ordinaryDocument.commits == nt.commits {
		fresh := nt.confirm == nil || nt.confirm.done
		g.beginConfirmLocked(nt)
		if fresh && nt.blockedSealed && nt.blockConfirmed && nt.blockedHistoryURL != "" && nt.loaderID != "" {
			t.eventConfirm = nt.confirm
			t.eventStamp = t.ordinaryDocument
		}
	}
}

func (g *guard) clearSetupProtectedLocked(nt *navTarget, issuedSeq int64) {
	if nt == nil || !nt.setupProtectedSeen {
		return
	}
	if issuedSeq <= nt.setupProtectedSeq {
		return
	}
	if g.o.Loaded(nt.navigationURL) || g.o.Loaded(nt.documentURL) || g.o.Loaded(nt.securityOrigin) || (nt.errorURL != "" && g.o.Loaded(nt.errorURL)) {
		return
	}
	if len(nt.loading) != 0 || nt.unsure {
		return
	}
	nt.setupProtectedSeen = false
	nt.setupProtectedSeq = 0
}

func (g *guard) noteSetupProtectedNavLocked(nt *navTarget, m *message) {
	if nt == nil {
		return
	}
	if g.o.Loaded(nt.documentURL) || g.o.Loaded(nt.securityOrigin) || g.o.Loaded(nt.navigationURL) || (nt.errorURL != "" && g.o.Loaded(nt.errorURL)) {
		g.noteSetupProtectedLocked(nt)
		return
	}
	if m != nil && (m.Method == "Page.frameStartedNavigating" || m.Method == "Page.frameNavigated") {
		var p navCommitParams
		if json.Unmarshal(m.Params, &p) != nil {
			g.noteSetupProtectedLocked(nt)
			return
		}
		if m.Method == "Page.frameNavigated" && p.Frame.ID == nt.target && (p.Frame.ParentID == "" || nt.iframe) && (p.Frame.URL == "" || p.Frame.SecurityOrigin == "") {
			g.noteSetupProtectedLocked(nt)
			return
		}
	}
	if m == nil || m.Method != "Fetch.requestPaused" {
		return
	}
	var p struct {
		FrameID      string `json:"frameId"`
		ResourceType string `json:"resourceType"`
		Request      struct {
			URL string `json:"url"`
		} `json:"request"`
	}
	if json.Unmarshal(m.Params, &p) != nil {
		g.noteSetupProtectedLocked(nt)
		return
	}
	if p.ResourceType == "Document" && nt.documentLocks(p.FrameID) && g.o.Loaded(p.Request.URL) {
		g.noteSetupProtectedLocked(nt)
	}
}

func (g *guard) noteSetupProtectedConfirmLocked(nt *navTarget, t *target, frame confirmFrame) {
	if nt == nil {
		return
	}
	if g.o.Loaded(frame.URL) || g.o.Loaded(frame.SecurityOrigin) || g.o.Loaded(frame.UnreachableURL) {
		g.noteSetupProtectedLocked(nt)
		return
	}
	if t != nil && g.o.Loaded(t.url) {
		g.noteSetupProtectedLocked(nt)
		return
	}
	if frame.URL == "" || protect.Unparseable(frame.URL) || frame.SecurityOrigin == "" {
		g.noteSetupProtectedLocked(nt)
	}
}

func historySetupDepthMinusOne(params map[string]any) bool {
	switch v := params["depth"].(type) {
	case float64:
		return v == -1
	case int64:
		return v == -1
	case int:
		return v == -1
	case json.Number:
		n, err := v.Int64()
		return err == nil && n == -1
	default:
		return false
	}
}

func historySetupProbeParams(params map[string]any) bool {
	if !historySetupDepthMinusOne(params) || params["pierce"] != true {
		return false
	}
	for key := range params {
		if !historySetupKeys["DOM.getDocument"][key] {
			return false
		}
	}
	return true
}

func (g *guard) historySetupReadyLocked(c *command, s *session, nt *navTarget) bool {
	if !historySetupAdmitEnabled() {
		return false
	}
	if s.typ != "page" || g.browserSessions[c.session] || !nt.done || nt.failed {
		return false
	}
	if nt.confirm != nil && (!nt.confirm.done || nt.confirm.failed) {
		return false
	}
	if nt.errorURL != "" || g.errorPageSessionLocked(c.session) {
		return false
	}
	return !nt.setupProtectedSeen
}

func (g *guard) historySetupParamsLocked(c *command) bool {
	keys, ok := historySetupKeys[c.method]
	if !ok {
		return false
	}
	if (c.method == "DOM.getDocument" || c.method == "DOM.disable") && !historySetupProbeAdmitEnabled() {
		return false
	}
	for key := range c.params {
		if !keys[key] {
			return false
		}
	}
	switch c.method {
	case "Network.setBypassServiceWorker":
		return c.params["bypass"] == true
	case "DOM.getDocument":
		return historySetupProbeParams(c.params)
	case "DOM.disable":
		return g.historySetupProbe[c.session]
	}
	wait, waitNamed := c.params["waitForDebuggerOnStart"]
	filter, filterNamed := c.params["filter"]
	return c.params["autoAttach"] == true && c.params["flatten"] == true && (!waitNamed || wait == false) && filterNamed && reflect.DeepEqual(filter, historySetupFilter)
}

func (g *guard) historySetupDisableLocked(c *command, s *session) bool {
	if !historySetupProbeAdmitEnabled() || c.method != "DOM.disable" {
		return false
	}
	if s == nil || s.typ != "page" || g.browserSessions[c.session] {
		return false
	}
	for key := range c.params {
		if !historySetupKeys["DOM.disable"][key] {
			return false
		}
	}
	return g.historySetupProbe[c.session]
}

func (g *guard) historySetupLocked(c *command, s *session, nt *navTarget) bool {
	if g.historySetupDisableLocked(c, s) {
		return true
	}
	return g.historySetupReadyLocked(c, s, nt) && g.historySetupParamsLocked(c)
}

func (g *guard) noteHistorySetupProbeLocked(c *command) {
	if c == nil || c.session == "" {
		return
	}
	switch c.method {
	case "DOM.getDocument":
		s := g.sessions[c.session]
		if s == nil {
			return
		}
		nt := g.navTargets[s.target]
		if !g.historyLockActive(nt) || !historySetupProbeAdmitEnabled() || !historySetupProbeParams(c.params) {
			return
		}
		if g.historySetupProbe == nil {
			g.historySetupProbe = map[string]bool{}
		}
		g.historySetupProbe[c.session] = true
		g.domEnabled[c.session] = true
	case "DOM.disable":
		delete(g.historySetupProbe, c.session)
	}
}

type historyState int

const (
	historyUnknown historyState = iota
	historyClean
	historyProtected
)

func (g *guard) historyStatus(m message) historyState {
	var h struct {
		CurrentIndex *int `json:"currentIndex"`
		Entries      []struct {
			URL          *string `json:"url"`
			UserTypedURL string  `json:"userTypedURL"`
		} `json:"entries"`
	}
	if m.Error != nil || json.Unmarshal(m.Result, &h) != nil {
		return historyUnknown
	}
	state := historyClean
	if h.CurrentIndex == nil || h.Entries == nil || (*h.CurrentIndex < 0 && (*h.CurrentIndex != -1 || len(h.Entries) != 0)) || *h.CurrentIndex >= len(h.Entries) {
		state = historyUnknown
	}
	for _, e := range h.Entries {
		if (e.URL != nil && g.o.Loaded(*e.URL)) || g.o.Loaded(e.UserTypedURL) {
			return historyProtected
		}
		if e.URL == nil || *e.URL == "" {
			state = historyUnknown
		}
	}
	return state
}

func (g *guard) rememberHistoryRefusals(nt *navTarget, m message) {
	if nt == nil || m.Error != nil {
		return
	}
	var h struct {
		Entries []struct {
			ID           json.Number `json:"id"`
			URL          string      `json:"url"`
			UserTypedURL string      `json:"userTypedURL"`
		} `json:"entries"`
	}
	if json.Unmarshal(m.Result, &h) != nil {
		return
	}
	for _, entry := range h.Entries {
		id, err := entry.ID.Int64()
		if err != nil || id < 0 || (!g.o.Loaded(entry.URL) && !g.o.Loaded(entry.UserTypedURL)) {
			continue
		}
		if nt.protectedHistory == nil {
			nt.protectedHistory = map[string]string{}
		}
		if entry.URL != nt.blockedHistoryURL || entry.UserTypedURL != "" && entry.UserTypedURL != nt.blockedHistoryURL {
			nt.blockedHistoryURL = ""
			nt.blockedSealed = false
		}
		nt.protectedHistory[entry.ID.String()] = g.destinationReason(entry.URL, entry.UserTypedURL)
		nt.historyLocked = true
	}
}

func (g *guard) historyRefusalLocked(c *command) string {
	s := g.sessions[c.session]
	if s == nil {
		return ""
	}
	nt := g.navTargets[s.target]
	entry, ok := c.params["entryId"].(json.Number)
	if nt != nil && nt.historyLocked && ok {
		return nt.protectedHistory[entry.String()]
	}
	return ""
}

func (g *guard) historyCurrentProtected(m message) bool {
	var h struct {
		CurrentIndex *int `json:"currentIndex"`
		Entries      []struct {
			URL          *string `json:"url"`
			UserTypedURL string  `json:"userTypedURL"`
		} `json:"entries"`
	}
	if m.Error != nil || json.Unmarshal(m.Result, &h) != nil || h.CurrentIndex == nil || h.Entries == nil {
		return false
	}
	i := *h.CurrentIndex
	if i < 0 || i >= len(h.Entries) {
		return false
	}
	e := h.Entries[i]
	return (e.URL != nil && g.o.Loaded(*e.URL)) || g.o.Loaded(e.UserTypedURL)
}

const maxInitialUnknowns = 3

func (g *guard) settleInitialProtectedLocked(nt *navTarget) {
	nt.historyLocked = true
	g.noteSetupProtectedLocked(nt)
	nt.settle(false)
}

func (g *guard) initialHistoryLocked(nt *navTarget, res message) [][]byte {
	g.rememberHistoryRefusals(nt, res)
	state := g.historyStatus(res)
	currentProtected := g.historyCurrentProtected(res)
	if state == historyProtected {
		nt.historyLocked = true
	}
	asked := nt.commits
	return [][]byte{g.callbackLocked(g.relaySession, "Target.getTargetInfo", map[string]any{"targetId": nt.target}, func(info message) [][]byte {
		return g.initialTargetInfoLocked(nt, info, state, currentProtected, asked)
	})}
}

func (g *guard) initialTargetInfoLocked(nt *navTarget, info message, state historyState, currentProtected bool, asked int) [][]byte {
	var result struct {
		TargetInfo targetInfo `json:"targetInfo"`
	}
	infoBad := info.Error != nil || json.Unmarshal(info.Result, &result) != nil || result.TargetInfo.TargetID != nt.target
	url := ""
	if !infoBad {
		url = result.TargetInfo.URL
	}
	if infoBad && nt.blankAnnounced && !nt.historyLocked {
		state = historyClean
	} else if infoBad {
		g.settleInitialProtectedLocked(nt)
		return nil
	} else if g.o.Loaded(url) {
		if g.sealedLocked(nt.target) && g.targets[nt.target].sealedURL == url {
			nt.settle(false)
			return nil
		}
		g.settleInitialProtectedLocked(nt)
		return g.markBlankProtectedLocked(nt, url, asked)
	}
	if currentProtected {
		nt.historyLocked = true
		g.noteSetupProtectedLocked(nt)
	}
	if nt.blankAnnounced && state == historyUnknown {
		state = historyClean
	}
	if chromeErrorDocument(url) && (nt.historyLocked || state == historyClean) && !nt.blankAnnounced {
		if nt.historyLocked {
			g.noteSetupProtectedLocked(nt)
		}
		nt.settle(false)
		return nil
	}
	if !nt.historyLocked && state == historyClean && url != "" && !nt.blankAnnounced {
		nt.settle(false)
		return append(g.attachedDocumentLocked(nt, url), g.sampleConsoleTreeLocked(nt)...)
	}
	g.logf("cdp: confirming a target's initial frame while its setup evidence is incomplete")
	issued := nt.commits
	if nt.blankAnnounced && !nt.historyLocked {
		nt.awaitingFrame, nt.observationAt = true, issued
		nt.settle(false)
	}
	observe := g.consoleTreeObserver(nt)
	return [][]byte{g.callbackLocked(nt.session, "Page.getFrameTree", nil, func(frame message) [][]byte {
		send := observe(frame)
		return append(send, g.initialFrameTreeLocked(nt, frame, state, issued)...)
	})}
}

func (g *guard) markBlankProtectedLocked(nt *navTarget, url string, asked int) [][]byte {
	if t := g.targets[nt.target]; t != nil && nt.blankAnnounced && !chromeErrorDocument(url) && nt.commits == asked && g.navTargets[nt.target] == nt {
		return g.markLocked(t)
	}
	return nil
}

func (g *guard) acceptsInitialFrameLocked(nt *navTarget) bool {
	return g.navTargets[nt.target] == nt && !nt.failed && (!nt.done || nt.awaitingFrame)
}

func (g *guard) initialFrameTreeLocked(nt *navTarget, frame message, hist historyState, issued int) [][]byte {
	if !g.acceptsInitialFrameLocked(nt) || nt.awaitingFrame && nt.observationAt != issued {
		return nil
	}
	nt.awaitingFrame = false
	if nt.blankAnnounced && nt.commits != issued {
		if nt.historyLocked {
			return g.deferInitialLocked(nt)
		}
		nt.settle(false)
		return g.observeBlankAfterCommitLocked(nt)
	}
	if f, ok := parseInitialFrame(frame); ok && nt.blankAnnounced && f.id == nt.target && chromeErrorDocument(f.url) {
		g.noteErrorPageSnapshotLocked(nt, f.url, f.origin, f.unreachable)
	}
	g.snapshotHistoryBaselineLocked(nt, frame, issued)
	chromeErrFresh := g.chromeErrorFrameMessage(frame) && (nt.historyLocked || hist == historyClean)
	status := g.initialFrameStatus(frame, nt.target)
	switch status {
	case historyProtected:
		g.settleInitialProtectedLocked(nt)
		if f, ok := parseInitialFrame(frame); ok && f.id == nt.target && nt.commits == issued && g.mainFrameLoaded(f.url, f.origin) {
			g.rememberFrameOriginLocked(nt.target, nt.target, f.url, f.origin)
			if t := g.targets[nt.target]; t != nil {
				return g.markExecutingFrameLocked(t)
			}
		}
		return nil
	case historyUnknown:
		if !chromeErrFresh && (!nt.blankAnnounced || nt.historyLocked) {
			return g.deferInitialLocked(nt)
		}
	}
	if nt.historyLocked {
		if chromeErrFresh {
			g.noteSetupProtectedLocked(nt)
		}
		nt.settle(false)
		return nil
	}
	return [][]byte{g.callbackLocked(nt.session, "Page.getNavigationHistory", nil, func(fresh message) [][]byte {
		return g.initialFreshHistoryLocked(nt, fresh, chromeErrFresh)
	})}
}

func (g *guard) observeBlankAfterCommitLocked(nt *navTarget) [][]byte {
	issued := nt.commits
	nt.awaitingFrame, nt.observationAt = true, issued
	observe := g.consoleTreeObserver(nt)
	return [][]byte{g.callbackLocked(nt.session, "Page.getFrameTree", nil, func(m message) [][]byte {
		if g.navTargets[nt.target] != nt || !nt.awaitingFrame || nt.observationAt != issued {
			return nil
		}
		nt.awaitingFrame = false
		f, ok := parseInitialFrame(m)
		if !ok || f.id != nt.target || nt.commits != issued {
			return nil
		}
		observe(m)
		if chromeErrorDocument(f.url) && !g.o.Loaded(f.origin) {
			g.noteErrorPageSnapshotLocked(nt, f.url, f.origin, f.unreachable)
			return nil
		}
		if g.frameProtected(f.url, f.origin, f.unreachable) {
			if t := g.targets[nt.target]; t != nil {
				return g.markLocked(t)
			}
		}
		return nil
	})}
}

func (g *guard) deferFreshHistoryLocked(nt *navTarget, fresh message) [][]byte {
	if fresh.Error != nil {
		nt.initialUnknowns++
	}
	if nt.initialUnknowns < maxInitialUnknowns {
		return g.deferInitialLocked(nt)
	}
	nt.historyLocked = true
	g.noteSetupProtectedLocked(nt)
	nt.settle(false)
	return nil
}

func (g *guard) initialFreshHistoryLocked(nt *navTarget, fresh message, chromeErrFresh bool) [][]byte {
	g.rememberHistoryRefusals(nt, fresh)
	switch g.historyStatus(fresh) {
	case historyProtected:
		nt.historyLocked = true
	case historyUnknown:
		if !nt.historyLocked {
			if !nt.blankAnnounced {
				return g.deferFreshHistoryLocked(nt, fresh)
			}
			return [][]byte{g.callbackLocked(nt.session, "Page.getNavigationHistory", nil, func(last message) [][]byte {
				if g.navTargets[nt.target] == nt && !nt.failed {
					g.rememberHistoryRefusals(nt, last)
					if g.historyStatus(last) == historyProtected {
						nt.historyLocked = true
					}
					if chromeErrFresh && nt.historyLocked {
						g.noteSetupProtectedLocked(nt)
					}
					nt.settle(false)
				}
				return nil
			})}
		}
	}
	if chromeErrFresh && nt.historyLocked {
		g.noteSetupProtectedLocked(nt)
	}
	nt.settle(false)
	return nil
}

type initialFrame struct {
	loader            string
	hasURL, hasOrigin bool
	id                string
	url               string
	origin            string
	unreachable       string
}

func parseInitialFrame(m message) (initialFrame, bool) {
	var tree struct {
		FrameTree struct {
			Frame struct {
				ID             string  `json:"id"`
				URL            *string `json:"url"`
				SecurityOrigin *string `json:"securityOrigin"`
				LoaderID       string  `json:"loaderId"`
				UnreachableURL string  `json:"unreachableUrl"`
			} `json:"frame"`
		} `json:"frameTree"`
	}
	if m.Error != nil || json.Unmarshal(m.Result, &tree) != nil {
		return initialFrame{}, false
	}
	f := tree.FrameTree.Frame
	out := initialFrame{loader: f.LoaderID, id: f.ID, unreachable: f.UnreachableURL, hasURL: f.URL != nil, hasOrigin: f.SecurityOrigin != nil}
	if f.URL != nil {
		out.url = *f.URL
	}
	if f.SecurityOrigin != nil {
		out.origin = *f.SecurityOrigin
	}
	return out, true
}

func (g *guard) initialFrameStatus(m message, target string) historyState {
	f, ok := parseInitialFrame(m)
	if !ok {
		return historyUnknown
	}
	if g.frameProtected(f.url, f.origin, f.unreachable) {
		return historyProtected
	}
	if f.id != target || f.url == "" || f.origin == "" || chromeErrorDocument(f.url) {
		return historyUnknown
	}
	return historyClean
}

func (g *guard) chromeErrorFrameMessage(m message) bool {
	var tree struct {
		FrameTree struct {
			Frame struct {
				URL *string `json:"url"`
			} `json:"frame"`
		} `json:"frameTree"`
	}
	return json.Unmarshal(m.Result, &tree) == nil && tree.FrameTree.Frame.URL != nil && chromeErrorDocument(*tree.FrameTree.Frame.URL)
}

func (g *guard) deferInitialLocked(nt *navTarget) [][]byte {
	if nt.done {
		return nil
	}
	if nt.historyLocked {
		nt.initialUnknowns++
		if nt.initialUnknowns >= maxInitialUnknowns {
			g.noteSetupProtectedLocked(nt)
			nt.settle(false)
			return nil
		}
		if g.scheduleInitial != nil {
			g.scheduleInitial(nt)
			return nil
		}
		g.noteSetupProtectedLocked(nt)
		nt.settle(false)
		return nil
	}
	if g.scheduleInitial != nil {
		g.scheduleInitial(nt)
		return nil
	}
	nt.historyLocked = true
	g.noteSetupProtectedLocked(nt)
	nt.settle(false)
	return nil
}

func (g *guard) retryInitial(nt *navTarget) []byte {
	g.mu.Lock()
	defer g.mu.Unlock()
	if nt.done || g.lost || g.navTargets[nt.target] != nt {
		return nil
	}
	if nt.historyLocked {
		issued := nt.commits
		return g.callbackLocked(nt.session, "Page.getFrameTree", nil, func(frame message) [][]byte {
			return g.initialFrameTreeLocked(nt, frame, historyUnknown, issued)
		})
	}
	return g.callbackLocked(nt.session, "Page.getNavigationHistory", nil, func(res message) [][]byte { return g.initialHistoryLocked(nt, res) })
}
