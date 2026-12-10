package protect

import "strings"

func startupParent(host string) string {
	p := host[strings.IndexByte(host, '.')+1:]
	if strings.Contains(p, ".") && strings.Trim(host, "0123456789.") != "" {
		return p
	}
	return host
}

func StartupSharedSite(host string) bool {
	h := strings.TrimSuffix(strings.ToLower(host), ".")
	if h == "" {
		return true
	}
	for _, z := range rules.Zones {
		if under(h, z.Domain) {
			return true
		}
	}
	for _, d := range rules.Domains {
		if under(h, d) {
			return true
		}
	}
	for _, x := range rules.Hosts {
		if under(h, startupParent(x)) {
			return true
		}
	}
	return false
}
