package integration

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestCoverageDocumentScripts(t *testing.T) {
	const fn = "globalThis.fire=function fixture(){debugger;globalThis.done=true}"
	pages := map[string]string{"/start": "start", "/classic": "<script>" + fn + "</script>", "/module": "<script type=module>" + fn + "</script>", "/handler": `<button onclick="debugger;globalThis.done=true">run</button>`, "/javascript": `<a href="javascript:debugger;globalThis.done=true;void 0">run</a>`}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := pages[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = fmt.Fprint(w, `<!doctype html><meta charset=utf-8><style>button,a{display:block;position:fixed;inset:0}</style><body>`+body)
	}))
	t.Cleanup(srv.Close)
	env := setupProtect(t)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	ws := linkGuardUpstream(ctx, t, env)
	cmd := exec.CommandContext(ctx, requireNode(t), "testdata/inlinecoverage.mjs", ws, env.b.endpoint, strings.Replace(srv.URL, "127.0.0.1", "localhost", 1))
	out, err := cmd.CombinedOutput()
	t.Logf("%s", out)
	if err != nil {
		t.Fatal(err)
	}
}
