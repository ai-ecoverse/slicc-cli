package integration

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCDPConsoleReadBudget(t *testing.T) {
	suite := protectOverlayRun{pkg: "./internal/caps/cdp", file: "internal/caps/cdp/consolereads_test.go", regress: "test/integration/testdata/recoverynav/consolereads.go", extra: map[string]string{"internal/caps/cdp/consolechildren_test.go": "test/integration/testdata/recoverynav/consolechildren.go", "internal/caps/cdp/console_test.go": "test/integration/testdata/recoverynav/console.go", "internal/caps/cdp/consoleorders_test.go": "test/integration/testdata/recoverynav/consoleorders.go", "internal/caps/cdp/rn_test.go": "test/integration/testdata/recoverynav/regression.go", "internal/caps/cdp/binding_test.go": "test/integration/testdata/recoverynav/binding.go"}, run: "^TestConsoleReadBudget$"}
	if out, err := protectOverlay(t, suite, nil, nil); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, m := range []struct{ name, file, from, to, row string }{
		{"KeepBudgetOnReplace", "consoleframes.go", "\t\t\tbook.reads = 0\n", "", "replaced"},
		{"KeepBudgetOnVerify", "consoleframes.go", "t.console.reads = 0", "_ = 0", "verified"},
		{"UnboundedReads", "consoleframes.go", "t.console.reads >= maxConsoleTreeReads", "t.console.reads < 0", "exhausted"},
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
			run.run = "^TestConsoleReadBudget$/^" + m.row + "$"
			out, err := protectOverlay(t, run, nil, map[string]string{file: strings.Replace(string(source), m.from, m.to, 1)})
			if err == nil || !strings.Contains(out, "--- FAIL: TestConsoleReadBudget/"+m.row+" ") {
				t.Fatalf("mutant did not fail its row: %v\n%s", err, out)
			}
		})
	}
}
