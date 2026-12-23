package cdp

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/protect"
)

type command struct {
	windowPage  *session
	windowWrite *publicationWrite
	sessionSet  bool
	iframeRead  *iframeOriginProbe
	proof       *targetProof
	sealedHeld  bool
	settleAt    uint64
	settleSince time.Time
	id          int64
	method      string
	session     string
	params      map[string]any
}

func (c *command) bytes() []byte {
	m := map[string]any{"id": c.id, "method": c.method}
	if c.session != "" {
		m["sessionId"] = c.session
	}
	if c.params != nil {
		m["params"] = c.params
	}
	return encode(m)
}

func (c *command) str(key string) string {
	s, _ := c.params[key].(string)
	return s
}

type pageVerdict struct {
	forward    []byte
	reply      []byte
	send       [][]byte
	history    *command
	extension  *command
	closeProof *command
	cacheNames *cacheNamesRead
	cmd        *command
	wait       <-chan struct{}
}

func decodeObject(raw json.RawMessage) (map[string]any, bool) {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil || d.More() {
		return nil, false
	}
	m, ok := v.(map[string]any)
	return m, ok
}

func parseCommand(data []byte) (*command, int64, bool) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(data, &top); err != nil {
		return nil, -1, false
	}
	var id json.Number
	if raw := top["id"]; len(raw) == 0 || raw[0] == '"' || json.Unmarshal(raw, &id) != nil {
		return nil, -1, false
	}
	n, err := id.Int64()
	if err != nil {
		return nil, -1, false
	}
	c := &command{id: n}
	if json.Unmarshal(top["method"], &c.method) != nil || c.method == "" {
		return nil, n, false
	}
	if raw, ok := top["sessionId"]; ok && json.Unmarshal(raw, &c.session) != nil {
		return nil, n, false
	} else if ok {
		c.sessionSet = true
	}
	if raw, ok := top["params"]; ok && string(raw) != "null" {
		p, ok := decodeObject(raw)
		if !ok {
			return nil, n, false
		}
		c.params = p
	}
	return c, n, true
}

func (g *guard) fromCommand(c *command, id int64, ok bool) pageVerdict {
	if !ok {
		if id < 0 {
			return pageVerdict{}
		}
		return pageVerdict{reply: refusal(id, "", "not a CDP command")}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	defer g.notePlacementLocked()
	defer g.resolveHeldWaitsLocked()
	if r := g.sealedTabs[c.session]; r != nil {
		return g.sealedTabCommandLocked(c, r)
	}
	if reply, done := g.parkedAnswerLocked(c); done {
		return pageVerdict{reply: reply}
	}
	if c.method == "Slicc.action" && c.id < relayIDBase {
		if g.contextCallBusyLocked(callKey{c.session, c.id}) {
			return pageVerdict{reply: refusal(c.id, c.session, "id "+itoa(c.id)+" is in use")}
		}
		g.verifiesInput = true
		return pageVerdict{reply: acknowledgement(c.id, c.session)}
	}
	if reply := g.answerHoldResumeLocked(c); reply != nil {
		return pageVerdict{reply: reply}
	}
	if c.method == "Target.attachToTarget" && !g.lost {
		if v, wait := g.blankAttachReadLocked(c); wait {
			return v
		}
	}
	if reason := g.checkLocked(c); reason != "" {
		return g.refusedCommandLocked(c, reason)
	}
	if v, wait := g.admitWaitLocked(c); wait {
		return v
	}
	if reply := g.sealedMetadataLocked(c); reply != nil {
		return pageVerdict{reply: reply}
	}
	if gate := g.framesGateLocked(c.session); gate != nil {
		return pageVerdict{wait: gate}
	}
	if wait := g.commandWaitLocked(c.session); wait != nil {
		return pageVerdict{wait: wait}
	}
	if v, deferred := g.deferredLookupLocked(c); deferred {
		return v
	}
	if g.needsExtensionShownProbeLocked(c) {
		return pageVerdict{extension: c}
	}
	if reply := g.answerLocally(c); reply != nil {
		return pageVerdict{reply: reply}
	}
	if c.method == "Target.getTargetInfo" && (g.protectedWorkerIDLocked(c.str("targetId")) || g.workerConcealedLocked(c.str("targetId")) || g.protectedIframeIDLocked(c.str("targetId")) || g.iframeConcealedLocked(c.str("targetId"))) {
		return pageVerdict{reply: missingTarget(c.id, c.session)}
	}
	return g.learnTreeFirstLocked(c, g.admitLocked(c))
}

func (g *guard) deferredLookupLocked(c *command) (pageVerdict, bool) {
	switch {
	case c.method == "Page.navigateToHistoryEntry":
		if reason := g.historyRefusalLocked(c); reason != "" {
			return pageVerdict{reply: refusal(c.id, c.session, reason)}, true
		}
		return pageVerdict{history: c}, true
	case windowReadMethods[c.method]:
		return g.startWindowLookupLocked(c), true
	}
	return pageVerdict{}, false
}

func (g *guard) refusedCommandLocked(c *command, reason string) pageVerdict {
	if v, ok := g.sealedURLHoldLocked(c, reason); ok {
		return v
	}
	if v, ok := g.historySettleHoldLocked(c, reason); ok {
		return v
	}
	if reason == refusedTarget {
		if v, ok := g.readAttachSealLocked(c); ok {
			return v
		}
	}
	if reason == extensionShownPending {
		return pageVerdict{extension: c}
	}
	if reason == closeProofPending {
		return pageVerdict{closeProof: c}
	}
	if reason == missingSessionMessage {
		g.logf("cdp: missing session on %s", c.method)
		return pageVerdict{reply: missingSession(c.id, c.session)}
	}
	g.logf("cdp: refused %s: %s", c.method, reason)
	return pageVerdict{reply: refusal(c.id, c.session, reason)}
}

func (g *guard) admitWaitLocked(c *command) (pageVerdict, bool) {
	if v, wait := g.sealedURLNavigationHoldLocked(c); wait {
		return v, true
	}
	return g.attachReadyLocked(c)
}

func (g *guard) attachReadyLocked(c *command) (pageVerdict, bool) {
	if v, wait := g.targetProofLocked(c); wait {
		return v, true
	}
	if c.method == "Target.attachToTarget" {
		if nt := g.navTargets[c.str("targetId")]; nt != nil && nt.sealSetup {
			if !nt.done {
				return pageVerdict{wait: nt.ready}, true
			}
			if nt.failed {
				return pageVerdict{reply: refusal(c.id, c.session, refusedTarget)}, true
			}
		}
		if wait, send := g.popupOriginLocked(g.targets[c.str("targetId")]); wait != nil {
			return pageVerdict{wait: wait, send: send}, true
		}
	}
	return pageVerdict{}, false
}

func (g *guard) admitLocked(c *command) pageVerdict {
	if g.contextCallBusyLocked(callKey{c.session, c.id}) {
		return pageVerdict{reply: refusal(c.id, c.session, "id "+itoa(c.id)+" is in use")}
	}
	if browserControlMethod(c.method) || windowReadMethods[c.method] {
		return pageVerdict{reply: refusal(c.id, c.session, protect.SurfaceReason())}
	}
	if reason := g.targetScopeRule(c); reason != "" {
		return pageVerdict{reply: refusal(c.id, c.session, reason)}
	}
	if reason, wait := g.bindHistoryCommandLocked(c); wait != nil {
		return pageVerdict{wait: wait}
	} else if reason != "" {
		return pageVerdict{reply: refusal(c.id, c.session, reason)}
	}
	if contextMethods[c.method] {
		return g.contextCommandLocked(c)
	}
	switch c.method {
	case protect.CacheNamesMethod:
		return g.beginCacheNamesLocked(c)
	case "Runtime.addBinding":
		return g.addBindingLocked(c)
	case "Page.addScriptToEvaluateOnNewDocument":
		if g.startupEligibleLocked(c) {
			return g.admitStartupLocked(c)
		}
	case "Runtime.removeBinding":
		g.removeBindingLocked(c.session, c.str("name"))
	case "Target.detachFromTarget":
		g.retireDetachLocked(c)
	}
	return g.admitBrowserCommandLocked(c)
}

func (g *guard) admitBrowserCommandLocked(c *command) pageVerdict {
	g.stripIsolatedWorldLocked(c)
	g.noteWorldCallLocked(c)
	if c.method == "Page.removeScriptToEvaluateOnNewDocument" {
		if id, _ := c.params["identifier"].(string); id != "" {
			delete(g.scripts, admittedScriptKey(c.session, id))
			g.removeStartupLocked(c.session, id)
		}
	}
	k := callKey{c.session, c.id}
	kind := resultKind(c.method)
	g.setPendingLocked(k, kind, c.method)
	g.noteCookieReadLocked(k, c)
	g.iframeDiscoveryCommandLocked(c)
	g.noteSealedAckLocked(k, c)
	g.noteTreeCallLocked(k, c.method)
	g.noteFramedTreeLocked(k, c)
	g.noteSealedTreeLocked(k, c)
	g.noteLockedTreeLocked(k, c)
	if frameLockedDOMMethod(c.method) || kind == kindPaint || framePaintMethods[c.method] || kind == kindStreams && protect.ExtensionPresentMethod(c.method) {
		g.frameReplyMethods[k] = c.method
	}
	g.noteVersionCallLocked(k, c.method)
	g.noteExtensionMarkCallLocked(k, c.method)
	g.noteBodyCallLocked(k, c)
	g.noteClientRequestLocked(k, c)
	g.noteContinueLocked(k, c)
	g.noteNetworkSettingLocked(k, c)
	g.noteFulfilledDocumentLocked(k, c)
	g.noteCommitLocked(k, c)
	g.noteDebuggerLocked(k, c)
	g.noteDocIdentityAdmitLocked(c)
	if c.session != "" {
		g.noteCastLocked(c)
		g.noteDomainEnableLocked(c)
		g.noteHistorySetupProbeLocked(c)
	}
	if t := c.str("targetId"); c.method == "Target.attachToTarget" && t != "" {
		g.attachCalls[k] = t
		g.explicit[t]++
		g.noteWireTouchLocked(k, t)
	}
	g.bindDefaultContextLocked(c)
	v := pageVerdict{forward: c.bytes(), cmd: c}
	v.send = append(v.send, g.releaseOnAutoAttachStopLocked(c)...)
	if c.method == "DOM.getFrameOwner" {
		if frame := c.str("frameId"); frame != "" {
			if t := g.sessionTargetLocked(c.session); t != nil && g.extensionFrameOnPageLocked(frame, t.id) {
				if g.extensionOwnerCalls == nil {
					g.extensionOwnerCalls = map[callKey]string{}
				}
				g.extensionOwnerCalls[k] = frame
			}
		}
	}
	if c.method == "Page.captureScreenshot" {
		if t := g.sessionTargetLocked(c.session); t != nil && g.extensionFramesPresentLocked(t.id) {
			frames := g.extensionFrameIDsLocked(t.id)
			delete(g.extensionCaptureDirty, k)
			session := c.session
			v.send = g.probeExtensionShownLocked(c.session, t.id, frames, func(shown, ok bool) [][]byte {
				if shown && ok {
					g.markExtensionCaptureDirtyLocked(session)
				}
				return nil
			})
		}
	}
	return v
}

func (g *guard) afterHistory(c *command, res message, ok bool) pageVerdict {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !ok {
		return pageVerdict{reply: refusal(c.id, c.session, "can't tell where the history entry leads")}
	}
	var h struct {
		Entries []struct {
			ID           json.Number `json:"id"`
			URL          string      `json:"url"`
			UserTypedURL string      `json:"userTypedURL"`
		} `json:"entries"`
	}
	if json.Unmarshal(res.Result, &h) != nil {
		return pageVerdict{reply: refusal(c.id, c.session, "can't tell where the history entry leads")}
	}
	if s := g.sessions[c.session]; s != nil {
		g.rememberHistoryRefusals(g.navTargets[s.target], res)
	}
	want, _ := c.params["entryId"].(json.Number)
	found := false
	for _, e := range h.Entries {
		if e.ID.String() != want.String() {
			continue
		}
		found = true
		if reason := g.destinationReason(e.URL, e.UserTypedURL); reason != "" {
			return pageVerdict{reply: refusal(c.id, c.session, reason)}
		}
	}
	if !found {
		return pageVerdict{reply: refusal(c.id, c.session, "can't tell where the history entry leads")}
	}
	if reason := g.checkLocked(c); reason != "" {
		if reason == extensionShownPending {
			return pageVerdict{extension: c}
		}
		if reason == closeProofPending {
			return pageVerdict{closeProof: c}
		}
		if reason == missingSessionMessage {
			g.logf("cdp: missing session on %s", c.method)
			return pageVerdict{reply: missingSession(c.id, c.session)}
		}
		g.logf("cdp: refused %s: %s", c.method, reason)
		return pageVerdict{reply: refusal(c.id, c.session, reason)}
	}
	if gate := g.framesGateLocked(c.session); gate != nil {
		return pageVerdict{wait: gate}
	}
	if g.needsExtensionShownProbeLocked(c) {
		return pageVerdict{extension: c}
	}
	return g.admitLocked(c)
}

func (g *guard) afterCloseProof(c *command, res message, ok bool) pageVerdict {
	g.mu.Lock()
	defer g.mu.Unlock()
	id := c.str("targetId")
	nt := g.navTargets[id]
	gen, rev := 0, 0
	if nt != nil {
		gen, rev = nt.closeProofGen, nt.closeProofRev
		nt.closeProofPending = false
	}
	if !ok || !g.applyCloseProofLocked(id, res, gen, rev) {
		g.logf("cdp: closeTarget refused target=%s why=close-proof", id)
		return pageVerdict{reply: refusal(c.id, c.session, refusedTarget)}
	}
	if reason := g.closeTargetFinalLocked(id); reason != "" {
		return pageVerdict{reply: refusal(c.id, c.session, reason)}
	}
	if reason := g.checkLocked(c); reason != "" && reason != closeProofPending {
		return g.refusedCommandLocked(c, reason)
	}
	if gate := g.framesGateLocked(c.session); gate != nil {
		return pageVerdict{wait: gate}
	}
	return g.admitLocked(c)
}

func resultKind(method string) callKind {
	switch method {
	case "Target.getTargets":
		return kindTargets
	case "Page.getNavigationHistory":
		return kindHistory
	case "Target.getTargetInfo":
		return kindTargetInfo
	case "Network.getCookies", "Network.getAllCookies", "Storage.getCookies", "Page.getCookies":
		return kindCookies
	case "Target.attachToBrowserTarget":
		return kindBrowserSession
	case "Target.createTarget":
		return kindCreate
	case "Target.disposeBrowserContext":
		return kindDispose
	case "Target.attachToTarget":
		return kindAttach
	case "Page.printToPDF", "Network.loadNetworkResource", "IO.resolveBlob":
		return kindStreams
	case "Page.captureScreenshot", "HeadlessExperimental.beginFrame", "LayerTree.replaySnapshot", "LayerTree.profileSnapshot", "LayerTree.snapshotCommandLog":
		return kindPaint
	case "Page.addScriptToEvaluateOnNewDocument":
		return kindScript
	case "Storage.getTrustTokens":
		return kindTrustTokens
	case "Storage.getAffectedUrlsForThirdPartyCookieMetadata":
		return kindAffectedURLs
	case "Storage.getStorageKeyForFrame":
		return kindStorageKey
	case protect.ScriptSource:
		return kindScriptSource
	case "Debugger.setSkipAllPauses", "Debugger.setBreakpointsActive":
		return kindPauseSetting
	case "Page.navigate":
		return kindNavigate
	case protect.CacheNamesMethod:
		return kindCacheNames
	}
	return kindPlain
}

func (g *guard) noteTreeCallLocked(k callKey, method string) {
	if method == "Page.getFrameTree" || method == "Page.getResourceTree" {
		g.treeCalls[k] = true
	}
}

func (g *guard) sessionRefusedLocked(id string) bool {
	if id == "" {
		return false
	}
	if id == g.relaySession || g.hidden[id] || g.refused[id] || g.held[id] != nil || g.navSessions[id] != nil || g.sealedTabs[id] != nil || g.iframeReaders[id] != nil {
		return true
	}
	if s, ok := g.sessions[id]; ok {
		return s.refused || g.targetProtectedLocked(s.target) || g.sessionBelowIframeLocked(s, nil) || iframeOriginRestricted(g.targets[s.target]) || g.awaitingWorkerWitnessLocked(g.targets[s.target])
	}
	return false
}

const refusedLaterDocuments = "scripts and bindings for later documents could run in seven’s pages or the vault, so the guard doesn’t allow them; run a script in the page you see with Runtime.evaluate instead"

var laterDocumentMethods = map[string]bool{
	"Page.addScriptToEvaluateOnNewDocument":    true,
	"Page.addScriptToEvaluateOnLoad":           true,
	"Page.removeScriptToEvaluateOnNewDocument": true,
	"Runtime.addBinding":                       true,
	"Page.setBypassCSP":                        true,
}

const refusedSessionSettings = "settings for a whole session (headers, user agent, locale, time zone, blocked URLs, emulation) could reach seven’s pages or the vault, so the guard doesn’t allow them; change a request through Fetch instead"
const refusedInheritedNavigation = "a browser-side navigation to about: gives the page the origin of whatever drives the browser, so the guard doesn’t send it; open a new tab on about:blank instead"

var sessionSettingMethods = map[string]bool{
	"Network.setExtraHTTPHeaders":    true,
	"Network.setUserAgentOverride":   true,
	"Emulation.setUserAgentOverride": true,
	"Emulation.setLocaleOverride":    true,
	"Emulation.setTimezoneOverride":  true,
	"Network.setBlockedURLs":         true,
}

var emulationMutators = regexp.MustCompile(`^Emulation\.(set|add|update|remove)[A-Z]`)

var admittedEmulation = map[string]bool{
	"Emulation.setFocusEmulationEnabled": true,
	"Emulation.setEmulatedMedia":         true,
	"Emulation.setDeviceMetricsOverride": true,
	"Emulation.setTouchEmulationEnabled": true,
}

var noCodeSource = regexp.MustCompile("^(?:[ \t\n]|//[^\n\r\u2028\u2029]*)*$")

func (g *guard) stripIsolatedWorldLocked(c *command) {
	if c.method != "Page.createIsolatedWorld" || c.params == nil {
		return
	}
	delete(c.params, "grantUniveralAccess")
	delete(c.params, "contentSecurityPolicy")
}

func (g *guard) laterDocumentRuleLocked(c *command) string {
	switch c.method {
	case "Page.addScriptToEvaluateOnNewDocument":
		source, _ := c.params["source"].(string)
		if noCodeSource.MatchString(source) || protect.SealedPreload(c.method, c.params) || g.startupEligibleLocked(c) {
			return ""
		}
	case "Page.removeScriptToEvaluateOnNewDocument":
		if id, _ := c.params["identifier"].(string); id != "" && g.scripts[admittedScriptKey(c.session, id)] {
			return ""
		}
	case "Runtime.addBinding":
		return g.bindingRuleLocked(c)
	}
	return refusedLaterDocuments
}

func (g *guard) bindingRuleLocked(c *command) string {
	if !allowedBindingName(c.str("name")) || !g.pageSessionLocked(c.session) {
		return refusedLaterDocuments
	}
	if len(c.params) == 1 && startupBindingsEnabled() {
		return ""
	}
	if len(c.params) != 2 {
		return refusedLaterDocuments
	}
	if _, named := c.params["executionContextName"]; named {
		if _, text := c.params["executionContextName"].(string); !text {
			return refusedLaterDocuments
		}
		world := c.str("executionContextName")
		if world == "" && startupBindingsEnabled() {
			return ""
		}
		if world == "" || len(world) > maxBindingText {
			return refusedLaterDocuments
		}
		return ""
	}
	n, ok := c.params["executionContextId"].(json.Number)
	if !ok {
		return refusedLaterDocuments
	}
	id, err := n.Int64()
	if err != nil {
		return refusedLaterDocuments
	}
	t := g.sessionTargetLocked(c.session)
	if t == nil {
		return refusedLaterDocuments
	}
	s := g.shown[t.id]
	if s == nil {
		return refusedLaterDocuments
	}
	sc := s.contexts[id]
	if sc == nil || !sc.defaultWorld && (!sc.isolated || sc.unique == "" || !g.sessions[c.session].createdWorlds[sc.unique]) {
		return refusedLaterDocuments
	}
	return ""
}

func sessionSettingRefused(c *command) bool {
	return sessionSettingMethods[c.method] || (emulationMutators.MatchString(c.method) && !admittedEmulation[c.method])
}

func (g *guard) earlyRefuseLocked(c *command) string {
	if c.id >= relayIDBase {
		return "id " + itoa(c.id) + " is reserved"
	}
	if reason := g.browserControlRuleLocked(c); reason != "" {
		return reason
	}
	if c.method == "Network.continueInterceptedRequest" {
		if reason := g.legacyMutationRule(c); reason != "" {
			return reason
		}
	}
	if c.method == "Page.navigate" && (protect.Scheme(c.str("url")) == "about" || protect.Scheme(c.str("url")) == "") {
		return refusedInheritedNavigation
	}
	if sessionSettingRefused(c) {
		return refusedSessionSettings
	}
	if reason := g.networkSettingRuleLocked(c); reason != "" {
		return reason
	}
	if laterDocumentMethods[c.method] {
		return g.laterDocumentRuleLocked(c)
	}
	if surfaceMethods[c.method] {
		return protect.SurfaceReason()
	}
	return ""
}

var surfaceMethods = map[string]bool{
	"Network.clearBrowserCache": true,
	"Page.setDownloadBehavior":  true,
}

func (g *guard) checkLocked(c *command) string {
	if reason := g.earlyRefuseLocked(c); reason != "" {
		return reason
	}
	if g.lost {
		return refusedLost
	}
	if g.held[c.session] != nil {
		return missingSessionMessage
	}
	if reason := g.unknownCheckLocked(c.session); reason != "" {
		return reason
	}
	if reason := g.refusedSessionReasonLocked(c.session); reason != "" {
		return reason
	}
	if reason := g.navCheckLocked(c.session); reason != "" && !g.startsUnheldLocked(c) && !g.errorPageRecoveryLocked(c) && !g.recoveryNavExemptLocked(c) {
		return reason
	}
	if reason := g.errorPageCheckLocked(c); reason != "" {
		return sealedRefusal(g.sessionTargetLocked(c.session), reason)
	}
	if g.sealedBodyLocked(c) {
		return refusedBody
	}
	if reason := g.contentRuleLocked(c); reason != "" {
		return reason
	}
	if g.callBusyLocked(callKey{c.session, c.id}) {
		return "id " + itoa(c.id) + " is in use"
	}
	if reason := g.routeScopeRuleLocked(c); reason != "" {
		return reason
	}
	if reason := g.methodRuleLocked(c); reason != "" {
		return reason
	}
	if reason := g.destinationRule(c); reason != "" {
		return reason
	}
	if reason := g.worldCheckLocked(c); reason != "" {
		return reason
	}
	if clientMutation(c) && c.str("requestId") == "" {
		return refusedClientHop
	}
	if reason := g.scan(c.params, c, exemptKeys[c.method], 0); reason != "" {
		return reason
	}
	return scopeRule(c)
}

func scopeRule(c *command) string {
	if reason := storageDepthRule(c); reason != "" {
		return reason
	}
	if protect.NeverForward(c.method) {
		return protect.SurfaceReason()
	}
	return ""
}

func (g *guard) callBusyLocked(k callKey) bool {
	if _, busy := g.bindingRequests[k]; busy {
		return true
	}
	if _, busy := g.pending[k]; busy {
		return true
	}
	if _, busy := g.relayCalls[k]; busy {
		return true
	}
	return g.windowWork[k] != nil || g.contextCallBusyLocked(k)
}

func (g *guard) refusedSessionReasonLocked(session string) string {
	if g.browserRevokedLocked(session) {
		return protect.SurfaceReason()
	}
	if g.sessionRefusedLocked(session) {
		return refusedTarget
	}
	return ""
}

func (g *guard) methodRuleLocked(c *command) string {
	if rule, ok := methodRules[c.method]; ok {
		if reason := rule(g, c); reason != "" {
			return reason
		}
	}
	return g.browserNameRuleLocked(c)
}

var destinationKeys = map[string]string{
	"Page.navigate":                      "url",
	"Target.createTarget":                "url",
	"Fetch.continueRequest":              "url",
	"Network.continueInterceptedRequest": "url",
	"Network.loadNetworkResource":        "url",
}

var overrideKeys = map[string]bool{"Fetch.continueRequest": true, "Network.continueInterceptedRequest": true}

func (g *guard) destinationRule(c *command) string {
	key, ok := destinationKeys[c.method]
	if !ok {
		return ""
	}
	if reason := g.destinationReason(c.str(key)); reason != "" {
		return reason
	}
	if u := c.str(key); overrideKeys[c.method] && u != "" && (g.taintedLocked(c.session, u) || g.knownRedirectLocked(u)) {
		return refusedRedirect
	}
	return ""
}

func (g *guard) destinationReason(urls ...string) string {
	for _, u := range urls {
		if g.o.URL(u) {
			return refusedTarget
		}
	}
	for _, u := range urls {
		if protect.Unparseable(u) {
			return refusedParse
		}
	}
	return ""
}

var exemptKeys = map[string]map[string]bool{
	"Network.getCookies":      {"urls": true},
	"Page.getCookies":         {"urls": true},
	"Target.detachFromTarget": {"targetId": true},
	"Target.getTargetInfo":    {"targetId": true},
}

var methodRules = map[string]func(g *guard, c *command) string{
	"Target.exposeDevToolsProtocol": func(*guard, *command) string {
		return protect.SurfaceReason()
	},
	"Target.attachToBrowserTarget": (*guard).browserCallerRule,
	"Target.createBrowserContext":  (*guard).contextRule,
	"Target.getBrowserContexts":    (*guard).contextRule,
	"Target.disposeBrowserContext": (*guard).contextRule,
	"Browser.setDownloadBehavior":  (*guard).browserCallerRule,
	"Browser.cancelDownload":       (*guard).browserCallerRule,
	"Target.attachToTarget": func(g *guard, c *command) string {
		if s := g.sessions[c.session]; s != nil && s.typ == "tab" {
			return protect.SurfaceReason()
		}
		if c.session == "" || g.browserSessions[c.session] {
			return ""
		}
		if t := g.targets[c.str("targetId")]; t == nil || t.gone || t.typ == "" || t.typ == "browser" {
			return protect.SurfaceReason()
		}
		return ""
	},
	"Target.sendMessageToTarget": func(*guard, *command) string {
		return "Target.sendMessageToTarget can't be checked; attach with flatten: true"
	},
	"Tracing.start": func(*guard, *command) string {
		return "Tracing.start records every tab, seven's too"
	},
	"Page.navigate": func(_ *guard, c *command) string {
		if protect.Scheme(c.str("url")) == "javascript" {
			return "Page.navigate to a javascript: URL runs script in the page; use Runtime.evaluate"
		}
		return ""
	},
	"Target.getTargetInfo": func(g *guard, c *command) string {
		if g.hiddenTargetLocked(c.str("targetId")) {
			return refusedTarget
		}
		return ""
	},
	"Page.createIsolatedWorld":    (*guard).createIsolatedWorldRule,
	"Fetch.enable":                (*guard).fetchRule,
	"Network.loadNetworkResource": (*guard).loadResourceRule,
	"Page.getResourceContent":     (*guard).resourceRule,
	"Page.searchInResource":       (*guard).resourceRule,
	"Page.captureSnapshot": func(g *guard, c *command) string {
		if t := g.sessionTargetLocked(c.session); t != nil && g.extensionFramesPresentLocked(t.id) {
			return protect.PresentReason()
		}
		return "Page.captureSnapshot serialises every frame, error pages for seven's URLs included"
	},
	"IO.read":                     (*guard).streamRule,
	"Network.replayXHR":           (*guard).replayRule,
	"Network.clearBrowserCookies": (*guard).clearCookiesRule,
	"Storage.clearCookies":        contextRule(refusedCookies),
	"Browser.resetPermissions":    contextRule("Browser.resetPermissions resets seven's permissions too"),
	"Browser.setPermission":       (*guard).allOriginsRule,
	"Browser.grantPermissions":    (*guard).allOriginsRule,
	"Network.setCookie":           (*guard).cookieRule,
	"Network.deleteCookies":       (*guard).cookieRule,
	"Page.deleteCookie":           (*guard).cookieRule,
	"Network.setCookies":          (*guard).cookiesRule,
	"Storage.setCookies":          (*guard).cookiesRule,
	"Network.getCookies":          (*guard).cookieURLsRule,
	"Page.getCookies":             (*guard).cookieURLsRule,
	"Browser.getWindowForTarget":  (*guard).windowReadRule,
	"Browser.getWindowBounds":     (*guard).windowReadRule,
	"Browser.setWindowBounds":     (*guard).windowReadRule,

	"Network.setRequestInterception":                  legacyInterceptionRule(legacyRefuseSetup),
	"Network.continueInterceptedRequest":              legacyInterceptionRule(legacyRefuseContinue),
	"Network.getResponseBodyForInterception":          legacyInterceptionRule(legacyRefuseBodies),
	"Network.takeResponseBodyForInterceptionAsStream": legacyInterceptionRule(legacyRefuseBodies),
}

func (g *guard) cookieURLsRule(c *command) string {
	list, _ := c.params["urls"].([]any)
	for _, item := range list {
		if u, ok := item.(string); ok && protect.Unverified(u) {
			return refusedParse
		}
	}
	return ""
}

func (g *guard) browserCallerRule(c *command) string {
	if c.session == "" || g.browserSessions[c.session] {
		return ""
	}
	return protect.SurfaceReason()
}

func (g *guard) fetchRule(c *command) string {
	if c.session == "" || g.browserSessions[c.session] {
		return "Fetch.enable on the browser intercepts seven's requests too"
	}
	return ""
}

func (g *guard) loadResourceRule(c *command) string {
	if reason := g.destinationRule(c); reason != "" {
		return reason
	}
	return refusedLoadResource
}

func (g *guard) clearCookiesRule(c *command) string {
	if t := g.sessionTargetLocked(c.session); t != nil && g.liveContextLocked(t.ctx) {
		return ""
	}
	return refusedCookies
}

func contextRule(reason string) func(g *guard, c *command) string {
	return func(g *guard, c *command) string {
		if ctx := c.str("browserContextId"); g.liveContextLocked(ctx) {
			return ""
		}
		return reason
	}
}

func (g *guard) allOriginsRule(c *command) string {
	if _, ok := c.params["origin"]; ok {
		return ""
	}
	if ctx := c.str("browserContextId"); g.liveContextLocked(ctx) {
		return ""
	}
	return c.method + " without an origin reaches seven's origin too"
}

func (g *guard) cookieRule(c *command) string {
	return g.cookieParamReasonLocked(c.params)
}

func (g *guard) cookiesRule(c *command) string {
	list, ok := c.params["cookies"].([]any)
	if !ok {
		return refusedCookieBatch
	}
	for _, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			return refusedCookieBatch
		}
		if reason := g.cookieParamReasonLocked(m); reason != "" {
			return reason
		}
	}
	return ""
}

func (g *guard) cookieParamReasonLocked(p map[string]any) string {
	if g.sevenCookie(p) {
		return refusedCookies
	}
	if d, _ := p["domain"].(string); d != "" {
		return ""
	}
	raw, _ := p["url"].(string)
	if raw == "" {
		raw, _ = p["cookieUrl"].(string)
	}
	host := protect.Host(raw)
	switch {
	case raw == "":
		return ""
	case g.o.URL(raw) || g.o.HostOnlyCookie(host) || strings.HasPrefix(host, ".") && g.o.CookieDomain(host):
		return refusedCookies
	case protect.Unparseable(raw):
		return refusedParse
	}
	return ""
}

var (
	urlKeys = map[string]bool{
		"url": true, "origin": true, "securityOrigin": true, "ownerOrigin": true, "issuerOrigin": true,
		"topLevelOrigin": true, "topLevelSite": true, "embeddedOrigin": true, "requestingOrigin": true,
		"scopeURL": true, "manifestId": true, "installUrlOrOrigin": true,
	}
	idKeys   = map[string]bool{"targetId": true, "frameId": true, "openerId": true}
	skipKeys = map[string]bool{
		"arguments": true, "expression": true, "functionDeclaration": true, "value": true, "headers": true,
		"postData": true, "html": true, "source": true, "text": true, "data": true, "body": true,
	}
	requestKeys = map[string]bool{"requestId": true, "interceptionId": true}
	continueOK  = map[string]bool{
		"Fetch.continueRequest": true, "Fetch.continueResponse": true, "Fetch.failRequest": true,
		"Fetch.fulfillRequest": true, "Fetch.continueWithAuth": true, "Network.continueInterceptedRequest": true,
	}
)

const maxScanDepth = 24

func (g *guard) scan(v any, c *command, exempt map[string]bool, depth int) string {
	if depth > maxScanDepth {
		return ""
	}
	switch t := v.(type) {
	case map[string]any:
		for k, val := range t {
			if exempt[k] || skipKeys[k] {
				continue
			}
			if reason := g.scanKey(k, val, c); reason != "" {
				return reason
			}
			if reason := g.scan(val, c, exempt, depth+1); reason != "" {
				return reason
			}
		}
	case []any:
		for _, val := range t {
			if reason := g.scan(val, c, exempt, depth+1); reason != "" {
				return reason
			}
		}
	}
	return ""
}

func (g *guard) scanKey(k string, val any, c *command) string {
	if k == "urls" {
		list, _ := val.([]any)
		for _, item := range list {
			if u, ok := item.(string); ok && g.o.URL(u) {
				return refusedTarget
			}
		}
		return ""
	}
	s, isString := val.(string)
	if !isString {
		return ""
	}
	return g.scanString(k, s, c)
}

func (g *guard) scanFrameID(s string, c *command) string {
	if c.method == "DOM.getFrameOwner" {
		if t := g.sessionTargetLocked(c.session); t != nil && g.extensionFrameOnPageLocked(s, t.id) {
			return ""
		}
	}
	return g.targetReasonLocked(s)
}

func (g *guard) scanString(k, s string, c *command) string {
	switch {
	case k == "topLevelSite" && g.siteProtected(s):
		return refusedTarget
	case assetKinds[k] != "" && g.assets[c.session].has(assetKinds[k]+s):
		return refusedBody
	case urlKeys[k] && g.o.URL(s):
		return refusedTarget
	case k == "storageKey" && g.o.StorageKey(s):
		return refusedTarget
	case k == "cacheId" && g.o.StorageKey(strings.SplitN(s, "|", 2)[0]):
		return refusedTarget
	case k == "frameId":
		return g.scanFrameID(s, c)
	case idKeys[k]:
		return g.idReasonLocked(k, s, c)
	case k == "sessionId" && s != "" && (s == g.relaySession || g.navSessions[s] != nil):
		return refusedTarget
	case k == "sessionId" && g.sessionRefusedLocked(s) && c.method != "Target.detachFromTarget":
		return refusedTarget
	case (k == "versionId" || k == "registrationId") && g.swProtected[s]:
		return refusedTarget
	case requestKeys[k]:
		return g.requestRule(s, c)
	}
	return ""
}

func (g *guard) idReasonLocked(k, s string, c *command) string {
	if c.method == "Target.closeTarget" && k == "targetId" {
		return g.closeTargetReasonLocked(s)
	}
	return g.targetReasonLocked(s)
}

func (g *guard) requestRule(id string, c *command) string {
	switch {
	case continueOK[c.method] && g.handed[requestKey{c.session, id}] == 0:
		return refusedPaused
	case continueOK[c.method]:
		if reason := g.plantCookieRuleLocked(c, id); reason != "" {
			return reason
		}
		if clientMutation(c) {
			return g.clientRequestRuleLocked(c, id)
		}
	case !continueOK[c.method] && g.requestMarkedLocked(c.session, id):
		return refusedBody
	}
	return ""
}
