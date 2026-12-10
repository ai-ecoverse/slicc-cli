package integration

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const settingCarryRows = 48

type carryFixture struct {
	mu    sync.Mutex
	hits  []string
	srv   *httptest.Server
	other *httptest.Server
}

func newCarryFixture(t *testing.T) *carryFixture {
	t.Helper()
	f := &carryFixture{}
	mux := http.NewServeMux()
	note := func(r *http.Request) {
		f.mu.Lock()
		f.hits = append(f.hits, r.Host+r.URL.RequestURI())
		f.mu.Unlock()
	}
	mux.HandleFunc("/page", func(w http.ResponseWriter, r *http.Request) {
		note(r)
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<!doctype html><link rel=icon href="data:,"><title>carry</title><script>globalThis.__persisted=false;addEventListener('pageshow',e=>{globalThis.__persisted=e.persisted})</script><p>carry</p>`))
	})
	mux.HandleFunc("/host", func(w http.ResponseWriter, r *http.Request) {
		note(r)
		w.Header().Set("Content-Type", "text/html")
		frame := ""
		if src := r.URL.Query().Get("src"); src != "" {
			b, _ := json.Marshal(src)
			frame = `<iframe id=f></iframe><script>document.getElementById('f').src=` + string(b) + `</script>`
		}
		_, _ = w.Write([]byte(`<!doctype html><link rel=icon href="data:,"><title>host</title>` + frame))
	})
	mux.HandleFunc("/ping", func(w http.ResponseWriter, r *http.Request) {
		note(r)
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write([]byte("pong"))
	})
	mux.HandleFunc("/cached", func(w http.ResponseWriter, r *http.Request) {
		note(r)
		w.Header().Set("Cache-Control", "max-age=3600")
		_, _ = w.Write([]byte("cached"))
	})
	mux.HandleFunc("/__hits", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		b, _ := json.Marshal(f.hits)
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(b)
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	f.other = httptest.NewServer(mux)
	t.Cleanup(f.other.Close)
	return f
}

type carryRow struct {
	Leg              string          `json:"leg"`
	Phase            string          `json:"phase"`
	Target           string          `json:"target"`
	Setting          string          `json:"setting"`
	Answer           string          `json:"answer"`
	Effective        bool            `json:"effective"`
	Reached          bool            `json:"reached"`
	Restore          string          `json:"restore"`
	Carried          bool            `json:"carried"`
	Affected         bool            `json:"requestAffected"`
	Reset            bool            `json:"reset"`
	WhilePresent     string          `json:"whilePresent"`
	Readmitted       string          `json:"readmitted"`
	ReadmitEffective bool            `json:"readmitEffective"`
	Evidence         json.RawMessage `json:"evidence"`
	Harness          string          `json:"harness"`
}

type carrySetup struct {
	ctx      context.Context
	upstream string
	endpoint string
	targets  string
}

func setupCarry(t *testing.T) carrySetup {
	t.Helper()
	fx := newCarryFixture(t)
	_, port := hostPort(t, strings.TrimPrefix(fx.srv.URL, "http://"))
	portText := strconv.Itoa(port)
	b := launchBrowserOn(t, 0, "--host-resolver-rules=MAP vault.sliccy.ai 127.0.0.1,MAP sliccy.ai 127.0.0.1")
	srv := pageServer(t)
	env := &protectEnv{linkEnv: &linkEnv{t: t, b: b, origin: srv.URL}, seven: srv.URL}
	env.a = startAttachEnv(t, false, nil, "--cdp", b.endpoint, "--origin", srv.URL, "--origin", fx.srv.URL, "--name", "it-node")
	env.p = b.openPage(t, srv.URL+"/index.html")
	env.waitUp("")
	ctx, cancel := context.WithTimeout(context.Background(), 14*time.Minute)
	t.Cleanup(cancel)
	upstream := linkGuardUpstream(ctx, t, env)
	targets := map[string]string{
		"ordinary":      "http://localhost:" + portText,
		"seven":         fx.srv.URL,
		"vault":         "http://vault.sliccy.ai:" + portText,
		"apex":          "http://sliccy.ai:" + portText,
		"sameSiteSeven": fx.other.URL,
	}
	tj, _ := json.Marshal(targets)
	return carrySetup{ctx, upstream, b.endpoint, string(tj)}
}

func measureSettingCarry(t *testing.T) map[string][]carryRow {
	t.Helper()
	c := setupCarry(t)
	ctx, upstream, tj := c.ctx, c.upstream, c.targets
	legs := map[string][]carryRow{}
	for _, leg := range []string{"control", "guarded"} {
		out, err := exec.CommandContext(ctx, requireNode(t), "testdata/settingcarry.mjs", leg, upstream, c.endpoint, tj).CombinedOutput()
		var other []string
		for _, line := range strings.Split(string(out), "\n") {
			if !strings.HasPrefix(line, "CARRY ") {
				other = append(other, line)
				continue
			}
			var r carryRow
			if json.Unmarshal([]byte(strings.TrimPrefix(line, "CARRY ")), &r) != nil {
				t.Fatalf("bad row %s", line)
			}
			legs[leg] = append(legs[leg], r)
		}
		if err != nil {
			t.Fatalf("%s: %v\n%s", leg, err, strings.Join(other, "\n"))
		}
		if len(legs[leg]) != settingCarryRows {
			t.Fatalf("%s: %d rows, want %d", leg, len(legs[leg]), settingCarryRows)
		}
	}
	return legs
}

func carryRefused(answer, want string) bool {
	return answer == want
}

func checkControlCarry(t *testing.T, r carryRow) {
	t.Helper()
	switch {
	case r.Harness != "":
		t.Errorf("control %s %s %s: incomplete: %s", r.Phase, r.Target, r.Setting, r.Harness)
	case !r.Effective:
		t.Errorf("control %s %s %s: the setting had no effect on the ordinary page (answer %s)", r.Phase, r.Target, r.Setting, r.Answer)
	case r.Phase != "iframe" && !r.Carried && !r.Affected:
		t.Errorf("control %s %s %s: the measurement saw no carry (reached %v restore %s)", r.Phase, r.Target, r.Setting, r.Reached, r.Restore)
	}
}

func checkGuardedCarry(t *testing.T, r carryRow) {
	t.Helper()
	if r.Setting == "setCacheDisabled" && (r.Phase == "samesite" || r.Phase == "later") {
		checkGuardedCache(t, r)
		return
	}
	admitted := r.Answer == "ok"
	switch {
	case r.Harness != "":
		t.Errorf("guarded %s %s %s: incomplete: %s", r.Phase, r.Target, r.Setting, r.Harness)
	case r.Carried:
		t.Errorf("guarded %s %s %s: the setting reached the protected document (restore %s)", r.Phase, r.Target, r.Setting, r.Restore)
	case admitted && !r.Effective:
		t.Errorf("guarded %s %s %s: admitted without effect on the ordinary page", r.Phase, r.Target, r.Setting)
	case (r.Phase == "navigate" || r.Phase == "external" || r.Phase == "later") && !admitted:
		t.Errorf("guarded %s %s %s: refused on an ordinary page: %s", r.Phase, r.Target, r.Setting, r.Answer)
	case (r.Phase == "navigate" || r.Phase == "external") && r.Reached:
		t.Errorf("guarded %s %s %s: the protected document committed in the tab", r.Phase, r.Target, r.Setting)
	case r.Phase == "bfcache" && !carryRefused(r.Answer, refusedHistoryText):
		t.Errorf("guarded bfcache %s %s: want the history refusal, got %q", r.Target, r.Setting, r.Answer)
	case r.Phase == "samesite" && !carryRefused(r.Answer, refusedFrameSettingsText):
		t.Errorf("guarded samesite %s %s: want the frame refusal, got %q", r.Target, r.Setting, r.Answer)
	case r.Phase == "iframe" && !admitted && !carryRefused(r.Answer, refusedFrameSettingsText):
		t.Errorf("guarded iframe %s %s: unexpected answer %q", r.Target, r.Setting, r.Answer)
	case r.Phase == "later" && !r.Reset:
		t.Errorf("guarded later %s %s: the setting stayed in force after a protected frame appeared", r.Target, r.Setting)
	case r.Phase == "later" && r.WhilePresent != refusedFrameSettingsText:
		t.Errorf("guarded later %s %s: want the frame refusal while the frame is present, got %q", r.Target, r.Setting, r.WhilePresent)
	case r.Phase == "later" && (r.Readmitted != "ok" || !r.ReadmitEffective):
		t.Errorf("guarded later %s %s: not admitted again after the frame left: %q effective %v", r.Target, r.Setting, r.Readmitted, r.ReadmitEffective)
	}
}

func checkGuardedCache(t *testing.T, r carryRow) {
	t.Helper()
	switch {
	case r.Harness != "":
		t.Errorf("guarded %s %s %s: incomplete: %s", r.Phase, r.Target, r.Setting, r.Harness)
	case r.Answer != "ok" || !r.Effective:
		t.Errorf("guarded %s %s %s: a disabled cache is admitted on a page with a protected frame: %q effective %v", r.Phase, r.Target, r.Setting, r.Answer, r.Effective)
	case r.Phase == "later" && (r.WhilePresent != "ok" || r.Readmitted != "ok"):
		t.Errorf("guarded later %s %s: a disabled cache stays admitted while the frame is present and after: %q then %q", r.Target, r.Setting, r.WhilePresent, r.Readmitted)
	}
}

func TestCDPNetworkSettingsDoNotCarryIntoProtectedDocuments(t *testing.T) {
	legs := measureSettingCarry(t)
	for _, r := range legs["control"] {
		checkControlCarry(t, r)
	}
	for _, r := range legs["guarded"] {
		checkGuardedCarry(t, r)
	}
}

func TestCDPNetworkSettingsFrameGuardMutant(t *testing.T) {
	t.Setenv("SLICC_TEST_ATTACH_BINARY", buildSwitchesBinary(t, "internal/caps/cdp/recovery_switches.go", "test/integration/testdata/recovery/mutation_frames_unguarded.go"))
	legs := measureSettingCarry(t)
	carried, kept := 0, 0
	var later []string
	for _, r := range legs["guarded"] {
		if r.Setting == "setCacheDisabled" {
			continue
		}
		if r.Phase == "samesite" && r.Carried {
			carried++
		}
		if r.Phase == "later" {
			if !r.Reset {
				kept++
			}
			later = append(later, r.Target+" "+r.Setting+" reset="+strconv.FormatBool(r.Reset)+" harness="+r.Harness)
		}
	}
	if carried != 6 || kept == 0 {
		t.Fatalf("without the frame guard the rows must fail: %d of 6 same-process network-condition rows carried, %d later rows kept the setting: %v", carried, kept, later)
	}
	t.Logf("without the frame guard %d of 6 later network-condition rows kept the setting: %v", kept, later)
}

type frameRouteRow struct {
	Target       string `json:"target"`
	Framed       bool   `json:"framed"`
	PageRoute    string `json:"pageRoute"`
	PageTitle    string `json:"pageTitle"`
	ContextRoute string `json:"contextRoute"`
	ContextTitle string `json:"contextTitle"`
	Offline      string `json:"offline"`
	Harness      string `json:"harness"`
}

func TestCDPPlaywrightRoutesOnAPageWithAProtectedFrame(t *testing.T) {
	c := setupCarry(t)
	out, err := exec.CommandContext(c.ctx, requireNode(t), "testdata/frameroute.mjs", c.upstream, c.endpoint, c.targets).CombinedOutput()
	if err != nil {
		t.Fatalf("frame route: %v\n%s", err, out)
	}
	seen := 0
	for _, line := range strings.Split(string(out), "\n") {
		rest, ok := strings.CutPrefix(line, "FRAMEROUTE ")
		if !ok {
			continue
		}
		var r frameRouteRow
		if err := json.Unmarshal([]byte(rest), &r); err != nil {
			t.Fatalf("bad row %q", line)
		}
		seen++
		t.Logf("%+v", r)
		switch {
		case r.Harness != "" || !r.Framed:
			t.Errorf("%s: incomplete: %+v", r.Target, r)
		case r.PageRoute != "ok" || r.PageTitle != "routed-page":
			t.Errorf("%s: page.route must work on a page holding a same-process protected frame: %+v", r.Target, r)
		case r.ContextRoute != "ok" || r.ContextTitle != "routed-context":
			t.Errorf("%s: context.route must work on a page holding a same-process protected frame: %+v", r.Target, r)
		case r.Offline != refusedFrameSettingsText:
			t.Errorf("%s: context.setOffline must stay refused while the frame is present: %+v", r.Target, r)
		}
	}
	if seen != 2 {
		t.Fatalf("want 2 rows, got %d\n%s", seen, out)
	}
}
