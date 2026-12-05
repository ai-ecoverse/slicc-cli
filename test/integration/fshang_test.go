package integration

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

const (
	fenceHangFixture     = "test/integration/testdata/fshang/hang.go"
	fenceHangTest        = "internal/caps/fs/fshang_test.go"
	fenceHangPkg         = "./internal/caps/fs"
	fenceHangFirst       = "TestFenceHangFirstWalk"
	fencePortableFixture = "test/integration/testdata/fshang/portable.go"
	fencePortableTest    = "internal/caps/fs/fsportable_test.go"
	fencePortableRow     = "TestFenceRefusesWhileAScanHangs"
	liveHangFixture      = "test/integration/testdata/fshang/livecaps.go"
	liveHangTest         = "cmd/slicc/livecaps_hang_test.go"
	liveHangPkg          = "./cmd/slicc"
	capsHangFixture      = "test/integration/testdata/fshang/tui.go"
	capsHangTest         = "internal/tui/caps_hang_test.go"
	capsHangPkg          = "./internal/tui"
)

var liveHangRows = []string{
	"TestLiveApplyReducesAtOnce",
	"TestLiveApplyCommitsToTheServingGeneration",
	"TestLiveApplyReachesAGenerationWithoutFolders",
	"TestLiveApplyWidensOnlyTheAdmittedRoot",
	"TestLiveApplyKeepsWhatWasAdmitted",
	"TestLiveRestoreRefusesATakenName",
}

var capsHangRows = []string{"TestCapsShowWhatWasApplied", "TestCapsEditRestrictsWithoutACheck"}

var fenceHangRows = []string{
	"TestFenceHangRefusesEveryLookup",
	"TestFenceHangStartsOneWalk",
	"TestFenceHangBudget/slow",
	"TestFenceHangBudget/hung",
	"TestFenceHangKeepsLearnedTargets",
	"TestFenceHangPublicationWaitsForAdmittedOps",
	"TestFenceHangReleaseFreesWithoutAttributes",
	"TestFenceHangStopsStreamsInFlight/read",
	"TestFenceHangStopsStreamsInFlight/write",
	"TestFenceHangStopsStreamsInFlight/list",
	"TestFenceHangHoldsWatchChanges",
	"TestFenceHangWatchCloseDropsHeldChange/closed",
	"TestFenceHangWatchCloseDropsHeldChange/lost",
	"TestFenceHangRefusesMountsItCannotCheck",
}

type fenceHangMutation struct {
	name, file, anchor, replacement, row string
}

var fenceHangMutations = []fenceHangMutation{
	{"UnknownShared", "internal/caps/fs/fence.go", "\tcase <-w.expired:\n\t\tif w.ended() {\n\t\t\treturn nil\n\t\t}\n\t\treturn fail(\"EAGAIN\", pendingMessage)\n", "\tcase <-w.expired:\n\t\treturn nil\n", "TestFenceHangRefusesEveryLookup"},
	{"NoBudget", "internal/caps/fs/fence.go", "time.AfterFunc(linkedWait, w.lapse)", "time.AfterFunc(time.Hour, w.lapse)", "TestFenceHangBudget/hung"},
	{"ShortBudget", "internal/caps/fs/fence.go", "linkedWait     = 5 * time.Second", "linkedWait     = time.Second", "TestFenceHangBudget/slow"},
	{"WalkPerLookup", "internal/caps/fs/fence.go", "\tif scan.walk == nil {\n", "\tif true {\n", "TestFenceHangStartsOneWalk"},
	{"ForgetLearned", "internal/caps/fs/fence.go", "\tgrown := false\n", "\tscan.learned, scan.keys = map[string]bool{}, nil\n\tgrown := false\n", "TestFenceHangKeepsLearnedTargets"},
	{"PublishBeforeAdmittedOps", "internal/caps/fs/fence.go", "\t\tgate.Lock()\n\t\tpublished.Store(set)\n", "\t\tpublished.Store(set)\n\t\tgate.Lock()\n", "TestFenceHangPublicationWaitsForAdmittedOps"},
	{"ReleaseRefused", "internal/caps/fs/server.go", "\tcase err != nil && opOK && op == \"release\":\n\t\terr = s.forget(st, a)\n", "", "TestFenceHangReleaseFreesWithoutAttributes"},
	{"ReleaseShowsAttributes", "internal/caps/fs/server.go", "\t\terr = s.forget(st, a)\n", "\t\terr = s.dispatch(st, a, op, opOK)\n", "TestFenceHangReleaseFreesWithoutAttributes"},
	{"ReleaseKeepsDescriptor", "internal/caps/fs/ops.go", "\th.shut()\n\tif err := st.Accept(empty{}); err != nil {", "\t_ = h\n\tif err := st.Accept(empty{}); err != nil {", "TestFenceHangReleaseFreesWithoutAttributes"},
	{"ReadChunkUnchecked", "internal/caps/fs/io.go", "\t\tif err := refresh(); err != nil {\n\t\t\treturn err\n\t\t}\n\t\tif err := h.refused(); err != nil {\n", "\t\t_ = refresh()\n\t\tif err := h.refused(); err != nil {\n", "TestFenceHangStopsStreamsInFlight/read"},
	{"WriteChunkUnchecked", "internal/caps/fs/io.go", "\tif err := refresh(); err != nil {\n\t\treturn 0, err\n\t}\n", "\t_ = refresh()\n", "TestFenceHangStopsStreamsInFlight/write"},
	{"ListBatchUnchecked", "internal/caps/fs/io.go", "\tif err := refresh(); err != nil {\n\t\treturn nil, true, err\n\t}\n", "\t_ = refresh()\n", "TestFenceHangStopsStreamsInFlight/list"},
	{"NotesNotHeld", "internal/caps/fs/watch.go", "set, ok := settled(quit)", "set, ok := current(), true", "TestFenceHangHoldsWatchChanges"},
	{"CloseKeepsHeldChange", "internal/caps/fs/watch.go", "\tf.closed = true\n\tf.bumpLocked()\n", "\tf.closed = true\n\tf.gen++\n", "TestFenceHangWatchCloseDropsHeldChange/closed"},
	{"LostKeepsHeldChange", "internal/caps/fs/watch.go", "!f.closed {\n\t\t\tf.bumpLocked()", "!f.closed {\n\t\t\tf.gen++", "TestFenceHangWatchCloseDropsHeldChange/lost"},
	{"MountsUnchecked", "internal/caps/fs/mount.go", "if err := Check(root); err != nil {", "if err := Check(root); errors.Is(err, ErrFenced) {", "TestFenceHangRefusesMountsItCannotCheck"},
	{"AddUnchecked", "internal/caps/fs/mounts.go", "\tif err := Check(m.Root); err != nil {\n\t\treturn err\n\t}\n\treturn s.insert(m)\n", "\treturn s.insert(m)\n", "TestFenceHangRefusesMountsItCannotCheck"},
	{"ReductionsNotServed", "cmd/slicc/livecaps.go", "lc.commitLocked(serving, kept)", "lc.commitLocked(nil, kept)\n\t_ = serving", "TestLiveApplyReducesAtOnce"},
	{"FallbackLoadsAgain", "cmd/slicc/open.go", "\tif f.loaded != nil {\n\t\treturn *f.loaded\n\t}\n", "", "TestLiveApplyReducesAtOnce"},
	{"CommitToTheFirstServer", "cmd/slicc/livecaps.go", "lc.commitLocked(lc.fs, append(mounts, added...))", "lc.commitLocked(serving, append(mounts, added...))", "TestLiveApplyCommitsToTheServingGeneration"},
	{"ReresolveUnchanged", "cmd/slicc/livecaps.go", "\t\tif i < 0 {\n\t\t\twanted = append(wanted, f)", "\t\tif i < 0 || f.Name != \"\" {\n\t\t\twanted = append(wanted, f)", "TestLiveApplyKeepsWhatWasAdmitted"},
	{"ReportDraftPath", "cmd/slicc/livecaps.go", "out[i].Path, out[i].ReadOnly = mounts[j].Root, mounts[j].ReadOnly", "out[i].ReadOnly = mounts[j].ReadOnly", "TestLiveApplyKeepsWhatWasAdmitted"},
	{"EmptyGenerationMissed", "cmd/slicc/livecaps.go", "if lc.node != nil && !lc.fs.Live() {", "if lc.fs != nil && !lc.fs.Live() {", "TestLiveApplyReachesAGenerationWithoutFolders"},
	{"WidenByPathname", "cmd/slicc/livecaps.go", "if reason != \"\" || now.Root != m.Root {", "if _ = reason; false {", "TestLiveApplyWidensOnlyTheAdmittedRoot"},
	{"WidenWithoutCheck", "cmd/slicc/livecaps.go", "\tif err := hostfs.Check(now.Root); err != nil {\n\t\t_, why := hostfs.Refusal(err)\n\t\treturn why\n\t}\n\treturn \"\"\n", "\treturn \"\"\n", "TestLiveApplyWidensOnlyTheAdmittedRoot"},
	{"RestoreTakesATakenName", "cmd/slicc/livecaps.go", "\t\tif slices.ContainsFunc(mounts, func(o hostfs.Mount) bool { return o.Name == m.Name }) {\n", "\t\tif false {\n", "TestLiveRestoreRefusesATakenName"},
	{"DraftKept", "internal/tui/caps.go", "m.settings = m.cfg.Apply(m.settings.clone(), relink).clone()", "m.cfg.Apply(m.settings.clone(), relink)", "TestCapsShowWhatWasApplied"},
	{"EditAlwaysChecked", "internal/tui/caps.go", "if !m.shared(root, name, ro) {", "if true {", "TestCapsEditRestrictsWithoutACheck"},
	{"EditNeverChecked", "internal/tui/caps.go", "(readonly || !f.ReadOnly)", "true", "TestCapsEditRestrictsWithoutACheck"},
}

func (mu *fenceHangMutation) pkg() string {
	switch {
	case strings.HasPrefix(mu.row, "TestLive"):
		return liveHangPkg
	case strings.HasPrefix(mu.row, "TestCaps"):
		return capsHangPkg
	}
	return fenceHangPkg
}

func fenceHangRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func fenceHangOverlay(t *testing.T, root string, mu *fenceHangMutation) string {
	t.Helper()
	scratch := t.TempDir()
	replace := map[string]string{
		filepath.Join(root, fenceHangTest): filepath.Join(root, fenceHangFixture),
		filepath.Join(root, liveHangTest):  filepath.Join(root, liveHangFixture),
		filepath.Join(root, capsHangTest):  filepath.Join(root, capsHangFixture),
	}
	if mu != nil {
		data, err := os.ReadFile(filepath.Join(root, mu.file))
		if err != nil {
			t.Fatal(err)
		}
		if n := strings.Count(string(data), mu.anchor); n != 1 {
			t.Fatalf("%s: anchor occurs %d times in %s", mu.name, n, mu.file)
		}
		mutated := filepath.Join(scratch, "mutated.go")
		if err := os.WriteFile(mutated, []byte(strings.Replace(string(data), mu.anchor, mu.replacement, 1)), 0o600); err != nil {
			t.Fatal(err)
		}
		replace[filepath.Join(root, mu.file)] = mutated
	}
	data, err := json.Marshal(map[string]any{"Replace": replace})
	if err != nil {
		t.Fatal(err)
	}
	overlay := filepath.Join(scratch, "overlay.json")
	if err := os.WriteFile(overlay, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return overlay
}

func fenceHangChild(t *testing.T, ctx context.Context, root, overlay, pkg string, env []string, args ...string) ([]byte, error) {
	t.Helper()
	cmd := exec.CommandContext(ctx, "go", append([]string{"test", "-count=1", "-overlay", overlay, "-v"}, append(args, pkg)...)...)
	cmd.Dir = root
	cmd.Env = append(os.Environ(), env...)
	return cmd.CombinedOutput()
}

var fenceHangResult = regexp.MustCompile(`(?m)^\s*--- (PASS|FAIL|SKIP): (TestFenceHang\S+) \(`)

func TestFenceHangRows(t *testing.T) {
	root := fenceHangRoot(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	out, err := fenceHangChild(t, ctx, root, fenceHangOverlay(t, root, nil), fenceHangPkg, nil, "-race", "-run", "^TestFenceHang", "-skip", "^"+fenceHangFirst+"$")
	if err != nil {
		t.Fatalf("fence hang rows: %v, context: %v\n%s", err, ctx.Err(), out)
	}
	results := map[string]string{}
	for _, m := range fenceHangResult.FindAllStringSubmatch(string(out), -1) {
		results[m[2]] = m[1]
	}
	for _, row := range fenceHangRows {
		if results[row] != "PASS" {
			t.Errorf("%s: got %q, want PASS", row, results[row])
		}
	}
	if t.Failed() {
		t.Log(string(out))
	}
}

func TestFenceHangFirstWalkRow(t *testing.T) {
	root := fenceHangRoot(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	out, err := fenceHangChild(t, ctx, root, fenceHangOverlay(t, root, nil), fenceHangPkg, []string{"SLICC_FENCE_FIRST_WALK=1"}, "-race", "-run", "^"+fenceHangFirst+"$")
	if err != nil || !strings.Contains(string(out), "--- PASS: "+fenceHangFirst+" (") {
		t.Fatalf("%s: %v, context: %v\n%s", fenceHangFirst, err, ctx.Err(), out)
	}
}

func fenceHangPasses(t *testing.T, pkg string, rows []string, overlay string, args ...string) {
	t.Helper()
	root := fenceHangRoot(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	out, err := fenceHangChild(t, ctx, root, overlay, pkg, nil, append(args, "-run", "^("+strings.Join(rows, "|")+")$")...)
	if err != nil {
		t.Fatalf("%s: %v, context: %v\n%s", pkg, err, ctx.Err(), out)
	}
	for _, row := range rows {
		if !strings.Contains(string(out), "--- PASS: "+row+" (") {
			t.Errorf("%s didn't pass", row)
		}
	}
	if t.Failed() {
		t.Log(string(out))
	}
}

func TestFenceHangLiveApplyRows(t *testing.T) {
	root := fenceHangRoot(t)
	fenceHangPasses(t, liveHangPkg, liveHangRows, fenceHangOverlay(t, root, nil), "-race")
}

func TestFenceHangCapsRows(t *testing.T) {
	root := fenceHangRoot(t)
	fenceHangPasses(t, capsHangPkg, capsHangRows, fenceHangOverlay(t, root, nil), "-race")
}

func TestFenceHangPortableRow(t *testing.T) {
	root := fenceHangRoot(t)
	data, err := json.Marshal(map[string]any{"Replace": map[string]string{filepath.Join(root, fencePortableTest): filepath.Join(root, fencePortableFixture)}})
	if err != nil {
		t.Fatal(err)
	}
	overlay := filepath.Join(t.TempDir(), "overlay.json")
	if err := os.WriteFile(overlay, data, 0o600); err != nil {
		t.Fatal(err)
	}
	fenceHangPasses(t, fenceHangPkg, []string{fencePortableRow}, overlay, "-race")
}

func TestFenceHangMutants(t *testing.T) {
	root := fenceHangRoot(t)
	for i := range fenceHangMutations {
		mu := &fenceHangMutations[i]
		t.Run(mu.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
			defer cancel()
			out, err := fenceHangChild(t, ctx, root, fenceHangOverlay(t, root, mu), mu.pkg(), nil, "-run", rowRun(mu.row))
			var exit *exec.ExitError
			if err != nil && !errors.As(err, &exit) {
				t.Fatalf("%s: %v\n%s", mu.name, err, out)
			}
			requireSingleRowFailure(t, ctx, mu.row, out, err)
		})
	}
}
