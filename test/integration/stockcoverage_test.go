package integration

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type coverageRevalidations struct{ css, js atomic.Int32 }

func coverageFixture(t *testing.T, counts *coverageRevalidations) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	send := func(kind, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", kind)
			_, _ = w.Write([]byte(body))
		}
	}
	revalidate := func(kind, body string, hits *atomic.Int32) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-cache")
			w.Header().Set("Content-Type", kind)
			w.Header().Set("ETag", `"v1"`)
			if r.Header.Get("If-None-Match") == `"v1"` {
				hits.Add(1)
				w.WriteHeader(http.StatusNotModified)
				return
			}
			_, _ = w.Write([]byte(body))
		}
	}
	mux.HandleFunc("/revalidate/{client}/etag.css", revalidate("text/css", ".etag{color:blue}", &counts.css))
	mux.HandleFunc("/revalidate/{client}/etag.js", revalidate("text/javascript", "globalThis.etagLoaded=true", &counts.js))
	mux.HandleFunc("/revalidate/{client}/{$}", send("text/html", `<!doctype html><link rel="stylesheet" href="etag.css"><script src="etag.js"></script><p class="etag">reload</p>`))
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
	var counts coverageRevalidations
	fixture := coverageFixture(t, &counts)
	url := strings.Replace(fixture.URL, "127.0.0.1", "localhost", 1) + "/cov"
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	upstream := linkGuardUpstream(ctx, t, env)
	for _, which := range []string{"puppeteer", "playwright"} {
		t.Run(which, func(t *testing.T) {
			css, js := counts.css.Load(), counts.js.Load()
			cmd := exec.CommandContext(ctx, requireNode(t), "testdata/stockcoverage.mjs", upstream, url, which)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("%s: %v\n%s", which, err, out)
			}
			if counts.css.Load() <= css || counts.js.Load() <= js {
				t.Fatalf("reload did not revalidate both resources: css=%d js=%d", counts.css.Load()-css, counts.js.Load()-js)
			}
			t.Logf("%s", out)
		})
	}
}
