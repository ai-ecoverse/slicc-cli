package integration

import (
	"context"
	"encoding/json"
	"os/exec"
	"strings"
	"testing"
	"time"
)

type retireRow struct {
	Name          string `json:"name"`
	Tag           string `json:"tag"`
	Count         int    `json:"count"`
	Navigated     int    `json:"navigated"`
	ResponseStage int    `json:"responseStage"`
	Committed     bool   `json:"committed"`
	Settled       string `json:"settled"`
	ErrorText     string `json:"errorText"`
	Sealed        int    `json:"sealed"`
	Enabled       int    `json:"enabled"`
	Paused        int    `json:"paused"`
	Disabled      int    `json:"disabled"`
	Landed        int    `json:"landed"`
	FirstMissing  *int   `json:"firstMissing"`
	EnableError   string `json:"enableError"`
	DisableError  string `json:"disableError"`
	Harness       string `json:"harness"`
}

func measurePauseRetirement(t *testing.T, only string) retireRow {
	t.Helper()
	env := setupProtect(t)
	ordinary := strings.Replace(stockFixture(t).URL, "127.0.0.1", "localhost", 1)
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancel()
	upstream := linkGuardUpstream(ctx, t, env)
	start := time.Now()
	out, err := exec.CommandContext(ctx, requireNode(t), "testdata/pauseretire.mjs", upstream, env.b.endpoint, ordinary, env.seven, only).CombinedOutput()
	if err != nil {
		t.Fatalf("pause retirement: %v\n%s", err, out)
	}
	for _, line := range strings.Split(string(out), "\n") {
		rest, ok := strings.CutPrefix(line, "RETIRE ")
		if !ok {
			continue
		}
		var r retireRow
		if err := json.Unmarshal([]byte(rest), &r); err != nil || r.Name != only {
			t.Fatalf("bad row %q", line)
		}
		if r.Harness != "" {
			t.Fatalf("%s: harness: %s", only, r.Harness)
		}
		if r.Tag != "" && strings.Contains(pageRequests.since(start), r.Tag+"-hop") {
			r.Settled += "+served"
		}
		t.Logf("%s: %+v", only, r)
		return r
	}
	t.Fatalf("%s did not report\n%s", only, out)
	return retireRow{}
}

func TestCDPContinuedResponsePausesAreRetired(t *testing.T) {
	r := measurePauseRetirement(t, "continue-response")
	if r.Navigated != r.Count || r.ResponseStage < r.Count || !r.Committed {
		t.Fatalf("every navigation must pause at the response stage and commit after continueResponse: %+v", r)
	}
	if r.Settled != "resolved+served" {
		t.Errorf("document pauses answered with continueResponse must be retired, so a network-served document keeps its protected requests continued: %+v", r)
	}
}

func TestCDPFetchDisableRetiresRecoveryPauses(t *testing.T) {
	r := measurePauseRetirement(t, "disable")
	if r.EnableError != "" || r.DisableError != "" || r.Sealed != r.Count || r.Disabled != r.Count || r.Landed != r.Count {
		t.Fatalf("every cycle must seal, enable, disable and land: %+v", r)
	}
	if r.Paused != r.Count {
		t.Errorf("a successful Fetch.disable must retire the session's recovery pauses, so later recovery pauses still reach the client: %+v", r)
	}
}
