package framebuster

import (
	"encoding/json"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/publicsuffix"
)

const (
	crossSite = iota
	laxSite
	strictSite
)

const (
	maxCookieBytes    = 4096
	maxAttributeBytes = 1024
	maxCookiePairs    = 16
	maxCookieAge      = 400 * 24 * time.Hour
)

type Cookie struct {
	Name         string          `json:"name"`
	Value        string          `json:"value"`
	Domain       string          `json:"domain"`
	Path         string          `json:"path"`
	SameSite     string          `json:"sameSite"`
	PartitionKey json.RawMessage `json:"partitionKey"`
	Opaque       bool            `json:"partitionKeyOpaque"`
}

type SetCookie struct {
	Name     string
	Value    string
	Domain   string
	Path     string
	SameSite string
	Priority string
	Secure   bool
	HTTPOnly bool
	Expires  float64
	Expired  bool
}

func Site(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return ""
	}
	scheme := strings.ToLower(u.Scheme)
	switch scheme {
	case "ws":
		scheme = "http"
	case "wss":
		scheme = "https"
	}
	if scheme != "http" && scheme != "https" {
		return ""
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if host == "" {
		return ""
	}
	if net.ParseIP(host) == nil && strings.Contains(host, ".") {
		if d, err := publicsuffix.EffectiveTLDPlusOne(host); err == nil {
			host = d
		}
	}
	return scheme + "://" + host
}

func SameSite(a, b string) bool {
	s := Site(a)
	return s != "" && s == Site(b)
}

func Includes(c Cookie, level int) bool {
	switch strings.ToLower(c.SameSite) {
	case "none":
		return true
	case "strict":
		return level >= strictSite
	}
	return level >= laxSite
}

func Partitioned(c Cookie) bool {
	return c.Opaque || len(c.PartitionKey) > 0 && string(c.PartitionKey) != "null"
}

func crossPartition(c Cookie) bool {
	var key struct {
		Cross bool `json:"hasCrossSiteAncestor"`
	}
	return !c.Opaque && strings.EqualFold(c.SameSite, "none") && json.Unmarshal(c.PartitionKey, &key) == nil && key.Cross
}

func pair(name, value string) string {
	if name == "" {
		return value
	}
	return name + "=" + value
}

func Line(cookies []Cookie, level int, native string) (string, bool) {
	sent := map[string]bool{}
	var nativePairs []string
	for _, p := range strings.Split(native, ";") {
		if p = strings.TrimSpace(p); p != "" {
			nativePairs = append(nativePairs, p)
			sent[p] = true
		}
	}
	kept := make([]Cookie, 0, len(cookies))
	for _, c := range cookies {
		if Partitioned(c) {
			if !sent[pair(c.Name, c.Value)] && !crossPartition(c) {
				continue
			}
		} else if !Includes(c, level) {
			continue
		}
		kept = append(kept, c)
	}
	slices.SortStableFunc(kept, func(a, b Cookie) int {
		if d := len(b.Path) - len(a.Path); d != 0 {
			return d
		}
		if d := strings.Compare(a.Name, b.Name); d != 0 {
			return d
		}
		return strings.Compare(a.Domain, b.Domain)
	})
	var out []string
	have := map[string]bool{}
	added := false
	for _, c := range kept {
		p := pair(c.Name, c.Value)
		if have[p] {
			continue
		}
		have[p] = true
		out = append(out, p)
		if !sent[p] {
			added = true
		}
	}
	for _, p := range nativePairs {
		if !have[p] {
			have[p] = true
			out = append(out, p)
		}
	}
	return strings.Join(out, "; "), added
}

func ctl(s string) bool {
	for i := 0; i < len(s); i++ {
		if c := s[i]; c < 0x20 && c != '\t' || c == 0x7f {
			return true
		}
	}
	return false
}

func ascii(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

func defaultPath(p string) string {
	if p == "" || p[0] != '/' {
		return "/"
	}
	i := strings.LastIndexByte(p, '/')
	if i == 0 {
		return "/"
	}
	return p[:i]
}

var cookieDates = []string{
	"Mon, 02 Jan 2006 15:04:05 MST",
	"Mon, 02-Jan-2006 15:04:05 MST",
	"Mon, 2 Jan 2006 15:04:05 MST",
	"Mon, 2-Jan-2006 15:04:05 MST",
	"Mon Jan _2 15:04:05 2006",
}

func cookieDate(v string) (time.Time, bool) {
	for _, layout := range cookieDates {
		t, err := time.ParseInLocation(layout, v, time.UTC)
		if err == nil && t.Year() >= 1601 {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

func maxAge(v string) (int64, bool) {
	if v == "" || v[0] != '-' && (v[0] < '0' || v[0] > '9') {
		return 0, false
	}
	digits := strings.TrimPrefix(v, "-")
	if digits == "" || strings.Trim(digits, "0123456789") != "" {
		return 0, false
	}
	if v[0] == '-' {
		return -1, true
	}
	n, err := strconv.ParseInt(digits, 10, 64)
	if err != nil {
		n = int64(maxCookieAge / time.Second)
	}
	return n, true
}

type attributes struct {
	domain, path, expires string
	hasDomain, hasPath    bool
	hasExpires, hasAge    bool
	partitioned           bool
	age                   int64
}

func sameSiteValue(v string) string {
	switch strings.ToLower(v) {
	case "strict":
		return "Strict"
	case "lax":
		return "Lax"
	case "none":
		return "None"
	}
	return ""
}

func priorityValue(v string) string {
	switch strings.ToLower(v) {
	case "low":
		return "Low"
	case "medium":
		return "Medium"
	case "high":
		return "High"
	}
	return ""
}

func (c *SetCookie) attribute(a *attributes, k, v string) {
	switch k {
	case "expires":
		a.expires, a.hasExpires = v, true
	case "max-age":
		if n, ok := maxAge(v); ok {
			a.age, a.hasAge = n, true
		}
	case "domain":
		a.domain, a.hasDomain = v, true
	case "path":
		a.path, a.hasPath = v, true
	case "secure":
		c.Secure = true
	case "httponly":
		c.HTTPOnly = true
	case "samesite":
		c.SameSite = sameSiteValue(v)
	case "partitioned":
		a.partitioned = true
	case "priority":
		if p := priorityValue(v); p != "" {
			c.Priority = p
		}
	}
}

func cookieDomain(host, domain string) (string, bool) {
	d := strings.ToLower(strings.TrimPrefix(domain, "."))
	if d == "" {
		return host, true
	}
	if !ascii(d) || strings.HasSuffix(d, ".") {
		return "", false
	}
	if net.ParseIP(host) != nil {
		return host, d == host
	}
	if host != d && !strings.HasSuffix(host, "."+d) {
		return "", false
	}
	if suffix, _ := publicsuffix.PublicSuffix(d); suffix == d {
		return host, d == host
	}
	return "." + d, true
}

func (c SetCookie) prefixed(a attributes) bool {
	name := strings.ToLower(c.Name)
	host := !a.hasDomain && a.hasPath && c.Path == "/"
	switch {
	case strings.HasPrefix(name, "__host-http-"):
		return c.Secure && c.HTTPOnly && host
	case strings.HasPrefix(name, "__host-"):
		return c.Secure && host
	case strings.HasPrefix(name, "__http-"):
		return c.Secure && c.HTTPOnly
	case strings.HasPrefix(name, "__secure-"):
		return c.Secure
	}
	return true
}

func (c *SetCookie) expiry(a attributes, now, server time.Time) bool {
	switch {
	case a.hasAge:
		if a.age <= 0 {
			c.Expired = true
		} else {
			c.Expires = float64(now.Add(time.Duration(min(a.age, int64(maxCookieAge/time.Second))) * time.Second).Unix())
		}
	case a.hasExpires:
		t, ok := cookieDate(a.expires)
		if !ok {
			return false
		}
		if !server.IsZero() {
			t = now.Add(t.Sub(server))
		}
		if !t.After(now) {
			c.Expired = true
		} else {
			c.Expires = float64(min(t.Unix(), now.Add(maxCookieAge).Unix()))
		}
	}
	return true
}

func ParseSetCookie(line string, request *url.URL, now, server time.Time) (SetCookie, bool) {
	var c SetCookie
	if request == nil || !strings.EqualFold(request.Scheme, "https") || ctl(line) {
		return c, false
	}
	host := strings.ToLower(request.Hostname())
	parts := strings.Split(line, ";")
	if host == "" || !ascii(host) || strings.HasSuffix(host, ".") || len(parts) > maxCookiePairs {
		return c, false
	}
	name, value, found := strings.Cut(parts[0], "=")
	c.Name, c.Value = strings.Trim(name, " \t"), strings.Trim(value, " \t")
	if !found || c.Name == "" || len(c.Name)+len(c.Value) > maxCookieBytes {
		return c, false
	}
	var a attributes
	for _, av := range parts[1:] {
		k, v, _ := strings.Cut(av, "=")
		k, v = strings.ToLower(strings.Trim(k, " \t")), strings.Trim(v, " \t")
		if len(v) > maxAttributeBytes {
			return c, false
		}
		c.attribute(&a, k, v)
	}
	domain, ok := cookieDomain(host, a.domain)
	if a.partitioned || !ok {
		return c, false
	}
	c.Domain = domain
	c.Path = a.path
	if !a.hasPath || a.path == "" || a.path[0] != '/' {
		c.Path = defaultPath(request.EscapedPath())
	}
	if !c.prefixed(a) || c.SameSite == "None" && !c.Secure || !c.expiry(a, now, server) {
		return c, false
	}
	return c, true
}

func (c SetCookie) Params(port int) map[string]any {
	p := map[string]any{
		"name":         c.Name,
		"value":        c.Value,
		"domain":       c.Domain,
		"path":         c.Path,
		"secure":       c.Secure,
		"httpOnly":     c.HTTPOnly,
		"sourceScheme": "Secure",
		"sourcePort":   port,
	}
	if c.SameSite != "" {
		p["sameSite"] = c.SameSite
	}
	if c.Priority != "" {
		p["priority"] = c.Priority
	}
	switch {
	case c.Expired:
		p["expires"] = 1
	case c.Expires > 0:
		p["expires"] = c.Expires
	}
	return p
}
