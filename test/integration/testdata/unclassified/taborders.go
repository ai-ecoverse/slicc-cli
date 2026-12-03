package cdp

import (
	"slices"
	"strings"
	"testing"

	"github.com/ai-ecoverse/slicc-cli/internal/link"
)

const orderTab = "ORDER-TAB"
const orderSession = "ORDER-TRANSPORT"

type tabOrderWire struct {
	*ucChrome
	mode, failed, nav string
	frame, info       map[string]any
	nt                *navTarget
	blockCall         int64
}

func newTabOrderWire(t *testing.T, mode string) *tabOrderWire {
	c := ucNew(t)
	c.page(ucOrdinary)
	w := &tabOrderWire{ucChrome: c, mode: mode, failed: ucSeven + "failed-document", nav: ucNav(ucPage), nt: c.g.navTargets[ucPage]}
	w.frame = ucFrame(ucPage, "", ucErrorDoc, "://", "")
	w.frame["loaderId"], w.frame["unreachableUrl"] = "FAIL", w.failed
	c.frames[ucPage] = w.frame
	w.info = map[string]any{"targetId": ucPage, "type": "page", "browserContextId": "CTX", "url": w.failed}
	w.emit(w.nav, "Page.frameStartedNavigating", map[string]any{"frameId": ucPage, "loaderId": "FAIL", "navigationType": "differentDocument", "url": w.failed})
	params := map[string]any{"requestId": "INTERCEPT", "frameId": ucPage, "resourceType": "Document", "request": map[string]any{"url": w.failed}}
	v := w.g.fromBrowser(ucEvent(w.nav, "Fetch.requestPaused", params))
	for _, msg := range v.send {
		id, m, s, _ := ucFields(msg)
		if m == "Fetch.failRequest" {
			switch mode {
			case "unconfirmed-block":
				w.feed(ucError(id, s))
				continue
			case "pending-block":
				w.blockCall = id
				continue
			}
		}
		w.outbound([][]byte{msg})
	}
	return w
}
func (w *tabOrderWire) emit(s, m string, p map[string]any) { w.feed(ucEvent(s, m, p)) }
func (w *tabOrderWire) commit(s string) {
	w.emit(s, "Page.frameNavigated", map[string]any{"frame": w.frame})
}
func (w *tabOrderWire) hint() { w.target(ucPage, "page", w.failed, nil) }
func (w *tabOrderWire) pending() {
	w.holdFrame[ucPage] = true
	w.g.beginConfirmLocked(w.nt)
	w.outbound(w.g.confirmTargetLocked(w.nt))
}
func (w *tabOrderWire) attachment(parent, child string, info map[string]any) browserVerdict {
	return w.g.fromBrowser(ucEvent(parent, "Target.attachedToTarget", map[string]any{"sessionId": child, "targetInfo": info, "waitingForDebugger": false}))
}
func (w *tabOrderWire) auto(v browserVerdict, on bool) int64 {
	w.t.Helper()
	if len(v.send) != 1 {
		w.t.Fatalf("missing private auto-attach phase: %d commands", len(v.send))
	}
	id, m, s, p := ucFields(v.send[0])
	if m != "Target.setAutoAttach" || s != orderSession || p["autoAttach"] != on {
		w.t.Fatalf("expected auto-attach %t, got %s", on, m)
	}
	return id
}
func (w *tabOrderWire) prove() {
	w.t.Helper()
	late := strings.HasPrefix(w.mode, "precommit")
	if late {
		w.holdFrame[ucPage] = true
		w.hint()
	} else {
		w.commit(w.nav)
		if !strings.HasPrefix(w.mode, "late-hint") {
			w.hint()
		}
	}
	tab := w.target(orderTab, "tab", w.failed, nil)
	enable := w.auto(w.attachment("", orderSession, tab), true)
	switch w.mode {
	case "dup-private-enable":
		w.commit(w.nav)
	case "late-hint":
		w.hint()
	}
	w.feed(ucReply(enable, orderSession, map[string]any{}))
	stop := w.auto(w.attachment(orderSession, "PRIVATE", w.info), false)
	if w.mode == "dup-client-stop" {
		w.commit(ucClient)
	}
	detach := func() { w.emit(orderSession, "Target.detachedFromTarget", map[string]any{"sessionId": "PRIVATE"}) }
	if w.mode != "stop-before-detached" {
		detach()
	}
	w.feed(ucReply(stop, orderSession, map[string]any{}))
	if w.mode == "stop-before-detached" {
		detach()
	}
	if late {
		if w.attachedSeen(orderSession) != "" || w.g.sessions[orderSession] != nil {
			w.t.Fatal("tab published before guard proof")
		}
		if w.mode == "precommit-revoked" {
			w.frame = ucFrame(ucPage, "", w.failed, ucSevenOrig, "")
		}
		w.commit(w.nav)
		w.releaseFrame(ucPage, w.frame)
		if w.mode == "precommit-revoked" {
			if w.attachedSeen(orderSession) != "" || w.g.sealedTabs[orderSession] != nil {
				w.t.Fatal("executing page acquired tab transport")
			}
			return
		}
	}
	if r := w.g.sealedTabs[orderSession]; r == nil || !r.live || w.attachedSeen(orderSession) == "" {
		w.t.Fatal("same sealed tab never delivered")
	}
}
func (w *tabOrderWire) request() *command {
	w.t.Helper()
	switch w.mode {
	case "dup-client-live":
		w.commit(ucClient)
	case "late-hint-live":
		w.hint()
	case "pending-command":
		w.pending()
	}
	cmd := w.command(orderSession, "Target.setAutoAttach", map[string]any{"autoAttach": true, "flatten": true, "waitForDebuggerOnStart": true, "filter": []any{map[string]any{}}})
	v := w.g.fromCommand(cmd, cmd.id, true)
	if w.mode == "pending-command" {
		if !ucOpen(v.wait) || v.forward != nil {
			w.t.Fatal("setup did not wait for fresh proof")
		}
		w.releaseFrame(ucPage, w.frame)
		if ucOpen(v.wait) {
			w.t.Fatal("fresh proof did not wake setup")
		}
		v = w.g.fromCommand(cmd, cmd.id, true)
	}
	if v.forward == nil {
		w.t.Fatal("verified stock setup refused")
	}
	return cmd
}
func (w *tabOrderWire) complete(cmd *command) {
	w.t.Helper()
	ack := func() {
		out := w.feed(ucReply(cmd.id, orderSession, map[string]any{}))
		if len(out) != 1 || !strings.Contains(out[0], `"result":{}`) {
			w.t.Fatal("missing checked Chrome acknowledgement")
		}
	}
	if w.mode == "pending-ack" {
		w.pending()
	}
	if w.mode != "child-before-ack" && w.mode != "ack-error" {
		ack()
	}
	if w.mode == "pending-ack" {
		w.releaseFrame(ucPage, w.frame)
	}
	held := w.mode == "pending-child" || w.mode == "failed-read" || w.mode == "expired" || w.mode == "detached" || w.mode == "ack-error" || w.mode == "child-pressure"
	if held {
		w.pending()
	}
	if w.mode == "replacement" {
		w.emit(w.nav, "Page.documentOpened", map[string]any{"frame": w.frame})
	}
	if w.mode == "other-loader" {
		w.frame["loaderId"] = "OTHER"
		w.commit(w.nav)
	}
	if w.mode == "context-flip" {
		w.target(ucPage, "page", w.failed, map[string]any{"browserContextId": "OTHER"})
		w.hint()
	}
	if w.mode == "child-pressure" {
		w.g.tryReserveBytes = func(int) *link.Reservation { return nil }
	}
	w.take(w.attachment(orderSession, "STOCK", w.info))
	if w.mode == "child-before-ack" {
		ack()
	}
	if held {
		if w.attachedSeen("STOCK") != "" || len(w.consoleEvent("STOCK")) != 0 {
			w.t.Fatal("published before fresh proof")
		}
		switch w.mode {
		case "failed-read":
			w.frameErr[ucPage] = true
		case "expired":
			r := w.g.sealedTabs[orderSession]
			if r == nil || r.gate == nil {
				w.t.Fatal("missing bounded hold")
			}
			w.g.expireTabGate(r, r.gate)
		case "detached":
			r := w.g.sealedTabs[orderSession]
			if r == nil || r.retained == nil || r.retained.sid != "STOCK" {
				w.t.Fatal("Chrome detach did not race a retained child")
			}
			w.emit(orderSession, "Target.detachedFromTarget", map[string]any{"sessionId": "STOCK"})
			if r.retained != nil || !w.g.gone["STOCK"] || w.g.hidden["STOCK"] {
				w.t.Error("Chrome detach did not immediately retire the retained child")
			}
		case "ack-error":
			w.feed(ucError(cmd.id, orderSession))
		}
		w.releaseFrame(ucPage, w.frame)
	}
	seen := w.attachedSeen("STOCK")
	switch w.mode {
	case "failed-read", "expired", "detached", "replacement", "other-loader", "context-flip", "ack-error", "child-pressure":
		w.requireCut("STOCK")
	default:
		if seen == "" || strings.Contains(seen, "failed-document") || w.g.sessions["STOCK"] == nil {
			w.t.Fatal("stock page attachment lost or not redacted")
		}
		w.refused("STOCK", "Runtime.evaluate", refusedErrorPage)
	}
}
func (w *tabOrderWire) requireCut(sid string) {
	w.t.Helper()
	if w.attachedSeen(sid) != "" || w.g.sessions[sid] != nil {
		w.t.Error("cut session was published")
	}
	if !w.g.gone[sid] && !slices.Contains(w.detached, sid) {
		w.t.Error("cut session was neither detached nor gone")
	}
	if out := w.consoleEvent(sid); len(out) != 0 {
		w.t.Error("cut session forwarded a console event")
	}
}

func (w *tabOrderWire) rejectEarly() {
	w.t.Helper()
	g := w.g
	w.holdFrame[ucPage] = true
	w.hint()
	tab := w.target(orderTab, "tab", w.failed, nil)
	parent := ""
	switch w.mode {
	case "lost":
		g.lost = true
	case "explicit":
		g.explicit[orderTab] = 1
	case "nonroot":
		parent = ucClient
	case "gone":
		g.goneLocked(orderSession)
	case "ambiguous":
		other := "OTHER"
		w.target(other, "page", ucOrdinary, nil)
		w.attach("OTHER-CLIENT", other, "")
		f := ucFrame(other, "", ucErrorDoc, "://", "")
		f["unreachableUrl"] = w.failed
		w.frames[other] = f
		w.emit(ucNav(other), "Page.frameNavigated", map[string]any{"frame": f})
		w.target(other, "page", w.failed, nil)
	case "no-context":
		tab["browserContextId"] = ""
	}
	v := w.attachment(parent, orderSession, tab)
	if r := g.sealedTabs[orderSession]; r != nil || v.forward != nil || len(v.page) != 0 {
		w.t.Fatal("unproven tab escaped or probed")
	}
	if w.mode == "pending-block" {
		w.take(v)
		if w.blockCall == 0 || w.nt.blockConfirmed || w.nt.blockedHistoryURL != w.failed {
			w.t.Fatal("expected a still-pending block for this destination")
		}
		w.requireCut(orderSession)
		w.feed(ucReply(w.blockCall, w.nav, map[string]any{}))
		w.commit(w.nav)
		w.releaseFrame(ucPage, w.frame)
		if !w.nt.blockConfirmed || w.g.sealedTabs[orderSession] != nil {
			w.t.Fatal("late acknowledgement did not settle independently of the refused tab")
		}
		w.requireCut(orderSession)
	}
}
func TestTabOrderPrivateWitness(t *testing.T) {
	w := newTabOrderWire(t, "client-only")
	w.nt.loaderID = "FAIL"
	clear(w.nt.loading)
	w.nt.navigationURL = ""
	w.holdFrame[ucPage] = true
	w.commit(ucClient)
	tab := w.target(orderTab, "tab", w.failed, nil)
	if w.g.sealedTabPageLocked(w.g.targets[ucPage], w.g.targets[orderTab]) {
		t.Fatal("client-only commit authorized a stock transport")
	}
	e := w.auto(w.attachment("", orderSession, tab), true)
	w.feed(ucReply(e, orderSession, map[string]any{}))
	s := w.auto(w.attachment(orderSession, "PRIVATE", w.info), false)
	w.feed(ucReply(s, orderSession, map[string]any{}))
	if w.attachedSeen(orderSession) != "" {
		t.Fatal("child and setup ACK without private frame witness published tab")
	}
	w.commit(w.nav)
	if w.heldFrame[ucPage] != nil {
		w.releaseFrame(ucPage, w.frame)
	}
	if w.attachedSeen(orderSession) == "" {
		t.Fatal("matching private commit did not release tab")
	}
}

func TestTabOrderReject(t *testing.T) {
	for _, mode := range []string{"lost", "explicit", "nonroot", "gone", "ambiguous", "no-context", "unconfirmed-block", "pending-block"} {
		t.Run(mode, func(t *testing.T) { newTabOrderWire(t, mode).rejectEarly() })
	}
}
func TestTabOrderRetained(t *testing.T) {
	for _, mode := range []string{"limit", "over-limit", "parent-detach", "stale-timer"} {
		t.Run(mode, func(t *testing.T) {
			w := newTabOrderWire(t, mode)
			w.prove()
			cmd := w.request()
			w.feed(ucReply(cmd.id, orderSession, map[string]any{}))
			r := w.g.sealedTabs[orderSession]
			w.pending()
			if mode == "stale-timer" {
				retry := w.command(orderSession, "Runtime.runIfWaitingForDebugger", nil)
				v := w.g.fromCommand(retry, retry.id, true)
				if !ucOpen(v.wait) {
					t.Fatal("no first confirmation gate")
				}
				w.releaseFrame(ucPage, w.frame)
				if ucOpen(v.wait) {
					t.Fatal("verified document did not close first gate")
				}
				w.pending()
				second := w.g.fromCommand(retry, retry.id, true)
				if !ucOpen(second.wait) || second.wait == v.wait {
					t.Fatal("no independent second gate")
				}
				w.g.expireTabGate(r, v.wait)
				if w.g.sealedTabs[orderSession] != r || !ucOpen(second.wait) {
					t.Fatal("stale timer cut the current tab or gate")
				}
			}
			if mode == "over-limit" || mode == "limit" {
				n := 64 << 10
				if mode == "over-limit" {
					n++
				}
				w.info["title"] = ""
				p := map[string]any{"sessionId": "STOCK", "targetInfo": w.info, "waitingForDebugger": false}
				w.info["title"] = strings.Repeat("x", n-len(ucEvent(orderSession, "Target.attachedToTarget", p)))
				raw := ucEvent(orderSession, "Target.attachedToTarget", p)
				if len(raw) != n {
					t.Fatal("wrong wire length")
				}
				w.feed(raw)
			} else {
				w.take(w.attachment(orderSession, "STOCK", w.info))
			}
			if mode == "over-limit" {
				if r.retained != nil {
					t.Error("retained more than 64 KiB")
				}
				w.requireCut("STOCK")
			} else if r.retained == nil || r.retained.sid != "STOCK" || len(w.consoleEvent("STOCK")) != 0 {
				t.Fatal("child not held privately")
			}
			if mode == "parent-detach" {
				w.emit("", "Target.detachedFromTarget", map[string]any{"sessionId": orderSession})
				if r.retained != nil || w.g.hidden["STOCK"] || w.g.hiddenOwner["STOCK"] != "" {
					t.Error("forgetting the tab left its private child held")
				}
				w.requireCut("STOCK")
			}
			w.releaseFrame(ucPage, w.frame)
			if mode == "parent-detach" || mode == "over-limit" {
				w.requireCut("STOCK")
				return
			}
			if w.attachedSeen("STOCK") == "" || w.g.sessions["STOCK"] == nil {
				t.Fatal("verified child was not delivered")
			}
			w.refused("STOCK", "Runtime.evaluate", refusedErrorPage)
		})
	}
}

func TestTabOrderHandshake(t *testing.T) {
	for _, mode := range []string{"ordered", "precommit", "late-hint", "dup-private-enable", "dup-client-stop", "dup-client-live", "late-hint-live", "pending-command", "pending-child", "pending-ack", "child-before-ack", "stop-before-detached", "replacement", "other-loader", "failed-read", "expired", "detached", "ack-error", "context-flip", "precommit-revoked", "child-pressure"} {
		t.Run(mode, func(t *testing.T) {
			w := newTabOrderWire(t, mode)
			w.prove()
			if mode != "precommit-revoked" {
				w.complete(w.request())
			}
		})
	}
}
