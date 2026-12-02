package cdp

import (
	"net/netip"
	"strings"

	"github.com/ai-ecoverse/slicc-cli/internal/protect"
)

func (g *guard) auditIssueEvent(m *message, data []byte) browserVerdict {
	return g.withParams(m, data, func(p map[string]any) (bool, bool, [][]byte) {
		issue, _ := p["issue"].(map[string]any)
		return !g.issueNamesLocked(m.SessionID, "", issue["details"], 0), false, nil
	})
}

func cookieIssueKnown(c map[string]any) bool {
	cookie, _ := c["cookie"].(map[string]any)
	d, _ := cookie["domain"].(string)
	req, _ := c["request"].(map[string]any)
	u, _ := req["url"].(string)
	cu, _ := c["cookieUrl"].(string)
	return d != "" || u != "" || cu != ""
}

func (g *guard) issueNamesLocked(session, key string, v any, depth int) bool {
	if depth > maxScanDepth {
		return true
	}
	switch t := v.(type) {
	case map[string]any:
		if c, ok := t["cookieIssueDetails"].(map[string]any); ok && !cookieIssueKnown(c) {
			return true
		}
		for k, val := range t {
			if g.issueNamesLocked(session, k, val, depth+1) {
				return true
			}
		}
	case []any:
		for _, val := range t {
			if g.issueNamesLocked(session, key, val, depth+1) {
				return true
			}
		}
	case string:
		return g.issueStringLocked(session, key, t)
	}
	return false
}

func cookieAttributeText(s string) string {
	return strings.Trim(s, " \t")
}

func cookieLinePartitioned(line string) bool {
	for _, attr := range strings.Split(line, ";")[1:] {
		name, _, _ := strings.Cut(attr, "=")
		if strings.EqualFold(cookieAttributeText(name), "partitioned") {
			return true
		}
	}
	return false
}

type lineDomains struct {
	explicit []string
	hostOnly bool
}

func cookieLineDomains(line string) (lineDomains, bool) {
	var domains lineDomains
	for i := range len(line) {
		if c := line[i]; c < 0x20 && c != '\t' || c == 0x7f {
			return lineDomains{}, false
		}
	}
	for _, attr := range strings.Split(line, ";")[1:] {
		name, v, _ := strings.Cut(attr, "=")
		if !strings.EqualFold(cookieAttributeText(name), "domain") {
			continue
		}
		v = cookieAttributeText(v)
		if len(v) >= 2 && v[0] == '"' && v[len(v)-1] == '"' {
			v = cookieAttributeText(v[1 : len(v)-1])
		}
		if v == "" {
			domains.hostOnly = true
			continue
		}
		d, ok := cookieHost(v)
		if !ok {
			return lineDomains{}, false
		}
		domains.explicit = append(domains.explicit, d)
	}
	domains.hostOnly = domains.hostOnly || len(domains.explicit) == 0
	return domains, true
}

func cookieHost(d string) (string, bool) {
	h := strings.TrimSuffix(strings.TrimPrefix(d, "."), ".")
	if strings.Contains(h, ":") {
		ip, err := netip.ParseAddr(strings.TrimSuffix(strings.TrimPrefix(h, "["), "]"))
		if err != nil || !ip.Is6() || ip.Zone() != "" || strings.HasPrefix(h, "[") != strings.HasSuffix(h, "]") {
			return "", false
		}
		return protect.Hostname("[" + ip.String() + "]")
	}
	if len(h) > 253 {
		return "", false
	}
	for label := range strings.SplitSeq(h, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return "", false
		}
		for i := range len(label) {
			c := label[i]
			if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' {
				continue
			}
			return "", false
		}
	}
	return protect.Hostname(h)
}

func cookieLineAmbiguous(line string) bool {
	_, ok := cookieLineDomains(line)
	return !ok
}

func filterStrings(v any, drop func(string) bool) any {
	list, ok := v.([]any)
	if !ok {
		return v
	}
	kept := make([]any, 0, len(list))
	for _, item := range list {
		if s, ok := item.(string); ok && drop(s) {
			continue
		}
		kept = append(kept, item)
	}
	return kept
}

func (g *guard) filterTrustTokens(v any) any {
	list, ok := v.([]any)
	if !ok {
		return v
	}
	kept := make([]any, 0, len(list))
	for _, item := range list {
		e, _ := item.(map[string]any)
		if o, _ := e["issuerOrigin"].(string); g.o.Loaded(o) {
			continue
		}
		kept = append(kept, item)
	}
	return kept
}

var storageDomains = []string{"Storage.", "IndexedDB.", "CacheStorage.", "DOMStorage.", "FileSystem."}

var storageExempt = map[string]bool{
	"Storage.getCookies":                                 true,
	"Storage.setCookies":                                 true,
	"Storage.clearCookies":                               true,
	"Storage.getTrustTokens":                             true,
	"Storage.getAffectedUrlsForThirdPartyCookieMetadata": true,
	"Storage.getStorageKeyForFrame":                      true,
}

func storageMethod(method string) bool {
	for _, d := range storageDomains {
		if strings.HasPrefix(method, d) {
			return !storageExempt[method]
		}
	}
	return false
}

func tooDeep(v any, depth int) bool {
	if depth > maxScanDepth {
		return true
	}
	switch t := v.(type) {
	case map[string]any:
		for k, val := range t {
			if !skipKeys[k] && tooDeep(val, depth+1) {
				return true
			}
		}
	case []any:
		for _, val := range t {
			if tooDeep(val, depth+1) {
				return true
			}
		}
	}
	return false
}

func storageDepthRule(c *command) string {
	if storageMethod(c.method) && tooDeep(c.params, 0) {
		return refusedDeep
	}
	return ""
}

func (g *guard) sevenCookieLine(line string) bool {
	domains, ok := cookieLineDomains(line)
	if !ok {
		return false
	}
	for _, d := range domains.explicit {
		if g.o.CookieDomain(d) {
			return true
		}
	}
	return false
}

func (g *guard) issueStringLocked(session, key, s string) bool {
	k := strings.ToLower(key)
	switch {
	case k == "rawcookieline":
		return g.sevenCookieLine(s) || cookieLineAmbiguous(s)
	case k == "domain":
		return g.o.CookieDomain(s)
	case k == "requestid":
		return g.requestMarkedLocked(session, s)
	case strings.HasSuffix(k, "url") || strings.HasSuffix(k, "urls") || strings.Contains(k, "origin") || strings.Contains(k, "site"):
		if g.o.Loaded(s) {
			return true
		}
		return strings.Contains(k, "site") && g.o.CookieDomain(protect.Host(s))
	}
	return false
}
