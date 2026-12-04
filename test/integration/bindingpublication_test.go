package integration

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCDPBindingPublication(t *testing.T) {
	suite := protectOverlayRun{
		pkg: "./internal/caps/cdp", file: "internal/caps/cdp/binding_publication_test.go", regress: "test/integration/testdata/recoverynav/binding.go",
		extra: map[string]string{"internal/caps/cdp/recovery_nav_edges_test.go": "test/integration/testdata/recoverynav/regression.go"}, run: "^TestBindingPublication$",
	}
	if out, err := protectOverlay(t, suite, nil, nil); err != nil {
		t.Fatalf("binding publication: %v\n%s", err, out)
	}
	for _, m := range []struct{ name, file, from, to, row string }{
		{"AssumeMissingFrameIsRoot", "binding.go", `if t == nil || frame == ""`, `if t != nil && frame == "" { frame = t.id }; if t == nil || frame == ""`, "missing-frame"},
		{"TrustUnplacedFrame", "binding.go", "id != t.id; depth++", "false && id != t.id; depth++", "unplaced-frame"},
		{"UseTargetWideContextID", "binding.go", "bound, ok := c.bindings[sid]", "bound, ok := c.bindings[sid]; for _, place := range c.bindings { bound, ok = place, true }", "other-session-only"},
		{"IgnoreCurrentDocument", "binding.go", "bound == g.bindingPlaceLocked(t, c.frame)", "bound.root.target != nil", "pending-navigation"},
		{"KeepSupersededLoader", "binding.go", "bound == g.bindingPlaceLocked(t, c.frame)", "bound.root.target != nil && g.bindingPlaceLocked(t, c.frame).root.target != nil", "same-url-new-loader"},
		{"TrustClientOnlyFrameCommit", "binding.go", "if nt.session != m.SessionID {", "if false {", "client-only-child"},
		{"IgnoreReplacedAncestor", "binding.go", "parent == nil || parent.generation != child.parentGeneration", "parent == nil", "ancestor-replaced"},
		{"ForgetWriteGate", "sealedpayload.go", `if method == "Runtime.bindingCalled" {`, "if false {", "write-after-navigation"},
	} {
		t.Run(m.name, func(t *testing.T) {
			file := filepath.Join("internal/caps/cdp", m.file)
			source, err := os.ReadFile(filepath.Join("../..", file))
			if err != nil {
				t.Fatal(err)
			}
			if n := strings.Count(string(source), m.from); n != 1 {
				t.Fatalf("%s: got %d mutation anchors", file, n)
			}
			run := suite
			run.run += "/^" + m.row + "$"
			out, err := protectOverlay(t, run, nil, map[string]string{file: strings.Replace(string(source), m.from, m.to, 1)})
			if err == nil || !strings.Contains(out, "--- FAIL: TestBindingPublication/"+m.row+" ") {
				t.Fatalf("%s did not fail %s: %v\n%s", m.name, m.row, err, out)
			}
		})
	}
}
