package protect

import (
	"bufio"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	browsers "github.com/ai-ecoverse/slicc-browsers"
	"github.com/ai-ecoverse/slicc-browsers/engine"
	legacy "github.com/ai-ecoverse/slicc-cli/test/integration/testdata/legacyprotect"
	"github.com/tetratelabs/wazero"
)

const fixtures = "../../test/integration/testdata/"

type parserDelta struct {
	class  string
	role   engine.Role
	origin string
}

func fixtureLines(t *testing.T, file string, visit func([]string)) {
	t.Helper()
	f, err := os.Open(fixtures + file)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	s := bufio.NewScanner(f)
	s.Buffer(make([]byte, 4096), 1<<24)
	for s.Scan() {
		visit(strings.Split(s.Text(), "\t"))
	}
	if err := s.Err(); err != nil {
		t.Fatal(err)
	}
}

func fixtureURL(t *testing.T, parts []string) string {
	t.Helper()
	raw, err := strconv.Unquote(parts[1])
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func approvedDeltas(t *testing.T) map[string]parserDelta {
	t.Helper()
	deltas := map[string]parserDelta{}
	fixtureLines(t, "protectengine/parser-deltas.tsv", func(parts []string) {
		if len(parts) != 4 || !slices.Contains([]string{"std3", "unicode15", "notequal", "ace", "nonchar", "utf8", "-"}, parts[0]) {
			t.Fatalf("bad parser delta %q", parts)
		}
		u := fixtureURL(t, parts)
		if _, exists := deltas[u]; exists {
			t.Fatalf("duplicate parser delta %q", u)
		}
		deltas[u] = parserDelta{parts[0], engine.Role(parts[2]), parts[3]}
	})
	return deltas
}

func checkOrdinaryOrigin(t *testing.T, raw, origin string, extras []string) {
	t.Helper()
	scheme, authority, ok := strings.Cut(origin, "://")
	if !ok || authority == "" || strings.ContainsAny(authority, "/?#@\\") || slices.Contains(extras, origin) {
		t.Fatalf("%q widened to missing, extra or malformed origin %q", raw, origin)
	}
	r := browsers.Default().ProtectedOrigins
	u := url.URL{Scheme: scheme, Host: authority}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if slices.Contains(r.ProtectedSchemes, scheme) || slices.Contains(r.AnySchemes, scheme) || slices.Contains(r.Hosts, host) {
		t.Fatalf("%q widened to privileged scheme or protected host %q", raw, origin)
	}
	for _, zone := range r.Domains {
		if host == zone || strings.HasSuffix(host, "."+zone) {
			t.Fatalf("%q widened to origin %q in protected zone %q", raw, origin, zone)
		}
	}
	if r.ProtectsHost(host) {
		t.Fatalf("%q widened to origin %q on a host the catalog protects", raw, origin)
	}
}

func checkMemo(t *testing.T, o *Origins, k input) {
	t.Helper()
	fresh, err := k.evaluate(o.classifier())
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if got, ok := o.decide(k); !ok || got != fresh {
			t.Fatalf("memoized %+v = %t (ok=%t), fresh=%t", k, got, ok, fresh)
		}
	}
}

func checkURLDelta(t *testing.T, old *legacy.Origins, o *Origins, raw string, d parserDelta, listed bool) {
	t.Helper()
	for _, op := range []operation{loadedOp, readOnlyOp, unparseableOp, cookieOp, storageOp, extensionOp, targetOp} {
		checkMemo(t, o, input{op: op, raw: raw})
	}
	if got, want := o.MaskOpaqueExtensionFrame(raw), o.MaskExtensionFrame(raw); got != want {
		t.Fatalf("opaque extension prefilter(%q) = %t, unfiltered engine = %t", raw, got, want)
	}
	p, invalid, ext := o.URLVerdict(raw)
	if p != o.URL(raw) || invalid != Unparseable(raw) || ext != o.ExtensionFrame(raw) {
		t.Errorf("cached URL verdict differs for %q", raw)
	}
	before := [...]bool{old.URL(raw), old.Loaded(raw), legacy.Unparseable(raw), old.Target(raw, false, legacy.NoOpener), old.Target(raw, true, legacy.NoOpener), old.StorageKey(raw)}
	after := [...]bool{o.URL(raw), o.Loaded(raw), Unparseable(raw), o.Target(raw, false, NoOpener), o.Target(raw, true, NoOpener), o.StorageKey(raw)}
	if !listed {
		want := before
		if Inheriting(raw) {
			want[4] = want[3]
		}
		if before[2] {
			read, err := o.classifier().URLReadOnly(raw)
			if err != nil {
				t.Fatal(err)
			}
			want[0] = read
		}
		if u, ok := strings.CutPrefix(raw, "wss:"); ok && old.URL("https:"+u) || strings.HasPrefix(raw, "ws:") && old.URL("http:"+strings.TrimPrefix(raw, "ws:")) {
			want = [6]bool{true, true, false, true, true, true}
		}
		want[5] = want[5] || malformedKey(t, o, raw)
		if want != after {
			t.Errorf("unlisted %q: %v -> %v, want %v", raw, before, after, want)
		}
		return
	}
	c, err := o.classifier().URLClass(raw)
	if err != nil || c.Origin == nil || *c.Origin != d.origin || c.Role != d.role {
		t.Fatalf("%s %q: class %+v error %v, want %s %q", d.class, raw, c, err, d.role, d.origin)
	}
	protected := d.role != engine.Ordinary
	if before != [6]bool{false, true, true, true, true, false} || after != [6]bool{protected, protected, false, protected, protected, protected || malformedKey(t, o, raw)} {
		t.Errorf("%s %q: unexpected delta %v -> %v", d.class, raw, before, after)
	}
	if !protected {
		checkOrdinaryOrigin(t, raw, *c.Origin, old.Extra())
	}
}

func malformedKey(t *testing.T, o *Origins, raw string) bool {
	t.Helper()
	c, err := o.classifier().StorageKeyClass(raw)
	if err != nil {
		t.Fatal(err)
	}
	return c.Role == engine.Unparseable
}

func checkCorpus(t *testing.T, old *legacy.Origins, o *Origins) {
	t.Helper()
	deltas := approvedDeltas(t)
	seen := map[string]bool{}
	fixtureLines(t, "whatwgurl/decisions.txt", func(parts []string) {
		raw := fixtureURL(t, parts)
		d, listed := deltas[raw]
		if listed && d.class != parts[0] {
			t.Fatalf("%q: drift class %q, fixture class %q", raw, d.class, parts[0])
		}
		checkURLDelta(t, old, o, raw, d, listed)
		if listed {
			seen[raw] = true
		}
		if o.Kept(raw) != old.Kept(raw) || o.KeptInherited("about:blank", raw) != old.KeptInherited("about:blank", raw) || o.SevenOrVaultHost(raw) != old.SevenOrVaultHost(raw) || o.ExtensionFrame(raw) != old.ExtensionFrame(raw) || o.MaskExtensionFrame(raw) != old.ExtensionFrame(raw) || ExtensionScheme(raw) != legacy.ExtensionScheme(raw) {
			t.Errorf("close or extension classification differs for %q", raw)
		}
	})
	if len(seen) != len(deltas) {
		t.Fatalf("corpus exercised %d of %d parser deltas", len(seen), len(deltas))
	}
}

func checkEngineVectors(t *testing.T, v *browsers.ProtectedVectors, old *legacy.Origins, o *Origins) {
	t.Helper()
	for _, r := range v.URLs {
		if o.Loaded(r.URL) != r.Protected || r.ReadOnly != nil && *r.ReadOnly != o.URL(r.URL) || r.ReadOnly == nil && old.URL(r.URL) != o.URL(r.URL) && !(legacy.Unparseable(r.URL) && r.Protected && o.URL(r.URL)) {
			t.Errorf("URL %+v", r)
		}
	}
	openers := map[string]Opener{"": NoOpener, "unknown": OpenerUnknown, "protected": OpenerProtected, "unprotected": OpenerUnprotected}
	for _, r := range slices.Concat(v.Targets, v.Frames) {
		op, known := openers[r.Opener]
		ev := Evidence{r.DocumentURL, r.UnreachableURL, r.Navigating, r.ContextOrigin}
		checkMemo(t, o, input{op: targetOp, raw: r.URL, typ: r.Type, previous: r.Previous, opener: op, ev: ev})
		f := engine.TargetFacts{URL: r.URL, Type: r.Type, Previous: r.Previous, Opener: r.Opener, DocumentURL: r.DocumentURL, ContextOrigin: r.ContextOrigin, SecurityOrigin: r.SecurityOrigin, Navigating: r.Navigating}
		if r.UnreachableURL != "" {
			f.UnreachableURL = &r.UnreachableURL
		}
		facts := f.WithOriginRead(r.OriginRead)
		dc, err := o.classifier().TargetDocumentClass(facts)
		fc, ferr := o.classifier().FrameDocumentClass(facts)
		if err != nil || ferr != nil || dc.Protected != r.Protected || fc.Protected != r.Protected || r.Sealed != nil && (dc.Sealed != *r.Sealed || fc.Sealed != *r.Sealed) || r.Role != "" && string(dc.Role) != r.Role || r.Origin != nil && (dc.Origin == nil || *dc.Origin != *r.Origin) {
			t.Errorf("document %+v: target=%+v (%v) frame=%+v (%v)", r, dc, err, fc, ferr)
		}
		if !known || r.OriginRead == "" && r.SecurityOrigin == "" && o.TargetWith(r.URL, r.Type, r.Previous, op, ev) != r.Protected {
			t.Errorf("target %+v", r)
		}
	}
	for _, r := range v.CookieDomains {
		checkMemo(t, o, input{op: cookieOp, raw: r.Domain})
		if old.CookieDomain(r.Domain) != r.Protected || o.CookieDomain(r.Domain) != r.Protected {
			t.Errorf("cookie %+v", r)
		}
	}
	for _, r := range v.StorageKeys {
		checkMemo(t, o, input{op: storageOp, raw: r.Key})
		if o.StorageKey(r.Key) != r.Protected {
			t.Errorf("storage key %+v", r)
		}
	}
	for _, u := range v.Origins {
		if !old.URL(u) || !o.URL(u) || !slices.Contains(o.Extra(), u) {
			t.Errorf("extra origin %q", u)
		}
	}
	for _, r := range v.Kept {
		got, err := o.classifier().Kept(r.URL)
		if err != nil || got != r.Kept || old.Kept(r.URL) != o.Kept(r.URL) {
			t.Errorf("catalog kept origin %+v or CLI close veto: %v", r, err)
		}
	}
	for _, r := range v.KeptTargets {
		got, err := o.classifier().KeptTarget(engine.TargetFacts{URL: r.URL, Opener: r.Opener, Previous: r.Previous, ContextOrigin: r.ContextOrigin})
		if err != nil || got != r.Kept || old.KeptInherited(r.URL, r.ContextOrigin) != o.KeptInherited(r.URL, r.ContextOrigin) {
			t.Errorf("catalog kept target %+v or CLI inherited close veto: %v", r, err)
		}
	}
	failed := Evidence{DocumentURL: v.ErrorPage.URL, UnreachableURL: "not a URL"}
	if !o.TargetWith(failed.UnreachableURL, "page", false, NoOpener, failed) {
		t.Fatal("unparseable failed URL accepted via previous target")
	}
}

func BenchmarkGuardInterpreterURL(b *testing.B) {
	benchmarkInterpreter(b, false)
}

func BenchmarkGuardInterpreterWarmURL(b *testing.B) {
	benchmarkInterpreter(b, true)
}

func benchmarkInterpreter(b *testing.B, cached bool) {
	e := engine.New(engine.Config{RuntimeConfig: wazero.NewRuntimeConfigInterpreter()})
	b.Cleanup(func() { _ = e.Close() })
	o := &Origins{engine: e}
	const raw = "https://seven.sliccy.ai/os/"
	if !o.Loaded(raw) {
		b.Fatal("expected protected URL")
	}
	if cached {
		for b.Loop() {
			o.Loaded(raw)
		}
	} else {
		for b.Loop() {
			if _, err := e.URL(raw); err != nil {
				b.Fatal(err)
			}
		}
	}
}

func TestGuardEngineMemoBounds(t *testing.T) {
	var m decisionMemo
	for i := range memoSize * 2 {
		k := input{op: loadedOp, raw: strconv.Itoa(i)}
		m.put(k, i%2 == 0)
		m.put(k, i%2 == 0)
		if v, ok := m.get(k); !ok || v != (i%2 == 0) {
			t.Fatalf("memo lost %q", k.raw)
		}
	}
	if len(m.slots) != memoSize || len(m.entries) != memoSize {
		t.Fatal("unbounded memo")
	}
	o := MustNew([]string{"https://extra.example"})
	long := "https://ordinary.example/" + strings.Repeat("a", 2048)
	if o.Loaded(long) || len(o.memo.entries) != 0 {
		t.Fatal("oversize string retained")
	}
	if o.Loaded("https://ordinary.example") || len(o.memo.entries) != 1 {
		t.Fatal("ordinary decision not memoized")
	}
}

func TestGuardEngineOpaquePrefilter(t *testing.T) {
	o := MustNew([]string{"https://extra.example"})
	for _, raw := range []string{"", "plain text", "https://ordinary.test/path", "a string containing chrome-extension://ext/frame", strings.Repeat("x", 2049)} {
		if o.MaskOpaqueExtensionFrame(raw) || len(o.memo.entries) != 0 {
			t.Fatalf("ordinary opaque value sent for extension classification: %q", raw)
		}
	}
	for _, scheme := range browsers.Default().ProtectedOrigins.ExtensionFrames.Schemes {
		for i := 0; i <= len(scheme); i++ {
			raw := "\x00 \t" + strings.ToUpper(scheme[:i]) + "\r\n\t" + scheme[i:] + "://ext/frame"
			if !o.MaskOpaqueExtensionFrame(raw) || !o.MaskExtensionFrame(raw) {
				t.Fatalf("missed catalog scheme %q", raw)
			}
		}
	}
}

func TestGuardEngineExtraRoles(t *testing.T) {
	for origin, role := range map[string]engine.Role{"https://extra.example": engine.Extra, "https://seven.sliccy.ai": engine.Seven, "https://vault.sliccy.ai": engine.Slicc, "chrome-extension://our-extension": engine.Extension} {
		o := MustNew([]string{origin})
		c, err := o.classifier().URLClass(origin)
		if err != nil || c.Origin == nil || *c.Origin != origin || c.Role != role || !o.CookieDomain(Host(origin)) || o.Loaded("https://ordinary.example") || o.ExtensionFrame(origin) {
			t.Fatalf("configured %q: %+v %v", origin, c, err)
		}
	}
	for _, intrinsic := range []string{"https://seven.sliccy.ai", "https://vault.sliccy.ai"} {
		o := MustNew([]string{intrinsic})
		if o.Loaded("https://ordinary.example") || !o.CookieDomain("sliccy.ai") {
			t.Fatalf("extra host parent cookie scope lost for %q", intrinsic)
		}
	}
	for _, omitted := range []string{"https://extra.example", "not a URL", "chrome-extension://our-extension", "https://extra.example/wrong-origin"} {
		o := &Origins{extra: []string{omitted}, engine: engine.New(engineConfig(nil))}
		raw := "https://ordinary.example"
		for range 2 {
			if !o.Loaded(raw) || !o.URL(raw) || !o.Target(raw, false, NoOpener) || !o.CookieDomain("ordinary.example") || !o.StorageKey(raw) || !o.Kept(raw) || !o.KeptInherited(raw, raw) || !o.SevenOrVaultHost(raw) || !o.MayNameHost(raw) || !slices.Equal(o.DocumentPatterns(), []string{"*"}) || o.ExtensionFrame(raw) || !o.MaskExtensionFrame(raw) || !o.MaskOpaqueExtensionFrame(raw) || !o.invalid || len(o.memo.entries) != 0 {
				t.Fatalf("missing or unusable extra %q did not latch refusals", omitted)
			}
		}
	}
}

func TestGuardEngineDifferential(t *testing.T) {
	v, err := browsers.Protected()
	if err != nil {
		t.Fatal(err)
	}
	for _, cfg := range []struct {
		name  string
		extra []string
	}{
		{"default", nil},
		{"vectors", v.Origins},
		{"extra", []string{"https://seven.example.test", "http://127.0.0.1:5710", "https://Extra.Example:8443", "http://[::1]:9000", "https://xn--bcher-kva.example", "http://10.0.0.1"}},
		{"interpreter", v.Origins},
	} {
		t.Run(cfg.name, func(t *testing.T) {
			o := MustNew(cfg.extra)
			if cfg.name == "interpreter" {
				e := engine.New(engine.Config{ExtraOrigins: o.Extra(), RuntimeConfig: wazero.NewRuntimeConfigInterpreter()})
				t.Cleanup(func() { _ = e.Close() })
				o = &Origins{extra: o.extra, hosts: o.hosts, engine: e}
			}
			old := legacy.MustNew(cfg.extra)
			if cfg.name == "vectors" || cfg.name == "interpreter" {
				checkEngineVectors(t, v, old, o)
			}
			checkCorpus(t, old, o)
		})
	}
}
