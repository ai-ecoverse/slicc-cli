package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func stockFixture(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<!doctype html><title>stock guard</title>
<input id="name"><button id="go" onclick="document.getElementById('out').textContent='hello '+document.getElementById('name').value">Go</button>
<span id="out"></span>
<a id="pop" href="/popup" target="_blank">Open</a>`))
	})
	mux.HandleFunc("/popup", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<!doctype html><title>popup</title><p>popup</p>`))
	})
	mux.HandleFunc("/frame", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<!doctype html><title>frame</title><iframe id="f" src="/inner"></iframe>`))
	})
	mux.HandleFunc("/cross", func(w http.ResponseWriter, r *http.Request) {
		_, port, _ := strings.Cut(r.Host, ":")
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<!doctype html><title>cross</title><iframe id="x" src="http://127.0.0.1:` + port + `/inner"></iframe>`))
	})
	mux.HandleFunc("/download", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<!doctype html><title>download</title><a id="dl" href="/slow-download">Download</a>`))
	})
	mux.HandleFunc("/slow-download", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", `attachment; filename="slow.bin"`)
		w.Header().Set("Content-Length", "10485760")
		_, _ = w.Write(make([]byte, 4096))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		select {
		case <-r.Context().Done():
		case <-time.After(45 * time.Second):
		}
	})
	var countMu sync.Mutex
	counts := map[string]int{}
	mux.HandleFunc("/counter", func(w http.ResponseWriter, r *http.Request) {
		countMu.Lock()
		counts[r.URL.RawQuery]++
		n := counts[r.URL.RawQuery]
		countMu.Unlock()
		w.Header().Set("Content-Type", "text/plain")
		w.Header().Set("Cache-Control", "max-age=3600")
		_, _ = fmt.Fprint(w, n)
	})
	mux.HandleFunc("/doc", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write([]byte(`<!doctype html><title>doc</title><p>served</p>`))
	})
	mux.HandleFunc("/inner", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<!doctype html><title>inner</title><button id="ibtn">Inner</button>`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestStockClientsDriveThroughTheLinkGuard(t *testing.T) {
	env := setupProtect(t)
	fixture := stockFixture(t)
	ordinary := strings.Replace(fixture.URL, "127.0.0.1", "localhost", 1) + "/"
	protected := env.seven + "/"
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancel()
	upstream := linkGuardUpstream(ctx, t, env)
	for _, which := range []string{"playwright", "puppeteer"} {
		cmd := exec.CommandContext(ctx, requireNode(t), "testdata/stockguard.mjs", upstream, ordinary, protected, which)
		out, err := cmd.CombinedOutput()
		text := string(out)
		if err != nil || !strings.Contains(text, which+" ok") {
			t.Fatalf("%s through the link guard: %v\n%s", which, err, text)
		}
		for _, line := range strings.Split(text, "\n") {
			if strings.Contains(line, "STOCKNETWORK") || strings.Contains(line, "STOCK1250") || strings.Contains(line, "STOCKPOPUP") || strings.Contains(line, "STOCKFRAME") || strings.Contains(line, "STOCKWINDOW") || strings.Contains(line, "STOCKCONTEXT") || strings.Contains(line, "STOCKCOOKIES") {
				t.Log(line)
			}
		}
	}
}

func linkGuardUpstream(ctx context.Context, t *testing.T, env *protectEnv) string {
	t.Helper()
	var mu sync.Mutex
	var host *websocket.Conn
	clients := map[int]*websocket.Conn{}
	writers := map[int]*sync.Mutex{}
	next := 0
	writeHost := func(e playwrightEnvelope) error {
		mu.Lock()
		defer mu.Unlock()
		body, err := json.Marshal(e)
		if err != nil {
			return err
		}
		return host.Write(ctx, websocket.MessageText, body)
	}
	bridge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{OriginPatterns: []string{"*"}})
		if err != nil {
			return
		}
		defer func() { _ = conn.Close(websocket.StatusNormalClosure, "test done") }()
		conn.SetReadLimit(256 * 1024 * 1024)
		if r.URL.Path == "/host" {
			mu.Lock()
			host = conn
			mu.Unlock()
			for {
				_, raw, err := conn.Read(ctx)
				if err != nil {
					return
				}
				var e playwrightEnvelope
				if err := json.Unmarshal(raw, &e); err != nil {
					return
				}
				mu.Lock()
				client, writer := clients[e.ID], writers[e.ID]
				mu.Unlock()
				if client == nil {
					continue
				}
				if e.Error != "" {
					_ = client.Close(websocket.StatusInternalError, e.Error)
					continue
				}
				writer.Lock()
				err = client.Write(ctx, websocket.MessageText, []byte(e.Message))
				writer.Unlock()
				if err != nil {
					mu.Lock()
					delete(clients, e.ID)
					delete(writers, e.ID)
					mu.Unlock()
				}
			}
		}
		mu.Lock()
		next++
		id := next
		clients[id] = conn
		writers[id] = &sync.Mutex{}
		mu.Unlock()
		defer func() {
			_ = writeHost(playwrightEnvelope{ID: id, Close: true})
			mu.Lock()
			delete(clients, id)
			delete(writers, id)
			mu.Unlock()
		}()
		if err := writeHost(playwrightEnvelope{ID: id, Open: true}); err != nil {
			return
		}
		for {
			_, raw, err := conn.Read(ctx)
			if err != nil {
				return
			}
			if err := writeHost(playwrightEnvelope{ID: id, Message: string(raw)}); err != nil {
				return
			}
		}
	}))
	t.Cleanup(bridge.Close)
	var ready bool
	env.p.eval("linkTest.playwrightRelay("+jsArgs(strings.Replace(bridge.URL, "http", "ws", 1)+"/host", "chrome")+")", &ready)
	if !ready {
		t.Fatal("relay did not open")
	}
	return strings.Replace(bridge.URL, "http", "ws", 1) + "/cdp"
}
