package cdp

import (
	"encoding/hex"
	"slices"
	"strconv"

	"github.com/ai-ecoverse/slicc-cli/internal/protect"
)

const (
	refusedFrameSettings  = "network and cache settings are admitted only on a page that holds no seven or vault frame"
	refusedNetworkScope   = "network and cache settings are admitted only on a page, frame or worker session"
	refusedNetworkReply   = "slicc can't check the browser's answer about network settings"
	chromeErrorURL        = "chrome-error://chromewebdata/"
	maxRecoveryPauses     = 256
	recoveryRequestMethod = "Network.requestWillBeSent"
	recoveryPauseMethod   = "Fetch.requestPaused"
)

var networkSettingMethods = map[string]bool{
	"Network.setCacheDisabled":               true,
	"Network.emulateNetworkConditions":       true,
	"Network.emulateNetworkConditionsByRule": true,
	"Network.overrideNetworkState":           true,
}

var networkSettingResets = map[string]map[string]any{
	"Network.setCacheDisabled":               {"cacheDisabled": false},
	"Network.emulateNetworkConditions":       {"offline": false, "latency": 0, "downloadThroughput": -1, "uploadThroughput": -1},
	"Network.emulateNetworkConditionsByRule": {"offline": false, "matchedNetworkConditions": []any{}},
	"Network.overrideNetworkState":           {"offline": false, "latency": 0, "downloadThroughput": -1, "uploadThroughput": -1},
}

var recoveryAnswers = map[string]bool{
	"Fetch.continueRequest": true, "Fetch.continueResponse": true, "Fetch.failRequest": true,
	"Fetch.fulfillRequest": true, "Fetch.continueWithAuth": true,
}

type recoveryPause struct {
	target  string
	loader  string
	url     string
	method  string
	request map[string]any
}

type recoveryNetwork struct {
	loader  string
	url     string
	method  string
	minimal map[string]any
}

type recoveryExempt struct {
	session, method, id string
}

func (g *guard) recoveryRootLocked(sid string) (protect.RecoveryRoot, bool) {
	s := g.sessions[sid]
	if s == nil || s.typ != "page" || g.gone[sid] || g.held[sid] != nil {
		return protect.RecoveryRoot{}, false
	}
	t, nt := g.targets[s.target], g.navTargets[s.target]
	if t == nil || nt == nil || nt.target != t.id || t.gone || t.protected || t.executingProtected || t.contextMark != nil || t.sealedURL == "" {
		return protect.RecoveryRoot{}, false
	}
	if nt.failed || nt.documentURL != chromeErrorURL || nt.errorURL != t.sealedURL || nt.loaderID == "" || contextOriginProtected(g.o, nt.defaultOrigin) || contextOriginProtected(g.o, nt.securityOrigin) {
		return protect.RecoveryRoot{}, false
	}
	if nt.confirm != nil && nt.confirm.targetHint && (!nt.confirm.done || nt.confirm.failed) {
		return protect.RecoveryRoot{}, false
	}
	live := t.url
	if nt.navigationURL != "" {
		live = nt.navigationURL
	}
	return protect.RecoveryRoot{
		Session: sid, Target: t.id, Loader: nt.loaderID, Document: nt.documentURL, Failed: nt.errorURL,
		LiveURL: live, Revision: strconv.Itoa(nt.commits) + ":" + nt.loaderID, Attached: true,
	}, true
}

func (g *guard) networkSettingRuleLocked(c *command) string {
	if !networkSettingMethods[c.method] {
		return ""
	}
	if !recoveryNetworkSettingsAdmitted() {
		return refusedSessionSettings
	}
	if c.session == "" || g.browserSessions[c.session] {
		return refusedNetworkScope
	}
	s := g.sessions[c.session]
	if s == nil {
		return ""
	}
	if s.typ == "tab" || s.typ == "browser" {
		return refusedNetworkScope
	}
	if g.errorPageSessionLocked(c.session) {
		return ""
	}
	if frameSettingsGuarded() && g.framesProtectedLocked(s.target) {
		return refusedFrameSettings
	}
	return ""
}

func (g *guard) recoveryCommandRuleLocked(c *command) (string, bool) {
	answer := recoveryAnswers[c.method]
	if !networkSettingMethods[c.method] && c.method != "Fetch.enable" && c.method != "Fetch.disable" && !answer {
		return "", false
	}
	if c.method == "Fetch.disable" {
		return "", true
	}
	root, ok := g.recoveryRootLocked(c.session)
	var req *protect.RecoveryRequest
	if answer {
		k := requestKey{c.session, c.str("requestId")}
		p := g.recoveryPauses[k]
		if p == nil {
			return "", false
		}
		if !ok || p.target != root.Target || p.loader != root.Loader {
			return refusedPaused, true
		}
		req = &protect.RecoveryRequest{ID: k.request, URL: p.url, Stage: "request", Published: g.handed[k] != 0}
	}
	if !ok {
		return refusedErrorPage, true
	}
	if _, allowed := g.o.RecoveryCommand(root, req, c.method, encode(c.params)); !allowed {
		if answer {
			return refusedPaused, true
		}
		return refusedErrorPage, true
	}
	return "", true
}

func (g *guard) noteNetworkSettingLocked(k callKey, c *command) {
	switch {
	case c.method == "Fetch.enable" && c.session != "":
		if g.fetchSessions == nil {
			g.fetchSessions = map[string]bool{}
		}
		g.fetchSessions[c.session] = true
	case c.method == "Fetch.disable":
		delete(g.fetchSessions, c.session)
	}
	if !networkSettingMethods[c.method] || c.session == "" {
		return
	}
	if g.errorPageSessionLocked(c.session) {
		n := -1
		if c.method == "Network.emulateNetworkConditionsByRule" {
			rules, _ := c.params["matchedNetworkConditions"].([]any)
			n = len(rules)
		}
		if g.recoveryReplies == nil {
			g.recoveryReplies = map[callKey]int{}
		}
		g.recoveryReplies[k] = n
	}
	if g.netSettings == nil {
		g.netSettings = map[string]map[string]bool{}
	}
	if g.netSettings[c.session] == nil {
		g.netSettings[c.session] = map[string]bool{}
	}
	g.netSettings[c.session][c.method] = true
}

func recoveryReplyValid(n int, m *message) bool {
	if m.Error != nil {
		return true
	}
	r, ok := decodeObject(m.Result)
	if !ok {
		return false
	}
	if n < 0 {
		return len(r) == 0
	}
	ids, ok := r["ruleIds"].([]any)
	if len(r) != 1 || !ok || len(ids) != n {
		return false
	}
	for _, v := range ids {
		s, _ := v.(string)
		if len(s) != 32 {
			return false
		}
		if _, err := hex.DecodeString(s); err != nil {
			return false
		}
	}
	return true
}

func (g *guard) resetFrameSettingsLocked() [][]byte {
	if len(g.netSettings) == 0 {
		return nil
	}
	var send [][]byte
	for sid, methods := range g.netSettings {
		s := g.sessions[sid]
		if s == nil || g.gone[sid] {
			delete(g.netSettings, sid)
			continue
		}
		if !frameSettingsGuarded() || !g.framesProtectedLocked(s.target) {
			continue
		}
		names := make([]string, 0, len(methods))
		for m := range methods {
			names = append(names, m)
		}
		slices.Sort(names)
		for _, m := range names {
			msg, _ := g.newCallLocked(sid, m, networkSettingResets[m], false)
			send = append(send, msg)
		}
		delete(g.netSettings, sid)
		g.logf("cdp: reset network and cache settings on a page that now holds a protected frame target=%s session=%s", s.target, sid)
	}
	return send
}

func (g *guard) forgetRecoverySessionLocked(sid string) {
	delete(g.netSettings, sid)
	delete(g.fetchSessions, sid)
	for k := range g.recoveryPauses {
		if k.session == sid {
			delete(g.recoveryPauses, k)
		}
	}
	for k := range g.recoveryRequests {
		if k.session == sid {
			delete(g.recoveryRequests, k)
		}
	}
	for k := range g.recoveryNetworkPauses {
		if k.session == sid {
			delete(g.recoveryNetworkPauses, k)
		}
	}
	for k := range g.recoveryExempt {
		if k.session == sid {
			delete(g.recoveryExempt, k)
		}
	}
}

func (g *guard) exemptRecoveryLocked(sid, method, id string) {
	if g.recoveryExempt == nil {
		g.recoveryExempt = map[recoveryExempt]bool{}
	}
	g.recoveryExempt[recoveryExempt{sid, method, id}] = true
}

func (g *guard) takeRecoveryExemptLocked(sid, method, id string) bool {
	k := recoveryExempt{sid, method, id}
	if !g.recoveryExempt[k] {
		return false
	}
	delete(g.recoveryExempt, k)
	return true
}

func (g *guard) recoveryCandidateLocked(sid string) (protect.RecoveryRoot, bool) {
	if !recoveryPausesDelivered() || !g.fetchSessions[sid] {
		return protect.RecoveryRoot{}, false
	}
	return g.recoveryRootLocked(sid)
}

func (g *guard) holdRecoveryRequestLocked(m *message) (browserVerdict, bool) {
	if m.Method != recoveryRequestMethod {
		return browserVerdict{}, false
	}
	root, ok := g.recoveryCandidateLocked(m.SessionID)
	if !ok {
		return browserVerdict{}, false
	}
	p, ok := decodeObject(m.Params)
	if !ok {
		return browserVerdict{}, false
	}
	id, _ := p["requestId"].(string)
	req, _ := p["request"].(map[string]any)
	u, _ := req["url"].(string)
	method, _ := req["method"].(string)
	if id == "" || p["type"] != "Document" || p["frameId"] != root.Target || !httpURL(u) || g.o.Loaded(u) || protect.Unparseable(u) {
		return browserVerdict{}, false
	}
	g.noteSealedRequestLocked(m)
	minimal := map[string]any{}
	for _, key := range []string{"requestId", "frameId", "loaderId", "timestamp", "wallTime", "type"} {
		if v, ok := p[key]; ok {
			minimal[key] = v
		}
	}
	k := requestKey{m.SessionID, id}
	if pause := g.recoveryPausesByNetworkLocked(k); pause != nil && pause.url == u && pause.method == method {
		return browserVerdict{page: [][]byte{g.recoveryRequestNoticeLocked(m.SessionID, minimal, pause.request)}}, true
	}
	if len(g.recoveryRequests) >= maxRecoveryPauses {
		return browserVerdict{}, true
	}
	if g.recoveryRequests == nil {
		g.recoveryRequests = map[requestKey]*recoveryNetwork{}
	}
	g.recoveryRequests[k] = &recoveryNetwork{loader: root.Loader, url: u, method: method, minimal: minimal}
	return browserVerdict{}, true
}

func (g *guard) recoveryPausesByNetworkLocked(k requestKey) *recoveryPause {
	p := g.recoveryNetworkPauses[k]
	if p != nil {
		delete(g.recoveryNetworkPauses, k)
	}
	return p
}

func (g *guard) recoveryRequestNoticeLocked(sid string, minimal, request map[string]any) []byte {
	params := map[string]any{}
	for k, v := range minimal {
		params[k] = v
	}
	u, _ := request["url"].(string)
	params["documentURL"] = u
	params["request"] = request
	params["initiator"] = map[string]any{"type": "other"}
	id, _ := params["requestId"].(string)
	g.exemptRecoveryLocked(sid, recoveryRequestMethod, id)
	return encode(map[string]any{"method": recoveryRequestMethod, "params": params, "sessionId": sid})
}

func (g *guard) deliverRecoveryPauseLocked(m *message, p map[string]any, u string) (browserVerdict, bool) {
	root, ok := g.recoveryCandidateLocked(m.SessionID)
	if !ok || m.Method != recoveryPauseMethod {
		return browserVerdict{}, false
	}
	id, network := pausedIDs(m.Method, p)
	if id == "" || len(g.recoveryPauses) >= maxRecoveryPauses {
		return browserVerdict{}, false
	}
	params, ok := g.o.RecoveryPause(root, protect.RecoveryRequest{ID: id, URL: u, Stage: "request"}, m.Method, m.Params)
	if !ok {
		return browserVerdict{}, false
	}
	projected, ok := decodeObject(params)
	if !ok {
		return browserVerdict{}, false
	}
	request, _ := projected["request"].(map[string]any)
	method, _ := request["method"].(string)
	k := requestKey{m.SessionID, id}
	g.linkPauseLocked(m.SessionID, id, network)
	g.handOutLocked(k, u)
	if g.recoveryPauses == nil {
		g.recoveryPauses = map[requestKey]*recoveryPause{}
	}
	pause := &recoveryPause{target: root.Target, loader: root.Loader, url: u, method: method, request: request}
	g.recoveryPauses[k] = pause
	notice := encode(map[string]any{"method": m.Method, "params": projected, "sessionId": m.SessionID})
	var page [][]byte
	if network != "" {
		nk := requestKey{m.SessionID, network}
		if n := g.recoveryRequests[nk]; n != nil {
			delete(g.recoveryRequests, nk)
			if n.url == u && n.method == method && n.loader == root.Loader {
				page = append(page, g.recoveryRequestNoticeLocked(m.SessionID, n.minimal, request))
			}
		} else {
			if g.recoveryNetworkPauses == nil {
				g.recoveryNetworkPauses = map[requestKey]*recoveryPause{}
			}
			if len(g.recoveryNetworkPauses) < maxRecoveryPauses {
				g.recoveryNetworkPauses[nk] = pause
			}
		}
	}
	return browserVerdict{page: append(page, notice)}, true
}

func httpURL(u string) bool {
	s := protect.Scheme(u)
	return s == "http" || s == "https"
}

func (g *guard) recoveryNoticeExemptLocked(sid, method string, p map[string]any) bool {
	if method != recoveryRequestMethod {
		return false
	}
	id, _ := p["requestId"].(string)
	return g.takeRecoveryExemptLocked(sid, method, id)
}
