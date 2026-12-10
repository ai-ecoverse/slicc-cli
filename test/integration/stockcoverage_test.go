package integration

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func coverageFixture(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	send := func(kind, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", kind)
			_, _ = w.Write([]byte(body))
		}
	}
	mux.HandleFunc("/cov", send("text/html", `<!doctype html><title>coverage</title>
<link rel="stylesheet" href="/a.css">
<link rel="stylesheet" href="/hop-css">
<style>.inline{color:red}.inlineunused{color:blue}</style>
<script src="/a.js"></script>
<script src="/hop-js"></script>
<script>function inlineUsed(){return 1}function inlineUnused(){return 2}inlineUsed();eval('function evalUsed(){return 3}evalUsed()')</script>
<p class="used inline other">coverage</p>
<iframe src="/inner"></iframe>`))
	mux.HandleFunc("/inner", send("text/html", `<!doctype html><title>inner</title><link rel="stylesheet" href="/c.css"><script src="/c.js"></script><p class="framed">inner</p>`))
	mux.HandleFunc("/a.js", send("text/javascript", "function aUsed(){return 1}function aUnused(){return 2}aUsed();"))
	mux.HandleFunc("/b.js", send("text/javascript", "function bUsed(){return 1}function bUnused(){return 2}bUsed();"))
	mux.HandleFunc("/c.js", send("text/javascript", "function cUsed(){return 1}function cUnused(){return 2}cUsed();"))
	mux.HandleFunc("/a.css", send("text/css", ".used{color:green}.unused{color:pink}"))
	mux.HandleFunc("/b.css", send("text/css", ".other{color:green}.otherunused{color:pink}"))
	mux.HandleFunc("/c.css", send("text/css", ".framed{color:green}.frameunused{color:pink}"))
	mux.HandleFunc("/hop-js", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/b.js", http.StatusFound) })
	mux.HandleFunc("/hop-css", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/b.css", http.StatusFound) })
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestStockCSSCoverage(t *testing.T) {
	env := setupProtect(t)
	fixture := coverageFixture(t)
	url := strings.Replace(fixture.URL, "127.0.0.1", "localhost", 1) + "/cov"
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	upstream := linkGuardUpstream(ctx, t, env)
	for _, which := range []string{"puppeteer", "playwright"} {
		t.Run(which, func(t *testing.T) {
			cmd := exec.CommandContext(ctx, requireNode(t), "testdata/stockcoverage.mjs", upstream, url, which)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("%s: %v\n%s", which, err, out)
			}
			t.Logf("%s", out)
		})
	}
}
