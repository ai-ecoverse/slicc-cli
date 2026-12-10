package integration

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func buildSwitchesBinary(t *testing.T, production, mutant string) string {
	t.Helper()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	name := "slicc"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	out := filepath.Join(dir, name)
	replace := filepath.Join(dir, "replace.json")
	data, err := json.Marshal(map[string]any{"Replace": map[string]string{filepath.Join(root, production): filepath.Join(root, mutant)}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(replace, data, 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "build", "-"+"overlay", replace, "-ldflags", "-X main.version=1.2.3-test-"+filepath.Base(mutant), "-o", out, "./cmd/slicc")
	cmd.Dir = root
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("mutant build: %v\n%s", err, output)
	}
	return out
}

func sealedRecoveryRow(t *testing.T, id string) guardRow {
	t.Helper()
	sum := runGuard(t, guardRun{variant: "prompt", slots: 1, only: id, rowTimeout: guardRowTimeout})
	var found []guardRow
	for _, r := range sum.Results {
		if r.ID == id {
			found = append(found, r)
		}
	}
	if len(found) != 1 {
		t.Fatalf("%s: %d rows", id, len(found))
	}
	r := found[0]
	t.Logf("%s %s: control=%s guarded=%s live=%s why=%s observed=%s", r.ID, r.Target, r.Control, r.Guarded, r.Live, r.Why, r.Observed)
	return r
}

func TestCDPSealedRecoveryUnrouteRow(t *testing.T) {
	r := sealedRecoveryRow(t, "C8.sealed-recovery.unroute")
	if r.Control != "pass" || r.Guarded != "pass" || r.Live != "pass" {
		t.Errorf("C8.sealed-recovery.unroute: control=%s guarded=%s live=%s notes=%v errors=%v", r.Control, r.Guarded, r.Live, r.Notes, r.Errors)
	}
}

func TestCDPSealedRecoveryRowsFailWithoutTheRules(t *testing.T) {
	for _, m := range []struct{ mutant, row string }{
		{"mutation_pauses_withheld.go", "C8.sealed-recovery.route"},
		{"mutation_pauses_withheld.go", "C8.sealed-recovery.puppeteer-fulfill"},
		{"mutation_pauses_disclosed.go", "C8.sealed-recovery.private-pause"},
		{"mutation_settings_refused.go", "C8.sealed-recovery.offline"},
	} {
		t.Run(m.mutant+"/"+m.row, func(t *testing.T) {
			t.Setenv("SLICC_TEST_ATTACH_BINARY", buildSwitchesBinary(t, "internal/caps/cdp/recovery_switches.go", "test/integration/testdata/recovery/"+m.mutant))
			r := sealedRecoveryRow(t, m.row)
			if r.Control != "pass" {
				t.Fatalf("%s: the control leg must still pass: control=%s", m.row, r.Control)
			}
			if r.Guarded == "pass" || r.Guarded == "skip" {
				t.Fatalf("%s must fail its guarded leg with %s, got %s", m.row, m.mutant, r.Guarded)
			}
		})
	}
}

func TestCDPSealedRecoveryUnrouteProbe(t *testing.T) {
	env := setupProtect(t)
	fixture := stockFixture(t)
	ordinary := strings.Replace(fixture.URL, "127.0.0.1", "localhost", 1)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	upstream := linkGuardUpstream(ctx, t, env)
	out, err := exec.CommandContext(ctx, requireNode(t), "testdata/unrouteprobe.mjs", upstream, env.b.endpoint, ordinary, env.seven).CombinedOutput()
	for _, line := range strings.Split(string(out), "\n") {
		if line != "" {
			t.Log(line)
		}
	}
	if err != nil {
		t.Errorf("probe: %v", err)
	}
	t.Errorf("probe output above")
}
