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
	origins := sliccbrowsers.Default().ProtectedOrigins
	seven := set.Targets[sliccbrowsers.GuardTargetSeven].Host
	same := set.Targets[sliccbrowsers.GuardSameSite].Host
	for _, z := range origins.Zones {
		label := func(host string) (string, bool) {
			l, ok := strings.CutSuffix(host, "."+z.Domain)
			return l, ok && l != "" && !strings.Contains(l, ".")
		}
		sevenLabel, sevenOK := label(seven)
		sameLabel, sameOK := label(same)
		if !sevenOK || !sameOK {
			continue
		}
		if !origins.ProtectsHost(seven) || origins.ProtectsHost(same) || !slices.Contains(z.UnprotectedLabels, sameLabel) || sevenLabel == sameLabel {
			t.Fatalf("the catalog's pair %s/%s in zone %s is not protected/ordinary", seven, same, z.Domain)
		}
		for _, l := range z.UnprotectedLabels {
			plain := l + "." + z.Domain
			if _, ok := label(plain); !ok || l == sameLabel || origins.ProtectsHost(plain) {
				continue
			}
			pair := map[string]string{sliccbrowsers.GuardTargetSeven: seven, sliccbrowsers.GuardSameSite: same, "plain": plain}
			t.Logf("catalog same-site pair in zone %s: protected %s, ordinary parent %s, ordinary control %s", z.Domain, seven, same, plain)
			return pair
		}
		t.Fatalf("zone %s has no ordinary sibling besides %s for the control", z.Domain, same)
	}
	t.Fatalf("no catalog zone holds both %s and %s one label below it", seven, same)
	return nil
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
