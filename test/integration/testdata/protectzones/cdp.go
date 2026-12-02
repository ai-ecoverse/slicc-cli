package cdp

import (
	"slices"
	"testing"

	sliccbrowsers "github.com/ai-ecoverse/slicc-browsers"
	"github.com/ai-ecoverse/slicc-cli/internal/protect"
)

func TestZoneGuardCookies(t *testing.T) {
	g := &guard{o: protect.MustNew(nil)}
	for _, c := range []struct {
		name   string
		cookie map[string]any
		kept   bool
	}{
		{"ApexDot", map[string]any{"name": "a", "domain": ".sliccy.ai"}, false},
		{"Apex", map[string]any{"name": "a", "domain": "sliccy.ai"}, false},
		{"ApexUpperTrailingDot", map[string]any{"name": "a", "domain": ".SLICCY.AI."}, false},
		{"OneLabel", map[string]any{"name": "a", "domain": "lars.sliccy.ai"}, false},
		{"PreviewDot", map[string]any{"name": "a", "domain": ".main--seven.sliccy.ai"}, false},
		{"PartitionedOnApex", map[string]any{"name": "a", "domain": "widget.example", "partitionKey": map[string]any{"topLevelSite": "https://sliccy.ai", "hasCrossSiteAncestor": false}}, false},
		{"PartitionedOnSeven", map[string]any{"name": "a", "domain": "widget.example", "partitionKey": "https://seven.sliccy.ai"}, false},
		{"PartitionedOnApexDoubleDot", map[string]any{"name": "a", "domain": "widget.example", "partitionKey": map[string]any{"topLevelSite": "https://sliccy.ai..", "hasCrossSiteAncestor": false}}, false},
		{"Echo", map[string]any{"name": "a", "domain": "echo.sliccy.ai"}, true},
		{"EchoDot", map[string]any{"name": "a", "domain": ".echo.sliccy.ai"}, true},
		{"LeasePilot", map[string]any{"name": "a", "domain": "lease-pilot.sliccy.ai"}, true},
		{"MultiLabel", map[string]any{"name": "a", "domain": "a.b.sliccy.ai"}, true},
		{"PartitionedOnEcho", map[string]any{"name": "a", "domain": "widget.example", "partitionKey": map[string]any{"topLevelSite": "https://echo.sliccy.ai", "hasCrossSiteAncestor": false}}, true},
	} {
		t.Run("Filter/"+c.name, func(t *testing.T) {
			got := g.filterCookies([]any{c.cookie}).([]any)
			if kept := len(got) == 1; kept != c.kept {
				t.Errorf("filterCookies kept %v = %v, want %v", c.cookie, kept, c.kept)
			}
		})
	}
	for _, c := range []struct {
		name   string
		params map[string]any
		refuse bool
	}{
		{"SetParentDomain", map[string]any{"name": "p", "value": "1", "domain": ".sliccy.ai", "path": "/"}, true},
		{"SetApexURL", map[string]any{"name": "p", "value": "1", "url": "https://sliccy.ai/"}, false},
		{"SetOneLabelURL", map[string]any{"name": "p", "value": "1", "url": "https://lars.sliccy.ai/"}, true},
		{"SetPreviewParent", map[string]any{"name": "p", "value": "1", "domain": ".sliccy.ai", "url": "https://main--seven.sliccy.ai/"}, true},
		{"SetEchoURL", map[string]any{"name": "p", "value": "1", "url": "https://echo.sliccy.ai/"}, false},
		{"SetEchoDomain", map[string]any{"name": "p", "value": "1", "domain": ".echo.sliccy.ai", "path": "/"}, false},
		{"SetMultiLabelURL", map[string]any{"name": "p", "value": "1", "url": "https://a.b.sliccy.ai/"}, false},
	} {
		t.Run("Write/"+c.name, func(t *testing.T) {
			if got := g.cookieParamReasonLocked(c.params) != ""; got != c.refuse {
				t.Errorf("cookie params %v refused = %v, want %v", c.params, got, c.refuse)
			}
		})
	}
	for _, c := range []struct {
		name, site string
		want       bool
	}{
		{"Apex", "https://sliccy.ai", true},
		{"TopLevel", "https://ai", true},
		{"Preview", "https://main--seven.sliccy.ai", true},
		{"ApexDoubleDot", "https://sliccy.ai..", true},
		{"Echo", "https://echo.sliccy.ai", false},
		{"MultiLabel", "https://a.b.sliccy.ai", false},
	} {
		t.Run("Site/"+c.name, func(t *testing.T) {
			if got := g.siteProtected(c.site); got != c.want {
				t.Errorf("siteProtected(%q) = %v, want %v", c.site, got, c.want)
			}
		})
	}
}

func TestZoneCookieCommands(t *testing.T) {
	g := &guard{o: protect.MustNew([]string{"http://127.0.0.1:7001", "https://seven.guard.test"})}
	for _, row := range []struct {
		name, url, domain, want string
	}{
		{"OtherPort", "http://127.0.0.1:7002/", "", refusedCookies},
		{"DottedApexURL", "https://.sliccy.ai/", "", refusedCookies},
		{"DottedParentURL", "https://.guard.test/", "", refusedCookies},
		{"ExplicitParent", "https://sliccy.ai/", "sliccy.ai", refusedCookies},
		{"Apex", "https://sliccy.ai/", "", ""},
		{"DottedOrdinaryURL", "https://.ordinary.test/", "", ""},
	} {
		for _, method := range []string{"Network.setCookie", "Network.setCookies", "Storage.setCookies", "Network.deleteCookies", "Page.deleteCookie"} {
			if method == "Page.deleteCookie" && row.domain != "" {
				continue
			}
			t.Run(row.name+"/"+method, func(t *testing.T) {
				p := map[string]any{"name": "sample", "url": row.url}
				if row.domain != "" {
					p["domain"] = row.domain
				}
				switch method {
				case "Network.setCookie":
					p["value"] = "blue"
				case "Network.setCookies", "Storage.setCookies":
					p["value"] = "blue"
					p = map[string]any{"cookies": []any{map[string]any{"name": "first", "value": "red", "url": "https://ordinary.test/"}, p}}
				case "Page.deleteCookie":
					delete(p, "name")
					p["cookieName"] = "sample"
				}
				if got := methodRules[method](g, &command{method: method, params: p}); got != row.want {
					t.Fatalf("got %q, want %q", got, row.want)
				}
			})
		}
	}
}

func TestZoneGuardScrub(t *testing.T) {
	g := &guard{o: protect.MustNew(nil)}
	for _, c := range []struct{ name, in, want string }{
		{"OneLabelURL", "see https://lars.sliccy.ai/secret here", "see https://lars.sliccy.ai here"},
		{"SevenBareHost", "seven.sliccy.ai/doc/secret", "seven.sliccy.ai"},
		{"PercentBareHost", "<p>%73even.sliccy.ai/doc/secret</p>", "<p>%73even.sliccy.ai</p>"},
		{"EncodedQuery", "q=https%3A%2F%2Flars.sliccy.ai%2Fsecret", "q=https://lars.sliccy.ai"},
		{"EchoURL", "see https://echo.sliccy.ai/secret here", "see https://echo.sliccy.ai/secret here"},
		{"MultiLabelBareHost", "a.b.sliccy.ai/doc/secret", "a.b.sliccy.ai/doc/secret"},
		{"ApexURL", "see https://sliccy.ai/secret here", "see https://sliccy.ai/secret here"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got, _ := g.cutEmbedded(c.in); got != c.want {
				t.Errorf("cutEmbedded(%q) = %q, want %q", c.in, got, c.want)
			}
		})
	}
}

func TestZoneGuardScrubNames(t *testing.T) {
	po := &sliccbrowsers.Default().ProtectedOrigins
	saved := po.Zones
	po.Zones = append(slices.Clone(saved), sliccbrowsers.ProtectedZone{Domain: "xn--bcher-kva.example"})
	t.Cleanup(func() { po.Zones = saved })
	g := &guard{o: protect.MustNew(nil)}
	for _, c := range []struct {
		name, host string
		want       bool
	}{
		{"IDNZoneDomain", "b\u00fccher.example", true},
		{"IDNZoneLabel", "x.b\u00fccher.example", true},
		{"OtherIDN", "b\u00fcchers.example", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := g.longAuthorityMayName(c.host); got != c.want {
				t.Errorf("longAuthorityMayName(%q) = %v, want %v", c.host, got, c.want)
			}
		})
	}
}
