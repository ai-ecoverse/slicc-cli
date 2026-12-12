package integration

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/cdp"
	"github.com/coder/websocket"
)

type probeEvent struct {
	at time.Time
	ev cdp.Event
}

type probeLog struct {
	mu  sync.Mutex
	all []probeEvent
}

func (l *probeLog) collect(sub *cdp.Subscription) {
	for ev := range sub.Events() {
		l.mu.Lock()
		l.all = append(l.all, probeEvent{time.Now(), ev})
		l.mu.Unlock()
	}
}

func (l *probeLog) mark() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.all)
}

func (l *probeLog) since(n int) []probeEvent {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]probeEvent(nil), l.all[n:]...)
}

func (l *probeLog) wait(n int, d time.Duration, ok func(probeEvent) bool) (probeEvent, bool) {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		for _, e := range l.since(n) {
			if ok(e) {
				return e, true
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	return probeEvent{}, false
}

func probeMainCommit(target, session string) func(probeEvent) bool {
	return func(e probeEvent) bool {
		if e.ev.SessionID != session || e.ev.Method != "Page.frameNavigated" {
			return false
		}
		var p struct {
			Frame struct {
				ID       string `json:"id"`
				ParentID string `json:"parentId"`
			} `json:"frame"`
		}
		return json.Unmarshal(e.ev.Params, &p) == nil && p.Frame.ID == target && p.Frame.ParentID == ""
	}
}

func probeDefaultContext(target, session string) func(probeEvent) bool {
	return func(e probeEvent) bool {
		if e.ev.SessionID != session || e.ev.Method != "Runtime.executionContextCreated" {
			return false
		}
		var p struct {
			Context struct {
				AuxData struct {
					IsDefault bool   `json:"isDefault"`
					FrameID   string `json:"frameId"`
				} `json:"auxData"`
			} `json:"context"`
		}
		return json.Unmarshal(e.ev.Params, &p) == nil && p.Context.AuxData.IsDefault && p.Context.AuxData.FrameID == target
	}
}

func probePaused(session, dest string) func(probeEvent) bool {
	return func(e probeEvent) bool {
		if e.ev.SessionID != session || e.ev.Method != "Fetch.requestPaused" {
			return false
		}
		var p struct {
			Request struct {
				URL string `json:"url"`
			} `json:"request"`
		}
		return json.Unmarshal(e.ev.Params, &p) == nil && p.Request.URL == dest
	}
}

func probeBody(marker string) string {
	return base64.StdEncoding.EncodeToString([]byte(`<!doctype html><meta charset=utf-8><link rel=icon href="data:,"><title>` + marker + `</title><p>` + marker + `</p>`))
}

func probeIndex(es []probeEvent, ok func(probeEvent) bool) int {
	for i, e := range es {
		if ok(e) {
			return i
		}
	}
	return -1
}

func TestProbeChromeContextOrder(t *testing.T) {
	b := launchBrowser(t)
	plain := plainServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	c, err := cdp.Dial(ctx, b.endpoint)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	sub := c.Subscribe()
	defer sub.Close()
	log := &probeLog{}
	go log.collect(sub)
	tally := map[string]int{}
	var gaps []string
	for i := 0; i < 15; i++ {
		for _, from := range []string{"error", "ordinary"} {
			order, gap := probeChromeOrder(ctx, t, c, log, plain.URL, from, i)
			tally[from+" "+order]++
			gaps = append(gaps, from+":"+gap)
		}
	}
	keys := make([]string, 0, len(tally))
	for k := range tally {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		t.Logf("probe: chrome order %s = %d", k, tally[k])
	}
	t.Logf("probe: chrome gaps %s", strings.Join(gaps, " "))
}

func probeChromeOrder(ctx context.Context, t *testing.T, c *cdp.Client, log *probeLog, base, from string, i int) (string, string) {
	t.Helper()
	tag := fmt.Sprintf("order-%s-%d-%d", from, i, time.Now().UnixNano())
	var created struct {
		TargetID string `json:"targetId"`
	}
	if err := c.Call(ctx, "", "Target.createTarget", map[string]any{"url": base + "/doc?n=" + tag + "-start"}, &created); err != nil {
		t.Fatal(err)
	}
	target := created.TargetID
	defer func() {
		_ = c.Call(context.Background(), "", "Target.closeTarget", map[string]any{"targetId": target}, nil)
	}()
	attach := func() string {
		var a struct {
			SessionID string `json:"sessionId"`
		}
		if err := c.Call(ctx, "", "Target.attachToTarget", map[string]any{"targetId": target, "flatten": true}, &a); err != nil {
			t.Fatal(err)
		}
		for _, m := range []string{"Page.enable", "Runtime.enable"} {
			if err := c.Call(ctx, a.SessionID, m, nil, nil); err != nil {
				t.Fatal(err)
			}
		}
		return a.SessionID
	}
	priv := attach()
	client := attach()
	time.Sleep(300 * time.Millisecond)
	if from == "error" {
		n := log.mark()
		if err := c.Call(ctx, priv, "Page.navigate", map[string]any{"url": "http://127.0.0.1:9/" + tag}, nil); err != nil {
			t.Fatal(err)
		}
		if _, ok := log.wait(n, 10*time.Second, probeMainCommit(target, priv)); !ok {
			t.Fatal("no error page commit")
		}
		time.Sleep(200 * time.Millisecond)
	}
	if err := c.Call(ctx, client, "Fetch.enable", map[string]any{"patterns": []any{map[string]any{"urlPattern": "*"}}}, nil); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Call(context.Background(), client, "Fetch.disable", nil, nil) }()
	dest := base + "/doc?n=" + tag + "-route"
	n := log.mark()
	navDone := make(chan time.Time, 1)
	go func() {
		_ = c.Call(ctx, client, "Page.navigate", map[string]any{"url": dest}, nil)
		navDone <- time.Now()
	}()
	p, ok := log.wait(n, 10*time.Second, probePaused(client, dest))
	if !ok {
		t.Fatal("no pause")
	}
	var rp struct {
		RequestID string `json:"requestId"`
	}
	_ = json.Unmarshal(p.ev.Params, &rp)
	if err := c.Call(ctx, client, "Fetch.fulfillRequest", map[string]any{"requestId": rp.RequestID, "responseCode": 200, "body": probeBody("m-" + tag)}, nil); err != nil {
		t.Fatal(err)
	}
	navAt := <-navDone
	time.Sleep(400 * time.Millisecond)
	es := log.since(n)
	nav := probeIndex(es, probeMainCommit(target, priv))
	cx := probeIndex(es, probeDefaultContext(target, priv))
	order := "no-commit"
	gap := "-"
	switch {
	case nav < 0:
	case cx < 0:
		m := log.mark()
		_ = c.Call(ctx, priv, "Runtime.evaluate", map[string]any{"expression": "document.title", "returnByValue": true}, nil)
		if _, ok := log.wait(m, 2*time.Second, probeDefaultContext(target, priv)); ok {
			order = "lazy-created-by-evaluate"
		} else {
			order = "lazy-none"
		}
	case cx < nav:
		order = "context-before-commit"
		gap = es[nav].at.Sub(es[cx].at).String()
	default:
		order = "context-after-commit"
		gap = es[cx].at.Sub(es[nav].at).String() + "/navReply:" + es[cx].at.Sub(navAt).String()
	}
	return order, gap
}

type probeContextLag struct {
	mu     sync.Mutex
	origin string
	on     bool
	held   int
}

func (l *probeContextLag) trails(data []byte) bool {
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

func probeLagProxy(t *testing.T, endpoint string, lag *probeContextLag, delay time.Duration) *httptest.Server {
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
			if lag.trails(data) {
				go func() {
					select {
					case <-time.After(delay):
					case <-ctx.Done():
						return
					}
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

func TestProbeGuardDelayedContext(t *testing.T) {
	b := launchBrowser(t)
	srv := pageServer(t)
	plain := plainServer(t)
	allowed := strings.Replace(plain.URL, "127.0.0.1", "localhost", 1)
	lag := &probeContextLag{origin: allowed}
	proxy := probeLagProxy(t, b.endpoint, lag, 400*time.Millisecond)
	env := &protectEnv{linkEnv: &linkEnv{t: t, b: b, origin: srv.URL}, plain: plain, allowed: allowed, seven: srv.URL}
	env.a = startAttach(t, "--cdp", proxy.URL, "--origin", srv.URL, "--origin", plain.URL, "--name", "it-node")
	env.p = b.openPage(t, srv.URL+"/index.html")
	env.waitUp("")
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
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
	sub := client.Subscribe()
	defer sub.Close()
	log := &probeLog{}
	go log.collect(sub)
	tally := map[string]int{}
	for i := 0; i < 6; i++ {
		for _, delayed := range []bool{false, true} {
			for k, v := range probeGuardRow(ctx, t, env, observer, client, log, lag, delayed, i) {
				tally[fmt.Sprintf("delayed=%v %s %s", delayed, k, v)]++
			}
		}
	}
	keys := make([]string, 0, len(tally))
	for k := range tally {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		t.Logf("probe: guard outcome %s = %d", k, tally[k])
	}
	for _, line := range strings.Split(env.a.stderr.String(), "\n") {
		if strings.Contains(line, "probe:") {
			t.Log(line)
		}
	}
}

func probeGuardRow(ctx context.Context, t *testing.T, env *protectEnv, observer, client *cdp.Client, log *probeLog, lag *probeContextLag, delayed bool, i int) map[string]string {
	t.Helper()
	out := map[string]string{}
	tag := fmt.Sprintf("hist-%v-%d-%d", delayed, i, time.Now().UnixNano())
	start := env.allowed + "/doc?n=" + tag + "-start"
	var created struct {
		TargetID string `json:"targetId"`
	}
	if err := observer.Call(ctx, "", "Target.createTarget", map[string]any{"url": start}, &created); err != nil {
		t.Fatal(err)
	}
	target := created.TargetID
	defer func() {
		_ = observer.Call(context.Background(), "", "Target.closeTarget", map[string]any{"targetId": target}, nil)
	}()
	var own struct {
		SessionID string `json:"sessionId"`
	}
	if err := observer.Call(ctx, "", "Target.attachToTarget", map[string]any{"targetId": target, "flatten": true}, &own); err != nil {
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
	until := func(d time.Duration, ok func() bool) bool {
		deadline := time.Now().Add(d)
		for !ok() {
			if time.Now().After(deadline) {
				return false
			}
			time.Sleep(10 * time.Millisecond)
		}
		return true
	}
	if !until(10*time.Second, func() bool { return frameURL() == start }) {
		out["setup"] = "no start page"
		return out
	}
	var attached struct {
		SessionID string `json:"sessionId"`
	}
	if err := client.Call(ctx, "", "Target.attachToTarget", map[string]any{"targetId": target, "flatten": true}, &attached); err != nil {
		out["setup"] = "attach: " + err.Error()
		return out
	}
	sid := attached.SessionID
	for _, m := range []string{"Page.enable", "Runtime.enable"} {
		if err := client.Call(ctx, sid, m, nil, nil); err != nil {
			out["setup"] = m + ": " + err.Error()
			return out
		}
	}
	failed := env.seven + "/trail/" + tag
	n := log.mark()
	if err := observer.Call(ctx, own.SessionID, "Page.navigate", map[string]any{"url": failed}, nil); err != nil {
		t.Fatal(err)
	}
	if _, ok := log.wait(n, 10*time.Second, probeMainCommit(target, sid)); !ok {
		out["setup"] = "no sealed commit on the client"
		return out
	}
	time.Sleep(300 * time.Millisecond)
	if err := client.Call(ctx, sid, "Fetch.enable", map[string]any{"patterns": []any{map[string]any{"urlPattern": "*"}}}, nil); err != nil {
		out["setup"] = "Fetch.enable: " + err.Error()
		return out
	}
	defer func() { _ = client.Call(context.Background(), sid, "Fetch.disable", nil, nil) }()
	lag.mu.Lock()
	lag.on = delayed
	lag.mu.Unlock()
	defer func() {
		lag.mu.Lock()
		lag.on = false
		lag.mu.Unlock()
	}()
	for _, hop := range []string{"first", "second", "third-immediate"} {
		dest := env.allowed + "/doc?n=" + tag + "-" + hop
		marker := "m-" + tag + "-" + hop
		n := log.mark()
		navDone := make(chan error, 1)
		go func() { navDone <- client.Call(ctx, sid, "Page.navigate", map[string]any{"url": dest}, nil) }()
		p, ok := log.wait(n, 10*time.Second, probePaused(sid, dest))
		if !ok {
			out[hop] = "no pause"
			return out
		}
		var rp struct {
			RequestID string `json:"requestId"`
		}
		_ = json.Unmarshal(p.ev.Params, &rp)
		if err := client.Call(ctx, sid, "Fetch.fulfillRequest", map[string]any{"requestId": rp.RequestID, "responseCode": 200, "body": probeBody(marker)}, nil); err != nil {
			out[hop] = "fulfill: " + err.Error()
			return out
		}
		if err := <-navDone; err != nil {
			out[hop] = "navigate: " + err.Error()
			return out
		}
		if hop != "third-immediate" && !until(10*time.Second, func() bool { return frameURL() == dest && title() == marker }) {
			out[hop] = "observer never saw the page"
			return out
		}
		began := time.Now()
		var r struct {
			Result struct {
				Value string `json:"value"`
			} `json:"result"`
		}
		err := client.Call(ctx, sid, "Runtime.evaluate", map[string]any{"expression": "document.title", "returnByValue": true}, &r)
		ms := time.Since(began).Milliseconds()
		switch {
		case err != nil:
			out[hop] = fmt.Sprintf("refused(%s) fast=%v", err.Error(), ms < 50)
		case r.Result.Value == marker:
			out[hop] = fmt.Sprintf("ok slow=%v", ms >= 50)
		default:
			out[hop] = "wrong value " + r.Result.Value
		}
		ctxSeen := probeIndex(log.since(n), probeDefaultContext(target, sid)) >= 0
		out[hop+"-client-context-seen"] = fmt.Sprint(ctxSeen)
	}
	return out
}
