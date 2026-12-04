package integration

import (
	"context"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestLeaseListenerDecisionRace(t *testing.T) {
	root, e := filepath.Abs("../..")
	if e != nil {
		t.Fatal(e)
	}
	overlay := hrOverlay(t, t.TempDir(), map[string]string{filepath.Join(root, "cmd/slicc/desk_race_test.go"): filepath.Join(root, "test/integration/testdata/worker-lease-interop/desk_race.go")})
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "test", "-count=1", "-overlay", overlay, "-run", "^TestDeskAcceptedAtCancellation$", "./cmd/slicc")
	cmd.Dir = root
	if out, e := cmd.CombinedOutput(); e != nil {
		t.Fatalf("desk decision race: %v\n%s", e, out)
	}
}
