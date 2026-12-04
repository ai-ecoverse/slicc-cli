package integration

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/ai-ecoverse/slicc-cli/internal/browser"
)

func requireLastLaunchOutside(t *testing.T, h fakeHome, six, alias string) {
	t.Helper()
	o := envOptions(h, map[string]string{"SLICC_USER_DATA_DIR": six})
	o.ProfilesDir = filepath.Join(alias, "seven-profiles")
	if err := browser.SaveLast(o, browser.Last{ID: "chrome", Profile: "work"}); err != nil {
		t.Fatal(err)
	}
	if written, _ := filepath.Glob(filepath.Join(six, "last-launch.json*")); len(written) > 0 {
		t.Fatalf("slicc wrote %v into six's profile through %s", written, alias)
	}
}

func TestLastLaunchSeesSixsFolderUnderAnotherSpelling(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("needs a volume that ignores Unicode normalization")
	}
	h := newFakeHome(t)
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	six := filepath.Join(base, "slicc-\u00e9")
	makeSixTree(t, six, "")
	alias := filepath.Join(base, "slicc-e\u0301")
	if alias == six {
		t.Fatal("the two spellings are the same")
	}
	if _, err := os.Stat(alias); err != nil {
		t.Skipf("this volume tells the spellings apart: %v", err)
	}
	requireLastLaunchOutside(t, h, six, alias)
}
