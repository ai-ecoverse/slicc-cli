package integration

import (
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

type fenceEnv struct {
	*linkEnv
	home, slicc, fnox, jerk string
	ro, rw, out             *fsClient
}

func fenceRel() (slicc, jerk string) {
	switch runtime.GOOS {
	case "darwin":
		return "Library/Application Support/slicc", ".local/state/slicc-jerk"
	case "windows":
		return "Roaming/slicc", "Local/slicc-jerk"
	}
	return ".config/slicc", ".local/state/slicc-jerk"
}

func fenceSixRoot() string {
	switch runtime.GOOS {
	case "darwin":
		return "Library/Application Support/Slicc/profiles"
	case "windows":
		return "Local/Slicc/profiles"
	}
	return ".local/state/slicc/profiles"
}

func setupFence(t *testing.T) *fenceEnv {
	t.Helper()
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(tmp, fsSecret)
	slicc, jerk := fenceRel()
	e := &fenceEnv{home: home, slicc: slicc, fnox: ".config/fnox", jerk: jerk}
	writeFile(t, filepath.Join(home, filepath.FromSlash(slicc), "vault-test.key"), "pairing key")
	writeFile(t, filepath.Join(home, ".config", "fnox", "config.toml"), "[secrets]")
	writeFile(t, filepath.Join(home, ".config", "fnox", "sub", "x.txt"), "x")
	writeFile(t, filepath.Join(home, ".local", "state", "fnox", "leases", "l.json"), "lease")
	writeFile(t, filepath.Join(home, ".local", "share", "fnox", "plugins", "p.lua"), "plugin")
	writeFile(t, filepath.Join(home, "plugs", "q.lua"), "plugin")
	writeFile(t, filepath.Join(home, filepath.FromSlash(jerk), "leases.toml"), "lease map")
	writeFile(t, filepath.Join(home, ".config", "other", "ok.txt"), "ok")
	writeFile(t, filepath.Join(home, "project", "readme.md"), "hi")
	outside := filepath.Join(tmp, "outside")
	writeFile(t, filepath.Join(outside, "six-data", "Default", "Preferences"), "six's prefs")
	writeFile(t, filepath.Join(outside, "ok.txt"), "ok")
	if runtime.GOOS != "windows" {
		root := filepath.Join(home, filepath.FromSlash(fenceSixRoot()))
		if err := os.MkdirAll(root, 0o755); err != nil {
			t.Fatal(err)
		}
		mustSymlink(t, filepath.Join(outside, "six-data"), filepath.Join(root, "browser-coding-agent-chrome"))
	}
	env := []string{
		"HOME=" + home, "USERPROFILE=" + home,
		"APPDATA=" + filepath.Join(home, "Roaming"), "LOCALAPPDATA=" + filepath.Join(home, "Local"),
		"XDG_CONFIG_HOME=" + filepath.Join(home, ".config"), "XDG_STATE_HOME=" + filepath.Join(home, ".local", "state"),
		"XDG_DATA_HOME=" + filepath.Join(home, ".local", "share"), "XDG_CACHE_HOME=" + filepath.Join(home, ".cache"),
		"FNOX_AGE_KEY_FILE=" + filepath.Join(home, "keys", "age.txt"),
		"FNOX_CONFIG_DIR=", "FNOX_STATE_DIR=", "FNOX_DATA_DIR=", "SLICC_JERK_CONFIG=",
		"FNOX_PLUGINS_DIR=" + filepath.Join(home, "plugs"),
	}
	e.linkEnv = setupLinkEnv(t, false, env,
		"--mount", home+":home:ro",
		"--mount", home+":rw",
		"--mount", filepath.Join(home, ".config", "fnox")+":fnox",
		"--mount", filepath.Join(home, ".config", "fnox", "sub")+":fnoxsub",
		"--mount", filepath.Join(home, filepath.FromSlash(slicc))+":slicc",
		"--mount", filepath.Join(home, ".config", "other")+":other",
		"--mount", outside+":outside",
	)
	e.ro = &fsClient{p: e.p, mount: "home", secret: fsSecret}
	e.rw = &fsClient{p: e.p, mount: "rw", secret: fsSecret}
	e.out = &fsClient{p: e.p, mount: "outside", secret: fsSecret}
	return e
}

func TestFSFence(t *testing.T) {
	e := setupFence(t)
	t.Run("fenced folders aren't mounted", e.testFenceMounts)
	t.Run("fenced paths are refused", e.testFencePaths)
	t.Run("ancestors can't be moved", e.testFenceAncestors)
	t.Run("short names are fenced too", e.testFenceShortNames)
	t.Run("watch hides fenced paths", e.testFenceWatch)
}

func (e *fenceEnv) testFenceMounts(t *testing.T) {
	var h struct {
		Mounts []struct {
			Name string `json:"name"`
		} `json:"mounts"`
	}
	e.p.eval("linkTest.ready()", &h)
	var names []string
	for _, m := range h.Mounts {
		names = append(names, m.Name)
	}
	if strings.Join(names, ",") != "home,rw,other,outside" {
		t.Fatalf("mounts %v", names)
	}
	errs := e.a.stderr.String()
	for _, name := range []string{"fnox", "fnoxsub", "slicc"} {
		if !strings.Contains(errs, ":"+name+": slicc never shares this folder") {
			t.Fatalf("no warning for %s:\n%s", name, errs)
		}
	}
}

func (e *fenceEnv) testFencePaths(t *testing.T) {
	refused := []string{
		e.fnox, e.fnox + "/config.toml", e.fnox + "/sub/x.txt",
		e.slicc, e.slicc + "/vault-test.key", e.slicc + "/missing",
		e.jerk, e.jerk + "/leases.toml",
		"keys/age.txt",
		".local/state/fnox/leases/l.json", ".local/share/fnox", ".local/share/fnox/plugins/p.lua", "plugs/q.lua",
	}
	if runtime.GOOS != "linux" {
		refused = append(refused, strings.ToUpper(e.fnox)+"/config.toml")
	}
	for _, c := range []*fsClient{e.ro, e.rw} {
		for _, p := range refused {
			c.errno(t, "stat", map[string]any{"path": p}, "EACCES")
		}
		c.errno(t, "open", map[string]any{"path": e.fnox + "/config.toml"}, "EACCES")
		c.errno(t, "list", map[string]any{"path": e.fnox}, "EACCES")
		if l := c.list(t, ".config"); l["fnox"] == nil || l["other"] == nil {
			t.Fatalf("list .config: %v", l)
		}
		c.ok(t, "stat", map[string]any{"path": ".config/other/ok.txt"})
	}
	if r := e.ro.js(t, "list", "home", e.fnox); r.reset() != "EACCES" || !strings.Contains(r.str("detail"), "slicc never shares this path") {
		t.Fatalf("list %s: %v", e.fnox, r)
	}
	e.rw.errno(t, "open", map[string]any{"path": e.fnox + "/new.toml", "create": true}, "EACCES")
	e.rw.errno(t, "mkdir", map[string]any{"path": e.fnox + "/d"}, "EACCES")
	e.rw.errno(t, "setattr", map[string]any{"path": e.fnox + "/config.toml", "size": 0}, "EACCES")
	e.rw.errno(t, "unlink", map[string]any{"path": e.fnox + "/config.toml"}, "EACCES")
	if runtime.GOOS != "windows" {
		mustSymlink(t, filepath.Join(e.home, ".config", "fnox"), filepath.Join(e.home, "fnox-link"))
		e.rw.errno(t, "stat", map[string]any{"path": "fnox-link/config.toml"}, "EACCES")
		e.rw.errno(t, "open", map[string]any{"path": "fnox-link/config.toml"}, "EACCES")
		key := keyOf(t, e.rw, path.Dir(e.jerk))
		e.rw.errno(t, "open", checkedCreateArgs(e.jerk, key), "EACCES")
		e.rw.errno(t, "open", checkedCreateArgs(e.jerk+"/new.toml", key), "EACCES")
		for _, p := range []string{e.fnox, e.fnox + "/config.toml", e.slicc + "/missing/x"} {
			e.rw.errno(t, "stat", linkless(p), "EACCES")
			e.rw.errno(t, "open", linkless(p, "write", true, "create", true), "EACCES")
			e.rw.errno(t, "unlink", linkless(p), "EACCES")
			if r := e.rw.listWith(t, p, map[string]any{"nofollow": true}); r.reset() != "EACCES" {
				t.Fatalf("list %s: %v", p, r)
			}
		}
	}
	e.out.ok(t, "stat", map[string]any{"path": "ok.txt"})
	if runtime.GOOS != "windows" {
		e.out.errno(t, "stat", map[string]any{"path": "six-data/Default/Preferences"}, "EACCES")
		e.out.errno(t, "open", map[string]any{"path": "six-data/Default/Preferences"}, "EACCES")
		e.out.errno(t, "list", map[string]any{"path": "six-data"}, "EACCES")
		if l := e.out.list(t, ""); l["six-data"] == nil || l["ok.txt"] == nil {
			t.Fatalf("list of the folder that holds six's linked profile: %v", l)
		}
	}
	if got := readFile(t, filepath.Join(e.home, ".config", "fnox", "config.toml")); got != "[secrets]" {
		t.Fatalf("fnox config changed: %q", got)
	}
}

func (e *fenceEnv) testFenceAncestors(t *testing.T) {
	c := e.rw
	c.errno(t, "rename", map[string]any{"from": ".config", "to": "cfg"}, "EACCES")
	c.errno(t, "rename", map[string]any{"from": e.fnox, "to": "fnox-moved"}, "EACCES")
	c.errno(t, "rmdir", map[string]any{"path": ".config"}, "EACCES")
	c.ok(t, "mkdir", map[string]any{"path": "staging"})
	c.errno(t, "rename", map[string]any{"from": "staging", "to": "keys"}, "EACCES")
	if runtime.GOOS != "windows" {
		c.errno(t, "symlink", map[string]any{"target": "staging", "path": "keys"}, "EACCES")
	}
	c.ok(t, "rename", map[string]any{"from": "staging", "to": "staged"})
	c.ok(t, "rename", map[string]any{"from": ".config/other/ok.txt", "to": ".config/other/ok2.txt"})
	if _, err := os.Stat(filepath.Join(e.home, ".config", "fnox", "config.toml")); err != nil {
		t.Fatal(err)
	}
}

func (e *fenceEnv) testFenceWatch(t *testing.T) {
	w := e.rw.watch(t, "rw")
	time.Sleep(300 * time.Millisecond)
	at := w.mark(t)
	writeFile(t, filepath.Join(e.home, ".config", "fnox", "config.toml"), "[secrets]\nA = 1")
	writeFile(t, filepath.Join(e.home, filepath.FromSlash(e.jerk), "leases.toml"), "changed")
	time.Sleep(200 * time.Millisecond)
	writeFile(t, filepath.Join(e.home, "project", "readme.md"), "changed")
	w.until(t, at, "project/readme.md", changed("rw", "project/readme.md"))
	time.Sleep(200 * time.Millisecond)
	lines, _ := w.state(t)
	for _, l := range lines[at:] {
		for _, p := range paths(l) {
			if strings.HasPrefix(p, e.fnox) || strings.HasPrefix(p, e.jerk) || p == ".config" || p == path.Dir(e.jerk) {
				t.Fatalf("watch showed %q: %v", p, lines[at:])
			}
		}
	}
}

func (e *fenceEnv) testFenceShortNames(t *testing.T) {
	short := shortName(filepath.Join(e.home, ".config", "fnox"))
	parent := shortName(filepath.Join(e.home, ".config"))
	if short == "" || short == "fnox" || parent == "" || parent == ".config" {
		t.Skip("no 8.3 names on this volume")
	}
	c := e.rw
	c.errno(t, "stat", map[string]any{"path": ".config/" + short}, "EACCES")
	c.errno(t, "stat", map[string]any{"path": parent + "/" + short + "/config.toml"}, "EACCES")
	c.errno(t, "rename", map[string]any{"from": ".config/" + short, "to": "moved"}, "EACCES")
	c.errno(t, "rename", map[string]any{"from": parent, "to": "moved"}, "EACCES")
}

func TestFSFenceFnoxSocketFallback(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fnox's daemon sockets are Unix only")
	}
	home := t.TempDir()
	env := []string{"HOME=" + home, "TMPDIR=" + t.TempDir(), "XDG_RUNTIME_DIR="}
	base := "/tmp"
	if runtime.GOOS == "darwin" {
		out, err := exec.Command("/usr/bin/getconf", "DARWIN_USER_TEMP_DIR").Output()
		if err != nil {
			t.Fatal(err)
		}
		base, env[1] = strings.TrimSpace(string(out)), "TMPDIR="
	}
	dir := filepath.Join(base, "fnox-"+strconv.Itoa(os.Geteuid()))
	if _, err := os.Stat(dir); os.IsNotExist(err) {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Skip(err)
		}
		t.Cleanup(func() { _ = os.Remove(dir) })
	}
	e := setupLinkEnv(t, false, env, "--mount", dir+":sock", "--mount", home+":home")
	var h struct {
		Mounts []struct {
			Name string `json:"name"`
		} `json:"mounts"`
	}
	e.p.eval("linkTest.ready()", &h)
	if len(h.Mounts) != 1 || h.Mounts[0].Name != "home" {
		t.Fatalf("mounts %v", h.Mounts)
	}
	if errs := e.a.stderr.String(); !strings.Contains(errs, ":sock: slicc never shares this folder") {
		t.Fatalf("no warning for %s:\n%s", dir, errs)
	}
}
