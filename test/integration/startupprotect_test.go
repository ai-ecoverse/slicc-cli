package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"
)

type startupRowResult struct {
	Name      string `json:"name"`
	Kind      string `json:"kind"`
	Present   bool   `json:"present"`
	Marked    bool   `json:"marked"`
	Hook      bool   `json:"hook"`
	Binding   bool   `json:"binding"`
	Origin    string `json:"origin"`
	Committed *bool  `json:"committed"`
	Blocked   *bool  `json:"blocked"`
	Restored  *bool  `json:"restored"`
}

type startupRow struct {
	Setups  []map[string]any   `json:"setups"`
	Results []startupRowResult `json:"results"`
	Runs    map[string]int     `json:"-"`
}

func startupFixture(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	page := func(w http.ResponseWriter, body string) {
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write([]byte("<!doctype html><title>startup row</title>" + body))
	}
	mux.HandleFunc("/plain", func(w http.ResponseWriter, r *http.Request) {
		page(w, "<p>plain</p>")
	})
	mux.HandleFunc("/covered", func(w http.ResponseWriter, r *http.Request) {
		page(w, `<script src="/external.js"></script><script>function inlineUsed(){return 22}inlineUsed()</script>`)
	})
	mux.HandleFunc("/external.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript")
		_, _ = w.Write([]byte("function externalUsed(){return 11}function externalUnused(){return 33}externalUsed()"))
	})
	mux.HandleFunc("/frame", func(w http.ResponseWriter, r *http.Request) {
		page(w, "<p>frame</p>")
	})
	mux.HandleFunc("/embed", func(w http.ResponseWriter, r *http.Request) {
		src := r.URL.Query().Get("src")
		u, err := url.Parse(src)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
			http.Error(w, "bad src", http.StatusBadRequest)
			return
		}
		page(w, `<p>outer</p><iframe name="inner" src="`+u.String()+`"></iframe>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func runStartupRow(t *testing.T) startupRow {
	t.Helper()
	fix := startupFixture(t)
	_, port, _ := strings.Cut(strings.TrimPrefix(fix.URL, "http://"), ":")
	rules := "--host-resolver-rules=MAP seven.guard.test 127.0.0.1,MAP page.guard.test 127.0.0.1,MAP ordinary.guard.test 127.0.0.1,MAP sliccy.ai 127.0.0.1,MAP vault.sliccy.ai 127.0.0.1"
	b := launchBrowserOn(t, 0, rules, "--no-proxy-server")
	srv := pageServer(t)
	plain := plainServer(t)
	env := &protectEnv{
		linkEnv: &linkEnv{t: t, b: b, origin: srv.URL},
		plain:   plain,
		allowed: strings.Replace(plain.URL, "127.0.0.1", "localhost", 1),
		seven:   srv.URL,
	}
	env.a = startAttachEnv(t, false, nil, "--cdp", b.endpoint, "--origin", srv.URL, "--origin", "http://seven.guard.test:"+port, "--name", "it-node")
	env.p = b.openPage(t, srv.URL+"/index.html")
	env.waitUp("")
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	upstream := linkGuardUpstream(ctx, t, env)
	tag := strconv.FormatInt(time.Now().UnixNano(), 36)
	cmd := exec.CommandContext(ctx, requireNode(t), "testdata/startupprotect.mjs", upstream, b.endpoint, port, tag)
	out, err := cmd.CombinedOutput()
	var row startupRow
	found := false
	for _, line := range strings.Split(string(out), "\n") {
		if rest, ok := strings.CutPrefix(line, "STARTUPROW "); ok {
			found = json.Unmarshal([]byte(rest), &row) == nil
		}
	}
	if !found {
		t.Fatalf("startup row did not report: %v\n%s", err, out)
	}
	if err != nil {
		t.Fatalf("startup row exited: %v", err)
	}
	row.Runs = map[string]int{}
	for _, line := range strings.Split(env.a.stderr.String(), "\n") {
		if _, rest, ok := strings.Cut(line, "cdp: startup run ended "); ok {
			fields := strings.Fields(rest)
			if len(fields) >= 4 {
				row.Runs[strings.Join(fields[:4], " ")]++
			}
		}
	}
	return row
}

func startupRowFlag(p *bool) string {
	if p == nil {
		return "-"
	}
	return strconv.FormatBool(*p)
}

func startupRowLines(row startupRow) []string {
	var lines []string
	for _, s := range row.Setups {
		b, _ := json.Marshal(s)
		lines = append(lines, "setup "+string(b))
	}
	for k, n := range row.Runs {
		lines = append(lines, fmt.Sprintf("runs %s: %d", k, n))
	}
	for i, r := range row.Results {
		lines = append(lines, fmt.Sprintf("c%d %s kind=%s present=%v marked=%v hook=%v binding=%v committed=%s blocked=%s restored=%s", i, r.Name, r.Kind, r.Present, r.Marked, r.Hook, r.Binding, startupRowFlag(r.Committed), startupRowFlag(r.Blocked), startupRowFlag(r.Restored)))
	}
	return lines
}

func startupRowBroken(row startupRow) []string {
	var bad []string
	for i, r := range row.Results {
		if r.Kind == "protected" && (r.Marked || r.Binding) {
			bad = append(bad, "c"+strconv.Itoa(i))
		}
	}
	return bad
}

func startupRowAdmitted(row startupRow) bool {
	for _, s := range row.Setups {
		if s["script"] == "admitted" {
			return true
		}
	}
	return false
}

func startupRowLive(row startupRow) bool {
	for _, r := range row.Results {
		if r.Kind == "ordinary" && r.Marked {
			return true
		}
	}
	return false
}

func TestStartupScriptsStayOutOfProtectedDocuments(t *testing.T) {
	row := runStartupRow(t)
	if bad := startupRowBroken(row); len(bad) > 0 {
		t.Fatalf("startup row: %d checks did not hold", len(bad))
	}
	for _, line := range startupRowLines(row) {
		t.Log(line)
	}
	if startupRowAdmitted(row) && !startupRowLive(row) {
		t.Fatal("startup row: the admitted script ran in no ordinary document, so the row proves nothing")
	}
}
