package integration

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCDPBindingPublication(t *testing.T) {
	suite := protectOverlayRun{
		pkg: "./internal/caps/cdp", file: "internal/caps/cdp/binding_publication_test.go", regress: "test/integration/testdata/recoverynav/binding.go",
		extra: map[string]string{"internal/caps/cdp/recovery_nav_edges_test.go": "test/integration/testdata/recoverynav/regression.go"}, run: "^TestBindingPublication$",
	}
	if out, err := protectOverlay(t, suite, nil, nil); err != nil {
		t.Fatalf("binding publication: %v\n%s", err, out)
	}
	for _, m := range []struct{ name, file, from, to, row string }{
		{"AssumeMissingFrameIsRoot", "binding.go", `if t == nil || frame == ""`, `if t != nil && frame == "" { frame = t.id }; if t == nil || frame == ""`, "missing-frame"},
		{"TrustUnplacedFrame", "binding.go", "id != t.id; depth++", "false && id != t.id; depth++", "unplaced-frame"},
		{"UseTargetWideContextID", "binding.go", "bound, ok := c.bindings[sid]", "bound, ok := c.bindings[sid]; for _, place := range c.bindings { bound, ok = place, true }", "other-session-only"},
		{"IgnoreCurrentDocument", "binding.go", "bound == g.bindingPlaceLocked(t, c.frame)", "bound.root.target != nil", "pending-navigation"},
		{"KeepSupersededLoader", "binding.go", "bound == g.bindingPlaceLocked(t, c.frame)", "bound.root.target != nil && g.bindingPlaceLocked(t, c.frame).root.target != nil", "same-url-new-loader"},
		{"TrustClientOnlyFrameCommit", "binding.go", "if nt.session != m.SessionID {", "if false {", "client-only-child"},
		{"IgnoreReplacedAncestor", "binding.go", "parent == nil || parent.generation != child.parentGeneration", "parent == nil", "ancestor-replaced"},
		{"IgnoreRootGeneration", "binding.go", "d.navGen, t.bindingGeneration}", "d.navGen, 0}", "same-loader-restore"},
		{"IgnoreRootURLTransition", "binding.go", " || t.ordinaryDocument.url != f.URL", "", "root-url-roundtrip"},
		{"CountCommitReports", "binding.go", "d.navGen, t.bindingGeneration}", "d.navGen, uint64(d.commits) + t.bindingGeneration}", "root-client-first"},
		{"DiscardPendingChildContext", "binding.go", `(sid == "" || !child.pending[sid])`, "true", "child-client-first"},
		{"IgnoreDifferentChildCommit", "binding.go", "c.frame == report.frame && ", "", "child-client-contradicts"},
		{"InvalidateSameDocumentStart", "frameevents.go", "if sameDocument[p.NavigationType] {", "if false {", "same-document-start"},
		{"RetainChildAtNavigationStart", "frameevents.go", "delete(t.bindingChildren, p.FrameID)", "_ = t", "child-start-and-corroborate"},
		{"TrustProtectedFrame", "binding.go", " || g.frameUnderProtectedLocked(id)", "", "frame-protected"},
		{"IgnoreCurrentParent", "binding.go", " || g.frameParentOfLocked(id) != child.frame.ParentID", "", "wrong-parent"},
		{"AcceptOpaqueChildOrigin", "binding.go", " || !g.ordinaryOwnOrigin(f.SecurityOrigin)", "", "opaque-origin"},
		{"AcceptProtectedChildURL", "binding.go", " || g.o.Loaded(f.URL)", "", "protected-url"},
		{"AcceptErrorPage", "binding.go", " || chromeErrorDocument(f.URL)", "", "error-url"},
		{"AcceptFailedChild", "binding.go", ` || f.UnreachableURL != ""`, "", "unreachable"},
		{"PlaceChildDuringNavigation", "binding.go", "g.o.Loaded(f.URL) || !t.ordinaryDocument.current(nt)", "g.o.Loaded(f.URL)", "root-not-current"},
		{"PublishOpaqueDefaultWorld", "binding.go", " || (c.AuxData.IsDefault && !g.ordinaryOwnOrigin(c.Origin))", "", "default-opaque"},
		{"IgnoreLock", "binding.go", " || g.lockedContentEventsLocked(sid)", "", "lock-receipt"},
		{"IgnoreSealAndContentLock", "binding.go", " || g.sealedSessionLocked(sid) != nil || g.lockedContentEventsLocked(sid)", "", "seal-receipt"},
		{"IgnorePendingConfirm", "binding.go", " || g.targetUnconfirmedLocked(t.id)", "", "pending-confirm-receipt"},
		{"IgnoreMissingSetup", "binding.go", " || !nt.done", "", "root-not-ready"},
		{"IgnoreFailedGuard", "binding.go", " || nt.failed", "", "guard-failed"},
		{"DropSameDocumentReceipts", "historysame.go", "g.carryBindingsLocked(t, from)", "_ = from", "history-same-document-root"},
		{"DropSameDocumentChildStamps", "binding.go", "			child.root = to", "			_ = to", "history-same-document-child"},
		{"CarryAnyReceipt", "binding.go", "if place.root == from {", "if place.root.target != nil {", "history-same-document-stale"},
		{"CarryFragmentsOnly", "historysame.go", "g.carryBindingsLocked(t, from)", `var kind struct{ NavigationType string }; _ = json.Unmarshal(m.Params, &kind); if kind.NavigationType == "fragment" { g.carryBindingsLocked(t, from) }`, "history-api-two-clients-RN-PAGE"},
		{"CarryFirstSessionOnly", "binding.go", "place.root = to\n\t\t\t\tc.bindings[sid] = place", "place.root = to; c.bindings[sid] = place; break", "history-api-two-clients-LOCAL"},
		{"ForgetDisplacedPlacement", "historysame.go", "from.url = h.displaced.url", "_ = prior", "history-api-two-clients-RN-PAGE"},
		{"ForgetWriteGate", "sealedpayload.go", `if method == "Runtime.bindingCalled" {`, "if false {", "write-after-navigation"},
	} {
		t.Run(m.name, func(t *testing.T) {
			t.Parallel()
			file := filepath.Join("internal/caps/cdp", m.file)
			source, err := os.ReadFile(filepath.Join("../..", file))
			if err != nil {
				t.Fatal(err)
			}
			if n := strings.Count(string(source), m.from); n != 1 {
				t.Fatalf("%s: got %d mutation anchors", file, n)
			}
			run := suite
			run.run += "/^" + m.row + "$"
			out, err := protectOverlay(t, run, nil, map[string]string{file: strings.Replace(string(source), m.from, m.to, 1)})
			if err == nil || !strings.Contains(out, "--- FAIL: TestBindingPublication/"+m.row+" ") {
				t.Fatalf("%s did not fail %s: %v\n%s", m.name, m.row, err, out)
			}
		})
	}
}
