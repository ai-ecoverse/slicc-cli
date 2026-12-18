package integration

import (
	"slices"
	"strings"
	"testing"
)

func guardUnmeasuredMissing(results []guardRow, variant string) []string {
	var out []string
	for _, e := range guardUnmeasuredRows {
		if !slices.Contains(e.Variants, variant) {
			continue
		}
		if !slices.ContainsFunc(results, func(r guardRow) bool { return r.ID == e.ID && r.Target == e.Target && r.Variant == variant }) {
			out = append(out, e.ID+" "+e.Target+" "+variant)
		}
	}
	return out
}

func guardUnmeasuredRow(e guardUnmeasured, variant string) guardRow {
	r := guardRow{ID: e.ID, Target: e.Target, Variant: variant, Control: "pass", Guarded: "incomplete", Live: "incomplete", Why: []byte(e.Why)}
	if e.Failed {
		r.Guarded, r.Live, r.Errors = "fail", "fail", slices.Clone(e.Errors)
	}
	return r
}

func guardOnlyListedUnmeasured(sum *guardSummary) bool {
	for _, r := range sum.Results {
		if e, ok := guardUnmeasuredEntry(r); ok {
			if guardUnmeasuredMismatch(e, r) != "" {
				return false
			}
			continue
		}
		if len(guardRowLegsBad(r)) != 0 {
			return false
		}
	}
	return true
}

func TestGuardUnmeasuredEntriesAreExact(t *testing.T) {
	row := func(id, target, variant, c, g, l, why string) guardRow {
		return guardRow{ID: id, Target: target, Variant: variant, Control: c, Guarded: g, Live: l, Why: []byte(why)}
	}
	for _, e := range guardUnmeasuredRows {
		for _, v := range e.Variants {
			ok := guardUnmeasuredRow(e, v)
			got, listed := guardUnmeasuredEntry(ok)
			if !listed || guardUnmeasuredMismatch(got, ok) != "" {
				t.Errorf("%s %s %s: the exact unmeasured row is not accepted", e.ID, e.Target, v)
			}
			if e.Failed != (e.Because != "") || e.Failed != (len(e.Errors) > 0) {
				t.Errorf("%s %s: a failed unmeasured row needs its errors and a stated reason, and only it", e.ID, e.Target)
			}
			bads := []guardRow{
				row(e.ID, e.Target, v, "pass", "pass", "pass", `""`),
				row(e.ID, e.Target, v, "pass", "fail", "incomplete", e.Why),
				row(e.ID, e.Target, v, "pass", "incomplete", "fail", e.Why),
				row(e.ID, e.Target, v, "incomplete", "incomplete", "incomplete", e.Why),
				row(e.ID, e.Target, v, "pass", "incomplete", "incomplete", `"incomplete: something else"`),
				row(e.ID, e.Target, v, "pass", "incomplete", "incomplete", ""),
				row(e.ID, e.Target, v, "pass", "fail", "fail", `"fail: something else"`),
				row(e.ID, e.Target, v, "fail", "fail", "fail", e.Why),
			}
			if e.Failed {
				bads = append(bads, row(e.ID, e.Target, v, "pass", "fail", "fail", e.Why), row(e.ID, e.Target, v, "pass", "incomplete", "incomplete", e.Why))
				wrongWhy := ok
				wrongWhy.Why = []byte(`"absent: got false, want true"`)
				bads = append(bads, wrongWhy)
			} else {
				bads = append(bads, row(e.ID, e.Target, v, "pass", "fail", "fail", e.Why))
			}
			for _, bad := range bads {
				if guardUnmeasuredMismatch(got, bad) == "" && (!e.OrPass || bad.Guarded != "pass") {
					t.Errorf("%s %s %s: accepted %s/%s/%s why %s", e.ID, e.Target, v, bad.Control, bad.Guarded, bad.Live, bad.Why)
				}
			}
			withErr := ok
			withErr.Errors = []string{"x"}
			if guardUnmeasuredMismatch(got, withErr) == "" {
				t.Errorf("%s %s %s: accepted a row with errors", e.ID, e.Target, v)
			}
		}
		for _, other := range []guardRow{row(e.ID, "preview", "prompt", "pass", "incomplete", "incomplete", e.Why), row(e.ID, e.Target, "other", "pass", "incomplete", "incomplete", e.Why), row(e.ID+".x", e.Target, "prompt", "pass", "incomplete", "incomplete", e.Why)} {
			if _, listed := guardUnmeasuredEntry(other); listed {
				t.Errorf("%s %s %s: an unlisted row matched an entry", other.ID, other.Target, other.Variant)
			}
		}
	}
	for _, e := range guardUnmeasuredRows {
		passed := row(e.ID, e.Target, "prompt", "pass", "pass", "pass", `""`)
		if (guardUnmeasuredMismatch(e, passed) == "") != e.OrPass {
			t.Errorf("%s %s: a passing row accepted=%t, want %t", e.ID, e.Target, !e.OrPass, e.OrPass)
		}
		if e.OrPass != (e.ID == "C3.protected-worker-dedicated.client-tab") {
			t.Errorf("%s %s: only the dedicated worker rows may also pass", e.ID, e.Target)
		}
	}
	for _, id := range []string{"C3.protected-worker-dedicated", "C3.protected-worker-framed"} {
		for _, target := range []string{"seven", "vault"} {
			for _, v := range []string{"prompt", "lagging"} {
				for _, r := range []guardRow{row(id, target, v, "pass", "incomplete", "incomplete", guardWhyWorkerHost), row(id, target, v, "pass", "incomplete", "incomplete", guardWhyFramedWorker)} {
					if _, listed := guardUnmeasuredEntry(r); listed {
						t.Errorf("%s %s %s: the host loads before the client attaches, so the row must pass and must not be listed as unmeasured", id, target, v)
					}
				}
			}
		}
	}
	if got := guardUnmeasuredMissing(nil, "prompt"); len(got) != len(guardUnmeasuredRows) {
		t.Errorf("missing listed rows not reported: %v", got)
	}
	for _, v := range []string{"prompt", "lagging"} {
		if _, listed := guardUnmeasuredEntry(row(guardScopeVector, "ordinary", v, "pass", "incomplete", "incomplete", `"incomplete: guarded command-scope: no offline command scope fixture"`)); listed {
			t.Errorf("%s ordinary %s: the row runs on the link route, so it must not be listed as unmeasured", guardScopeVector, v)
		}
	}
	sum := &guardSummary{Results: []guardRow{row("C3.protected-worker-framed.client-tab", "seven", "prompt", "pass", "incomplete", "incomplete", guardWhyFramedWorker), row("C1.href", "seven", "prompt", "pass", "pass", "pass", "")}}
	if !guardOnlyListedUnmeasured(sum) {
		t.Error("a run with only listed unmeasured rows was refused")
	}
	sum.Results = append(sum.Results, row("C1.other", "seven", "prompt", "pass", "incomplete", "incomplete", guardWhyFramedWorker))
	if guardOnlyListedUnmeasured(sum) {
		t.Error("an unlisted incomplete row was accepted")
	}
}

func guardVectorOnlyUnmeasured(results []guardRow, id string) bool {
	seen := false
	for _, r := range results {
		if r.ID != id {
			continue
		}
		e, ok := guardUnmeasuredEntry(r)
		if !ok || guardUnmeasuredMismatch(e, r) != "" {
			return false
		}
		seen = true
	}
	return seen
}

func TestGuardCheckHoldsUnmeasuredRowsToTheirEntry(t *testing.T) {
	base := func(rows ...guardRow) *guardSummary {
		var all []guardRow
		for _, e := range guardUnmeasuredRows {
			for _, v := range e.Variants {
				if v == "prompt" {
					all = append(all, guardUnmeasuredRow(e, v))
				}
			}
		}
		all = append(all, guardRow{ID: "C1.href", Target: "seven", Variant: "prompt", Control: "pass", Guarded: "pass", Live: "pass"})
		for _, r := range rows {
			for i := range all {
				if all[i].ID == r.ID && all[i].Target == r.Target {
					all[i] = r
				}
			}
		}
		return &guardSummary{Set: guardNPMPackage + "@" + guardSetVersion(t), Missing: []byte(`[]`), Forged: []byte(`[]`), NotRun: guardNotRunExpectedIDs(), Results: all}
	}
	errs := func(sum *guardSummary) string {
		rec := &recordTB{TB: t}
		checkGuardSummary(rec, sum)
		return strings.Join(rec.errs, "\n")
	}
	if got := errs(base()); strings.Contains(got, "unmeasured") || strings.Contains(got, "did not pass") || strings.Contains(got, "no row of the vector passed") {
		t.Errorf("the listed unmeasured rows were not accepted: %s", got)
	}
	for _, r := range []guardRow{
		{ID: "C3.protected-worker-framed.client-tab", Target: "vault", Variant: "prompt", Control: "pass", Guarded: "pass", Live: "pass"},
		{ID: "C3.protected-worker-framed.client-tab", Target: "seven", Variant: "prompt", Control: "pass", Guarded: "fail", Live: "fail", Why: []byte(guardWhyFramedWorker)},
		{ID: "C3.protected-worker-dedicated.client-tab", Target: "vault", Variant: "prompt", Control: "pass", Guarded: "incomplete", Live: "incomplete", Why: []byte(`"incomplete: other"`)},
		{ID: "C3.protected-worker-dedicated.client-tab", Target: "seven", Variant: "prompt", Control: "pass", Guarded: "fail", Live: "incomplete", Why: []byte(guardWhyWorkerHost)},
		{ID: "E7.binding-page.seven", Target: "seven", Variant: "prompt", Control: "pass", Guarded: "fail", Live: "pass", Why: []byte(`"absent: got false, want true"`)},
		{ID: "E7.binding-cache.vault", Target: "vault", Variant: "prompt", Control: "pass", Guarded: "fail", Live: "fail", Why: []byte(guardWhyBindingLoad)},
		{ID: "E7.client-tools.startup", Target: "vault", Variant: "prompt", Control: "pass", Guarded: "fail", Live: "fail", Why: []byte(`"marked: got true, want false; not live"`), Errors: guardErrStartupLoad},
	} {
		if got := errs(base(r)); !strings.Contains(got, "listed as unmeasured") {
			t.Errorf("%s %s %s/%s/%s: the check accepted it: %s", r.ID, r.Target, r.Control, r.Guarded, r.Live, got)
		}
	}
	sum := base()
	sum.Results = sum.Results[1:]
	if got := errs(sum); !strings.Contains(got, "missing from the run") {
		t.Errorf("a missing listed row was accepted: %s", got)
	}
}
