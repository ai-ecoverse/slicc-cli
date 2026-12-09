package integration

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestGuardExitLegNeedsTheSamePageAndContext(t *testing.T) {
	leg := func(by, ctx, page, readCtx, readPage string, attached bool, reattach string) string {
		b, _ := json.Marshal(map[string]any{"exitEvidence": map[string]any{"guarded": map[string]any{
			"contexts": []any{map[string]any{"by": by, "id": ctx}},
			"pages":    []any{map[string]any{"by": by, "targetId": page, "context": ctx}},
			"reads":    []any{map[string]any{"by": "reader", "asked": page, "targetId": readPage, "context": readCtx, "attached": attached}},
			"attaches": []any{map[string]any{"by": "reader", "targetId": reattach, "sessionId": "S"}},
		}}})
		return string(b)
	}
	if got, err := exitLegPageContext(json.RawMessage(leg("client", "C", "P", "C", "P", false, "P")), "guarded"); err != nil || got.Context != "C" || got.Page != "P" || got.Reads != 1 {
		t.Fatalf("a matching leg: %+v %v", got, err)
	}
	for _, c := range []struct{ name, raw, leg, want string }{
		{"no evidence", "", "guarded", "no exit evidence"},
		{"other leg", leg("client", "C", "P", "C", "P", false, "P"), "control", "for the leg"},
		{"context by the reader", leg("reader", "C", "P", "C", "P", false, "P"), "guarded", "created by the client"},
		{"another context after exit", leg("client", "C", "P", "D", "P", false, "P"), "guarded", "another target or context"},
		{"another page after exit", leg("client", "C", "P", "C", "Q", false, "P"), "guarded", "another target or context"},
		{"still attached", leg("client", "C", "P", "C", "P", true, "P"), "guarded", "released"},
		{"attached elsewhere", leg("client", "C", "P", "C", "P", false, "Q"), "guarded", "same page"},
	} {
		if _, err := exitLegPageContext(json.RawMessage(c.raw), c.leg); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want an error with %q", c.name, err, c.want)
		}
	}
}
