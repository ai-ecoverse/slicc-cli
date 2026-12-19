package protect

import (
	"fmt"
	"net"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	sliccbrowsers "github.com/ai-ecoverse/slicc-browsers"
	"github.com/ai-ecoverse/slicc-browsers/engine"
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

var surfaceReason = catalogReason(sliccbrowsers.Default().Refusals["surface.protected"], "protected")

func catalogReason(refusal, fallback string) string {
	if reason := strings.TrimPrefix(refusal, refusedPrefix); reason != "" && reason != refusal {
		return reason
	}
	return fallback
}

func SurfaceReason() string {
	return surfaceReason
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

func (o *Origins) URLVerdict(raw string) (protected, unparseable, extensionFrame bool) {
	p, protectedOK := o.decide(input{op: readOnlyOp, raw: raw})
	invalid, parseOK := o.decide(input{op: unparseableOp, raw: raw})
	ext, classified := o.decide(input{op: extensionOp, raw: raw})
	if !protectedOK || !parseOK || !classified {
		return true, true, false
	}
	return p, invalid, ext
}

func ExtensionScheme(raw string) bool {
	return (*Origins)(nil).ExtensionFrame(raw)
}

func (o *Origins) ExtensionFrame(raw string) bool {
	v, ok := o.decide(input{op: extensionOp, raw: raw})
	return ok && v
}

func (o *Origins) MaskExtensionFrame(raw string) bool {
	return o.refuses(input{op: extensionOp, raw: raw})
}

func (o *Origins) MaskOpaqueExtensionFrame(raw string) bool {
	candidate := raw
	for len(candidate) > 0 && candidate[0] <= ' ' {
		candidate = candidate[1:]
	}
	for _, scheme := range rules.ExtensionFrames.Schemes {
		if schemePrefix(candidate, scheme) {
			return o.MaskExtensionFrame(raw)
		}
	}
	return o.invalidExtras()
}

func schemePrefix(raw, scheme string) bool {
	i := 0
	for j := range len(raw) {
		c := raw[j]
		switch c {
		case '\t', '\r', '\n':
			continue
		case ':':
			return i == len(scheme)
		}
		if 'A' <= c && c <= 'Z' {
			c += 'a' - 'A'
		}
		if i == len(scheme) || c != scheme[i] {
			return false
		}
		i++
	}
	return false
}

type Origins struct {
	extra   []string
	hosts   []string
	engine  *engine.Engine
	check   sync.Once
	invalid bool
	memo    decisionMemo
}

func (o *Origins) classifier() *engine.Engine {
	if o == nil || o.engine == nil {
		return defaultClassifier()
	}
	o.check.Do(func() {
		for _, origin := range o.extra {
			if !acceptsExtra(o.engine, origin) {
				o.invalid = true
				_ = o.engine.Close()
				break
			}
		}
	})
	return o.engine
}

func acceptsExtra(e *engine.Engine, origin string) bool {
	c, err := e.URLClass(origin)
	if err != nil || !c.Protected || c.Origin == nil || *c.Origin != origin {
		return false
	}
	if c.Role != engine.Extra {
		base, err := defaultClassifier().URLClass(origin)
		if err != nil || !base.Protected || c.Role != base.Role {
			return false
		}
		if c.Role == engine.Extension {
			foreign, err := e.ExtensionFrame(origin)
			if err != nil || foreign {
				return false
			}
		}
	}
	protected, err := e.CookieDomain(Host(origin))
	return err == nil && protected
}

func (o *Origins) invalidExtras() bool {
	if o == nil || len(o.extra) == 0 {
		return false
	}
	o.classifier()
	return o.invalid
}

func (o *Origins) Ready() error { _, err := o.classifier().Info(); return err }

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
	if len(o.extra) > 0 {
		var err error
		o.engine, err = engine.NewChecked(engineConfig(o.extra))
		if err != nil {
			return nil, fmt.Errorf("protect: invalid extra origins: %w", err)
		}
		if o.invalidExtras() {
			return nil, fmt.Errorf("protect: engine did not recognize configured origin")
		}
		runtime.AddCleanup(o, func(e *engine.Engine) { _ = e.Close() }, o.engine)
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

var zoneMapping = idna.New(idna.MapForLookup(), idna.StrictDomainName(false), idna.Transitional(false))

func ZoneHost(host string) bool {
	h, _ := zoneMapping.ToASCII(percentDecoded(strings.TrimSpace(host)))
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

func percentDecoded(s string) string {
	b := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) {
			if v, err := strconv.ParseUint(s[i+1:i+3], 16, 8); err == nil {
				b = append(b, byte(v))
				i += 2
				continue
			}
		}
		b = append(b, s[i])
	}
	return string(b)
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

func unwrap(u *whatwg.Url) *whatwg.Url {
	for i := 0; u != nil && i < maxUnwrap && slices.Contains(rules.InnerSchemes, scheme(u)); i++ {
		u = parse(strings.TrimPrefix(u.Href(false), u.Protocol()))
	}
	return u
}

func (o *Origins) URL(raw string) bool {
	return o.refuses(input{op: readOnlyOp, raw: raw})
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
	if o.invalidExtras() {
		return true
	}
	u := unwrap(parse(raw))
	if u == nil {
		return false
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
	if o.invalidExtras() {
		return true
	}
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
	if o.invalidExtras() {
		return true
	}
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

func (o *Origins) SheetOrigin(raw string) bool {
	v, ok := o.decide(input{op: sheetOriginOp, raw: raw})
	return ok && v
}

func (o *Origins) Loaded(raw string) bool {
	return o.refuses(input{op: loadedOp, raw: raw})
}

func Unparseable(raw string) bool {
	return (*Origins)(nil).refuses(input{op: unparseableOp, raw: raw})
}

func Unverified(raw string) bool {
	if Unparseable(raw) {
		return true
	}
	zone, _ := (*Origins)(nil).decide(input{op: sheetOriginOp, raw: raw})
	return zone && unwrap(parse(raw)) == nil
}

func Parses(raw string) bool {
	return raw != "" && raw != "null" && raw != "://" && !Unverified(raw)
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
	return rules.ErrorPage.Target == "ownOrigin" && rules.ErrorPage.URL != "" && ev.DocumentURL == rules.ErrorPage.URL &&
		ev.UnreachableURL == raw && !ev.Navigating && !Unparseable(raw)
}

func (o *Origins) target(raw, typ string, previous bool, opener Opener, ev Evidence) bool {
	return o.refuses(input{op: targetOp, raw: raw, typ: typ, previous: previous, opener: opener, ev: ev})
}

func (o *Origins) Target(raw string, previous bool, opener Opener) bool {
	return o.target(raw, "", previous, opener, Evidence{})
}

func (o *Origins) HostOnlyCookie(host string) bool {
	return host != "" && (o.URL("https://"+host+"/") || o != nil && slices.Contains(o.hosts, host))
}

func (o *Origins) CookieDomain(domain string) bool {
	return o.refuses(input{op: cookieOp, raw: domain})
}

func (o *Origins) StorageKey(key string) bool {
	return o.refuses(input{op: storageOp, raw: key})
}

func (o *Origins) Site(site string) bool {
	return site != "" && (o.URL(site) || o.CookieDomain(Host(site)))
}

func (o *Origins) DocumentPatterns() []string {
	if o.invalidExtras() {
		return []string{"*"}
	}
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
