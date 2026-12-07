package integration

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCDPConsolePublication(t *testing.T) {
	suite := protectOverlayRun{pkg: "./internal/caps/cdp", file: "internal/caps/cdp/console_test.go", regress: "test/integration/testdata/recoverynav/console.go", extra: map[string]string{"internal/caps/cdp/consoleorders_test.go": "test/integration/testdata/recoverynav/consoleorders.go", "internal/caps/cdp/rn_test.go": "test/integration/testdata/recoverynav/regression.go", "internal/caps/cdp/binding_test.go": "test/integration/testdata/recoverynav/binding.go"}, run: "^TestConsole(Publication|SetupTree)$"}
	if out, err := protectOverlay(t, suite, nil, nil); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, m := range []struct{ name, file, from, to, row string }{
		{"DropConsoleBetweenOpenedReports", "consoledefault.go", "g.holdOpenedConsoleLocked(m, data)", "_ = data", "hosted-unlock"},
		{"SkipDispatch", "guard_browser.go", "if consoleMethod(m.Method) {", "if false {", "unannounced"},
		{"SkipClientWrite", "sealedpayload.go", "if consoleMethod(method) &&", "if false && consoleMethod(method) &&", "write-after-commit"},
		{"ReuseSessionID", "consolepublication.go", " || r.session != g.sessions[sid]", "", "replaced-session"},
		{"TrustTargetContext", "consolepublication.go", "r, ok := c.console[sid]", "if c != nil {return true}; r, ok := c.console[sid]", "different-session"},
		{"AssumeMissingFrameIsRoot", "consolepublication.go", "r.frame = g.consoleCandidateLocked(t, c.AuxData.FrameID)", "if c.AuxData.FrameID == \"\" { c.AuxData.FrameID = t.id; w.frame = t.id }; r.frame = g.consoleCandidateLocked(t, c.AuxData.FrameID)", "missing-frame"},
		{"ExceptionUsesTopLevel", "consolepublication.go", "g.consoleContextLocked(t, sid, id(details))", "(details != nil && g.consoleContextLocked(t, sid, id(p)))", "unknown-details"},
		{"IgnoreExtraTopContext", "consolepublication.go", "(!top || g.consoleContextLocked(t, sid, id(p)))", "(!top || top)", "unknown-top"},
		{"DisableSetupGate", "consolepublication.go", " || !nt.done", "", "setup"},
		{"WithdrawAtStart", "consolepublication.go", "g.consoleFrameLocked(t, c.frame, true)", "g.consoleFrameLocked(t, c.frame, false)", "old-document"},
		{"ForgetContinuingRealm", "consoledefault.go", "first := prior.open.report", "clear(t.console.realms); first := prior.open.report", "opened-ordinary"},
		{"KeepClearedRealm", "worlds.go", "delete(realm.console, session)", "_ = realm", "opened-after-clear"},
		{"ClearOtherSessions", "worlds.go", "delete(realm.console, session)", "clear(realm.console)", "client-first"},
		{"TrustProtectedRootOrigin", "consoleroot.go", " || contextOriginProtected(g.o, d.SecurityOrigin)", "", "protected-root-evidence"},
		{"TrustOpaqueRootDefault", "consoleroot.go", "return f.placeholder ||", "return true ||", "opaque-default-on-http"},
		{"IgnoreOwnerRecheck", "consoleframes.go", "if !g.consoleOwnerUsableLocked(t) {", "if false {", "owner-lock-after-placement"},
		{"CreatePendingPlaceholder", "consoledefault.go", " && nt.navigationURL == \"\" && !nt.unsure", "", "placeholder-while-pending"},
		{"CountRestoreCopiesAsCommits", "consoledefault.go", "if match && restore &&", "if false && match && restore &&", "same-loader-restore-copies"},
		{"IgnoreReplacement", "consolepublication.go", "g.consoleFrameLocked(t, c.frame, true) == r.frame", "g.consoleFrameLocked(t, c.frame, true) != nil", "child-commit"},
		{"TrustClientPlacement", "consoleframes.go", "if !private || nt == nil", "if nt == nil", "client-attach-only"},
		{"RequireLoaderOnAttach", "consoleframes.go", "(attach || d.LoaderID", "(false && attach || d.LoaderID", "initial-blank"},
		{"RejectOpaqueChild", "consoleframes.go", " || opaque)", " || false && opaque)", "sandbox"},
		{"IgnoreOwnerTarget", "consoleframes.go", " || g.targets[d.ID] != nil && !g.targets[d.ID].gone", "", "foreign-target"},
		{"TrustUnknownWorkerOwner", "consoleframes.go", "if owner == nil || g.consoleFrameLocked(owner, id, true) == nil", "if owner == nil {continue}; if g.consoleFrameLocked(owner, id, true) == nil", "unknown-owner"},
		{"IgnoreWorkerWitness", "consoleframes.go", " || !g.verifiedOwnOrdinaryLocked(t)", "", "lost-worker"},
		{"RequirePageForWorker", "consolepublication.go", "return r.worker == g.navTargets[t.id] && g.consoleWorkerLocked(t)", "return false", "worker"},
		{"IgnoreLegacyChild", "consolepublication.go", "for id := range t.console.frames {", "for id := range t.console.frames { if id != t.id {continue}", "legacy-incomplete"},
		{"IgnoreIncompleteFrameTable", "consolepublication.go", "if t.console.full ||", "if ", "legacy-overflow"},
		{"IgnoreSealAndContentLock", "consolepublication.go", " || g.sealedSessionLocked(sid) != nil || g.lockedContentEventsLocked(sid)", "", "gate-seal"},
		{"IgnoreContentLock", "consolepublication.go", " || g.lockedContentEventsLocked(sid)", "", "gate-lock"},
		{"IgnoreProtectedExecution", "consolepublication.go", " || t.executingProtected", "", "gate-protected"},
		{"RejectClientFirstRealm", "consolepublication.go", "if r.frame == nil || r.frame.navigating", "if r.frame == nil || !r.frame.verified || r.frame.navigating", "client-first"},
		{"KeepPendingOnStop", "consoleframes.go", "g.consoleStopLocked(m)", "_ = m", "uncommitted-stop"},
		{"RequireWorkerOpener", "consoleframes.go", "if t.typ != \"worker\" {", "if false {", "shared_worker"},
		{"TrustLegacyWorkerID", "consolepublication.go", "if worker == nil || worker.ctx != t.ctx", "if worker == nil {return true}; if worker.ctx != t.ctx", "worker-entry"},
	} {
		t.Run(m.name, func(t *testing.T) {
			t.Parallel()
			file := filepath.Join("internal/caps/cdp", m.file)
			source, err := os.ReadFile(filepath.Join("../..", file))
			if err != nil {
				t.Fatal(err)
			}
			if strings.Count(string(source), m.from) != 1 {
				t.Fatalf("%s: nonunique anchor", file)
			}
			run := suite
			run.run = "^TestConsolePublication$/^" + m.row + "$"
			out, err := protectOverlay(t, run, nil, map[string]string{file: strings.Replace(string(source), m.from, m.to, 1)})
			if err == nil || !strings.Contains(out, "--- FAIL: TestConsolePublication/"+m.row+" ") {
				t.Fatalf("mutant did not fail its row: %v\n%s", err, out)
			}
		})
	}
}
