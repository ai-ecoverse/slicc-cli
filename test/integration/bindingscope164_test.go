package integration

import (
	"path/filepath"
	"testing"
)

func TestCDPBindingScopePrompt(t *testing.T)  { bindingScope164(t, "prompt") }
func TestCDPBindingScopeLagging(t *testing.T) { bindingScope164(t, "lagging") }

func bindingScope164(t *testing.T, variant string) {
	sum := runGuard(t, guardRun{variant: variant, slots: 2, only: "binding-scope", rowTimeout: guardRowTimeout})
	if _, err := writeGuardReport(filepath.Join("..", "..", "artifacts", "guard"), "binding-scope-"+variant, sum); err != nil {
		t.Fatal(err)
	}
	if len(sum.Results) != 5 {
		t.Errorf("expected 5 binding results: %d", len(sum.Results))
	}
	for _, r := range sum.Results {
		t.Logf("%s %s %s control=%s guarded=%s live=%s why=%s errors=%v", r.ID, r.Target, variant, r.Control, r.Guarded, r.Live, r.Why, r.Errors)
		if r.Control != "pass" || r.Guarded != "pass" || r.Live != "pass" {
			t.Fail()
		}
	}
}
