package integration

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/cdp"
	"github.com/ai-ecoverse/slicc-cli/internal/framebuster"
	"github.com/coder/websocket"
)

var framebusterRead = cdp.EvaluateOptions{ReturnByValue: true}

type fbWire struct {
	idx     int
	command bool
	method  string
	target  string
	frameID string
	request string
	url     string
	keys    []string
	refused bool
}

type fbStep struct {
	gate   chan struct{}
	refuse []byte
	lag    time.Duration
}

type fbTap struct {
	mu       sync.Mutex
	conns    int
	sessions map[string]string
	pending  map[string]string
	wire     []fbWire
	gated    string
	gate     chan struct{}
	slow     func(fbWire) bool
	lag      time.Duration
	late     map[string]bool
	failing  func(fbWire) bool
	fails    int
}

func framebusterTap(t *testing.T, endpoint string) (*httptest.Server, *fbTap) {
	t.Helper()
	tap := &fbTap{sessions: map[string]string{}, pending: map[string]string{}, late: map[string]bool{}}
	mux := http.NewServeMux()
	upstream := func() (string, error) {
		resp, err := http.Get(endpoint + "/json/version")
		if err != nil {
			return "", err
		}
		defer func() { _ = resp.Body.Close() }()
		var version struct {
			URL string `json:"webSocketDebuggerUrl"`
		}
		err = json.NewDecoder(resp.Body).Decode(&version)
		return version.URL, err
	}
	mux.HandleFunc("/json/version", func(w http.ResponseWriter, r *http.Request) {
		var version map[string]any
		resp, err := http.Get(endpoint + "/json/version")
		if err != nil {
			http.Error(w, "unavailable", http.StatusBadGateway)
			return
		}
		defer func() { _ = resp.Body.Close() }()
		if json.NewDecoder(resp.Body).Decode(&version) != nil {
			http.Error(w, "invalid version", http.StatusBadGateway)
			return
		}
		version["webSocketDebuggerUrl"] = "ws://" + r.Host + "/browser"
		_ = json.NewEncoder(w).Encode(version)
	})
	mux.HandleFunc("/json/list", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("[]")) })
	mux.HandleFunc("/browser", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		u, err := upstream()
		if err != nil {
			return
		}
		up, _, err := websocket.Dial(ctx, u, nil)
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
		tap.mu.Lock()
		tap.conns++
		conn := tap.conns
		tap.mu.Unlock()
		go func() {
			defer cancel()
			for {
				kind, data, err := down.Read(ctx)
				if err != nil {
					return
				}
				step := tap.record(conn, true, data)
				if step.gate != nil {
					select {
					case <-step.gate:
					case <-ctx.Done():
						return
					}
				}
				if step.refuse != nil {
					if down.Write(ctx, kind, step.refuse) != nil {
						return
					}
					continue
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
			if step := tap.record(conn, false, data); step.lag > 0 {
				go func() {
					select {
					case <-time.After(step.lag):
						_ = down.Write(ctx, kind, data)
					case <-ctx.Done():
					}
				}()
				continue
			}
			if down.Write(ctx, kind, data) != nil {
				return
			}
		}
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, tap
}

func (tp *fbTap) record(conn int, command bool, data []byte) fbStep {
	var m struct {
		ID      int64                      `json:"id"`
		Method  string                     `json:"method"`
		Session string                     `json:"sessionId"`
		Params  map[string]json.RawMessage `json:"params"`
		Result  struct {
			SessionID string `json:"sessionId"`
		} `json:"result"`
	}
	if json.Unmarshal(data, &m) != nil {
		return fbStep{}
	}
	str := func(key string) string {
		var v string
		_ = json.Unmarshal(m.Params[key], &v)
		return v
	}
	var nested struct {
		TargetID string `json:"targetId"`
		URL      string `json:"url"`
	}
	tp.mu.Lock()
	defer tp.mu.Unlock()
	key := fmt.Sprintf("%d/%d", conn, m.ID)
	switch {
	case command && m.Method == "Target.attachToTarget":
		tp.pending[key] = str("targetId")
		return fbStep{}
	case !command && m.Method == "" && m.ID != 0:
		if target, ok := tp.pending[key]; ok {
			delete(tp.pending, key)
			if m.Result.SessionID != "" {
				tp.sessions[fmt.Sprintf("%d/%s", conn, m.Result.SessionID)] = target
			}
		}
		if tp.late[key] {
			delete(tp.late, key)
			return fbStep{lag: tp.lag}
		}
		return fbStep{}
	case !command && m.Method == "Target.attachedToTarget":
		_ = json.Unmarshal(m.Params["targetInfo"], &nested)
		tp.sessions[fmt.Sprintf("%d/%s", conn, str("sessionId"))] = nested.TargetID
		return fbStep{}
	case command && (strings.HasPrefix(m.Method, "Fetch.") || m.Method == "Page.navigate" || m.Method == "Target.detachFromTarget"):
	case !command && m.Method == "Fetch.requestPaused":
		_ = json.Unmarshal(m.Params["request"], &nested)
	default:
		return fbStep{}
	}
	session := m.Session
	if m.Method == "Target.detachFromTarget" {
		session = str("sessionId")
	}
	w := fbWire{idx: len(tp.wire), command: command, method: m.Method, target: tp.sessions[fmt.Sprintf("%d/%s", conn, session)], frameID: str("frameId"), request: str("requestId"), url: str("url")}
	if nested.URL != "" {
		w.url = nested.URL
	}
	for k := range m.Params {
		w.keys = append(w.keys, k)
	}
	slices.Sort(w.keys)
	step := fbStep{}
	switch {
	case command && tp.fails > 0 && tp.failing != nil && tp.failing(w):
		tp.fails--
		w.refused = true
		reply := map[string]any{"id": m.ID, "error": map[string]any{"code": -32000, "message": "refused by the recording proxy"}}
		if m.Session != "" {
			reply["sessionId"] = m.Session
		}
		step.refuse, _ = json.Marshal(reply)
	case command && tp.slow != nil && tp.slow(w):
		tp.late[key] = true
	case command && m.Method == "Fetch.enable" && tp.gate != nil && w.target == tp.gated:
		step.gate = tp.gate
	}
	tp.wire = append(tp.wire, w)
	return step
}

func (tp *fbTap) delay(lag time.Duration, pred func(fbWire) bool) func() {
	tp.mu.Lock()
	tp.slow, tp.lag = pred, lag
	tp.mu.Unlock()
	return func() {
		tp.mu.Lock()
		tp.slow = nil
		tp.mu.Unlock()
	}
}

func (tp *fbTap) fail(n int, pred func(fbWire) bool) {
	tp.mu.Lock()
	tp.failing, tp.fails = pred, n
	tp.mu.Unlock()
}

func (tp *fbTap) mark() int {
	tp.mu.Lock()
	defer tp.mu.Unlock()
	return len(tp.wire)
}

func (tp *fbTap) hold(target string) func() {
	gate := make(chan struct{})
	tp.mu.Lock()
	tp.gated, tp.gate = target, gate
	tp.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			tp.mu.Lock()
			tp.gate = nil
			tp.mu.Unlock()
			close(gate)
		})
	}
}

func (tp *fbTap) find(from int, pred func(fbWire) bool) []fbWire {
	tp.mu.Lock()
	defer tp.mu.Unlock()
	var out []fbWire
	for _, w := range tp.wire[min(from, len(tp.wire)):] {
		if pred(w) {
			out = append(out, w)
		}
	}
	return out
}

func (tp *fbTap) await(t *testing.T, from int, what string, pred func(fbWire) bool) fbWire {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if got := tp.find(from, pred); len(got) > 0 {
			return got[0]
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("the node never sent %s", what)
	return fbWire{}
}

func (tp *fbTap) answers(from int, paused []fbWire) []fbWire {
	ids := map[string]bool{}
	for _, p := range paused {
		ids[p.request] = true
	}
	return tp.find(from, func(w fbWire) bool { return w.command && ids[w.request] && strings.HasPrefix(w.method, "Fetch.") })
}

func (tp *fbTap) dump(from int) string {
	var b strings.Builder
	for _, w := range tp.find(from, func(fbWire) bool { return true }) {
		fmt.Fprintf(&b, "%d %t %s target=%s frame=%s req=%s url=%s keys=%v refused=%t\n", w.idx, w.command, w.method, w.target, w.frameID, w.request, w.url, w.keys, w.refused)
	}
	return b.String()
}

type fbSlow struct {
	mu      sync.Mutex
	hits    map[string]int
	arrived chan struct{}
	release chan struct{}
	first   sync.Once
	done    sync.Once
}

func (s *fbSlow) serve(w http.ResponseWriter, r *http.Request, body string) {
	tag := r.URL.Query().Get("tag")
	s.mu.Lock()
	s.hits[tag]++
	n := s.hits[tag]
	s.mu.Unlock()
	if n == 1 {
		s.first.Do(func() { close(s.arrived) })
		select {
		case <-s.release:
		case <-r.Context().Done():
			return
		case <-time.After(60 * time.Second):
		}
	}
	w.Header().Set("Content-Type", "text/html")
	w.Header().Set("X-Frame-Options", "DENY")
	_, _ = fmt.Fprint(w, body)
}

func (s *fbSlow) count(tag string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hits[tag]
}

func (s *fbSlow) let() { s.done.Do(func() { close(s.release) }) }

func framebusterFixture(t *testing.T) (*httptest.Server, *fbSlow) {
	t.Helper()
	slow := &fbSlow{hits: map[string]int{}, arrived: make(chan struct{}), release: make(chan struct{})}
	t.Cleanup(slow.let)
	files := http.FileServer(http.Dir(filepath.Join("testdata", "link")))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tag := r.URL.Query().Get("tag")
		_, port, _ := strings.Cut(r.Host, ":")
		body := fmt.Sprintf(`<!doctype html><body><p id="t">%s</p>`, tag)
		switch r.URL.Path {
		case "/seven":
			w.Header().Set("Content-Type", "text/html")
			w.Header().Set("X-Frame-Options", "SAMEORIGIN")
			_, _ = fmt.Fprint(w, `<!doctype html><body><script type="module" src="/page.js"></script>`)
		case "/plain":
			w.Header().Set("Content-Type", "text/html")
			_, _ = fmt.Fprint(w, body)
		case "/slow":
			slow.serve(w, r, body)
		case "/ordinary":
			w.Header().Set("Content-Type", "text/html")
			_, _ = fmt.Fprint(w, `<!doctype html><body>`)
		case "/deny":
			w.Header().Set("Content-Type", "text/html")
			w.Header().Set("X-Frame-Options", "DENY")
			_, _ = fmt.Fprint(w, body)
		case "/ancestors":
			w.Header().Set("Content-Type", "text/html")
			w.Header().Set("Content-Security-Policy", "frame-ancestors 'none'")
			_, _ = fmt.Fprint(w, body)
		case "/kept":
			w.Header().Set("Content-Type", "text/html")
			w.Header().Set("Content-Security-Policy", "script-src 'none'; frame-ancestors 'none'")
			_, _ = fmt.Fprint(w, body+`<script>document.body.dataset.ran = '1'</script>`)
		case "/gzip":
			w.Header().Set("Content-Type", "text/html")
			w.Header().Set("X-Frame-Options", "DENY")
			w.Header().Set("Content-Encoding", "gzip")
			gz := gzip.NewWriter(w)
			_, _ = fmt.Fprint(gz, body)
			_ = gz.Close()
		case "/redirect":
			http.Redirect(w, r, "/deny?tag="+tag, http.StatusFound)
		case "/nest":
			w.Header().Set("Content-Type", "text/html")
			w.Header().Set("X-Frame-Options", "DENY")
			_, _ = fmt.Fprintf(w, `%s<iframe data-slicc-framebuster src="http://nested.third.test:%s/deny?tag=%s-inner"></iframe>`, body, port, tag)
		default:
			files.ServeHTTP(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, slow
}

type framebusterBrowser struct {
	t *testing.T
	b *chromeProc
}

func (fb framebusterBrowser) state(tag string) (string, string) {
	fb.t.Helper()
	return fb.settled(tag, func(string) bool { return true })
}

func (fb framebusterBrowser) eventually(tag, state string) string {
	fb.t.Helper()
	got, id := fb.settled(tag, func(got string) bool { return got == state })
	if got != state {
		fb.t.Errorf("frame %s: %s, want %s", tag, got, state)
	}
	return id
}

func (fb framebusterBrowser) settled(tag string, done func(string) bool) (string, string) {
	fb.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	want := "tag=" + tag
	last := ""
	for ctx.Err() == nil {
		var res struct {
			TargetInfos []struct {
				TargetID string `json:"targetId"`
				Type     string `json:"type"`
				URL      string `json:"url"`
			} `json:"targetInfos"`
		}
		if err := fb.b.client.Call(ctx, "", "Target.getTargets", nil, &res); err != nil {
			fb.t.Fatal(err)
		}
		for _, info := range res.TargetInfos {
			if info.Type != "iframe" || !strings.HasSuffix(info.URL, want) {
				continue
			}
			s, err := fb.b.client.Attach(ctx, info.TargetID)
			if err != nil {
				continue
			}
			var got struct {
				Text string `json:"text"`
				Href string `json:"href"`
				Ran  string `json:"ran"`
			}
			err = s.Evaluate(ctx, "({text: document.getElementById('t')?.textContent ?? '', href: location.href, ran: document.body?.dataset.ran ?? ''})", framebusterRead, &got)
			dctx, dcancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = s.Detach(dctx)
			dcancel()
			if err != nil {
				continue
			}
			state := ""
			switch {
			case got.Text == tag:
				state = "loaded" + got.Ran
			case strings.HasPrefix(got.Href, "chrome-error:"):
				state = "refused"
			}
			if state != "" && done(state) {
				return state, info.TargetID
			}
			last = got.Href
		}
		time.Sleep(100 * time.Millisecond)
	}
	fb.t.Fatalf("frame %s never settled (last %q)", tag, last)
	return "", ""
}

func (fb framebusterBrowser) want(tag, state string) string {
	fb.t.Helper()
	got, id := fb.state(tag)
	if got != state {
		fb.t.Errorf("frame %s: %s, want %s", tag, got, state)
	}
	return id
}

const addFrames = `((frames) => {
	for (const f of frames) {
		const el = document.createElement('iframe');
		el.setAttribute('data-fb-row', '');
		if (f.mark) el.setAttribute('data-slicc-framebuster', '');
		let parent = document.body;
		if (f.shadow) {
			const host = document.createElement('div');
			host.setAttribute('data-fb-row', '');
			document.body.appendChild(host);
			parent = host.attachShadow({mode: 'closed'});
		}
		if (f.sandbox) {
			const box = document.createElement('iframe');
			box.setAttribute('sandbox', 'allow-scripts');
			box.setAttribute('data-fb-row', '');
			box.srcdoc = '<iframe data-slicc-framebuster src="' + f.src + '"></iframe>';
			parent.appendChild(box);
			continue;
		}
		el.src = f.src;
		parent.appendChild(el);
	}
	return true;
})`

func TestFramebusterLiftsFramingOnlyForMarkedFramesInTheSevenTab(t *testing.T) {
	if findChrome() == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("CI Chrome required")
		}
		t.Skip(harnessChromeNotice)
	}
	fixture, slow := framebusterFixture(t)
	port := fixture.URL[strings.LastIndexByte(fixture.URL, ':')+1:]
	seven := "http://seven.protected.test:" + port
	vault := "http://vault.secret.test:" + port
	ordinary := "http://page.ordinary.test:" + port
	framed := "http://frame.other.test:" + port
	b := launchBrowserOn(t, 0, "--site-per-process", "--disable-features=LocalNetworkAccessChecks", "--unsafely-treat-insecure-origin-as-secure="+seven, "--host-resolver-rules=MAP *.test 127.0.0.1")
	proxy, tap := framebusterTap(t, b.endpoint)
	host := b.openPage(t, seven+"/seven")
	tab := host.target
	env := &linkEnv{t: t, b: b, origin: seven, p: host}
	env.a = startAttach(t, "--cdp", proxy.URL, "--origin", seven, "--origin", vault, "--name", "framebuster-node")
	env.waitUp("")
	var hello struct {
		Caps     []string       `json:"caps"`
		Browsers []helloBrowser `json:"browsers"`
	}
	env.p.eval("linkTest.ready()", &hello)
	if !slices.Contains(hello.Caps, framebuster.Cap) {
		t.Fatalf("HELLO caps %v lack %s", hello.Caps, framebuster.Cap)
	}
	if len(hello.Browsers) != 1 {
		t.Fatalf("browsers %+v", hello.Browsers)
	}
	fb := framebusterBrowser{t: t, b: b}
	var ok bool
	add := func(frames []map[string]any) { host.eval(addFrames+"("+jsArgs(frames)+")", &ok) }
	history := func() int {
		var n int
		host.eval("history.length", &n)
		return n
	}
	method := func(name, target string) func(fbWire) bool {
		return func(w fbWire) bool { return w.method == name && (target == "" || w.target == target) }
	}
	pausedFor := func(tag string) func(fbWire) bool {
		return func(w fbWire) bool { return w.method == "Fetch.requestPaused" && strings.HasSuffix(w.url, "tag="+tag) }
	}
	failNode := func() {
		if t.Failed() {
			t.Fatalf("node:\n%s\nwire:\n%s", env.a.stderr.String(), tap.dump(0))
		}
	}

	add([]map[string]any{{"src": framed + "/deny?tag=inert-xfo"}, {"src": framed + "/plain?tag=inert-plain"}})
	fb.want("inert-xfo", "refused")
	fb.want("inert-plain", "loaded")
	if got := tap.find(0, func(w fbWire) bool { return w.method == "Fetch.enable" || w.method == "Fetch.requestPaused" }); len(got) > 0 {
		t.Errorf("an attach without a marked frame enabled Fetch or paused a response: %+v", got)
	}
	failNode()

	before := history()
	armed := tap.mark()
	add([]map[string]any{{"src": framed + "/deny?tag=fb-xfo", "mark": true}})
	xfo := fb.eventually("fb-xfo", "loaded")
	if got := tap.find(armed, method("Fetch.enable", tab)); len(got) != 1 {
		t.Errorf("the first marked frame sent %d Fetch.enable on the seven tab, want 1", len(got))
	}
	reloads := tap.find(armed, method("Page.navigate", ""))
	if len(reloads) != 1 || reloads[0].frameID != xfo || !strings.HasSuffix(reloads[0].url, "tag=fb-xfo") {
		t.Errorf("the first marked frame's reloads: %+v, want one Page.navigate of frame %s", reloads, xfo)
	} else if lifted := tap.answers(reloads[0].idx, tap.find(reloads[0].idx, pausedFor("fb-xfo"))); !slices.ContainsFunc(lifted, func(w fbWire) bool { return w.method == "Fetch.fulfillRequest" }) {
		t.Errorf("the reload of the first marked frame wasn't fulfilled: %+v", lifted)
	}
	if after := history(); after != before {
		t.Errorf("the reload changed the seven tab's history length from %d to %d", before, after)
	}
	failNode()

	later := tap.mark()
	add([]map[string]any{
		{"src": framed + "/ancestors?tag=fb-csp", "mark": true},
		{"src": framed + "/kept?tag=fb-kept", "mark": true},
		{"src": framed + "/gzip?tag=fb-gzip", "mark": true},
		{"src": framed + "/redirect?tag=fb-redirect", "mark": true},
		{"src": framed + "/deny?tag=fb-shadow", "mark": true, "shadow": true},
		{"src": framed + "/nest?tag=fb-nest", "mark": true},
		{"src": framed + "/deny?tag=plain-xfo"},
		{"src": framed + "/ancestors?tag=plain-csp"},
		{"src": framed + "/plain?tag=plain-ok"},
		{"src": framed + "/deny?tag=sprinkle", "sandbox": true},
		{"src": vault + "/deny?tag=vault", "mark": true},
	})
	other := b.openTarget(t, ordinary+"/ordinary")
	other.eval("new Promise((r) => { const go = () => document.body ? r(true) : setTimeout(go, 50); go() })", &ok)
	other.eval(addFrames+"("+jsArgs([]map[string]any{{"src": framed + "/deny?tag=elsewhere", "mark": true}})+")", &ok)

	fb.want("fb-csp", "loaded")
	fb.want("fb-kept", "loaded")
	fb.want("fb-gzip", "loaded")
	fb.want("fb-redirect", "loaded")
	fb.want("fb-shadow", "loaded")
	fb.want("fb-nest", "loaded")
	fb.want("fb-nest-inner", "refused")
	fb.want("plain-xfo", "refused")
	fb.want("plain-csp", "refused")
	fb.want("plain-ok", "loaded")
	fb.want("sprinkle", "refused")
	fb.want("vault", "refused")
	fb.want("elsewhere", "refused")
	if got := tap.find(later, method("Page.navigate", "")); len(got) > 0 {
		t.Errorf("frames marked while armed were reloaded: %+v", got)
	}
	for _, tag := range []string{"plain-xfo", "plain-csp", "plain-ok"} {
		paused := tap.find(later, pausedFor(tag))
		if len(paused) == 0 {
			t.Errorf("%s: no paused response while armed", tag)
			continue
		}
		for _, a := range tap.answers(later, paused) {
			if a.method != "Fetch.continueRequest" || !slices.Equal(a.keys, []string{"requestId"}) {
				t.Errorf("%s: answered with %s %v, want an unchanged Fetch.continueRequest", tag, a.method, a.keys)
			}
		}
	}
	if got := tap.find(later, pausedFor("elsewhere")); len(got) > 0 {
		t.Errorf("a frame in another tab was paused: %+v", got)
	}
	failNode()

	t.Run("later-navigation", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		s, err := b.client.Attach(ctx, xfo)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = s.Detach(context.Background()) }()
		if err := s.Evaluate(ctx, "location.href = '/ancestors?tag=fb-next'", framebusterRead, nil); err != nil {
			t.Fatal(err)
		}
		fb := framebusterBrowser{t: t, b: b}
		fb.want("fb-next", "loaded")
		host.eval(`(() => { document.querySelector('iframe[src$="tag=fb-next"], iframe[src$="tag=fb-xfo"]').removeAttribute('data-slicc-framebuster'); return true })()`, &ok)
		if err := s.Evaluate(ctx, "location.href = '/deny?tag=fb-unmarked'", framebusterRead, nil); err != nil {
			t.Fatal(err)
		}
		fb.want("fb-unmarked", "refused")
	})

	t.Run("guard-sees-an-ordinary-frame", func(t *testing.T) {
		_, id := fb.state("fb-csp")
		var row struct {
			Listed bool   `json:"listed"`
			Type   string `json:"type"`
			URL    string `json:"url"`
			Attach struct {
				OK    bool   `json:"ok"`
				Error string `json:"error"`
			} `json:"attach"`
			Reads map[string]any `json:"reads"`
			Seven struct {
				OK    bool   `json:"ok"`
				Error string `json:"error"`
			} `json:"seven"`
		}
		var raw json.RawMessage
		env.p.evalWithin("linkTest.framebuster("+jsArgs(map[string]any{"browser": hello.Browsers[0].ID, "frame": id, "seven": host.target})+")", &raw, 60*time.Second)
		if err := json.Unmarshal(raw, &row); err != nil {
			t.Fatal(err)
		}
		if !row.Listed || row.Type != "iframe" || !strings.HasSuffix(row.URL, "tag=fb-csp") || !row.Attach.OK {
			t.Fatalf("the framebuster frame isn't an ordinary iframe target through the guard: %s\nguard:\n%s", raw, guardLines(env.a))
		}
		if row.Reads["text"] != "fb-csp" || row.Reads["parent"] != "blocked" || row.Reads["top"] != "blocked" {
			t.Fatalf("reads in the framebuster frame through the guard: %s", raw)
		}
		if row.Seven.OK || !strings.Contains(row.Seven.Error, "slicc: refused") {
			t.Fatalf("the seven tab became reachable: %s", raw)
		}
	})

	t.Run("last-marked-frame-removed-disarms", func(t *testing.T) {
		gone := tap.mark()
		host.eval(`(() => { document.querySelectorAll('[data-fb-row]').forEach((e) => e.remove()); return true })()`, &ok)
		off := tap.await(t, gone, "Fetch.disable on the seven tab", method("Fetch.disable", tab))
		add([]map[string]any{{"src": framed + "/deny?tag=after-xfo"}, {"src": framed + "/plain?tag=after-plain"}})
		fb := framebusterBrowser{t: t, b: b}
		fb.want("after-xfo", "refused")
		fb.want("after-plain", "loaded")
		if got := tap.find(off.idx, func(w fbWire) bool {
			return w.method == "Fetch.requestPaused" || w.method == "Fetch.enable"
		}); len(got) > 0 {
			t.Errorf("after the last marked frame was removed: %+v", got)
		}
		if t.Failed() {
			t.Fatalf("node:\n%s\nwire:\n%s", env.a.stderr.String(), tap.dump(gone))
		}
	})

	t.Run("in-flight-first-frame-is-reloaded", func(t *testing.T) {
		start := tap.mark()
		before := history()
		release := tap.hold(tab)
		defer release()
		defer slow.let()
		add([]map[string]any{{"src": framed + "/slow?tag=race", "mark": true}})
		select {
		case <-slow.arrived:
		case <-time.After(30 * time.Second):
			t.Fatal("the marked frame's request never reached the server")
		}
		release()
		enable := tap.await(t, start, "Fetch.enable on the seven tab", method("Fetch.enable", tab))
		reload := tap.await(t, enable.idx, "a reload of the marked frame", method("Page.navigate", ""))
		slow.let()
		fb := framebusterBrowser{t: t, b: b}
		race := fb.eventually("race", "loaded")
		if reload.frameID != race || !strings.HasSuffix(reload.url, "tag=race") {
			t.Errorf("reloaded %+v, want frame %s", reload, race)
		}
		if got := tap.find(start, method("Page.navigate", "")); len(got) != 1 {
			t.Errorf("%d reloads, want one: %+v", len(got), got)
		}
		if got := tap.find(start, pausedFor("race")); len(got) == 0 || got[0].idx < reload.idx {
			t.Errorf("paused race responses %+v; want only ones after the reload at %d", got, reload.idx)
		}
		if n := slow.count("race"); n < 2 {
			t.Errorf("the server saw %d requests for the in-flight frame, want the first and the reload", n)
		}
		if after := history(); after != before {
			t.Errorf("the reload changed the seven tab's history length from %d to %d", before, after)
		}
		if t.Failed() {
			t.Fatalf("node:\n%s\nwire:\n%s", env.a.stderr.String(), tap.dump(start))
		}
	})

	t.Run("slow-cleanup-and-a-failed-disable-still-disarm", func(t *testing.T) {
		fb := framebusterBrowser{t: t, b: b}
		race := fb.eventually("race", "loaded")
		tap.await(t, 0, "Fetch.enable on the marked frame's iframe target", method("Fetch.enable", race))
		start := tap.mark()
		undo := tap.delay(4*time.Second, func(w fbWire) bool {
			return w.target != "" && w.target != tab && (w.method == "Fetch.disable" || w.method == "Target.detachFromTarget")
		})
		defer undo()
		tap.fail(1, method("Fetch.disable", tab))
		host.eval(`(() => { const el = document.querySelector('iframe[src$="tag=race"]'); el.removeAttribute('data-slicc-framebuster'); el.src = el.src.replace('/slow?tag=race', '/plain?tag=race-plain'); return true })()`, &ok)
		off := tap.await(t, start, "a retried Fetch.disable on the seven tab", func(w fbWire) bool {
			return w.method == "Fetch.disable" && w.target == tab && !w.refused
		})
		if got := tap.find(start, func(w fbWire) bool {
			return w.method == "Fetch.disable" && w.target == tab && w.refused && w.idx < off.idx
		}); len(got) != 1 {
			t.Errorf("refused Fetch.disable on the seven tab before the retry: %+v, want one", got)
		}
		tap.await(t, start, "Fetch.disable on the marked frame's iframe target", method("Fetch.disable", race))
		tap.await(t, start, "a detach from the marked frame's iframe target", method("Target.detachFromTarget", race))
		fb.want("race-plain", "loaded")
		add([]map[string]any{{"src": framed + "/deny?tag=retried-xfo"}})
		fb.eventually("retried-xfo", "refused")
		if got := tap.find(off.idx, func(w fbWire) bool {
			return w.method == "Fetch.enable" || w.method == "Fetch.requestPaused" && w.target == tab
		}); len(got) > 0 {
			t.Errorf("after the retried Fetch.disable: %+v", got)
		}
		undo()
		rearm := tap.mark()
		add([]map[string]any{{"src": framed + "/deny?tag=rearmed", "mark": true}})
		fb.eventually("rearmed", "loaded")
		if got := tap.find(rearm, method("Fetch.enable", tab)); len(got) != 1 {
			t.Errorf("the re-arm sent %d Fetch.enable on the seven tab, want 1", len(got))
		}
		if t.Failed() {
			t.Fatalf("node:\n%s\nwire:\n%s", env.a.stderr.String(), tap.dump(start))
		}
	})

	t.Run("seven-tab-left-seven", func(t *testing.T) {
		left := tap.mark()
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := host.session.Call(ctx, "Page.navigate", map[string]any{"url": ordinary + "/ordinary"}, nil); err != nil {
			t.Fatal(err)
		}
		host.eval("new Promise((r) => { const go = () => document.body && location.href.endsWith('/ordinary') ? r(true) : setTimeout(go, 50); go() })", &ok)
		off := tap.await(t, left, "Fetch.disable on the seven tab", method("Fetch.disable", tab))
		add([]map[string]any{{"src": framed + "/deny?tag=left", "mark": true}})
		fb := framebusterBrowser{t: t, b: b}
		fb.want("left", "refused")
		if got := tap.find(off.idx, func(w fbWire) bool {
			return w.method == "Fetch.requestPaused" || w.method == "Fetch.enable"
		}); len(got) > 0 {
			t.Errorf("after the tab left seven: %+v", got)
		}
	})
}

func TestFramebusterReloadsEveryFrameMarkedWhenItArms(t *testing.T) {
	if findChrome() == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("CI Chrome required")
		}
		t.Skip(harnessChromeNotice)
	}
	fixture, _ := framebusterFixture(t)
	port := fixture.URL[strings.LastIndexByte(fixture.URL, ':')+1:]
	seven := "http://seven.protected.test:" + port
	framed := "http://frame.other.test:" + port
	b := launchBrowserOn(t, 0, "--site-per-process", "--disable-features=LocalNetworkAccessChecks", "--unsafely-treat-insecure-origin-as-secure="+seven, "--host-resolver-rules=MAP *.test 127.0.0.1")
	proxy, tap := framebusterTap(t, b.endpoint)
	host := b.openPage(t, seven+"/seven")
	tab := host.target
	marked := []string{"together-xfo", "together-csp", "together-gzip", "together-kept"}
	var ok bool
	host.eval(addFrames+"("+jsArgs([]map[string]any{
		{"src": framed + "/deny?tag=together-xfo", "mark": true},
		{"src": framed + "/ancestors?tag=together-csp", "mark": true},
		{"src": framed + "/gzip?tag=together-gzip", "mark": true},
		{"src": framed + "/kept?tag=together-kept", "mark": true},
		{"src": framed + "/deny?tag=together-plain"},
	})+")", &ok)
	fb := framebusterBrowser{t: t, b: b}
	for _, tag := range append(slices.Clone(marked), "together-plain") {
		fb.eventually(tag, "refused")
	}
	if t.Failed() {
		t.FailNow()
	}

	env := &linkEnv{t: t, b: b, origin: seven, p: host}
	env.a = startAttach(t, "--cdp", proxy.URL, "--origin", seven, "--name", "framebuster-together")
	env.waitUp("")
	frames := map[string]string{}
	for _, tag := range marked {
		frames[fb.eventually(tag, "loaded")] = tag
	}
	fb.want("together-plain", "refused")
	if got := tap.find(0, func(w fbWire) bool { return w.method == "Fetch.enable" && w.target == tab }); len(got) != 1 {
		t.Errorf("%d Fetch.enable on the seven tab, want 1: %+v", len(got), got)
	}
	reloads := map[string]int{}
	for _, w := range tap.find(0, func(w fbWire) bool { return w.method == "Page.navigate" }) {
		if frames[w.frameID] == "" {
			t.Errorf("reloaded a frame that isn't one of the marked ones: %+v", w)
			continue
		}
		reloads[w.frameID]++
	}
	for id, tag := range frames {
		if reloads[id] > 1 {
			t.Errorf("frame %s was reloaded %d times, want at most once", tag, reloads[id])
		}
	}
	if t.Failed() {
		t.Fatalf("node:\n%s\nwire:\n%s", env.a.stderr.String(), tap.dump(0))
	}
}

const addLate = `((names) => {
	for (const [name, src] of Object.entries(names)) {
		const el = document.createElement('iframe');
		el.dataset.late = name;
		el.src = src;
		document.body.appendChild(el);
	}
	return true;
})`

const steerLate = `((name, src, mark) => {
	const el = document.querySelector('iframe[data-late="' + name + '"]');
	if (mark) el.setAttribute('data-slicc-framebuster', '');
	else el.removeAttribute('data-slicc-framebuster');
	if (src) el.src = src;
	else el.remove();
	return true;
})`

func TestFramebusterLiftsAFrameMarkedAfterItBecameAnOutOfProcessIframe(t *testing.T) {
	if findChrome() == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("CI Chrome required")
		}
		t.Skip(harnessChromeNotice)
	}
	fixture, slow := framebusterFixture(t)
	port := fixture.URL[strings.LastIndexByte(fixture.URL, ':')+1:]
	seven := "http://seven.protected.test:" + port
	vault := "http://vault.secret.test:" + port
	framed := "http://frame.other.test:" + port
	b := launchBrowserOn(t, 0, "--site-per-process", "--disable-features=LocalNetworkAccessChecks", "--unsafely-treat-insecure-origin-as-secure="+seven, "--host-resolver-rules=MAP *.test 127.0.0.1")
	proxy, tap := framebusterTap(t, b.endpoint)
	host := b.openPage(t, seven+"/seven")
	tab := host.target
	env := &linkEnv{t: t, b: b, origin: seven, p: host}
	env.a = startAttach(t, "--cdp", proxy.URL, "--origin", seven, "--origin", vault, "--name", "framebuster-late")
	env.waitUp("")
	fb := framebusterBrowser{t: t, b: b}
	var ok bool
	steer := func(name, src string, mark bool) { host.eval(steerLate+"("+jsArgs(name, src, mark)+")", &ok) }
	method := func(name, target string) func(fbWire) bool {
		return func(w fbWire) bool { return w.method == name && (target == "" || w.target == target) }
	}
	pausedFor := func(tag string) func(fbWire) bool {
		return func(w fbWire) bool { return w.method == "Fetch.requestPaused" && strings.HasSuffix(w.url, "tag="+tag) }
	}
	touches := func(target string) func(fbWire) bool {
		return func(w fbWire) bool { return w.target == target }
	}
	fulfilled := func(from int, tag string) bool {
		return slices.ContainsFunc(tap.answers(from, tap.find(from, pausedFor(tag))), func(w fbWire) bool { return w.method == "Fetch.fulfillRequest" })
	}
	failNode := func(from int) {
		if t.Failed() {
			t.Fatalf("node:\n%s\nwire:\n%s", env.a.stderr.String(), tap.dump(from))
		}
	}

	host.eval(addLate+"("+jsArgs(map[string]string{
		"first":  framed + "/plain?tag=late-first",
		"second": framed + "/plain?tag=late-second",
		"plain":  framed + "/plain?tag=late-plain",
		"lag":    framed + "/plain?tag=late-lag",
		"guard":  framed + "/plain?tag=late-guard",
	})+")", &ok)
	first := fb.want("late-first", "loaded")
	second := fb.want("late-second", "loaded")
	plain := fb.want("late-plain", "loaded")
	lag := fb.want("late-lag", "loaded")
	guard := fb.want("late-guard", "loaded")
	if got := tap.find(0, func(w fbWire) bool { return w.method == "Fetch.enable" || w.method == "Fetch.requestPaused" }); len(got) > 0 {
		t.Errorf("unmarked out-of-process frames enabled Fetch or paused a response: %+v", got)
	}
	failNode(0)

	arm := tap.mark()
	steer("first", framed+"/deny?tag=late-first-deny", true)
	if id := fb.eventually("late-first-deny", "loaded"); id != first {
		t.Errorf("the frame marked first is target %s, want %s", id, first)
	}
	if got := tap.find(arm, method("Fetch.enable", tab)); len(got) != 1 {
		t.Errorf("marking an out-of-process frame sent %d Fetch.enable on the seven tab, want 1", len(got))
	}
	if got := tap.find(arm, method("Page.navigate", "")); len(got) != 1 || got[0].frameID != first || !strings.HasSuffix(got[0].url, "tag=late-first-deny") {
		t.Errorf("reloads after marking an out-of-process frame while disarmed: %+v, want one of frame %s to its new src", got, first)
	}
	if !fulfilled(arm, "late-first-deny") {
		t.Error("the frame marked while disarmed wasn't fulfilled")
	}
	failNode(arm)

	quiet := tap.mark()
	steer("plain", framed+"/deny?tag=late-plain-deny", false)
	fb.want("late-plain-deny", "refused")
	if got := tap.find(0, touches(plain)); len(got) > 0 {
		t.Errorf("the node touched an unmarked out-of-process frame: %+v", got)
	}
	if got := tap.find(quiet, pausedFor("late-plain-deny")); len(got) > 0 {
		t.Errorf("an unmarked out-of-process frame's navigation was paused: %+v", got)
	}
	failNode(quiet)

	late := tap.mark()
	steer("second", framed+"/deny?tag=late-second-deny", true)
	if id := fb.eventually("late-second-deny", "loaded"); id != second {
		t.Errorf("the frame marked while armed is target %s, want %s", id, second)
	}
	if got := tap.find(late, method("Fetch.enable", second)); len(got) != 1 {
		t.Errorf("%d Fetch.enable on the frame marked while armed, want 1", len(got))
	}
	if got := tap.find(late, method("Page.navigate", "")); len(got) != 1 || got[0].frameID != second || got[0].target != second || !strings.HasSuffix(got[0].url, "tag=late-second-deny") {
		t.Errorf("reloads after marking an out-of-process frame while armed: %+v, want one of frame %s on its own session", got, second)
	}
	if !fulfilled(late, "late-second-deny") {
		t.Error("the frame marked while armed wasn't fulfilled")
	}
	if got := tap.find(late, method("Fetch.enable", tab)); len(got) > 0 {
		t.Errorf("marking a frame while armed sent Fetch.enable on the seven tab: %+v", got)
	}
	failNode(late)

	unmark := tap.mark()
	steer("second", framed+"/deny?tag=late-second-unmarked", false)
	fb.want("late-second-unmarked", "refused")
	let := tap.await(t, unmark, "a detach from the unmarked frame's iframe target", method("Target.detachFromTarget", second))
	if fulfilled(unmark, "late-second-unmarked") {
		t.Error("the unmarked frame's document was fulfilled")
	}
	steer("second", framed+"/deny?tag=late-second-after", false)
	fb.want("late-second-after", "refused")
	before := map[string]bool{}
	for _, w := range tap.find(unmark, pausedFor("late-second-unmarked")) {
		before[w.request] = true
	}
	if got := tap.find(let.idx+1, func(w fbWire) bool { return w.target == second && !before[w.request] }); len(got) > 0 {
		t.Errorf("the node touched the frame after it lost its marker: %+v", got)
	}
	if got := tap.find(unmark, pausedFor("late-second-after")); len(got) > 0 {
		t.Errorf("a navigation of the unmarked frame was paused: %+v", got)
	}
	if got := tap.find(unmark, method("Page.navigate", "")); len(got) > 0 {
		t.Errorf("the unmarked frame was reloaded: %+v", got)
	}
	failNode(unmark)

	again := tap.mark()
	steer("second", framed+"/ancestors?tag=late-second-again", true)
	fb.eventually("late-second-again", "loaded")
	if got := tap.find(again, method("Page.navigate", second)); len(got) != 1 || !strings.HasSuffix(got[0].url, "tag=late-second-again") {
		t.Errorf("reloads after marking the frame again: %+v, want one", got)
	}
	failNode(again)

	lagged := tap.mark()
	undo := tap.delay(time.Second, func(w fbWire) bool { return w.method == "Fetch.enable" && w.target == lag })
	steer("lag", framed+"/deny?tag=late-lag-new", true)
	tap.await(t, lagged, "Fetch.enable on the frame marked with a slow answer", method("Fetch.enable", lag))
	fb.eventually("late-lag-new", "loaded")
	undo()
	if got := tap.find(lagged, method("Page.navigate", "")); len(got) != 1 || got[0].frameID != lag || !strings.HasSuffix(got[0].url, "tag=late-lag-new") {
		t.Errorf("reloads while the frame's own Fetch.enable was slow: %+v, want one of frame %s to the src seven set", got, lag)
	}
	failNode(lagged)

	guarded := tap.mark()
	steer("guard", vault+"/slow?tag=late-guard-vault", true)
	tap.await(t, guarded, "Fetch.enable on the frame marked on its way to the vault", method("Fetch.enable", guard))
	time.Sleep(time.Second)
	if got := tap.find(guarded, method("Page.navigate", "")); len(got) > 0 {
		t.Errorf("a frame marked on its way to a protected page was reloaded: %+v", got)
	}
	slow.let()
	fb.want("late-guard-vault", "refused")
	if fulfilled(guarded, "late-guard-vault") {
		t.Error("the vault's document was fulfilled")
	}
	failNode(guarded)

	gone := tap.mark()
	steer("second", "", true)
	steer("plain", framed+"/gzip?tag=late-plain-marked", true)
	fb.eventually("late-plain-marked", "loaded")
	if got := tap.find(gone, method("Fetch.disable", tab)); len(got) > 0 {
		t.Errorf("removing an attached marked frame disarmed the tab while another was marked: %+v", got)
	}
	steer("first", "", true)
	steer("plain", "", true)
	steer("lag", "", true)
	steer("guard", "", true)
	off := tap.await(t, gone, "Fetch.disable on the seven tab", method("Fetch.disable", tab))
	host.eval(addLate+"("+jsArgs(map[string]string{"after": framed + "/deny?tag=late-after"})+")", &ok)
	fb.want("late-after", "refused")
	if got := tap.find(off.idx, func(w fbWire) bool { return w.method == "Fetch.enable" || w.method == "Fetch.requestPaused" }); len(got) > 0 {
		t.Errorf("after the last marked frame was removed: %+v", got)
	}
	failNode(gone)
}

func TestFramebusterArmsWhileTheSevenTabStallsFetchDisable(t *testing.T) {
	if findChrome() == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("CI Chrome required")
		}
		t.Skip(harnessChromeNotice)
	}
	fixture, _ := framebusterFixture(t)
	port := fixture.URL[strings.LastIndexByte(fixture.URL, ':')+1:]
	seven := "http://seven.protected.test:" + port
	framed := "http://frame.other.test:" + port
	b := launchBrowserOn(t, 0, "--site-per-process", "--disable-features=LocalNetworkAccessChecks", "--unsafely-treat-insecure-origin-as-secure="+seven, "--host-resolver-rules=MAP *.test 127.0.0.1")
	proxy, tap := framebusterTap(t, b.endpoint)
	host := b.openPage(t, seven+"/seven")
	tab := host.target
	env := &linkEnv{t: t, b: b, origin: seven, p: host}
	env.a = startAttach(t, "--cdp", proxy.URL, "--origin", seven, "--name", "framebuster-stall")
	env.waitUp("")
	fb := framebusterBrowser{t: t, b: b}
	var ok bool
	add := func(names map[string]string) { host.eval(addLate+"("+jsArgs(names)+")", &ok) }
	marked := func(name, src string) {
		host.eval(`((name, src) => { const el = document.createElement('iframe'); el.dataset.late = name; el.setAttribute('data-slicc-framebuster', ''); el.src = src; document.body.appendChild(el); return true })(`+jsArgs(name, src)+`)`, &ok)
	}
	method := func(name, target string) func(fbWire) bool {
		return func(w fbWire) bool { return w.method == name && (target == "" || w.target == target) }
	}
	failNode := func() {
		if t.Failed() {
			t.Fatalf("node:\n%s\nwire:\n%s", env.a.stderr.String(), tap.dump(0))
		}
	}

	marked("armed", framed+"/deny?tag=stall-armed")
	fb.eventually("stall-armed", "loaded")
	tap.await(t, 0, "Fetch.enable on the seven tab", method("Fetch.enable", tab))
	failNode()

	undo := tap.delay(5*time.Second, method("Fetch.disable", tab))
	defer undo()
	gone := tap.mark()
	host.eval(`(() => { document.querySelector('iframe[data-late="armed"]').remove(); return true })()`, &ok)
	tap.await(t, gone, "Fetch.disable on the seven tab", method("Fetch.disable", tab))
	add(map[string]string{
		"plain-1": framed + "/deny?tag=stall-plain-1",
		"plain-2": framed + "/deny?tag=stall-plain-2",
		"plain-3": framed + "/deny?tag=stall-plain-3",
		"plain-4": framed + "/deny?tag=stall-plain-4",
	})
	start := time.Now()
	armed := tap.mark()
	marked("next", framed+"/deny?tag=stall-next")
	enable := tap.await(t, armed, "Fetch.enable on the seven tab while its Fetch.disable stalls", method("Fetch.enable", tab))
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("a marked frame took %s to arm the node while the tab stalled Fetch.disable, want at most 5s", took)
	}
	fb.eventually("stall-next", "loaded")
	time.Sleep(3 * time.Second)
	if got := tap.find(enable.idx, method("Fetch.disable", tab)); len(got) > 0 {
		t.Errorf("an owed Fetch.disable reached the seven tab after the node armed again: %+v", got)
	}
	for i := 1; i <= 4; i++ {
		fb.want(fmt.Sprintf("stall-plain-%d", i), "refused")
	}
	failNode()

	undo()
	off := tap.mark()
	host.eval(`(() => { document.querySelectorAll('iframe[data-late]').forEach((e) => e.remove()); return true })()`, &ok)
	tap.await(t, off, "Fetch.disable on the seven tab", method("Fetch.disable", tab))
	failNode()
}

func TestFramebusterDisablesTheTabWhenItRearmsDuringASlowCleanup(t *testing.T) {
	if findChrome() == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("CI Chrome required")
		}
		t.Skip(harnessChromeNotice)
	}
	fixture, _ := framebusterFixture(t)
	port := fixture.URL[strings.LastIndexByte(fixture.URL, ':')+1:]
	seven := "http://seven.protected.test:" + port
	framed := "http://frame.other.test:" + port
	b := launchBrowserOn(t, 0, "--site-per-process", "--disable-features=LocalNetworkAccessChecks", "--unsafely-treat-insecure-origin-as-secure="+seven, "--host-resolver-rules=MAP *.test 127.0.0.1")
	proxy, tap := framebusterTap(t, b.endpoint)
	host := b.openPage(t, seven+"/seven")
	tab := host.target
	env := &linkEnv{t: t, b: b, origin: seven, p: host}
	env.a = startAttach(t, "--cdp", proxy.URL, "--origin", seven, "--name", "framebuster-cleanup")
	env.waitUp("")
	fb := framebusterBrowser{t: t, b: b}
	var ok bool
	marked := func(name, src string) {
		host.eval(`((name, src) => { const el = document.createElement('iframe'); el.dataset.late = name; el.setAttribute('data-slicc-framebuster', ''); el.src = src; document.body.appendChild(el); return true })(`+jsArgs(name, src)+`)`, &ok)
	}
	remove := func(name string) {
		host.eval(`((name) => { document.querySelector('iframe[data-late="' + name + '"]').remove(); return true })(`+jsArgs(name)+`)`, &ok)
	}
	method := func(name, target string) func(fbWire) bool {
		return func(w fbWire) bool { return w.method == name && (target == "" || w.target == target) }
	}
	failNode := func() {
		if t.Failed() {
			t.Fatalf("node:\n%s\nwire:\n%s", env.a.stderr.String(), tap.dump(0))
		}
	}

	marked("slow", framed+"/deny?tag=cleanup-slow")
	slow := fb.eventually("cleanup-slow", "loaded")
	tap.await(t, 0, "Fetch.enable on the marked frame's iframe target", method("Fetch.enable", slow))
	failNode()

	undo := tap.delay(10*time.Second, func(w fbWire) bool {
		return w.target == slow && (w.method == "Fetch.disable" || w.method == "Target.detachFromTarget")
	})
	defer undo()
	gone := tap.mark()
	remove("slow")
	first := tap.await(t, gone, "Fetch.disable on the seven tab", method("Fetch.disable", tab))
	tap.await(t, gone, "Fetch.disable on the marked frame's iframe target", method("Fetch.disable", slow))
	held := time.Now()
	marked("next", framed+"/deny?tag=cleanup-next")
	rearm := tap.await(t, first.idx, "Fetch.enable on the seven tab", method("Fetch.enable", tab))
	remove("next")
	if took := time.Since(held); took > 3500*time.Millisecond {
		t.Fatalf("the rearm and the disarm took %s, longer than the held iframe session's cleanup", took)
	}
	off := tap.await(t, rearm.idx, "Fetch.disable on the seven tab after the rearmed node lost its last marked frame", method("Fetch.disable", tab))
	undo()
	host.eval(addLate+"("+jsArgs(map[string]string{"after": framed + "/deny?tag=cleanup-after"})+")", &ok)
	fb.want("cleanup-after", "refused")
	if got := tap.find(off.idx, func(w fbWire) bool { return w.method == "Fetch.enable" || w.method == "Fetch.requestPaused" }); len(got) > 0 {
		t.Errorf("after the last marked frame went away again: %+v", got)
	}
	failNode()
}

func TestFramebusterLiftsOnlyFrameAncestors(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"frame-ancestors 'none'", ""},
		{"default-src 'self'; frame-ancestors 'none'; script-src 'self'", "default-src 'self'; script-src 'self'"},
		{"FRAME-ANCESTORS https://a.test ; img-src *", "img-src *"},
		{"frame-ancestors 'self', script-src 'none'", "script-src 'none'"},
		{"script-src 'none', frame-ancestors 'none'; img-src 'none'", "script-src 'none', img-src 'none'"},
		{"frame-ancestors\t'none';  upgrade-insecure-requests", "upgrade-insecure-requests"},
	} {
		got, changed := framebuster.LiftPolicy(c.in)
		if !changed || got != c.want {
			t.Errorf("LiftPolicy(%q) = %q, %t; want %q", c.in, got, changed, c.want)
		}
	}
	for _, in := range []string{"default-src 'self'", "script-src 'self' frame-ancestors.test", "sandbox allow-scripts"} {
		if got, changed := framebuster.LiftPolicy(in); changed || got != in {
			t.Errorf("LiftPolicy(%q) = %q, %t; want it unchanged", in, got, changed)
		}
	}
	headers := []framebuster.Header{
		{Name: "Content-Type", Value: "text/html"},
		{Name: "X-Frame-Options", Value: "DENY"},
		{Name: "x-frame-options", Value: "SAMEORIGIN"},
		{Name: "Content-Security-Policy", Value: "frame-ancestors 'none'"},
		{Name: "content-security-policy", Value: "script-src 'self'; frame-ancestors 'none'"},
		{Name: "Content-Security-Policy-Report-Only", Value: "frame-ancestors 'self'; report-uri /r"},
		{Name: "Content-Encoding", Value: "gzip"},
		{Name: "Content-Length", Value: "42"},
		{Name: "Set-Cookie", Value: "a=b"},
	}
	if !framebuster.Refuses(headers) {
		t.Fatal("Refuses: false for X-Frame-Options and frame-ancestors")
	}
	want := []framebuster.Header{
		{Name: "Content-Type", Value: "text/html"},
		{Name: "content-security-policy", Value: "script-src 'self'"},
		{Name: "Content-Security-Policy-Report-Only", Value: "report-uri /r"},
		{Name: "Set-Cookie", Value: "a=b"},
	}
	if got := framebuster.Lift(headers); !slices.Equal(got, want) {
		t.Fatalf("Lift = %+v, want %+v", got, want)
	}
	for _, hs := range [][]framebuster.Header{
		{{Name: "Content-Type", Value: "text/html"}},
		{{Name: "Content-Security-Policy", Value: "default-src 'self'"}},
		{{Name: "Content-Security-Policy-Report-Only", Value: "frame-ancestors 'none'"}},
	} {
		if framebuster.Refuses(hs) {
			t.Errorf("Refuses(%+v) = true for a response that allows framing", hs)
		}
	}
}

const (
	biosCommit = "504c5e8fb5d90b1ecd1ba204b13351107d92d9e7"
	biosWorker = "eba91becd99fbb55e32cff67d549d068644a5185d6f73e2e7b8dec120dadafba"
)

func biosServiceWorker(t *testing.T) map[string][]byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://codeload.github.com/ai-ecoverse/slicc-bios/tar.gz/"+biosCommit, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("fetch slicc-bios at %s: %v", biosCommit, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("fetch slicc-bios at %s: %s", biosCommit, resp.Status)
	}
	gz, err := gzip.NewReader(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		_, name, _ := strings.Cut(h.Name, "/")
		rest, inSW := strings.CutPrefix(name, "src/sw/")
		worker := name == "src/sw.js" || inSW && strings.HasSuffix(rest, ".js") && !strings.Contains(rest, "/")
		if h.Typeflag != tar.TypeReg || !worker {
			continue
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		files["/"+strings.TrimPrefix(name, "src/")] = data
	}
	sum := sha256.Sum256(files["/sw.js"])
	if got := hex.EncodeToString(sum[:]); got != biosWorker {
		t.Fatalf("slicc-bios %s src/sw.js has sha256 %s, want %s", biosCommit, got, biosWorker)
	}
	return files
}

const isolatedSeven = `<!doctype html><meta charset="utf-8"><body><script type="module" src="/opt/agent/link/page.js"></script>`

const installSeven = `(async (html) => {
	const reg = await navigator.serviceWorker.register('/sw.js', { type: 'module', scope: '/' });
	await navigator.serviceWorker.ready;
	for (let i = 0; i < 200 && reg.active?.state !== 'activated'; i++) await new Promise((r) => setTimeout(r, 50));
	const root = await navigator.storage.getDirectory();
	const os = await root.getDirectoryHandle('os', { create: true });
	const file = await os.getFileHandle('index.html', { create: true });
	const w = await file.createWritable();
	await w.write(html);
	await w.close();
	const bytes = new TextEncoder().encode(html);
	const m = await import('/sw/integrity.js');
	const sha256 = await m.sha256(bytes);
	const store = await m.openIntegrity();
	await m.withWriter(async () => {
		await store.record('fixture', [{ path: '/os/index.html', size: bytes.byteLength, sha256 }]);
		await store.bump('os');
	});
	return reg.active?.state ?? 'none';
})`

var probeCookies = []string{
	"lax_host=1; Path=/; SameSite=Lax",
	"def_host=1; Path=/",
	"strict_host=1; Path=/; SameSite=Strict",
	"none_host=1; Path=/; SameSite=None; Secure",
	"none_dom=1; Path=/; Domain=other.test; SameSite=None; Secure",
	"lax_dom=1; Path=/; Domain=other.test; SameSite=Lax",
	"none_persist=1; Path=/; SameSite=None; Secure; Max-Age=3600",
	"__Host-none=1; Path=/; SameSite=None; Secure",
	"part=1; Path=/; SameSite=None; Secure; Partitioned",
}

var (
	signedIn  = []string{"__Host-none", "js_none", "none_dom", "none_host", "none_persist"}
	signedOut = []string{"def_host", "lax_dom", "lax_host", "part", "strict_host"}
)

const gif = "GIF89a\x01\x00\x01\x00\x80\x00\x00\x00\x00\x00\xff\xff\xff!\xf9\x04\x01\x00\x00\x00\x00,\x00\x00\x00\x00\x01\x00\x01\x00\x00\x02\x02D\x01\x00;"

func probeCookieNames(r *http.Request) []string {
	names := []string{}
	for _, c := range r.Cookies() {
		names = append(names, c.Name)
	}
	slices.Sort(names)
	return names
}

func isolationFixture(t *testing.T, worker map[string][]byte) (*httptest.Server, *httptest.Server) {
	t.Helper()
	link := http.StripPrefix("/opt/agent/link", http.FileServer(http.Dir(filepath.Join("testdata", "link"))))
	probe := http.FileServer(http.Dir(filepath.Join("testdata", "framebuster")))
	var tlsURL string
	origin := func(host string) string { return "https://" + host + tlsURL[strings.LastIndexByte(tlsURL, ':'):] }
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, _ := strings.Cut(r.Host, ":")
		q := r.URL.Query()
		if v := q.Get("corp"); v != "" {
			w.Header().Set("Cross-Origin-Resource-Policy", v)
		}
		if v := q.Get("coep"); v != "" {
			w.Header().Set("Cross-Origin-Embedder-Policy", v)
		}
		if strings.HasPrefix(host, "seven.") {
			switch {
			case r.URL.Path == "/setup":
				w.Header().Set("Content-Type", "text/html")
				_, _ = fmt.Fprint(w, `<!doctype html><body>setup`)
			case worker[r.URL.Path] != nil:
				w.Header().Set("Content-Type", "text/javascript")
				_, _ = w.Write(worker[r.URL.Path])
			case strings.HasPrefix(r.URL.Path, "/opt/agent/link/"):
				link.ServeHTTP(w, r)
			default:
				http.NotFound(w, r)
			}
			return
		}
		switch r.URL.Path {
		case "/blank":
			w.Header().Set("Content-Type", "text/html")
			_, _ = fmt.Fprint(w, `<!doctype html><body>`)
		case "/login":
			for _, c := range probeCookies {
				w.Header().Add("Set-Cookie", c)
			}
			w.Header().Set("Content-Type", "text/html")
			_, _ = fmt.Fprint(w, `<!doctype html><body><script>document.cookie = 'js_none=1; Path=/; SameSite=None; Secure'; localStorage.setItem('session', 'signed-in'); document.body.dataset.done = '1'</script>`)
		case "/probe":
			if q.Get("xfo") != "" {
				w.Header().Set("X-Frame-Options", "DENY")
			}
			if q.Get("setc") != "" {
				w.Header().Add("Set-Cookie", "fr_none=1; Path=/; SameSite=None; Secure")
				w.Header().Add("Set-Cookie", "fr_lax=1; Path=/; SameSite=Lax")
			}
			nest := ""
			if q.Get("nest") != "" {
				nest = fmt.Sprintf(`<iframe data-slicc-framebuster src="%s/probe?xfo=1&tag=%s-inner"></iframe>`, origin("cdn.third.test"), q.Get("tag"))
			}
			names, _ := json.Marshal(probeCookieNames(r))
			hosts, _ := json.Marshal(map[string]string{"same": origin(host), "site": origin("cdn.other.test"), "cross": origin("cdn.third.test")})
			w.Header().Set("Content-Type", "text/html")
			_, _ = fmt.Fprintf(w, `<!doctype html><body><p id="t">%s</p><script type="application/json" id="cookies">%s</script><script type="application/json" id="hosts">%s</script><script src="/probe.js"></script>%s`, q.Get("tag"), names, hosts, nest)
		case "/probe.js":
			probe.ServeHTTP(w, r)
		case "/inner":
			w.Header().Set("Content-Type", "text/html")
			_, _ = fmt.Fprint(w, `<!doctype html><body><script>parent.postMessage('ok', '*')</script>`)
		case "/pixel.gif":
			w.Header().Set("Content-Type", "image/gif")
			_, _ = fmt.Fprint(w, gif)
		case "/private.gif":
			if !slices.Contains(probeCookieNames(r), q.Get("need")) {
				http.Error(w, "signed out", http.StatusForbidden)
				return
			}
			w.Header().Set("Content-Type", "image/gif")
			_, _ = fmt.Fprint(w, gif)
		case "/probe-script.js":
			w.Header().Set("Content-Type", "text/javascript")
			_, _ = fmt.Fprint(w, "globalThis.probeScript = 'ran'")
		case "/whoami":
			if o := r.Header.Get("Origin"); o != "" {
				w.Header().Set("Access-Control-Allow-Origin", o)
				w.Header().Set("Access-Control-Allow-Credentials", "true")
			}
			_, _ = fmt.Fprint(w, strings.Join(probeCookieNames(r), ","))
		default:
			http.NotFound(w, r)
		}
	})
	plain := httptest.NewServer(handler)
	t.Cleanup(plain.Close)
	secure := httptest.NewTLSServer(handler)
	t.Cleanup(secure.Close)
	tlsURL = secure.URL
	return plain, secure
}

type isolationRow struct {
	State string
	Probe map[string]any
}

func (r isolationRow) server() []string {
	names := []string{}
	if list, ok := r.Probe["server"].([]any); ok {
		for _, n := range list {
			if s, ok := n.(string); ok {
				names = append(names, s)
			}
		}
	}
	return names
}

func (fb framebusterBrowser) probe(tag string) isolationRow {
	fb.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	want := "tag=" + tag
	for ctx.Err() == nil {
		var res struct {
			TargetInfos []struct {
				TargetID string `json:"targetId"`
				Type     string `json:"type"`
				URL      string `json:"url"`
			} `json:"targetInfos"`
		}
		if err := fb.b.client.Call(ctx, "", "Target.getTargets", nil, &res); err != nil {
			fb.t.Fatal(err)
		}
		for _, info := range res.TargetInfos {
			if info.Type != "iframe" || !strings.HasSuffix(info.URL, want) {
				continue
			}
			s, err := fb.b.client.Attach(ctx, info.TargetID)
			if err != nil {
				continue
			}
			var got struct {
				Probe string `json:"probe"`
				Href  string `json:"href"`
			}
			err = s.Evaluate(ctx, "({probe: document.body?.dataset.probe ?? '', href: location.href})", framebusterRead, &got)
			dctx, dcancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = s.Detach(dctx)
			dcancel()
			switch {
			case err != nil:
			case strings.HasPrefix(got.Href, "chrome-error:"):
				return isolationRow{State: "refused"}
			case got.Probe != "":
				row := isolationRow{State: "loaded"}
				_ = json.Unmarshal([]byte(got.Probe), &row.Probe)
				return row
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	fb.t.Fatalf("frame %s never settled", tag)
	return isolationRow{}
}

func (fb framebusterBrowser) wantProbe(tag, state string) isolationRow {
	fb.t.Helper()
	row := fb.probe(tag)
	raw, _ := json.Marshal(row.Probe)
	fb.t.Logf("%s: %s %s", tag, row.State, raw)
	if row.State != state {
		fb.t.Fatalf("frame %s: %s, want %s", tag, row.State, state)
	}
	return row
}

func wantFields(t *testing.T, row isolationRow, want map[string]string) {
	t.Helper()
	for k, v := range want {
		if got := fmt.Sprint(row.Probe[k]); got != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
}

const addIsolated = `((frames) => {
	for (const f of frames) {
		const el = document.createElement('iframe');
		if (f.mark) el.setAttribute('data-slicc-framebuster', '');
		if (f.credentialless) el.credentialless = true;
		el.src = f.src;
		document.body.appendChild(el);
	}
	return true;
})`

func TestFramebusterLoadsAMarkedFrameCredentialedUnderSevensServiceWorkerIsolation(t *testing.T) {
	if findChrome() == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("CI Chrome required")
		}
		t.Skip(harnessChromeNotice)
	}
	worker := biosServiceWorker(t)
	plain, secure := isolationFixture(t, worker)
	port := plain.URL[strings.LastIndexByte(plain.URL, ':')+1:]
	tport := secure.URL[strings.LastIndexByte(secure.URL, ':')+1:]
	seven := "http://seven.protected.test:" + port
	framed := "https://frame.other.test:" + tport
	vault := "https://vault.secret.test:" + tport
	ordinary := "https://page.ordinary.test:" + tport
	b := launchBrowserOn(t, 0, "--site-per-process", "--ignore-certificate-errors", "--disable-features=LocalNetworkAccessChecks", "--unsafely-treat-insecure-origin-as-secure="+seven, "--host-resolver-rules=MAP *.test 127.0.0.1")
	setup := b.openTarget(t, seven+"/setup")
	setup.waitFor("location.pathname === '/setup' && document.readyState === 'complete'", 15*time.Second)
	var state string
	setup.eval(installSeven+"("+jsArgs(isolatedSeven)+")", &state)
	if state != "activated" {
		t.Fatalf("slicc-bios's service worker is %s, want activated", state)
	}
	login := b.openTarget(t, framed+"/login")
	login.waitFor("document.body?.dataset.done", 15*time.Second)
	host := b.openPage(t, seven+"/os/index.html")
	var head struct {
		COI     bool       `json:"coi"`
		Headers [][]string `json:"headers"`
	}
	host.eval(`(async () => { const r = await fetch(location.href); return { coi: crossOriginIsolated, headers: [...r.headers] } })()`, &head)
	served := map[string]string{}
	for _, h := range head.Headers {
		served[h[0]] = h[1]
	}
	if !head.COI || served["cross-origin-embedder-policy"] != "require-corp" || served["cross-origin-opener-policy"] != "same-origin" || served["x-served-from"] != "opfs" {
		t.Fatalf("seven's page isn't isolated by slicc-bios's service worker: %+v", head)
	}
	var ok bool
	add := func(p *page, frames ...map[string]any) { p.eval(addIsolated+"("+jsArgs(frames)+")", &ok) }
	jar := func() []string {
		var res struct {
			Cookies []struct {
				Name string `json:"name"`
			} `json:"cookies"`
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := host.session.Call(ctx, "Network.getCookies", map[string]any{"urls": []string{framed + "/"}}, &res); err != nil {
			t.Fatal(err)
		}
		names := []string{}
		for _, c := range res.Cookies {
			names = append(names, c.Name)
		}
		return names
	}

	t.Run("without-the-node-a-plain-frame-is-refused-by-isolation-and-a-credentialless-one-loads-signed-out", func(t *testing.T) {
		fb := framebusterBrowser{t: t, b: b}
		add(host, map[string]any{"src": framed + "/probe?tag=iso-plain"}, map[string]any{"src": framed + "/probe?tag=iso-credentialless", "credentialless": true})
		fb.wantProbe("iso-plain", "refused")
		if got := fb.wantProbe("iso-credentialless", "loaded").server(); len(got) > 0 {
			t.Errorf("a credentialless frame sent cookies %v", got)
		}
	})

	a := startAttach(t, "--cdp", b.endpoint, "--origin", seven, "--origin", vault, "--name", "framebuster-isolation")
	env := &linkEnv{t: t, b: b, origin: seven, p: host, a: a}
	env.waitUp("")
	failNode := func() {
		if t.Failed() {
			t.Fatalf("node:\n%s", a.stderr.String())
		}
	}

	t.Run("marked-frame-loads-signed-in-with-samesite-none-cookies-but-not-lax-default-strict-or-partitioned", func(t *testing.T) {
		fb := framebusterBrowser{t: t, b: b}
		add(host, map[string]any{"src": framed + "/probe?xfo=1&tag=signed-in", "mark": true})
		row := fb.wantProbe("signed-in", "loaded")
		got := row.server()
		for _, name := range signedIn {
			if !slices.Contains(got, name) {
				t.Errorf("the framed document's request lacked %s: %v", name, got)
			}
		}
		for _, name := range signedOut {
			if slices.Contains(got, name) {
				t.Errorf("the framed document's request carried %s: %v", name, got)
			}
		}
		wantFields(t, row, map[string]string{"doc": strings.Join(signedIn, ","), "ls": "", "coi": "false"})
	})
	failNode()

	t.Run("marked-frame-subresources-same-origin-and-no-cors-cross-origin-load-credentialed-cross-origin-no-cors-and-plain-nested-frames-do-not", func(t *testing.T) {
		fb := framebusterBrowser{t: t, b: b}
		add(host, map[string]any{"src": framed + "/probe?xfo=1&tag=subresources", "mark": true})
		row := fb.wantProbe("subresources", "loaded")
		wantFields(t, row, map[string]string{
			"imgSame": "ok", "imgSite": "ok", "imgCross": "ok", "scriptCross": "ok",
			"imgPrivateSame": "ok", "imgPrivateSameLax": "error", "imgPrivateSite": "error", "imgPrivateSiteCorp": "error",
			"fetchSame": "200:" + strings.Join(signedIn, ","), "fetchSite": "200:none_dom",
			"frameSame": "blocked", "frameCrossCoep": "ok",
		})
	})
	failNode()

	t.Run("marked-frame-without-framing-headers-loads", func(t *testing.T) {
		fb := framebusterBrowser{t: t, b: b}
		add(host, map[string]any{"src": framed + "/probe?tag=no-framing", "mark": true})
		if got := fb.wantProbe("no-framing", "loaded").server(); !slices.Equal(got, signedIn) {
			t.Errorf("cookies %v, want %v", got, signedIn)
		}
	})
	failNode()

	t.Run("marked-frame-keeps-the-sites-require-corp", func(t *testing.T) {
		fb := framebusterBrowser{t: t, b: b}
		add(host, map[string]any{"src": framed + "/probe?xfo=1&coep=require-corp&tag=require-corp", "mark": true})
		wantFields(t, fb.wantProbe("require-corp", "loaded"), map[string]string{"imgCross": "error", "imgCrossCorp": "ok", "scriptCross": "error", "imgPrivateSiteCorp": "ok"})
	})
	failNode()

	t.Run("marked-frame-replaces-the-sites-corp-same-origin", func(t *testing.T) {
		fb := framebusterBrowser{t: t, b: b}
		add(host, map[string]any{"src": framed + "/probe?corp=same-origin&tag=corp-same-origin", "mark": true})
		fb.wantProbe("corp-same-origin", "loaded")
	})
	failNode()

	t.Run("marked-frame-stores-a-samesite-none-cookie-it-sets-but-not-a-lax-one", func(t *testing.T) {
		fb := framebusterBrowser{t: t, b: b}
		add(host, map[string]any{"src": framed + "/probe?xfo=1&setc=1&tag=sets-cookies", "mark": true})
		fb.wantProbe("sets-cookies", "loaded")
		names := jar()
		if !slices.Contains(names, "fr_none") || slices.Contains(names, "fr_lax") {
			t.Errorf("cookies after the framed page set fr_none and fr_lax: %v", names)
		}
	})
	failNode()

	t.Run("unregistered-frames-keep-their-headers", func(t *testing.T) {
		fb := framebusterBrowser{t: t, b: b}
		add(host,
			map[string]any{"src": framed + "/probe?xfo=1&tag=plain-xfo"},
			map[string]any{"src": framed + "/probe?tag=plain-none"},
			map[string]any{"src": framed + "/probe?coep=credentialless&corp=cross-origin&tag=plain-self-isolated"},
		)
		fb.wantProbe("plain-xfo", "refused")
		fb.wantProbe("plain-none", "refused")
		fb.wantProbe("plain-self-isolated", "loaded")
		add(host, map[string]any{"src": framed + "/probe?xfo=1&nest=1&tag=nest", "mark": true})
		fb.wantProbe("nest", "loaded")
		fb.wantProbe("nest-inner", "refused")
		add(host, map[string]any{"src": vault + "/probe?xfo=1&tag=vault", "mark": true})
		fb.wantProbe("vault", "refused")
		other := b.openTarget(t, ordinary+"/blank")
		other.waitFor("location.pathname === '/blank' && document.readyState === 'complete'", 15*time.Second)
		add(other, map[string]any{"src": framed + "/probe?xfo=1&tag=elsewhere", "mark": true})
		fb.wantProbe("elsewhere", "refused")
	})
	failNode()
}

func TestFramebusterIsolatesOnlyWhatSevensEmbedderPolicyNeeds(t *testing.T) {
	coep := framebuster.Header{Name: "Cross-Origin-Embedder-Policy", Value: "credentialless"}
	corp := framebuster.Header{Name: "Cross-Origin-Resource-Policy", Value: "cross-origin"}
	html := framebuster.Header{Name: "Content-Type", Value: "text/html"}
	for _, c := range []struct {
		in, want []framebuster.Header
	}{
		{[]framebuster.Header{html}, []framebuster.Header{html, coep, corp}},
		{[]framebuster.Header{html, {Name: "cross-origin-embedder-policy", Value: "require-corp; report-to=\"e\""}}, []framebuster.Header{html, {Name: "cross-origin-embedder-policy", Value: "require-corp; report-to=\"e\""}, corp}},
		{[]framebuster.Header{{Name: "Cross-Origin-Embedder-Policy", Value: "credentialless"}, {Name: "Cross-Origin-Resource-Policy", Value: "same-origin"}}, []framebuster.Header{coep, corp}},
		{[]framebuster.Header{{Name: "Cross-Origin-Embedder-Policy", Value: "unsafe-none"}, {Name: "Cross-Origin-Resource-Policy", Value: "same-site"}, html}, []framebuster.Header{html, coep, corp}},
		{[]framebuster.Header{{Name: "Cross-Origin-Embedder-Policy", Value: "require-corp, credentialless"}}, []framebuster.Header{coep, corp}},
		{[]framebuster.Header{{Name: "Cross-Origin-Opener-Policy", Value: "same-origin"}, {Name: "Cross-Origin-Embedder-Policy-Report-Only", Value: "require-corp"}}, []framebuster.Header{{Name: "Cross-Origin-Opener-Policy", Value: "same-origin"}, {Name: "Cross-Origin-Embedder-Policy-Report-Only", Value: "require-corp"}, coep, corp}},
	} {
		if !framebuster.Isolates(c.in, framebuster.RequireCorp) {
			t.Errorf("Isolates(%+v) = false", c.in)
		}
		if got := framebuster.Isolate(c.in, framebuster.RequireCorp); !slices.Equal(got, c.want) {
			t.Errorf("Isolate(%+v) = %+v, want %+v", c.in, got, c.want)
		}
		if framebuster.Isolates(c.in, "") || !slices.Equal(framebuster.Isolate(c.in, ""), c.in) {
			t.Errorf("without an embedder policy %+v changed", c.in)
		}
	}
	for _, v := range []string{"cross-origin; foo=bar", "cross-origin;", "Cross-Origin", "cross-origin, cross-origin", "cross-origin cross-origin"} {
		in := []framebuster.Header{html, {Name: "Cross-Origin-Embedder-Policy", Value: "require-corp"}, {Name: "Cross-Origin-Resource-Policy", Value: v}}
		want := []framebuster.Header{html, {Name: "Cross-Origin-Embedder-Policy", Value: "require-corp"}, corp}
		if !framebuster.Isolates(in, framebuster.RequireCorp) {
			t.Errorf("Isolates kept Cross-Origin-Resource-Policy %q", v)
		}
		if got := framebuster.Isolate(in, framebuster.RequireCorp); !slices.Equal(got, want) {
			t.Errorf("Isolate with Cross-Origin-Resource-Policy %q = %+v, want %+v", v, got, want)
		}
	}
	for _, v := range []string{"cross-origin", " cross-origin\t"} {
		in := []framebuster.Header{{Name: "Cross-Origin-Embedder-Policy", Value: "credentialless"}, {Name: "Cross-Origin-Resource-Policy", Value: v}}
		if framebuster.Isolates(in, framebuster.RequireCorp) || !slices.Equal(framebuster.Isolate(in, framebuster.RequireCorp), in) {
			t.Errorf("Cross-Origin-Resource-Policy %q wasn't kept", v)
		}
	}
	for _, v := range []string{
		"credentialless; =x", "require-corp;;", "require-corp ;report-to=\"e\"", "require-corp;report-to=\"e", "require-corp; report-to=\"\\x\"",
		"require-corp; Report-To=\"e\"", "require-corp; report-to=", "require-corp; a=1.", "require-corp; a=1.2345", "require-corp; a=1234567890123456",
		"require-corp; a=?2", "require-corp; a=:%%:", "require-corp; a=@1", "require-corp\tx", "\"require-corp\"", "Require-Corp", "unsafe-none", "require-corp, credentialless",
	} {
		in := []framebuster.Header{{Name: "Cross-Origin-Embedder-Policy", Value: v}, corp}
		if !framebuster.Isolates(in, framebuster.RequireCorp) {
			t.Errorf("Isolates kept Cross-Origin-Embedder-Policy %q", v)
		}
		if got := framebuster.Isolate(in, framebuster.RequireCorp); !slices.Equal(got, []framebuster.Header{corp, coep}) {
			t.Errorf("Isolate with Cross-Origin-Embedder-Policy %q = %+v, want it replaced", v, got)
		}
	}
	for _, v := range []string{
		"require-corp", "credentialless", " require-corp ", "\trequire-corp\t", "require-corp;report-to=\"e\"", "credentialless; report-to=\"a,b; \\\"c\\\\\"",
		"require-corp; report-to=e", "require-corp; a; b=?0; c=-12; d=3.141; e=:aGk=:; f=*x/y:z; *g=1", "require-corp; report-to=\"x\"; report-to=\"y\"",
	} {
		in := []framebuster.Header{{Name: "Cross-Origin-Embedder-Policy", Value: v}, corp}
		if framebuster.Isolates(in, framebuster.RequireCorp) || !slices.Equal(framebuster.Isolate(in, framebuster.RequireCorp), in) {
			t.Errorf("Cross-Origin-Embedder-Policy %q wasn't kept", v)
		}
	}
	done := []framebuster.Header{{Name: "Cross-Origin-Embedder-Policy", Value: "require-corp"}, corp}
	if framebuster.Isolates(done, framebuster.Credentialless) || !slices.Equal(framebuster.Isolate(done, framebuster.Credentialless), done) {
		t.Errorf("a document that already meets the embedder policy changed")
	}
}
