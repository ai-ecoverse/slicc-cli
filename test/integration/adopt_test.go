package integration

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/browser"
	"github.com/ai-ecoverse/slicc-cli/internal/flow"
	"github.com/ai-ecoverse/slicc-cli/internal/resume"
	"github.com/ai-ecoverse/slicc-cli/internal/tui"
	"github.com/coder/websocket"
)

type instanceCDP struct {
	*fakeCDP
	mu     sync.Mutex
	closes []string
}

func newInstanceCDP(t *testing.T) *instanceCDP {
	t.Helper()
	f := &instanceCDP{fakeCDP: newFakeCDP(t, "Chrome/156.0.8078.48", nil)}
	f.mux.HandleFunc("/devtools/browser/", func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = c.CloseNow() }()
		for {
			_, msg, err := c.Read(r.Context())
			if err != nil {
				return
			}
			var req struct {
				ID     int64  `json:"id"`
				Method string `json:"method"`
			}
			if json.Unmarshal(msg, &req) != nil {
				return
			}
			reply := map[string]any{"id": req.ID, "error": map[string]any{"code": -32601, "message": "'" + req.Method + "' wasn't found"}}
			if req.Method == "Browser.close" {
				f.mu.Lock()
				f.closes = append(f.closes, r.URL.Path)
				f.mu.Unlock()
				reply = map[string]any{"id": req.ID, "result": map[string]any{}}
			}
			b, _ := json.Marshal(reply)
			if c.Write(r.Context(), websocket.MessageText, b) != nil {
				return
			}
		}
	})
	return f
}

func (f *instanceCDP) ws(path string) string {
	return "ws://" + strings.TrimPrefix(f.URL, "http://") + path
}

func (f *instanceCDP) closed() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.closes...)
}

func savedResume(t *testing.T, f *instanceCDP, ws string) string {
	t.Helper()
	var s resume.Session
	s.See(flow.Event{Event: flow.Launched, Browser: "chrome", Name: "Chrome", Role: flow.RoleSeven, CDP: f.URL, WebSocketURL: ws})
	s.See(flow.Event{Event: flow.Attached, Browser: "chrome", Name: "Chrome", Role: flow.RoleSeven, Launched: true, CDP: f.URL, WebSocketURL: ws})
	raw, err := json.Marshal(s.State(tui.Settings{}))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func resumeAgainst(t *testing.T, raw string, ep browser.Endpoint) bool {
	t.Helper()
	st := resume.Decode(raw)
	if st == nil {
		t.Fatalf("the saved state doesn't decode: %s", raw)
	}
	entries := []browser.Entry{{ID: "cdp:" + browser.EndpointKey(ep.CDP), Kind: browser.KindEndpoint, Name: "Chrome", Endpoint: &ep}}
	c, ok := st.Choice(entries)
	if !ok {
		t.Fatalf("the saved state doesn't choose %s", ep.CDP)
	}
	events := make(chan flow.Event, 256)
	cfg := flow.Config{Name: "it-adopt", Version: "test", Adopt: st.Adopt(), Emit: func(e flow.Event) {
		select {
		case events <- e:
		default:
		}
	}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- flow.Go(ctx, cfg, c.Entries) }()
	var attached *flow.Event
	for timeout := time.After(30 * time.Second); attached == nil; {
		select {
		case e := <-events:
			switch e.Event {
			case flow.Attached:
				attached = &e
			case flow.Error:
				attached = &flow.Event{}
			}
		case <-timeout:
			t.Fatal("no attached or error event")
		}
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Logf("flow.Go: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("flow.Go did not return")
	}
	return attached.Launched
}

func TestResumedBrowserIsClosedOnlyWhenItIsTheSavedInstance(t *testing.T) {
	t.Run("the same instance is owned and closed", func(t *testing.T) {
		f := newInstanceCDP(t)
		raw := savedResume(t, f, f.ws(f.wsPath))
		if !strings.Contains(raw, `"instance":"`+f.wsPath+`"`) {
			t.Fatalf("the saved state has no instance: %s", raw)
		}
		if !resumeAgainst(t, raw, browser.Endpoint{CDP: f.URL, WebSocketURL: f.ws(f.wsPath)}) {
			t.Fatal("the browser slicc launched isn't owned after the restart")
		}
		if got := f.closed(); len(got) != 1 || got[0] != f.wsPath {
			t.Fatalf("Browser.close went to %v, want %s", got, f.wsPath)
		}
	})
	t.Run("a browser that replaced it on the endpoint is left running", func(t *testing.T) {
		f := newInstanceCDP(t)
		raw := savedResume(t, f, f.ws(f.wsPath))
		if resumeAgainst(t, raw, browser.Endpoint{CDP: f.URL, WebSocketURL: f.ws("/devtools/browser/replacement")}) {
			t.Fatal("a replacement browser is owned")
		}
		if got := f.closed(); len(got) > 0 {
			t.Fatalf("Browser.close went to %v", got)
		}
	})
	t.Run("state without an instance owns nothing", func(t *testing.T) {
		f := newInstanceCDP(t)
		var st map[string]any
		if err := json.Unmarshal([]byte(savedResume(t, f, f.ws(f.wsPath))), &st); err != nil {
			t.Fatal(err)
		}
		for _, b := range st["browsers"].([]any) {
			delete(b.(map[string]any), "instance")
		}
		raw, _ := json.Marshal(st)
		if resumeAgainst(t, string(raw), browser.Endpoint{CDP: f.URL, WebSocketURL: f.ws(f.wsPath)}) {
			t.Fatal("state from before the instance check owns the browser")
		}
		if got := f.closed(); len(got) > 0 {
			t.Fatalf("Browser.close went to %v", got)
		}
	})
	for name, ep := range map[string]func(f, other *instanceCDP) browser.Endpoint{
		"a target on another endpoint": func(f, other *instanceCDP) browser.Endpoint {
			return browser.Endpoint{CDP: f.URL, WebSocketURL: other.ws(f.wsPath)}
		},
		"a websocket-only endpoint": func(f, _ *instanceCDP) browser.Endpoint {
			return browser.Endpoint{CDP: f.URL, WebSocketURL: f.ws(f.wsPath), WSOnly: true}
		},
	} {
		t.Run(name+" owns nothing", func(t *testing.T) {
			f, other := newInstanceCDP(t), newInstanceCDP(t)
			raw := savedResume(t, f, f.ws(f.wsPath))
			if resumeAgainst(t, raw, ep(f, other)) {
				t.Fatal("owned")
			}
			if got := append(f.closed(), other.closed()...); len(got) > 0 {
				t.Fatalf("Browser.close went to %v", got)
			}
		})
	}
}
