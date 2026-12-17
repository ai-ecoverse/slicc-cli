package integration

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type lockedTreeMutation struct {
	name    string
	file    string
	edits   [][2]string
	fixture string
	run     string
}

func lockedTreeMutations() []lockedTreeMutation {
	const hs, fc = "historysetup", "framecarrier"
	return []lockedTreeMutation{
		{"forward-unprojected", "guard_browser.go", [][2]string{{"return g.lockedTreeReplyLocked(m, *meta.lockedTree), true", "return browserVerdict{forward: encode(m)}, true"}}, hs, "^TestHistorySetupLockedTreeProtectedChildren$"},
		{"lock-after-dispatch-forwarded", "guard_browser.go", [][2]string{{"if g.lockedTreeStampLocked(m.SessionID).target != nil {", "if false {"}}, hs, "^TestHistorySetupLockedTreeLockAfterDispatchRefused$"},
		{"unknown-origin-projected", "guard_browser.go", [][2]string{{"meta.treeCall && m.Error == nil && g.lockedTreeOriginKnownLocked(m)", "meta.treeCall && m.Error == nil"}}, hs, "^TestHistorySetupLockedTreeUnknownOriginKeepsFilter$"},
		{"projection-scrubbed-again", "scrub.go", [][2]string{{"frameCarrierClassifyFirst() && !projected && g.scrubFrameCarriers(m)", "frameCarrierClassifyFirst() && g.scrubFrameCarriers(m)"}}, hs, "^TestHistorySetupLockedTreeReads$"},
		{"stale-answer-projected", "lockedtree.go", [][2]string{
			{"if now.target == nil || now.target != t || now.nav != call.stamp.nav || now.session != call.stamp.session || now.document != call.stamp.document {", "if now.target == nil {"},
			{"Observed: call.stamp.revision()", "Observed: now.revision()"},
			{"now.loader != \"\" && tree.FrameTree.Frame.LoaderID != now.loader", "false"},
		}, hs, "^TestHistorySetupLockedTreeCommitBetweenRefused$"},
		{"inherited-child-unbound", "lockedtree.go", [][2]string{{"frame.DefaultContext = &engine.FrameContext{FrameID: f.ID, LoaderID: f.LoaderID, Origin: inherited}\n", "_ = engine.FrameContext{}\n"}}, hs, "^TestHistorySetupLockedTreeProtectedChildren$"},
		{"protected-subtree-dropped", "framecarrier.go", [][2]string{{"g.releaseProtectedFrameLocked(node, f, kids, resources)\n", "_, _ = kids, resources\n"}}, fc, "^TestFrameCarrierAncestorNameTree$"},
		{"inherited-child-kept", "framecarrier.go", [][2]string{{"if f == nil || protect.Inheriting(u) || chromeErrorDocument(u) || carrierOpaqueOrigin(origin) || protect.Redact(origin) != origin {", "if f == nil || u == \"\" && origin == \"\" {"}}, fc, "^TestFrameCarrierProtectedParentWithholdsInheritedChildren$"},
		{"released-frame-unreduced", "framecarrier.go", [][2]string{{"node[\"frame\"] = map[string]any{\"id\": id, \"parentId\": parent, \"loaderId\": loader, \"url\": origin, \"securityOrigin\": origin}", "node[\"frame\"] = f"}}, fc, "^TestFrameCarrierAncestorNameTree$"},
	}
}

func TestCDPLockedTreeMutations(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	fixtures := map[string][2]string{
		"historysetup": {"internal/caps/cdp/history_setup_edges_test.go", "test/integration/testdata/historysetup/regression.go"},
		"framecarrier": {"internal/caps/cdp/frame_carrier_edges_test.go", "test/integration/testdata/framecarrier/regression.go"},
	}
	for _, m := range lockedTreeMutations() {
		t.Run(m.name, func(t *testing.T) {
			t.Parallel()
			src := filepath.Join(root, "internal/caps/cdp", m.file)
			raw, err := os.ReadFile(src)
			if err != nil {
				t.Fatal(err)
			}
			text := string(raw)
			for _, e := range m.edits {
				if strings.Count(text, e[0]) != 1 {
					t.Fatalf("mutation %s: anchor must occur once in %s:\n%s", m.name, m.file, e[0])
				}
				text = strings.Replace(text, e[0], e[1], 1)
			}
			scratch := t.TempDir()
			mutant := filepath.Join(scratch, "mutation_"+m.file)
			if err := os.WriteFile(mutant, []byte(text), 0600); err != nil {
				t.Fatal(err)
			}
			fx := fixtures[m.fixture]
			overlay := hsOverlay(t, scratch, map[string]string{filepath.Join(root, fx[0]): filepath.Join(root, fx[1]), src: mutant})
			ctx, cancel := context.WithTimeout(t.Context(), 180*time.Second)
			defer cancel()
			command := exec.CommandContext(ctx, "go", "test", "-count=1", "-vet=off", "-overlay", overlay, "-run", m.run, "./internal/caps/cdp")
			command.Dir = root
			output, err := command.CombinedOutput()
			requireMutantRed(t, m.run, string(output), err)
		})
	}
}
