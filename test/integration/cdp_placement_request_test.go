package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	capcdp "github.com/ai-ecoverse/slicc-cli/internal/caps/cdp"
	"github.com/ai-ecoverse/slicc-cli/internal/link"
	"github.com/ai-ecoverse/slicc-cli/test/integration/testdata/stage1"
)

type plPaused struct {
	frame   plFrame
	request string
	url     string
}

func plPausedOf(t *testing.T, f plFrame) plPaused {
	t.Helper()
	var m struct {
		Params struct {
			RequestID string `json:"requestId"`
			Request   struct {
				URL string `json:"url"`
			} `json:"request"`
			ResponseStatusCode *int `json:"responseStatusCode"`
		} `json:"params"`
	}
	if err := json.Unmarshal(f.data, &m); err != nil || m.Params.RequestID == "" {
		t.Fatalf("Fetch.requestPaused %s: %v", plHeadOf(f.data), err)
	}
	if m.Params.ResponseStatusCode != nil {
		t.Fatalf("a response-stage pause where a request-stage one was asked for: %v", f)
	}
	return plPaused{frame: f, request: m.Params.RequestID, url: m.Params.Request.URL}
}

func plStartFetch(t *testing.T, p *plStream, client, url string) {
	t.Helper()
	expr := `(() => { globalThis.plFetch = globalThis.plFetch || {}; const u = ` + jsArgs(url) + `; globalThis.plFetch[u] = 'pending'; fetch(u).then(() => { globalThis.plFetch[u] = 'done'; }, () => { globalThis.plFetch[u] = 'failed'; }); return true; })()`
	p.send(client, "Runtime.evaluate", map[string]any{"expression": expr, "returnByValue": true})
}

func plFetchState(t *testing.T, p *plStream, client, url string) string {
	t.Helper()
	var out struct {
		Result struct {
			Value string `json:"value"`
		} `json:"result"`
	}
	p.result(client, "Runtime.evaluate", map[string]any{"expression": `(globalThis.plFetch || {})[` + jsArgs(url) + `] || 'none'`, "returnByValue": true}, &out)
	return out.Result.Value
}

func plAwaitPaused(t *testing.T, p *plStream, client, url string, after uint64) plPaused {
	t.Helper()
	f := p.await("Fetch.requestPaused "+url, 20*time.Second, func(f plFrame) bool {
		return f.method == "Fetch.requestPaused" && f.session == client && f.seq > after && bytes.Contains(f.data, []byte(jsonEscapedPath(url)))
	})
	return plPausedOf(t, f)
}

func jsonEscapedPath(url string) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(url)
	return strings.Trim(strings.TrimSpace(b.String()), `"`)
}

func plAnswerPause(t *testing.T, p *plStream, client string, e plPaused) {
	t.Helper()
	if state := plFetchState(t, p, client, e.url); state != "pending" {
		t.Fatalf("the paused request was settled before its owner answered it: %s", state)
	}
	p.result(client, "Fetch.continueRequest", map[string]any{"requestId": e.request}, nil)
	deadline := time.Now().Add(15 * time.Second)
	for plFetchState(t, p, client, e.url) != "done" {
		if time.Now().After(deadline) {
			t.Fatal("the continued request never finished")
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func plBarriersBetween(frames []plFrame, lo, hi uint64) []plFrame {
	var out []plFrame
	for _, f := range frames {
		if f.kind == plBarrier && f.seq > lo && f.seq < hi {
			out = append(out, f)
		}
	}
	return out
}

func TestCDPPlacementRequestStage(t *testing.T) {
	e := newPlEnv(t, "seven")
	p := e.open(1)
	if !p.placed {
		t.Fatalf("placement not honoured: %s", p.s.OpenedPayload())
	}
	_, client, private := e.page(p, e.ordinary+"/host")
	p.result(client, "Fetch.enable", map[string]any{"patterns": []any{map[string]any{"urlPattern": "*/fetched*", "requestStage": "Request"}}}, nil)
	time.Sleep(2500 * time.Millisecond)
	t.Run("request-stage-positive", func(t *testing.T) {
		p.t = t
		order := []string{"tree", "DOM", "W0", "E", "W1"}
		got := plProofAttempts(t, "request-stage-positive", p, order, func(n int) (map[string]plFrame, func(), error) {
			tree := p.call(private, "Page.getFrameTree", map[string]any{})
			doc := p.call(private, "DOM.getDocument", map[string]any{"depth": -1, "pierce": true})
			w0 := p.call(private, "Page.getFrameTree", map[string]any{})
			url := fmt.Sprintf("%s/fetched?attempt=%d", e.ordinary, n)
			plStartFetch(t, p, client, url)
			ev := plAwaitPaused(t, p, client, url, w0.seq)
			w1 := p.call(private, "Page.getFrameTree", map[string]any{})
			named := map[string]plFrame{"tree": tree, "DOM": doc, "W0": w0, "E": ev.frame, "W1": w1}
			return named, func() { plAnswerPause(t, p, client, ev) }, nil
		})
		if got["E"].method != "Fetch.requestPaused" || got["E"].session != client {
			t.Fatalf("E %v", got["E"])
		}
		if err := plStreamValid(p.nonce, p.snapshot()); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("request-stage-across-change", func(t *testing.T) {
		p.t = t
		full := []plFrame{p.call(private, "Page.getFrameTree", map[string]any{}), p.call(private, "DOM.getDocument", map[string]any{"depth": -1, "pierce": true})}
		w0 := p.call(private, "Page.getFrameTree", map[string]any{})
		url := e.ordinary + "/fetched?across=1"
		plStartFetch(t, p, client, url)
		ev := plAwaitPaused(t, p, client, url, w0.seq)
		p.send(client, "Runtime.evaluate", map[string]any{"expression": `(() => { const f = document.createElement('iframe'); f.src = '/child?n=across'; document.body.appendChild(f); return true; })()`})
		nav := p.await("child frameNavigated", 20*time.Second, func(f plFrame) bool {
			return f.method == "Page.frameNavigated" && f.session == client && f.seq > ev.frame.seq && bytes.Contains(f.data, []byte("n=across"))
		})
		w1 := p.call(private, "Page.getFrameTree", map[string]any{})
		frames := p.snapshot()
		between := plBarriersBetween(frames, w0.seq, w1.seq)
		err := plFence(p.nonce, frames, w0, ev.frame, w1)
		t.Logf("ci-receipt request-stage-across-change full=%v W0=%v E=%v child=%v W1=%v barriers=%v fence=%v", full[0], w0, ev.frame, nav, w1, between, err)
		if len(between) == 0 || w1.gen <= ev.frame.gen {
			t.Fatal("the child iframe left no barrier between W0 and W1")
		}
		if err == nil {
			t.Fatal("W1 validated E across a placement change")
		}
		plAnswerPause(t, p, client, ev)
		if err := plStreamValid(p.nonce, p.snapshot()); err != nil {
			t.Fatal(err)
		}
	})
}

type plFake struct {
	browser *stage1.Browser
	stream  *plStream
}

func newPlFake(t *testing.T) *plFake {
	t.Helper()
	browser := stage1.NewBrowser(t)
	registry := capcdp.NewRegistry(t.Logf)
	const seven = "https://seven.placement.test"
	if err := registry.Protect([]string{seven}); err != nil {
		t.Fatal(err)
	}
	registry.PeerOrigins(func(*link.Link) string { return seven })
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	entry, err := registry.Add(ctx, browser.Server.URL, false)
	if err != nil {
		t.Fatal(err)
	}
	p := plOpen(t, plLink(t, registry.Handler()), map[string]any{"kind": "cdp", "browser": entry.ID, "placement": 1})
	if !p.placed {
		t.Fatalf("placement not honoured: %s", p.s.OpenedPayload())
	}
	p.result("", "Target.createTarget", map[string]any{"url": "https://ordinary.test/doc"}, nil)
	if s := plAttach(t, p, "T"); s != "S" {
		t.Fatalf("fake attached %s", s)
	}
	p.result("S", "Page.enable", nil, nil)
	p.result("S", "Fetch.enable", map[string]any{"patterns": []any{map[string]any{"urlPattern": "*", "requestStage": "Request"}}}, nil)
	return &plFake{browser: browser, stream: p}
}

func plFakePause(t *testing.T, f *plFake, network string) []byte {
	t.Helper()
	params := map[string]any{"requestId": "interception-" + network, "networkId": network, "frameId": "T", "resourceType": "Fetch", "request": map[string]any{"url": "https://ordinary.test/fetched?" + network, "method": "GET", "headers": map[string]any{}}}
	raw, err := json.Marshal(map[string]any{"sessionId": "S", "method": "Fetch.requestPaused", "params": params})
	if err != nil {
		t.Fatal(err)
	}
	f.browser.Event(t, "S", "Fetch.requestPaused", params)
	return raw
}

func plLastSeq(p *plStream) (uint64, uint64) {
	frames := p.snapshot()
	if len(frames) == 0 {
		return 0, 0
	}
	last := frames[len(frames)-1]
	return last.seq, last.gen
}

func TestCDPPlacementHeldHandoff(t *testing.T) {
	t.Run("held-release-control", func(t *testing.T) {
		f := newPlFake(t)
		p := f.stream
		w0 := p.call("S", "Page.getFrameTree", map[string]any{})
		from, gen := plLastSeq(p)
		raw := plFakePause(t, f, "net-control")
		time.Sleep(300 * time.Millisecond)
		for _, fr := range p.snapshot() {
			if fr.seq > from && bytes.Contains(fr.data, []byte("net-control")) {
				t.Fatalf("the pause was not held: %v", fr)
			}
		}
		released := p.await("released pause", 10*time.Second, func(fr plFrame) bool {
			return fr.seq > from && fr.method == "Fetch.requestPaused" && bytes.Contains(fr.data, []byte("net-control"))
		})
		w1 := p.call("S", "Page.getFrameTree", map[string]any{})
		fence := plFence(p.nonce, p.snapshot(), w0, released, w1)
		t.Logf("ci-receipt held-release-control W0=%v released=%v W1=%v ingested-gen=%d equal-bytes=%t fence=%v", w0, released, w1, gen, bytes.Equal(released.data, raw), fence)
		if fence == nil {
			t.Fatal("a held and released pause validated a fence")
		}
		if released.status != plLate || released.session != "S" {
			t.Fatalf("a released hold %v", released)
		}
		if !bytes.Equal(released.data, raw) {
			t.Fatalf("the released bytes differ from the ingested ones:\n%s\n%s", released.data, raw)
		}
		if released.flags&plUnmodified != 0 {
			t.Fatalf("a late frame carries the unmodified flag: %v", released)
		}
		timer := false
		for _, fr := range p.snapshot() {
			if fr.kind == plBarrier && fr.seq > released.seq && fr.seq < w1.seq && fr.gen > released.gen {
				timer = true
			}
		}
		t.Logf("ci-receipt timer-driven barrier-after-release=%t", timer)
		if !timer {
			t.Fatal("the hold timer's end advanced no generation")
		}
		if err := plStreamValid(p.nonce, p.snapshot()); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("held-S1-handoff", func(t *testing.T) {
		f := newPlFake(t)
		p := f.stream
		from, gen := plLastSeq(p)
		plFakePause(t, f, "net-handoff")
		time.Sleep(300 * time.Millisecond)
		for _, fr := range p.snapshot() {
			if fr.seq > from && bytes.Contains(fr.data, []byte("net-handoff")) {
				t.Fatalf("the pause was not held: %v", fr)
			}
		}
		p.result("", "Target.detachFromTarget", map[string]any{"sessionId": "S"}, nil)
		f.browser.Event(t, "", "Target.detachedFromTarget", map[string]any{"sessionId": "S", "targetId": "T"})
		f.browser.Reply("Target.attachToTarget", func(pk stage1.Packet) any {
			if pk.ID >= 1879048192 {
				return map[string]any{"sessionId": "N"}
			}
			return map[string]any{"sessionId": "S2"}
		})
		if s := plAttach(t, p, "T"); s != "S2" {
			t.Fatalf("replacement attached %s", s)
		}
		changed, _ := plLastSeq(p)
		time.Sleep(4 * time.Second)
		frames := p.snapshot()
		advanced := false
		for _, fr := range frames {
			if fr.seq <= from {
				continue
			}
			if fr.kind == plBarrier && fr.gen > gen && fr.seq <= changed {
				advanced = true
			}
			if bytes.Contains(fr.data, []byte("net-handoff")) {
				t.Fatalf("the held S1 pause was forwarded after the owner change: %v %s", fr, fr.data)
			}
			if fr.kind == plMessage && fr.session == "S" && fr.status == plFresh && fr.seq > from {
				t.Fatalf("a fresh frame for S1 after its detach: %v", fr)
			}
		}
		t.Logf("ci-receipt held-S1-handoff disposition=dropped advanced=%t gen-before=%d frames-after=%d", advanced, gen, len(frames))
		if !advanced {
			t.Fatal("the owner change advanced no generation before the replacement attached")
		}
		if err := plStreamValid(p.nonce, frames); err != nil {
			t.Fatal(err)
		}
	})
}

func plFakeReply(t *testing.T, p *plStream, method string, params map[string]any) plFrame {
	t.Helper()
	return p.call("S", method, params)
}

func TestCDPPlacementHeldDocument(t *testing.T) {
	t.Run("held-DOM-positive", func(t *testing.T) {
		f := newPlFake(t)
		p := f.stream
		tree := plFakeReply(t, p, "Page.getFrameTree", map[string]any{})
		doc := plFakeReply(t, p, "DOM.getDocument", map[string]any{"depth": -1, "pierce": true})
		eval := plFakeReply(t, p, "Runtime.evaluate", map[string]any{"expression": "1"})
		t.Logf("ci-receipt held-DOM-positive tree=%v doc=%v evaluate=%v", tree, doc, eval)
		if tree.status != plFresh || tree.flags&plUnmodified == 0 {
			t.Fatalf("the tree read %v", tree)
		}
		if doc.status != plFresh || doc.flags&plUnmodified == 0 || doc.gen != tree.gen {
			t.Fatalf("the identity-held DOM.getDocument reply %v", doc)
		}
		if eval.status == plFresh {
			t.Fatalf("an identity-held Runtime.evaluate reply went out fresh: %v", eval)
		}
		if err := plStreamValid(p.nonce, p.snapshot()); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("held-DOM-across-change", func(t *testing.T) {
		f := newPlFake(t)
		p := f.stream
		w0 := plFakeReply(t, p, "Page.getFrameTree", map[string]any{})
		f.browser.BeforeReply("Target.getTargetInfo", map[string]any{"method": "Page.frameAttached", "sessionId": "S", "params": map[string]any{"frameId": "C9", "parentFrameId": "T"}})
		doc := plFakeReply(t, p, "DOM.getDocument", map[string]any{"depth": -1, "pierce": true})
		w1 := plFakeReply(t, p, "Page.getFrameTree", map[string]any{})
		frames := p.snapshot()
		between := plBarriersBetween(frames, w0.seq, doc.seq)
		t.Logf("ci-receipt held-DOM-across-change W0=%v doc=%v W1=%v barriers=%v", w0, doc, w1, between)
		if doc.status == plFresh {
			t.Fatalf("a DOM.getDocument reply held across a placement change went out fresh: %v", doc)
		}
		if len(between) == 0 || doc.gen <= w0.gen {
			t.Fatal("the change during the hold advanced no generation before the reply")
		}
		if err := plFence(p.nonce, frames, w0, doc, w1); err == nil {
			t.Fatal("the held reply served as a fence input")
		}
		if err := plStreamValid(p.nonce, frames); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("verdict-flip-no-lifecycle", func(t *testing.T) {
		f := newPlFake(t)
		p := f.stream
		w0 := plFakeReply(t, p, "Page.getFrameTree", map[string]any{})
		from, _ := plLastSeq(p)
		f.browser.Emit(t, "small-forwardable")
		e0 := p.await("event before the flip", 5*time.Second, func(fr plFrame) bool { return fr.seq > from && fr.method == "Page.loadEventFired" })
		traced := len(f.browser.Trace())
		f.browser.Reply("Target.getTargetInfo", map[string]any{"targetInfo": map[string]any{"targetId": "T", "type": "page", "url": "https://seven.sliccy.ai/doc"}})
		flip := plFakeReply(t, p, "Runtime.evaluate", map[string]any{"expression": "1"})
		after, _ := plLastSeq(p)
		f.browser.Emit(t, "small-forwardable")
		w1 := plFakeReply(t, p, "Page.getFrameTree", map[string]any{})
		time.Sleep(300 * time.Millisecond)
		frames := p.snapshot()
		for _, pk := range f.browser.Trace()[traced:] {
			switch pk.Method {
			case "Page.enable", "Runtime.enable", "Target.createTarget", "Debugger.enable":
				t.Fatalf("the flip row made the fake emit a lifecycle event: %s", pk.Method)
			}
		}
		between := plBarriersBetween(frames, w0.seq, w1.seq)
		t.Logf("ci-receipt verdict-flip-no-lifecycle W0=%v E0=%v flip=%v W1=%v barriers=%v", w0, e0, flip, w1, between)
		if e0.status != plFresh {
			t.Fatalf("the ordinary event before the flip %v", e0)
		}
		if len(between) == 0 {
			t.Fatal("the verdict flip advanced no generation")
		}
		if w1.status == plFresh {
			t.Fatalf("a tree read after the flip went out fresh: %v", w1)
		}
		for _, fr := range frames {
			if fr.kind == plMessage && fr.seq > after && fr.session == "S" && fr.status == plFresh {
				t.Fatalf("a frame for the flipped session went out fresh: %v", fr)
			}
		}
		if err := plFence(p.nonce, frames, w0, e0, w1); err == nil {
			t.Fatal("a fence validated across the verdict flip")
		}
		if err := plStreamValid(p.nonce, frames); err != nil {
			t.Fatal(err)
		}
	})
}

func plReuseID(t *testing.T, p *plStream, method string, params map[string]any) plFrame {
	t.Helper()
	const id = plReusedID
	from, _ := plLastSeq(p)
	p.sendID("S", method, params, id)
	return p.await(fmt.Sprintf("%s reply %d", method, id), 10*time.Second, func(f plFrame) bool {
		return f.seq > from && f.hasID && f.id == id && f.session == "S"
	})
}

const plReusedID = 900

func TestCDPPlacementReusedID(t *testing.T) {
	t.Run("failed-DOM-then-evaluate", func(t *testing.T) {
		f := newPlFake(t)
		p := f.stream
		failed := false
		f.browser.Reply("DOM.getDocument", func(stage1.Packet) any {
			if failed {
				return map[string]any{"root": map[string]any{"nodeId": 1}}
			}
			failed = true
			return stage1.Failure{Code: -32000, Message: "fake failure"}
		})
		tree := plFakeReply(t, p, "Page.getFrameTree", map[string]any{})
		doc := plReuseID(t, p, "DOM.getDocument", map[string]any{"depth": -1, "pierce": true})
		eval := plReuseID(t, p, "Runtime.evaluate", map[string]any{"expression": "1"})
		t.Logf("ci-receipt reused-id failed-DOM tree=%v doc=%v evaluate=%v", tree, doc, eval)
		if !doc.err {
			t.Fatalf("the fake did not fail DOM.getDocument: %v", doc)
		}
		if eval.err || tree.status != plFresh || eval.gen != tree.gen {
			t.Fatalf("the evaluate reply %v at tree %v", eval, tree)
		}
		if eval.status == plFresh {
			t.Fatalf("an identity-held Runtime.evaluate reply reusing a failed DOM.getDocument id went out fresh: %v", eval)
		}
		if err := plStreamValid(p.nonce, p.snapshot()); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("answered-DOM-then-evaluate", func(t *testing.T) {
		f := newPlFake(t)
		p := f.stream
		tree := plFakeReply(t, p, "Page.getFrameTree", map[string]any{})
		doc := plReuseID(t, p, "DOM.getDocument", map[string]any{"depth": -1, "pierce": true})
		eval := plReuseID(t, p, "Runtime.evaluate", map[string]any{"expression": "1"})
		t.Logf("ci-receipt reused-id answered-DOM tree=%v doc=%v evaluate=%v", tree, doc, eval)
		if doc.status != plFresh || doc.flags&plUnmodified == 0 {
			t.Fatalf("the DOM.getDocument reply %v", doc)
		}
		if eval.err || eval.status == plFresh {
			t.Fatalf("an identity-held Runtime.evaluate reply reusing a DOM.getDocument id went out fresh: %v", eval)
		}
		if err := plStreamValid(p.nonce, p.snapshot()); err != nil {
			t.Fatal(err)
		}
	})
}

type plRequestHoldRow struct {
	name   string
	method string
	marker string
	hold   func(t *testing.T, f *plFake) int64
}

func plRequestHoldRows() []plRequestHoldRow {
	return []plRequestHoldRow{
		{name: "network-extra", method: "Network.requestWillBeSentExtraInfo", marker: "pl-extra", hold: func(t *testing.T, f *plFake) int64 {
			f.browser.Event(t, "S", "Network.requestWillBeSentExtraInfo", map[string]any{"requestId": "pl-extra", "associatedCookies": []any{}, "headers": map[string]any{"Cookie": "pl=held"}, "connectTiming": map[string]any{"requestTime": 1}})
			return 0
		}},
		{name: "body-answer", marker: "slicc: refused", hold: func(t *testing.T, f *plFake) int64 {
			return f.stream.send("S", "Network.getResponseBody", map[string]any{"requestId": "pl-body"})
		}},
		{name: "recorded-response", method: "Network.responseReceived", marker: "pl-recorded", hold: func(t *testing.T, f *plFake) int64 {
			f.browser.Event(t, "S", "Network.responseReceived", map[string]any{"requestId": "pl-recorded", "loaderId": "generation", "frameId": "T", "type": "Fetch", "timestamp": 1, "hasExtraInfo": true, "response": map[string]any{"url": "https://ordinary.test/pl-recorded", "status": 200, "statusText": "OK", "headers": map[string]any{}, "requestHeaders": map[string]any{"Cookie": "pl=held"}, "mimeType": "text/plain"}})
			return 0
		}},
	}
}

func TestCDPPlacementRequestHoldTimers(t *testing.T) {
	for _, row := range plRequestHoldRows() {
		t.Run(row.name, func(t *testing.T) {
			f := newPlFake(t)
			p := f.stream
			p.t = t
			p.result("S", "Network.enable", nil, nil)
			w0 := p.call("S", "Page.getFrameTree", map[string]any{})
			from, _ := plLastSeq(p)
			start := time.Now()
			id := row.hold(t, f)
			time.Sleep(300 * time.Millisecond)
			for _, fr := range p.snapshot() {
				if fr.seq > from && bytes.Contains(fr.data, []byte(row.marker)) {
					t.Fatalf("the %s was not held: %v", row.name, fr)
				}
			}
			released := p.await("released "+row.name, 10*time.Second, func(fr plFrame) bool {
				if fr.seq <= from || fr.kind != plMessage || fr.session != "S" {
					return false
				}
				if id != 0 {
					return fr.hasID && fr.id == id
				}
				return fr.method == row.method && bytes.Contains(fr.data, []byte(row.marker))
			})
			held := released.at.Sub(start)
			time.Sleep(300 * time.Millisecond)
			before, _ := plLastSeq(p)
			f.browser.Emit(t, "small-forwardable")
			e := p.await("event after the release", 5*time.Second, func(fr plFrame) bool { return fr.seq > before && fr.method == "Page.loadEventFired" })
			w1 := p.call("S", "Page.getFrameTree", map[string]any{})
			frames := p.snapshot()
			between := plBarriersBetween(frames, w0.seq, w1.seq)
			fence := plFence(p.nonce, frames, w0, e, w1)
			t.Logf("ci-receipt request-hold-timer %s W0=%v released=%v held=%s E=%v W1=%v barriers=%v fence=%v", row.name, w0, released, held.Round(time.Millisecond), e, w1, between, fence)
			if held < capcdp.ExtraHold-500*time.Millisecond {
				t.Fatalf("the %s went out after %s, before its hold timer", row.name, held)
			}
			if released.status == plFresh {
				t.Fatalf("a timer-released %s went out fresh: %v", row.name, released)
			}
			if bytes.Contains(released.data, []byte("pl=held")) {
				t.Fatalf("the released %s kept its cookie: %s", row.name, released.data)
			}
			if id != 0 && !released.err {
				t.Fatalf("the held answer was not refused: %s", released.data)
			}
			if len(between) != 0 || w1.gen != w0.gen {
				t.Fatalf("the %s hold timer advanced the placement generation: %v", row.name, between)
			}
			if fence != nil {
				t.Fatalf("a fence across the %s hold timer failed: %v", row.name, fence)
			}
			if err := plStreamValid(p.nonce, frames); err != nil {
				t.Fatal(err)
			}
		})
	}
}
