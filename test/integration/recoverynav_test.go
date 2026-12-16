package integration

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func rnOverlay(t *testing.T, scratch string, replacements map[string]string) string {
	t.Helper()
	data, err := json.Marshal(map[string]any{"Replace": replacements})
	if err != nil {
		t.Fatal(err)
	}
	overlay := filepath.Join(scratch, "overlay.json")
	if err := os.WriteFile(overlay, data, 0600); err != nil {
		t.Fatal(err)
	}
	return overlay
}

func TestCDPRecoveryNavEdges(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	overlay := rnOverlay(t, t.TempDir(), map[string]string{
		filepath.Join(root, "internal/caps/cdp/recovery_nav_edges_test.go"): filepath.Join(root, "test/integration/testdata/recoverynav/regression.go"),
	})
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, "go", "test", "-count=1", "-overlay", overlay, "-run", "^TestRecoveryNav", "./internal/caps/cdp")
	command.Dir = root
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("recovery-nav edges: %v\n%s", err, output)
	}
}

type rnEdit struct {
	file string
	from string
	to   string
}

type rnMutation struct {
	name    string
	edits   []rnEdit
	run     string
	failing string
}

func rnMutations() []rnMutation {
	health := "\tnt := g.errorPageNavLocked(c.session)\n\treturn nt != nil && nt.done && !nt.failed\n"
	errorPageRefusal := "if !protect.SealedCommandAllowed(c.method) && !protect.SealedPreload(c.method, c.params) ||"
	errorPageAdmit := "if false ||"
	return []rnMutation{
		{
			name:    "navigation-unheld-for-lagging-report",
			edits:   []rnEdit{{"guard_page.go", "if v, wait := g.sealedURLNavigationHoldLocked(c); wait {", "if v, wait := g.sealedURLNavigationHoldLocked(c); wait && false {"}},
			run:     "^TestRecoveryNavRouteSeesNavigationAfterLaggingReport$",
			failing: "TestRecoveryNavRouteSeesNavigationAfterLaggingReport",
		},
		{
			name:    "outlived-fence-uses-local-text",
			edits:   []rnEdit{{"sealed.go", "if reason, ok := g.o.SessionChangedReason(); ok {", "if reason, ok := g.o.SessionChangedReason(); false && ok {"}},
			run:     "^TestRecoveryNavSealedFenceRefusal$/^document-changed$",
			failing: "TestRecoveryNavSealedFenceRefusal/document-changed",
		},
		{
			name:    "projected-root-loses-chromium-error-origin",
			edits:   []rnEdit{{"sealed.go", "Result: result})}", "Result: json.RawMessage(strings.ReplaceAll(string(result), `\"securityOrigin\":\"://\"`, `\"securityOrigin\":\"\"`))})}"}},
			run:     "^TestRecoveryNavProvableErrorRoot$/^Page.getFrameTree$",
			failing: "TestRecoveryNavProvableErrorRoot/Page.getFrameTree",
		},
		{
			name:    "sealed-tree-reply-forwarded-unprojected",
			edits:   []rnEdit{{"sealed.go", "result, ok := g.o.SealedTree(call.method, t.id, doc.loader, url, doc.failed, read, m.Result)", "result, ok := m.Result, url+read != \"\""}},
			run:     "^TestRecoveryNavSealedTree$/^projected$/^Page.getResourceTree$/^nil-params$",
			failing: "TestRecoveryNavSealedTree/projected/Page.getResourceTree/nil-params",
		},
		{
			name:    "sealed-tree-reply-path-bypassed",
			edits:   []rnEdit{{"guard_browser.go", "if meta.sealedTree != nil {", "if false {"}},
			run:     "^TestRecoveryNavSealedTree$/^projected$/^Page.getFrameTree$/^nil-params$",
			failing: "TestRecoveryNavSealedTree/projected/Page.getFrameTree/nil-params",
		},
		{
			name:    "sealed-tree-loader-change-unchecked",
			edits:   []rnEdit{{"sealed.go", "case now != doc:", "case false:"}},
			run:     "^TestRecoveryNavSealedTree$/^loader-change$/^old$/^Page.getFrameTree$",
			failing: "TestRecoveryNavSealedTree/loader-change/old/Page.getFrameTree",
		},
		{
			name:    "unpinned-sealed-root-forwarded",
			edits:   []rnEdit{{"guard_browser.go", "if g.treeRootSealedLocked(t, m.Result) {", "if false {"}},
			run:     "^TestRecoveryNavTreeAnswerEvidence$/^unpinned-sealed-root-refused$",
			failing: "TestRecoveryNavTreeAnswerEvidence/unpinned-sealed-root-refused",
		},
		{
			name:    "pinned-protected-origin-ignored",
			edits:   []rnEdit{{"sealed.go", "if protected, _ := g.treeRootVerdictLocked(t, m.Result); protected {", "if protected, _ := g.treeRootVerdictLocked(t, m.Result); protected && false {"}},
			run:     "^TestRecoveryNavTreeAnswerEvidence$/^pinned-protected-origin-consumed$",
			failing: "TestRecoveryNavTreeAnswerEvidence/pinned-protected-origin-consumed",
		},
		{
			name:    "pin-counts-repeated-reports",
			edits:   []rnEdit{{"sealed.go", "t.sealGen, t.popupVerdict}", "t.sealGen + t.documentRevision, t.popupVerdict}"}},
			run:     "^TestRecoveryNavSealedTreeCorroboration$/^both$",
			failing: "TestRecoveryNavSealedTreeCorroboration/both",
		},
		{
			name:    "replacement-reports-not-coalesced",
			edits:   []rnEdit{{"frameparents.go", "if sealReplacement(m) && g.noteOpenedReportLocked(t, m.SessionID) {", "if sealReplacement(m) {"}},
			run:     "^TestRecoveryNavSealedTreeReplacement$/^guard-first$",
			failing: "TestRecoveryNavSealedTreeReplacement/guard-first",
		},
		{
			name:    "replacement-never-invalidates",
			edits:   []rnEdit{{"frameparents.go", "if sealReplacement(m) && g.noteOpenedReportLocked(t, m.SessionID) {", "if false {"}},
			run:     "^TestRecoveryNavSealedTreeReplacement$/^second-replacement$",
			failing: "TestRecoveryNavSealedTreeReplacement/second-replacement",
		},
		{
			name:    "replacement-generation-ignores-new-sessions",
			edits:   []rnEdit{{"sealed.go", "\tif n <= t.replaced {\n\t\treturn false\n\t}\n", "\tif n <= t.replaced+1 {\n\t\treturn false\n\t}\n"}},
			run:     "^TestRecoveryNavSealedTreeReplacement$/^client-only-after-read$",
			failing: "TestRecoveryNavSealedTreeReplacement/client-only-after-read",
		},
		{
			name:    "every-observation-is-a-new-document",
			edits:   []rnEdit{{"sealed.go", "UnreachableURL: f.UnreachableURL}); id != t.sealIdentity {", "UnreachableURL: f.UnreachableURL}); id != t.sealIdentity || true {"}},
			run:     "^TestRecoveryNavSealedTreeGeneration$/^snapshot-then-first-commit$",
			failing: "TestRecoveryNavSealedTreeGeneration/snapshot-then-first-commit",
		},
		{
			name:    "restore-not-a-replacement",
			edits:   []rnEdit{{"sealed.go", `p.Type == "BackForwardCacheRestore"`, `p.Type == "never"`}},
			run:     "^TestRecoveryNavSealedTreeGeneration$/^same-loader-restore$",
			failing: "TestRecoveryNavSealedTreeGeneration/same-loader-restore",
		},
		{
			name:    "identity-ignores-failed-destination",
			edits:   []rnEdit{{"sealed.go", "UnreachableURL: f.UnreachableURL}); id != t.sealIdentity {", "UnreachableURL: \"\"}); id != t.sealIdentity {"}},
			run:     "^TestRecoveryNavSealedTreeGeneration$/^seal-a-b-a$",
			failing: "TestRecoveryNavSealedTreeGeneration/seal-a-b-a",
		},
		{
			name:    "answer-facts-unchecked",
			edits:   []rnEdit{{"sealed.go", "\t\treturn refuse(\"answer contradicts the pinned document\")\n", ""}},
			run:     "^TestRecoveryNavSealedTreeGeneration$/^answer-contradicts-pin$",
			failing: "TestRecoveryNavSealedTreeGeneration/answer-contradicts-pin",
		},
		{
			name:    "unplaceable-unpinned-root-forwarded",
			edits:   []rnEdit{{"guard_browser.go", "\tif _, ok := treeRootOf(t, m.Result); !ok {\n\t\treturn browserVerdict{forward: refusal(*m.ID, m.SessionID, refusedTarget)}\n\t}\n", ""}},
			run:     "^TestRecoveryNavSealedTreeUnplaceable$/^unpinned$/^other-root$",
			failing: "TestRecoveryNavSealedTreeUnplaceable/unpinned/other-root",
		},
		{
			name:    "reverification-not-held",
			edits:   []rnEdit{{"sealed.go", "\t\tg.sealedTreeHolds[callKey{m.SessionID, *m.ID}] = heldSealedTree{call, *m}\n\t\treturn browserVerdict{}\n", "\t\treturn refuse(\"no longer sealed\")\n"}},
			run:     "^TestRecoveryNavSealedTreeReverification$/^confirmed$",
			failing: "TestRecoveryNavSealedTreeReverification/confirmed",
		},
		{
			name:    "held-answer-released-unchecked",
			edits:   []rnEdit{{"sealed.go", "\t\tm := h.m\n\t\tv := g.sealedTreeReplyLocked(&m, h.call)\n", "\t\tm := h.m\n\t\tv := browserVerdict{forward: encode(m)}\n"}},
			run:     "^TestRecoveryNavSealedTreeReverification$/^confirm-failed$",
			failing: "TestRecoveryNavSealedTreeReverification/confirm-failed",
		},
		{
			name:    "teardown-keeps-holds",
			edits:   []rnEdit{{"guard.go", "\t\t\tdelete(g.sealedTreeHolds, k)\n", "\t\t\t_ = k\n"}},
			run:     "^TestRecoveryNavSealedTreeReverification$/^detached-while-held$",
			failing: "TestRecoveryNavSealedTreeReverification/detached-while-held",
		},
		{
			name:    "publication-uses-tree-exception",
			edits:   []rnEdit{{"sealed.go", "\tcase g.leaseFrameReads || g.frameLockLocked(t.id, false):\n", "\tcase g.leaseFrameReads || g.frameLockLocked(t.id, true):\n"}},
			run:     "^TestRecoveryNavSealedTreeLockAfterAdmission$",
			failing: "TestRecoveryNavSealedTreeLockAfterAdmission",
		},
		{
			name:    "teardown-keeps-pins",
			edits:   []rnEdit{{"guard.go", "\t\t\tdelete(g.sealedTrees, k)\n", "\t\t\t_ = k\n"}},
			run:     "^TestRecoveryNavSealedTreeTeardown$/^session-detached$",
			failing: "TestRecoveryNavSealedTreeTeardown/session-detached",
		},
		{
			name:    "pins-unbounded",
			edits:   []rnEdit{{"sealed.go", " || len(g.sealedTrees)+len(g.sealedTreeHolds) >= maxSealedTrees", ""}},
			run:     "^TestRecoveryNavSealedTreeTeardown$/^bounded$",
			failing: "TestRecoveryNavSealedTreeTeardown/bounded",
		},
		{
			name:    "sealed-gate-uses-tree-exception",
			edits:   []rnEdit{{"sealed.go", "g.frameLockLocked(t.id, false) || len(c.params)", "g.frameLockLocked(t.id, true) || len(c.params)"}},
			run:     "^TestRecoveryNavSealedTreeFrameLock$/^Page.getFrameTree$",
			failing: "TestRecoveryNavSealedTreeFrameLock/Page.getFrameTree",
		},
		{
			name:    "storage-key-reply-unclassified",
			edits:   []rnEdit{{"guard_page.go", "\tcase \"Storage.getStorageKeyForFrame\":\n\t\treturn kindStorageKey\n", ""}},
			run:     "^TestRecoveryNavStorageKeyReply$/^published-malformed$",
			failing: "TestRecoveryNavStorageKeyReply/published-malformed",
		},
		{
			name:    "frame-tree-pin-skipped",
			edits:   []rnEdit{{"sealed.go", "if !protect.SealedTreeRead(c.method) || g.sealedSessionLocked(c.session) == nil {", "if !protect.SealedTreeRead(c.method) || g.sealedSessionLocked(c.session) == nil || c.method == \"Page.getFrameTree\" {"}},
			run:     "^TestRecoveryNavReadsKeepConfirmGate$/^frame-tree$/^settle$/^after-confirm$",
			failing: "TestRecoveryNavReadsKeepConfirmGate/frame-tree/settle/after-confirm",
		},
		{
			name:    "sealed-tree-params-admitted",
			edits:   []rnEdit{{"sealed.go", " || len(c.params) != 0", ""}},
			run:     "^TestRecoveryNavSealedTree$/^params-refused$/^Page.getFrameTree$",
			failing: "TestRecoveryNavSealedTree/params-refused/Page.getFrameTree",
		},
		{
			name:    "sealed-tree-on-unsealed-root",
			edits:   []rnEdit{{"navguard.go", "if protect.SealedTreeRead(c.method) && g.sealedSessionLocked(c.session) != nil {", "if protect.SealedTreeRead(c.method) {"}},
			run:     "^TestRecoveryNavSealedTree$/^unsealed$/^Page.getResourceTree$",
			failing: "TestRecoveryNavSealedTree/unsealed/Page.getResourceTree",
		},
		{
			name:    "exemption-removed",
			edits:   []rnEdit{{"navguard.go", "if g.sealedSessionLocked(c.session) != nil &&", "if g.sealedSessionLocked(c.session)!=nil && c.method==\"Page.navigate\" {return refusedErrorPage}; if g.sealedSessionLocked(c.session) != nil &&"}},
			run:     "^TestRecoveryNavOrderMatrix$/^navigate-away$/^fail$/^after-confirmError$/^relay$",
			failing: "TestRecoveryNavOrderMatrix/navigate-away/fail/after-confirmError/relay",
		},
		{
			name:    "sealed-metadata-checks-removed",
			edits:   []rnEdit{{"sealed.go", "if t == nil || !protect.SealedTreeRead(c.method) {", "if true {"}},
			run:     "^TestRecoveryNavSealedTree$/^params-refused$/^Page.getResourceTree$",
			failing: "TestRecoveryNavSealedTree/params-refused/Page.getResourceTree",
		},
		{
			name:    "sealed-history-refused",
			edits:   []rnEdit{{"navguard.go", "if g.sealedSessionLocked(c.session) != nil &&", "if g.sealedSessionLocked(c.session)!=nil && c.method==\"Page.getNavigationHistory\" {return refusedErrorPage}; if g.sealedSessionLocked(c.session) != nil &&"}},
			run:     "^TestRecoveryNavReadsKeepConfirmGate$/^navigation-history$/^settle$/^after-clientCommit$",
			failing: "TestRecoveryNavReadsKeepConfirmGate/navigation-history/settle/after-clientCommit",
		},
		{
			name:    "exemption-ignores-guard-loss",
			edits:   []rnEdit{{"navguard.go", health, "\tnt := g.errorPageNavLocked(c.session)\n\treturn nt != nil\n"}},
			run:     "^TestRecoveryNavGuardLostStaysRefused$/^reload$/^confirm-failed$",
			failing: "TestRecoveryNavGuardLostStaysRefused/reload/confirm-failed",
		},
		{
			name:    "exemption-on-any-page",
			edits:   []rnEdit{{"navguard.go", health, "\ts, ok := g.sessions[c.session]\n\tif !ok {\n\t\treturn false\n\t}\n\tnt, ok := g.navTargets[s.target]\n\treturn ok && nt.done && !nt.failed\n"}},
			run:     "^TestRecoveryNavOrdinaryTwin$/^ordinary-page/navigate-away$",
			failing: "TestRecoveryNavOrdinaryTwin/ordinary-page/navigate-away",
		},
		{
			name:    "error-page-methods-widened-to-navigation-controls",
			edits:   []rnEdit{{"navguard.go", errorPageRefusal, "if !navigationControls[c.method] && !protect.SealedCommandAllowed(c.method) ||"}},
			run:     "^TestRecoveryNavReadsKeepConfirmGate$/^reset-history$/^settle$/^after-confirm$",
			failing: "TestRecoveryNavReadsKeepConfirmGate/reset-history/settle/after-confirm",
		},
		{
			name:    "lookup-drops-session-check",
			edits:   []rnEdit{{"navguard.go", "func (g *guard) errorPageNavLocked(sessionID string) *navTarget {\n\ts, ok := g.sessions[sessionID]\n\tif !ok {\n\t\treturn nil\n\t}\n\tnt, ok := g.navTargets[s.target]", "func (g *guard) errorPageNavLocked(sessionID string) *navTarget {\n\ts, ok := g.sessions[sessionID]\n\tif !ok { return &navTarget{} }\n\tnt, ok := g.navTargets[s.target]"}},
			run:     "^TestRecoveryNavUnknownLookup$/^unknown-session$/^navigate-away$",
			failing: "TestRecoveryNavUnknownLookup/unknown-session/navigate-away",
		},
		{
			name:    "lookup-drops-target-check",
			edits:   []rnEdit{{"navguard.go", "if !ok || (!g.o.Loaded(nt.errorURL) && !g.blankProtectedRecoveryLocked(nt)) {", "if !ok { return &navTarget{} }; if !g.o.Loaded(nt.errorURL) && !g.blankProtectedRecoveryLocked(nt) {"}},
			run:     "^TestRecoveryNavUnknownLookup$/^target-without-nav-guard$/^reload$",
			failing: "TestRecoveryNavUnknownLookup/target-without-nav-guard/reload",
		},
		{
			name:    "error-page-refusal-removed",
			edits:   []rnEdit{{"navguard.go", errorPageRefusal, errorPageAdmit}},
			run:     "^TestRecoveryNavContentStaysRefused$/^evaluate$/^settle$/^after-confirm$",
			failing: "TestRecoveryNavContentStaysRefused/evaluate/settle/after-confirm",
		},
		{
			name:    "content-refusal-removed",
			edits:   []rnEdit{{"navguard.go", errorPageRefusal, errorPageAdmit}, {"conformance.go", "\t\treturn \"\"\n\t}\n\treturn refusedHistory\n}\n", "\t\treturn \"\"\n\t}\n\treturn \"\"\n}\n"}},
			run:     "^TestRecoveryNavContentStaysRefused$/^screenshot$/^fail$/^before-started$",
			failing: "TestRecoveryNavContentStaysRefused/screenshot/fail/before-started",
		},
	}
}

func TestCDPRecoveryNavMutations(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	regression := filepath.Join(root, "test/integration/testdata/recoverynav/regression.go")
	for _, m := range rnMutations() {
		t.Run(m.name, func(t *testing.T) {
			scratch := t.TempDir()
			replacements := map[string]string{filepath.Join(root, "internal/caps/cdp/recovery_nav_edges_test.go"): regression}
			for _, e := range m.edits {
				src := filepath.Join(root, "internal/caps/cdp", e.file)
				raw, err := os.ReadFile(src)
				if err != nil {
					t.Fatal(err)
				}
				text := string(raw)
				if strings.Count(text, e.from) != 1 {
					t.Fatalf("mutation %s: anchor must occur once in %s:\n%s", m.name, e.file, e.from)
				}
				mutant := filepath.Join(scratch, "mutation_"+e.file)
				if err := os.WriteFile(mutant, []byte(strings.Replace(text, e.from, e.to, 1)), 0600); err != nil {
					t.Fatal(err)
				}
				replacements[src] = mutant
			}
			overlay := rnOverlay(t, scratch, replacements)
			ctx, cancel := context.WithTimeout(t.Context(), 120*time.Second)
			defer cancel()
			command := exec.CommandContext(ctx, "go", "test", "-count=1", "-v", "-overlay", overlay, "-run", m.run, "./internal/caps/cdp")
			command.Dir = root
			output, err := command.CombinedOutput()
			if err == nil {
				t.Fatalf("mutation %s must make %s red; got green\n%s", m.name, m.failing, output)
			}
			if !strings.Contains(string(output), "--- FAIL: "+m.failing+" ") {
				t.Fatalf("mutation %s did not fail %s\n%s", m.name, m.failing, output)
			}
		})
	}
}
