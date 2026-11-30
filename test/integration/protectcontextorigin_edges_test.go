package integration

import (
	"os"
	"strings"
	"testing"
)

const targetWithCall = "return o.target(raw, typ, previous, opener, ev)"

var contextOriginRun = protectOverlayRun{
	pkg: "./internal/protect", file: "internal/protect/contextorigin_edges_test.go",
	regress: "test/integration/testdata/protectcontextorigin/regression.go", run: "^TestContextOrigin(Vectors|Rows|Opaque)$",
}

func TestProtectContextOriginEdges(t *testing.T) {
	if out, err := protectOverlay(t, contextOriginRun, nil, nil); err != nil {
		t.Fatalf("context origins: %v\n%s", err, out)
	}
}

func TestProtectContextOriginMutants(t *testing.T) {
	const source = "internal/protect/contextorigin.go"
	original, err := os.ReadFile("../../" + source)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []struct{ name, mutation, row string }{
		{"ruleoff", `ev.ContextOrigin = ""`, "lookalike/blank"},
		{"casesensitive", `if !strings.HasPrefix(ev.ContextOrigin, "about:") { ev.ContextOrigin = "" }`, "lookalike/upper"},
		{"foldexempt", `if strings.EqualFold(ev.ContextOrigin, "about://") { ev.ContextOrigin = "about://" }`, "lookalike/mixed"},
		{"kitesurf", `if ev.ContextOrigin == "about://" { ev.ContextOrigin = "about:" }`, "kitesurf/none"},
		{"opaque", `if ev.ContextOrigin == "://" { ev.ContextOrigin = "about:" }`, "opaque/none"},
		{"ordinary", `if ev.ContextOrigin != "" && !OpaqueContextOrigin(ev.ContextOrigin) { ev.ContextOrigin = "about:" }`, "ordinary/none"},
		{"missing", `if ev.ContextOrigin == "" { ev.ContextOrigin = "about:" }`, "missing/none"},
		{"anydocument", `if AboutLookalike(ev.ContextOrigin) { raw = "about:blank" }`, "non-inheriting/ordinary-url"},
		{"trim", `ev.ContextOrigin = strings.TrimSpace(ev.ContextOrigin)`, "not-lookalike/leading-space"},
		{"nocolon", `if strings.HasPrefix(strings.ToLower(ev.ContextOrigin), "about") && ev.ContextOrigin != "about://" { ev.ContextOrigin = "about:" }`, "not-lookalike/no-colon"},
		{"errorpageorder", `if Inheriting(raw) && AboutLookalike(ev.ContextOrigin) { ev.DocumentURL = "" }`, "error-page/previous-wins"},
		{"foldopaque", `return origin == "://" || strings.EqualFold(origin, "about://")`, "upper"},
	} {
		t.Run(m.name, func(t *testing.T) {
			run := contextOriginRun
			row := "TestContextOriginRows/" + m.row
			anchor, replacement := targetWithCall, m.mutation+"\n\t"+targetWithCall
			if m.name == "foldopaque" {
				row = "TestContextOriginOpaque/" + m.row
				anchor, replacement = `return origin == "://" || origin == "about://"`, m.mutation
			}
			run.run = "^" + strings.ReplaceAll(row, "/", "$/^") + "$"
			if strings.Count(string(original), anchor) != 1 {
				t.Fatalf("missing or ambiguous anchor %q", anchor)
			}
			mutated := strings.Replace(string(original), anchor, replacement, 1)
			out, err := protectOverlay(t, run, nil, map[string]string{source: mutated})
			if err == nil || !strings.Contains(out, "--- FAIL: "+row+" ") {
				t.Fatalf("must fail %s\n%s", row, out)
			}
		})
	}
}
