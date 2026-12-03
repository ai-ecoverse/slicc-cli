package integration

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/browser"
	"github.com/ai-ecoverse/slicc-cli/internal/flow"
	"github.com/ai-ecoverse/slicc-cli/internal/tui"
)

func markSixData(t *testing.T, dir string, rels ...string) {
	t.Helper()
	for _, rel := range rels {
		writeFile(t, filepath.Join(dir, rel, "CURRENT"), "MANIFEST-000001\n")
	}
}

func stopFlow(t *testing.T, f *flowProc) {
	t.Helper()
	_ = interrupt(f.cmd)
	f.wait(t)
}

func TestSixHomeIsChosenOnlyWhereSliccWouldFallBack(t *testing.T) {
	dir := t.TempDir()
	o := browser.Options{ProfilesDir: dir}
	chrome := browser.Entry{ID: "chrome", Kind: browser.KindInstalled, Installed: &browser.Installed{ID: "chrome", Engine: browser.EngineChromium}}
	app := browser.Entry{ID: "electron:app", Kind: browser.KindInstalled, Installed: &browser.Installed{ID: "electron:app", Engine: browser.EngineElectron}}
	endpoint := browser.Entry{ID: "cdp:127.0.0.1:9300", Kind: browser.KindEndpoint, Endpoint: &browser.Endpoint{CDP: "http://127.0.0.1:9300"}}
	sixEP := browser.Entry{ID: "cdp:127.0.0.1:9301", Kind: browser.KindEndpoint, Endpoint: &browser.Endpoint{CDP: "http://127.0.0.1:9301", Six: true}}
	sixRow := browser.SixProfileEntry(browser.Six{Dir: filepath.Join(dir, "six"), Label: "six"}, nil)
	cases := []struct {
		name    string
		entries []browser.Entry
		want    bool
	}{
		{"nothing at all", nil, true},
		{"an installed browser without a SLICC profile", []browser.Entry{chrome, app}, true},
		{"only SLICC six's Chrome, running", []browser.Entry{sixEP}, true},
		{"SLICC six's profile row", []browser.Entry{sixRow, flow.PairEntry()}, true},
		{"a running endpoint", []browser.Entry{chrome, endpoint}, false},
		{"a running endpoint next to six's", []browser.Entry{sixEP, endpoint}, false},
	}
	for _, c := range cases {
		if got := flow.SixHomeWins(o, c.entries); got != c.want {
			t.Errorf("%s: six home %v, want %v", c.name, got, c.want)
		}
	}
	if err := os.MkdirAll(filepath.Join(dir, "work"), 0o700); err != nil {
		t.Fatal(err)
	}
	if flow.SixHomeWins(o, []browser.Entry{chrome, sixEP}) {
		t.Error("an installed browser with a SLICC profile lost to six's profile")
	}
	if !flow.SixHomeWins(o, []browser.Entry{app}) {
		t.Error("an Electron app with a SLICC profile dir kept six's profile out")
	}
	d := browser.SixData{Found: true, WWW: true}
	if !flow.SixHome(d, browser.Options{ProfilesDir: t.TempDir()}, nil) || flow.SixHome(browser.SixData{Found: true}, o, nil) || flow.SixHome(browser.SixData{Found: true, WWW: true, Unknown: true}, browser.Options{ProfilesDir: t.TempDir()}, []browser.Entry{endpoint}) {
		t.Error("SixHome needs six's www data and nothing else to host seven")
	}
}

func TestSixDataIsReadWithStatOnly(t *testing.T) {
	h := newFakeHome(t)
	o := h.options()
	root := sixRootIn(h)
	six := browser.SixProfileFor(o, 0)
	if d := browser.FindSixHome(o); d.Found || d.WWW || d.Local || d.Unknown {
		t.Fatalf("without six's profile: %+v", d)
	}
	if _, err := os.Stat(root); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("looking created six's root: %v", err)
	}
	makeSixTree(t, six.Dir, "")
	if d := browser.FindSixHome(o); !d.Found || d.WWW || d.Local || d.Unknown || d.Six.Dir != six.Dir || d.Six.Label != "six" {
		t.Fatalf("six's profile without www data: %+v", d)
	}
	variant := filepath.Join(root, "browser-coding-agent-chrome-5720")
	makeSixTree(t, variant, "")
	markSixData(t, variant, browser.SixWWWData, browser.SixLocalData)
	if d := browser.FindSixHome(o); d.WWW || d.Local {
		t.Fatalf("a port variant's data counted: %+v", d)
	}
	markSixData(t, six.Dir, browser.SixWWWData)
	if d := browser.FindSixHome(o); !d.Found || !d.WWW || d.Local || d.Unknown {
		t.Fatalf("six's www data: %+v", d)
	}
	markSixData(t, six.Dir, browser.SixLocalData)
	before := snapshotTree(t, root)
	if d := browser.FindSixHome(o); !d.WWW || !d.Local {
		t.Fatalf("six's localhost:5710 data: %+v", d)
	}
	requireSameTree(t, "after looking", before, snapshotTree(t, root))
	if want := filepath.Join("Default", "IndexedDB", "https_www.sliccy.ai_0.indexeddb.leveldb"); browser.SixWWWData != want {
		t.Fatalf("www marker %q", browser.SixWWWData)
	}
	if want := filepath.Join("Default", "IndexedDB", "http_localhost_5710_0.indexeddb.leveldb"); browser.SixLocalData != want {
		t.Fatalf("localhost marker %q", browser.SixLocalData)
	}

	elsewhere := filepath.Join(t.TempDir(), "six-env")
	makeSixTree(t, elsewhere, "")
	markSixData(t, elsewhere, browser.SixLocalData)
	m := envMap(h.env)
	m[sixUserDataDirEnv] = "  " + elsewhere + " "
	o.Getenv = func(k string) string { return m[k] }
	if d := browser.FindSixHome(o); !d.Found || d.WWW || !d.Local || d.Six.Dir != elsewhere {
		t.Fatalf("SLICC_USER_DATA_DIR: %+v", d)
	}

	if d := browser.SixDataIn(browser.Six{Dir: filepath.Join(six.Dir, "Last Version")}); d.Found || d.Unknown {
		t.Fatalf("a file is not a profile: %+v", d)
	}
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		return
	}
	idb := filepath.Join(six.Dir, "Default", "IndexedDB")
	if err := os.Chmod(idb, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(idb, 0o755) })
	if d := browser.SixDataIn(six); !d.Found || d.WWW || !d.Unknown {
		t.Fatalf("an unreadable IndexedDB folder: %+v", d)
	}
	if !slices.Contains(flow.SixNotices(browser.SixData{Unknown: true}, false), flow.SixUnknownNotice) {
		t.Fatal("no notice when slicc can't tell")
	}
}

const sixUserDataDirEnv = "SLICC_USER_DATA_DIR"

func TestSixHomeRunsAsProfileSixOnlyWithoutAChoice(t *testing.T) {
	tool := buildFakeOpen(t)
	setup := func(t *testing.T, marks ...string) (fakeHome, string, []string) {
		h := newFakeHome(t)
		dir := filepath.Join(sixRootIn(h), "browser-coding-agent-chrome")
		makeSixTree(t, dir, staleActivePort(t))
		markSixData(t, dir, marks...)
		holdSixLock(t, dir, os.Getpid())
		env := overrideEnv(sixEnv(h, "home"), map[string]string{"SLICC_OPEN_COMMAND": tool, "SLICC_FAKEOPEN_OUT": filepath.Join(t.TempDir(), "opened")})
		return h, dir, env
	}
	home := "slicc: " + flow.SixHomeNotice

	t.Run("six's data and nothing else: --profile six, refused while six's Chrome runs without a port", func(t *testing.T) {
		_, dir, env := setup(t, browser.SixWWWData)
		before := snapshotTree(t, dir)
		for _, args := range [][]string{{"--json"}, {"--json", "--no-fallback"}, {"--plain", "--headless"}} {
			out, errOut, code := runWithEnv(t, env, args...)
			if code != 1 || !strings.Contains(errOut, home) || !strings.Contains(errOut, sixBusy) || strings.Contains(out, `"event":"mode"`) || strings.Contains(errOut, flow.FallbackNotice) {
				t.Fatalf("%v: %d %q %q", args, code, out, errOut)
			}
			if strings.Index(errOut, home) > strings.Index(errOut, sixBusy) {
				t.Fatalf("%v: the notice came after the refusal: %q", args, errOut)
			}
			if args[0] == "--json" && !strings.Contains(out, `"event":"error","message":"`+sixBusy+`"`) {
				t.Fatalf("%v: stdout %q", args, out)
			}
			if strings.Contains(errOut, dir) || strings.Contains(errOut, flow.SixLocalNotice) {
				t.Fatalf("%v: stderr %q", args, errOut)
			}
		}
		requireSameTree(t, "after the runs", before, snapshotTree(t, dir))
	})

	t.Run("data from six before June 2026 gets one notice", func(t *testing.T) {
		_, dir, env := setup(t, browser.SixWWWData, browser.SixLocalData)
		before := snapshotTree(t, dir)
		for _, args := range [][]string{{"--json"}, {"--json", "--profile", "six"}, {"--json", "--profile", "six:5710"}} {
			_, errOut, code := runWithEnv(t, env, args...)
			if code != 1 || strings.Count(errOut, "slicc: "+flow.SixLocalNotice) != 1 || !strings.Contains(errOut, sixBusy) {
				t.Fatalf("%v: %d %q", args, code, errOut)
			}
			if (len(args) == 1) != strings.Contains(errOut, home) {
				t.Fatalf("%v: the home notice %q", args, errOut)
			}
		}
		requireSameTree(t, "after the runs", before, snapshotTree(t, dir))
	})

	t.Run("only data from six before June 2026: the default as before, with the notice", func(t *testing.T) {
		_, _, env := setup(t, browser.SixLocalData)
		f := startFlow(t, env, "--json")
		f.next(t, "discovered")
		f.next(t, "mode")
		f.waitStderr(t, flow.FallbackNotice)
		if s := f.stderr.String(); strings.Count(s, flow.SixLocalNotice) != 1 || strings.Contains(s, home) {
			t.Fatalf("stderr %q", s)
		}
		stopFlow(t, f)
	})

	t.Run("without six's data the default falls back as before", func(t *testing.T) {
		_, _, env := setup(t)
		f := startFlow(t, env, "--json")
		f.next(t, "discovered")
		f.next(t, "mode")
		f.waitStderr(t, flow.FallbackNotice)
		if s := f.stderr.String(); strings.Contains(s, home) || strings.Contains(s, "SLICC six") {
			t.Fatalf("stderr %q", s)
		}
		stopFlow(t, f)
	})

	t.Run("--page is a choice: no six profile", func(t *testing.T) {
		_, _, env := setup(t, browser.SixWWWData)
		f := startFlow(t, env, "--json", "--page", flow.DefaultPage)
		f.next(t, "discovered")
		f.next(t, "mode")
		if s := f.stderr.String(); strings.Contains(s, home) {
			t.Fatalf("stderr %q", s)
		}
		stopFlow(t, f)
	})

	t.Run("--browser is a choice: no six profile", func(t *testing.T) {
		_, _, env := setup(t, browser.SixWWWData)
		_, errOut, code := runWithEnv(t, env, "--json", "--browser", "no-such-browser")
		if code != 1 || !strings.Contains(errOut, `no browser "no-such-browser"`) || strings.Contains(errOut, home) || strings.Contains(errOut, sixBusy) {
			t.Fatalf("%d %q", code, errOut)
		}
	})

	t.Run("--cdp is a choice, and a running endpoint wins", func(t *testing.T) {
		h, _, env := setup(t, browser.SixWWWData)
		fake := newFakeCDP(t, "Chrome/154.0.0.0", nil)
		for i, args := range [][]string{{"--json", "--cdp", fake.URL}, {"--json"}} {
			if i == 1 {
				writeFile(t, filepath.Join(h.profilesDir(), "it", "DevToolsActivePort"), fake.activePort())
			}
			f := startFlow(t, env, append(args, "--no-kernel")...)
			d := f.next(t, "discovered")
			if len(d.Entries) == 0 || d.Entries[0].Kind != string(browser.KindEndpoint) || strings.Contains(d.raw, `"six":true`) {
				t.Fatalf("%v: discovered %s", args, d.raw)
			}
			e := f.nextAny(t)
			stopFlow(t, f)
			if s := f.stderr.String(); strings.Contains(s, home) || strings.Contains(s, sixBusy) || e.Event == "mode" {
				t.Fatalf("%v: %s, stderr %q", args, e.raw, s)
			}
		}
	})

	t.Run("when slicc can't tell it says so and falls back", func(t *testing.T) {
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			t.Skip("needs a folder this user can't search")
		}
		_, dir, env := setup(t, browser.SixWWWData)
		idb := filepath.Join(dir, "Default", "IndexedDB")
		if err := os.Chmod(idb, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(idb, 0o755) })
		f := startFlow(t, env, "--json")
		f.next(t, "discovered")
		f.next(t, "mode")
		f.waitStderr(t, "slicc: "+flow.SixUnknownNotice)
		if s := f.stderr.String(); strings.Contains(s, home) {
			t.Fatalf("stderr %q", s)
		}
		stopFlow(t, f)
	})
}

func TestSixHomeOpensSevenWhereSixMovesInPlace(t *testing.T) {
	b := launchBrowserOn(t, 0, "--host-resolver-rules=MAP www.sliccy.ai ~NOTFOUND, MAP seven.sliccy.ai ~NOTFOUND")
	v, err := getVersion(b.endpoint)
	if err != nil {
		t.Fatal(err)
	}
	ws, _ := url.Parse(fmt.Sprint(v["webSocketDebuggerUrl"]))
	h := newFakeHome(t)
	dir := filepath.Join(sixRootIn(h), "browser-coding-agent-chrome")
	makeSixTree(t, dir, fmt.Sprintf("%d\n%s", b.port, ws.Path))
	markSixData(t, dir, browser.SixWWWData)
	holdSixLock(t, dir, b.cmd.Process.Pid)
	before := snapshotTree(t, dir)

	f := startFlow(t, sixEnv(h, "home"), "--json", "--no-kernel")
	f.next(t, "discovered")
	if a := f.next(t, "attached"); a.CDP != b.endpoint || a.Launched || a.Role != "seven" {
		t.Fatalf("attached %s", a.raw)
	}
	if fb := f.next(t, "foreign-browser"); !strings.Contains(fb.raw, `"profile":"six"`) || !strings.Contains(fb.raw, `"openedTab":true`) {
		t.Fatalf("foreign-browser %s", fb.raw)
	}
	f.waitStderr(t, "slicc: "+flow.SixHomeNotice)
	deadline := time.Now().Add(10 * time.Second)
	for countTabs(t, b.client, flow.SixPage) != 1 {
		if time.Now().After(deadline) {
			t.Fatalf("%d tabs on %s, want 1", countTabs(t, b.client, flow.SixPage), flow.SixPage)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if n := countTabs(t, b.client, flow.DefaultPage); n != 0 {
		t.Fatalf("%d tabs on %s", n, flow.DefaultPage)
	}
	if strings.Contains(f.stderr.String(), flow.FallbackNotice) {
		t.Fatalf("fell back: %s", f.stderr.String())
	}
	if err := interrupt(f.cmd); err != nil {
		t.Fatal(err)
	}
	if code := f.wait(t); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if _, err := getVersion(b.endpoint); err != nil {
		t.Fatalf("slicc closed six's Chrome: %v", err)
	}
	requireSameTree(t, "after the run", before, snapshotTree(t, dir))
}

func sixHomeEntries(t *testing.T) []browser.Entry {
	t.Helper()
	var installed []browser.Entry
	for _, e := range tuiEntries() {
		if e.Kind == browser.KindInstalled {
			installed = append(installed, e)
		}
	}
	o := browser.Options{ProfilesDir: t.TempDir()}
	variant := sixRow()
	variant.ID, variant.Six.Label, variant.Six.Dir, variant.Six.Port = "six:5720", "six:5720", "/fake/six-5720", 5720
	entries := append(flow.WithPair(o, installed), sixRow(), variant)
	if !flow.SixHome(browser.SixData{Found: true, WWW: true}, o, entries) {
		t.Fatal("these entries fall back")
	}
	return flow.WithSixHome(entries, browser.Six{Dir: "/fake/six"})
}

func TestTUISixHomeRowComesFirstAndEnterTakesIt(t *testing.T) {
	entries := sixHomeEntries(t)
	if !flow.IsSixHome(entries[slices.IndexFunc(entries, func(e browser.Entry) bool { return e.ID == "six" })]) || slices.ContainsFunc(entries, func(e browser.Entry) bool { return e.ID == "six:5720" && flow.IsSixHome(e) }) {
		t.Fatalf("home rows %v", ids(entries))
	}
	if slices.ContainsFunc(tuiEntries(), flow.IsSixHome) {
		t.Fatal("WithSixHome changed its input")
	}
	h := newSixTUI(t, entries)
	rows := h.rows()
	if !strings.Contains(rows[0], "six ") || !strings.Contains(rows[0], "best match") || !strings.Contains(rows[0], "opens in Google Chrome 141") {
		t.Fatalf("first row %q:\n%s", rows[0], h.view())
	}
	view := h.view()
	for _, want := range []string{
		"SLICC six profiles  moves SLICC six into seven in place, on www.sliccy.ai/7/",
		"↵ Moves SLICC six into seven in place: opens " + flow.SixPage + " in SLICC profile six in Google Chrome 141",
	} {
		if !strings.Contains(view, want) {
			t.Fatalf("no %q:\n%s", want, view)
		}
	}
	if strings.Contains(view, "might lose data") || strings.Index(view, "SLICC six profiles") > strings.Index(view, "Default browser") {
		t.Fatalf("view:\n%s", view)
	}
	h.keys("enter")
	if len(h.started) != 1 || len(h.started[0].Entries) != 1 || h.started[0].Entries[0].ID != "six" || !flow.IsSixHome(h.started[0].Entries[0]) || h.model().Mode() != tui.ModeDashboard {
		t.Fatalf("enter went with %+v", h.started)
	}

	h = newSixTUI(t, entries)
	for range len(entries) {
		if strings.Contains(h.view(), "Re-uses existing SLICC profile six:5720") {
			break
		}
		h.keys("down")
	}
	if !strings.Contains(h.view(), "Re-uses existing SLICC profile six:5720") || !strings.Contains(h.view(), "might lose data") {
		t.Fatalf("the port variant keeps its warning:\n%s", h.view())
	}
}
