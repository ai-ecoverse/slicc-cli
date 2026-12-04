package integration

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	hostfs "github.com/ai-ecoverse/slicc-cli/internal/caps/fs"
)

const (
	rootKeyHelperFlag = "-slicc-root-key-helper"
	rootKeyHelperEnv  = "SLICC_TEST_ROOT_KEY_HELPER"
)

func TestSixLinkFenceCoversARootTarget(t *testing.T) {
	h := newFakeHome(t)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, rootKeyHelperFlag)
	cmd.Env = overrideEnv(h.env, map[string]string{rootKeyHelperEnv: physicalTempDir(t), "SLICC_USER_DATA_DIR": ""})
	out, err := cmd.CombinedOutput()
	switch {
	case strings.Contains(string(out), "--- SKIP"):
		t.Skipf("the helper skipped:\n%s", out)
	case err != nil || !strings.Contains(string(out), "--- PASS: TestSixLinkRootKeyHelper"):
		t.Fatalf("with six's profile linked to a root folder, in a process of its own: %v\n%s", err, out)
	}
}

func TestSixLinkRootKeyHelper(t *testing.T) {
	ext := os.Getenv(rootKeyHelperEnv)
	if ext == "" {
		t.Skip("runs only in the process TestSixLinkFenceCoversARootTarget starts")
	}
	home := os.Getenv("HOME")
	if home == "" {
		home = os.Getenv("USERPROFILE")
	}
	root := sixRootIn(fakeHome{root: home})
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	top := filepath.VolumeName(ext) + string(filepath.Separator)
	child := filepath.Join(ext, "elsewhere", "file.txt")
	if hostfs.Fenced(child) {
		t.Fatalf("%s is fenced before six links to %s", child, top)
	}
	symlinkOrSkip(t, top, filepath.Join(root, "browser-coding-agent-chrome"))
	for deadline := time.Now().Add(10 * time.Second); !hostfs.Fenced(top); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%s, where six's profile is linked, isn't fenced", top)
		}
	}
	if !hostfs.Fenced(child) {
		t.Fatalf("%s, inside %s where six's profile is linked, is shared", child, top)
	}
}
