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

var startupMutants = []struct {
	name, from, to string
}{
	{"unwrapped", "func startupWrapEnabled() bool {\n\treturn true\n}", "func startupWrapEnabled() bool {\n\treturn false\n}"},
	{"unverified", "func startupVerifyEnabled() bool {\n\treturn true\n}\n\nfunc startupGateOrigins(o *protect.Origins) []string {\n\treturn o.Extra()\n}", "func startupVerifyEnabled() bool {\n\treturn false\n}\n\nfunc startupGateOrigins(o *protect.Origins) []string {\n\treturn nil\n}"},
}

func buildStartupMutant(t *testing.T, from, to string) string {
	t.Helper()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(root, "internal", "caps", "cdp", "startup_switches.go")
	raw, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(raw), from) != 1 {
		t.Fatalf("mutation anchor must occur once in %s", src)
	}
	dir := t.TempDir()
	mutant := filepath.Join(dir, "startup_switches.go")
	if err := os.WriteFile(mutant, []byte(strings.Replace(string(raw), from, to, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	overlay, err := json.Marshal(map[string]map[string]string{"Replace": {src: mutant}})
	if err != nil {
		t.Fatal(err)
	}
	overlayPath := filepath.Join(dir, "overlay.json")
	if err := os.WriteFile(overlayPath, overlay, 0o600); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "slicc")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	build := exec.CommandContext(ctx, "go", "build", "-overlay", overlayPath, "-o", bin, "./cmd/slicc")
	build.Dir = root
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("mutant build: %v\n%s", err, out)
	}
	return bin
}

func TestStartupRowCatchesMutants(t *testing.T) {
	if findChrome() == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("no Chrome found; set SLICC_TEST_CHROME")
		}
		t.Skip(harnessChromeNotice)
	}
	for _, m := range startupMutants {
		t.Run(m.name, func(t *testing.T) {
			t.Setenv("SLICC_TEST_ATTACH_BINARY", buildStartupMutant(t, m.from, m.to))
			row := runStartupRow(t)
			if n := len(startupRowBroken(row)); n == 0 {
				t.Fatalf("mutant %s: the row did not detect it", m.name)
			} else {
				t.Logf("mutant %s: the row detected it (%d checks)", m.name, n)
			}
		})
	}
}
