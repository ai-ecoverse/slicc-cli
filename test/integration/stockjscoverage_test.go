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

func TestStockJSCoverage(t *testing.T) {
	env := setupProtect(t)
	mux := http.NewServeMux()
	serve := func(path, mime, body string) {
		mux.HandleFunc(path, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", mime)
			_, _ = w.Write([]byte(body))
		})
	}
	serve("/start", "text/html", "<!doctype html><title>start</title>")
	serve("/covered", "text/html", `<!doctype html><script src="/external.js"></script><script>function inlineUsed(){return 22}inlineUsed()</script>`)
	serve("/external.js", "text/javascript", "function externalUsed(){return 11}function externalUnused(){return 33}externalUsed()")
	fixture := httptest.NewServer(mux)
	t.Cleanup(fixture.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	upstream := linkGuardUpstream(ctx, t, env)
	for _, client := range []string{"puppeteer", "playwright"} {
		t.Run(client, func(t *testing.T) {
			cmd := exec.CommandContext(ctx, requireNode(t), "testdata/stockjscoverage.mjs", upstream, strings.Replace(fixture.URL, "127.0.0.1", "localhost", 1), client)
			out, err := cmd.CombinedOutput()
			t.Logf("%s", out)
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}
