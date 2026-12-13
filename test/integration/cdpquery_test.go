package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/browser"
	capcdp "github.com/ai-ecoverse/slicc-cli/internal/caps/cdp"
	"github.com/ai-ecoverse/slicc-cli/internal/cdp"
	"github.com/ai-ecoverse/slicc-cli/internal/flow"
	"github.com/ai-ecoverse/slicc-cli/internal/resume"
	"github.com/ai-ecoverse/slicc-cli/internal/signal"
	"github.com/ai-ecoverse/slicc-cli/internal/tui"
)

const (
	queryToken = "fake-query-token-5d8e2b47c1"
	queryOther = "fake-other-token-90a7e3f6b2"
)

type queryCDP struct {
	*fakeCDPBrowser
	qmu   sync.Mutex
	asked []string
	bare  []string
}

func newQueryCDP(t *testing.T, echo bool, script fakeScript) *queryCDP {
	t.Helper()
	q := &queryCDP{fakeCDPBrowser: &fakeCDPBrowser{script: script}}
	mux := http.NewServeMux()
	mux.HandleFunc("/json/version", func(w http.ResponseWriter, r *http.Request) {
		ws := "ws://" + r.Host + "/devtools/browser/fake"
		if echo {
			ws += "?token=" + queryToken
		}
		_ = json.NewEncoder(w).Encode(map[string]string{
			"Browser":              "Chrome/154.0.8037.98",
			"Protocol-Version":     "1.3",
			"User-Agent":           "Mozilla/5.0 Fake Chrome/154.0.8037.98 Safari/537.36",
			"webSocketDebuggerUrl": ws,
		})
	})
	mux.HandleFunc("/json/list", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("[]")) })
	mux.HandleFunc("/devtools/browser/fake", q.serve)
	q.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ok := r.URL.Query().Get("token") == queryToken
		q.qmu.Lock()
		if ok {
			q.asked = append(q.asked, r.URL.Path)
		} else {
			q.bare = append(q.bare, r.URL.Path)
		}
		q.qmu.Unlock()
		if !ok {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(q.srv.Close)
	return q
}

func (q *queryCDP) requests() ([]string, []string) {
	q.qmu.Lock()
	defer q.qmu.Unlock()
	return slices.Clone(q.asked), slices.Clone(q.bare)
}

func (q *queryCDP) sawWith(t *testing.T, paths ...string) {
	t.Helper()
	asked, bare := q.requests()
	if len(bare) > 0 {
		t.Fatalf("requests without the query: %v", bare)
	}
	for _, p := range paths {
		if !slices.Contains(asked, p) {
			t.Fatalf("no %s with the query; asked %v", p, asked)
		}
	}
}

func (q *queryCDP) id() string {
	return "cdp:" + strings.TrimPrefix(q.srv.URL, "http://")
}

func noQuery(t *testing.T, what string, outs ...string) {
	t.Helper()
	for _, s := range outs {
		if strings.Contains(s, queryToken) || strings.Contains(s, queryOther) {
			t.Fatalf("%s shows the query: %q", what, s)
		}
	}
}

func quietBrowser(string, json.RawMessage) (string, []string) { return "{}", nil }

func TestBrowsersSendsACDPURLsQueryAndNeverShowsIt(t *testing.T) {
	for _, echo := range []bool{false, true} {
		q := newQueryCDP(t, echo, quietBrowser)
		ws := "ws" + strings.TrimPrefix(q.srv.URL, "http") + "/devtools/browser/fake"
		for _, raw := range []string{
			q.srv.URL + "?token=" + queryToken,
			q.srv.URL + "/?token=" + queryToken,
			q.srv.URL + "/json/version?token=" + queryToken,
			strings.TrimPrefix(q.srv.URL, "http://") + "?token=" + queryToken,
			ws + "?token=" + queryToken,
		} {
			env := isolatedEnv(t, "SLICC_DEBUG=1")
			out, errOut, code := runWithEnv(t, env, "browsers", "--cdp", raw)
			if code != 0 || !strings.Contains(out, q.id()) {
				t.Fatalf("%s: code %d, stdout %q, stderr %q", raw, code, out, errOut)
			}
			noQuery(t, "the table", out, errOut)
			r, errOut := browsersJSON(t, env, "--cdp", raw)
			e := entryByCDP(r, q.srv.URL)
			if e == nil || e.Endpoint.WebSocketURL != ws {
				t.Fatalf("%s: --json %+v, stderr %q", raw, r.Entries, errOut)
			}
			b, _ := json.Marshal(r)
			noQuery(t, "--json", string(b), errOut)
		}
		q.sawWith(t, "/json/version", "/json/list")
	}
}

func TestBrowsersKeepsAWrongQueryOutOfItsError(t *testing.T) {
	q := newQueryCDP(t, false, quietBrowser)
	for _, raw := range []string{q.srv.URL + "?token=" + queryOther, q.srv.URL + "/json/version?a=1&token=" + queryOther} {
		out, errOut, code := runWithEnv(t, isolatedEnv(t, "SLICC_DEBUG=1"), "browsers", "--cdp", raw)
		if code != 0 || !strings.Contains(errOut, "403") || strings.Contains(out, q.id()) {
			t.Fatalf("%s: code %d, stdout %q, stderr %q", raw, code, out, errOut)
		}
		noQuery(t, "the error", out, errOut)
	}
	for _, raw := range []string{"http://127.0.0.1:1?token=" + queryToken, "ws://127.0.0.1:1/devtools/browser/x?token=" + queryToken, "http://127.0.0.1:1/%zz?token=" + queryToken} {
		r := runBin(t, isolatedEnv(t, "SLICC_DEBUG=1"), binary, "browsers", "--cdp", raw)
		if r.stderr == "" {
			t.Fatalf("%s: %+v", raw, r)
		}
		noQuery(t, "the error", r.stdout, r.stderr)
		r = runBin(t, isolatedEnv(t, "SLICC_DEBUG=1"), binary, "attach", "--no-kernel", "--no-jerk", "--cdp", raw)
		if r.code == 0 || r.stderr == "" {
			t.Fatalf("%s: %+v", raw, r)
		}
		noQuery(t, "attach's error", r.stdout, r.stderr)
	}
}

func TestTwoQueriesForOneBrowserAreRefused(t *testing.T) {
	q := newQueryCDP(t, false, quietBrowser)
	with := q.srv.URL + "?token=" + queryToken
	other := q.srv.URL + "/json/version?token=" + queryOther
	bare := strings.TrimPrefix(q.srv.URL, "http://")
	env := isolatedEnv(t)
	for _, args := range [][]string{
		{"browsers", "--cdp", with, "--cdp", other},
		{"browsers", "--json", "--cdp", with, "--cdp", bare},
		{"--json", "--no-kernel", "--no-jerk", "--cdp", with, "--cdp", other},
		{"attach", "--no-kernel", "--no-jerk", "--signal", "stdio", "--cdp", with, "--cdp-extra", other},
		{"attach", "--no-kernel", "--no-jerk", "--signal", "stdio", "--cdp", bare, "--cdp-extra", with},
		{"attach", "--no-kernel", "--no-jerk", "--signal", "stdio", "--cdp", bare, "--cdp-extra", with, "--cdp-extra", other},
	} {
		r := runBin(t, env, binary, args...)
		if r.code != 2 || !strings.Contains(r.stderr, "with different queries") || !strings.Contains(r.stderr, strings.TrimPrefix(q.srv.URL, "http://")) {
			t.Fatalf("%q: %+v", args, r)
		}
		noQuery(t, "the refusal", r.stdout, r.stderr)
	}
	if asked, bare := q.requests(); len(asked)+len(bare) > 0 {
		t.Fatalf("a refused pair reached the browser: %v %v", asked, bare)
	}
	r := runBin(t, env, binary, "attach", "--no-kernel", "--no-jerk", "--cdp", bare, "--cdp", with)
	if r.code != 2 || !strings.Contains(r.stderr, "--cdp names one browser") {
		t.Fatalf("a second --cdp: %+v", r)
	}
	noQuery(t, "a second --cdp", r.stdout, r.stderr)
}

func seeLineWithoutQuery(t *testing.T, lines <-chan string, want string) {
	t.Helper()
	deadline := time.After(30 * time.Second)
	for {
		select {
		case line, ok := <-lines:
			if !ok {
				t.Fatalf("attach ended before %q", want)
			}
			noQuery(t, "attach", line)
			if strings.Contains(line, want) {
				return
			}
		case <-deadline:
			t.Fatalf("no line %q", want)
		}
	}
}

func TestAttachSendsACDPURLsQueryOnEveryRequest(t *testing.T) {
	for _, echo := range []bool{false, true} {
		q := newQueryCDP(t, echo, quietBrowser)
		ws := "ws" + strings.TrimPrefix(q.srv.URL, "http") + "/devtools/browser/fake"
		for _, raw := range []string{q.srv.URL + "?token=" + queryToken, ws + "?token=" + queryToken} {
			lines := attachLines(t, isolatedEnv(t, "SLICC_DEBUG=1"), "--cdp", raw)
			seeLineWithoutQuery(t, lines, "connected to ")
			seeLineWithoutQuery(t, lines, "cdp: browser chrome is ")
			q.sawWith(t, "/json/version", "/json/list", "/devtools/browser/fake")
		}
		extra := newQueryCDP(t, echo, quietBrowser)
		lines := attachLines(t, isolatedEnv(t, "SLICC_DEBUG=1"), "--signal", "stdio", "--cdp-extra", extra.srv.URL+"?token="+queryToken)
		seeLineWithoutQuery(t, lines, "cdp: browser chrome is ")
		extra.sawWith(t, "/json/version", "/json/list", "/devtools/browser/fake")
	}
}

func TestDefaultSendsACDPURLsQueryAndKeepsItOutOfEvents(t *testing.T) {
	const page = "https://test.sliccy.ai/"
	q := newQueryCDP(t, true, func(method string, _ json.RawMessage) (string, []string) {
		if method == "Target.getTargets" {
			return fmt.Sprintf(`{"targetInfos":[{"targetId":"seven","type":"page","url":%q}]}`, page), nil
		}
		return "{}", nil
	})
	f := startFlow(t, isolatedEnv(t, signal.ReadyEnv+"=1h", "SLICC_DEBUG=1"), "--json", "--no-kernel", "--no-jerk", "--page", page,
		"--cdp", q.srv.URL+"?token="+queryToken, "--browser", q.id())
	d := f.next(t, "discovered")
	a := f.next(t, "attached")
	if a.Browser != q.id() || a.CDP != q.srv.URL || strings.Contains(a.WSURL, "?") {
		t.Fatalf("attached %s", a.raw)
	}
	f.waitStderr(t, "cdp: browser chrome is ")
	noQuery(t, "--json events", d.raw, a.raw)
	noQuery(t, "stderr", f.stderr.String())
	q.sawWith(t, "/json/version", "/json/list", "/devtools/browser/fake")
}

func TestAQueryStaysOutOfEndpointsRegistryAndResume(t *testing.T) {
	q := newQueryCDP(t, true, quietBrowser)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	raw := q.srv.URL + "?token=" + queryToken
	ep, err := browser.ProbeEndpoint(ctx, raw, browser.Options{NoProbe: true})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(ep)
	noQuery(t, "an endpoint", string(b), fmt.Sprintf("%v %+v %#v", ep, ep, ep), ep.CDP, ep.WebSocketURL)
	if ep.Query() != "token="+queryToken || !strings.Contains(ep.DialURL(), queryToken) || ep.Target() != raw {
		t.Fatalf("the endpoint lost its query: %q %q %q", ep.Query(), cdp.Redact(ep.DialURL()), cdp.Redact(ep.Target()))
	}
	var mu sync.Mutex
	var logs []string
	r := capcdp.NewRegistry(func(format string, a ...any) {
		mu.Lock()
		logs = append(logs, fmt.Sprintf(format, a...))
		mu.Unlock()
	})
	if _, err := r.Add(ctx, raw, true); err != nil {
		t.Fatal(err)
	}
	for _, again := range []string{q.srv.URL + "?token=" + queryOther, q.srv.URL} {
		_, err := r.Add(ctx, again, false)
		if err == nil || !strings.Contains(err.Error(), "with different queries") {
			t.Fatalf("%s: %v", cdp.Redact(again), err)
		}
		noQuery(t, "the registry's refusal", err.Error())
	}
	if _, err := r.Add(ctx, raw, false); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	noQuery(t, "the registry's log", logs...)
	mu.Unlock()
	q.sawWith(t, "/json/version", "/json/list", "/devtools/browser/fake")

	_, err = cdp.Dial(ctx, "ws://127.0.0.1:1/devtools/browser/x?a=1&token="+queryToken)
	if err == nil {
		t.Fatal("dialed a closed port")
	}
	noQuery(t, "a dial error", err.Error())
	_, err = http.Get("http://127.0.0.1:1/json/version?token=" + queryToken)
	if err == nil || !strings.Contains(err.Error(), queryToken) {
		t.Fatalf("premise: %v", err)
	}
	noQuery(t, "a redacted error", cdp.RedactError(err, "http://127.0.0.1:1/json/version?token="+queryToken).Error())

	var s resume.Session
	s.See(flow.Event{Event: flow.Attached, Browser: q.id(), Name: "Chrome", Role: flow.RoleSeven, CDP: ep.CDP, WebSocketURL: ep.WebSocketURL, Queried: true})
	st := s.State(tui.Settings{})
	sb, _ := json.Marshal(st)
	noQuery(t, "the resume state", string(sb))
	if len(st.Browsers) != 1 || !st.Browsers[0].Query || len(st.CDPs()) != 0 {
		t.Fatalf("a browser with a query must come from the command line again: %s", sb)
	}
}
