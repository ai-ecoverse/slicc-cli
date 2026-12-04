package integration

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

const (
	sixIdentityFixture = "test/integration/testdata/sixidentity/walk.go"
	sixIdentityTest    = "internal/browser/sixidentity_test.go"
	sixIdentitySource  = "internal/browser/six.go"
)

var sixIdentityRows = []string{
	"constructor", "spelling-alone",
	"within/folder", "within/child", "within/missing-deep", "within/relative", "prepare",
	"outside/sibling", "outside/parent", "outside/missing",
}

var sixIdentityInside = []string{"within/folder", "within/child", "within/missing-deep", "within/relative", "prepare"}

type sixIdentityMutation struct {
	name, anchor, replacement string
	red                       []string
}

func sixIdentityMutations() []sixIdentityMutation {
	return []sixIdentityMutation{
		{
			name:        "WalkNotCalled",
			anchor:      "\tif m.sameDirAbove(dir) {\n\t\treturn true\n\t}\n",
			replacement: "",
			red:         sixIdentityInside,
		},
		{
			name:        "IdentityRemoved",
			anchor:      "\t\t\t\tif os.SameFile(fi, id) {\n",
			replacement: "\t\t\t\tif false && os.SameFile(fi, id) {\n",
			red:         sixIdentityInside,
		},
		{
			name:        "PathStringCompare",
			anchor:      "\t\t\tfor _, id := range m.ids {\n\t\t\t\tif os.SameFile(fi, id) {\n",
			replacement: "\t\t\tfor _, id := range m.dirs {\n\t\t\t\tif _ = fi; samePath(d, id) {\n",
			red:         sixIdentityInside,
		},
		{
			name:        "ResolvedPathCompare",
			anchor:      "\t\t\tfor _, id := range m.ids {\n\t\t\t\tif os.SameFile(fi, id) {\n",
			replacement: "\t\t\tfor _, id := range m.dirs {\n\t\t\t\tif _ = fi; samePath(resolvedPath(d), id) {\n",
			red:         sixIdentityInside,
		},
		{
			name:        "NoWalkUp",
			anchor:      "\t\tup := filepath.Dir(d)\n\t\tif up == d {\n\t\t\treturn false\n\t\t}\n\t\td = up\n\t}\n}\n",
			replacement: "\t\tif d != \"\" {\n\t\t\treturn false\n\t\t}\n\t}\n}\n",
			red:         []string{"within/child", "within/missing-deep", "within/relative", "prepare"},
		},
		{
			name:        "AnyDirectoryMatches",
			anchor:      "\t\t\t\tif os.SameFile(fi, id) {\n",
			replacement: "\t\t\t\tif _ = id; fi != nil {\n",
			red:         []string{"outside/sibling", "outside/parent", "outside/missing"},
		},
		{
			name:        "IdentityNotRecorded",
			anchor:      "\t\t\tm.ids = append(m.ids, fi)\n",
			replacement: "\t\t\t_ = fi\n",
			red:         []string{"constructor"},
		},
	}
}

func sixIdentityTempFile(t *testing.T, dir, pattern string, data []byte) string {
	t.Helper()
	f, err := os.CreateTemp(dir, pattern)
	if err != nil {
		t.Fatal(err)
	}
	_, werr := f.Write(data)
	if err := errors.Join(werr, f.Close()); err != nil {
		t.Fatal(err)
	}
	return f.Name()
}

func sixIdentityOverlay(t *testing.T, root, scratch, source string) string {
	t.Helper()
	replace := map[string]string{filepath.Join(root, sixIdentityTest): filepath.Join(root, sixIdentityFixture)}
	if source != "" {
		replace[filepath.Join(root, sixIdentitySource)] = sixIdentityTempFile(t, scratch, "six-*.go", []byte(source))
	}
	data, err := json.Marshal(map[string]any{"Replace": replace})
	if err != nil {
		t.Fatal(err)
	}
	return sixIdentityTempFile(t, scratch, "overlay-*.json", data)
}

var sixIdentityResult = regexp.MustCompile(`(?m)^\s*--- (PASS|FAIL|SKIP): TestSixIdentityWalk/(\S+) \(`)

func sixIdentityChild(t *testing.T, root, overlay string) (map[string]string, int, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "test", "-count=1", "-overlay", overlay, "-v", "-run", "^TestSixIdentityWalk$", "./internal/browser")
	cmd.Dir = root
	out, err := cmd.CombinedOutput()
	code := 0
	if err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) || ctx.Err() != nil {
			t.Fatalf("identity walk rows: %v, context: %v\n%s", err, ctx.Err(), out)
		}
		code = exit.ExitCode()
	}
	results := map[string]string{}
	for _, m := range sixIdentityResult.FindAllStringSubmatch(string(out), -1) {
		results[m[2]] = m[1]
	}
	return results, code, string(out)
}

func TestSixFolderIdentityWalkRowsAndMutants(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(root, sixIdentitySource))
	if err != nil {
		t.Fatal(err)
	}
	mutations := sixIdentityMutations()
	sources := make([]string, len(mutations))
	for i, mu := range mutations {
		if n := strings.Count(string(data), mu.anchor); n != 1 {
			t.Fatalf("%s: anchor occurs %d times in %s", mu.name, n, sixIdentitySource)
		}
		sources[i] = strings.Replace(string(data), mu.anchor, mu.replacement, 1)
	}
	scratch := t.TempDir()
	results, code, out := sixIdentityChild(t, root, sixIdentityOverlay(t, root, scratch, ""))
	if code != 0 || len(results) != len(sixIdentityRows) {
		t.Fatalf("identity walk rows: %d rows, exit %d\n%s", len(results), code, out)
	}
	for _, row := range sixIdentityRows {
		if results[row] != "PASS" {
			t.Fatalf("%s: got %q, want PASS\n%s", row, results[row], out)
		}
	}
	for i, mu := range mutations {
		t.Run(mu.name, func(t *testing.T) {
			results, code, out := sixIdentityChild(t, root, sixIdentityOverlay(t, root, scratch, sources[i]))
			if code != 1 {
				t.Errorf("identity walk rows: exit %d, want 1", code)
			}
			red := map[string]bool{}
			for _, row := range mu.red {
				red[row] = true
			}
			for _, row := range sixIdentityRows {
				want := "PASS"
				if red[row] {
					want = "FAIL"
				}
				if results[row] != want {
					t.Errorf("%s: got %q, want %s", row, results[row], want)
				}
			}
			if len(results) != len(sixIdentityRows) {
				t.Errorf("got %d rows, want %d", len(results), len(sixIdentityRows))
			}
			if t.Failed() {
				t.Log(out)
			}
		})
	}
}
