package integration

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/cdp"
	"github.com/ai-ecoverse/slicc-cli/internal/framebuster"
)

var framebusterRead = cdp.EvaluateOptions{ReturnByValue: true}

func framebusterFixture(t *testing.T) *httptest.Server {
	t.Helper()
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
	return srv
}

type framebusterBrowser struct {
	t *testing.T
	b *chromeProc
}

func (fb framebusterBrowser) state(tag string) (string, string) {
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
			switch {
			case got.Text == tag:
				return "loaded" + got.Ran, info.TargetID
			case strings.HasPrefix(got.Href, "chrome-error:"):
				return "refused", info.TargetID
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
		if (f.mark) el.setAttribute('data-slicc-framebuster', '');
		let parent = document.body;
		if (f.shadow) {
			const host = document.createElement('div');
			document.body.appendChild(host);
			parent = host.attachShadow({mode: 'closed'});
		}
		if (f.sandbox) {
			const box = document.createElement('iframe');
			box.setAttribute('sandbox', 'allow-scripts');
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
	fixture := framebusterFixture(t)
	port := fixture.URL[strings.LastIndexByte(fixture.URL, ':')+1:]
	seven := "http://seven.protected.test:" + port
	vault := "http://vault.secret.test:" + port
	ordinary := "http://page.ordinary.test:" + port
	framed := "http://frame.other.test:" + port
	b := launchBrowserOn(t, 0, "--site-per-process", "--disable-features=LocalNetworkAccessChecks", "--unsafely-treat-insecure-origin-as-secure="+seven, "--host-resolver-rules=MAP *.test 127.0.0.1")
	host := b.openPage(t, seven+"/seven")
	env := &linkEnv{t: t, b: b, origin: seven, p: host}
	env.a = startAttach(t, "--cdp", b.endpoint, "--origin", seven, "--origin", vault, "--name", "framebuster-node")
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
	frames := []map[string]any{
		{"src": framed + "/deny?tag=fb-xfo", "mark": true},
		{"src": framed + "/ancestors?tag=fb-csp", "mark": true},
		{"src": framed + "/kept?tag=fb-kept", "mark": true},
		{"src": framed + "/gzip?tag=fb-gzip", "mark": true},
		{"src": framed + "/redirect?tag=fb-redirect", "mark": true},
		{"src": framed + "/deny?tag=fb-shadow", "mark": true, "shadow": true},
		{"src": framed + "/nest?tag=fb-nest", "mark": true},
		{"src": framed + "/deny?tag=plain-xfo"},
		{"src": framed + "/ancestors?tag=plain-csp"},
		{"src": framed + "/deny?tag=sprinkle", "sandbox": true},
		{"src": vault + "/deny?tag=vault", "mark": true},
	}
	var ok bool
	host.eval(addFrames+"("+jsArgs(frames)+")", &ok)
	other := b.openTarget(t, ordinary+"/ordinary")
	other.eval("new Promise((r) => { const go = () => document.body ? r(true) : setTimeout(go, 50); go() })", &ok)
	other.eval(addFrames+"("+jsArgs([]map[string]any{{"src": framed + "/deny?tag=elsewhere", "mark": true}})+")", &ok)

	xfo := fb.want("fb-xfo", "loaded")
	fb.want("fb-csp", "loaded")
	fb.want("fb-kept", "loaded")
	fb.want("fb-gzip", "loaded")
	fb.want("fb-redirect", "loaded")
	fb.want("fb-shadow", "loaded")
	fb.want("fb-nest", "loaded")
	fb.want("fb-nest-inner", "refused")
	fb.want("plain-xfo", "refused")
	fb.want("plain-csp", "refused")
	fb.want("sprinkle", "refused")
	fb.want("vault", "refused")
	fb.want("elsewhere", "refused")
	if t.Failed() {
		t.Fatalf("node:\n%s", env.a.stderr.String())
	}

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

	t.Run("seven-tab-left-seven", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := host.session.Call(ctx, "Page.navigate", map[string]any{"url": ordinary + "/ordinary"}, nil); err != nil {
			t.Fatal(err)
		}
		host.eval("new Promise((r) => { const go = () => document.body && location.href.endsWith('/ordinary') ? r(true) : setTimeout(go, 50); go() })", &ok)
		host.eval(addFrames+"("+jsArgs([]map[string]any{{"src": framed + "/deny?tag=left", "mark": true}})+")", &ok)
		fb := framebusterBrowser{t: t, b: b}
		fb.want("left", "refused")
	})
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
