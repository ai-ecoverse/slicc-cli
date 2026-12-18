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

var framedTreeRows = []string{
	"framedtree-main-frame",
	"framedtree-content-locked",
	"framedtree-protected-main-frame",
	"framedtree-latched-main-frame",
	"framedtree-ordinary-whole",
	"framedtree-oopif-unchanged",
	"framedtree-lease-unchanged",
}

func framedTreeRun(t *testing.T, switches, edit, run string) ([]byte, error) {
	t.Helper()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	scratch := t.TempDir()
	replacements := map[string]string{
		filepath.Join(root, "internal/caps/cdp/framed_tree_edges_test.go"): filepath.Join(root, "test/integration/testdata/framedtree/regression.go"),
	}
	if switches != "" {
		replacements[filepath.Join(root, "internal/caps/cdp/framed_tree_switches.go")] = filepath.Join(root, "test/integration/testdata/framedtree", switches)
	}
	if edit != "" {
		src := filepath.Join(root, "internal/caps/cdp/framedtree.go")
		raw, err := os.ReadFile(src)
		if err != nil {
			t.Fatal(err)
		}
		if n := strings.Count(string(raw), edit); n != 1 {
			t.Fatalf("anchor must occur once in framedtree.go (got %d): %s", n, edit)
		}
		mutant := filepath.Join(scratch, "framedtree.go")
		if err := os.WriteFile(mutant, []byte(strings.Replace(string(raw), edit, "", 1)), 0600); err != nil {
			t.Fatal(err)
		}
		replacements[src] = mutant
	}
	data, err := json.Marshal(map[string]any{"Replace": replacements})
	if err != nil {
		t.Fatal(err)
	}
	overlay := filepath.Join(scratch, "overlay.json")
	if err := os.WriteFile(overlay, data, 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 120*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, "go", "test", "-count=1", "-v", "-overlay", overlay, "-run", run, "./internal/caps/cdp")
	command.Dir = root
	return command.CombinedOutput()
}

func TestCDPFramedTreeEdges(t *testing.T) {
	output, err := framedTreeRun(t, "", "", "^TestFramedTree")
	if err != nil {
		t.Fatalf("framed tree edges: %v\n%s", err, output)
	}
	for _, row := range framedTreeRows {
		if !strings.Contains(string(output), "row "+row+" PASS") {
			t.Fatalf("row %s did not report PASS\n%s", row, output)
		}
	}
}

func TestCDPFramedTreeMutations(t *testing.T) {
	for _, m := range []struct{ name, switches, edit, failing string }{
		{"tree-refused", "mutation_refused.go", "", "TestFramedTreeAnswersTheMainFrame"},
		{"children-kept", "mutation_children.go", "", "TestFramedTreeAnswersTheMainFrame"},
		{"out-of-process-admitted", "", " || g.iframeProtectedLocked(t.id)", "TestFramedTreeOutOfProcessFrameUnchanged"},
	} {
		t.Run(m.name, func(t *testing.T) {
			output, err := framedTreeRun(t, m.switches, m.edit, rowRun(m.failing))
			requireMutantRed(t, rowRun(m.failing), string(output), err)
		})
	}
}
