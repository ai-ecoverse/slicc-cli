package integration

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func navArmOverlayRun(t *testing.T, mutant, run string, wantFail bool) {
	t.Helper()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	replacements := map[string]string{
		filepath.Join(root, "internal/caps/cdp/nav_arm_reply_test.go"): filepath.Join(root, "test/integration/testdata/navarm/regression.go"),
	}
	if mutant != "" {
		replacements[filepath.Join(root, "internal/caps/cdp/nav_arm_switches.go")] = filepath.Join(root, "test/integration/testdata/navarm", mutant)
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
	if wantFail {
		requireSingleRowFailure(t, ctx, "TestNavArmAttachReply/answered-after-fetch-armed", output, err)
		return
	}
	if err != nil {
		t.Fatalf("%s: %v\n%s", run, err, output)
	}
}

func TestCDPNavArmEdges(t *testing.T) {
	navArmOverlayRun(t, "", "^TestNavArm", false)
}

func TestCDPNavArmMutants(t *testing.T) {
	navArmOverlayRun(t, "mutation_unparked.go", "^TestNavArmAttachReply$/^answered-after-fetch-armed$", true)
}
