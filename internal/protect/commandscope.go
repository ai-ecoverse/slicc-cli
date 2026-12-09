package protect

import (
	"encoding/json"
	"errors"
	"strings"

	sliccbrowsers "github.com/ai-ecoverse/slicc-browsers"
)

type commandScope struct {
	methods map[string]bool
	domains map[string]bool
}

var neverForward = mustCommandScope(sliccbrowsers.CatalogJSON())

func mustCommandScope(raw []byte) commandScope {
	s, err := parseCommandScope(raw)
	if err != nil {
		panic(err)
	}
	return s
}

func scopeAlnum(s string) bool {
	for _, r := range s {
		if (r < 'A' || r > 'Z') && (r < 'a' || r > 'z') && (r < '0' || r > '9') {
			return false
		}
	}
	return true
}

func scopeDomain(s string) bool {
	return s != "" && s[0] >= 'A' && s[0] <= 'Z' && scopeAlnum(s)
}

func scopeMethod(s string) bool {
	return s != "" && s[0] >= 'a' && s[0] <= 'z' && scopeAlnum(s)
}

func parseCommandScope(raw []byte) (commandScope, error) {
	var c sliccbrowsers.CatalogWithCommandScope
	if err := json.Unmarshal(raw, &c); err != nil {
		return commandScope{}, err
	}
	if c.CommandScope == nil || len(c.CommandScope.NeverForward) == 0 {
		return commandScope{}, errors.New("slicc-browsers' catalog has no commandScope.neverForward list")
	}
	s := commandScope{methods: map[string]bool{}, domains: map[string]bool{}}
	for _, p := range c.CommandScope.NeverForward {
		d, m, ok := strings.Cut(p, ".")
		switch {
		case ok && scopeDomain(d) && m == "*":
			s.domains[d] = true
		case ok && scopeDomain(d) && scopeMethod(m):
			s.methods[p] = true
		default:
			return commandScope{}, errors.New("slicc-browsers' catalog has an invalid commandScope.neverForward entry")
		}
	}
	return s, nil
}

func (s commandScope) refuses(method string) bool {
	if s.methods[method] {
		return true
	}
	d, _, ok := strings.Cut(method, ".")
	return ok && s.domains[d]
}

const ScopeAdmitted = "Emulation.getScreenInfos"

func NeverForward(method string) bool {
	return method != ScopeAdmitted && neverForward.refuses(method)
}
