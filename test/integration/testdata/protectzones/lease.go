package lease

import (
	"testing"

	"github.com/ai-ecoverse/slicc-cli/internal/protect"
)

func TestZoneLeaseScope(t *testing.T) {
	o := protect.MustNew(nil)
	for _, c := range []struct {
		name, url string
		valid     bool
	}{
		{"OneLabel", "https://lars.sliccy.ai", false},
		{"Preview", "https://main--seven.sliccy.ai", false},
		{"VaultBranch", "https://vault-x.sliccy.ai", false},
		{"Www", "https://www.sliccy.ai", false},
		{"Echo", "https://echo.sliccy.ai", true},
		{"LeasePilot", "https://lease-pilot.sliccy.ai", true},
		{"MultiLabel", "https://a.b.sliccy.ai", true},
		{"VaultNameDeeper", "https://vault-a.b.sliccy.ai", true},
		{"Apex", "https://sliccy.ai", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := (Rule{Kind: "origin", URL: c.url}).Valid(o); got != c.valid {
				t.Errorf("origin rule %q valid = %v, want %v", c.url, got, c.valid)
			}
			if got := (Rule{Kind: "path-prefix", URL: c.url + "/os"}).Valid(o); got != c.valid {
				t.Errorf("path-prefix rule %q valid = %v, want %v", c.url+"/os", got, c.valid)
			}
		})
	}
}
