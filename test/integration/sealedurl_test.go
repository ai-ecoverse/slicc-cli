package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/cdp"
	"github.com/coder/websocket"
)

type sealedURLOutcome struct {
	cdpOutcome
	MS int `json:"ms"`
}

func sealedURLScript(order string) func(seven, allowed string) fakeScript {
	return func(seven, _ string) fakeScript {
		base := guardWaitScript("{}")
		var triggered atomic.Bool
		errorFrame := fmt.Sprintf(`{"id":"T1","loaderId":"L-ERROR","url":"chrome-error://chromewebdata/","securityOrigin":"://","unreachableUrl":%q}`, seven+"/protected")
		commit := `{"method":"Page.frameNavigated","sessionId":"S1","params":{"frame":` + errorFrame + `,"type":"Navigation"}}`
		report := fmt.Sprintf(`{"method":"Target.targetInfoChanged","sessionId":"RELAY","params":{"targetInfo":{"targetId":"T1","type":"page","url":%q,"title":"","attached":true}}}`, seven+"/protected")
		return func(method string, params json.RawMessage) (string, []string) {
			switch method {
			case "Fixture.barrier":
				if triggered.Swap(true) {
					return "{}", nil
				}
				if order == "target-first" {
					return "{}", []string{report, commit}
				}
				return "{}", []string{commit}
			case "Fixture.step":
				if order == "frame-then-target" {
					return "{}", []string{report}
				}
				return "{}", nil
			case "Page.getFrameTree":
				if triggered.Load() {
					return `{"frameTree":{"frame":` + errorFrame + `}}`, nil
				}
			}
			return base(method, params)
		}
	}
}

func TestCDPSealedRecoveryWaitsForTheTargetURLInEitherOrder(t *testing.T) {
	b := launchBrowser(t)
	for _, tc := range []struct {
		order  string
		admit  bool
		minMS  int
		maxMS  int
		reason string
	}{
		{order: "target-first", admit: true, maxMS: 1500, reason: "the browser reported the failed URL before the commit"},
		{order: "frame-then-target", admit: true, minMS: 250, maxMS: 1800, reason: "the browser reported the failed URL after the commit"},
		{order: "frame-only", admit: false, minMS: 1500, maxMS: 8000, reason: "the browser never reported the failed URL"},
	} {
		t.Run(tc.order, func(t *testing.T) {
			env, _ := setupFakeProtectEnvOn(t, b, []string{"SLICC_CDP_HOLD_TIMEOUT=2s"}, sealedURLScript(tc.order))
			var r struct {
				Enable sealedURLOutcome `json:"enable"`
			}
			env.evalJSON(t, "linkTest.protect.sealedURLOrder("+jsArgs("chrome-2", env.allowed+"/blank", tc.order)+")", &r)
			if tc.admit && !r.Enable.OK {
				t.Errorf("Fetch.enable on a sealed error page when %s: %+v, want it admitted", tc.reason, r.Enable)
			}
			if !tc.admit && (!r.Enable.refused() || !strings.Contains(r.Enable.Error.Message, "error page for a protected URL")) {
				t.Errorf("Fetch.enable on a sealed error page when %s: %+v, want the error page refusal", tc.reason, r.Enable)
			}
			if r.Enable.MS < tc.minMS || r.Enable.MS > tc.maxMS {
				t.Errorf("Fetch.enable on a sealed error page when %s answered after %d ms, want %d to %d ms", tc.reason, r.Enable.MS, tc.minMS, tc.maxMS)
			}
		})
	}
}

type targetURLLag struct {
	mu       sync.Mutex
	prefix   string
	held     int
	released time.Time
}

func (l *targetURLLag) trails(raw string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.prefix == "" || !strings.HasPrefix(raw, l.prefix) {
		return false
	}
	l.held++
	return true
}

func (l *targetURLLag) release() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.released.IsZero() {
		l.released = time.Now()
	}
}

func (l *targetURLLag) state() (int, time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.held, l.released
}

func targetURLLagProxy(t *testing.T, endpoint string, lag *targetURLLag, delay time.Duration) *httptest.Server {
	t.Helper()
	return delayProxy(t, endpoint, delay, func(data []byte) bool {
		var m struct {
			Method string `json:"method"`
			Params struct {
				TargetInfo struct {
					URL string `json:"url"`
				} `json:"targetInfo"`
			} `json:"params"`
		}
		return json.Unmarshal(data, &m) == nil && m.Method == "Target.targetInfoChanged" && lag.trails(m.Params.TargetInfo.URL)
	}, lag.release)
}

func delayProxy(t *testing.T, endpoint string, delay time.Duration, held func([]byte) bool, released func()) *httptest.Server {
	t.Helper()
	upstream, err := url.Parse(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle("/", httputil.NewSingleHostReverseProxy(upstream))
	mux.HandleFunc("/json/version", func(w http.ResponseWriter, r *http.Request) {
		resp, err := http.Get(endpoint + "/json/version")
		if err != nil {
			http.Error(w, "unavailable", http.StatusBadGateway)
			return
		}
		defer func() { _ = resp.Body.Close() }()
		var version map[string]any
		if json.NewDecoder(resp.Body).Decode(&version) != nil {
			http.Error(w, "invalid version", http.StatusBadGateway)
			return
		}
		version["webSocketDebuggerUrl"] = "ws://" + r.Host + "/browser"
		_ = json.NewEncoder(w).Encode(version)
	})
	mux.HandleFunc("/browser", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		wsURL, err := cdp.Discover(ctx, endpoint)
		if err != nil {
			return
		}
		up, _, err := websocket.Dial(ctx, wsURL, nil)
		if err != nil {
			return
		}
		defer func() { _ = up.CloseNow() }()
		up.SetReadLimit(-1)
		down, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = down.CloseNow() }()
		down.SetReadLimit(-1)
		var writeMu sync.Mutex
		write := func(kind websocket.MessageType, data []byte) error {
			writeMu.Lock()
			defer writeMu.Unlock()
			return down.Write(ctx, kind, data)
		}
		go func() {
			defer cancel()
			for {
				kind, data, err := down.Read(ctx)
				if err != nil {
					return
				}
				if up.Write(ctx, kind, data) != nil {
					return
				}
			}
		}()
		for {
			kind, data, err := up.Read(ctx)
			if err != nil {
				return
			}
			if held(data) {
				go func() {
					select {
					case <-time.After(delay):
					case <-ctx.Done():
						return
					}
					released()
					_ = write(kind, data)
				}()
				continue
			}
			if write(kind, data) != nil {
				return
			}
		}
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestCDPSealedRecoveryWaitsForATrailingTargetURL(t *testing.T) {
	b := launchBrowser(t)
	lag := &targetURLLag{}
	proxy := targetURLLagProxy(t, b.endpoint, lag, 3*time.Second)
	srv := pageServer(t)
	plain := plainServer(t)
	env := &protectEnv{linkEnv: &linkEnv{t: t, b: b, origin: srv.URL}, plain: plain, allowed: strings.Replace(plain.URL, "127.0.0.1", "localhost", 1), seven: srv.URL}
	env.a = startAttach(t, "--cdp", proxy.URL, "--origin", srv.URL, "--origin", plain.URL, "--name", "it-node")
	env.p = b.openPage(t, srv.URL+"/index.html")
	env.waitUp("")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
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
	tag := fmt.Sprintf("trail-%d", time.Now().UnixNano())
	start := env.allowed + "/doc?n=" + tag + "-start"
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
	frame := func() (string, string) {
		var tree struct {
			FrameTree struct {
				Frame struct {
					URL            string `json:"url"`
					UnreachableURL string `json:"unreachableUrl"`
				} `json:"frame"`
			} `json:"frameTree"`
		}
		_ = observer.Call(ctx, own.SessionID, "Page.getFrameTree", nil, &tree)
		return tree.FrameTree.Frame.URL, tree.FrameTree.Frame.UnreachableURL
	}
	until := func(what string, ok func() bool) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for !ok() {
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %s", what)
			}
			time.Sleep(25 * time.Millisecond)
		}
	}
	until("the ordinary start page", func() bool { u, _ := frame(); return u == start })
	var attached struct {
		SessionID string `json:"sessionId"`
	}
	if err := client.Call(ctx, "", "Target.attachToTarget", map[string]any{"targetId": created.TargetID, "flatten": true}, &attached); err != nil {
		t.Fatal(err)
	}
	if err := client.Call(ctx, attached.SessionID, "Page.enable", nil, nil); err != nil {
		t.Fatal(err)
	}
	next := func(what string, match func(cdp.Event) bool) {
		t.Helper()
		deadline := time.After(10 * time.Second)
		for {
			select {
			case ev := <-events.Events():
				if ev.SessionID == attached.SessionID && match(ev) {
					return
				}
			case <-deadline:
				t.Fatalf("timed out waiting for %s", what)
			}
		}
	}
	failed := env.seven + "/trail/" + tag
	lag.mu.Lock()
	lag.prefix = failed
	lag.mu.Unlock()
	if err := observer.Call(ctx, own.SessionID, "Page.navigate", map[string]any{"url": failed}, nil); err != nil {
		t.Fatal(err)
	}
	next("the client's own commit of the sealed error page", func(ev cdp.Event) bool {
		var p struct {
			Frame struct {
				ParentID string `json:"parentId"`
				URL      string `json:"url"`
			} `json:"frame"`
		}
		return ev.Method == "Page.frameNavigated" && json.Unmarshal(ev.Params, &p) == nil && p.Frame.ParentID == "" && p.Frame.URL == "chrome-error://chromewebdata/"
	})
	until("the node's projection of the sealed error page", func() bool {
		var tree struct {
			FrameTree struct {
				Frame map[string]any `json:"frame"`
			} `json:"frameTree"`
		}
		if client.Call(ctx, attached.SessionID, "Page.getFrameTree", nil, &tree) != nil {
			return false
		}
		f := tree.FrameTree.Frame
		_, unreachable := f["unreachableUrl"]
		return len(f) == 5 && unreachable && f["url"] == "chrome-error://chromewebdata/"
	})
	if held, released := lag.state(); held == 0 || !released.IsZero() {
		t.Fatalf("the proxy did not hold the target report back over the commit: held %d, released %v", held, released)
	}
	err = client.Call(ctx, attached.SessionID, "Fetch.enable", map[string]any{"patterns": []any{map[string]any{"urlPattern": "*"}}}, nil)
	answered := time.Now()
	if err != nil {
		t.Fatalf("Fetch.enable on the sealed error page while the browser's target URL trails the commit: %v", err)
	}
	if _, released := lag.state(); released.IsZero() || answered.Before(released) {
		t.Fatalf("Fetch.enable was answered before the browser's trailing target report reached the node: released %v, answered %v", released, answered)
	}
	dest := env.allowed + "/doc?n=" + tag + "-dest"
	go func() {
		_ = client.Call(ctx, attached.SessionID, "Page.navigate", map[string]any{"url": dest}, nil)
	}()
	var paused string
	next("the recovery navigation's pause on the client's session", func(ev cdp.Event) bool {
		var p struct {
			RequestID string `json:"requestId"`
			Request   struct {
				URL string `json:"url"`
			} `json:"request"`
		}
		if ev.Method == "Fetch.requestPaused" && json.Unmarshal(ev.Params, &p) == nil && p.Request.URL == dest {
			paused = p.RequestID
		}
		return paused != ""
	})
	if err := client.Call(ctx, attached.SessionID, "Fetch.continueRequest", map[string]any{"requestId": paused}, nil); err != nil {
		t.Fatalf("Fetch.continueRequest for the recovery navigation: %v", err)
	}
	if err := client.Call(ctx, attached.SessionID, "Fetch.disable", nil, nil); err != nil {
		t.Fatalf("Fetch.disable after the recovery: %v", err)
	}
	until("the recovered ordinary page", func() bool { u, _ := frame(); return u == dest })
}
