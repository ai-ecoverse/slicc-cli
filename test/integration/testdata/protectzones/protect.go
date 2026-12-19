package protect

import (
	"encoding/json"
	"net/url"
	"slices"
	"strings"
	"testing"

	browsers "github.com/ai-ecoverse/slicc-browsers"
	"github.com/ai-ecoverse/slicc-browsers/engine"
)

type zoneVector struct{ name, in string }

type zoneURLVector struct{ name, url, host string }

var zoneHosts = []zoneVector{
	{"Seven", "seven.sliccy.ai"},
	{"Www", "www.sliccy.ai"},
	{"Vault", "vault.sliccy.ai"},
	{"VaultBranch", "vault-x.sliccy.ai"},
	{"Preview", "main--seven.sliccy.ai"},
	{"OneLabel", "lars.sliccy.ai"},
	{"ListedSuffix", "echo2.sliccy.ai"},
	{"ListedPrefix", "my-get.sliccy.ai"},
	{"ListedDash", "lease-pilot-x.sliccy.ai"},
	{"Upper", "LARS.SLICCY.AI"},
	{"TrailingDot", "lars.sliccy.ai."},
	{"UpperTrailingDot", "MAIN--SEVEN.SLICCY.AI."},
	{"Get", "get.sliccy.ai"},
	{"Mcpcat", "mcpcat.sliccy.ai"},
	{"Echo", "echo.sliccy.ai"},
	{"LeasePilot", "lease-pilot.sliccy.ai"},
	{"ListedUpperTrailingDot", "ECHO.SLICCY.AI."},
	{"MultiLabel", "a.b.sliccy.ai"},
	{"UnderSeven", "a.seven.sliccy.ai"},
	{"UnderVault", "x.vault.sliccy.ai"},
	{"VaultNameDeeper", "vault-a.b.sliccy.ai"},
	{"UnderListed", "a.lease-pilot.sliccy.ai"},
	{"Apex", "sliccy.ai"},
	{"ApexUpperTrailingDot", "SLICCY.AI."},
	{"DoubleTrailingDot", "seven.sliccy.ai.."},
	{"Lookalike", "seven.sliccy.ai.example.com"},
	{"OtherZone", "seven.notsliccy.ai"},
	{"Ordinary", "example.com"},
}

var zoneCookies = []zoneVector{
	{"ApexDot", ".sliccy.ai"},
	{"Apex", "sliccy.ai"},
	{"ApexUpperTrailingDot", ".SLICCY.AI."},
	{"TopLevel", "ai"},
	{"TopLevelDot", ".ai"},
	{"Seven", "seven.sliccy.ai"},
	{"SevenDot", ".seven.sliccy.ai"},
	{"Vault", "vault.sliccy.ai"},
	{"VaultBranch", ".vault-x.sliccy.ai"},
	{"Preview", "main--seven.sliccy.ai"},
	{"OneLabelUpperTrailingDot", "LARS.SLICCY.AI."},
	{"Get", "get.sliccy.ai"},
	{"Mcpcat", ".mcpcat.sliccy.ai"},
	{"Echo", "echo.sliccy.ai"},
	{"EchoDot", ".echo.sliccy.ai"},
	{"LeasePilot", "lease-pilot.sliccy.ai"},
	{"MultiLabel", "a.b.sliccy.ai"},
	{"UnderVault", "x.vault.sliccy.ai"},
	{"ApexDoubleDot", ".sliccy.ai.."},
	{"Lookalike", "sliccy.ai.example"},
	{"Ordinary", "example.com"},
}

type zoneSiteVector struct {
	name, site string
	stricter   bool
}

var zoneSites = []zoneSiteVector{
	{"Apex", "https://sliccy.ai", false},
	{"ApexHTTP", "http://sliccy.ai", false},
	{"ApexUpperTrailingDot", "https://SLICCY.AI.", false},
	{"TopLevel", "https://ai", false},
	{"Seven", "https://seven.sliccy.ai", false},
	{"VaultBranch", "https://vault-x.sliccy.ai", false},
	{"Preview", "https://main--seven.sliccy.ai", false},
	{"OneLabel", "https://lars.sliccy.ai", false},
	{"Echo", "https://echo.sliccy.ai", false},
	{"Get", "http://get.sliccy.ai", false},
	{"MultiLabel", "https://a.b.sliccy.ai", false},
	{"ApexDoubleDot", "https://sliccy.ai..", true},
	{"Lookalike", "https://sliccy.ai.example.com", false},
	{"Ordinary", "https://example.com", false},
}

var zoneURLs = []zoneURLVector{
	{"SevenOS", "https://seven.sliccy.ai/os/", "seven.sliccy.ai"},
	{"VaultBranchPort", "http://vault-x.sliccy.ai:8080/doc", "vault-x.sliccy.ai"},
	{"PreviewBlob", "blob:https://main--seven.sliccy.ai/0b9e", "main--seven.sliccy.ai"},
	{"OneLabelViewSource", "view-source:https://lars.sliccy.ai/", "lars.sliccy.ai"},
	{"OneLabelUserinfo", "https://user:pw@lars.sliccy.ai/", "lars.sliccy.ai"},
	{"ListedUserinfoOnSeven", "https://echo.sliccy.ai@seven.sliccy.ai/", "seven.sliccy.ai"},
	{"UpperTrailingDot", "https://WWW.SLICCY.AI./7", "www.sliccy.ai"},
	{"Echo", "https://echo.sliccy.ai/", "echo.sliccy.ai"},
	{"GetPort", "https://get.sliccy.ai:8443/", "get.sliccy.ai"},
	{"LeasePilotBlob", "blob:https://lease-pilot.sliccy.ai/0b9e", "lease-pilot.sliccy.ai"},
	{"SevenUserinfoOnListed", "https://seven.sliccy.ai@mcpcat.sliccy.ai/", "mcpcat.sliccy.ai"},
	{"MultiLabel", "https://a.b.sliccy.ai/", "a.b.sliccy.ai"},
	{"Apex", "https://sliccy.ai/", "sliccy.ai"},
	{"ApexViewSource", "view-source:http://sliccy.ai/", "sliccy.ai"},
	{"Ordinary", "https://example.com/", "example.com"},
}

const zoneExtra = "https://seven.example.test"

var zoneExtraCookies = []zoneVector{
	{"ExtraHost", "seven.example.test"},
	{"ExtraParent", ".example.test"},
	{"ExtraSibling", "other.example.test"},
}

func zoneLegacyCatalog(t *testing.T) (string, browsers.ProtectedOrigins) {
	t.Helper()
	var c map[string]any
	if err := json.Unmarshal(browsers.CatalogJSON(), &c); err != nil {
		t.Fatal(err)
	}
	po := c["protectedOrigins"].(map[string]any)
	po["domains"] = []string{"sliccy.ai"}
	delete(po, "zones")
	po["keptOrigins"] = []string{"https://lease-pilot.sliccy.ai"}
	raw, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := browsers.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw), parsed.ProtectedOrigins
}

func zoneOrigins(t *testing.T, catalog string, extra []string) *Origins {
	t.Helper()
	o := MustNew(extra)
	if catalog == "" {
		return o
	}
	cfg := engineConfig(o.extra)
	cfg.Catalog = catalog
	e := engine.New(cfg)
	t.Cleanup(func() { _ = e.Close() })
	return &Origins{extra: o.extra, hosts: o.hosts, engine: e}
}

func zoneSiteHost(t *testing.T, site string) string {
	t.Helper()
	u, err := url.Parse(site)
	if err != nil {
		t.Fatal(err)
	}
	return u.Hostname()
}

func zoneCompare(t *testing.T, want bool, got map[string]bool) {
	t.Helper()
	for name, v := range got {
		if v != want {
			t.Errorf("%s = %v, the module says %v", name, v, want)
		}
	}
}

func TestZoneDifferential(t *testing.T) {
	legacyJSON, legacy := zoneLegacyCatalog(t)
	for _, leg := range []struct {
		name    string
		catalog string
		po      browsers.ProtectedOrigins
	}{
		{"Zones", "", browsers.Default().ProtectedOrigins},
		{"Legacy145", legacyJSON, legacy},
	} {
		t.Run(leg.name, func(t *testing.T) {
			saved := rules
			rules = leg.po
			t.Cleanup(func() { rules = saved })
			po := leg.po
			o := zoneOrigins(t, leg.catalog, nil)
			ox := zoneOrigins(t, leg.catalog, []string{zoneExtra})
			for _, v := range zoneHosts {
				t.Run("Host/"+v.name, func(t *testing.T) {
					u := "https://" + v.in + "/"
					zoneCompare(t, po.ProtectsHost(v.in), map[string]bool{
						"URL": o.URL(u), "Loaded": o.Loaded(u), "Target": o.Target(u, false, NoOpener), "catalogHost": catalogHost(Host(u)),
					})
				})
			}
			for _, v := range zoneCookies {
				t.Run("Cookie/"+v.name, func(t *testing.T) {
					zoneCompare(t, po.ProtectsCookieDomain(v.in), map[string]bool{"CookieDomain": o.CookieDomain(v.in)})
				})
			}
			for _, v := range zoneExtraCookies {
				t.Run("ExtraCookie/"+v.name, func(t *testing.T) {
					zoneCompare(t, po.ProtectsCookieDomain(v.in, Host(zoneExtra)), map[string]bool{"CookieDomain": ox.CookieDomain(v.in)})
				})
			}
			for _, v := range zoneSites {
				t.Run("Site/"+v.name, func(t *testing.T) {
					h := zoneSiteHost(t, v.site)
					partition, site := po.ProtectsSite(h), po.ProtectsSite(h)
					if leg.catalog != "" {
						partition, site = po.ProtectsHost(h), po.ProtectsHost(h) || po.ProtectsCookieDomain(h)
					}
					zoneCompare(t, partition, map[string]bool{"StorageKeyPartition": o.StorageKey("https://widget.example/^0" + v.site)})
					if v.stricter {
						if site || !o.Site(v.site) {
							t.Errorf("site %q: module %v; want the guard's site rule to refuse it although the module doesn't", v.site, site)
						}
						return
					}
					zoneCompare(t, site, map[string]bool{"Site": o.Site(v.site)})
				})
			}
			for _, v := range zoneURLs {
				t.Run("URL/"+v.name, func(t *testing.T) {
					if h := Host(v.url); h != strings.TrimSuffix(strings.ToLower(v.host), ".") {
						t.Fatalf("Host(%q) = %q, want %q", v.url, h, v.host)
					}
					zoneCompare(t, po.ProtectsHost(v.host), map[string]bool{
						"URL": o.URL(v.url), "Loaded": o.Loaded(v.url), "Target": o.Target(v.url, false, NoOpener),
					})
				})
			}
		})
	}
}

func TestZoneDecisions(t *testing.T) {
	o := MustNew(nil)
	for _, c := range []struct {
		name, url string
		want      bool
	}{
		{"OneLabel", "https://lars.sliccy.ai/", true},
		{"OneLabelUpperTrailingDot", "https://LARS.SLICCY.AI./", true},
		{"Preview", "https://main--seven.sliccy.ai/os/", true},
		{"FullwidthOneLabel", "https://\uff4c\uff41\uff52\uff53.sliccy.ai/", true},
		{"SoftHyphenPreview", "https://ma\u00adin--seven.sliccy.ai/", true},
		{"IDNAOneLabel", "https://xn--bcher-kva.sliccy.ai/", true},
		{"Get", "https://get.sliccy.ai/", false},
		{"Mcpcat", "https://mcpcat.sliccy.ai/", false},
		{"Echo", "https://echo.sliccy.ai/", false},
		{"LeasePilot", "https://lease-pilot.sliccy.ai/", false},
		{"ListedUpperTrailingDot", "https://GET.SLICCY.AI./", false},
		{"FullwidthListed", "https://\uff45\uff43\uff48\uff4f.sliccy.ai/", false},
		{"SoftHyphenListed", "https://ec\u00adho.sliccy.ai/", false},
		{"MultiLabel", "https://a.b.sliccy.ai/", false},
		{"EncodedDotMultiLabel", "https://a%2Eb.sliccy.ai/", false},
		{"Apex", "https://sliccy.ai/", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := map[string]bool{"URL": o.URL(c.url), "Loaded": o.Loaded(c.url), "Target": o.Target(c.url, false, NoOpener), "StorageKey": o.StorageKey(Redact(c.url) + "/")}
			zoneCompare(t, c.want, got)
			if malformed := strings.TrimSuffix(c.url, "/"); !o.StorageKey(malformed) {
				t.Errorf("StorageKey(%q) = false, want a malformed key protected", malformed)
			}
		})
	}
}

func TestZoneFailsClosed(t *testing.T) {
	o := MustNew(nil)
	for _, c := range []struct {
		name, in    string
		unparseable bool
	}{
		{"ZeroWidthJoinerLabel", "https://xn--1ug.sliccy.ai/", false},
		{"ZeroWidthJoinerDeeper", "https://a.xn--1ug.sliccy.ai/", true},
		{"InvalidACELabel", "https://xn--a.sliccy.ai/", false},
		{"InvalidACEDeeper", "https://a.xn--a.sliccy.ai/", true},
		{"SpaceLabel", "http://exa mple.sliccy.ai/", true},
		{"SpaceDeeper", "http://a.exa mple.sliccy.ai/", true},
		{"ListedBadPort", "https://echo.sliccy.ai:99999/", true},
		{"ApexBadPort", "https://sliccy.ai:99999/", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			if Unparseable(c.in) != c.unparseable || !Unverified(c.in) || Parses(c.in) || !o.Loaded(c.in) || !o.Target(c.in, false, NoOpener) {
				t.Errorf("%q: unparseable %v (want %v), unverified %v, parses %v, Loaded %v, Target %v; want it refused as a URL slicc can't parse", c.in, Unparseable(c.in), c.unparseable, Unverified(c.in), Parses(c.in), o.Loaded(c.in), o.Target(c.in, false, NoOpener))
			}
		})
	}
}

func zonePatternMatch(pattern, s string) bool {
	if pattern == "" {
		return s == ""
	}
	if pattern[0] == '*' {
		for i := 0; i <= len(s); i++ {
			if zonePatternMatch(pattern[1:], s[i:]) {
				return true
			}
		}
		return false
	}
	return s != "" && s[0] == pattern[0] && zonePatternMatch(pattern[1:], s[1:])
}

func zoneCovered(o *Origins, raw string) bool {
	can, ok := Canonical(raw)
	return ok && slices.ContainsFunc(o.DocumentPatterns(), func(p string) bool { return zonePatternMatch(p, can) })
}

func TestZoneMatchers(t *testing.T) {
	o := MustNew(nil)
	for _, c := range []struct {
		name, host string
		want       bool
	}{
		{"OneLabel", "lars.sliccy.ai", true},
		{"Deeper", "a.xn--1ug.sliccy.ai", true},
		{"Apex", "sliccy.ai", true},
		{"UpperTrailingDots", "LARS.SLICCY.AI..", true},
		{"IdeographicSeparator", "xn--1ug.sliccy\u3002ai", true},
		{"Listed", "echo.sliccy.ai", true},
		{"Lookalike", "sliccy.ai.example.com", false},
		{"OtherZone", "seven.notsliccy.ai", false},
	} {
		t.Run("ZoneHost/"+c.name, func(t *testing.T) {
			if got := ZoneHost(c.host); got != c.want {
				t.Errorf("ZoneHost(%q) = %v, want %v", c.host, got, c.want)
			}
		})
	}
	for _, c := range []struct {
		name, url string
		kept      bool
	}{
		{"VaultBranch", "https://vault-x.sliccy.ai/", true},
		{"VaultBranchUpperPort", "http://VAULT-PREVIEW.SLICCY.AI:8080/doc", true},
		{"VaultBranchBlob", "blob:https://vault-main.sliccy.ai/0b9e", true},
		{"VaultNameDeeper", "https://vault-a.b.sliccy.ai/", false},
		{"VaultNameUnderVault", "https://vault-x.vault.sliccy.ai/", false},
	} {
		t.Run("Vault/"+c.name, func(t *testing.T) {
			origin := Redact(c.url)
			got := map[string]bool{"Kept": o.Kept(c.url), "SevenOrVaultHost": o.SevenOrVaultHost(c.url), "KeptInherited": o.KeptInherited("about:blank", origin)}
			zoneCompare(t, c.kept, got)
		})
	}
	for _, label := range append(slices.Clone(rules.Zones[0].UnprotectedLabels), "vault", "vault-x") {
		t.Run("NotSeven/"+label, func(t *testing.T) {
			raw := "https://" + label + ".sliccy.ai/os/"
			if catalogSeven(parse(raw)) || seven.IsSevenLabel(label) {
				t.Errorf("%q is a Seven label", label)
			}
		})
	}
	for _, label := range []string{"seven", "www", "main--seven", "lars"} {
		t.Run("SevenProtected/"+label, func(t *testing.T) {
			raw := "https://" + label + ".sliccy.ai/os/"
			if !catalogSeven(parse(raw)) || !catalogHost(Host(raw)) || !o.Kept(raw) {
				t.Errorf("%q: catalogSeven %v, catalogHost %v, Kept %v; want a protected Seven host", raw, catalogSeven(parse(raw)), catalogHost(Host(raw)), o.Kept(raw))
			}
		})
	}
	for _, c := range []struct {
		name, text string
		want       bool
	}{
		{"OneLabelURL", "see https://lars.sliccy.ai/secret", true},
		{"SevenBareHost", "seven.sliccy.ai/doc", true},
		{"Upper", "LARS.SLICCY.AI", true},
		{"Listed", "echo.sliccy.ai/doc", true},
		{"Ordinary", "https://example.com/doc", false},
		{"Lookalike", "sliccy-ai.example/doc", false},
	} {
		t.Run("MayNameHost/"+c.name, func(t *testing.T) {
			if got := o.MayNameHost(c.text); got != c.want {
				t.Errorf("MayNameHost(%q) = %v, want %v", c.text, got, c.want)
			}
		})
	}
	t.Run("Patterns/List", func(t *testing.T) {
		want := []string{"*://*sliccy.ai/*", "*://*sliccy.ai./*", "*://*sliccy.ai:*/*", "*://*sliccy.ai.:*/*"}
		if got := o.DocumentPatterns(); !slices.Equal(got, want) {
			t.Errorf("DocumentPatterns() = %q, want %q", got, want)
		}
	})
	for _, c := range []struct {
		name, url string
		want      bool
	}{
		{"OneLabel", "https://lars.sliccy.ai/doc", true},
		{"VaultBranchPort", "http://vault-x.sliccy.ai:8080/doc", true},
		{"PreviewTrailingDot", "https://main--seven.sliccy.ai./", true},
		{"Ordinary", "https://example.com/doc", false},
	} {
		t.Run("Patterns/"+c.name, func(t *testing.T) {
			if got := zoneCovered(o, c.url); got != c.want {
				t.Errorf("Fetch patterns cover %q = %v, want %v", c.url, got, c.want)
			}
		})
	}
}
