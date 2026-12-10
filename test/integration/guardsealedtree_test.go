package integration

import (
	"strings"
	"testing"
)

func TestCDPGuardSealedTreeRowWaitsForTheFixtureWire(t *testing.T) {
	const id = "C8.sealed-tree.before-commit"
	const reason = "ordinary replay tree not witnessed"
	for _, c := range []struct {
		name     string
		unsynced bool
	}{{"unsynced", true}, {"synced", false}} {
		t.Run(c.name, func(t *testing.T) {
			sum := runGuard(t, guardRun{variant: "prompt", slots: 1, only: id, rowTimeout: guardRowTimeout, lagTree: true, unsynced: c.unsynced})
			if len(sum.Results) != 1 || sum.Results[0].ID != id {
				t.Fatalf("want one row of %s, got %+v", id, sum.Results)
			}
			row := sum.Results[0]
			t.Logf("%s %s: control=%s guarded=%s live=%s why=%s", c.name, row.ID, row.Control, row.Guarded, row.Live, row.Why)
			if row.Control != "pass" {
				t.Fatalf("the control leg should pass with the lagging record: %+v", row)
			}
			witnessed := row.Guarded == "pass" && row.Live == "pass"
			if c.unsynced && (witnessed || row.Guarded != "incomplete" || !strings.Contains(string(row.Why), reason)) {
				t.Fatalf("without the wire barrier the lagging record should leave the row incomplete with %q: %+v", reason, row)
			}
			if !c.unsynced && !witnessed {
				t.Fatalf("with the wire barrier the lagging record should not change the row: %+v %s", row, row.Diagnostics)
			}
		})
	}
}
