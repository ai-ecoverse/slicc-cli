package integration

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func navContextOriginOverlayRun(t *testing.T, file, mutant, run, row string) {
	t.Helper()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	replacements := map[string]string{
		filepath.Join(root, "internal/caps/cdp/navcontextorigin_edges_test.go"): filepath.Join(root, "test/integration/testdata/navcontextorigin/regression.go"),
	}
	if mutant != "" {
		replacements[filepath.Join(root, "internal/caps/cdp", file)] = filepath.Join(root, "test/integration/testdata/navcontextorigin", mutant)
	}
	data, err := json.Marshal(map[string]any{"Replace": replacements})
	if err != nil {
		t.Fatal(err)
	}
	overlay := filepath.Join(t.TempDir(), "overlay.json")
	if err := os.WriteFile(overlay, data, 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 120*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, "go", "test", "-count=1", "-v", "-overlay", overlay, "-run", run, "./internal/caps/cdp")
	command.Dir = root
	output, err := command.CombinedOutput()
	if row != "" {
		requireSingleRowFailure(t, ctx, row, output, err)
		return
	}
	if err != nil {
		t.Fatalf("%s: %v\n%s", run, err, output)
	}
}

func TestCDPNavContextOriginEdges(t *testing.T) {
	navContextOriginOverlayRun(t, "", "", "^TestNavContextOrigin(Judge|Vectors|Order|Frames|TargetsApart|Lifecycle|Evidence|MarkClear|Client|Ledger|URLProtected|SevenToOrdinary|BlankMarkThenOrdinary)$", "")
}

func TestCDPNavContextOriginMutants(t *testing.T) {
	for _, m := range []struct{ file, mutant, test, row string }{
		{"contextmark.go", "mutation_oldjudge.go", "Judge", "protected/kitesurf"},
		{"contextmark.go", "mutation_oldjudge.go", "Vectors", "idx111"},
		{"contextmark.go", "mutation_oldjudge.go", "Vectors", "idx112"},
		{"contextmark.go", "mutation_oldjudge.go", "Vectors", "idx117"},
		{"contextmark.go", "mutation_foldjudge.go", "Judge", "protected/upper"},
		{"contextmark.go", "mutation_opaqueclears.go", "MarkClear", "kitesurf-holds"},
		{"contextmark.go", "mutation_navoff.go", "Order", "before-client/protected"},
		{"contextmark.go", "mutation_navoff.go", "Vectors", "idx168"},
		{"contextmark.go", "mutation_noredecide.go", "Order", "admitted-then/unparseable"},
		{"contextmark.go", "mutation_noredecide.go", "Order", "admitted-then/protected"},
		{"contextmark.go", "mutation_childframe.go", "Frames", "child-frame"},
		{"contextmark.go", "mutation_isolated.go", "Frames", "isolated-world"},
		{"contextmark.go", "mutation_crosstarget.go", "TargetsApart", "other-target-frame"},
		{"contextmark.go", "mutation_crosstarget.go", "TargetsApart", "reused-session"},
		{"contextmark.go", "mutation_keepondestroy.go", "Lifecycle", "destroyed-clears"},
		{"contextmark.go", "mutation_anydestroy.go", "Lifecycle", "other-destroyed-keeps"},
		{"contextmark.go", "mutation_keeponcleared.go", "Lifecycle", "cleared-clears"},
		{"contextmark.go", "mutation_keeponcommit.go", "Lifecycle", "new-loader-clears"},
		{"contextmark.go", "mutation_sameloaderclears.go", "Lifecycle", "same-loader-keeps"},
		{"contextmark.go", "mutation_childcommitclears.go", "Lifecycle", "child-commit-keeps"},
		{"contextmark.go", "mutation_extracommand.go", "Ledger", "ordinary-run"},
		{"contextmark.go", "mutation_marksall.go", "URLProtected", "seven-url-gets-no-nav-mark"},
		{"contextmark.go", "mutation_marksall.go", "URLProtected", "vault-url-gets-no-nav-mark"},
		{"contextmark.go", "mutation_marksall.go", "SevenToOrdinary", "context-before-commit-releases"},
		{"contextmark.go", "mutation_marksall.go", "SevenToOrdinary", "no-context-after-commit-releases"},
		{"contextmark.go", "mutation_inheritingonly.go", "URLProtected", "ordinary-url-protected-origin-marks"},
		{"contextmark.go", "mutation_clearsbeforecommit.go", "BlankMarkThenOrdinary", "context-before-commit-stays-marked"},
		{"contextmark.go", "mutation_commitclears.go", "BlankMarkThenOrdinary", "no-context-after-commit-stays-marked"},
		{"navguard.go", "mutation_noevidence.go", "Evidence", "context-origin"},
		{"navguard.go", "mutation_noevidence.go", "Evidence", "reason"},
		{"navguard.go", "mutation_errorevidence.go", "Evidence", "with-error-page"},
	} {
		t.Run(m.mutant+"/"+m.test+"/"+m.row, func(t *testing.T) {
			t.Parallel()
			name := "TestNavContextOrigin" + m.test
			navContextOriginOverlayRun(t, m.file, m.mutant, "^"+name+"$/^"+strings.ReplaceAll(m.row, "/", "$/^")+"$", name+"/"+m.row)
		})
	}
}
