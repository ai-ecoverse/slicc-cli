//go:build !windows

package integration

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/cdp"
	"github.com/ai-ecoverse/slicc-cli/internal/lease"
)

type leaseInUse struct {
	*coldFixture
	owner   *chromeProc
	site    string
	arrived chan struct{}
}

func newLeaseInUse(t *testing.T) *leaseInUse {
	t.Helper()
	l := &leaseInUse{arrived: make(chan struct{}, 1)}
	html := func(w http.ResponseWriter, body string) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, body)
	}
	other := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { html(w, "<p>FRAMED TEXT</p>") }))
	t.Cleanup(other.Close)
	mux := http.NewServeMux()
	mux.HandleFunc("/start", func(w http.ResponseWriter, _ *http.Request) { html(w, "<h1>Start page</h1>") })
	mux.HandleFunc("/moved", func(w http.ResponseWriter, _ *http.Request) { html(w, "<h1>Moved page</h1>") })
	mux.HandleFunc("/child", func(w http.ResponseWriter, _ *http.Request) { html(w, "<p>FRAMED TEXT</p>") })
	mux.HandleFunc("/frames", func(w http.ResponseWriter, _ *http.Request) {
		html(w, `<h1>Top page</h1><iframe src="`+other.URL+`/child"></iframe><iframe sandbox src="/child"></iframe><iframe srcdoc="<p>FRAMED TEXT</p>"></iframe><iframe src="data:text/html,<p>FRAMED TEXT</p>"></iframe>`)
	})
	mux.HandleFunc("/slow", func(_ http.ResponseWriter, r *http.Request) {
		select {
		case l.arrived <- struct{}{}:
		default:
		}
		<-r.Context().Done()
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	site := httptest.NewTLSServer(mux)
	t.Cleanup(site.Close)
	l.site = site.URL
	l.coldFixture = newColdFixture(t, false)
	spki := sha256.Sum256(site.Certificate().RawSubjectPublicKeyInfo)
	l.owner = launchBrowserOn(t, 0, "--ignore-certificate-errors-spki-list="+base64.StdEncoding.EncodeToString(spki[:]), "--no-proxy-server")
	l.endpoint = l.owner.endpoint
	_, l.page = launchWithPage(t, pageServer(t).URL+"/index.html?lease")
	newTrayLeader(t, l.hub, l.page, l.tray)
	l.page.eval("leaseFingerprint()", &l.seven)
	l.page.eval("leaseTest.init()", &l.jkt)
	cmd := startLeaseFollower(t, l.coldFixture, l.hub.joinURL(l.tray))
	(&attachProc{cmd: cmd, stderr: cmd.Stderr.(*syncBuffer)}).waitStderr(t, "linked to", 30*time.Second)
	l.page.waitUp(t, "")
	return l
}

func (l *leaseInUse) cli(t *testing.T, args ...string) string {
	t.Helper()
	cmd := exec.Command(binary, append([]string{"lease"}, args...)...)
	cmd.Env = l.env
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("lease %s: %v: %s", args[0], err, out)
	}
	return string(out)
}

func (l *leaseInUse) request(t *testing.T, kind, url string, ttl int) string {
	t.Helper()
	var r struct{ Type, Request string }
	l.page.eval("leaseTest.request("+jsArgs([]lease.Rule{{Kind: kind, URL: url}}, map[string]int{"ttlSeconds": ttl})+")", &r)
	if r.Type != "pending" || r.Request == "" {
		t.Fatalf("request for %s: %+v", url, r)
	}
	return r.Request
}

func (l *leaseInUse) grant(t *testing.T, kind, url string, ttl int) string {
	t.Helper()
	l.request(t, kind, url, ttl)
	l.cli(t, "grant", "--no-input", "--link", "nostate", "--browser", l.endpoint, "--to", "jkt:"+l.jkt, "--allow", url, "--for", fmt.Sprintf("%ds", ttl))
	var id string
	l.page.eval("leaseTest.grant()", &id)
	l.connects(t, "ready")
	return id
}

func (l *leaseInUse) connects(t *testing.T, want string) {
	t.Helper()
	var got string
	l.page.eval("leaseTest.connect()", &got)
	if got != want {
		t.Fatalf("connecting with the lease: %q, want %q", got, want)
	}
}

func (l *leaseInUse) action(op string, args any) map[string]any {
	var reply map[string]any
	l.page.eval("leaseTest.action("+jsArgs(op, args)+")", &reply)
	return reply
}

func (l *leaseInUse) open(t *testing.T, path string) {
	t.Helper()
	if v := l.action("goto", map[string]string{"url": l.site + path}); v["type"] != "result" {
		t.Fatalf("goto %s: %v", path, v)
	}
}

func (l *leaseInUse) reads(t *testing.T, want string) string {
	t.Helper()
	var last string
	for deadline := time.Now().Add(6 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if last = fmt.Sprint(l.action("snapshot", map[string]any{})); strings.Contains(last, want) {
			return last
		}
	}
	t.Fatalf("snapshot never read %q: %s", want, last)
	return ""
}

func (l *leaseInUse) tabs(t *testing.T) []cdp.TargetInfo {
	t.Helper()
	targets, err := l.owner.client.Targets(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return slices.DeleteFunc(targets, func(ti cdp.TargetInfo) bool {
		return ti.Type != "page" || !strings.HasPrefix(ti.URL, l.site)
	})
}

func (l *leaseInUse) closes(t *testing.T) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); len(l.tabs(t)) != 0; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the leased tab stayed open")
		}
	}
}

func (l *leaseInUse) revoke(t *testing.T, id string) {
	t.Helper()
	l.cli(t, "revoke", id)
	l.closes(t)
}

func (l *leaseInUse) inTab(t *testing.T, expr string, done func(cdp.TargetInfo) bool) {
	t.Helper()
	tabs := l.tabs(t)
	if len(tabs) != 1 {
		t.Fatalf("want one leased tab, got %v", tabs)
	}
	s, err := l.owner.client.Attach(t.Context(), tabs[0].TargetID)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Detach(t.Context()) }()
	if err := s.Evaluate(t.Context(), expr, cdp.EvaluateOptions{AwaitPromise: true, ReturnByValue: true}, nil); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if tabs = l.tabs(t); len(tabs) == 1 && done(tabs[0]) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("after %s: %v", expr, tabs)
		}
	}
}

func (l *leaseInUse) runSlowGoto(t *testing.T) {
	t.Helper()
	l.page.eval("(globalThis.running = leaseTest.action("+jsArgs("goto", map[string]string{"url": l.site + "/slow"})+").then(r => r.type, e => e.code || String(e)), true)", nil)
	select {
	case <-l.arrived:
	case <-time.After(10 * time.Second):
		t.Fatal("the slow page was never requested")
	}
}

func (l *leaseInUse) endedWith(t *testing.T, reason string) {
	t.Helper()
	var got string
	l.page.evalWithin("running", &got, 20*time.Second)
	if got == "result" {
		t.Fatal("the running action still reported a result")
	}
	l.connects(t, reason)
	l.closes(t)
}

func (l *leaseInUse) reviewRefuses(t *testing.T, name, id, holder, allow, ttl string) {
	t.Helper()
	p := startTTY(t, l.env, "lease", "review", "--plain", "--to", "jkt:"+holder, "--allow", allow, "--for", ttl)
	p.exit(t, 1, 20*time.Second)
	if s := p.text(); !strings.Contains(s, "no matching proven request") || strings.Contains(s, "Type APPROVE") {
		t.Fatalf("%s: review offered another request:\n%s", name, s)
	}
	l.onlyPending(t, name, id)
}

func (l *leaseInUse) onlyPending(t *testing.T, name, id string) {
	t.Helper()
	var s lease.Snapshot
	if err := json.Unmarshal([]byte(l.cli(t, "status")), &s); err != nil {
		t.Fatal(err)
	}
	if len(s.Active) != 0 || len(s.Pending) != 1 || s.Pending[0].Request != id {
		t.Fatalf("%s: review changed the request: %+v", name, s)
	}
}

func TestSignedLeaseInUse(t *testing.T) {
	l := newLeaseInUse(t)
	run := func(name string, row func(t *testing.T)) {
		t.Run(name, func(t *testing.T) {
			outer := l.page.t
			l.page.t = t
			defer func() { l.page.t = outer }()
			row(t)
		})
	}
	run("RevokedDuringGoto", func(t *testing.T) {
		id := l.grant(t, "origin", l.site, 300)
		l.open(t, "/start")
		l.runSlowGoto(t)
		l.cli(t, "revoke", id)
		l.endedWith(t, "E_REVOKED")
	})
	run("ExpiredDuringGoto", func(t *testing.T) {
		l.grant(t, "origin", l.site, 5)
		l.open(t, "/start")
		l.runSlowGoto(t)
		l.endedWith(t, "E_EXPIRED")
	})
	run("PageMovesItself", func(t *testing.T) {
		for _, row := range []struct{ kind, url, move, want string }{
			{"exact", l.site + "/start", "location.assign('/moved')", "E_SCOPE"},
			{"exact", l.site + "/start", "history.pushState(null, '', '/moved')", "E_SCOPE"},
			{"origin", l.site, "location.assign('/moved')", "Moved page"},
			{"origin", l.site, "history.pushState(null, '', '/moved')", "Start page"},
		} {
			id := l.grant(t, row.kind, row.url, 300)
			l.open(t, "/start")
			l.reads(t, "Start page")
			l.inTab(t, row.move, func(ti cdp.TargetInfo) bool { return ti.URL == l.site+"/moved" })
			if row.kind == "origin" {
				l.reads(t, row.want)
			} else if v := l.action("snapshot", map[string]any{}); v["reason"] != row.want || v["result"] != nil {
				t.Fatalf("%s after %s: %v", row.kind, row.move, v)
			}
			l.revoke(t, id)
		}
	})
	run("FramedTextIsNotRead", func(t *testing.T) {
		id := l.grant(t, "origin", l.site, 300)
		l.open(t, "/frames")
		l.inTab(t, "new Promise(r => document.readyState === 'complete' ? r() : addEventListener('load', () => r()))", func(cdp.TargetInfo) bool { return true })
		if s := l.reads(t, "Top page"); strings.Count(s, "[frame]") != 4 || strings.Contains(s, "FRAMED TEXT") {
			t.Fatalf("a page with four frames: %s", s)
		}
		l.revoke(t, id)
	})
	run("ReconnectsAfterAReset", func(t *testing.T) {
		id := l.grant(t, "origin", l.site, 300)
		l.open(t, "/start")
		l.page.eval("leaseTest.drop()", nil)
		l.connects(t, "ready")
		l.reads(t, "Start page")
		l.revoke(t, id)
	})
	run("ReviewNeedsTheSameRequest", func(t *testing.T) {
		id := l.request(t, "origin", l.site, 900)
		l.reviewRefuses(t, "root page for a site", id, l.jkt, l.site+"/", "15m")
		l.reviewRefuses(t, "duration", id, l.jkt, l.site, "16m")
		l.reviewRefuses(t, "holder", id, strings.Repeat("A", 43), l.site, "15m")
		p := startTTY(t, l.env, "lease", "review", "--plain", "--to", "jkt:"+l.jkt, "--allow", l.site, "--for", "15m")
		p.wait(t, 0, "Type APPROVE")
		p.keys(t, "\n")
		p.exit(t, 1, 20*time.Second)
		l.onlyPending(t, "cancelled", id)
		l.cli(t, "deny", id)
		id = l.request(t, "exact", l.site+"/a", 900)
		l.reviewRefuses(t, "folder for a page", id, l.jkt, l.site+"/a/**", "15m")
		l.reviewRefuses(t, "trailing slash", id, l.jkt, l.site+"/a/", "15m")
		l.cli(t, "deny", id)
	})
}
