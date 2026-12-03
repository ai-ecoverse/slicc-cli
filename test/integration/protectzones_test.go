package integration

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

var protectZoneFixtures = map[string]string{
	"internal/protect/zones_test.go":  "test/integration/testdata/protectzones/protect.go",
	"internal/caps/cdp/zones_test.go": "test/integration/testdata/protectzones/cdp.go",
	"internal/lease/zones_test.go":    "test/integration/testdata/protectzones/lease.go",
}

var protectZoneRow = regexp.MustCompile(`(?m)^\s*--- (PASS|FAIL|SKIP): (TestZone\S+) \(`)

type protectZoneMutant struct {
	name, file, from, to string
	named, incidental    []string
}

func protectZoneRun(t *testing.T, m *protectZoneMutant) (map[string]string, int, string) {
	t.Helper()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	if root, err = filepath.EvalSymlinks(root); err != nil {
		t.Fatal(err)
	}
	scratch := t.TempDir()
	replace := map[string]string{}
	for dest, src := range protectZoneFixtures {
		replace[filepath.Join(root, dest)] = filepath.Join(root, src)
	}
	if m != nil {
		data, err := os.ReadFile(filepath.Join(root, m.file))
		if err != nil {
			t.Fatal(err)
		}
		if n := strings.Count(string(data), m.from); n != 1 {
			t.Fatalf("mutant %s anchor appears %d times in %s", m.name, n, m.file)
		}
		mutated := filepath.Join(scratch, filepath.Base(m.file))
		if err := os.WriteFile(mutated, []byte(strings.Replace(string(data), m.from, m.to, 1)), 0o600); err != nil {
			t.Fatal(err)
		}
		replace[filepath.Join(root, m.file)] = mutated
	}
	data, err := json.Marshal(map[string]any{"Replace": replace})
	if err != nil {
		t.Fatal(err)
	}
	overlay := filepath.Join(scratch, "overlay.json")
	if err := os.WriteFile(overlay, data, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "test", "-count=1", "-overlay", overlay, "-v", "-run", "^TestZone", "./internal/protect", "./internal/caps/cdp", "./internal/lease")
	cmd.Dir = root
	out, err := cmd.CombinedOutput()
	code := 0
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		code = exit.ExitCode()
	} else if err != nil {
		t.Fatalf("go test: %v\n%s", err, out)
	}
	all := map[string]string{}
	for _, row := range protectZoneRow.FindAllStringSubmatch(string(out), -1) {
		all[row[2]] = row[1]
	}
	leaves := map[string]string{}
	for name, result := range all {
		leaf := true
		for other := range all {
			leaf = leaf && !strings.HasPrefix(other, name+"/")
		}
		if leaf {
			leaves[name] = result
		}
	}
	return leaves, code, string(out)
}

func protectZoneBaseline(t *testing.T) map[string]string {
	t.Helper()
	leaves, code, out := protectZoneRun(t, nil)
	if code != 0 || len(leaves) == 0 {
		t.Fatalf("zone rows: exit %d, %d rows\n%s", code, len(leaves), out)
	}
	for row, result := range leaves {
		if result != "PASS" {
			t.Errorf("row %s: %s", row, result)
		}
	}
	for _, prefix := range []string{"TestZoneDifferential/Zones/", "TestZoneDifferential/Legacy145/", "TestZoneDecisions/", "TestZoneFailsClosed/", "TestZoneMatchers/", "TestZoneGuardCookies/", "TestZoneGuardScrub/", "TestZoneGuardScrubNames/", "TestZoneLeaseScope/"} {
		found := false
		for row := range leaves {
			found = found || strings.HasPrefix(row, prefix)
		}
		if !found {
			t.Errorf("no row ran under %s", prefix)
		}
	}
	if t.Failed() {
		t.Log(out)
		t.FailNow()
	}
	return leaves
}

func TestProtectZones(t *testing.T) {
	protectZoneBaseline(t)
}

func protectZoneRows(prefix string, names ...string) []string {
	var rows []string
	for _, n := range names {
		rows = append(rows, prefix+n)
	}
	return rows
}

func protectZoneMutants() []protectZoneMutant {
	const protectGo, scrubGo = "internal/protect/protect.go", "internal/caps/cdp/scrub.go"
	zoneHosts := protectZoneRows("TestZoneDifferential/Zones/Host/", "Seven", "Www", "VaultBranch", "Preview", "OneLabel", "ListedSuffix", "ListedPrefix", "ListedDash", "Upper", "TrailingDot", "UpperTrailingDot")
	const page = "internal/caps/cdp/guard_page.go"
	methods := []string{"Network.setCookie", "Network.setCookies", "Storage.setCookies", "Network.deleteCookies", "Page.deleteCookie"}
	return []protectZoneMutant{
		{
			"URLUsesDomainScope", page, "g.o.HostOnlyCookie(host)", "g.o.CookieDomain(host)",
			protectZoneRows("TestZoneCookieCommands/Apex/", methods...), []string{"TestZoneGuardCookies/Write/SetApexURL"},
		},
		{
			"URLChecksPortOnly", page, " || g.o.HostOnlyCookie(host)", "",
			protectZoneRows("TestZoneCookieCommands/OtherPort/", methods...), nil,
		},
		{
			"DottedURLNotChecked", page, ` || strings.HasPrefix(host, ".") && g.o.CookieDomain(host)`, "",
			protectZoneRows("TestZoneCookieCommands/DottedParentURL/", methods...), nil,
		},
		{
			"ExplicitDomainNotChecked", page, "if g.sevenCookie(p) {", "if g.sevenPartition(p) {",
			protectZoneRows("TestZoneCookieCommands/ExplicitParent/", methods[:4]...), protectZoneRows("TestZoneGuardCookies/Write/", "SetParentDomain", "SetPreviewParent"),
		},
		{
			"ZoneHostZoneHalf", protectGo,
			"\tfor _, z := range rules.Zones {\n\t\tif under(h, z.Domain) {\n\t\t\treturn true\n\t\t}\n\t}\n", "",
			protectZoneRows("TestZoneMatchers/ZoneHost/", "OneLabel", "Deeper", "Apex", "UpperTrailingDots", "IdeographicSeparator", "Listed"), nil,
		},
		{
			"CatalogHostZoneHalf", protectGo,
			"\treturn slices.ContainsFunc(rules.Zones, func(z sliccbrowsers.ProtectedZone) bool { return zoneLabel(h, z) })\n", "\treturn false\n",
			slices.Concat(protectZoneRows("TestZoneMatchers/Vault/", "VaultBranch", "VaultBranchUpperPort", "VaultBranchBlob"), protectZoneRows("TestZoneMatchers/SevenProtected/", "seven", "www", "main--seven", "lars")),
			zoneHosts,
		},
		{
			"VaultNameWithoutCatalogHost", protectGo,
			" && catalogHost(host)", "",
			protectZoneRows("TestZoneMatchers/Vault/", "VaultNameDeeper", "VaultNameUnderVault"),
			[]string{"TestZoneLeaseScope/VaultNameDeeper"},
		},
		{
			"MayNameHostZoneHalf", protectGo,
			"\tif slices.ContainsFunc(rules.Zones, func(z sliccbrowsers.ProtectedZone) bool { return mentions(z.Domain) }) {\n\t\treturn true\n\t}\n", "",
			protectZoneRows("TestZoneMatchers/MayNameHost/", "OneLabelURL", "SevenBareHost", "Upper", "Listed"),
			protectZoneRows("TestZoneGuardScrub/", "OneLabelURL", "SevenBareHost", "PercentBareHost", "EncodedQuery"),
		},
		{
			"PatternsZoneHalf", protectGo,
			"\tfor _, z := range rules.Zones {\n\t\tadd(\"*://*\", z.Domain, \"\")\n\t\tadd(\"*://*\", z.Domain, \":*\")\n\t}\n", "",
			protectZoneRows("TestZoneMatchers/Patterns/", "List", "OneLabel", "VaultBranchPort", "PreviewTrailingDot"), nil,
		},
		{
			"PatternsHostSkipZoneHalf", protectGo,
			"\t\tif slices.ContainsFunc(rules.Zones, func(z sliccbrowsers.ProtectedZone) bool { return under(h, z.Domain) }) {\n\t\t\tcontinue\n\t\t}\n", "",
			[]string{"TestZoneMatchers/Patterns/List"}, nil,
		},
		{
			"SiteSecondDotTrimRemoved", protectGo,
			"\treturn site != \"\" && (o.URL(site) || o.CookieDomain(Host(site)))\n", "\treturn site != \"\" && (o.URL(site) || o.CookieDomain(Host(site)+\".\"))\n",
			[]string{"TestZoneDifferential/Zones/Site/ApexDoubleDot", "TestZoneDifferential/Legacy145/Site/ApexDoubleDot"},
			[]string{"TestZoneGuardCookies/Site/ApexDoubleDot", "TestZoneGuardCookies/Filter/PartitionedOnApexDoubleDot"},
		},
		{
			"ScrubNamesZoneHalf", scrubGo,
			"\tfor _, z := range rules.Zones {\n\t\tnames = append(names, z.Domain)\n\t}\n", "",
			protectZoneRows("TestZoneGuardScrubNames/", "IDNZoneDomain", "IDNZoneLabel"), nil,
		},
	}
}

func TestProtectZonesCatchMutants(t *testing.T) {
	baseline := protectZoneBaseline(t)
	for _, m := range protectZoneMutants() {
		t.Run(m.name, func(t *testing.T) {
			want := map[string]bool{}
			for _, row := range slices.Concat(m.named, m.incidental) {
				if _, ok := baseline[row]; !ok {
					t.Fatalf("mutant %s names %s, which is not a baseline row", m.name, row)
				}
				want[row] = true
			}
			got, code, out := protectZoneRun(t, &m)
			if code != 1 {
				t.Errorf("mutant %s: exit %d, want 1", m.name, code)
			}
			for row := range baseline {
				result, ok := got[row]
				switch {
				case !ok:
					t.Errorf("mutant %s: row %s did not run", m.name, row)
				case result == "SKIP":
					t.Errorf("mutant %s: row %s skipped", m.name, row)
				case result == "FAIL" && !want[row]:
					t.Errorf("mutant %s: row %s failed, but it is neither named nor incidental", m.name, row)
				case result == "PASS" && want[row]:
					t.Errorf("mutant %s: row %s still passes", m.name, row)
				}
			}
			for row := range got {
				if _, ok := baseline[row]; !ok {
					t.Errorf("mutant %s: row %s is not a baseline row", m.name, row)
				}
			}
			if t.Failed() {
				t.Log(out)
			}
		})
	}
}
