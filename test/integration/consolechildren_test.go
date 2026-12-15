package integration

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCDPConsoleChildFrames(t *testing.T) {
	suite := protectOverlayRun{pkg: "./internal/caps/cdp", file: "internal/caps/cdp/consolechildren_test.go", regress: "test/integration/testdata/recoverynav/consolechildren.go", extra: map[string]string{"internal/caps/cdp/console_test.go": "test/integration/testdata/recoverynav/console.go", "internal/caps/cdp/consoleorders_test.go": "test/integration/testdata/recoverynav/consoleorders.go", "internal/caps/cdp/rn_test.go": "test/integration/testdata/recoverynav/regression.go", "internal/caps/cdp/binding_test.go": "test/integration/testdata/recoverynav/binding.go"}, run: "^TestConsoleChildFrames$"}
	if out, err := protectOverlay(t, suite, nil, nil); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, m := range []struct{ name, file, from, to, row string }{
		{"PlaceholderOnlyOnEmptyBook", "consoledefault.go", "if f == nil && id == t.id {", "if f == nil && id == t.id && len(t.console.frames) == 0 {", "children-before-read"},
		{"NoSecondRead", "consoleframes.go", "if !live || nt.navigationURL != \"\" || nt.unsure || t.console.reads >= maxConsoleTreeReads {", "if true {", "read-raced"},
		{"SecondReadDuringNavigation", "consoleframes.go", "if !live || nt.navigationURL != \"\" || nt.unsure ||", "if !live ||", "navigation-raced"},
		{"TrustRacedRead", "consoleframes.go", "if live && t.console.revision == revision {", "if live && t.console.revision >= revision {", "raced-unanswered"},
		{"ReplaceOnLearnedParent", "consoleframes.go", "if prior != nil && prior.parent == nil && parent != nil", "if false && prior != nil && prior.parent == nil && parent != nil", "read-raced"},
	} {
		t.Run(m.name, func(t *testing.T) {
			t.Parallel()
			file := filepath.Join("internal/caps/cdp", m.file)
			source, err := os.ReadFile(filepath.Join("../..", file))
			if err != nil {
				t.Fatal(err)
			}
			if strings.Count(string(source), m.from) != 1 {
				t.Fatalf("%s: nonunique anchor", file)
			}
			run := suite
			run.run = "^TestConsoleChildFrames$/^" + m.row + "$"
			out, err := protectOverlay(t, run, nil, map[string]string{file: strings.Replace(string(source), m.from, m.to, 1)})
			if err == nil || !strings.Contains(out, "--- FAIL: TestConsoleChildFrames/"+m.row+" ") {
				t.Fatalf("mutant did not fail its row: %v\n%s", err, out)
			}
		})
	}
}
