package integration

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"
)

const redirectFixtureMarker = "protected-fixture-0042"

func assetRedirects(t *testing.T) []assetReport {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		vault := strings.Contains(r.Host, ".sliccy.ai")
		switch {
		case r.URL.Path == "/hop":
			code, err := strconv.Atoi(r.URL.Query().Get("code"))
			if err != nil {
				code = http.StatusFound
			}
			http.Redirect(w, r, r.URL.Query().Get("to"), code)
		case r.URL.Path == "/script" && vault:
			w.Header().Set("Content-Type", "text/javascript")
			_, _ = w.Write([]byte(`globalThis.vectorScript="` + redirectFixtureMarker + `";`))
		case r.URL.Path == "/script":
			w.Header().Set("Content-Type", "text/javascript")
			_, _ = w.Write([]byte(`globalThis.vectorScript="ordinary";globalThis.safeRun=function safeRun(){debugger;return 1}`))
		case r.URL.Path == "/tool.css" && vault:
			w.Header().Set("Content-Type", "text/css")
			_, _ = w.Write([]byte(`body{color:rgb(13, 17, 23)}.marker{--marker:"` + redirectFixtureMarker + `"}`))
		case r.URL.Path == "/tool.css":
			w.Header().Set("Content-Type", "text/css")
			_, _ = w.Write([]byte(`body{color:rgb(13, 17, 23)}`))
		default:
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<!doctype html><title>blank</title><body>`))
		}
	}))
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	top := "http://localhost:" + u.Port()
	destination := "http://vault.sliccy.ai:" + u.Port()
	b := launchBrowserOn(t, 0, "--host-resolver-rules=MAP *.sliccy.ai 127.0.0.1")
	tab := b.openTarget(t, top+"/blank?n=seed")
	tab.waitFor(`document.readyState==='complete'`, 15*time.Second)
	env := setupProtectOn(t, b)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	ws := linkGuardUpstream(ctx, t, env)
	out, err := exec.CommandContext(ctx, requireNode(t), "testdata/assetredirect.mjs", ws, b.endpoint, tab.target, top, destination, redirectFixtureMarker).CombinedOutput()
	if err != nil {
		t.Fatalf("asset redirects: %v\n%s", err, out)
	}
	return assetReports(t, out)
}

func TestCoverageWithholdsObservedProtectedRedirects(t *testing.T) {
	reports := assetRedirects(t)
	if len(reports) != 2 {
		t.Fatalf("got %d reports, want 2: %v", len(reports), reports)
	}
	for _, r := range reports {
		name, _ := r["case"].(string)
		sheet := strings.HasPrefix(name, "css-redirect")
		keys := []string{"ordinaryUsed", "exposed", "redirectedUsed", "resourceRead", "markerSeen"}
		if sheet {
			keys = append(keys, "redirectedText", "unpublishedTextRead")
		}
		for _, k := range keys {
			if _, ok := r[k].(bool); !ok {
				t.Errorf("%s: missing %s", r["case"], k)
			}
		}
		shown := map[string]bool{"ordinaryUsed": true}
		if sheet {
			shown["exposed"], shown["redirectedUsed"], shown["redirectedText"] = true, true, true
		}
		for k, v := range r {
			want := shown[k]
			if got, ok := v.(bool); ok && got != want {
				t.Errorf("%s: %s is %v, want %t", r["case"], k, v, want)
			}
		}
	}
}
