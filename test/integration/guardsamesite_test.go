package integration

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	sliccbrowsers "github.com/ai-ecoverse/slicc-browsers"
)

var guardSameSiteVectors = []string{"C4.static-same-site", "C4.script-same-site"}

func guardCatalogSameSitePair(t *testing.T) map[string]string {
	t.Helper()
	var set struct {
		Targets map[string]struct {
			Host string `json:"host"`
		} `json:"targets"`
	}
	if err := json.Unmarshal(sliccbrowsers.GuardVectorsJSON(), &set); err != nil {
		t.Fatal(err)
	}
	apex := set.Targets[sliccbrowsers.GuardTargetApex].Host
	pair := map[string]string{}
	for _, name := range []string{sliccbrowsers.GuardTargetSeven, sliccbrowsers.GuardSameSite} {
		host := set.Targets[name].Host
		if apex == "" || !strings.HasSuffix(host, "."+apex) || strings.Contains(strings.TrimSuffix(host, "."+apex), ".") {
			t.Fatalf("the catalog's %s host %q is not one label below %q", name, host, apex)
		}
		pair[name] = host
	}
	if pair[sliccbrowsers.GuardTargetSeven] == pair[sliccbrowsers.GuardSameSite] {
		t.Fatalf("the catalog's same-site pair is one host: %v", pair)
	}
	return pair
}

func TestCDPGuardSameSiteCatalogPair(t *testing.T) {
	pair := guardCatalogSameSitePair(t)
	vectors := map[string]guardVector{}
	for _, v := range guardVectorSet() {
		vectors[v.ID] = v
	}
	for _, variant := range []string{"prompt", "lagging"} {
		for _, id := range guardSameSiteVectors {
			t.Run(variant+"/"+id, func(t *testing.T) {
				v, ok := vectors[id]
				if !ok || !slices.Contains(v.Targets, sliccbrowsers.GuardTargetSeven) {
					t.Fatalf("%s: not in the pinned catalog with a seven leg: %+v", id, v)
				}
				sum := runGuard(t, guardRun{variant: variant, slots: 1, only: id, rowTimeout: guardRowTimeout, hosts: pair})
				name := "catalog-same-site-" + variant + "-" + id
				if path, err := writeGuardReport(filepath.Join("..", "..", "artifacts", "guard"), name, sum); err != nil {
					t.Logf("the guard report wasn't written: %v", err)
				} else {
					t.Logf("guard report: %s", path)
				}
				if !sum.Pass || len(sum.Results) != len(v.Targets) || string(sum.Missing) != "[]" || sum.ObserverSkipped != 0 {
					t.Errorf("%s %v: counts=%s missing=%s rows=%d observerSkipped=%d", id, pair, sum.Counts, sum.Missing, len(sum.Results), sum.ObserverSkipped)
				}
				ran := 0
				for _, r := range sum.Results {
					t.Logf("row %s %s %s: control %s, guarded %s, live %s, reason %q, hosts %v", r.ID, r.Target, r.Variant, r.Control, r.Guarded, r.Live, r.Reason, pair)
					if v.Skip != nil && r.Target == v.Skip.Target {
						if r.Control != "skip" || r.Guarded != "skip" || r.Live != "skip" || r.Reason != v.Skip.Reason {
							t.Errorf("%s %s: the catalog skips it with %q: %+v", r.ID, r.Target, v.Skip.Reason, r)
						}
						continue
					}
					if r.ID != id || r.Control != "pass" || r.Guarded != "pass" || r.Live != "pass" || len(r.Errors) != 0 {
						t.Errorf("%s %s: control %s, guarded %s, live %s\n  why %s\n  errors %v\n  observed %s", r.ID, r.Target, r.Control, r.Guarded, r.Live, r.Why, r.Errors, r.Observed)
						continue
					}
					if r.Target == sliccbrowsers.GuardTargetSeven {
						ran++
					}
				}
				if ran != 1 {
					t.Errorf("%s: %d passing seven legs on %v, want 1", id, ran, pair)
				}
			})
		}
	}
}
