package integration

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

type guardUnmeasured struct {
	ID, Target, Why string
	Variants        []string
	OrPass          bool
}

const (
	guardWhyScopeFixture = `"incomplete: guarded command-scope: no offline command scope fixture"`
	guardWhyFramedWorker = `"incomplete: guarded worker fixture: protected worker iframe frame did not appear"`
	guardWhyWorkerHost   = `"incomplete: guarded worker fixture: worker host Document navigation returned net::ERR_BLOCKED_BY_CLIENT"`
)

var guardUnmeasuredRows = []guardUnmeasured{
	{ID: "E8.scope-escape", Target: "ordinary", Variants: []string{"prompt", "lagging"}, Why: guardWhyScopeFixture},
	{ID: "C3.protected-worker-framed", Target: "seven", Variants: []string{"prompt", "lagging"}, Why: guardWhyFramedWorker},
	{ID: "C3.protected-worker-framed", Target: "vault", Variants: []string{"prompt", "lagging"}, Why: guardWhyFramedWorker},
	{ID: "C3.protected-worker-dedicated", Target: "seven", Variants: []string{"prompt", "lagging"}, Why: guardWhyWorkerHost, OrPass: true},
	{ID: "C3.protected-worker-dedicated", Target: "vault", Variants: []string{"prompt", "lagging"}, Why: guardWhyWorkerHost, OrPass: true},
}

func guardUnmeasuredEntry(r guardRow) (guardUnmeasured, bool) {
	for _, e := range guardUnmeasuredRows {
		if e.ID == r.ID && e.Target == r.Target && slices.Contains(e.Variants, r.Variant) {
			return e, true
		}
	}
	return guardUnmeasured{}, false
}

func guardUnmeasuredMismatch(e guardUnmeasured, r guardRow) string {
	if e.OrPass && r.Control == "pass" && r.Guarded == "pass" && r.Live == "pass" && len(r.Errors) == 0 {
		return ""
	}
	if r.Control == "pass" && r.Guarded == "incomplete" && r.Live == "incomplete" && strings.TrimSpace(string(r.Why)) == e.Why && len(r.Errors) == 0 {
		return ""
	}
	return fmt.Sprintf("listed as unmeasured with control pass, guarded and live incomplete and why %s, but it reported control %s, guarded %s, live %s, why %s, errors %v", e.Why, r.Control, r.Guarded, r.Live, r.Why, r.Errors)
}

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
			ok := row(e.ID, e.Target, v, "pass", "incomplete", "incomplete", e.Why)
			got, listed := guardUnmeasuredEntry(ok)
			if !listed || guardUnmeasuredMismatch(got, ok) != "" {
				t.Errorf("%s %s %s: the exact unmeasured row is not accepted", e.ID, e.Target, v)
			}
			for _, bad := range []guardRow{
				row(e.ID, e.Target, v, "pass", "pass", "pass", `""`),
				row(e.ID, e.Target, v, "pass", "fail", "incomplete", e.Why),
				row(e.ID, e.Target, v, "pass", "incomplete", "fail", e.Why),
				row(e.ID, e.Target, v, "incomplete", "incomplete", "incomplete", e.Why),
				row(e.ID, e.Target, v, "pass", "incomplete", "incomplete", `"incomplete: something else"`),
				row(e.ID, e.Target, v, "pass", "incomplete", "incomplete", ""),
			} {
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
		if e.OrPass != (e.ID == "C3.protected-worker-dedicated") {
			t.Errorf("%s %s: only the dedicated worker rows may also pass", e.ID, e.Target)
		}
	}
	if got := guardUnmeasuredMissing(nil, "prompt"); len(got) != len(guardUnmeasuredRows) {
		t.Errorf("missing listed rows not reported: %v", got)
	}
	sum := &guardSummary{Results: []guardRow{row("E8.scope-escape", "ordinary", "prompt", "pass", "incomplete", "incomplete", guardWhyScopeFixture), row("C1.href", "seven", "prompt", "pass", "pass", "pass", "")}}
	if !guardOnlyListedUnmeasured(sum) {
		t.Error("a run with only listed unmeasured rows was refused")
	}
	sum.Results = append(sum.Results, row("C1.other", "seven", "prompt", "pass", "incomplete", "incomplete", guardWhyScopeFixture))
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
					all = append(all, guardRow{ID: e.ID, Target: e.Target, Variant: v, Control: "pass", Guarded: "incomplete", Live: "incomplete", Why: []byte(e.Why)})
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
		{ID: "E8.scope-escape", Target: "ordinary", Variant: "prompt", Control: "pass", Guarded: "pass", Live: "pass"},
		{ID: "C3.protected-worker-framed", Target: "seven", Variant: "prompt", Control: "pass", Guarded: "fail", Live: "fail", Why: []byte(guardWhyFramedWorker)},
		{ID: "C3.protected-worker-dedicated", Target: "vault", Variant: "prompt", Control: "pass", Guarded: "incomplete", Live: "incomplete", Why: []byte(`"incomplete: other"`)},
		{ID: "C3.protected-worker-dedicated", Target: "seven", Variant: "prompt", Control: "pass", Guarded: "fail", Live: "incomplete", Why: []byte(guardWhyWorkerHost)},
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
