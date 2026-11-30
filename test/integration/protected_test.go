package integration

import (
	"encoding/json"
	"strings"
	"testing"

	sliccbrowsers "github.com/ai-ecoverse/slicc-browsers"
	"github.com/ai-ecoverse/slicc-cli/internal/protect"
)

var openers = map[string]protect.Opener{
	"":                              protect.NoOpener,
	sliccbrowsers.OpenerProtected:   protect.OpenerProtected,
	sliccbrowsers.OpenerUnprotected: protect.OpenerUnprotected,
	sliccbrowsers.OpenerUnknown:     protect.OpenerUnknown,
}

func TestProtectedVectors(t *testing.T) {
	v, err := sliccbrowsers.Protected()
	if err != nil {
		t.Fatal(err)
	}
	var typed struct {
		Targets []struct {
			Type string `json:"type"`
		} `json:"targets"`
	}
	if err := json.Unmarshal(sliccbrowsers.ProtectedJSON(), &typed); err != nil || len(typed.Targets) != len(v.Targets) {
		t.Fatalf("protected.json targets: %v", err)
	}
	o, err := protect.New(v.Origins)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range v.URLs {
		if got := o.Loaded(c.URL); got != c.Protected {
			t.Errorf("Loaded(%q) = %v, want %v", c.URL, got, c.Protected)
		}
	}
	for i, c := range v.Targets {
		op, ok := openers[c.Opener]
		if !ok {
			t.Fatalf("target vector %+v: unknown opener", c)
		}
		typ := typed.Targets[i].Type
		ev := protect.Evidence{DocumentURL: c.DocumentURL, UnreachableURL: c.UnreachableURL, Navigating: c.Navigating, ContextOrigin: c.ContextOrigin}
		want := c.Protected
		if c.URL == "about:blank" && op == protect.OpenerUnknown && !c.Previous && (c.ContextOrigin == "" || c.ContextOrigin == "about://") && c.DocumentURL == "" && c.UnreachableURL == "" && !c.Navigating && typ == "" {
			want = false
		}
		if got := o.TargetWith(c.URL, typ, c.Previous, op, ev); got != want {
			t.Errorf("Target(%+v, type %q) = %v, want %v", c, typ, got, want)
		}
	}
	for _, c := range v.CookieDomains {
		if got := o.CookieDomain(c.Domain); got != c.Protected {
			t.Errorf("CookieDomain(%q) = %v, want %v", c.Domain, got, c.Protected)
		}
	}
	for _, c := range v.StorageKeys {
		if got := o.StorageKey(c.Key); got != c.Protected {
			t.Errorf("StorageKey(%q) = %v, want %v", c.Key, got, c.Protected)
		}
	}
}

func TestProtectKeptDocuments(t *testing.T) {
	o := protect.MustNew([]string{"http://127.0.0.1:8085"})
	for _, c := range []struct {
		url  string
		kept bool
	}{
		{"https://seven.sliccy.ai/os/", true},
		{"https://seven.sliccy.ai/os/callback.html", false},
		{"https://seven.sliccy.ai/frame", false},
		{"https://www.sliccy.ai/os/index.html", true},
		{"https://user:pass@seven.sliccy.ai/os/", true},
		{"view-source:https://vault.sliccy.ai/x", true},
		{"blob:https://vault.sliccy.ai/0b9e", true},
		{"https://vault.sliccy.ai/", true},
		{"https://vault.sliccy.ai/landing?k=1", true},
		{"https://vault.sliccy.ai/doc?n=history", true},
		{"https://vault.sliccy.ai/unlock", true},
		{"https://vault.sliccy.ai/Landing", true},
		{"https://vault.sliccy.ai//", true},
		{"http://vault.sliccy.ai:8080/doc", true},
		{"https://vault-x.sliccy.ai/", true},
		{"https://get.sliccy.ai/os/", false},
		{"https://www.sliccy.ai:8443/os/", false},
		{"http://127.0.0.1:8085/os/", true},
		{"http://127.0.0.1:8085/os/callback.html", false},
	} {
		if got := o.Kept(c.url); got != c.kept {
			t.Errorf("Kept(%q) = %v, want %v", c.url, got, c.kept)
		}
	}
	if !o.KeptInherited("about:blank", "https://vault.sliccy.ai") {
		t.Fatal("about:blank with a vault origin was not kept")
	}
	if !o.KeptInherited("about:blank", "https://seven.sliccy.ai") {
		t.Fatal("about:blank with a seven origin was not kept")
	}
}

func TestProtectRefusalAndRedaction(t *testing.T) {
	if !protect.MustNew(nil).URL("https://vault.sliccy.ai/") || !protect.MustNew(nil).CookieDomain("vault.sliccy.ai") {
		t.Fatal("the vault isn't protected")
	}
	if protect.Refusal() != "slicc: refused: target is on seven's origin" {
		t.Fatalf("refusal %q", protect.Refusal())
	}
	for in, want := range map[string]string{
		"https://seven.sliccy.ai/secret/path?q=1#x":                                "https://seven.sliccy.ai",
		"blob:https://seven.sliccy.ai/0b9e":                                        "https://seven.sliccy.ai",
		"https://SEVEN.sliccy.ai:443/":                                             "https://seven.sliccy.ai",
		"http://127.0.0.1:5710/index.html":                                         "http://127.0.0.1:5710",
		"devtools://devtools/bundled/inspector.html?ws=x":                          "devtools://devtools",
		"chrome-extension://pejdijmoenmkgeppbflobdenhhabjlaj/completion_list.html": "about:blank",
		"about:blank#frag":                                                         "about:blank",
		"":                                                                         "",
	} {
		if got := protect.Redact(in); got != want {
			t.Errorf("Redact(%q) = %q, want %q", in, got, want)
		}
	}
	o := protect.MustNew(nil)
	if !o.ExtensionFrame("chrome-extension://pejdijmoenmkgeppbflobdenhhabjlaj/completion_list.html") {
		t.Fatal("a foreign extension frame isn't recognised")
	}
	own := "chrome-extension://abcdefghijklmnopabcdefghijklmnop"
	if protect.MustNew([]string{own}).ExtensionFrame(own + "/frame.html") {
		t.Fatal("the program's own extension frame still counts as a foreign one")
	}
	if !protect.ExtensionShownMethod("Page.captureScreenshot") || !protect.ExtensionPresentMethod("Page.startScreencast") {
		t.Fatal("extension frame method lists don't match the catalog")
	}
	if !strings.Contains(protect.ShownRefusal(), "chrome-extension://") || !strings.Contains(protect.PresentRefusal(), "chrome-extension://") {
		t.Fatalf("extension frame refusals %q %q", protect.ShownRefusal(), protect.PresentRefusal())
	}
	if _, err := protect.New([]string{"not an origin"}); err == nil {
		t.Fatal("New accepts a non-origin")
	}
}

func TestProtectParserRefusals(t *testing.T) {
	parsed := map[string]bool{
		"https://seven.sliccy.ai!é/": false,
		"https://é(.sliccy.ai/":      true,
		"http://127.0.0.1(é:5710/":   false,
		"http://Ã(/":                 false,
		"https://xn--1ch.example/":   false,
		"https://seven.sliccy.ai𞛀/":  false,
	}
	o := protect.MustNew([]string{"http://127.0.0.1:5710", "http://[::1]:9000"})
	for _, raw := range []string{
		"https://sliccy.ai\xff/",
		"https://seven.sliccy.ai\xc0\xae/",
		"https://vault.sliccy.ai\xc3/",
		"https://seven\xff.sliccy.ai/",
		"http://127.0.0.1\xc3:5710/",
		"view-source:https://sliccy.ai\xff/",
		"blob:https://sliccy.ai\xc3/x",
		"http://[::1]]/os/",
		"http://[[::1]]:9000/os/",
		"https://seven.xn--sliccy-.ai/",
		"https://xn--seven-.sliccy.ai/os/",
		"https://sliccy.xn--ai/",
		"https://xn--1ug.sliccy.ai/",
		"https://seven.sliccy.ai!é/",
		"https://é(.sliccy.ai/",
		"http://127.0.0.1(é:5710/",
		"https://xn--zca!.sliccy.ai/",
		"http://Ã(/",
		"https://xn--1ch.example/",
		"https://seven.sliccy.ai𞛀/",
	} {
		loaded, parses := parsed[raw]
		if protect.Unparseable(raw) == parses || o.Loaded(raw) != (!parses || loaded) {
			t.Errorf("%q: Unparseable %v, Loaded %v, want %t, %t", raw, protect.Unparseable(raw), o.Loaded(raw), !parses, !parses || loaded)
		}
		if can, ok := protect.Canonical(raw); ok && !strings.HasPrefix(raw, "view-source:") && !strings.HasPrefix(raw, "blob:") {
			t.Errorf("%q: Canonical %q", raw, can)
		}
	}
}
