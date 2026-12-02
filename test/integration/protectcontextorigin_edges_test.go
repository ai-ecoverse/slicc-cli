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
		{"ruleoff", `ev.ContextOrigin = ""`, "ordinary/seven-origin"},
		{"casesensitive", `if strings.HasPrefix(ev.ContextOrigin,"ABOUT:") { return true }`, "lookalike/upper"},
		{"foldexempt", `if strings.EqualFold(ev.ContextOrigin,"about://") && ev.ContextOrigin!="about://" {return true}`, "lookalike/mixed"},
		{"kitesurf", `if ev.ContextOrigin == "about://" {return true}`, "kitesurf/none"},
		{"opaque", `if ev.ContextOrigin == "://" {return true}`, "opaque/none"},
		{"ordinary", `if strings.HasPrefix(ev.ContextOrigin,"https://") {return true}`, "ordinary/none"},
		{"missing", `if ev.ContextOrigin == "" {return true}`, "missing/none"},
		{"anydocument", `if AboutLookalike(ev.ContextOrigin) {return true}`, "non-inheriting/ordinary-url"},
		{"trim", `ev.ContextOrigin = strings.TrimSpace(ev.ContextOrigin)`, "not-lookalike/leading-tab"},
		{"nocolon", `if strings.HasPrefix(ev.ContextOrigin,"about") && !strings.Contains(ev.ContextOrigin,":") {return false}`, "not-lookalike/bare-word"},
		{"errorpageorder", `if ev.DocumentURL != "" {return true}`, "error-page/previous-wins"},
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
