package cdp

import (
	"strings"
	"testing"

	"github.com/ai-ecoverse/slicc-cli/internal/protect"
)

func workerHoldGuard(t *testing.T) *guard {
	t.Helper()
	o, err := protect.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	return newGuard(o, nil)
}

func TestWorkerHoldNullOriginDoesNotOverwriteFrame(t *testing.T) {
	g := workerHoldGuard(t)
	g.noteChildFrameLocked("FRAME", "https://ordinary.test/")
	g.noteChildFrameLocked("FRAME", "null")
	if got := g.childFrames["FRAME"]; got != "https://ordinary.test/" {
		t.Fatalf("sandboxed null origin overwrote the frame map: %q", got)
	}
}

func TestWorkerHoldPrunesGoneFrames(t *testing.T) {
	g := workerHoldGuard(t)
	g.noteChildFrameLocked("FRAME", "https://ordinary.test/")
	g.forgetChildFrameLocked("FRAME")
	if _, ok := g.childFrames["FRAME"]; ok {
		t.Fatal("gone frame stayed in the origin map")
	}
}

func TestWorkerHoldDataWorkerFromOrdinarySubFrame(t *testing.T) {
	g := workerHoldGuard(t)
	g.targets["PAGE"] = &target{id: "PAGE", typ: "page", url: "https://ordinary.test/"}
	g.noteChildFrameLocked("FRAME", "https://ordinary.test/embed")
	w := &target{id: "W", typ: "worker", url: "data:text/javascript,1", parentFrame: "FRAME"}
	g.targets["W"] = w
	w.protected = g.decide(w, false)
	if w.protected || g.workerFromProtectedCreatorLocked(w) {
		t.Fatal("data: worker from an ordinary sub-frame was protected")
	}
	if g.workerConcealedLocked("W") || g.targetReasonLocked("W") != "" {
		t.Fatal("data: worker from an ordinary sub-frame was hidden")
	}
}

func TestWorkerHoldDataWorkerFromProtectedSubFrame(t *testing.T) {
	g := workerHoldGuard(t)
	g.noteChildFrameLocked("FRAME", "https://seven.sliccy.ai/embed")
	w := &target{id: "W", typ: "worker", url: "data:text/javascript,1", parentFrame: "FRAME"}
	g.targets["W"] = w
	w.protected = g.decide(w, false)
	if !w.protected {
		t.Fatal("data: worker from a protected sub-frame was not protected")
	}
}

func TestWorkerHoldAttachOrdinaryUnshownByID(t *testing.T) {
	g := workerHoldGuard(t)
	g.targets["W"] = &target{id: "W", typ: "worker", url: "https://ordinary.test/worker.js", shown: false}
	if g.targetReasonLocked("W") != "" {
		t.Fatalf("ordinary unshown worker refused by id: %q", g.targetReasonLocked("W"))
	}
	if g.workerConcealedLocked("W") || g.protectedWorkerIDLocked("W") {
		t.Fatal("ordinary worker was concealed")
	}
	send, hide := g.applyResultKindLocked(kindAttach, "W", "", map[string]any{"sessionId": "S-W"})
	if hide {
		t.Fatalf("attach of ordinary unshown worker was hidden: send=%d", len(send))
	}
	if !g.targets["W"].shown {
		t.Fatal("attach by id did not mark the ordinary worker shown")
	}
}

func TestWorkerHoldAttachUnresolvedStillRefused(t *testing.T) {
	g := workerHoldGuard(t)
	g.targets["W"] = &target{id: "W", typ: "worker", url: "", parentFrame: "FRAME-unknown", shown: false}
	if reason := g.targetReasonLocked("W"); reason == "" {
		t.Fatal("unresolved worker was attachable by id")
	}
	_, hide := g.applyResultKindLocked(kindAttach, "W", "", map[string]any{"sessionId": "S-W"})
	if !hide {
		t.Fatal("attach of an unresolved worker was admitted")
	}
	if strings.Contains(g.targets["W"].url, "ordinary") {
		t.Fatal("unexpected")
	}
}

func TestWorkerHoldStickyProtectedAfterCreatorNavigatesAway(t *testing.T) {
	g := workerHoldGuard(t)
	g.noteChildFrameLocked("FRAME", "https://seven.sliccy.ai/embed")
	w := &target{id: "W", typ: "worker", url: "data:text/javascript,1", parentFrame: "FRAME", shown: false}
	g.targets["W"] = w
	w.protected = g.decide(w, false)
	if !w.protected {
		t.Fatal("worker was not protected from its creator")
	}
	_ = g.noteChildFrameLocked("FRAME", "https://ordinary.test/embed")
	if !w.protected {
		t.Fatal("redecide cleared a sticky protected worker after its creator navigated away")
	}
	if g.targetReasonLocked("W") == "" {
		t.Fatal("sticky protected worker became attachable after its creator navigated away")
	}
	if !g.protectedWorkerIDLocked("W") {
		t.Fatal("sticky protected worker became listable after its creator navigated away")
	}
	info := targetInfo{TargetID: "W", Type: "worker", URL: w.url, ParentFrameID: "FRAME"}
	if !g.protectedWorkerLocked(info) {
		t.Fatal("sticky protected worker was not filtered from listings")
	}
}

func TestWorkerHoldUnknownParentFrameStaysHeld(t *testing.T) {
	g := workerHoldGuard(t)
	g.targets["OPENER"] = &target{id: "OPENER", typ: "page", url: "https://ordinary.test/"}
	w := &target{id: "W", typ: "worker", url: "https://ordinary.test/worker.js", opener: "OPENER", parentFrame: "FRAME-unknown", shown: false}
	g.targets["W"] = w
	w.protected = g.decide(w, false)
	if w.protected {
		t.Fatal("worker with an ordinary opener was protected before its parentFrame was known")
	}
	if !g.workerUnresolvedLocked(w) {
		t.Fatal("unknown parentFrame did not keep the worker held")
	}
	if reason := g.targetReasonLocked("W"); reason == "" {
		t.Fatal("worker with an unknown parentFrame was attachable by id")
	}
	_, hide := g.applyResultKindLocked(kindAttach, "W", "", map[string]any{"sessionId": "S-W"})
	if !hide {
		t.Fatal("attach of a worker with an unknown parentFrame was admitted")
	}
}

func TestWorkerHoldDataWorkerOrdinaryOpenerStaleFrame(t *testing.T) {
	g := workerHoldGuard(t)
	g.targets["PAGE"] = &target{id: "PAGE", typ: "page", url: "https://ordinary.test/"}
	w := &target{id: "W", typ: "worker", url: "data:text/javascript,1", opener: "PAGE", openerFrame: "FRAME-stale"}
	g.targets["W"] = w
	w.protected = g.decide(w, false)
	if !g.workerConcealedLocked("W") || g.targetReasonLocked("W") == "" {
		t.Fatal("data: worker with an unknown openerFrame was shown before the frame was known")
	}
	_ = g.noteChildFrameLocked("FRAME-stale", "https://seven.sliccy.ai/embed")
	if !w.protected || g.targetReasonLocked("W") == "" {
		t.Fatal("data: worker was not protected once its openerFrame was known protected")
	}
}

func TestWorkerHoldDataWorkerOrdinaryOpenerOpaqueFrame(t *testing.T) {
	g := workerHoldGuard(t)
	g.targets["PAGE"] = &target{id: "PAGE", typ: "page", url: "https://ordinary.test/"}
	g.targets["FRAME"] = &target{id: "FRAME", typ: "iframe", url: "://"}
	w := &target{id: "W", typ: "worker", url: "data:text/javascript,1", opener: "PAGE", openerFrame: "FRAME"}
	g.targets["W"] = w
	w.protected = g.decide(w, false)
	if w.protected {
		t.Fatal("an unparseable openerFrame origin counted as protection")
	}
	if g.workerConcealedLocked("W") || g.targetReasonLocked("W") != "" {
		t.Fatal("data: worker with an ordinary opener and an unparseable openerFrame was hidden")
	}
}

func whEvent(session, method string, params map[string]any) []byte {
	m := map[string]any{"method": method, "params": params}
	if session != "" {
		m["sessionId"] = session
	}
	return encode(m)
}

func whFeed(g *guard, raw []byte) string {
	v := g.fromBrowser(raw)
	var out []string
	if v.forward != nil {
		out = append(out, string(g.scrub(v.forward)))
	}
	for _, p := range v.page {
		out = append(out, string(g.scrub(p)))
	}
	return strings.Join(out, "\n")
}

func whFrame(g *guard, id, parent, url, origin string) {
	f := map[string]any{"id": id, "loaderId": "L-" + id, "url": url, "securityOrigin": origin}
	if parent != "" {
		f["parentId"] = parent
		whFeed(g, whEvent("S-P", "Page.frameAttached", map[string]any{"frameId": id, "parentFrameId": parent}))
	}
	whFeed(g, whEvent("S-P", "Page.frameNavigated", map[string]any{"frame": f}))
}

func whPage(t *testing.T) *guard {
	t.Helper()
	g := workerHoldGuard(t)
	page := map[string]any{"targetId": "P", "type": "page", "url": "https://ordinary.test/", "browserContextId": "CTX"}
	if out := whFeed(g, whEvent("", "Target.attachedToTarget", map[string]any{"sessionId": "S-P", "waitingForDebugger": false, "targetInfo": page})); !strings.Contains(out, `"S-P"`) {
		t.Fatalf("ordinary page was not attached: %s", out)
	}
	whFrame(g, "ROOT", "", "https://ordinary.test/", "https://ordinary.test")
	return g
}

func whWorker(g *guard, id, url, frame string) string {
	info := map[string]any{"targetId": id, "type": "worker", "url": url, "openerFrameId": frame, "parentFrameId": frame}
	return whFeed(g, whEvent("S-P", "Target.attachedToTarget", map[string]any{"sessionId": "S-" + id, "waitingForDebugger": true, "targetInfo": info}))
}

func whDelivered(t *testing.T, g *guard, id, out string) {
	t.Helper()
	if !strings.Contains(out, `"sessionId":"S-`+id+`"`) {
		t.Fatalf("worker %s was not delivered: %q", id, out)
	}
	if g.targets[id].protected || g.workerConcealedLocked(id) || g.targetReasonLocked(id) != "" {
		t.Fatalf("delivered worker %s is still hidden", id)
	}
}

func whHidden(t *testing.T, g *guard, id, out string) {
	t.Helper()
	if strings.Contains(out, `"S-`+id+`"`) {
		t.Fatalf("worker %s reached the client: %q", id, out)
	}
	if !g.targets[id].protected || g.targetReasonLocked(id) == "" || !g.protectedWorkerIDLocked(id) {
		t.Fatalf("worker %s is not protected", id)
	}
}

func TestWorkerHoldSandboxedSrcdocWorkerDelivered(t *testing.T) {
	g := whPage(t)
	whFrame(g, "BOX", "ROOT", "about:srcdoc", "null")
	whDelivered(t, g, "W", whWorker(g, "W", "https://ordinary.test/worker.mjs", "BOX"))
	whDelivered(t, g, "W-data", whWorker(g, "W-data", "data:text/javascript,1", "BOX"))
}

func TestWorkerHoldDataWorkerFromOrdinarySubFrameDelivered(t *testing.T) {
	g := whPage(t)
	whFrame(g, "PLAIN", "ROOT", "https://ordinary.test/frame", "https://ordinary.test")
	whDelivered(t, g, "W", whWorker(g, "W", "data:text/javascript,1", "PLAIN"))
}

func TestWorkerHoldOpaqueFrameUnknownAncestryDelivered(t *testing.T) {
	g := whPage(t)
	whFrame(g, "BOX", "UNSEEN", "about:srcdoc", "://")
	whDelivered(t, g, "W", whWorker(g, "W", "data:text/javascript,1", "BOX"))
}

func TestWorkerHoldOpaqueFrameUnderProtectedFrameHidden(t *testing.T) {
	g := whPage(t)
	whFrame(g, "SEVEN", "ROOT", "https://seven.sliccy.ai/embed", "https://seven.sliccy.ai")
	whFrame(g, "BOX", "SEVEN", "about:srcdoc", "null")
	whHidden(t, g, "W", whWorker(g, "W", "https://ordinary.test/worker.mjs", "BOX"))
	whHidden(t, g, "W-data", whWorker(g, "W-data", "data:text/javascript,1", "BOX"))
	whFeed(g, whEvent("S-P", "Page.frameDetached", map[string]any{"frameId": "SEVEN", "reason": "remove"}))
	whFeed(g, whEvent("S-P", "Page.frameDetached", map[string]any{"frameId": "BOX", "reason": "remove"}))
	whHidden(t, g, "W", "")
	whHidden(t, g, "W-data", "")
}

func TestWorkerHoldOpaqueFrameAncestorLearnedLater(t *testing.T) {
	g := whPage(t)
	whFrame(g, "BOX", "LATER", "about:srcdoc", "null")
	whDelivered(t, g, "W", whWorker(g, "W", "data:text/javascript,1", "BOX"))
	whFrame(g, "LATER", "ROOT", "https://seven.sliccy.ai/embed", "https://seven.sliccy.ai")
	if !g.targets["W"].protected || g.targetReasonLocked("W") == "" {
		t.Fatal("worker stayed ordinary after an ancestor of its creator was known protected")
	}
}
