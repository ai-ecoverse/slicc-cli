package integration

import (
	"context"
	"encoding/json"
	"os/exec"
	"strings"
	"testing"
	"time"
)

type stockStartupResult struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
}

func TestStockClientStartupScripts(t *testing.T) {
	env := setupProtect(t)
	fixture := startupFixture(t)
	ordinary := strings.Replace(fixture.URL, "127.0.0.1", "localhost", 1) + "/"
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancel()
	upstream := linkGuardUpstream(ctx, t, env)
	out, err := exec.CommandContext(ctx, requireNode(t), "testdata/stock-startup.mjs", upstream, ordinary).CombinedOutput()
	var results []stockStartupResult
	found := false
	for _, line := range strings.Split(string(out), "\n") {
		if rest, ok := strings.CutPrefix(line, "STOCKSTARTUP "); ok {
			found = json.Unmarshal([]byte(rest), &results) == nil
		}
	}
	if err != nil || !found {
		t.Fatalf("stock start-up rows did not report: %v\n%s", err, out)
	}
	failed := 0
	for _, r := range results {
		t.Logf("%s: ok=%v %s", r.Name, r.OK, r.Detail)
		if !r.OK {
			failed++
		}
	}
	if failed > 0 || len(results) == 0 {
		t.Fatalf("%d of %d stock start-up checks failed", failed, len(results))
	}
}
