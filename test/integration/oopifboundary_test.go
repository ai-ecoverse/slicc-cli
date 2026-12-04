package integration

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func requireOOPIFReadBoundary(t *testing.T, ctx context.Context, b *chromeProc, host *page, url, child string) {
	t.Helper()
	targets, err := b.client.Targets(ctx)
	if err != nil {
		t.Fatal(err)
	}
	const root = "CD_ROOT_MARKER_c3d4"
	for _, info := range targets {
		if info.Type != "iframe" || info.URL != url {
			continue
		}
		sub, err := b.client.Attach(ctx, info.TargetID)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = sub.Detach(ctx) }()
		if err := sub.Call(ctx, "Accessibility.enable", nil, nil); err != nil {
			t.Fatal(err)
		}
		if err := host.session.Call(ctx, "Accessibility.enable", nil, nil); err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			method string
			params any
		}{{"DOM.getDocument", map[string]any{"depth": -1, "pierce": true}}, {"DOMSnapshot.captureSnapshot", map[string]any{"computedStyles": []string{}}}, {"Accessibility.getFullAXTree", nil}} {
			var parent, inner json.RawMessage
			if err := sub.Call(ctx, tc.method, tc.params, &inner); err != nil {
				t.Fatal(err)
			}
			if err := host.session.Call(ctx, tc.method, tc.params, &parent); err != nil {
				t.Fatal(err)
			}
			separate := func(parent, inner string) bool {
				return strings.Contains(inner, child) && !strings.Contains(inner, root) && strings.Contains(parent, root) && !strings.Contains(parent, child)
			}
			if separate(string(parent)+string(inner), string(inner)) {
				t.Fatal("ParentIncludesChild mutant accepted")
			}
			if !separate(string(parent), string(inner)) {
				t.Fatalf("%s: expected each renderer's own marker only (root %t/%t, child %t/%t)", tc.method, strings.Contains(string(parent), root), strings.Contains(string(parent), child), strings.Contains(string(inner), root), strings.Contains(string(inner), child))
			}
		}
		return
	}
	t.Fatal("missing independently attachable child iframe target")
}
