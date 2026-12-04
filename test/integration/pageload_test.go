package integration

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"sync"
	"testing"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/cdp"
	"github.com/coder/websocket"
)

type latePage struct {
	ready   time.Duration
	out     chan []byte
	done    chan struct{}
	once    sync.Once
	mu      sync.Mutex
	created time.Time
}

func (l *latePage) Read(ctx context.Context) (websocket.MessageType, []byte, error) {
	select {
	case b := <-l.out:
		return websocket.MessageText, b, nil
	case <-l.done:
		return 0, nil, net.ErrClosed
	case <-ctx.Done():
		return 0, nil, ctx.Err()
	}
}

func (l *latePage) Write(_ context.Context, _ websocket.MessageType, data []byte) error {
	var msg struct {
		ID     int64  `json:"id"`
		Method string `json:"method"`
		Params struct {
			Expression string `json:"expression"`
		} `json:"params"`
	}
	if err := json.Unmarshal(data, &msg); err != nil {
		return err
	}
	var result any = map[string]any{}
	switch msg.Method {
	case "Target.createTarget":
		l.mu.Lock()
		l.created = time.Now()
		l.mu.Unlock()
		result = map[string]any{"targetId": "late"}
	case "Target.attachToTarget":
		result = map[string]any{"sessionId": "late"}
	case "Runtime.evaluate":
		l.mu.Lock()
		committed := !l.created.IsZero() && time.Since(l.created) >= l.ready
		l.mu.Unlock()
		result = map[string]any{"result": map[string]any{"value": committed && msg.Params.Expression == "Boolean(typeof globalThis.linkTest === 'object')"}}
	}
	b, err := json.Marshal(map[string]any{"id": msg.ID, "result": result})
	if err != nil {
		return err
	}
	select {
	case l.out <- b:
		return nil
	case <-l.done:
		return net.ErrClosed
	}
}

func (l *latePage) Close(websocket.StatusCode, string) error {
	l.once.Do(func() { close(l.done) })
	return nil
}

func TestHarnessWaitsForAWindowsFixturePageThatLoadsLate(t *testing.T) {
	for _, goos := range []string{"linux", "darwin"} {
		if got := pageLoadBudget(goos); got != 15*time.Second {
			t.Errorf("page load budget on %s is %s, want 15s", goos, got)
		}
	}
	ready := 16 * time.Second
	self, err := os.FindProcess(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	b := &chromeProc{client: cdp.NewClient(&latePage{ready: ready, out: make(chan []byte, 16), done: make(chan struct{})}, nil), cmd: &exec.Cmd{Process: self}}
	t.Cleanup(func() { _ = b.client.Close() })
	start := time.Now()
	if _, err := b.tryOpenPageWithin(t, "http://late.slicc.test/index.html", pageLoadBudget("windows")); err != nil {
		t.Fatalf("a fixture page that commits %s after the tab opens did not load within the Windows budget: %v", ready, err)
	}
	if took := time.Since(start); took < ready {
		t.Fatalf("the page counted as loaded after %s, before it committed", took)
	}
}
