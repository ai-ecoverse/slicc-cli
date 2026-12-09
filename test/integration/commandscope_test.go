package integration

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var (
	commandScopeGuard = protectOverlayRun{
		pkg: "./internal/caps/cdp", file: "internal/caps/cdp/command_scope_test.go",
		regress: "test/integration/testdata/commandscope/scope.go",
		extra:   map[string]string{"internal/caps/cdp/recovery_nav_edges_test.go": "test/integration/testdata/recoverynav/regression.go"},
		run:     "^TestCommandScopeNeverForward$",
	}
	commandScopeCatalog = protectOverlayRun{
		pkg: "./internal/protect", file: "internal/protect/command_scope_test.go",
		regress: "test/integration/testdata/commandscope/protect.go", run: "^TestCommandScope",
	}
)

func commandScopeMutant(t *testing.T, file, from, to string) map[string]string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", file))
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(data), from); n != 1 {
		t.Fatalf("%s: %d mutation anchors", file, n)
	}
	return map[string]string{file: strings.Replace(string(data), from, to, 1)}
}

func TestCDPRefusesTheCatalogCommandScope(t *testing.T) {
	for _, run := range []protectOverlayRun{commandScopeGuard, commandScopeCatalog} {
		out, err := protectOverlay(t, run, nil, nil)
		if err != nil {
			t.Fatalf("%s: %v\n%s", run.run, err, out)
		}
		for _, line := range strings.Split(out, "\n") {
			if strings.Contains(line, "listed commands refused locally") {
				t.Log(strings.TrimSpace(line))
			}
		}
	}
	t.Run("GuardForwardsTheList", func(t *testing.T) {
		out, err := protectOverlay(t, commandScopeGuard, nil, commandScopeMutant(t, "internal/caps/cdp/guard_page.go", "\tif protect.NeverForward(c.method) {\n\t\treturn protect.SurfaceReason()\n\t}\n", ""))
		requireMutantRed(t, commandScopeGuard.run, out, err)
		for _, kind := range []string{"page", "child", "browser-session", "browser-root"} {
			if !strings.Contains(out, "--- FAIL: TestCommandScopeNeverForward/"+kind+" ") {
				t.Errorf("without the command scope no listed command reached the browser from the %s session, so that session proves nothing", kind)
			}
		}
	})
	t.Run("ScreenInfosListed", func(t *testing.T) {
		run := commandScopeGuard
		run.run = "^TestCommandScopeNeverForward$/^(page|child|browser-session|browser-root)$/^screen-infos$"
		out, err := protectOverlay(t, run, nil, commandScopeMutant(t, "internal/protect/commandscope.go", `s := commandScope{methods: map[string]bool{}, domains: map[string]bool{}}`, `s := commandScope{methods: map[string]bool{"Emulation.getScreenInfos": true}, domains: map[string]bool{}}`))
		requireMutantRed(t, run.run, out, err)
		for _, kind := range []string{"page", "child", "browser-session", "browser-root"} {
			if !strings.Contains(out, "--- FAIL: TestCommandScopeNeverForward/"+kind+"/screen-infos ") {
				t.Errorf("refusing Emulation.getScreenInfos did not fail its %s row", kind)
			}
		}
	})
	t.Run("ScreenInfosPageOnly", func(t *testing.T) {
		run := commandScopeGuard
		run.run = "^TestCommandScopeNeverForward$/^(browser-session|browser-root)$/^screen-infos$"
		out, err := protectOverlay(t, run, nil, commandScopeMutant(t, "internal/caps/cdp/documentsonly.go", " && c.method != browserScreenInfos {", " {"))
		requireMutantRed(t, run.run, out, err)
		for _, kind := range []string{"browser-session", "browser-root"} {
			if !strings.Contains(out, "--- FAIL: TestCommandScopeNeverForward/"+kind+"/screen-infos ") {
				t.Errorf("the page-session refusal of Emulation.getScreenInfos did not fail its %s row", kind)
			}
		}
	})
	t.Run("DomainEntriesIgnored", func(t *testing.T) {
		out, err := protectOverlay(t, commandScopeCatalog, nil, commandScopeMutant(t, "internal/protect/commandscope.go", "return ok && s.domains[d]", "return ok && s.domains[d+\"-\"]"))
		requireMutantRed(t, commandScopeCatalog.run, out, err)
	})
	t.Run("EmptyListAccepted", func(t *testing.T) {
		out, err := protectOverlay(t, commandScopeCatalog, nil, commandScopeMutant(t, "internal/protect/commandscope.go", "len(c.CommandScope.NeverForward) == 0", "false"))
		requireMutantRed(t, commandScopeCatalog.run, out, err)
	})
}
