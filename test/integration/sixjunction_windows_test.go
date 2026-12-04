package integration

import (
	"os/exec"
	"path/filepath"
	"testing"
)

func mustJunction(t *testing.T, target, link string) {
	t.Helper()
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
		t.Fatalf("mklink /J: %v: %s", err, out)
	}
}

func TestWindowsSixJunction(t *testing.T) {
	t.Run("last-launch", func(t *testing.T) {
		h := newFakeHome(t)
		base := t.TempDir()
		six := filepath.Join(base, "six")
		makeSixTree(t, six, "")
		alias := filepath.Join(base, "alias")
		mustJunction(t, six, alias)
		requireLastLaunchOutside(t, h, six, alias)
	})
}
