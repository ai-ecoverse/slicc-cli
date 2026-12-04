package integration

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/ai-ecoverse/slicc-cli/internal/browser"
)

func junctionTo(t *testing.T, target, link string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
		t.Fatalf("mklink /J: %v: %s", err, out)
	}
}

func TestWindowsSixFenceJunction(t *testing.T) {
	h := newFakeHome(t)
	ext := filepath.Join(t.TempDir(), "six-data")
	makeSixTree(t, ext, "")
	junctionTo(t, ext, filepath.Join(sixRootIn(h), "browser-coding-agent-chrome"))
	want, err := os.Stat(ext)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range browser.PrivateDirs(h.options()) {
		if fi, err := os.Stat(d); err == nil && os.SameFile(fi, want) {
			return
		}
	}
	t.Fatalf("the deny set leaves out %s, behind a junction in six's profiles folder", ext)
}
