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

func measureSettingCarry(t *testing.T) map[string][]carryRow {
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
	defer cancel()
	upstream := linkGuardUpstream(ctx, t, env)
	targets := map[string]string{
		"ordinary":      "http://localhost:" + portText,
		"seven":         fx.srv.URL,
		"vault":         "http://vault.sliccy.ai:" + portText,
		"apex":          "http://sliccy.ai:" + portText,
		"sameSiteSeven": fx.other.URL,
	}
	tj, _ := json.Marshal(targets)
	legs := map[string][]carryRow{}
	for _, leg := range []string{"control", "guarded"} {
		out, err := exec.CommandContext(ctx, requireNode(t), "testdata/settingcarry.mjs", leg, upstream, b.endpoint, string(tj)).CombinedOutput()
		for _, line := range strings.Split(string(out), "\n") {
			if !strings.HasPrefix(line, "CARRY ") {
				if strings.TrimSpace(line) != "" {
					t.Log(line)
				}
				continue
			}
			var r carryRow
			if json.Unmarshal([]byte(strings.TrimPrefix(line, "CARRY ")), &r) != nil {
				t.Fatalf("bad row %s", line)
			}
			t.Logf("%s %s %s %s answer=%q effective=%v reached=%v restore=%s carried=%v affected=%v reset=%v present=%q readmitted=%q harness=%q", r.Leg, r.Phase, r.Target, r.Setting, r.Answer, r.Effective, r.Reached, r.Restore, r.Carried, r.Affected, r.Reset, r.WhilePresent, r.Readmitted, r.Harness)
			legs[leg] = append(legs[leg], r)
		}
		if err != nil {
			t.Fatalf("%s: %v", leg, err)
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
	for _, r := range legs["guarded"] {
		if r.Phase == "samesite" && r.Carried {
			carried++
		}
		if r.Phase == "later" && !r.Reset {
			kept++
		}
	}
	if carried != 8 || kept != 8 {
		t.Fatalf("without the frame guard the rows must fail: %d of 8 same-process rows carried, %d of 8 later rows kept the setting", carried, kept)
	}
}
