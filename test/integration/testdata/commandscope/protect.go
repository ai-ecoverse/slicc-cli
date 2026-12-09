package protect

import (
	"encoding/json"
	"strings"
	"testing"

	sliccbrowsers "github.com/ai-ecoverse/slicc-browsers"
)

func TestCommandScopeCatalog(t *testing.T) {
	var c sliccbrowsers.CatalogWithCommandScope
	if err := json.Unmarshal(sliccbrowsers.CatalogJSON(), &c); err != nil || c.CommandScope == nil || len(c.CommandScope.NeverForward) == 0 {
		t.Fatalf("catalog: %v", err)
	}
	wildcards := 0
	for _, entry := range c.CommandScope.NeverForward {
		if domain, ok := strings.CutSuffix(entry, ".*"); ok {
			wildcards++
			for _, m := range []string{domain + ".enable", domain + ".scopeProbe", domain + "."} {
				if !NeverForward(m) {
					t.Errorf("a method of a listed domain is forwarded")
				}
			}
			for _, m := range []string{domain, domain + "x.enable", strings.ToLower(domain) + ".enable"} {
				if NeverForward(m) {
					t.Errorf("a near miss of a listed domain is refused")
				}
			}
			continue
		}
		if entry == ScopeAdmitted {
			if NeverForward(entry) {
				t.Errorf("the one admitted listed method is refused")
			}
			continue
		}
		if !NeverForward(entry) {
			t.Errorf("a listed method is forwarded")
		}
		for _, m := range []string{entry + "x", strings.ToLower(entry[:1]) + entry[1:], entry[:len(entry)-1]} {
			if NeverForward(m) {
				t.Errorf("a near miss of a listed method is refused")
			}
		}
	}
	listed := 0
	for _, entry := range c.CommandScope.NeverForward {
		if entry == ScopeAdmitted {
			listed++
		}
	}
	if listed != 1 {
		t.Errorf("the admitted exception appears %d times on the pinned list, want 1", listed)
	}
	if wildcards == 0 {
		t.Error("the list has no domain entry")
	}
	for _, m := range []string{"", ".", "Runtime.evaluate", "Page.navigate", "Target.attachToTarget"} {
		if NeverForward(m) {
			t.Errorf("%q is refused", m)
		}
	}
}

func TestCommandScopeParseFailsClosed(t *testing.T) {
	if s, err := parseCommandScope(sliccbrowsers.CatalogJSON()); err != nil || len(s.methods)+len(s.domains) == 0 {
		t.Fatalf("the pinned catalog: %v", err)
	}
	for _, raw := range []string{
		`{}`,
		`{"commandScope":null}`,
		`{"commandScope":{"knownDomains":["Page"],"neverForward":[]}}`,
		`{"commandScope":{"neverForward":["tracing.start"]}}`,
		`{"commandScope":{"neverForward":["Tracing."]}}`,
		`{"commandScope":{"neverForward":[".start"]}}`,
		`{"commandScope":{"neverForward":["Tracing.Start"]}}`,
		`{"commandScope":{"neverForward":["Tracing.*.x"]}}`,
		`{"commandScope":{"neverForward":["Trac-ing.start"]}}`,
		`{"commandScope":{"neverForward":["Tracing"]}}`,
		`not json`,
	} {
		if _, err := parseCommandScope([]byte(raw)); err == nil {
			t.Errorf("%s parsed", raw)
		}
	}
	defer func() {
		if recover() == nil {
			t.Error("a catalog without the list did not stop slicc")
		}
	}()
	mustCommandScope([]byte(`{}`))
}
