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

func stockScreensRun(t *testing.T) (string, error) {
	t.Helper()
	env := setupProtect(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	upstream := linkGuardUpstream(ctx, t, env)
	out, err := exec.CommandContext(ctx, requireNode(t), "testdata/stock-screens.mjs", upstream).CombinedOutput()
	return string(out), err
}

func stockScreensMutant(t *testing.T, file, from, to string) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(root, file))
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(data), from); n != 1 {
		t.Fatalf("%s: %d mutation anchors", file, n)
	}
	scratch := t.TempDir()
	mutated := filepath.Join(scratch, filepath.Base(file))
	if err := os.WriteFile(mutated, []byte(strings.Replace(string(data), from, to, 1)), 0600); err != nil {
		t.Fatal(err)
	}
	overlay, err := json.Marshal(map[string]any{"Replace": map[string]string{filepath.Join(root, file): mutated}})
	if err != nil {
		t.Fatal(err)
	}
	ov := filepath.Join(scratch, "overlay.json")
	if err := os.WriteFile(ov, overlay, 0600); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(scratch, "slicc-mutant")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "build", "-overlay", ov, "-o", bin, "./cmd/slicc")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("mutated slicc build: %v\n%s", err, b)
	}
	return bin
}

func TestStockPuppeteerScreensThroughTheLinkGuard(t *testing.T) {
	out, err := stockScreensRun(t)
	if err != nil || !strings.Contains(out, "stock screens ok") {
		t.Fatalf("Puppeteer's browser.screens() through the link guard: %v\n%s", err, out)
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "STOCKSCREENS") {
			t.Log(line)
		}
	}
	for _, m := range []struct{ name, file, from, to string }{
		{"PageSessionOnly", "internal/caps/cdp/documentsonly.go", " && c.method != browserScreenInfos {", " {"},
		{"RefusedEverywhere", "internal/protect/commandscope.go", `s := commandScope{methods: map[string]bool{}, domains: map[string]bool{}}`, `s := commandScope{methods: map[string]bool{"Emulation.getScreenInfos": true}, domains: map[string]bool{}}`},
	} {
		t.Run(m.name, func(t *testing.T) {
			t.Setenv("SLICC_TEST_ATTACH_BINARY", stockScreensMutant(t, m.file, m.from, m.to))
			out, err := stockScreensRun(t)
			if err == nil || strings.Contains(out, "stock screens ok") || !strings.Contains(out, "slicc: refused: ") {
				t.Fatalf("browser.screens() did not fail with a refusal under the %s mutant: %v\n%s", m.name, err, out)
			}
			for _, line := range strings.Split(out, "\n") {
				if strings.HasPrefix(line, "STOCKSCREENS") {
					t.Log(line)
				}
			}
		})
	}
}
