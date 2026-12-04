package integration

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/browser"
	"github.com/ai-ecoverse/slicc-cli/internal/flow"
	"github.com/coder/websocket"
)

type instanceCDP struct {
	*fakeCDP
	mu      sync.Mutex
	methods []string
}

func newInstanceCDP(t *testing.T) *instanceCDP {
	t.Helper()
	f := &instanceCDP{fakeCDP: newFakeCDP(t, "Chrome/156.0.8078.48", nil)}
	f.mux.HandleFunc(f.wsPath, func(w http.ResponseWriter, r *http.Request) {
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
			f.mu.Lock()
			f.methods = append(f.methods, req.Method)
			f.mu.Unlock()
			b, _ := json.Marshal(map[string]any{"id": req.ID, "error": map[string]any{"code": -32601, "message": "'" + req.Method + "' wasn't found"}})
			if c.Write(r.Context(), websocket.MessageText, b) != nil {
				return
			}
		}
	})
	return f
}

func (f *instanceCDP) saw(method string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Contains(f.methods, method)
}

func TestResumedBrowserIsOwnedOnlyWhenItIsTheSameInstance(t *testing.T) {
	cases := []struct {
		name  string
		key   func(f *instanceCDP) string
		owned bool
	}{
		{"the endpoint alone", func(f *instanceCDP) string { return browser.EndpointKey(f.URL) }, false},
		{"another instance on the same endpoint", func(f *instanceCDP) string {
			return browser.EndpointKey(f.URL) + "/devtools/browser/another-instance"
		}, false},
		{"the same instance", func(f *instanceCDP) string { return browser.EndpointKey(f.URL) + f.wsPath }, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newInstanceCDP(t)
			events := make(chan flow.Event, 256)
			cfg := flow.Config{Name: "it-adopt", Version: "test", Adopt: map[string]bool{c.key(f): true}, Emit: func(e flow.Event) {
				select {
				case events <- e:
				default:
				}
			}}
			ws := "ws://" + strings.TrimPrefix(f.URL, "http://") + f.wsPath
			sel := []browser.Entry{{ID: "cdp:" + browser.EndpointKey(f.URL), Kind: browser.KindEndpoint, Name: "Chrome", Endpoint: &browser.Endpoint{CDP: f.URL, WebSocketURL: ws}}}
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan error, 1)
			go func() { done <- flow.Go(ctx, cfg, sel) }()
			var attached *flow.Event
			for timeout := time.After(30 * time.Second); attached == nil; {
				select {
				case e := <-events:
					if e.Event == flow.Attached {
						attached = &e
					}
				case <-timeout:
					t.Fatal("no attached event")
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
			if attached.Launched != c.owned {
				t.Fatalf("attached with launched %v, want %v", attached.Launched, c.owned)
			}
			if !c.owned && f.saw("Browser.close") {
				t.Fatal("slicc closed a browser it doesn't own")
			}
		})
	}
}
