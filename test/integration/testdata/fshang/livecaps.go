package main

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	hostfs "github.com/ai-ecoverse/slicc-cli/internal/caps/fs"
	"github.com/ai-ecoverse/slicc-cli/internal/node"
	"github.com/ai-ecoverse/slicc-cli/internal/policy"
	"github.com/ai-ecoverse/slicc-cli/internal/tui"
)

func liveHangHome(t *testing.T) string {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{
		"HOME":                home,
		"USERPROFILE":         home,
		"LOCALAPPDATA":        filepath.Join(home, "Local"),
		"APPDATA":             filepath.Join(home, "Roaming"),
		"XDG_CONFIG_HOME":     filepath.Join(home, ".config"),
		"XDG_STATE_HOME":      filepath.Join(home, ".local", "state"),
		"SLICC_USER_DATA_DIR": "",
	} {
		t.Setenv(k, v)
	}
	ext, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return ext
}

func liveHangDirs(t *testing.T, ext string, names ...string) map[string]string {
	t.Helper()
	dirs := map[string]string{}
	for _, n := range names {
		dirs[n] = filepath.Join(ext, n)
		if err := os.MkdirAll(dirs[n], 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return dirs
}

func liveHangFolders(folders []tui.Folder) string {
	var out []string
	for _, f := range folders {
		state := "rw"
		switch {
		case f.Off:
			state = "off"
		case f.ReadOnly:
			state = "ro"
		}
		out = append(out, f.Name+"="+state)
	}
	slices.Sort(out)
	return strings.Join(out, " ")
}

func liveHangMounts(mounts []hostfs.Mount) string {
	var out []string
	for _, m := range mounts {
		state := "rw"
		if m.ReadOnly {
			state = "ro"
		}
		out = append(out, m.Name+"="+state)
	}
	slices.Sort(out)
	return strings.Join(out, " ")
}

type liveHang struct {
	release chan struct{}
	once    sync.Once
}

func liveHangScan(t *testing.T) *liveHang {
	t.Helper()
	h := &liveHang{release: make(chan struct{})}
	hostfs.SetInterleave(func(point, _ string) {
		if point == "scan" {
			<-h.release
		}
	})
	t.Cleanup(func() {
		hostfs.SetInterleave(nil)
		h.let()
	})
	time.Sleep(300 * time.Millisecond)
	return h
}

func (h *liveHang) let() { h.once.Do(func() { close(h.release) }) }

func liveHangRecorded(lc *liveCaps) []hostfs.Mount {
	lc.mu.Lock()
	defer lc.mu.Unlock()
	return slices.Clone(lc.mounts)
}

func liveHangNode(t *testing.T) *node.Node {
	t.Helper()
	return node.New(node.Config{Name: "live hang node", Version: "test", Policy: policy.Local(), Exit: true})
}

func liveHangServe(t *testing.T, lc *liveCaps) (*hostfs.Server, func()) {
	t.Helper()
	srv, closeMounts := lc.share(liveHangNode(t), func(string, ...any) {})
	t.Cleanup(closeMounts)
	return srv, closeMounts
}

type liveApplied struct {
	got   tui.Settings
	lines []string
}

func liveHangApply(lc *liveCaps, s tui.Settings, relink bool) chan liveApplied {
	done := make(chan liveApplied, 1)
	go func() {
		var mu sync.Mutex
		var lines []string
		got := lc.apply(s, relink, func(format string, a ...any) {
			mu.Lock()
			lines = append(lines, format)
			mu.Unlock()
		})
		mu.Lock()
		done <- liveApplied{got, lines}
		mu.Unlock()
	}()
	return done
}

func liveHangWait(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(2 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal(what)
		}
	}
}

func liveHangDone(t *testing.T, done chan liveApplied) liveApplied {
	t.Helper()
	select {
	case r := <-done:
		return r
	case <-time.After(15 * time.Second):
		t.Fatal("the change was never applied")
	}
	return liveApplied{}
}

func liveHangEdit(s tui.Settings, edit map[string]func(*tui.Folder), add ...tui.Folder) tui.Settings {
	s.Folders = slices.Clone(s.Folders)
	for i := range s.Folders {
		if f := edit[s.Folders[i].Name]; f != nil {
			f(&s.Folders[i])
		}
	}
	s.Folders = append(s.Folders, add...)
	return s
}

func readOnly(f *tui.Folder) { f.ReadOnly = true }

func writable(f *tui.Folder) { f.ReadOnly = false }

func turnOff(f *tui.Folder) { f.Off = true }

func liveHangRoots(mounts []hostfs.Mount) map[string]string {
	out := map[string]string{}
	for _, m := range mounts {
		out[m.Name] = m.Root
	}
	return out
}

func liveHangRelinked(lc *liveCaps) bool {
	select {
	case <-lc.relink:
		return true
	default:
		return false
	}
}

func TestLiveApplyReducesAtOnce(t *testing.T) {
	ext := liveHangHome(t)
	dirs := liveHangDirs(t, ext, "a", "b", "c", "d", "x")
	from := hostfs.Load([]string{dirs["a"] + ":a", dirs["b"] + ":b", dirs["c"] + ":c:ro", dirs["x"] + ":x"}, nil)
	if len(from) != 4 {
		t.Fatalf("before the hang: %v", from)
	}
	lc := newLiveCaps(computeFlags{}, from, false, 0)
	srv, _ := liveHangServe(t, lc)
	h := liveHangScan(t)
	done := liveHangApply(lc, liveHangEdit(lc.settings(false), map[string]func(*tui.Folder){
		"b": readOnly, "c": writable, "x": turnOff,
	}, tui.Folder{Path: dirs["d"], Name: "d"}), false)
	liveHangWait(t, "the removal and the restriction waited for the folders that need a check", func() bool {
		return liveHangMounts(srv.Mounts()) == "a=rw b=ro c=ro"
	})
	select {
	case <-done:
		t.Fatal("the change was applied before the checks it waits for")
	default:
	}
	r := liveHangDone(t, done)
	if s := liveHangFolders(r.got.Folders); s != "a=rw b=ro c=ro d=off x=off" {
		t.Fatalf("folders reported while a walk hangs: %s", s)
	}
	if s := liveHangMounts(liveHangRecorded(lc)); s != "a=rw b=ro c=ro" {
		t.Fatalf("folders recorded while a walk hangs: %s", s)
	}
	if s := liveHangMounts(srv.Mounts()); s != "a=rw b=ro c=ro" {
		t.Fatalf("folders shared while a walk hangs: %s", s)
	}
	adm := admitMounts([]string{dirs["d"]}, nil)
	h.let()
	liveHangWait(t, "the scan never returned", func() bool { return hostfs.Check(dirs["d"]) == nil })
	o := defaultFlags{mounts: stringList{dirs["d"]}}.openFlags(adm).admission(nil)
	if len(o.mounts) != 0 || len(o.rejected) != 1 || o.rejected[0].Reason != hostfs.RejectUnchecked {
		t.Fatalf("the fallback's folders: %v rejected %v, want the first check's unchecked", o.mounts, o.rejected)
	}
}

func TestLiveApplyCommitsToTheServingGeneration(t *testing.T) {
	ext := liveHangHome(t)
	dirs := liveHangDirs(t, ext, "one", "two", "three")
	from := hostfs.Load([]string{dirs["one"] + ":one", dirs["two"] + ":two"}, nil)
	lc := newLiveCaps(computeFlags{}, from, false, 0)
	first, closeFirst := liveHangServe(t, lc)
	h := liveHangScan(t)
	done := liveHangApply(lc, liveHangEdit(lc.settings(false), map[string]func(*tui.Folder){
		"one": readOnly, "two": turnOff,
	}, tui.Folder{Path: dirs["three"], Name: "three"}), false)
	liveHangWait(t, "the reductions waited for the addition", func() bool {
		return liveHangMounts(first.Mounts()) == "one=ro"
	})
	closeFirst()
	second, _ := liveHangServe(t, lc)
	if s := liveHangMounts(second.Mounts()); s != "one=ro" {
		t.Fatalf("the replacement started with %s", s)
	}
	h.let()
	r := liveHangDone(t, done)
	if s := liveHangMounts(second.Mounts()); s != "one=ro three=rw" {
		t.Fatalf("the serving generation shares %s after the change", s)
	}
	if s := liveHangFolders(r.got.Folders); s != "one=ro three=rw two=off" {
		t.Fatalf("folders reported: %s", s)
	}
	if s := liveHangMounts(liveHangRecorded(lc)); s != "one=ro three=rw" {
		t.Fatalf("folders recorded: %s", s)
	}
}

func TestLiveApplyReachesAGenerationWithoutFolders(t *testing.T) {
	ext := liveHangHome(t)
	dirs := liveHangDirs(t, ext, "two")
	lc := newLiveCaps(computeFlags{}, nil, false, 0)
	_, closeFirst := liveHangServe(t, lc)
	h := liveHangScan(t)
	done := liveHangApply(lc, liveHangEdit(lc.settings(false), nil, tui.Folder{Path: dirs["two"], Name: "two"}), true)
	liveHangWait(t, "no relink was asked for", func() bool { return liveHangRelinked(lc) })
	closeFirst()
	if srv, _ := liveHangServe(t, lc); srv != nil {
		t.Fatalf("the generation that relinked before the check ended shares %s", liveHangMounts(srv.Mounts()))
	}
	h.let()
	r := liveHangDone(t, done)
	if s := liveHangFolders(r.got.Folders); s != "two=rw" {
		t.Fatalf("folders reported: %s", s)
	}
	if !liveHangRelinked(lc) {
		t.Fatal("a folder admitted after the relink reached no generation, and no relink was asked for")
	}
	third, _ := liveHangServe(t, lc)
	if s := liveHangMounts(third.Mounts()); s != "two=rw" {
		t.Fatalf("the generation after the relink shares %s", s)
	}
}

func TestLiveApplyWidensOnlyTheAdmittedRoot(t *testing.T) {
	ext := liveHangHome(t)
	dirs := liveHangDirs(t, ext, "share", "elsewhere")
	from := hostfs.Load([]string{dirs["share"] + ":share:ro"}, nil)
	if len(from) != 1 {
		t.Fatalf("before: %v", from)
	}
	root := from[0].Root
	lc := newLiveCaps(computeFlags{}, from, false, 0)
	srv, _ := liveHangServe(t, lc)
	widen := map[string]func(*tui.Folder){"share": writable}
	if err := os.Rename(dirs["share"], dirs["share"]+".away"); err != nil {
		t.Fatal(err)
	}
	r := liveHangDone(t, liveHangApply(lc, liveHangEdit(lc.settings(false), widen), false))
	if err := os.Rename(dirs["share"]+".away", dirs["share"]); err != nil {
		t.Fatal(err)
	}
	if s := liveHangMounts(srv.Mounts()); s != "share=ro" {
		t.Fatalf("a folder that was away when it was made writable is shared as %s", s)
	}
	if s := liveHangFolders(r.got.Folders); s != "share=ro" {
		t.Fatalf("folders reported: %s", s)
	}
	if !slices.ContainsFunc(r.lines, func(l string) bool { return strings.Contains(l, "stays read-only") }) {
		t.Fatalf("no status says why it stays read-only: %q", r.lines)
	}
	if err := os.Rename(dirs["share"], dirs["share"]+".real"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dirs["elsewhere"], dirs["share"]); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
	r = liveHangDone(t, liveHangApply(lc, liveHangEdit(lc.settings(false), widen), false))
	if s := liveHangMounts(srv.Mounts()); s != "share=ro" || liveHangRoots(srv.Mounts())["share"] != root {
		t.Fatalf("a folder whose path now leads elsewhere is shared as %s at %q", s, liveHangRoots(srv.Mounts())["share"])
	}
	if err := os.Remove(dirs["share"]); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(dirs["share"]+".real", dirs["share"]); err != nil {
		t.Fatal(err)
	}
	r = liveHangDone(t, liveHangApply(lc, liveHangEdit(lc.settings(false), widen), false))
	if s := liveHangMounts(srv.Mounts()); s != "share=rw" {
		t.Fatalf("a folder back in place, made writable: %s", s)
	}
	fenced := filepath.Join(ext, "fenced")
	if err := os.MkdirAll(fenced, 0o755); err != nil {
		t.Fatal(err)
	}
	lc2 := newLiveCaps(computeFlags{}, hostfs.Load([]string{fenced + ":f:ro"}, nil), false, 0)
	srv2, _ := liveHangServe(t, lc2)
	six := filepath.Join(os.Getenv("HOME"), ".local", "state", "slicc", "profiles")
	switch runtime.GOOS {
	case "darwin":
		six = filepath.Join(os.Getenv("HOME"), "Library", "Application Support", "Slicc", "profiles")
	case "windows":
		six = filepath.Join(os.Getenv("LOCALAPPDATA"), "Slicc", "profiles")
	}
	if err := os.MkdirAll(six, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(fenced, filepath.Join(six, "browser-coding-agent-chrome")); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	liveHangDone(t, liveHangApply(lc2, liveHangEdit(lc2.settings(false), map[string]func(*tui.Folder){"f": writable}), false))
	if s := liveHangMounts(srv2.Mounts()); s != "f=ro" {
		t.Fatalf("a folder six now links to, made writable: %s", s)
	}
}

func TestLiveApplyKeepsWhatWasAdmitted(t *testing.T) {
	ext := liveHangHome(t)
	dirs := liveHangDirs(t, ext, "first", "second", "data", "gone", "other")
	alias := filepath.Join(ext, "alias")
	if err := os.Symlink(dirs["first"], alias); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
	from := hostfs.Load([]string{dirs["data"] + ":ro:ro", dirs["gone"] + ":gone", dirs["other"] + ":other"}, nil)
	if len(from) != 3 {
		t.Fatalf("before: %v", from)
	}
	admitted := liveHangRoots(from)
	lc := newLiveCaps(computeFlags{}, from, false, 0)
	srv, _ := liveHangServe(t, lc)
	r := liveHangDone(t, liveHangApply(lc, liveHangEdit(lc.settings(false), nil, tui.Folder{Path: alias, Name: "al", ReadOnly: true}), false))
	admitted["al"] = liveHangRoots(srv.Mounts())["al"]
	if admitted["al"] == "" {
		t.Fatalf("the folder added through a link isn't shared: %s", liveHangMounts(srv.Mounts()))
	}
	if err := os.Remove(alias); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dirs["second"], alias); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(dirs["gone"], dirs["gone"]+".away"); err != nil {
		t.Fatal(err)
	}
	r = liveHangDone(t, liveHangApply(lc, liveHangEdit(r.got, map[string]func(*tui.Folder){"other": turnOff, "ro": writable}), false))
	if err := os.Rename(dirs["gone"]+".away", dirs["gone"]); err != nil {
		t.Fatal(err)
	}
	roots := liveHangRoots(srv.Mounts())
	for _, name := range []string{"al", "gone", "ro"} {
		if roots[name] != admitted[name] {
			t.Fatalf("%s is shared at %q, it was admitted at %q", name, roots[name], admitted[name])
		}
	}
	if s := liveHangMounts(srv.Mounts()); s != "al=ro gone=rw ro=rw" {
		t.Fatalf("folders shared: %s", s)
	}
	if s := liveHangFolders(r.got.Folders); s != "al=ro gone=rw other=off ro=rw" {
		t.Fatalf("folders reported: %s", s)
	}
}

func TestLiveRestoreRefusesATakenName(t *testing.T) {
	ext := liveHangHome(t)
	dirs := liveHangDirs(t, ext, "a", "b", filepath.Join("c", "data"), filepath.Join("d", "data"))
	lc := newLiveCaps(computeFlags{}, nil, false, 0)
	var lines []string
	lc.restore(tui.Settings{Folders: []tui.Folder{
		{Path: dirs["a"], Name: "x", ReadOnly: true},
		{Path: dirs["b"], Name: "x"},
		{Path: dirs[filepath.Join("c", "data")]},
		{Path: dirs[filepath.Join("d", "data")]},
	}}, func(format string, a ...any) {
		lines = append(lines, format)
	})
	if s := liveHangMounts(liveHangRecorded(lc)); s != "data=rw x=ro" {
		t.Fatalf("restored folders: %s", s)
	}
	if !slices.ContainsFunc(lines, func(l string) bool { return strings.Contains(l, "taken") }) {
		t.Fatalf("no status says the name is taken: %q", lines)
	}
}
