package integration

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/browser"
	"github.com/ai-ecoverse/slicc-cli/internal/flow"
	"github.com/ai-ecoverse/slicc-cli/internal/tui"
)

const (
	wwwMarker   = "Default/IndexedDB/https_www.sliccy.ai_0.indexeddb.leveldb"
	localMarker = "Default/IndexedDB/http_localhost_5710_0.indexeddb.leveldb"
	homeLine    = "slicc: SLICC six's Chrome profile holds six's data, so seven opens there, on https://www.sliccy.ai/7/, where six moves into seven in place (as with --profile six). Use --profile or --cdp to choose another."
	unsureLine  = "slicc: couldn't tell whether SLICC six's Chrome profile holds six's data, so seven opens as usual; to move six into seven in place, run slicc --profile six"
	localLine   = "slicc: SLICC six's Chrome profile also holds data from six before June 2026, on http://localhost:5710; seven can't move it, so it stays in six's profile as it is."
	fallbackMsg = "No SLICC browser or debugging endpoint found, so seven opens in your default browser for pairing."
)

func markSixData(t *testing.T, dir string, rels ...string) {
	t.Helper()
	for _, rel := range rels {
		writeFile(t, filepath.Join(dir, filepath.FromSlash(rel), "CURRENT"), "MANIFEST-000001\n")
	}
}

func stopFlow(t *testing.T, f *flowProc) {
	t.Helper()
	_ = interrupt(f.cmd)
	f.wait(t)
}

func fakeChromium() browser.Installed {
	return browser.Installed{ID: "chrome", Name: "Google Chrome", Engine: browser.EngineChromium, Version: "154.0.8037.98", Path: "/nonexistent/chrome", Executable: "/nonexistent/chrome", DebugSupport: browser.DebugSupported}
}

func TestSixHomeIsChosenOnlyWhereSliccWouldFallBack(t *testing.T) {
	h := newFakeHome(t)
	o := h.options()
	chrome := browser.Entry{ID: "chrome", Kind: browser.KindInstalled, Installed: &browser.Installed{ID: "chrome", Engine: browser.EngineChromium}}
	app := browser.Entry{ID: "electron:app", Kind: browser.KindInstalled, Installed: &browser.Installed{ID: "electron:app", Engine: browser.EngineElectron}}
	endpoint := browser.Entry{ID: "cdp:127.0.0.1:9300", Kind: browser.KindEndpoint, Endpoint: &browser.Endpoint{CDP: "http://127.0.0.1:9300"}}
	sixEP := browser.Entry{ID: "cdp:127.0.0.1:9301", Kind: browser.KindEndpoint, Endpoint: &browser.Endpoint{CDP: "http://127.0.0.1:9301", Six: true}}
	sixRow := browser.SixProfileEntry(browser.Six{Dir: filepath.Join(h.root, "six"), Label: "six"}, nil)
	cases := []struct {
		name    string
		entries []browser.Entry
		want    bool
	}{
		{"nothing at all", nil, true},
		{"an installed browser without a SLICC profile", []browser.Entry{chrome, app}, true},
		{"only SLICC six's Chrome, running", []browser.Entry{sixEP}, true},
		{"SLICC six's profile row and the pair row", []browser.Entry{sixRow, flow.PairEntry()}, true},
		{"a running endpoint", []browser.Entry{chrome, endpoint}, false},
		{"a running endpoint next to six's", []browser.Entry{sixEP, endpoint}, false},
	}
	for _, c := range cases {
		if got := flow.SixHomeWins(o, c.entries); got != c.want {
			t.Errorf("%s: six home %v, want %v", c.name, got, c.want)
		}
	}
	marked := browser.SixData{Found: true, WWW: true}
	if !flow.SixHome(marked, o, nil) || flow.SixHome(browser.SixData{Found: true}, o, nil) || flow.SixHome(browser.SixData{Found: true, WWW: true, Unknown: true}, o, nil) || flow.SixHome(marked, o, []browser.Entry{endpoint}) {
		t.Error("SixHome needs six's www data, a clean look and nothing else to host seven")
	}

	elsewhere := t.TempDir()
	if err := os.MkdirAll(h.profilesDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	symlinkOrSkip(t, elsewhere, filepath.Join(h.profilesDir(), "chrome"))
	if flow.SixHomeWins(o, []browser.Entry{chrome, sixEP}) {
		t.Error("a SLICC profile reached through a symlink lost to six's profile")
	}
	if !flow.SixHomeWins(o, []browser.Entry{app}) {
		t.Error("an Electron app kept six's profile out")
	}

	h = newFakeHome(t)
	o = h.options()
	m := envMap(h.env)
	m["SLICC_USER_DATA_DIR"] = filepath.Join(h.profilesDir(), "six-here")
	o.Getenv = func(k string) string { return m[k] }
	makeSixTree(t, m["SLICC_USER_DATA_DIR"], "")
	if !flow.SixHomeWins(o, []browser.Entry{chrome}) {
		t.Error("six's own profile, inside seven-profiles, counted as a SLICC profile")
	}
}

func TestASevenProfileThatIsAnAliasOfSixsIsNeverPrepared(t *testing.T) {
	h := newFakeHome(t)
	o := h.options()
	real := filepath.Join(h.profilesDir(), "chrome")
	makeSixTree(t, real, "")
	if err := os.MkdirAll(sixRootIn(h), 0o700); err != nil {
		t.Fatal(err)
	}
	symlinkOrSkip(t, real, filepath.Join(sixRootIn(h), "browser-coding-agent-chrome"))
	before := snapshotTree(t, real)
	if !browser.IsSixDir(o, real) {
		t.Fatal("the folder six's profile links to isn't six's")
	}
	if flow.SixHomeWins(o, []browser.Entry{{ID: "chrome", Kind: browser.KindInstalled, Installed: &browser.Installed{ID: "chrome", Engine: browser.EngineChromium}}}) != true {
		t.Fatal("six's profile, through its alias, counted as a SLICC profile")
	}
	_, err := browser.Launch(context.Background(), fakeChromium(), browser.LaunchOptions{Options: o, Profile: "chrome", Headless: true})
	if !errors.Is(err, browser.ErrSixDir) {
		t.Fatalf("launching the SLICC profile that is six's: %v", err)
	}
	requireSameTree(t, "after the refused launch", before, snapshotTree(t, real))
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
	variant := filepath.Join(root, "browser-coding-agent-chrome-5720")
	makeSixTree(t, variant, "")
	markSixData(t, variant, wwwMarker, localMarker)
	if d := browser.FindSixHome(o); !d.Found || d.WWW || d.Local || d.Unknown || d.Six.Dir != six.Dir || d.Six.Label != "six" {
		t.Fatalf("six's profile without its own data, next to a marked port variant: %+v", d)
	}
	markSixData(t, six.Dir, wwwMarker, localMarker)

	var stats []string
	stat := func(name string) (os.FileInfo, error) {
		stats = append(stats, name)
		return os.Stat(name)
	}
	if d := browser.SixDataWith(stat, six); !d.Found || !d.WWW || !d.Local || d.Unknown {
		t.Fatalf("six's data: %+v", d)
	}
	want := []string{six.Dir, filepath.Join(six.Dir, filepath.FromSlash(wwwMarker)), filepath.Join(six.Dir, filepath.FromSlash(localMarker))}
	if !slices.Equal(stats, want) {
		t.Fatalf("stat calls %q, want %q", stats, want)
	}

	loop := errors.New("too many levels of symbolic links")
	for _, c := range []struct {
		name string
		bad  string
	}{{"the profile", six.Dir}, {"the www marker", want[1]}, {"the localhost marker", want[2]}} {
		d := browser.SixDataWith(func(name string) (os.FileInfo, error) {
			if name == c.bad {
				return nil, &fs.PathError{Op: "stat", Path: name, Err: loop}
			}
			return os.Stat(name)
		}, six)
		if !d.Unknown || flow.SixHome(d, o, nil) {
			t.Fatalf("a stat error on %s: %+v", c.name, d)
		}
	}

	elsewhere := filepath.Join(t.TempDir(), "six-env")
	makeSixTree(t, elsewhere, "")
	markSixData(t, elsewhere, localMarker)
	m := envMap(h.env)
	m["SLICC_USER_DATA_DIR"] = "  " + elsewhere + " "
	o.Getenv = func(k string) string { return m[k] }
	if d := browser.FindSixHome(o); !d.Found || d.WWW || !d.Local || d.Six.Dir != elsewhere {
		t.Fatalf("SLICC_USER_DATA_DIR: %+v", d)
	}
	if d := browser.SixDataIn(browser.Six{Dir: filepath.Join(six.Dir, "Last Version")}); d.Found || d.Unknown {
		t.Fatalf("a file is not a profile: %+v", d)
	}
}

func TestSixRootTellsAnEmptyBaseFromAnUnsetOne(t *testing.T) {
	home := t.TempDir()
	for _, c := range []struct {
		goos, env, rel string
		home           []string
	}{
		{"linux", "XDG_STATE_HOME", "slicc/profiles", []string{".local", "state", "slicc", "profiles"}},
		{"windows", "LOCALAPPDATA", `Slicc\profiles`, []string{"AppData", "Local", "Slicc", "profiles"}},
	} {
		unset := browser.Options{Home: home, Getenv: func(string) string { return "" }, LookupEnv: func(string) (string, bool) { return "", false }}
		empty := browser.Options{Home: home, Getenv: func(string) string { return "" }, LookupEnv: func(k string) (string, bool) { return "", k == c.env }}
		set := browser.Options{Home: home, Getenv: func(string) string { return "/base" }, LookupEnv: func(string) (string, bool) { return "/base", true }}
		slash := func(p string) string { return strings.ReplaceAll(p, `\`, "/") }
		wantHome := slash(home) + "/" + strings.Join(c.home, "/")
		if got := browser.SixRootFor(c.goos, unset); slash(got) != wantHome {
			t.Errorf("%s unset: %s, want %s", c.env, got, wantHome)
		}
		want := c.rel
		if c.goos == runtime.GOOS {
			abs, err := filepath.Abs(c.rel)
			if err != nil {
				t.Fatal(err)
			}
			want = abs
		}
		if got := browser.SixRootFor(c.goos, empty); got != want {
			t.Errorf("%s set but empty: %s, want %s, as six's ?? gives", c.env, got, want)
		}
		if got := browser.SixRootFor(c.goos, set); !strings.HasPrefix(slash(got), "/base/") {
			t.Errorf("%s set: %s", c.env, got)
		}
	}
}

func TestSixTagNeverOverridesAProvenEndpoint(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the process table here is ps output")
	}
	h := newFakeHome(t)
	other := newFakeCDP(t, "Chrome/156.0.8078.48", nil)
	writeFile(t, filepath.Join(h.profilesDir(), "work", "DevToolsActivePort"), other.activePort())
	dir := filepath.Join(sixRootIn(h), "browser-coding-agent-chrome")
	makeSixTree(t, dir, "")
	line := fmt.Sprintf("4242 /opt/google/chrome/chrome --remote-debugging-port=%d --user-data-dir=%s", other.port, dir)
	o := h.options()
	o.Processes = func(context.Context) ([]byte, error) { return []byte(line + "\n"), nil }
	eps, errs := browser.DiscoverEndpoints(context.Background(), o)
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	for _, ep := range eps {
		if browser.EndpointKey(ep.CDP) == browser.EndpointKey(other.URL) && ep.Six {
			t.Fatalf("an endpoint its own profile's %s names was tagged six's: %+v", browser.ActivePortFile, ep)
		}
	}
}

func TestSixHomeRunsAsProfileSixOnlyWithoutAChoice(t *testing.T) {
	tool := buildFakeOpen(t)
	setup := func(t *testing.T, marks ...string) (fakeHome, string, []string) {
		h := newFakeHome(t)
		dir := filepath.Join(sixRootIn(h), "browser-coding-agent-chrome")
		makeSixTree(t, dir, staleActivePort(t))
		markSixData(t, dir, marks...)
		holdSixLock(t, dir, os.Getpid())
		first, last := loopbackRange(t)
		env := overrideEnv(sixEnv(h, "home"), map[string]string{"SLICC_OPEN_COMMAND": tool, "SLICC_FAKEOPEN_OUT": filepath.Join(t.TempDir(), "opened"), "SLICC_LOOPBACK_PORTS": fmt.Sprintf("%d-%d", first, last)})
		return h, dir, env
	}
	fallsBack := func(t *testing.T, env []string, args ...string) string {
		t.Helper()
		f := startFlow(t, env, args...)
		f.next(t, "discovered")
		f.next(t, "mode")
		f.waitStderr(t, fallbackMsg)
		stopFlow(t, f)
		return f.stderr.String()
	}

	t.Run("six's data and nothing else: --profile six, refused while six's Chrome runs without a port", func(t *testing.T) {
		_, dir, env := setup(t, wwwMarker)
		before := snapshotTree(t, dir)
		for _, args := range [][]string{{"--json"}, {"--json", "--no-fallback"}, {"--plain", "--headless"}, {"--yes"}} {
			out, errOut, code := runWithEnv(t, env, args...)
			if code != 1 || !strings.Contains(errOut, homeLine) || !strings.Contains(errOut, sixBusy) || strings.Contains(out, `"event":"mode"`) || strings.Contains(errOut, fallbackMsg) {
				t.Fatalf("%v: %d %q %q", args, code, out, errOut)
			}
			if strings.Index(errOut, homeLine) > strings.Index(errOut, sixBusy) {
				t.Fatalf("%v: the notice came after the refusal: %q", args, errOut)
			}
			if args[0] == "--json" && !strings.Contains(out, `"event":"error","message":"`+sixBusy+`"`) {
				t.Fatalf("%v: stdout %q", args, out)
			}
			if strings.Contains(errOut, dir) || strings.Contains(errOut, "before June 2026") {
				t.Fatalf("%v: stderr %q", args, errOut)
			}
		}
		requireSameTree(t, "after the runs", before, snapshotTree(t, dir))
	})

	t.Run("data from six before June 2026 gets one notice, for the profile it is in", func(t *testing.T) {
		h, dir, env := setup(t, wwwMarker, localMarker)
		before := snapshotTree(t, dir)
		for _, args := range [][]string{{"--json"}, {"--json", "--profile", "six"}, {"--json", "--profile", "six:5710"}} {
			_, errOut, code := runWithEnv(t, env, args...)
			if code != 1 || strings.Count(errOut, localLine) != 1 || !strings.Contains(errOut, sixBusy) {
				t.Fatalf("%v: %d %q", args, code, errOut)
			}
			if (len(args) == 1) != strings.Contains(errOut, homeLine) {
				t.Fatalf("%v: the home notice %q", args, errOut)
			}
		}
		variant := filepath.Join(sixRootIn(h), "browser-coding-agent-chrome-5720")
		makeSixTree(t, variant, staleActivePort(t))
		holdSixLock(t, variant, os.Getpid())
		if _, errOut, _ := runWithEnv(t, env, "--json", "--profile", "six:5720"); strings.Contains(errOut, "before June 2026") {
			t.Fatalf("six:5720 is another profile: %q", errOut)
		}
		shared := overrideEnv(env, map[string]string{"SLICC_USER_DATA_DIR": dir})
		if _, errOut, _ := runWithEnv(t, shared, "--json", "--profile", "six:5720"); strings.Count(errOut, localLine) != 1 {
			t.Fatalf("with SLICC_USER_DATA_DIR, six:5720 is the same profile: %q", errOut)
		}
		requireSameTree(t, "after the runs", before, snapshotTree(t, dir))
	})

	t.Run("only data from six before June 2026: the default as before, with the notice", func(t *testing.T) {
		_, _, env := setup(t, localMarker)
		if s := fallsBack(t, env, "--json"); strings.Count(s, localLine) != 1 || strings.Contains(s, homeLine) {
			t.Fatalf("stderr %q", s)
		}
	})

	t.Run("without six's data the default falls back as before", func(t *testing.T) {
		_, _, env := setup(t)
		if s := fallsBack(t, env, "--json"); strings.Contains(s, "SLICC six") {
			t.Fatalf("stderr %q", s)
		}
	})

	t.Run("each selector flag is a choice, whatever its value", func(t *testing.T) {
		_, _, env := setup(t, wwwMarker)
		for _, args := range [][]string{
			{"--json", "--page", flow.DefaultPage},
			{"--json", "--page=" + flow.DefaultPage},
			{"--json", "--profile="},
			{"--json", "-profile", ""},
			{"--json", "--profile", "work", "--profile="},
			{"--json", "--default-browser=false"},
			{"--json", "-default-browser=true", "--default-browser=false"},
		} {
			if s := fallsBack(t, env, args...); strings.Contains(s, "SLICC six") || strings.Contains(s, sixBusy) {
				t.Fatalf("%v: stderr %q", args, s)
			}
		}
	})

	t.Run("--browser is a choice", func(t *testing.T) {
		_, _, env := setup(t, wwwMarker)
		for _, args := range [][]string{{"--json", "--browser", "no-such-browser"}, {"--json", "--browser=no-such-browser"}} {
			_, errOut, code := runWithEnv(t, env, args...)
			if code != 1 || !strings.Contains(errOut, `no browser "no-such-browser"`) || strings.Contains(errOut, "SLICC six") || strings.Contains(errOut, sixBusy) {
				t.Fatalf("%v: %d %q", args, code, errOut)
			}
		}
	})

	t.Run("--default-browser links seven in the default browser", func(t *testing.T) {
		_, _, env := setup(t, wwwMarker)
		f := startFlow(t, env, "--default-browser", "--json")
		e := f.nextAny(t)
		stopFlow(t, f)
		if s := f.stderr.String(); e.Event == "error" || strings.Contains(s, "SLICC six") || strings.Contains(s, sixBusy) {
			t.Fatalf("%s, stderr %q", e.raw, s)
		}
	})

	t.Run("an unreachable --cdp and a named --profile are choices too", func(t *testing.T) {
		if os.Getenv("CI") == "" {
			t.Skip(testChromeNotice)
		}
		_, _, env := setup(t, wwwMarker)
		for _, args := range [][]string{
			{"--json", "--headless", "--no-kernel", "--cdp", "http://127.0.0.1:" + strconv.Itoa(closedPort(t))},
			{"--json", "--headless", "--no-kernel", "--profile", "work"},
		} {
			f := startFlow(t, env, args...)
			f.next(t, "discovered")
			e := f.nextAny(t)
			if e.Event == "launched" {
				t.Cleanup(func() { closeLeftBrowser(t, e.CDP, e.PID, e.ProfileDir) })
			}
			stopFlow(t, f)
			if s := f.stderr.String(); strings.Contains(s, "SLICC six") || strings.Contains(s, sixBusy) || strings.Contains(e.raw, `"six"`) {
				t.Fatalf("%v: %s, stderr %q", args, e.raw, s)
			}
		}
	})

	t.Run("a running endpoint wins", func(t *testing.T) {
		h, _, env := setup(t, wwwMarker)
		fake := newFakeCDP(t, "Chrome/154.0.0.0", nil)
		writeFile(t, filepath.Join(h.profilesDir(), "it", "DevToolsActivePort"), fake.activePort())
		f := startFlow(t, env, "--json", "--no-kernel")
		d := f.next(t, "discovered")
		if len(d.Entries) == 0 || d.Entries[0].Kind != string(browser.KindEndpoint) || strings.Contains(d.raw, `"six":true`) {
			t.Fatalf("discovered %s", d.raw)
		}
		e := f.nextAny(t)
		stopFlow(t, f)
		if s := f.stderr.String(); strings.Contains(s, "SLICC six") || strings.Contains(s, sixBusy) || e.Event == "mode" {
			t.Fatalf("%s, stderr %q", e.raw, s)
		}
	})

	t.Run("when slicc can't tell it says so and keeps the default", func(t *testing.T) {
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			t.Skip("needs a folder this user can't search, and symlink loops")
		}
		_, dir, env := setup(t, wwwMarker)
		idb := filepath.Join(dir, "Default", "IndexedDB")
		if err := os.Chmod(idb, 0); err != nil {
			t.Fatal(err)
		}
		s := fallsBack(t, env, "--json")
		_ = os.Chmod(idb, 0o755)
		if !strings.Contains(s, unsureLine) || strings.Contains(s, homeLine) {
			t.Fatalf("an unreadable IndexedDB folder: %q", s)
		}
		loop := filepath.Join(dir, filepath.FromSlash(localMarker))
		if err := os.Symlink(loop, loop); err != nil {
			t.Fatal(err)
		}
		if s := fallsBack(t, env, "--json"); !strings.Contains(s, unsureLine) || strings.Contains(s, homeLine) {
			t.Fatalf("a localhost marker that can't be looked at: %q", s)
		}
	})
}

func waitForTabs(t *testing.T, b *chromeProc, u string, want int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for countTabs(t, b.client, u) != want {
		if time.Now().After(deadline) {
			t.Fatalf("%d tabs on %s, want %d", countTabs(t, b.client, u), u, want)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func browserPID(t *testing.T, b *chromeProc) int {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var info struct {
		ProcessInfo []struct {
			Type string `json:"type"`
			ID   int    `json:"id"`
		} `json:"processInfo"`
	}
	if err := b.client.Call(ctx, "", "SystemInfo.getProcessInfo", nil, &info); err != nil {
		t.Fatal(err)
	}
	for _, p := range info.ProcessInfo {
		if p.Type == "browser" {
			return p.ID
		}
	}
	t.Fatalf("no browser process in %+v", info)
	return 0
}

const noSliccyRules = "--host-resolver-rules=MAP www.sliccy.ai ~NOTFOUND, MAP seven.sliccy.ai ~NOTFOUND"

func TestSixHomeOpensSevenWhereSixMovesInPlace(t *testing.T) {
	h := newFakeHome(t)
	dir := filepath.Join(sixRootIn(h), "browser-coding-agent-chrome")
	markSixData(t, dir, wwwMarker)
	marker := readText(t, filepath.Join(dir, filepath.FromSlash(wwwMarker), "CURRENT"))
	b := launchBrowserIn(t, dir, 0, nil, noSliccyRules)
	if runtime.GOOS != "windows" {
		target, err := os.Readlink(filepath.Join(dir, "SingletonLock"))
		if err != nil || !strings.HasSuffix(target, "-"+strconv.Itoa(browserPID(t, b))) {
			t.Fatalf("Chrome doesn't hold six's profile: %q %v", target, err)
		}
	}

	f := startFlow(t, sixEnv(h, "home"), "--json", "--no-kernel")
	f.next(t, "discovered")
	if a := f.next(t, "attached"); a.CDP != b.endpoint || a.Launched || a.Role != "seven" {
		t.Fatalf("attached %s", a.raw)
	}
	if fb := f.next(t, "foreign-browser"); !strings.Contains(fb.raw, `"profile":"six"`) || !strings.Contains(fb.raw, `"openedTab":true`) {
		t.Fatalf("foreign-browser %s", fb.raw)
	}
	f.waitStderr(t, homeLine)
	waitForTabs(t, b, flow.SixPage, 1)
	if n := countTabs(t, b.client, flow.DefaultPage); n != 0 {
		t.Fatalf("%d tabs on %s", n, flow.DefaultPage)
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
	if got := readText(t, filepath.Join(dir, filepath.FromSlash(wwwMarker), "CURRENT")); got != marker {
		t.Fatalf("six's www data changed: %q", got)
	}
	if prefs, err := os.ReadFile(filepath.Join(dir, "Default", "Preferences")); err == nil && strings.Contains(string(prefs), "sliccy.ai") {
		t.Fatalf("slicc merged seven's prefs into six's profile: %s", prefs)
	}
}

func TestSixHomeRefusesAChromeThatDoesNotHoldSixsProfile(t *testing.T) {
	b := launchBrowserOn(t, 0, noSliccyRules)
	v, err := getVersion(b.endpoint)
	if err != nil {
		t.Fatal(err)
	}
	ws, _ := url.Parse(fmt.Sprint(v["webSocketDebuggerUrl"]))
	h := newFakeHome(t)
	dir := filepath.Join(sixRootIn(h), "browser-coding-agent-chrome")
	makeSixTree(t, dir, fmt.Sprintf("%d\n%s", b.port, ws.Path))
	markSixData(t, dir, wwwMarker)
	holdSixLock(t, dir, os.Getpid())
	before := snapshotTree(t, dir)

	_, errOut, code := runWithEnv(t, sixEnv(h, "home"), "--json", "--no-kernel")
	if code != 1 || !strings.Contains(errOut, homeLine) || !strings.Contains(errOut, sixBusy) {
		t.Fatalf("%d %q", code, errOut)
	}
	if n := countTabs(t, b.client, flow.SixPage); n != 0 {
		t.Fatalf("%d seven tabs in a Chrome that isn't six's", n)
	}
	requireSameTree(t, "after the refusal", before, snapshotTree(t, dir))
}

func sixHomeTUI(t *testing.T, cfg tui.Config) *tuiHarness {
	t.Helper()
	h := &tuiHarness{t: t, now: time.Date(2026, 10, 10, 12, 0, 0, 0, time.UTC)}
	cfg.Start = func(c tui.Choice) { h.started = append(h.started, c) }
	cfg.Stop = func() { h.stopped++ }
	cfg.Now = func() time.Time { return h.now }
	h.m = tui.New(cfg)
	return h
}

func installedOnly() []browser.Entry {
	var out []browser.Entry
	for _, e := range tuiEntries() {
		if e.Kind == browser.KindInstalled {
			out = append(out, e)
		}
	}
	return out
}

func markedSixHome(t *testing.T) (fakeHome, browser.Options, browser.SixData) {
	t.Helper()
	h := newFakeHome(t)
	o := h.options()
	dir := browser.SixProfileFor(o, 0).Dir
	makeSixTree(t, dir, "")
	markSixData(t, dir, wwwMarker)
	makeSixTree(t, filepath.Join(sixRootIn(h), "browser-coding-agent-chrome-5720"), "")
	return h, o, browser.FindSixHome(o)
}

func TestTUISixHomeRowComesFirstAndEnterTakesIt(t *testing.T) {
	_, o, d := markedSixHome(t)
	input := installedOnly()
	kept := slices.Clone(input)
	entries := flow.PickerEntries(o, input, d, true)
	if !slices.EqualFunc(input, kept, func(a, b browser.Entry) bool { return a.ID == b.ID && a.Six == b.Six && a.Tier == b.Tier }) {
		t.Fatalf("PickerEntries changed its input: %v", ids(input))
	}
	var homes []string
	for _, e := range entries {
		if flow.IsSixHome(e) {
			homes = append(homes, e.ID)
		}
	}
	if !slices.Equal(homes, []string{"six"}) {
		t.Fatalf("home rows %v in %v", homes, ids(entries))
	}

	h := sixHomeTUI(t, tui.Config{Entries: entries})
	rows := h.rows()
	if !strings.Contains(rows[0], "six ") || !strings.Contains(rows[0], "best match") {
		t.Fatalf("first row %q:\n%s", rows[0], h.view())
	}
	view := h.view()
	for _, want := range []string{
		"SLICC six profiles  moves SLICC six into seven in place, on www.sliccy.ai/7/",
		"↵ Moves SLICC six into seven in place: opens https://www.sliccy.ai/7/ in SLICC profile six in ",
	} {
		if !strings.Contains(view, want) {
			t.Fatalf("no %q:\n%s", want, view)
		}
	}
	if strings.Index(view, "SLICC six profiles") > strings.Index(view, "Default browser") {
		t.Fatalf("view:\n%s", view)
	}
	h.keys("enter")
	if len(h.started) != 1 || len(h.started[0].Entries) != 1 || h.started[0].Entries[0].ID != "six" || !flow.IsSixHome(h.started[0].Entries[0]) || h.model().Mode() != tui.ModeDashboard {
		t.Fatalf("enter went with %+v", h.started)
	}

	h = sixHomeTUI(t, tui.Config{Entries: entries})
	for range len(entries) {
		if strings.Contains(h.view(), "Re-uses existing SLICC profile six:5720") {
			break
		}
		h.keys("down")
	}
	if !strings.Contains(h.view(), "might lose data") {
		t.Fatalf("the port variant keeps its warning:\n%s", h.view())
	}

	h = sixHomeTUI(t, tui.Config{Entries: entries, Last: browser.Last{ID: "six"}})
	if r := h.rows()[0]; !strings.Contains(r, "six ") || !strings.Contains(r, "best match") || !strings.Contains(r, "last launched") {
		t.Fatalf("after a run in six's profile the row says %q", r)
	}
	h.keys("enter")
	if len(h.started) != 1 || h.started[0].Entries[0].ID != "six" {
		t.Fatalf("enter on the home row that was last launched: %+v", h.started)
	}
}

func TestTUISixRowLastLaunchedDoesNotTakeOverAnotherHome(t *testing.T) {
	_, o, d := markedSixHome(t)
	seven := tuiEntries()
	entries := flow.PickerEntries(o, seven, d, true)
	if slices.ContainsFunc(entries, flow.IsSixHome) {
		t.Fatalf("a running endpoint left the six row the home: %v", ids(entries))
	}
	h := sixHomeTUI(t, tui.Config{Entries: entries, Last: browser.Last{ID: "six"}})
	if r := h.rows()[0]; strings.Contains(r, "six ") || !strings.Contains(r, "best match") {
		t.Fatalf("first row %q:\n%s", r, h.view())
	}
	h.keys("enter")
	if len(h.started) != 1 || flow.IsSix(h.started[0].Entries[0]) {
		t.Fatalf("enter went with %+v", h.started)
	}
}

func TestTUISixHomeRowIsTheDetectedProfile(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a folder this user can't list")
	}
	h, o, d := markedSixHome(t)
	root := sixRootIn(h)
	if err := os.Chmod(root, 0o111); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(root, 0o755) })
	if len(browser.FindSixProfiles(o)) != 0 {
		t.Skip("this file system lists a folder without read permission")
	}
	entries := flow.PickerEntries(o, installedOnly(), d, true)
	i := slices.IndexFunc(entries, flow.IsSixHome)
	if i < 0 || entries[i].Six.Dir != d.Six.Dir {
		t.Fatalf("no home row for the detected profile: %v", ids(entries))
	}

	_ = os.Chmod(root, 0o755)
	upper := filepath.Join(root, "Browser-Coding-Agent-Chrome")
	if err := os.Mkdir(upper, 0o700); err != nil {
		if errors.Is(err, os.ErrExist) {
			return
		}
		t.Fatal(err)
	}
	entries = flow.PickerEntries(o, installedOnly(), d, true)
	var six []browser.Entry
	for _, e := range entries {
		if e.ID == "six" {
			six = append(six, e)
		}
	}
	if len(six) != 1 || !flow.IsSixHome(six[0]) || six[0].Six.Dir != d.Six.Dir {
		t.Fatalf("six rows %+v", six)
	}
}

func TestTUIShowsSixWarningsBeforeEnter(t *testing.T) {
	d := browser.SixData{Found: true, Local: true, Unknown: true}
	lines := flow.SixNotices(d, false)
	want := []string{strings.TrimPrefix(unsureLine, "slicc: "), strings.TrimPrefix(localLine, "slicc: ")}
	if !slices.Equal(lines, want) {
		t.Fatalf("notices %q, want %q", lines, want)
	}
	h := sixHomeTUI(t, tui.Config{Entries: installedOnly(), Warning: strings.Join(lines, "\n")})
	view := h.view()
	for _, w := range want {
		if !strings.Contains(strings.Join(strings.Fields(view), " "), w) {
			t.Fatalf("the picker doesn't show %q:\n%s", w, view)
		}
	}
}
