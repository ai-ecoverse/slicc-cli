package integration

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/cdp"
)

func TestCDPHistoryReadWaitsForTheDefaultContextInTheGuard(t *testing.T) {
	out, err := protectOverlay(t, protectOverlayRun{
		pkg: "./internal/caps/cdp", file: "internal/caps/cdp/history_read_test.go", regress: "test/integration/testdata/recoverynav/historyread.go",
		extra: map[string]string{"internal/caps/cdp/recovery_nav_edges_test.go": "test/integration/testdata/recoverynav/regression.go"},
		run:   "^TestHistoryReadWaitsForTheDefaultContext$", race: true,
	}, nil, nil)
	if err != nil {
		t.Fatalf("history read hold: %v\n%s", err, out)
	}
}

func TestCDPContextlessEvaluationIsBoundInTheGuard(t *testing.T) {
	out, err := protectOverlay(t, protectOverlayRun{
		pkg: "./internal/caps/cdp", file: "internal/caps/cdp/context_bind_test.go", regress: "test/integration/testdata/recoverynav/contextbind.go",
		extra: map[string]string{"internal/caps/cdp/recovery_nav_edges_test.go": "test/integration/testdata/recoverynav/regression.go"},
		run:   "^TestContextlessEvaluationIsBoundToItsDocument$", race: true,
	}, nil, nil)
	if err != nil {
		t.Fatalf("context-less evaluation: %v\n%s", err, out)
	}
}

type contextLag struct {
	mu       sync.Mutex
	origin   string
	on       bool
	held     int
	released time.Time
}

func (l *contextLag) holds(data []byte) bool {
	var m struct {
		Method string `json:"method"`
		Params struct {
			Context struct {
				Origin  string `json:"origin"`
				AuxData struct {
					IsDefault bool `json:"isDefault"`
				} `json:"auxData"`
			} `json:"context"`
		} `json:"params"`
	}
	if json.Unmarshal(data, &m) != nil || m.Method != "Runtime.executionContextCreated" || !m.Params.Context.AuxData.IsDefault {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.on || m.Params.Context.Origin != l.origin {
		return false
	}
	l.held++
	return true
}

func (l *contextLag) release() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.released = time.Now()
}

func (l *contextLag) set(on bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.on, l.held, l.released = on, 0, time.Time{}
}

func (l *contextLag) state() (int, time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.held, l.released
}

func TestCDPHistoryReadWaitsForATrailingDefaultContext(t *testing.T) {
	b := launchBrowser(t)
	srv := pageServer(t)
	plain := plainServer(t)
	allowed := strings.Replace(plain.URL, "127.0.0.1", "localhost", 1)
	lag := &contextLag{origin: allowed}
	proxy := delayProxy(t, b.endpoint, time.Second, lag.holds, lag.release)
	env := &protectEnv{linkEnv: &linkEnv{t: t, b: b, origin: srv.URL}, plain: plain, allowed: allowed, seven: srv.URL}
	env.a = startAttach(t, "--cdp", proxy.URL, "--origin", srv.URL, "--origin", plain.URL, "--name", "it-node")
	env.p = b.openPage(t, srv.URL+"/index.html")
	env.waitUp("")
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	observer, err := cdp.Dial(ctx, b.endpoint)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = observer.Close() }()
	client, err := cdp.Dial(ctx, linkGuardUpstream(ctx, t, env))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	events := client.Subscribe()
	defer events.Close()
	tag := fmt.Sprintf("ctx-%d", time.Now().UnixNano())
	start := allowed + "/doc?n=" + tag + "-start"
	var created struct {
		TargetID string `json:"targetId"`
	}
	if err := observer.Call(ctx, "", "Target.createTarget", map[string]any{"url": start}, &created); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = observer.Call(context.Background(), "", "Target.closeTarget", map[string]any{"targetId": created.TargetID}, nil)
	}()
	var own struct {
		SessionID string `json:"sessionId"`
	}
	if err := observer.Call(ctx, "", "Target.attachToTarget", map[string]any{"targetId": created.TargetID, "flatten": true}, &own); err != nil {
		t.Fatal(err)
	}
	if err := observer.Call(ctx, own.SessionID, "Page.enable", nil, nil); err != nil {
		t.Fatal(err)
	}
	frameURL := func() string {
		var tree struct {
			FrameTree struct {
				Frame struct {
					URL string `json:"url"`
				} `json:"frame"`
			} `json:"frameTree"`
		}
		_ = observer.Call(ctx, own.SessionID, "Page.getFrameTree", nil, &tree)
		return tree.FrameTree.Frame.URL
	}
	title := func() string {
		var r struct {
			Result struct {
				Value string `json:"value"`
			} `json:"result"`
		}
		_ = observer.Call(ctx, own.SessionID, "Runtime.evaluate", map[string]any{"expression": "document.title", "returnByValue": true}, &r)
		return r.Result.Value
	}
	until := func(what string, ok func() bool) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for !ok() {
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %s", what)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	until("the ordinary start page", func() bool { return frameURL() == start })
	var attached struct {
		SessionID string `json:"sessionId"`
	}
	if err := client.Call(ctx, "", "Target.attachToTarget", map[string]any{"targetId": created.TargetID, "flatten": true}, &attached); err != nil {
		t.Fatal(err)
	}
	sid := attached.SessionID
	for _, m := range []string{"Page.enable", "Runtime.enable"} {
		if err := client.Call(ctx, sid, m, nil, nil); err != nil {
			t.Fatalf("%s: %v", m, err)
		}
	}
	next := func(what string, match func(cdp.Event) bool) cdp.Event {
		t.Helper()
		deadline := time.After(10 * time.Second)
		for {
			select {
			case ev := <-events.Events():
				if ev.SessionID == sid && match(ev) {
					return ev
				}
			case <-deadline:
				t.Fatalf("timed out waiting for %s", what)
			}
		}
	}
	if err := observer.Call(ctx, own.SessionID, "Page.navigate", map[string]any{"url": env.seven + "/trail/" + tag}, nil); err != nil {
		t.Fatal(err)
	}
	next("the client's commit of the sealed error page", func(ev cdp.Event) bool {
		var p struct {
			Frame struct {
				ParentID string `json:"parentId"`
				URL      string `json:"url"`
			} `json:"frame"`
		}
		return ev.Method == "Page.frameNavigated" && json.Unmarshal(ev.Params, &p) == nil && p.Frame.ParentID == "" && p.Frame.URL == "chrome-error://chromewebdata/"
	})
	if err := client.Call(ctx, sid, "Fetch.enable", map[string]any{"patterns": []any{map[string]any{"urlPattern": "*"}}}, nil); err != nil {
		t.Fatalf("Fetch.enable on the sealed error page: %v", err)
	}
	defer func() { _ = client.Call(context.Background(), sid, "Fetch.disable", nil, nil) }()
	recoverTo := func(hop string) string {
		t.Helper()
		dest := allowed + "/doc?n=" + tag + "-" + hop
		marker := "fulfilled-" + tag + "-" + hop
		navigated := make(chan error, 1)
		go func() { navigated <- client.Call(ctx, sid, "Page.navigate", map[string]any{"url": dest}, nil) }()
		ev := next("the "+hop+" recovery pause", func(ev cdp.Event) bool {
			var p struct {
				Request struct {
					URL string `json:"url"`
				} `json:"request"`
			}
			return ev.Method == "Fetch.requestPaused" && json.Unmarshal(ev.Params, &p) == nil && p.Request.URL == dest
		})
		var paused struct {
			RequestID string `json:"requestId"`
		}
		_ = json.Unmarshal(ev.Params, &paused)
		body := base64.StdEncoding.EncodeToString([]byte(`<!doctype html><meta charset=utf-8><link rel=icon href="data:,"><title>` + marker + `</title><p>` + marker))
		if err := client.Call(ctx, sid, "Fetch.fulfillRequest", map[string]any{"requestId": paused.RequestID, "responseCode": 200, "body": body}, nil); err != nil {
			t.Fatalf("Fetch.fulfillRequest for the %s recovery: %v", hop, err)
		}
		if err := <-navigated; err != nil {
			t.Fatalf("Page.navigate for the %s recovery: %v", hop, err)
		}
		return marker
	}
	read := func(what, marker string) time.Time {
		t.Helper()
		var r struct {
			Result struct {
				Value string `json:"value"`
			} `json:"result"`
		}
		err := client.Call(ctx, sid, "Runtime.evaluate", map[string]any{"expression": "document.title", "returnByValue": true}, &r)
		answered := time.Now()
		if err != nil {
			t.Fatalf("Runtime.evaluate %s: %v", what, err)
		}
		if r.Result.Value != marker {
			t.Fatalf("Runtime.evaluate %s returned %q, want %q", what, r.Result.Value, marker)
		}
		return answered
	}
	lag.set(true)
	marker := recoverTo("delayed")
	until("the observer's view of the delayed recovery", func() bool { return title() == marker })
	if held, released := lag.state(); held == 0 || !released.IsZero() {
		t.Fatalf("the proxy did not hold the default context back over the observer's read: held %d, released %v", held, released)
	}
	answered := read("while the guard has not seen the recovered page's default context", marker)
	if _, released := lag.state(); released.IsZero() || answered.Before(released) {
		t.Fatalf("the read was answered before the default context reached the node: released %v, answered %v", released, answered)
	}
}
