package integration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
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
	wwwMarker     = "Default/IndexedDB/https_www.sliccy.ai_0.indexeddb.leveldb"
	localMarker   = "Default/IndexedDB/http_localhost_5710_0.indexeddb.leveldb"
	homeLine      = "slicc: SLICC six's Chrome profile holds six's data, so SLICC opens there, on https://www.sliccy.ai/7/, where six moves into SLICC 7 in place (as with --profile six). Use --profile or --cdp to choose another."
	unsureLine    = "slicc: couldn't tell for sure that SLICC six's Chrome profile holds six's data, so SLICC opens as usual; to move six into SLICC 7 in place, run slicc --profile six"
	localLine     = "slicc: SLICC six's Chrome profile also holds data from six before June 2026, on http://localhost:5710; SLICC can't move it, so it stays in six's profile as it is."
	fallbackMsg   = "No SLICC browser or debugging endpoint found, so SLICC opens in your default browser for pairing."
	noSliccyRules = "--host-resolver-rules=MAP www.sliccy.ai ~NOTFOUND, MAP seven.sliccy.ai ~NOTFOUND"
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

func launchSixChrome(t *testing.T, extra ...string) (fakeHome, string, *chromeProc) {
	t.Helper()
	h := newFakeHome(t)
	dir := filepath.Join(sixRootIn(h), "browser-coding-agent-chrome")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return h, dir, launchBrowserIn(t, dir, 0, nil, extra...)
}

func requireNoSevenPrefs(t *testing.T, dir string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, "Default", "Preferences"))
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	var prefs struct {
		Tuning json.RawMessage `json:"performance_tuning"`
		Freeze *bool           `json:"tab_freezing_enabled"`
	}
	if err := json.Unmarshal(raw, &prefs); err != nil {
		return
	}
	if prefs.Freeze != nil || strings.Contains(string(prefs.Tuning), "sliccy.ai") {
		t.Fatalf("slicc merged seven's prefs into six's profile: %s", raw)
	}
}

func envOptions(h fakeHome, extra map[string]string) browser.Options {
	o := h.options()
	m := envMap(h.env)
	for k, v := range extra {
		m[k] = v
	}
	o.Getenv = func(k string) string { return m[k] }
	o.LookupEnv = func(k string) (string, bool) { v, ok := m[k]; return v, ok }
	return o
}

func TestSixHomeIsChosenOnlyWhereSliccWouldFallBack(t *testing.T) {
	h := newFakeHome(t)
	o := h.options()
	chrome := browser.Entry{ID: "chrome", Kind: browser.KindInstalled, Installed: &browser.Installed{ID: "chrome", Engine: browser.EngineChromium}}
	app := browser.Entry{ID: "electron:app", Kind: browser.KindInstalled, Installed: &browser.Installed{ID: "electron:app", Engine: browser.EngineElectron}}
	endpoint := browser.Entry{ID: "cdp:127.0.0.1:9300", Kind: browser.KindEndpoint, Endpoint: &browser.Endpoint{CDP: "http://127.0.0.1:9300"}}
	sixEP := browser.Entry{ID: "cdp:127.0.0.1:9301", Kind: browser.KindEndpoint, Tier: browser.TierSix, Endpoint: &browser.Endpoint{CDP: "http://127.0.0.1:9301", Six: true}}
	torn := browser.Entry{ID: "cdp:127.0.0.1:9302", Kind: browser.KindEndpoint, Tier: browser.TierSix, Endpoint: &browser.Endpoint{CDP: "http://127.0.0.1:9302", Six: true, Conflict: true}}
	cases := []struct {
		name    string
		entries []browser.Entry
		want    bool
	}{
		{"nothing at all", nil, true},
		{"an installed browser without a SLICC profile", []browser.Entry{chrome, app}, true},
		{"only SLICC six's Chrome, running", []browser.Entry{sixEP}, true},
		{"the pair row", []browser.Entry{flow.PairEntry()}, true},
		{"a running endpoint", []browser.Entry{chrome, endpoint}, false},
		{"a running endpoint next to six's", []browser.Entry{sixEP, endpoint}, false},
	}
	for _, c := range cases {
		if got := flow.SixHomeWins(o, c.entries); got != c.want {
			t.Errorf("%s: six home %v, want %v", c.name, got, c.want)
		}
	}
	symlinkOrSkip(t, t.TempDir(), filepath.Join(h.profilesDir(), "chrome"))
	if flow.SixHomeWins(o, []browser.Entry{chrome, sixEP}) {
		t.Error("a SLICC profile reached through a symlink lost to six's profile")
	}

	h = newFakeHome(t)
	o = h.options()
	makeSixTree(t, browser.SixProfileFor(o, 0).Dir, "")
	markSixData(t, browser.SixProfileFor(o, 0).Dir, wwwMarker)
	d := browser.FindSixHome(o)
	if got := flow.DecideSix(d, o, []browser.Entry{chrome}); !got.Chosen || got.Unknown {
		t.Fatalf("a marked six profile and nothing else: %+v", got)
	}
	if got := flow.DecideSix(d, o, []browser.Entry{chrome, endpoint}); got.Chosen || got.Unknown {
		t.Fatalf("a running endpoint: %+v", got)
	}
	if got := flow.DecideSix(d, o, []browser.Entry{chrome, torn}); got.Chosen || !got.Unknown {
		t.Fatalf("an endpoint discovery can't tell apart: %+v", got)
	}
	if got := flow.DecideSix(d, o, []browser.Entry{chrome, endpoint, torn}); got.Chosen || !got.Unknown {
		t.Fatalf("an endpoint discovery can't tell apart, next to one that hosts seven: %+v", got)
	}
	if got := flow.DecideSix(browser.SixData{Six: d.Six, Found: true}, o, nil); got.Chosen || got.Unknown {
		t.Fatalf("no www data: %+v", got)
	}
}

func TestSixDetectionFailsClosedOnUnusualLayouts(t *testing.T) {
	type layout struct {
		name    string
		set     func(t *testing.T, h fakeHome) map[string]string
		unknown bool
	}
	defaultDir := func(h fakeHome) string { return filepath.Join(sixRootIn(h), "browser-coding-agent-chrome") }
	link := func(t *testing.T, target, at string) {
		t.Helper()
		symlinkOrSkip(t, target, at)
	}
	layouts := []layout{
		{"the usual default", func(t *testing.T, h fakeHome) map[string]string {
			makeSixTree(t, defaultDir(h), "")
			markSixData(t, defaultDir(h), wwwMarker)
			return nil
		}, false},
		{"the default links to a port variant", func(t *testing.T, h fakeHome) map[string]string {
			variant := filepath.Join(sixRootIn(h), "browser-coding-agent-chrome-5720")
			makeSixTree(t, variant, "")
			markSixData(t, variant, wwwMarker)
			link(t, variant, defaultDir(h))
			return nil
		}, true},
		{"the default links into seven-profiles", func(t *testing.T, h fakeHome) map[string]string {
			chrome := filepath.Join(h.profilesDir(), "chrome")
			makeSixTree(t, chrome, "")
			markSixData(t, chrome, wwwMarker)
			link(t, chrome, defaultDir(h))
			return nil
		}, true},
		{"seven-profiles links to six's root", func(t *testing.T, h fakeHome) map[string]string {
			makeSixTree(t, defaultDir(h), "")
			markSixData(t, defaultDir(h), wwwMarker)
			link(t, sixRootIn(h), h.profilesDir())
			return nil
		}, true},
		{"the override is inside seven-profiles", func(t *testing.T, h fakeHome) map[string]string {
			dir := filepath.Join(h.profilesDir(), "work", "saved-six")
			makeSixTree(t, dir, "")
			markSixData(t, dir, wwwMarker)
			return map[string]string{"SLICC_USER_DATA_DIR": dir}
		}, true},
		{"the override holds seven-profiles", func(t *testing.T, h fakeHome) map[string]string {
			dir := filepath.Dir(filepath.Dir(h.profilesDir()))
			markSixData(t, dir, wwwMarker)
			if err := os.MkdirAll(h.profilesDir(), 0o700); err != nil {
				t.Fatal(err)
			}
			return map[string]string{"SLICC_USER_DATA_DIR": dir}
		}, true},
		{"an unusual layout without six's data", func(t *testing.T, h fakeHome) map[string]string {
			chrome := filepath.Join(h.profilesDir(), "chrome")
			makeSixTree(t, chrome, "")
			link(t, chrome, defaultDir(h))
			return nil
		}, false},
	}
	for _, l := range layouts {
		t.Run(l.name, func(t *testing.T) {
			h := newFakeHome(t)
			o := envOptions(h, l.set(t, h))
			d := browser.FindSixHome(o)
			if d.Unknown != l.unknown {
				t.Fatalf("unknown %v, want %v: %+v", d.Unknown, l.unknown, d)
			}
			if got := flow.DecideSix(d, o, nil); d.WWW && got.Chosen == l.unknown {
				t.Fatalf("chosen %v: %+v", got.Chosen, got)
			}
		})
	}
}

type recordedFS struct {
	calls []string
}

func (r *recordedFS) Stat(name string) (fs.FileInfo, error) {
	r.calls = append(r.calls, "stat "+name)
	return os.Stat(name)
}

func (r *recordedFS) EvalSymlinks(name string) (string, error) {
	r.calls = append(r.calls, "eval "+name)
	return filepath.EvalSymlinks(name)
}

type failingFS struct {
	bad string
}

func (f failingFS) Stat(name string) (fs.FileInfo, error) {
	if strings.HasSuffix(filepath.ToSlash(name), f.bad) {
		return nil, &fs.PathError{Op: "stat", Path: name, Err: errors.New("too many levels of symbolic links")}
	}
	return os.Stat(name)
}

func (f failingFS) EvalSymlinks(name string) (string, error) {
	return filepath.EvalSymlinks(name)
}

func TestSixDataIsReadWithStatOnly(t *testing.T) {
	base := t.TempDir()
	real, err := filepath.EvalSymlinks(base)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(real, "six", "browser-coding-agent-chrome")
	makeSixTree(t, dir, "")
	markSixData(t, dir, wwwMarker, localMarker)
	look := browser.SixLook{Six: browser.Six{Dir: dir, Label: "six"}, Dir: dir, SixRoot: filepath.Dir(dir), Roots: []string{filepath.Join(real, "seven")}, Legacy: []string{filepath.Join(real, "old")}}
	rec := &recordedFS{}
	if d := browser.SixDataWith(rec, look); !d.Found || !d.WWW || !d.Local || d.Unknown {
		t.Fatalf("six's data: %+v", d)
	}
	var stats []string
	for _, c := range rec.calls {
		op, p, _ := strings.Cut(c, " ")
		switch op {
		case "stat":
			stats = append(stats, p)
		case "eval":
			ok := false
			for _, want := range []string{dir, look.SixRoot, look.Roots[0], look.Legacy[0]} {
				ok = ok || p == want || strings.HasPrefix(want, p+string(filepath.Separator))
			}
			if !ok {
				t.Fatalf("resolved %s, which isn't on a path it was given", p)
			}
		}
	}
	want := []string{dir, filepath.Join(dir, filepath.FromSlash(wwwMarker)), filepath.Join(dir, filepath.FromSlash(localMarker))}
	if !slices.Equal(stats, want) {
		t.Fatalf("stat calls %q, want %q", stats, want)
	}
	for _, bad := range []string{"browser-coding-agent-chrome", wwwMarker, localMarker} {
		if d := browser.SixDataWith(failingFS{bad: bad}, look); !d.Unknown {
			t.Fatalf("a stat error on %s: %+v", bad, d)
		}
	}

	f, err := parser.ParseFile(token.NewFileSet(), filepath.Join("..", "..", "internal", "browser", "sixhome.go"), nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, imp := range f.Imports {
		if p, _ := strconv.Unquote(imp.Path.Value); !slices.Contains([]string{"errors", "io/fs", "path/filepath", "strings"}, p) {
			t.Fatalf("the six detector imports %s", p)
		}
	}
	local := map[string]bool{}
	for _, decl := range f.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok {
			local[fn.Name.Name] = true
		}
	}
	pure := map[string]bool{"filepath.Join": true, "filepath.Base": true, "filepath.Dir": true, "strings.EqualFold": true, "errors.Is": true, "sixNameRE.MatchString": true, "fsys.Stat": true, "fsys.EvalSymlinks": true, "fi.IsDir": true, "samePath": true, "under": true, "append": true}
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		name := ""
		switch fn := call.Fun.(type) {
		case *ast.Ident:
			name = fn.Name
		case *ast.SelectorExpr:
			if x, ok := fn.X.(*ast.Ident); ok {
				name = x.Name + "." + fn.Sel.Name
			}
		}
		if !pure[name] && !local[name] {
			t.Errorf("the six detector calls %s, which is neither its stat interface nor a pure helper", name)
		}
		return true
	})
}

func TestSixRootTellsAnEmptyBaseFromAnUnsetOne(t *testing.T) {
	home := t.TempDir()
	slash := func(p string) string { return strings.ReplaceAll(p, `\`, "/") }
	for _, c := range []struct {
		goos, env, rel, base string
		home                 []string
	}{
		{"linux", "XDG_STATE_HOME", "slicc/profiles", "/base", []string{".local", "state", "slicc", "profiles"}},
		{"windows", "LOCALAPPDATA", `Slicc\profiles`, `C:\base`, []string{"AppData", "Local", "Slicc", "profiles"}},
	} {
		unset := browser.Options{Home: home, Getenv: func(string) string { return "" }, LookupEnv: func(string) (string, bool) { return "", false }}
		empty := browser.Options{Home: home, Getenv: func(string) string { return "" }, LookupEnv: func(k string) (string, bool) { return "", k == c.env }}
		set := browser.Options{Home: home, Getenv: func(string) string { return c.base }, LookupEnv: func(string) (string, bool) { return c.base, true }}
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
		if got := browser.SixRootFor(c.goos, set); !strings.Contains(slash(got), "base/") {
			t.Errorf("%s set: %s", c.env, got)
		}
	}
	if runtime.GOOS == "darwin" {
		return
	}
	h := newFakeHome(t)
	env := "XDG_STATE_HOME"
	if runtime.GOOS == "windows" {
		env = "LOCALAPPDATA"
	}
	o := envOptions(h, map[string]string{env: ""})
	effective := browser.SixRootFor(runtime.GOOS, o)
	conventional := browser.SixRootFor(runtime.GOOS, browser.Options{Home: h.root, Getenv: func(string) string { return "" }, LookupEnv: func(string) (string, bool) { return "", false }})
	private := browser.PrivateDirs(o)
	for _, root := range []string{effective, conventional} {
		if !slices.Contains(private, root) {
			t.Errorf("the share fence leaves out six's root %s: %q", root, private)
		}
	}
}

func TestSixClaimsNeedTheWholeSwitchAndAgreement(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the process table here is ps output")
	}
	ps := func(lines ...string) func(context.Context) ([]byte, error) {
		return func(context.Context) ([]byte, error) { return []byte(strings.Join(lines, "\n") + "\n"), nil }
	}
	discover := func(t *testing.T, o browser.Options, want *fakeCDP) browser.Endpoint {
		t.Helper()
		eps, errs := browser.DiscoverEndpoints(context.Background(), o)
		if len(errs) > 0 {
			t.Fatal(errs)
		}
		for _, ep := range eps {
			if browser.EndpointKey(ep.CDP) == browser.EndpointKey(want.URL) {
				return ep
			}
		}
		t.Fatalf("discovery lost %s: %+v", want.URL, eps)
		return browser.Endpoint{}
	}
	chrome := "/opt/google/chrome/chrome"

	t.Run("a profile whose name starts like six's is not six's", func(t *testing.T) {
		h := newFakeHome(t)
		six := filepath.Join(h.root, "Six")
		makeSixTree(t, six, "")
		archive := six + " Archive"
		makeSixTree(t, archive, "")
		other := newFakeCDP(t, "Chrome/156.0.8078.48", nil)
		o := envOptions(h, map[string]string{"SLICC_USER_DATA_DIR": six})
		o.Processes = ps(fmt.Sprintf("4242 %s --remote-debugging-port=%d --user-data-dir=%s --no-first-run", chrome, other.port, archive))
		if ep := discover(t, o, other); ep.Six || ep.Conflict {
			t.Fatalf("%+v", ep)
		}
	})

	t.Run("a whole quoted switch names six's profile", func(t *testing.T) {
		h := newFakeHome(t)
		dir := filepath.Join(sixRootIn(h), "browser-coding-agent-chrome")
		makeSixTree(t, dir, "")
		six := newFakeCDP(t, "Chrome/156.0.8078.48", nil)
		o := h.options()
		o.Processes = ps(fmt.Sprintf(`4242 %s --remote-debugging-port=%d "--user-data-dir=%s" --no-first-run`, chrome, six.port, dir))
		if ep := discover(t, o, six); !ep.Six || ep.Conflict {
			t.Fatalf("%+v", ep)
		}
	})

	for _, order := range []string{"six's line first", "the other line first"} {
		t.Run("conflicting claims, "+order, func(t *testing.T) {
			h := newFakeHome(t)
			dir := filepath.Join(sixRootIn(h), "browser-coding-agent-chrome")
			makeSixTree(t, dir, "")
			shared := newFakeCDP(t, "Chrome/156.0.8078.48", nil)
			lines := []string{
				fmt.Sprintf("4242 %s --remote-debugging-port=%d --user-data-dir=%s", chrome, shared.port, dir),
				fmt.Sprintf("4243 %s --remote-debugging-port=%d --user-data-dir=%s", chrome, shared.port, filepath.Join(h.root, "elsewhere")),
			}
			if order != "six's line first" {
				slices.Reverse(lines)
			}
			o := h.options()
			o.Processes = ps(lines...)
			if ep := discover(t, o, shared); !ep.Six || !ep.Conflict {
				t.Fatalf("%+v", ep)
			}
		})
	}

	t.Run("a SLICC profile's own file against six's process line", func(t *testing.T) {
		h := newFakeHome(t)
		shared := newFakeCDP(t, "Chrome/156.0.8078.48", nil)
		writeFile(t, filepath.Join(h.profilesDir(), "work", "DevToolsActivePort"), shared.activePort())
		dir := filepath.Join(sixRootIn(h), "browser-coding-agent-chrome")
		makeSixTree(t, dir, "")
		o := h.options()
		o.Processes = ps(fmt.Sprintf("4242 %s --remote-debugging-port=%d --user-data-dir=%s", chrome, shared.port, dir))
		ep := discover(t, o, shared)
		if !ep.Six || !ep.Conflict {
			t.Fatalf("%+v", ep)
		}
		e, err := flow.Default(browser.Rank([]browser.Endpoint{ep}, nil))
		if err == nil {
			t.Fatalf("the default chose an endpoint it can't attribute: %s", e.ID)
		}
		entries := browser.Rank([]browser.Endpoint{ep}, nil)
		picked, _ := flow.PickerEntries(o, entries, browser.SixData{}, false)
		var rows []string
		sixRow := false
		for _, e := range picked {
			rows = append(rows, e.ID)
			sixRow = sixRow || (e.Kind == browser.KindSix && e.Endpoint == nil)
			if e.Endpoint != nil && browser.EndpointKey(e.Endpoint.CDP) == browser.EndpointKey(shared.URL) {
				t.Fatalf("the picker offers %s, which discovery marked conflict, as %s (%s)", shared.URL, e.ID, e.Kind)
			}
		}
		if !sixRow {
			t.Fatalf("picker rows %v: no six row to check ownership through", rows)
		}
		if len(entries) != 1 || !entries[0].Endpoint.Conflict {
			t.Fatalf("discovery lost the conflicted endpoint: %+v", entries)
		}
	})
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

	t.Run("data from six before June 2026 gets one notice, for the folder it is in", func(t *testing.T) {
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
			t.Fatalf("six:5720 is another folder: %q", errOut)
		}
		shared := overrideEnv(env, map[string]string{"SLICC_USER_DATA_DIR": dir})
		if _, errOut, _ := runWithEnv(t, shared, "--json", "--profile", "six:5720"); strings.Count(errOut, localLine) != 1 {
			t.Fatalf("with SLICC_USER_DATA_DIR, six:5720 is the same folder: %q", errOut)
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

	t.Run("an unusual layout: the default as before, with the notice", func(t *testing.T) {
		h, dir, env := setup(t)
		variant := filepath.Join(sixRootIn(h), "browser-coding-agent-chrome-5720")
		makeSixTree(t, variant, "")
		markSixData(t, variant, wwwMarker)
		if err := os.RemoveAll(dir); err != nil {
			t.Fatal(err)
		}
		symlinkOrSkip(t, variant, dir)
		if s := fallsBack(t, env, "--json"); !strings.Contains(s, unsureLine) || strings.Contains(s, homeLine) {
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
	requireNoSevenPrefs(t, dir)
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
	entries, decided := flow.PickerEntries(o, input, d, true)
	if !decided.Chosen || !slices.EqualFunc(input, kept, func(a, b browser.Entry) bool { return a.ID == b.ID && a.Six == b.Six && a.Tier == b.Tier }) {
		t.Fatalf("PickerEntries: %+v, input %v", decided, ids(input))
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
		"SLICC six profiles  moves SLICC six into SLICC 7 in place, on www.sliccy.ai/7/",
		"↵ Moves SLICC six into SLICC 7 in place: opens https://www.sliccy.ai/7/ in SLICC profile six in ",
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

func TestTUIEnterTakesAHostAfterARunInSix(t *testing.T) {
	_, o, d := markedSixHome(t)
	for _, c := range []struct {
		name    string
		entries []browser.Entry
		pair    bool
	}{
		{"a running endpoint", tuiEntries(), true},
		{"only a headless endpoint, without the pair row", []browser.Entry{{ID: "cdp:127.0.0.1:9444", Kind: browser.KindEndpoint, Tier: browser.TierEndpoint, Name: "Headless", Endpoint: &browser.Endpoint{CDP: "http://127.0.0.1:9444", Source: browser.SourceProbe, UserAgent: "HeadlessChrome/141.0.0.0", SevenTabs: []browser.Tab{}}}}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			entries, decided := flow.PickerEntries(o, c.entries, d, c.pair)
			if decided.Chosen || slices.ContainsFunc(entries, flow.IsSixHome) {
				t.Fatalf("six's profile became the home: %+v %v", decided, ids(entries))
			}
			h := sixHomeTUI(t, tui.Config{Entries: entries, Last: browser.Last{ID: "six"}})
			h.keys("enter")
			if len(h.started) != 1 || flow.IsSix(h.started[0].Entries[0]) {
				t.Fatalf("enter went with %+v:\n%s", h.started, h.view())
			}
		})
	}
}

func TestTUISixHomeNeedsExactlyOneRowForTheDetectedProfile(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a folder this user can't list")
	}
	h, o, d := markedSixHome(t)
	root := sixRootIn(h)
	if err := os.Chmod(root, 0o311); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(root, 0o755) })
	if len(browser.FindSixProfiles(o)) == 0 {
		entries, decided := flow.PickerEntries(o, installedOnly(), d, true)
		if decided.Chosen || !decided.Unknown || slices.ContainsFunc(entries, flow.IsSixHome) {
			t.Fatalf("an unlistable root: %+v %v", decided, ids(entries))
		}
	}
	_ = os.Chmod(root, 0o755)
	if err := os.Mkdir(filepath.Join(root, "Browser-Coding-Agent-Chrome"), 0o700); errors.Is(err, os.ErrExist) {
		return
	} else if err != nil {
		t.Fatal(err)
	}
	entries, decided := flow.PickerEntries(o, installedOnly(), d, true)
	if decided.Chosen || !decided.Unknown || slices.ContainsFunc(entries, flow.IsSixHome) {
		t.Fatalf("two folders named like six's default: %+v %v", decided, ids(entries))
	}
}
