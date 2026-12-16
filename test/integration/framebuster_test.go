package integration

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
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
	hide   bool
	flush  bool
	park   chan struct{}
}

type fbHeld struct {
	kind websocket.MessageType
	data []byte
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
	stalling func(fbWire) bool
	stallAt  chan struct{}
	stalled  chan fbWire
	hideConn int
	hideID   string
	hideKey  string
	hidden   []fbHeld
	navs     map[string]int
	replies  map[int]string
}

func framebusterTap(t *testing.T, endpoint string) (*httptest.Server, *fbTap) {
	t.Helper()
	tap := &fbTap{sessions: map[string]string{}, pending: map[string]string{}, late: map[string]bool{}, navs: map[string]int{}, replies: map[int]string{}}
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
				if step.park != nil {
					go func() {
						select {
						case <-step.park:
							_ = up.Write(ctx, kind, data)
						case <-ctx.Done():
						}
					}()
					continue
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
			step := tap.record(conn, false, data)
			if step.lag > 0 {
				go func() {
					select {
					case <-time.After(step.lag):
						_ = down.Write(ctx, kind, data)
					case <-ctx.Done():
					}
				}()
				continue
			}
			if step.hide {
				tap.mu.Lock()
				tap.hidden = append(tap.hidden, fbHeld{kind, data})
				tap.mu.Unlock()
				continue
			}
			if down.Write(ctx, kind, data) != nil {
				return
			}
			if step.flush {
				tap.mu.Lock()
				held := tap.hidden
				tap.hidden = nil
				tap.mu.Unlock()
				for _, h := range held {
					if down.Write(ctx, h.kind, h.data) != nil {
						return
					}
				}
			}
		}
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, tap
}

func refixed(w fbWire, frame string) bool {
	return w.method == "Page.navigate" && w.frameID == frame && w.target == frame
}

func (tp *fbTap) record(conn int, command bool, data []byte) fbStep {
	var m struct {
		ID      int64                      `json:"id"`
		Method  string                     `json:"method"`
		Session string                     `json:"sessionId"`
		Params  map[string]json.RawMessage `json:"params"`
		Result  struct {
			SessionID string `json:"sessionId"`
			ErrorText string `json:"errorText"`
		} `json:"result"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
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
		step := fbStep{}
		if idx, ok := tp.navs[key]; ok {
			delete(tp.navs, key)
			switch {
			case m.Error != nil:
				tp.replies[idx] = "error " + m.Error.Message
			case m.Result.ErrorText != "":
				tp.replies[idx] = "errorText " + m.Result.ErrorText
			default:
				tp.replies[idx] = "ok"
			}
		}
		if key == tp.hideKey {
			tp.hideID, tp.hideKey = "", ""
			step.flush = true
		}
		if tp.late[key] {
			delete(tp.late, key)
			step.lag = tp.lag
		}
		return step
	case !command && conn == tp.hideConn && tp.hideID != "" && m.Session == "" && strings.HasPrefix(m.Method, "Target.target"):
		_ = json.Unmarshal(m.Params["targetInfo"], &nested)
		return fbStep{hide: nested.TargetID == tp.hideID || str("targetId") == tp.hideID}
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
	case command && tp.stalling != nil && tp.stalling(w):
		tp.stalling = nil
		step.park = tp.stallAt
		tp.hideConn, tp.hideID, tp.hideKey = conn, w.frameID, key
		tp.stalled <- w
	case command && tp.slow != nil && tp.slow(w):
		tp.late[key] = true
	case command && m.Method == "Fetch.enable" && tp.gate != nil && w.target == tp.gated:
		step.gate = tp.gate
	}
	if command && m.Method == "Page.navigate" {
		tp.navs[key] = w.idx
	}
	tp.wire = append(tp.wire, w)
	return step
}

func (tp *fbTap) stall(pred func(fbWire) bool) (<-chan fbWire, func()) {
	gate := make(chan struct{})
	held := make(chan fbWire, 1)
	tp.mu.Lock()
	tp.stalling, tp.stallAt, tp.stalled = pred, gate, held
	tp.mu.Unlock()
	var once sync.Once
	return held, func() {
		once.Do(func() {
			tp.mu.Lock()
			tp.stalling = nil
			tp.mu.Unlock()
			close(gate)
		})
	}
}

func (tp *fbTap) reply(idx int) string {
	tp.mu.Lock()
	defer tp.mu.Unlock()
	return tp.replies[idx]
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
		fmt.Fprintf(&b, "%d %t %s target=%s frame=%s req=%s url=%s keys=%v refused=%t reply=%s\n", w.idx, w.command, w.method, w.target, w.frameID, w.request, w.url, w.keys, w.refused, tp.reply(w.idx))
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
		case "/nestsame":
			w.Header().Set("Content-Type", "text/html")
			w.Header().Set("X-Frame-Options", "DENY")
			_, _ = fmt.Fprintf(w, `%s<iframe src="/plain?tag=%s-inner"></iframe>`, body, tag)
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
	if len(reloads) == 2 && !refixed(reloads[1], xfo) || len(reloads) == 0 || len(reloads) > 2 || reloads[0].frameID != xfo || !strings.HasSuffix(reloads[0].url, "tag=fb-xfo") {
		t.Errorf("the first marked frame's reloads: %+v, want one Page.navigate of frame %s (and at most one more on its own new iframe target)", reloads, xfo)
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

	fresh := map[string]bool{}
	for _, tag := range []string{"fb-csp", "fb-kept", "fb-gzip", "fb-redirect", "fb-shadow", "fb-nest"} {
		fresh[fb.want(tag, "loaded")] = true
	}
	fb.want("fb-nest-inner", "refused")
	fb.want("plain-xfo", "refused")
	fb.want("plain-csp", "refused")
	fb.want("plain-ok", "loaded")
	fb.want("sprinkle", "refused")
	fb.want("vault", "refused")
	fb.want("elsewhere", "refused")
	again := map[string]int{}
	for _, w := range tap.find(later, method("Page.navigate", "")) {
		if !fresh[w.frameID] || !refixed(w, w.frameID) {
			t.Errorf("a frame marked while armed was reloaded other than once on its own new iframe target: %+v", w)
		}
		if again[w.frameID]++; again[w.frameID] > 1 {
			t.Errorf("frame %s was reloaded more than once on its new iframe target", w.frameID)
		}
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
		if got := tap.find(start, method("Page.navigate", "")); len(got) == 0 || len(got) > 2 || len(got) == 2 && !refixed(got[1], race) {
			t.Errorf("%d reloads, want one and at most one more on the frame's new iframe target: %+v", len(got), got)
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
		reloads[w.frameID+"/"+w.target]++
	}
	for key, n := range reloads {
		if n > 1 {
			t.Errorf("frame/session %s was reloaded %d times, want at most once each on the seven tab and on the frame's own target", key, n)
		}
	}
	if t.Failed() {
		t.Fatalf("node:\n%s\nwire:\n%s", env.a.stderr.String(), tap.dump(0))
	}
}

func TestFramebusterReloadsAMarkedFrameOnItsOwnTargetWhenItLeavesTheTabProcessMidReload(t *testing.T) {
	if findChrome() == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("CI Chrome required")
		}
		t.Skip(harnessChromeNotice)
	}
	fixture, slow := framebusterFixture(t)
	port := fixture.URL[strings.LastIndexByte(fixture.URL, ':')+1:]
	seven := "http://seven.protected.test:" + port
	framed := "http://frame.other.test:" + port
	b := launchBrowserOn(t, 0, "--site-per-process", "--disable-features=LocalNetworkAccessChecks", "--unsafely-treat-insecure-origin-as-secure="+seven, "--host-resolver-rules=MAP *.test 127.0.0.1")
	proxy, tap := framebusterTap(t, b.endpoint)
	host := b.openPage(t, seven+"/seven")
	tab := host.target
	env := &linkEnv{t: t, b: b, origin: seven, p: host}
	env.a = startAttach(t, "--cdp", proxy.URL, "--origin", seven, "--name", "framebuster-moved")
	env.waitUp("")
	fb := framebusterBrowser{t: t, b: b}
	var ok bool
	failNode := func() {
		if t.Failed() {
			t.Fatalf("node:\n%s\nwire:\n%s", env.a.stderr.String(), tap.dump(0))
		}
	}

	release := tap.hold(tab)
	defer release()
	defer slow.let()
	held, let := tap.stall(func(w fbWire) bool { return w.method == "Page.navigate" && w.target == tab })
	defer let()
	host.eval(addFrames+"("+jsArgs([]map[string]any{{"src": framed + "/slow?tag=moved", "mark": true}})+")", &ok)
	select {
	case <-slow.arrived:
	case <-time.After(30 * time.Second):
		t.Fatal("the marked frame's request never reached the server")
	}
	release()
	var reload fbWire
	select {
	case reload = <-held:
	case <-time.After(30 * time.Second):
		t.Fatalf("the node never reloaded the marked frame on the seven tab\nnode:\n%s\nwire:\n%s", env.a.stderr.String(), tap.dump(0))
	}
	frame := reload.frameID
	if !strings.HasSuffix(reload.url, "tag=moved") {
		t.Fatalf("the seven tab's reload %+v isn't the marked frame's", reload)
	}
	host.eval(`((src) => { document.querySelector('iframe[data-slicc-framebuster]').src = src; return true })(`+jsArgs(framed+"/plain?tag=moved-away")+`)`, &ok)
	if id := fb.eventually("moved-away", "loaded"); id != frame {
		t.Fatalf("the marked frame left the seven tab's process as target %s, want %s", id, frame)
	}
	let()
	t.Run("settles", func(t *testing.T) { framebusterBrowser{t: t, b: b}.eventually("moved", "loaded") })
	t.Logf("the seven tab's Page.navigate of the frame that had left its process: %s", tap.reply(reload.idx))

	navs := tap.find(0, func(w fbWire) bool { return w.method == "Page.navigate" })
	if len(navs) != 2 || navs[0].idx != reload.idx || !refixed(navs[1], frame) || !strings.HasSuffix(navs[1].url, "tag=moved") {
		t.Errorf("reloads %+v, want the one on the seven tab and one more of frame %s on its own iframe target", navs, frame)
	} else {
		if got := tap.find(reload.idx, func(w fbWire) bool {
			return w.method == "Fetch.requestPaused" && strings.HasSuffix(w.url, "tag=moved") && w.idx < navs[1].idx
		}); len(got) > 0 {
			t.Errorf("the seven tab's reload was paused after all: %+v", got)
		}
		paused := tap.find(navs[1].idx, func(w fbWire) bool {
			return w.method == "Fetch.requestPaused" && w.target == frame && strings.HasSuffix(w.url, "tag=moved")
		})
		if !slices.ContainsFunc(tap.answers(navs[1].idx, paused), func(w fbWire) bool { return w.method == "Fetch.fulfillRequest" }) {
			t.Errorf("the reload on the frame's own iframe target wasn't fulfilled: %+v", paused)
		}
	}
	if got := tap.find(0, func(w fbWire) bool { return w.method == "Fetch.enable" && w.target != tab && w.target != frame }); len(got) > 0 {
		t.Errorf("Fetch.enable on another target: %+v", got)
	}
	failNode()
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
	host.eval(steerLate+"("+jsArgs("slow", framed+"/plain?tag=cleanup-away", false)+")", &ok)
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
	tap.await(t, gone, "a detach from the unmarked frame's iframe target", method("Target.detachFromTarget", slow))
	undo()
	if id := fb.want("cleanup-away", "loaded"); id != slow {
		t.Errorf("the unmarked frame is target %s, want %s", id, slow)
	}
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
	signedIn  = []string{"__Host-none", "def_host", "js_none", "lax_dom", "lax_host", "none_dom", "none_host", "none_persist", "strict_host"}
	signedOut = []string{"part"}
	docCookie = []string{"__Host-none", "js_none", "none_dom", "none_host", "none_persist"}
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

	t.Run("marked-frame-loads-signed-in-with-lax-default-strict-and-none-cookies-but-not-partitioned", func(t *testing.T) {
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
		wantFields(t, row, map[string]string{"doc": strings.Join(docCookie, ","), "ls": "", "coi": "false"})
	})
	failNode()

	t.Run("marked-frame-subresources-same-site-load-first-party-credentialed-and-plain-nested-frames-do-not", func(t *testing.T) {
		fb := framebusterBrowser{t: t, b: b}
		add(host, map[string]any{"src": framed + "/probe?xfo=1&tag=subresources", "mark": true})
		row := fb.wantProbe("subresources", "loaded")
		wantFields(t, row, map[string]string{
			"imgSame": "ok", "imgSite": "ok", "imgCross": "ok", "scriptCross": "ok",
			"imgPrivateSame": "ok", "imgPrivateSameLax": "ok", "imgPrivateSite": "ok", "imgPrivateSiteCorp": "ok",
			"fetchSame": "200:" + strings.Join(signedIn, ","), "fetchSite": "200:lax_dom,none_dom",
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

	t.Run("marked-frame-stores-the-samesite-none-and-lax-cookies-it-sets", func(t *testing.T) {
		fb := framebusterBrowser{t: t, b: b}
		add(host, map[string]any{"src": framed + "/probe?xfo=1&setc=1&tag=sets-cookies", "mark": true})
		fb.wantProbe("sets-cookies", "loaded")
		names := jar()
		if !slices.Contains(names, "fr_none") || !slices.Contains(names, "fr_lax") {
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

type cookieJar struct {
	mu   sync.Mutex
	got  map[string][][]string
	refs map[string]string
}

func (j *cookieJar) record(tag string, r *http.Request) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.got[tag] = append(j.got[tag], probeCookieNames(r))
	j.refs[tag] = r.Header.Get("Referer")
}

func (j *cookieJar) referer(tag string) string {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.refs[tag]
}

func (j *cookieJar) last(tag string) []string {
	j.mu.Lock()
	defer j.mu.Unlock()
	all := j.got[tag]
	if len(all) == 0 {
		return nil
	}
	return all[len(all)-1]
}

func (j *cookieJar) count(tag string) int {
	j.mu.Lock()
	defer j.mu.Unlock()
	return len(j.got[tag])
}

func (j *cookieJar) wait(t *testing.T, tag string, n int) []string {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if j.count(tag) >= n {
			return j.last(tag)
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("the server never saw request %s (#%d)", tag, n)
	return nil
}

var signInCookies = []string{
	"lax_host=%s; Path=/; SameSite=Lax",
	"def_host=%s; Path=/",
	"strict_host=%s; Path=/; SameSite=Strict",
	"none_host=%s; Path=/; SameSite=None; Secure",
	"lax_dom=%s; Path=/; Domain=other.test; SameSite=Lax",
	"strict_dom=%s; Path=/; Domain=other.test; SameSite=Strict",
	"none_dom=%s; Path=/; Domain=other.test; SameSite=None; Secure",
	"http_lax=%s; Path=/; HttpOnly; SameSite=Lax",
	"sec_lax=%s; Path=/; Secure; SameSite=Lax",
	"sub_lax=%s; Path=/sub; SameSite=Lax",
	"__Host-strict=%s; Path=/; Secure; SameSite=Strict",
	"del_me=%s; Path=/; SameSite=Lax",
	"part=%s; Path=/; Secure; SameSite=None; Partitioned",
}

var setCookies = []string{
	"%sfr_lax=%s; Path=/; SameSite=Lax",
	"%sfr_def=%s; Path=/",
	"%sfr_strict=%s; Path=/; SameSite=Strict; HttpOnly",
	"%sfr_none=%s; Path=/; SameSite=None; Secure",
	"%sfr_dom=%s; Path=/; Domain=other.test; SameSite=Lax",
	"%sfr_persist=%s; Path=/; Max-Age=3600; SameSite=Lax",
	"%sfr_ms=%s; Path=/; Max-Age=31536000000; SameSite=Lax",
	"__Host-%sfr=%s; Path=/; Secure; SameSite=Lax",
	"__Host-%sbad=%s; Path=/; Secure; Domain=other.test",
	"%sfr_psl=%s; Path=/; Domain=test",
	"%sfr_insecure_none=%s; Path=/; SameSite=None",
}

const cookieProbe = `<script>(async () => {
	const t = %q, h = %s;
	const f = (u, o) => fetch(u, o).then((r) => r.status, () => 'error');
	const img = (u) => new Promise((r) => { const i = new Image(); i.onload = () => r('ok'); i.onerror = () => r('error'); i.src = u; });
	await new Promise((r) => setTimeout(r, 500));
	await f(h.same + '/echo?tag=' + t + '-fetch');
	await f(h.same + '/echo?tag=' + t + '-omit', { credentials: 'omit' });
	await f(h.same + '/sub/echo?tag=' + t + '-sub');
	await f(h.site + '/echo?tag=' + t + '-cors');
	await f(h.site + '/echo?tag=' + t + '-corsinc', { credentials: 'include' });
	await img(h.site + '/echo?tag=' + t + '-img');
	await img(h.cross + '/echo?tag=' + t + '-ximg');
	await f(h.cross + '/echo?tag=' + t + '-xfetch', { credentials: 'include' });
	await f(h.prot + '/echo?tag=' + t + '-prot', { credentials: 'include' });
	await f(h.same + '/redir?tag=' + t + '-rsub0&to=' + encodeURIComponent(h.site + '/redir?tag=' + t + '-rsub1&to=' + encodeURIComponent(h.same + '/echo?tag=' + t + '-rsub2')), { credentials: 'include' });
	document.body.dataset.probe = 'done';
})()</script>`

func cookieFixture(t *testing.T, token string) (*httptest.Server, *httptest.Server, *cookieJar) {
	t.Helper()
	jar := &cookieJar{got: map[string][][]string{}, refs: map[string]string{}}
	files := http.FileServer(http.Dir(filepath.Join("testdata", "link")))
	var tlsURL string
	origin := func(host string) string { return "https://" + host + tlsURL[strings.LastIndexByte(tlsURL, ':'):] }
	n := 0
	var nmu sync.Mutex
	value := func() string {
		nmu.Lock()
		defer nmu.Unlock()
		n++
		return fmt.Sprintf("%s%03d", token, n)
	}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, _ := strings.Cut(r.Host, ":")
		q := r.URL.Query()
		tag := q.Get("tag")
		if strings.HasPrefix(host, "seven.") {
			if r.URL.Path == "/seven" {
				w.Header().Set("Content-Type", "text/html")
				w.Header().Set("Cross-Origin-Embedder-Policy", "require-corp")
				w.Header().Set("Cross-Origin-Opener-Policy", "same-origin")
				_, _ = fmt.Fprint(w, `<!doctype html><body><script type="module" src="/page.js"></script>`)
				return
			}
			files.ServeHTTP(w, r)
			return
		}
		if tag != "" {
			jar.record(tag, r)
		}
		if o := r.Header.Get("Origin"); o != "" {
			w.Header().Set("Access-Control-Allow-Origin", o)
			w.Header().Set("Access-Control-Allow-Credentials", "true")
		}
		w.Header().Set("Cross-Origin-Resource-Policy", "cross-origin")
		if q.Get("coep") != "" {
			w.Header().Set("Cross-Origin-Embedder-Policy", "credentialless")
		}
		if q.Get("xfo") != "" {
			w.Header().Set("X-Frame-Options", "DENY")
		}
		page := func(extra string) {
			w.Header().Set("Content-Type", "text/html")
			_, _ = fmt.Fprintf(w, `<!doctype html><body><p id="t">%s</p>%s`, tag, extra)
		}
		switch r.URL.Path {
		case "/login":
			for _, c := range signInCookies {
				w.Header().Add("Set-Cookie", fmt.Sprintf(c, value()))
			}
			page(`<script>document.body.dataset.done = '1'</script>`)
		case "/echo", "/sub/echo":
			extra := ""
			if q.Get("probe") != "" {
				hosts, _ := json.Marshal(map[string]string{"same": origin(host), "site": origin("cdn.other.test"), "cross": origin("cdn.third.test"), "prot": origin("protected.other.test")})
				extra = fmt.Sprintf(cookieProbe, tag, hosts)
			}
			if strings.HasSuffix(tag, "-img") || strings.HasSuffix(tag, "-ximg") {
				w.Header().Set("Content-Type", "image/gif")
				_, _ = fmt.Fprint(w, gif)
				return
			}
			page(extra)
		case "/redir":
			http.Redirect(w, r, q.Get("to"), http.StatusFound)
		case "/cached":
			w.Header().Set("Cache-Control", "public, max-age=600")
			w.Header().Set("Content-Type", "text/plain")
			_, _ = fmt.Fprint(w, "cached")
		case "/setc":
			for _, c := range setCookies {
				w.Header().Add("Set-Cookie", fmt.Sprintf(c, q.Get("n"), value()))
			}
			w.Header().Add("Set-Cookie", "del_me=; Path=/; Max-Age=0")
			page("")
		case "/nest":
			page(fmt.Sprintf(`<iframe data-slicc-framebuster src="%s/echo?coep=1&tag=%s-inner"></iframe>`, origin("cdn.other.test"), tag))
		case "/xsnav":
			to := q.Get("to")
			if q.Get("mode") == "post" {
				page(fmt.Sprintf(`<form method="POST" action="%s"></form><script>document.forms[0].submit()</script>`, to))
				return
			}
			page(fmt.Sprintf(`<script>location.href = %q</script>`, to))
		default:
			http.NotFound(w, r)
		}
	})
	plain := httptest.NewServer(handler)
	t.Cleanup(plain.Close)
	secure := httptest.NewTLSServer(handler)
	t.Cleanup(secure.Close)
	tlsURL = secure.URL
	return plain, secure, jar
}

const addCookieFrame = `((f) => {
	const el = document.createElement('iframe');
	el.id = f.id;
	if (f.mark) el.setAttribute('data-slicc-framebuster', '');
	el.src = f.src;
	document.body.appendChild(el);
	return true;
})`

func TestFramebusterSendsFirstPartyCookiesToAMarkedFrame(t *testing.T) {
	if findChrome() == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("CI Chrome required")
		}
		t.Skip(harnessChromeNotice)
	}
	token := fmt.Sprintf("tok%x", time.Now().UnixNano())
	plain, secure, jar := cookieFixture(t, token)
	port := plain.URL[strings.LastIndexByte(plain.URL, ':')+1:]
	tport := secure.URL[strings.LastIndexByte(secure.URL, ':')+1:]
	seven := "http://seven.protected.test:" + port
	framed := "https://frame.other.test:" + tport
	cross := "https://cdn.third.test:" + tport
	vault := "https://vault.secret.test:" + tport
	prot := "https://protected.other.test:" + tport
	ordinary := "https://page.ordinary.test:" + tport
	b := launchBrowserOn(t, 0, "--site-per-process", "--ignore-certificate-errors-spki-list="+spki(t, secure), "--disable-features=LocalNetworkAccessChecks", "--unsafely-treat-insecure-origin-as-secure="+seven, "--host-resolver-rules=MAP *.test 127.0.0.1")
	for _, u := range []string{framed, cross, vault} {
		login := b.openTarget(t, u+"/login")
		login.waitFor("document.body?.dataset.done", 15*time.Second)
		b.closeTarget(login.target)
	}
	host := b.openPage(t, seven+"/seven")
	env := &linkEnv{t: t, b: b, origin: seven, p: host}
	env.a = startAttach(t, "--cdp", b.endpoint, "--origin", seven, "--origin", vault, "--origin", prot, "--json", "--name", "framebuster-cookies")
	env.waitUp("")
	var hello struct {
		Browsers []helloBrowser `json:"browsers"`
	}
	env.p.eval("linkTest.ready()", &hello)
	if len(hello.Browsers) != 1 {
		t.Fatalf("browsers %+v", hello.Browsers)
	}
	fb := framebusterBrowser{t: t, b: b}
	var ok bool
	add := func(p *page, id, src string, mark bool) {
		p.eval(addCookieFrame+"("+jsArgs(map[string]any{"id": id, "src": src, "mark": mark})+")", &ok)
	}
	steer := func(id, src string) {
		host.eval(fmt.Sprintf(`(() => { document.getElementById(%q).src = %q; return true })()`, id, src), &ok)
	}
	inFrame := func(target, expr string) {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		s, err := b.client.Attach(ctx, target)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = s.Detach(context.Background()) }()
		_ = s.Evaluate(ctx, expr, framebusterRead, nil)
	}
	wantSet := func(tag string, got, want []string) {
		t.Helper()
		w := append([]string{}, want...)
		slices.Sort(w)
		if !slices.Equal(got, w) {
			t.Errorf("%s carried %v, want %v", tag, got, w)
		}
	}
	without := func(list []string, drop ...string) []string {
		return slices.DeleteFunc(append([]string{}, list...), func(s string) bool { return slices.Contains(drop, s) })
	}
	firstParty := []string{"__Host-strict", "def_host", "del_me", "http_lax", "lax_dom", "lax_host", "none_dom", "none_host", "sec_lax", "strict_dom", "strict_host"}
	laxOnly := []string{"def_host", "del_me", "http_lax", "lax_dom", "lax_host", "none_dom", "none_host", "sec_lax"}
	native := []string{"none_dom", "none_host"}
	domain := []string{"lax_dom", "none_dom", "strict_dom"}
	failNode := func() {
		if t.Failed() {
			t.Fatalf("node:\n%s", env.a.stderr.String())
		}
	}

	tab := b.openTarget(t, framed+"/echo?probe=1&tag=tab")
	tab.waitFor("document.body?.dataset.probe === 'done'", 30*time.Second)
	add(host, "fr", framed+"/echo?probe=1&xfo=1&tag=fr", true)
	fr := fb.eventually("fr", "loaded")
	jar.wait(t, "fr-rsub2", 1)
	failNode()

	t.Run("document-and-same-site-requests-match-a-top-level-tab", func(t *testing.T) {
		doc := jar.last("fr")
		wantSet("fr", doc, firstParty)
		sub := jar.last("fr-sub")
		wantSet("fr-sub", sub, append([]string{"sub_lax"}, firstParty...))
		fetched := jar.last("fr-fetch")
		wantSet("fr-fetch", fetched, firstParty)
		corsinc := jar.last("fr-corsinc")
		wantSet("fr-corsinc", corsinc, domain)
		img := jar.last("fr-img")
		wantSet("fr-img under credentialless", img, domain)
		omit := jar.last("fr-omit")
		wantSet("fr-omit", omit, nil)
		cors := jar.last("fr-cors")
		wantSet("fr-cors", cors, nil)
		for _, suffix := range []string{"", "-fetch", "-omit", "-sub", "-cors", "-corsinc", "-img", "-xfetch", "-rsub0", "-rsub1", "-rsub2"} {
			got := jar.last("fr" + suffix)
			want := jar.last("tab" + suffix)
			if !slices.Equal(got, without(want, "part")) {
				t.Errorf("marked frame request %s carried %v, a top-level tab %v", suffix, got, want)
			}
		}
		for tag, want := range map[string]string{
			"fr-fetch": framed + "/echo?probe=1&xfo=1&tag=fr", "tab-fetch": framed + "/echo?probe=1&tag=tab",
			"fr-corsinc": framed + "/", "tab-corsinc": framed + "/",
		} {
			if got := jar.referer(tag); got != want {
				t.Errorf("%s carried Referer %q, want %q", tag, got, want)
			}
		}
		prot := jar.last("fr-prot")
		wantSet("fr-prot (protected, same-site)", prot, []string{"none_dom"})
	})
	failNode()

	t.Run("cross-site-requests-get-only-what-chrome-sends", func(t *testing.T) {
		ximg := jar.last("fr-ximg")
		wantSet("fr-ximg under credentialless", ximg, nil)
		xfetch := jar.last("fr-xfetch")
		wantSet("fr-xfetch", xfetch, []string{"none_host"})
	})

	t.Run("redirect-hops-match-a-top-level-tab", func(t *testing.T) {
		chain := func(tag string) string {
			return framed + "/redir?tag=" + tag + "-h0&to=" + url.QueryEscape(cross+"/redir?tag="+tag+"-h1&to="+url.QueryEscape(framed+"/echo?xfo=1&tag="+tag+"-h2"))
		}
		steer("fr", chain("fr"))
		fb.eventually("fr-h2", "loaded")
		b.openTarget(t, chain("tab"))
		jar.wait(t, "tab-h2", 1)
		for _, hop := range []string{"-h0", "-h1", "-h2"} {
			got := jar.last("fr" + hop)
			want := jar.last("tab" + hop)
			if !slices.Equal(got, without(want, "part")) {
				t.Errorf("seven's navigation hop %s carried %v, a browser-initiated tab %v", hop, got, want)
			}
		}
		h2 := jar.last("fr-h2")
		wantSet("fr-h2", h2, firstParty)
		self := func(tag string) string {
			return framed + "/redir?tag=" + tag + "-s0&to=" + url.QueryEscape(cross+"/redir?tag="+tag+"-s1&to="+url.QueryEscape(framed+"/echo?xfo=1&tag="+tag+"-s2"))
		}
		inFrame(fr, "location.href = "+jsArgs(self("fr")))
		fb.eventually("fr-s2", "loaded")
		tab.eval("(location.href = "+jsArgs(self("tab"))+", true)", &ok)
		jar.wait(t, "tab-s2", 1)
		for _, hop := range []string{"-s0", "-s1", "-s2"} {
			got := jar.last("fr" + hop)
			want := jar.last("tab" + hop)
			if !slices.Equal(got, without(want, "part")) {
				t.Errorf("the framed page's own navigation hop %s carried %v, a tab %v", hop, got, want)
			}
		}
	})
	failNode()

	t.Run("cross-site-initiated-navigations-get-lax-on-get-and-none-on-post", func(t *testing.T) {
		xs := func(mode, tag string) string {
			return cross + "/xsnav?mode=" + mode + "&to=" + url.QueryEscape(framed+"/echo?xfo=1&tag="+tag)
		}
		steer("fr", xs("get", "fr-xsget"))
		fb.eventually("fr-xsget", "loaded")
		b.openTarget(t, xs("get", "tab-xsget"))
		jar.wait(t, "tab-xsget", 1)
		got := jar.last("fr-xsget")
		want := jar.last("tab-xsget")
		wantSet("fr-xsget", got, laxOnly)
		if !slices.Equal(got, without(want, "part")) {
			t.Errorf("cross-site GET navigation carried %v, a tab %v", got, want)
		}
		steer("fr", xs("post", "fr-xspost"))
		fb.eventually("fr-xspost", "loaded")
		b.openTarget(t, xs("post", "tab-xspost"))
		jar.wait(t, "tab-xspost", 1)
		got = jar.last("fr-xspost")
		want = jar.last("tab-xspost")
		wantSet("fr-xspost", got, native)
		if extra := without(without(want, "part"), got...); len(extra) > 0 && !slices.Equal(extra, []string{"def_host"}) {
			t.Errorf("cross-site POST navigation: a tab sent %v beyond the frame's %v", want, got)
		}
		steer("fr", framed+"/echo?xfo=1&tag=fr-again")
		fb.eventually("fr-again", "loaded")
		first := jar.last("fr-again")
		wantSet("fr-again from seven", first, firstParty)
		inFrame(fr, "location.href = "+jsArgs(xs("get", "fr-again")))
		jar.wait(t, "fr-again", 2)
		again := jar.last("fr-again")
		wantSet("fr-again from a cross-site page", again, laxOnly)
	})
	failNode()

	t.Run("nested-unmarked-other-tab-and-protected-frames-get-only-what-chrome-sends", func(t *testing.T) {
		add(host, "plain", framed+"/echo?xfo=1&tag=plain", false)
		steer("fr", framed+"/nest?xfo=1&tag=nest")
		add(host, "vault", vault+"/echo?xfo=1&tag=vault", true)
		other := b.openTarget(t, ordinary+"/echo?tag=ordinary")
		other.waitFor("location.pathname === '/echo' && document.body && document.readyState === 'complete'", 15*time.Second)
		add(other, "elsewhere", framed+"/echo?xfo=1&tag=elsewhere", true)
		wantSet("plain", jar.wait(t, "plain", 1), native)
		wantSet("nest-inner", jar.wait(t, "nest-inner", 1), []string{"none_dom"})
		wantSet("vault", jar.wait(t, "vault", 1), []string{"none_host"})
		wantSet("elsewhere", jar.wait(t, "elsewhere", 1), native)
		fb.want("vault", "refused")
	})
	failNode()

	t.Run("the-agent-sees-no-cookie-value", func(t *testing.T) {
		steer("fr", framed+"/echo?xfo=1&tag=watched")
		fb.eventually("watched", "loaded")
		expr := `(async () => [await fetch('/echo?tag=watch-fetch').then((r) => r.status), await fetch('/sub/echo?tag=watch-sub').then((r) => r.status), await fetch('/setc?n=w&tag=watch-setc').then((r) => r.status)])()`
		var row struct {
			Run     any            `json:"run"`
			Methods map[string]int `json:"methods"`
			Text    string         `json:"text"`
		}
		env.p.evalWithin("linkTest.framebusterCookies("+jsArgs(map[string]any{"browser": hello.Browsers[0].ID, "frame": fr, "expression": expr, "navigate": framed + "/redir?tag=watch-h0&to=" + url.QueryEscape(framed+"/setc?n=wn&xfo=1&tag=watch-h1")})+")", &row, 90*time.Second)
		t.Logf("the agent saw %v", row.Methods)
		for _, m := range []string{"Network.requestWillBeSent", "Network.requestWillBeSentExtraInfo", "Network.responseReceivedExtraInfo", "Fetch.requestPaused"} {
			if row.Methods[m] == 0 {
				t.Errorf("the agent saw no %s: %v (run %v)", m, row.Methods, row.Run)
			}
		}
		if strings.Contains(row.Text, token) {
			i := strings.Index(row.Text, token)
			t.Errorf("a cookie value reached the agent: …%s…", row.Text[max(0, i-300):min(len(row.Text), i+40)])
		}
		wantSet("watch-fetch", jar.wait(t, "watch-fetch", 1), firstParty)
		h0 := jar.wait(t, "watch-h0", 1)
		for _, name := range append(without(firstParty, "del_me"), "wfr_lax", "wfr_strict", "__Host-wfr") {
			if !slices.Contains(h0, name) {
				t.Errorf("watch-h0 lacked %s: %v", name, h0)
			}
		}
		if slices.Contains(h0, "del_me") {
			t.Errorf("watch-h0 still carried del_me after the framed page deleted it: %v", h0)
		}
	})
	failNode()

	t.Run("responses-without-extra-info-are-not-held", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		s, err := b.client.Attach(ctx, fr)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = s.Detach(context.Background()) }()
		var times struct {
			First  float64 `json:"first"`
			Cached float64 `json:"cached"`
			Plain  float64 `json:"plain"`
		}
		expr := `(async () => {
			const time = async (u) => { const t = performance.now(); await (await fetch(u)).text(); return performance.now() - t; };
			const first = await time('/cached?tag=timed-cache');
			const cached = await time('/cached?tag=timed-cache');
			const plain = await time('/echo?tag=timed-plain');
			return { first, cached, plain };
		})()`
		if err := s.Evaluate(ctx, expr, cdp.EvaluateOptions{AwaitPromise: true, ReturnByValue: true}, &times); err != nil {
			t.Fatal(err)
		}
		t.Logf("marked frame fetch times: first %.0f ms, cache hit %.0f ms, plain %.0f ms", times.First, times.Cached, times.Plain)
		if n := jar.count("timed-cache"); n != 1 {
			t.Fatalf("the server saw %d requests for the cached resource, want 1 (no cache hit to measure)", n)
		}
		if times.Cached > 1000 || times.Plain > 1000 {
			t.Errorf("a response of the marked frame was held: cache hit %.0f ms, plain %.0f ms", times.Cached, times.Plain)
		}
		start := time.Now()
		steer("fr", framed+"/echo?xfo=1&tag=timed-doc")
		fb.eventually("timed-doc", "loaded")
		t.Logf("marked frame navigation loaded in %s", time.Since(start).Round(time.Millisecond))
	})
	failNode()

	t.Run("set-cookie-lands-in-the-store-as-first-party", func(t *testing.T) {
		steer("fr", framed+"/setc?n=nav&xfo=1&tag=setc")
		fb.eventually("setc", "loaded")
		inFrame(fr, `fetch('/setc?n=xhr&tag=setc-xhr').then(() => fetch(`+jsArgs(cross+"/setc?n=xs&tag=setc-xs")+`, { credentials: 'include' }))`)
		jar.wait(t, "setc-xs", 1)
		time.Sleep(time.Second)
		type stored struct {
			Name     string `json:"name"`
			Domain   string `json:"domain"`
			Path     string `json:"path"`
			SameSite string `json:"sameSite"`
			HTTPOnly bool   `json:"httpOnly"`
			Secure   bool   `json:"secure"`
			Session  bool   `json:"session"`
		}
		read := func(u string) map[string]stored {
			var res struct {
				Cookies []stored `json:"cookies"`
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := host.session.Call(ctx, "Network.getCookies", map[string]any{"urls": []string{u}}, &res); err != nil {
				t.Fatal(err)
			}
			out := map[string]stored{}
			for _, c := range res.Cookies {
				out[c.Name] = c
			}
			return out
		}
		jarNow := read(framed + "/")
		for _, n := range []string{"nav", "xhr"} {
			for name, want := range map[string]stored{
				n + "fr_lax":         {Domain: "frame.other.test", Path: "/", SameSite: "Lax", Session: true},
				n + "fr_def":         {Domain: "frame.other.test", Path: "/", Session: true},
				n + "fr_strict":      {Domain: "frame.other.test", Path: "/", SameSite: "Strict", HTTPOnly: true, Session: true},
				n + "fr_none":        {Domain: "frame.other.test", Path: "/", SameSite: "None", Secure: true, Session: true},
				n + "fr_dom":         {Domain: ".other.test", Path: "/", SameSite: "Lax", Session: true},
				n + "fr_persist":     {Domain: "frame.other.test", Path: "/", SameSite: "Lax"},
				n + "fr_ms":          {Domain: "frame.other.test", Path: "/", SameSite: "Lax"},
				"__Host-" + n + "fr": {Domain: "frame.other.test", Path: "/", SameSite: "Lax", Secure: true, Session: true},
			} {
				got, ok := jarNow[name]
				want.Name = name
				if !ok || got != want {
					t.Errorf("cookie %s after the marked frame set it: %+v (stored %t), want %+v", name, got, ok, want)
				}
			}
			for _, name := range []string{"__Host-" + n + "bad", n + "fr_psl", n + "fr_insecure_none"} {
				if _, ok := jarNow[name]; ok {
					t.Errorf("cookie %s was stored, but a first-party visit rejects it", name)
				}
			}
		}
		if _, ok := jarNow["del_me"]; ok {
			t.Error("del_me survived a Max-Age=0 Set-Cookie from the marked frame")
		}
		xs := read(cross + "/")
		if _, ok := xs["xsfr_lax"]; ok {
			t.Error("a cross-site request of the marked frame stored a SameSite=Lax cookie")
		}
	})
	failNode()

	t.Run("no-cookie-value-in-the-nodes-output", func(t *testing.T) {
		for name, out := range map[string]string{"stderr": env.a.stderr.String(), "stdout": env.a.out.String()} {
			if strings.Contains(out, token) {
				t.Errorf("a cookie value reached the node's %s", name)
			}
		}
		if !strings.Contains(env.a.stderr.String(), "framebuster: stored ") {
			t.Errorf("the node's debug output doesn't show the stored cookies:\n%s", env.a.stderr.String())
		}
	})
}

func spki(t *testing.T, srv *httptest.Server) string {
	t.Helper()
	sum := sha256.Sum256(srv.Certificate().RawSubjectPublicKeyInfo)
	return base64.StdEncoding.EncodeToString(sum[:])
}
