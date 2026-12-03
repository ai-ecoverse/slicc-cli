package cdp

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
)

var traceSeq atomic.Uint64

func traceID(s string) string {
	if len(s) != 32 {
		return "-"
	}
	for _, c := range s {
		if !strings.ContainsRune("0123456789abcdefABCDEF", c) {
			return "-"
		}
	}
	return s
}
func traceURL(s string) string {
	switch {
	case s == "":
		return "empty"
	case strings.Contains(s, "/sealed-attach/"):
		return "failed-fixture"
	case strings.Contains(s, "/blank?burst="):
		return "burst-recovery"
	case strings.Contains(s, "/blank?stock="):
		return "stock-recovery"
	case strings.HasPrefix(s, "chrome-error:"):
		return "error"
	case strings.HasPrefix(s, "about:"):
		return "about"
	case strings.HasPrefix(s, "data:"):
		return "data"
	case strings.Contains(s, "ordinary.guard.test"):
		return "ordinary"
	}
	return "other"
}
func traceMethod(m string) bool {
	switch m {
	case "Target.setDiscoverTargets", "Target.setAutoAttach", "Target.attachToTarget", "Target.detachFromTarget", "Target.attachedToTarget", "Target.detachedFromTarget", "Target.targetInfoChanged", "Target.targetCreated", "Target.getTargets", "Runtime.runIfWaitingForDebugger", "Runtime.enable", "Log.enable", "CSS.enable", "DOM.enable", "Audits.enable", "Page.navigate", "Page.frameStartedNavigating", "Page.frameNavigated", "Page.documentOpened", "Page.frameStoppedLoading", "Runtime.executionContextCreated", "Runtime.executionContextDestroyed", "Runtime.executionContextsCleared", "DOM.documentUpdated", "CSS.styleSheetAdded", "Log.entryAdded", "Audits.issueAdded", "Network.requestWillBeSent":
		return true
	}
	return false
}
func (g *guard) traceStateLocked(id, sid string) string {
	t := g.targets[id]
	if t == nil {
		return "no-target"
	}
	s := g.sessions[sid]
	eventLoader := ""
	if s != nil {
		eventLoader = s.eventLoader
	}
	nt := g.navTargets[id]
	if nt == nil {
		return fmt.Sprintf("type=%s url=%s protected=%t no-nav", t.typ, traceURL(t.url), t.protected)
	}
	return fmt.Sprintf("type=%s hint=%s doc=%s next=%s error=%s blocked=%s ack=%t sealed=%t locked=%t failed=%t done=%t loading=%d unsure=%t navGen=%d commits=%d revision=%d guardLoader=%s clientLoader=%s defaultLoader=%s haveUnique=%t stamp=%t verified=%t unconfirmed=%t protected=%t frameLock=%t rolePrivate=%t refused=%t", t.typ, traceURL(t.url), traceURL(nt.documentURL), traceURL(nt.navigationURL), traceURL(nt.errorURL), traceURL(nt.blockedHistoryURL), nt.blockConfirmed, nt.blockedSealed, nt.historyLocked, nt.failed, nt.done, len(nt.loading), nt.unsure, nt.navGen, nt.commits, t.documentRevision, traceID(nt.loaderID), traceID(eventLoader), traceID(nt.defaultLoader), nt.defaultUnique != "", t.ordinaryDocument.current(nt), g.verifiedOwnOrdinaryLocked(t), g.targetUnconfirmedLocked(id), t.protected, g.framesProtectedLocked(id), nt.session == sid, g.sessionRefusedLocked(sid))
}
func (g *guard) traceAndRelease(m *message, v *browserVerdict) func() {
	trace := g.traceInputLocked(m)
	return func() { v.releases = g.takeReleasesLocked(); trace(v) }
}

func (g *guard) traceInputLocked(m *message) func(*browserVerdict) {
	noop := func(*browserVerdict) {}
	if m.ID != nil || !traceMethod(m.Method) || g.traceNumber == 0 && !bytes.Contains(m.Params, []byte("/sealed-attach/")) {
		return noop
	}
	var p struct {
		URL, SessionID, FrameID, LoaderID string
		TargetInfo                        targetInfo
		Frame                             confirmFrame
		Request                           struct{ URL string }
		Context                           execContext
	}
	if json.Unmarshal(m.Params, &p) != nil {
		return noop
	}
	t := g.sessionTargetLocked(m.SessionID)
	id := ""
	if t != nil {
		id = t.id
	}
	if nt := g.navSessions[m.SessionID]; nt != nil {
		id = nt.target
	}
	if p.TargetInfo.TargetID != "" {
		id = p.TargetInfo.TargetID
	}
	if id == "" {
		id = p.Frame.ID
	}
	if g.traceNumber == 0 {
		if !strings.Contains(p.URL, "/sealed-attach/") && !strings.Contains(p.Frame.UnreachableURL, "/sealed-attach/") && !strings.Contains(p.TargetInfo.URL, "/sealed-attach/") && !strings.Contains(p.Request.URL, "/sealed-attach/") {
			return noop
		}
		g.traceNumber = traceSeq.Add(1)
		g.traceWanted = id
	}
	before := g.traceStateLocked(id, m.SessionID)
	pending := len(g.recoverySignals)
	return func(v *browserVerdict) {
		send := make([]string, 0, len(v.send))
		for _, raw := range v.send {
			var cmd struct{ Method string }
			_ = json.Unmarshal(raw, &cmd)
			send = append(send, cmd.Method)
		}
		g.logf("TRACE guard=%d seq=%d watched=%s id=%s sid=%s childSid=%s method=%s url=%s infoURL=%s frame=%s loader=%s default=%t unique=%t before=[%s] after=[%s] forward=%t page=%d held=%d->%d send=%v", g.traceNumber, g.docIdentitySeq, traceID(g.traceWanted), traceID(id), traceID(m.SessionID), traceID(p.SessionID), m.Method, traceURL(p.URL), traceURL(p.TargetInfo.URL), traceURL(p.Frame.URL), traceID(p.Frame.LoaderID), p.Context.AuxData.IsDefault, p.Context.UniqueID != "", before, g.traceStateLocked(id, m.SessionID), v.forward != nil, len(v.page), pending, len(g.recoverySignals), send)
	}
}
func (g *guard) traceCommandLocked(c *command, v *pageVerdict) {
	if g.traceNumber == 0 || !traceMethod(c.method) {
		return
	}
	g.logf("TRACE guard=%d cmd=%s sid=%s id=%s forward=%t reply=%t wait=%t", g.traceNumber, c.method, traceID(c.session), traceID(c.str("targetId")), v.forward != nil, v.reply != nil, v.wait != nil)
}
