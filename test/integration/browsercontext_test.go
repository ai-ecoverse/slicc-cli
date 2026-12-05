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

func TestCDPBrowserContextScope(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(map[string]any{"Replace": map[string]string{
		filepath.Join(root, "internal/caps/cdp/browser_context_scope_test.go"): filepath.Join(root, "test/integration/testdata/browsercontext/regression.go"),
		filepath.Join(root, "internal/caps/cdp/target_control_scope_test.go"):  filepath.Join(root, "test/integration/testdata/browsercontext/targetcontrol.go"),
		filepath.Join(root, "internal/caps/cdp/browser_context_end_test.go"):   filepath.Join(root, "test/integration/testdata/browsercontext/orderlyend.go"),
	}})
	if err != nil {
		t.Fatal(err)
	}
	overlay := filepath.Join(t.TempDir(), "overlay.json")
	if err := os.WriteFile(overlay, data, 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 120*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, "go", "test", "-count=1", "-overlay", overlay, "-run", "^TestBrowserContext", "./internal/caps/cdp")
	command.Dir = root
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
}
