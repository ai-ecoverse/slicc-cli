package protect

import (
	"fmt"
	"net"
	"os"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	sliccbrowsers "github.com/ai-ecoverse/slicc-browsers"
	whatwg "github.com/nationallibraryofnorway/whatwg-url/url"
	"golang.org/x/net/idna"
)

type Opener int

const (
	NoOpener Opener = iota
	OpenerProtected
	OpenerUnprotected
	OpenerUnknown
)

const maxUnwrap = 8

var (
	rules = sliccbrowsers.Default().ProtectedOrigins
	seven = sliccbrowsers.Default().Seven
)

const (
	refusedPrefix      = "slicc: refused: "
	builtinUnparseable = refusedPrefix + "slicc can't parse this URL, so it could be a protected page"
)

var unparseableRefusal = failClosed(rules.Unparseable, rules.UnparseableRefusal, warnStderr)

func warnStderr(msg string) {
	fmt.Fprintln(os.Stderr, "slicc: "+msg)
}

func failClosed(rule, refusal string, warn func(string)) string {
	if rule == "protected" && strings.HasPrefix(refusal, refusedPrefix) && len(refusal) > len(refusedPrefix) {
		return refusal
	}
	warn(fmt.Sprintf("slicc-browsers' catalog has unparseable %q with refusal %q; slicc still treats URLs it can't parse as protected", rule, refusal))
	return builtinUnparseable
}

func Refusal() string {
	return rules.Refusal
}

func UnparseableRefusal() string {
	return unparseableRefusal
}

func ShownRefusal() string {
	return rules.ExtensionFrames.ShownRefusal
}

func PresentRefusal() string {
	return rules.ExtensionFrames.PresentRefusal
}

func ShownReason() string {
	return strings.TrimPrefix(ShownRefusal(), refusedPrefix)
}

func PresentReason() string {
	return strings.TrimPrefix(PresentRefusal(), refusedPrefix)
}

func ExtensionShownMethod(method string) bool {
	return slices.Contains(rules.ExtensionFrames.WhenShown, method)
}

func ExtensionPresentMethod(method string) bool {
	return slices.Contains(rules.ExtensionFrames.WhilePresent, method)
}

func ExtensionScheme(raw string) bool {
	u := parse(raw)
	return u != nil && slices.Contains(rules.ExtensionFrames.Schemes, scheme(u))
}

func (o *Origins) ExtensionFrame(raw string) bool {
	u := parse(raw)
	if u == nil || !slices.Contains(rules.ExtensionFrames.Schemes, scheme(u)) {
		return false
	}
	origin := originOf(u)
	return origin == "" || o == nil || !slices.Contains(o.extra, origin)
}

type Origins struct {
	extra []string
	hosts []string
}

func New(extra []string) (*Origins, error) {
	o := &Origins{}
	for _, e := range extra {
		u := parse(e)
		origin := originOf(u)
		if origin == "" {
			return nil, fmt.Errorf("protect: %q is not an origin", e)
		}
		if !slices.Contains(o.extra, origin) {
			o.extra = append(o.extra, origin)
		}
		if h := hostOf(u); !slices.Contains(o.hosts, h) {
			o.hosts = append(o.hosts, h)
		}
	}
	return o, nil
}

func MustNew(extra []string) *Origins {
	o, err := New(extra)
	if err != nil {
		panic(err)
	}
	return o
}

func (o *Origins) Extra() []string {
	if o == nil {
		return nil
	}
	return slices.Clone(o.extra)
}

const notEqualRunes = "\u2260\u226e\u226f"

var (
	parser      = whatwg.NewParser()
	hostBase, _ = parser.Parse("http://host.invalid/")
	idnaProfile = idna.New(
		idna.MapForLookup(),
		idna.BidiRule(),
		idna.VerifyDNSLength(false),
		idna.StrictDomainName(true),
		idna.ValidateLabels(true),
		idna.CheckHyphens(false),
		idna.CheckJoiners(true),
		idna.Transitional(false),
	)
)

func parseWith(raw string, hostname bool) *whatwg.Url {
	if !utf8.ValidString(raw) {
		raw = string([]rune(raw))
	}
	var u *whatwg.Url
	var err error
	if hostname {
		u, err = parser.(whatwg.BasicParsing).BasicParse(raw, nil, hostBase.Clone(), whatwg.StateHostname)
	} else {
		u, err = parser.Parse(raw)
	}
	if err != nil || u == nil || !strictHost(raw, u) {
		return nil
	}
	return u
}

func strictHost(raw string, u *whatwg.Url) bool {
	if !u.IsSpecialScheme() || u.IsIPv4() || u.IsIPv6() {
		return true
	}
	host := u.Hostname()
	ace := false
	for label := range strings.SplitSeq(host, ".") {
		ace = ace || strings.HasPrefix(label, "xn--")
	}
	if !ace {
		return true
	}
	if _, err := idnaProfile.ToASCII(host); err != nil {
		return false
	}
	decoded, err := idna.Punycode.ToUnicode(host)
	if err != nil || !hostRunes(decoded) {
		return false
	}
	return !strings.ContainsAny(decoded, notEqualRunes) || asciiOrNotEqual(raw)
}

func hostRunes(decoded string) bool {
	for _, r := range decoded {
		if r >= utf8.RuneSelf && (noncharacter(r) || !unicode.Is(unicode15, r)) {
			return false
		}
	}
	return true
}

func noncharacter(r rune) bool {
	return r >= 0xFDD0 && r <= 0xFDEF || r&0xFFFE == 0xFFFE
}

func asciiOrNotEqual(raw string) bool {
	if strings.Contains(strings.ToLower(raw), "xn--") {
		return false
	}
	for _, r := range raw {
		if r >= utf8.RuneSelf && !strings.ContainsRune(notEqualRunes, r) {
			return false
		}
	}
	return true
}

func parse(raw string) *whatwg.Url {
	return parseWith(raw, false)
}

func Hostname(host string) (string, bool) {
	u := parseWith(host, true)
	if u == nil {
		return "", false
	}
	return u.Hostname(), true
}

func scheme(u *whatwg.Url) string {
	return strings.ToLower(u.Scheme())
}

func hostOf(u *whatwg.Url) string {
	return strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
}

func originOf(u *whatwg.Url) string {
	if u == nil || u.Host() == "" {
		return ""
	}
	origin := scheme(u) + "://" + hostOf(u)
	if p := u.Port(); p != "" {
		origin += ":" + p
	}
	return origin
}

func under(host, domain string) bool {
	return host == domain || strings.HasSuffix(host, "."+domain)
}

func ZoneHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	h = strings.Map(func(r rune) rune {
		switch r {
		case '\u3002', '\uff0e', '\uff61':
			return '.'
		default:
			return r
		}
	}, h)
	for strings.HasSuffix(h, ".") {
		h = strings.TrimSuffix(h, ".")
	}
	if h == "" {
		return false
	}
	if slices.Contains(rules.Hosts, h) {
		return true
	}
	for _, d := range rules.Domains {
		if under(h, d) {
			return true
		}
	}
	for _, z := range rules.Zones {
		if under(h, z.Domain) {
			return true
		}
	}
	return false
}

func catalogHost(h string) bool {
	if slices.Contains(rules.Hosts, h) || slices.ContainsFunc(rules.Domains, func(d string) bool { return under(h, d) }) {
		return true
	}
	return slices.ContainsFunc(rules.Zones, func(z sliccbrowsers.ProtectedZone) bool { return zoneLabel(h, z) })
}

func zoneLabel(h string, z sliccbrowsers.ProtectedZone) bool {
	label, ok := strings.CutSuffix(h, "."+z.Domain)
	return ok && !strings.Contains(label, ".") && !slices.Contains(z.UnprotectedLabels, label)
}

func zoneAncestor(h string) bool {
	return slices.ContainsFunc(rules.Zones, func(z sliccbrowsers.ProtectedZone) bool { return under(z.Domain, h) })
}

func unwrap(u *whatwg.Url) *whatwg.Url {
	for i := 0; u != nil && i < maxUnwrap && slices.Contains(rules.InnerSchemes, scheme(u)); i++ {
		u = parse(strings.TrimPrefix(u.Href(false), u.Protocol()))
	}
	return u
}

func alias(u *whatwg.Url) *whatwg.Url {
	if u == nil || scheme(u) != "about" || rules.AboutScheme == "" {
		return u
	}
	if slices.Contains(rules.Inheriting, "about:"+strings.ToLower(u.Pathname())) {
		return u
	}
	if a := parse(rules.AboutScheme + "://" + u.Pathname() + u.Search() + u.Hash()); a != nil {
		return a
	}
	return u
}

func (o *Origins) URL(raw string) bool {
	u := alias(unwrap(parse(raw)))
	if u == nil {
		return false
	}
	s := scheme(u)
	if slices.Contains(rules.AnySchemes, s) {
		return true
	}
	if slices.Contains(rules.ProtectedSchemes, s) {
		return !slices.Contains(rules.SchemeExceptions, s+"://"+hostOf(u))
	}
	if slices.Contains(rules.Schemes, s) {
		if catalogHost(hostOf(u)) {
			return true
		}
	}
	origin := originOf(u)
	return origin != "" && o != nil && slices.Contains(o.extra, origin)
}

func vaultHost(host string) bool {
	return (host == "vault.sliccy.ai" || strings.HasPrefix(host, "vault-") && strings.HasSuffix(host, ".sliccy.ai")) && catalogHost(host)
}

func catalogSeven(u *whatwg.Url) bool {
	if u == nil || scheme(u) != seven.OriginScheme || u.Port() != "" {
		return false
	}
	label, ok := strings.CutSuffix(hostOf(u), ".sliccy.ai")
	if !ok || label == "" || strings.Contains(label, ".") {
		return false
	}
	return seven.IsSevenLabel(label)
}

func (o *Origins) sevenOrExtra(u *whatwg.Url) bool {
	if catalogSeven(u) {
		return true
	}
	origin := originOf(u)
	return origin != "" && o != nil && slices.Contains(o.extra, origin)
}

func (o *Origins) Kept(raw string) bool {
	u := unwrap(parse(raw))
	if u == nil {
		return o.URL(raw)
	}
	if s := scheme(u); s != "http" && s != "https" {
		return false
	}
	if vaultHost(hostOf(u)) {
		return true
	}
	path := u.Pathname()
	if !strings.HasPrefix(path, "/os/") || path == "/os/callback.html" {
		return false
	}
	return o.sevenOrExtra(u)
}

func (o *Origins) SevenOrVaultHost(raw string) bool {
	u := unwrap(parse(raw))
	if u == nil {
		return false
	}
	if s := scheme(u); s != "http" && s != "https" {
		return false
	}
	return vaultHost(hostOf(u)) || o.sevenOrExtra(u)
}

func (o *Origins) KeptInherited(url, origin string) bool {
	if o.Kept(origin) {
		return true
	}
	return (Inheriting(url) || opaqueDocument(url) || nonHTTPDocument(url)) && o.SevenOrVaultHost(origin)
}

func opaqueDocument(raw string) bool {
	u := parse(raw)
	return u != nil && scheme(u) == "about" && slices.Contains(rules.Inheriting, "about:"+strings.ToLower(u.Pathname()))
}

func nonHTTPDocument(raw string) bool {
	u := parse(raw)
	if u == nil {
		return raw != ""
	}
	s := scheme(u)
	return s != "http" && s != "https"
}

func (o *Origins) MayNameHost(raw string) bool {
	for i := range len(raw) {
		if raw[i] >= 0x80 || raw[i] == '%' {
			return true
		}
	}
	raw = strings.ToLower(raw)
	mentions := func(host string) bool { return strings.Contains(raw, host) }
	if slices.ContainsFunc(rules.Zones, func(z sliccbrowsers.ProtectedZone) bool { return mentions(z.Domain) }) {
		return true
	}
	return slices.ContainsFunc(rules.Domains, mentions) || slices.ContainsFunc(rules.Hosts, mentions) || o != nil && slices.ContainsFunc(o.hosts, mentions)
}

func (o *Origins) Loaded(raw string) bool {
	return o.URL(raw) || Unparseable(raw)
}

func Unparseable(raw string) bool {
	return raw != "" && raw != "null" && raw != "://" && !Parses(raw)
}

func Parses(raw string) bool {
	u := parse(raw)
	for i := 0; u != nil && i < maxUnwrap && slices.Contains(rules.InnerSchemes, scheme(u)); i++ {
		u = parse(strings.TrimPrefix(u.Href(false), u.Protocol()))
	}
	return u != nil && !slices.Contains(rules.InnerSchemes, scheme(u))
}

func Inheriting(raw string) bool {
	if raw == "" {
		return true
	}
	u := parse(raw)
	return u != nil && scheme(u) == "about" && slices.Contains(rules.Inheriting, "about:"+strings.ToLower(u.Pathname()))
}

func HiddenType(typ string) bool {
	return typ != "" && slices.Contains(rules.TargetTypes, typ)
}

type Evidence struct {
	DocumentURL    string
	UnreachableURL string
	Navigating     bool
	ContextOrigin  string
}

func ErrorPage(raw string, ev Evidence) bool {
	return rules.ErrorPage.Target == "previous" && rules.ErrorPage.URL != "" && ev.DocumentURL == rules.ErrorPage.URL &&
		ev.UnreachableURL == raw && !ev.Navigating && !Unparseable(raw)
}

func (o *Origins) Target(raw string, previous bool, opener Opener) bool {
	if Inheriting(raw) {
		return previous || opener == OpenerProtected || opener == OpenerUnknown
	}
	return o.Loaded(raw)
}

func (o *Origins) CookieDomain(domain string) bool {
	d := strings.TrimSuffix(strings.TrimPrefix(strings.ToLower(domain), "."), ".")
	if d == "" {
		return false
	}
	if catalogHost(d) || zoneAncestor(d) {
		return true
	}
	for _, x := range rules.Domains {
		if under(d, x) || under(x, d) {
			return true
		}
	}
	for _, h := range rules.Hosts {
		if under(h, d) {
			return true
		}
	}
	if o == nil {
		return false
	}
	for _, h := range o.hosts {
		if under(h, d) {
			return true
		}
	}
	return false
}

func (o *Origins) StorageKey(key string) bool {
	parts := strings.Split(key, "^")
	if o.URL(parts[0]) {
		return true
	}
	for _, p := range parts[1:] {
		if site, ok := strings.CutPrefix(p, "0"); ok && (o.URL(site) || zoneSite(site)) {
			return true
		}
	}
	return false
}

func zoneSite(site string) bool {
	u := parse(site)
	return u != nil && slices.Contains(rules.Schemes, scheme(u)) && zoneAncestor(hostOf(u))
}

func (o *Origins) DocumentPatterns() []string {
	var out []string
	add := func(prefix, host, port string) {
		hosts := []string{host}
		if net.ParseIP(strings.Trim(host, "[]")) == nil {
			hosts = append(hosts, host+".")
		}
		for _, h := range hosts {
			p := prefix + h + port + "/*"
			if !slices.Contains(out, p) {
				out = append(out, p)
			}
		}
	}
	for _, d := range rules.Domains {
		add("*://*", d, "")
		add("*://*", d, ":*")
	}
	for _, z := range rules.Zones {
		add("*://*", z.Domain, "")
		add("*://*", z.Domain, ":*")
	}
	for _, h := range rules.Hosts {
		if slices.ContainsFunc(rules.Domains, func(d string) bool { return under(h, d) }) {
			continue
		}
		if slices.ContainsFunc(rules.Zones, func(z sliccbrowsers.ProtectedZone) bool { return under(h, z.Domain) }) {
			continue
		}
		add("*://*", h, "")
		add("*://*", h, ":*")
	}
	if o == nil {
		return out
	}
	for _, e := range o.extra {
		u := parse(e)
		port := ""
		if p := u.Port(); p != "" {
			port = ":" + p
		}
		add(scheme(u)+"://*", hostOf(u), port)
	}
	return out
}

func Canonical(raw string) (string, bool) {
	u := parse(raw)
	if u == nil {
		return "", false
	}
	return u.Href(true), true
}

func Redact(raw string) string {
	if raw == "" {
		return ""
	}
	if Inheriting(raw) {
		return "about:" + strings.ToLower(parse(raw).Pathname())
	}
	u := unwrap(parse(raw))
	if u == nil {
		return ""
	}
	if slices.Contains(rules.ExtensionFrames.Schemes, scheme(u)) && extensionIDHost(hostOf(u)) {
		return "about:blank"
	}
	if origin := originOf(u); origin != "" {
		return origin
	}
	return scheme(u) + ":"
}

func extensionIDHost(host string) bool {
	if host == "" {
		return false
	}
	for i := range len(host) {
		c := host[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') {
			return false
		}
	}
	return true
}

func Scheme(raw string) string {
	u := parse(raw)
	if u == nil {
		return ""
	}
	return scheme(u)
}

func Host(raw string) string {
	u := unwrap(parse(raw))
	if u == nil {
		return ""
	}
	return hostOf(u)
}
