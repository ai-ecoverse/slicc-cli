//go:build windows

package integration

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

type ps1Release struct {
	root, base, native, other string
	payload                   map[string][]byte
}

func ps1Build(t *testing.T, version string) []byte {
	t.Helper()
	out := filepath.Join(t.TempDir(), "slicc.exe")
	build := exec.Command("go", "build", "-trimpath", "-buildvcs=false", "-ldflags", "-s -w -X main.version="+version, "-o", out, "../../cmd/slicc")
	build.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=windows", "GOARCH="+runtime.GOARCH)
	if msg, err := build.CombinedOutput(); err != nil {
		t.Errorf("building %s: %v\n%s", version, err, msg)
		return nil
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Error(err)
		return nil
	}
	return data
}

func ps1Stage(t *testing.T, dir string, files map[string][]byte, sums map[string][]byte) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	var names []string
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for name := range sums {
		names = append(names, name)
	}
	slices.Sort(names)
	var list strings.Builder
	for _, name := range names {
		sum := sha256.Sum256(sums[name])
		fmt.Fprintf(&list, "%s  %s\n", hex.EncodeToString(sum[:]), name)
	}
	if err := os.WriteFile(filepath.Join(dir, "SHA256SUMS"), []byte(list.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}

func newPS1Release(t *testing.T) *ps1Release {
	t.Helper()
	other := map[string]string{"amd64": "arm64", "arm64": "amd64"}[runtime.GOARCH]
	if other == "" {
		t.Fatalf("no Windows release for %s", runtime.GOARCH)
	}
	r := &ps1Release{root: t.TempDir(), native: "slicc-windows-" + runtime.GOARCH + ".exe", other: "slicc-windows-" + other + ".exe"}
	script, err := os.ReadFile("../../install.ps1")
	if err != nil {
		t.Fatal(err)
	}
	sh, err := os.ReadFile("../../install.sh")
	if err != nil {
		t.Fatal(err)
	}
	versions := []string{"1.1.0", "1.0.0", "9.9.9"}
	built := make([][]byte, len(versions))
	var wg sync.WaitGroup
	for i, v := range versions {
		wg.Add(1)
		go func() {
			defer wg.Done()
			built[i] = ps1Build(t, v)
		}()
	}
	wg.Wait()
	for i, b := range built {
		if b == nil {
			t.Fatalf("building %s failed", versions[i])
		}
	}
	latest := map[string][]byte{r.native: built[0], r.other: append(slices.Clone(built[0]), []byte(other)...), "install.ps1": script, "install.sh": sh}
	older := map[string][]byte{r.native: built[1], "install.ps1": script}
	r.payload = latest
	ps1Stage(t, filepath.Join(r.root, "latest", "download"), latest, latest)
	ps1Stage(t, filepath.Join(r.root, "download", "v1.0.0"), older, older)
	tampered := map[string][]byte{r.native: append(slices.Clone(latest[r.native]), 'x')}
	ps1Stage(t, filepath.Join(r.root, "tampered", "latest", "download"), tampered, latest)
	missing := map[string][]byte{r.native: latest[r.native]}
	ps1Stage(t, filepath.Join(r.root, "missing", "latest", "download"), missing, map[string][]byte{r.other: latest[r.other], "install.ps1": script})
	echo := map[string][]byte{r.native: ps1BuildEcho(t)}
	ps1Stage(t, filepath.Join(r.root, "echo", "latest", "download"), echo, echo)
	alien := map[string][]byte{r.native: []byte("MZ this is not a Windows program\r\n")}
	ps1Stage(t, filepath.Join(r.root, "alien", "latest", "download"), alien, alien)
	wrong := map[string][]byte{r.native: built[2]}
	ps1Stage(t, filepath.Join(r.root, "wrong", "download", "v1.0.0"), wrong, wrong)
	files := http.FileServer(http.Dir(r.root))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		files.ServeHTTP(w, req)
	}))
	t.Cleanup(srv.Close)
	r.base = srv.URL
	return r
}

func ps1BuildEcho(t *testing.T) []byte {
	t.Helper()
	out := filepath.Join(t.TempDir(), "argecho.exe")
	build := exec.Command("go", "build", "-ldflags", "-X main.version=1.1.0", "-o", out, "./testdata/argecho")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if msg, err := build.CombinedOutput(); err != nil {
		t.Fatalf("building argecho: %v\n%s", err, msg)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

type ps1Shell struct{ name, path string }

func ps1Shells(t *testing.T) []ps1Shell {
	t.Helper()
	sys := os.Getenv("SystemRoot")
	desktop := filepath.Join(sys, "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
	core, err := exec.LookPath("pwsh")
	if err != nil {
		t.Fatalf("PowerShell 7 isn't installed: %v", err)
	}
	if _, err := os.Stat(desktop); err != nil {
		t.Fatalf("Windows PowerShell 5.1 isn't installed: %v", err)
	}
	return []ps1Shell{{"powershell", desktop}, {"pwsh", core}}
}

func ps1Run(t *testing.T, shell string, env []string, args ...string) result {
	t.Helper()
	cmd := exec.Command(shell, append([]string{"-NoLogo", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass"}, args...)...)
	cmd.Env = env
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	code := 0
	if exit, ok := err.(*exec.ExitError); ok {
		code = exit.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return result{stdout.String(), stderr.String(), code}
}

func ps1Quote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

func ps1Words(args ...string) string {
	var q []string
	for _, a := range args {
		if strings.HasPrefix(a, "-") && a != "--" {
			q = append(q, a)
		} else {
			q = append(q, ps1Quote(a))
		}
	}
	return strings.Join(q, " ")
}

var ps1Keys atomic.Int32

func ps1Env(t *testing.T, base string, extra ...string) []string {
	t.Helper()
	key := fmt.Sprintf(`Software\slicc-install-it\%d-%d`, os.Getpid(), ps1Keys.Add(1))
	t.Cleanup(func() {
		if err := registry.DeleteKey(registry.CURRENT_USER, key); err != nil && err != registry.ErrNotExist {
			t.Errorf("deleting HKCU\\%s: %v", key, err)
		}
	})
	env := []string{"SLICC_INSTALL_PATH_KEY=" + key}
	for _, kv := range isolatedEnv(t) {
		switch strings.ToUpper(strings.SplitN(kv, "=", 2)[0]) {
		case "VERSION", "INSTALL_DIR":
			continue
		}
		env = append(env, kv)
	}
	return append(append(env, extra...), "SLICC_INSTALL_BASE_URL="+base)
}

func ps1EnvValue(env []string, key string) string {
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok && strings.EqualFold(k, key) {
			return v
		}
	}
	return ""
}

func ps1Piped(base string) string {
	return "irm " + ps1Quote(base+"/latest/download/install.ps1") + " | iex"
}

func ps1Block(base string, args ...string) string {
	return "& ([scriptblock]::Create((irm " + ps1Quote(base+"/latest/download/install.ps1") + "))) " + ps1Words(args...)
}

func ps1Wrapped(base string, args ...string) string {
	return "& { $installer = Invoke-RestMethod " + ps1Quote(base+"/latest/download/install.ps1") + "; & ([scriptblock]::Create($installer)) @args } " + ps1Words(args...)
}

type ps1Value struct {
	present bool
	kind    uint32
	text    string
	raw     []byte
}

func ps1ReadValue(t *testing.T, key string) ps1Value {
	t.Helper()
	k, err := registry.OpenKey(registry.CURRENT_USER, key, registry.QUERY_VALUE)
	if err == registry.ErrNotExist {
		return ps1Value{}
	}
	if err != nil {
		t.Fatalf("opening HKCU\\%s: %v", key, err)
	}
	defer func() { _ = k.Close() }()
	n, kind, err := k.GetValue("Path", nil)
	if err == registry.ErrNotExist {
		return ps1Value{}
	}
	if err != nil {
		t.Fatalf("reading HKCU\\%s\\Path: %v", key, err)
	}
	raw := make([]byte, n)
	if _, _, err := k.GetValue("Path", raw); err != nil {
		t.Fatalf("reading HKCU\\%s\\Path: %v", key, err)
	}
	v := ps1Value{present: true, kind: kind, raw: raw}
	if kind == registry.SZ || kind == registry.EXPAND_SZ {
		if v.text, _, err = k.GetStringValue("Path"); err != nil {
			t.Fatalf("reading HKCU\\%s\\Path: %v", key, err)
		}
	}
	return v
}

func ps1Seed(t *testing.T, key string, kind uint32, value string) {
	t.Helper()
	k, _, err := registry.CreateKey(registry.CURRENT_USER, key, registry.SET_VALUE)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = k.Close() }()
	switch kind {
	case registry.SZ:
		err = k.SetStringValue("Path", value)
	case registry.EXPAND_SZ:
		err = k.SetExpandStringValue("Path", value)
	case registry.DWORD:
		err = k.SetDWordValue("Path", 7)
	}
	if err != nil {
		t.Fatal(err)
	}
}

func ps1PathEntries(t *testing.T, env []string, dir string) int {
	t.Helper()
	v := ps1ReadValue(t, ps1EnvValue(env, "SLICC_INSTALL_PATH_KEY"))
	if v.kind != registry.EXPAND_SZ {
		t.Errorf("the user PATH is registry type %d, want REG_EXPAND_SZ", v.kind)
	}
	n := 0
	for _, e := range strings.Split(v.text, ";") {
		if strings.EqualFold(strings.TrimRight(e, `\`), strings.TrimRight(dir, `\`)) {
			n++
		}
	}
	return n
}

func ps1Holds(t *testing.T, dir string, want ...string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names, extra []string
	for _, e := range entries {
		names = append(names, e.Name())
		if !slices.Contains(want, e.Name()) {
			extra = append(extra, e.Name())
		}
	}
	for _, w := range want {
		if !slices.Contains(names, w) {
			t.Fatalf("%s holds %v, without %s", dir, names, w)
		}
	}
	return extra
}

func ps1OnlySlicc(t *testing.T, dir string, keep ...string) {
	t.Helper()
	if extra := ps1Holds(t, dir, append([]string{"slicc.exe"}, keep...)...); len(extra) > 0 {
		t.Fatalf("%s holds %v besides slicc.exe and %v", dir, extra, keep)
	}
}

var ps1Keep = map[string]string{"keep.txt": "the user's file\n", "slicc.exe.old": "the user's own backup\n"}

func ps1SeedKeep(t *testing.T, dir string) []string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	var names []string
	for name, body := range ps1Keep {
		writeFile(t, filepath.Join(dir, name), body)
		names = append(names, name)
	}
	return names
}

func ps1CheckKeep(t *testing.T, dir string) {
	t.Helper()
	for name, body := range ps1Keep {
		got, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || string(got) != body {
			t.Fatalf("%s changed: %q, %v", filepath.Join(dir, name), got, err)
		}
	}
}

func ps1Hash(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func TestWindowsInstaller(t *testing.T) {
	t.Cleanup(func() { _ = registry.DeleteKey(registry.CURRENT_USER, `Software\slicc-install-it`) })
	r := newPS1Release(t)
	realPath := ps1ReadValue(t, "Environment")
	t.Cleanup(func() {
		if after := ps1ReadValue(t, "Environment"); after.present != realPath.present || after.kind != realPath.kind || !bytes.Equal(after.raw, realPath.raw) {
			t.Errorf("the real user PATH changed")
		}
	})
	shells := ps1Shells(t)

	t.Run("piped default install, re-run and PATH", func(t *testing.T) {
		for _, sh := range shells {
			env := ps1Env(t, r.base)
			dir := filepath.Join(ps1EnvValue(env, "LOCALAPPDATA"), "Programs", "slicc")
			bin := filepath.Join(dir, "slicc.exe")
			res := ps1Run(t, sh.path, env, "-Command", ps1Piped(r.base))
			if res.code != 0 || !strings.Contains(res.stdout, "downloading "+r.native+" from "+r.base+"/latest/download") || !strings.Contains(res.stdout, "installed slicc 1.1.0 at "+bin) || !strings.Contains(res.stdout, "added "+dir+" to your user PATH") {
				t.Fatalf("%s: %+v", sh.name, res)
			}
			if got := versionOf(t, bin); got != "slicc 1.1.0" {
				t.Fatalf("%s: %s says %q", sh.name, bin, got)
			}
			if n := ps1PathEntries(t, env, dir); n != 1 {
				t.Fatalf("%s: the user PATH names %s %d times", sh.name, dir, n)
			}
			ps1OnlySlicc(t, dir)
			if f, err := os.Open(bin + ":Zone.Identifier"); err == nil {
				_ = f.Close()
				t.Fatalf("%s: %s carries a Mark of the Web", sh.name, bin)
			}
			first := ps1Hash(t, bin)
			res = ps1Run(t, sh.path, env, "-Command", ps1Piped(r.base))
			if res.code != 0 || !strings.Contains(res.stdout, "installed slicc 1.1.0 at "+bin) || strings.Contains(res.stdout, "to your user PATH") {
				t.Fatalf("%s re-run: %+v", sh.name, res)
			}
			if n := ps1PathEntries(t, env, dir); n != 1 || ps1Hash(t, bin) != first {
				t.Fatalf("%s re-run: PATH entries %d, binary changed %v", sh.name, n, ps1Hash(t, bin) != first)
			}
			ps1OnlySlicc(t, dir)
		}
	})

	t.Run("the user PATH keeps its kind and entries", func(t *testing.T) {
		type after struct {
			present bool
			kind    uint32
			text    string
		}
		cases := []struct {
			name, folder string
			kind         uint32
			seed         func(dir string) string
			want         func(dir, seed string) after
			say          func(dir string) string
		}{
			{"expandable", "bin", registry.EXPAND_SZ, func(string) string { return `%SystemRoot%\keep;C:\keep me;"C:\quoted;dir"` },
				func(dir, seed string) after { return after{true, registry.EXPAND_SZ, seed + ";" + dir} }, func(dir string) string { return "added " + dir + " to your user PATH" }},
			{"literal", "bin", registry.SZ, func(string) string { return `C:\literal %NOT_EXPANDED%\x;` },
				func(dir, seed string) after { return after{true, registry.SZ, seed + dir} }, func(dir string) string { return "added " + dir + " to your user PATH" }},
			{"quoted", "bin", registry.EXPAND_SZ, func(dir string) string { return `C:\a;"` + dir + `\"` },
				func(_, seed string) after { return after{true, registry.EXPAND_SZ, seed} }, nil},
			{"expanded", "bin", registry.EXPAND_SZ, func(string) string { return `C:\a;%SLICC_IT_DIR%` },
				func(_, seed string) after { return after{true, registry.EXPAND_SZ, seed} }, nil},
			{"dword", "bin", registry.DWORD, func(string) string { return "" },
				func(string, string) after { return after{true, registry.DWORD, ""} }, func(string) string { return "is a DWord value, not a string; add it yourself" }},
			{"absent", "bin", 0, nil,
				func(dir, _ string) after { return after{true, registry.EXPAND_SZ, dir} }, func(dir string) string { return "added " + dir + " to your user PATH" }},
			{"semicolon", "a;b", registry.EXPAND_SZ, func(string) string { return `C:\keep` },
				func(_, seed string) after { return after{true, registry.EXPAND_SZ, seed} }, func(string) string { return "its name has a ';', which PATH can't hold" }},
			{"percent", "100%done", registry.EXPAND_SZ, func(string) string { return `C:\keep` },
				func(_, seed string) after { return after{true, registry.EXPAND_SZ, seed} }, func(string) string { return "its name has a '%', which your PATH would expand" }},
		}
		for _, sh := range shells {
			for _, c := range cases {
				dir := filepath.Join(t.TempDir(), c.folder)
				env := ps1Env(t, r.base, "SLICC_IT_DIR="+dir)
				key := ps1EnvValue(env, "SLICC_INSTALL_PATH_KEY")
				seed := ""
				if c.seed != nil {
					seed = c.seed(dir)
					ps1Seed(t, key, c.kind, seed)
				}
				before := ps1ReadValue(t, key)
				res := ps1Run(t, sh.path, env, "-Command", ps1Block(r.base, "-Dir", dir))
				if res.code != 0 || !strings.Contains(res.stdout, "installed slicc 1.1.0 at "+filepath.Join(dir, "slicc.exe")) {
					t.Fatalf("%s %s: %+v", sh.name, c.name, res)
				}
				if c.say == nil && strings.Contains(res.stdout, "your user PATH") || c.say != nil && !strings.Contains(res.stdout, c.say(dir)) {
					t.Fatalf("%s %s: %+v", sh.name, c.name, res)
				}
				got := ps1ReadValue(t, key)
				want := c.want(dir, seed)
				if got.present != want.present || got.kind != want.kind || got.text != want.text {
					t.Fatalf("%s %s: the user PATH is %+v, want %+v", sh.name, c.name, got, want)
				}
				if c.kind == registry.DWORD && !bytes.Equal(got.raw, before.raw) {
					t.Fatalf("%s %s: the DWORD value changed", sh.name, c.name)
				}
			}
		}
	})

	t.Run("VERSION and INSTALL_DIR with the piped form", func(t *testing.T) {
		for _, sh := range shells {
			dir := filepath.Join(t.TempDir(), "env dir")
			res := ps1Run(t, sh.path, ps1Env(t, r.base, "VERSION=v1.0.0", "INSTALL_DIR="+dir), "-Command", ps1Piped(r.base))
			if res.code != 0 || !strings.Contains(res.stdout, "/download/v1.0.0") || !strings.Contains(res.stdout, "installed slicc 1.0.0 at "+filepath.Join(dir, "slicc.exe")) {
				t.Fatalf("%s: %+v", sh.name, res)
			}
			ps1OnlySlicc(t, dir)
		}
	})

	t.Run("a fresh install waits out a short lock on the new file", func(t *testing.T) {
		for _, sh := range shells {
			var held atomic.Int32
			holder := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				path, err := windows.UTF16PtrFromString(req.URL.Query().Get("path"))
				if err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				h, err := windows.CreateFile(path, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
				if err != nil {
					http.Error(w, err.Error(), http.StatusInternalServerError)
					return
				}
				held.Add(1)
				time.AfterFunc(1500*time.Millisecond, func() { _ = windows.CloseHandle(h) })
			}))
			dir := filepath.Join(t.TempDir(), "fresh")
			bin := filepath.Join(dir, "slicc.exe")
			res := ps1Run(t, sh.path, ps1Env(t, r.base+"/echo", "PS1_HOLD="+holder.URL), "-Command", ps1Block(r.base, "-Dir", dir))
			holder.Close()
			if n := held.Load(); n != 1 || res.code != 0 || !strings.Contains(res.stdout, "installed slicc 1.1.0 at "+bin) {
				t.Fatalf("%s, held %d times: %+v", sh.name, n, res)
			}
			if got := versionOf(t, bin); got != "slicc 1.1.0" {
				t.Fatalf("%s: %s says %q", sh.name, bin, got)
			}
			ps1OnlySlicc(t, dir)
		}
	})

	t.Run("options in the scriptblock, wrapper and file forms, upgrade and downgrade", func(t *testing.T) {
		script, err := filepath.Abs("../../install.ps1")
		if err != nil {
			t.Fatal(err)
		}
		for _, sh := range shells {
			dir := filepath.Join(t.TempDir(), "custom dir", "bin")
			bin := filepath.Join(dir, "slicc.exe")
			env := ps1Env(t, r.base)
			keep := ps1SeedKeep(t, dir)
			steps := []struct {
				args []string
				want string
			}{
				{[]string{"-Command", ps1Block(r.base, "-Version", "1.0.0", "-Dir", dir)}, "slicc 1.0.0"},
				{[]string{"-Command", ps1Wrapped(r.base, "-Dir", dir)}, "slicc 1.1.0"},
				{[]string{"-Command", ps1Block(r.base, "--version=v1.0.0", "--dir", dir)}, "slicc 1.0.0"},
				{[]string{"-File", script, "-dir:" + dir}, "slicc 1.1.0"},
				{[]string{"-File", script, "-Version", "v1.0.0", "-Dir", dir}, "slicc 1.0.0"},
			}
			for _, step := range steps {
				res := ps1Run(t, sh.path, env, step.args...)
				if res.code != 0 || !strings.Contains(res.stdout, "installed "+step.want+" at "+bin) {
					t.Fatalf("%s %v: %+v", sh.name, step.args, res)
				}
				if got := versionOf(t, bin); got != step.want {
					t.Fatalf("%s %v: %q", sh.name, step.args, got)
				}
				ps1OnlySlicc(t, dir, keep...)
				ps1CheckKeep(t, dir)
			}
		}
	})

	t.Run("upgrade while the old slicc runs", func(t *testing.T) {
		for _, sh := range shells {
			dir := t.TempDir()
			bin := filepath.Join(dir, "slicc.exe")
			writeFile(t, filepath.Join(dir, "keep.txt"), ps1Keep["keep.txt"])
			env := ps1Env(t, r.base)
			if res := ps1Run(t, sh.path, env, "-Command", ps1Block(r.base, "-Version", "1.0.0", "-Dir", dir)); res.code != 0 {
				t.Fatalf("%s: %+v", sh.name, res)
			}
			old := ps1Hash(t, bin)
			running := exec.Command(bin, "-")
			running.Env = isolatedEnv(t)
			stdin, err := running.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := running.Start(); err != nil {
				t.Fatal(err)
			}
			done := make(chan struct{})
			go func() {
				_ = running.Wait()
				close(done)
			}()
			time.Sleep(time.Second)
			res := ps1Run(t, sh.path, env, "-Command", ps1Block(r.base, "-Dir", dir))
			if res.code != 0 || !strings.Contains(res.stdout, "installed slicc 1.1.0 at "+bin) || !strings.Contains(res.stdout, "the old slicc is still running; it stays at "+bin+".old-") {
				_ = stdin.Close()
				t.Fatalf("%s: %+v", sh.name, res)
			}
			select {
			case <-done:
				t.Fatalf("%s: the old slicc stopped during the upgrade", sh.name)
			default:
			}
			if got := versionOf(t, bin); got != "slicc 1.1.0" {
				t.Fatalf("%s: %q", sh.name, got)
			}
			extra := ps1Holds(t, dir, "slicc.exe", "keep.txt")
			if len(extra) != 1 || !strings.HasPrefix(extra[0], "slicc.exe.old-") || ps1Hash(t, filepath.Join(dir, extra[0])) != old {
				t.Fatalf("%s: %s holds %v besides slicc.exe and keep.txt, want the running 1.0.0 as slicc.exe.old-*", sh.name, dir, extra)
			}
			_ = stdin.Close()
			select {
			case <-done:
			case <-time.After(30 * time.Second):
				_ = running.Process.Kill()
				t.Fatalf("%s: the old slicc didn't exit", sh.name)
			}
		}
	})

	t.Run("the real architecture, also from an emulated shell", func(t *testing.T) {
		wow := filepath.Join(os.Getenv("SystemRoot"), "SysWOW64", "WindowsPowerShell", "v1.0", "powershell.exe")
		if _, err := os.Stat(wow); err != nil {
			t.Fatalf("no x86 Windows PowerShell at %s: %v", wow, err)
		}
		lie := map[string]string{"amd64": "ARM64", "arm64": "AMD64"}[runtime.GOARCH]
		cases := []struct {
			name, shell string
			env         []string
		}{
			{"x86 Windows PowerShell", wow, nil},
			{"PROCESSOR_ARCHITECTURE=" + lie, shells[0].path, []string{"PROCESSOR_ARCHITECTURE=" + lie}},
			{"pwsh with PROCESSOR_ARCHITECTURE=" + lie, shells[1].path, []string{"PROCESSOR_ARCHITECTURE=" + lie}},
		}
		for _, c := range cases {
			dir := t.TempDir()
			var env []string
			for _, kv := range ps1Env(t, r.base) {
				if k, _, _ := strings.Cut(kv, "="); c.env != nil && (strings.EqualFold(k, "PROCESSOR_ARCHITECTURE") || strings.EqualFold(k, "PROCESSOR_ARCHITEW6432")) {
					continue
				}
				env = append(env, kv)
			}
			env = append(env, c.env...)
			res := ps1Run(t, c.shell, env, "-Command", ps1Block(r.base, "-Dir", dir))
			if res.code != 0 || !strings.Contains(res.stdout, "downloading "+r.native+" ") || !strings.Contains(res.stdout, "installed slicc 1.1.0 at ") {
				t.Fatalf("%s: %+v", c.name, res)
			}
			if got := ps1Hash(t, filepath.Join(dir, "slicc.exe")); got != ps1HashBytes(r.payload[r.native]) {
				t.Fatalf("%s installed the wrong binary", c.name)
			}
		}
	})

	t.Run("refusals leave the installed slicc alone", func(t *testing.T) {
		for _, sh := range shells {
			dir := t.TempDir()
			bin := filepath.Join(dir, "slicc.exe")
			env := ps1Env(t, r.base)
			keep := ps1SeedKeep(t, dir)
			if res := ps1Run(t, sh.path, env, "-Command", ps1Block(r.base, "-Dir", dir)); res.code != 0 {
				t.Fatalf("%s: %+v", sh.name, res)
			}
			first := ps1Hash(t, bin)
			intact := func(what string) {
				t.Helper()
				if ps1Hash(t, bin) != first {
					t.Fatalf("%s %s replaced the binary", sh.name, what)
				}
				ps1OnlySlicc(t, dir, keep...)
				ps1CheckKeep(t, dir)
			}
			cases := []struct {
				name, base string
				args       []string
				want       string
			}{
				{"tampered", r.base + "/tampered", []string{"-Dir", dir}, r.native + " doesn't match SHA256SUMS (expected "},
				{"missing", r.base + "/missing", []string{"-Dir", dir}, "SHA256SUMS has no entry for " + r.native + "; nothing was installed"},
				{"alien", r.base + "/alien", []string{"-Dir", dir}, "the downloaded " + r.native + " doesn't run as slicc on this machine; nothing was installed"},
				{"wrong", r.base + "/wrong", []string{"-Version", "1.0.0", "-Dir", dir}, "the downloaded " + r.native + " says \"slicc 9.9.9\", not slicc 1.0.0; nothing was installed"},
				{"absent", r.base + "/absent", []string{"-Dir", dir}, "downloading " + r.base + "/absent/latest/download/SHA256SUMS failed (HTTP 404)"},
				{"bogus", r.base, []string{"-Dir", dir, "-Bogus"}, "unknown option -Bogus (slicc's own options go after --, quoted as '--' in PowerShell)"},
				{"value", r.base, []string{"-Dir"}, "-Dir needs a value"},
			}
			for _, c := range cases {
				script := "try { " + ps1Block(r.base, c.args...) + " } catch { Write-Output \"caught: $($_.Exception.Message)\" }; Write-Output 'session goes on'"
				res := ps1Run(t, sh.path, ps1Env(t, c.base), "-Command", script)
				if res.code != 0 || !strings.Contains(res.stdout, "caught: slicc install: "+c.want) || !strings.Contains(res.stdout, "session goes on") {
					t.Fatalf("%s %s: %+v", sh.name, c.name, res)
				}
				intact(c.name)
			}
			for _, kind := range []string{"tampered", "alien"} {
				never := filepath.Join(t.TempDir(), "never")
				piped := "try { " + ps1Piped(r.base) + " } catch { Write-Output \"caught: $($_.Exception.Message)\" }; Write-Output 'session goes on'"
				res := ps1Run(t, sh.path, ps1Env(t, r.base+"/"+kind, "INSTALL_DIR="+never), "-Command", piped)
				if res.code != 0 || !strings.Contains(res.stdout, "caught: slicc install: ") || !strings.Contains(res.stdout, "nothing was installed") || !strings.Contains(res.stdout, "session goes on") {
					t.Fatalf("%s piped %s: %+v", sh.name, kind, res)
				}
				if _, err := os.Stat(never); !os.IsNotExist(err) {
					t.Fatalf("%s: a refused %s install left %s (%v)", sh.name, kind, never, err)
				}
			}
			secret := "https://hub.example.test/join/tray-secret-0123456789abcdef"
			for _, args := range [][]string{{"-Dir", dir, "-Version", secret, "cdp"}, {"-Version", "1.0.0", "-Dir", secret, "cdp"}, {"-Dir", dir, "--bogus=" + secret}, {"-Dir", dir, "-Version:" + secret}} {
				res := ps1Run(t, sh.path, env, "-Command", "try { "+ps1Block(r.base, args...)+" } catch { Write-Output \"caught: $($_.Exception.Message)\" }")
				if !strings.Contains(res.stdout, "caught: slicc install: ") || strings.Contains(res.stdout+res.stderr, "tray-secret") {
					t.Fatalf("%s %d args: the refusal is missing or shows the URL: %+v", sh.name, len(args), ps1Redact(res.stdout+res.stderr, "tray-secret-0123456789abcdef"))
				}
				intact("an option holding a URL")
			}
			res := ps1Run(t, sh.path, ps1Env(t, r.base, "VERSION="+secret), "-Command", "try { "+ps1Block(r.base, "-Dir", dir)+" } catch { Write-Output \"caught: $($_.Exception.Message)\" }")
			if !strings.Contains(res.stdout, "caught: slicc install: the version asked for isn't a release version") || strings.Contains(res.stdout+res.stderr, "tray-secret") {
				t.Fatalf("%s VERSION holding a URL: %s", sh.name, ps1Redact(res.stdout+res.stderr, "tray-secret-0123456789abcdef"))
			}
			script, _ := filepath.Abs("../../install.ps1")
			res = ps1Run(t, sh.path, ps1Env(t, r.base+"/tampered"), "-File", script, "-Dir", dir)
			if res.code != 1 || !strings.Contains(res.stderr, "slicc install: "+r.native+" doesn't match SHA256SUMS") {
				t.Fatalf("%s -File tampered: %+v", sh.name, res)
			}
			intact("-File tampered")
			clash := t.TempDir()
			if err := os.Mkdir(filepath.Join(clash, "slicc.exe"), 0o755); err != nil {
				t.Fatal(err)
			}
			res = ps1Run(t, sh.path, env, "-File", script, "-Dir", clash)
			if res.code != 1 || !strings.Contains(res.stderr, filepath.Join(clash, "slicc.exe")+" is a directory; nothing was installed") {
				t.Fatalf("%s clash: %+v", sh.name, res)
			}
			if entries, err := os.ReadDir(filepath.Join(clash, "slicc.exe")); err != nil || len(entries) != 0 {
				t.Fatalf("%s: the directory at the install path is gone or not empty: %v %v", sh.name, entries, err)
			}
			if extra := ps1Holds(t, clash, "slicc.exe"); len(extra) > 0 {
				t.Fatalf("%s: a refused install left %v in %s", sh.name, extra, clash)
			}
		}
	})

	t.Run("a failed check after the move puts the old slicc back", func(t *testing.T) {
		for _, sh := range shells {
			dir := t.TempDir()
			bin := filepath.Join(dir, "slicc.exe")
			env := ps1Env(t, r.base)
			keep := ps1SeedKeep(t, dir)
			if res := ps1Run(t, sh.path, env, "-Command", ps1Block(r.base, "-Version", "1.0.0", "-Dir", dir)); res.code != 0 {
				t.Fatalf("%s: %+v", sh.name, res)
			}
			old := ps1Hash(t, bin)
			tamper := append(slices.Clone(env), "SLICC_INSTALL_TEST_TAMPER=1")
			res := ps1Run(t, sh.path, tamper, "-Command", ps1Block(r.base, "-Dir", dir))
			if res.code != 1 || !ps1Says(res.stderr, "slicc install: "+bin+" changed while it was put in place; the old slicc is back and nothing was installed") {
				t.Fatalf("%s upgrade: %+v", sh.name, res)
			}
			if ps1Hash(t, bin) != old {
				t.Fatalf("%s: the old slicc isn't back at %s", sh.name, bin)
			}
			ps1OnlySlicc(t, dir, keep...)
			ps1CheckKeep(t, dir)
			fresh := filepath.Join(t.TempDir(), "fresh")
			res = ps1Run(t, sh.path, tamper, "-Command", ps1Block(r.base, "-Dir", fresh))
			if res.code != 1 || !ps1Says(res.stderr, "slicc install: "+filepath.Join(fresh, "slicc.exe")+" changed while it was put in place; nothing was installed") {
				t.Fatalf("%s fresh: %+v", sh.name, res)
			}
			if _, err := os.Stat(fresh); !os.IsNotExist(err) {
				t.Fatalf("%s: a rolled-back fresh install left %s (%v)", sh.name, fresh, err)
			}
			var foreign []string
			for _, kv := range env {
				if !strings.HasPrefix(strings.ToUpper(kv), "SLICC_INSTALL_PATH_KEY=") {
					foreign = append(foreign, kv)
				}
			}
			res = ps1Run(t, sh.path, append(foreign, "SLICC_INSTALL_PATH_KEY=Environment", "SLICC_INSTALL_TEST_TAMPER=1"), "-Command", ps1Block(r.base, "-Dir", dir))
			if res.code != 1 || !ps1Says(res.stderr, "SLICC_INSTALL_PATH_KEY is for tests only and must name a key under HKCU\\Software\\slicc-install-it; nothing was installed") || ps1Hash(t, bin) != old {
				t.Fatalf("%s: a PATH key outside the test prefix: %+v", sh.name, res)
			}
			ps1OnlySlicc(t, dir, keep...)
		}
	})

	t.Run("a join URL anywhere but first is refused unprinted", func(t *testing.T) {
		script, _ := filepath.Abs("../../install.ps1")
		token := "tray-secret-fedcba9876543210"
		secret := "https://hub.example.test/join/" + token
		for _, sh := range shells {
			dir := t.TempDir()
			env := ps1Env(t, r.base)
			runs := []struct {
				args []string
				want string
			}{
				{[]string{"-Command", ps1Block(r.base, "-Dir", dir, "update", secret)}, "slicc install: slicc's argument 2 looks like a join URL"},
				{[]string{"-Command", ps1Block(r.base, "-Dir", dir, "--", "cdp", "--port", "0", secret)}, "slicc install: slicc's argument 4 looks like a join URL"},
				{[]string{"-File", script, "-Dir", dir, "cdp", secret}, "slicc install: slicc's argument 2 looks like a join URL"},
				{[]string{"-Command", ps1Block(r.base, "-Version", secret, "cdp")}, "slicc install: the -Version value looks like a URL"},
				{[]string{"-Command", ps1Block(r.base, "-Dir", secret, "cdp")}, "slicc install: the -Dir value looks like a URL"},
				{[]string{"-File", script, "-Dir", dir, "--bogus=" + secret}, "slicc install: unknown option --bogus "},
			}
			for i, run := range runs {
				res := ps1Run(t, sh.path, env, run.args...)
				if res.code != 1 || !ps1Says(res.stderr, run.want) || strings.Contains(res.stdout+res.stderr, token) {
					t.Fatalf("%s run %d: %s", sh.name, i, ps1Redact(fmt.Sprintf("%+v", res), token))
				}
				if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
					t.Fatalf("%s run %d installed something: %v %v", sh.name, i, entries, err)
				}
			}
		}
	})

	t.Run("help", func(t *testing.T) {
		for _, sh := range shells {
			dir := t.TempDir()
			res := ps1Run(t, sh.path, ps1Env(t, r.base), "-Command", ps1Block(r.base, "-Help", "-Dir", dir))
			short := strings.Index(res.stdout, "irm https://get.sliccy.ai/slicc.ps1 | iex")
			long := strings.Index(res.stdout, "irm https://github.com/ai-ecoverse/slicc-cli/releases/latest/download/install.ps1 | iex")
			if res.code != 0 || short < 0 || long < short || !strings.Contains(res.stdout, "-Version X") || !strings.Contains(res.stdout, "-Dir D") {
				t.Fatalf("%s: %+v", sh.name, res)
			}
			if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
				t.Fatalf("%s: -Help installed something: %v %v", sh.name, entries, err)
			}
		}
	})

	t.Run("slicc's arguments pass through", func(t *testing.T) {
		script, _ := filepath.Abs("../../install.ps1")
		for _, sh := range shells {
			dir := t.TempDir()
			bin := filepath.Join(dir, "slicc.exe")
			env := ps1Env(t, r.base)
			for _, args := range [][]string{{"-Command", ps1Block(r.base, "-Dir", dir, "--", "--version")}, {"-Command", ps1Wrapped(r.base, "-Dir", dir, "version")}, {"-File", script, "-Dir", dir, "--", "--version"}} {
				res := ps1Run(t, sh.path, env, args...)
				if res.code != 0 || strings.TrimSpace(res.stdout) != "slicc 1.1.0" || !strings.Contains(res.stderr, "installed slicc 1.1.0 at "+bin) {
					t.Fatalf("%s %v: %+v", sh.name, args, res)
				}
			}
			want := runBin(t, isolatedEnv(t), bin, "no-such-command")
			if want.code == 0 {
				t.Fatalf("slicc no-such-command exited 0: %+v", want)
			}
			res := ps1Run(t, sh.path, env, "-File", script, "-Dir", dir, "--", "no-such-command")
			if res.code != want.code {
				t.Fatalf("%s -File: exit %d, slicc's is %d: %+v", sh.name, res.code, want.code, res)
			}
			res = ps1Run(t, sh.path, env, "-Command", ps1Block(r.base, "-Dir", dir, "--", "no-such-command")+"; Write-Output \"code $LASTEXITCODE\"")
			if !strings.Contains(res.stdout, fmt.Sprintf("code %d", want.code)) {
				t.Fatalf("%s scriptblock: %+v", sh.name, res)
			}
			awkward := []string{"", "a\"b", `c d\`, `e\`, `f\"g`, "  ", "plain", "-x", "--", `h\\`, `"`, "i j"}
			list, err := json.Marshal(awkward)
			if err != nil {
				t.Fatal(err)
			}
			echoDir := t.TempDir()
			res = ps1Run(t, sh.path, append(ps1Env(t, r.base+"/echo"), "PS1_ARGS="+string(list)), "-Command", "$a = ConvertFrom-Json $env:PS1_ARGS; & ([scriptblock]::Create((irm "+ps1Quote(r.base+"/latest/download/install.ps1")+"))) -Dir "+ps1Quote(echoDir)+" '--' @a")
			got := ps1Echo(t, res)
			if res.code != 0 || !slices.Equal(got.Args, awkward) {
				t.Fatalf("%s: slicc got %q, want %q: %+v", sh.name, got.Args, awkward, res)
			}
		}
	})

	t.Run("slicc starts in the shell's current folder", func(t *testing.T) {
		for _, sh := range shells {
			work := filepath.Join(t.TempDir(), "work dir")
			if err := os.MkdirAll(work, 0o755); err != nil {
				t.Fatal(err)
			}
			block := "& ([scriptblock]::Create((irm " + ps1Quote(r.base+"/latest/download/install.ps1") + "))) -Dir " + ps1Quote(t.TempDir()) + " '--' run"
			env := ps1Env(t, r.base+"/echo")
			res := ps1Run(t, sh.path, env, "-Command", "Set-Location -LiteralPath "+ps1Quote(work)+"; "+block)
			if got := ps1Echo(t, res); res.code != 0 || !ps1Same(got.Cwd, work) || strings.Contains(res.stderr, "isn't a folder") {
				t.Fatalf("%s: slicc started in %q, want %q: %+v", sh.name, got.Cwd, work, res)
			}
			res = ps1Run(t, sh.path, env, "-Command", "Set-Location -LiteralPath "+ps1Quote(work)+"; Set-Location HKCU:\\; "+block)
			if got := ps1Echo(t, res); res.code != 0 || !ps1Same(got.Cwd, work) || !ps1Says(res.stderr, "the current location, HKCU:\\, isn't a folder; slicc starts in ") {
				t.Fatalf("%s from HKCU:\\: slicc started in %q, want %q: %+v", sh.name, got.Cwd, work, res)
			}
		}
	})

	t.Run("a join URL goes to slicc on stdin", func(t *testing.T) {
		for _, sh := range shells {
			h := newFakeHub(t)
			tr := h.addTray("ps")
			dir := t.TempDir()
			bin := filepath.Join(dir, "slicc.exe")
			cmd := exec.Command(sh.path, "-NoLogo", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command", ps1Block(r.base, "-Dir", dir, h.joinURL(tr), "cdp", "--port", "0"))
			short, err := os.MkdirTemp(os.Getenv("SystemDrive")+`\`, "sl")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(short) })
			cmd.Env = append(ps1Env(t, r.base), "SLICC_NO_TELEMETRY=1", "HOME="+short, "USERPROFILE="+short, "LOCALAPPDATA="+filepath.Join(short, "L"))
			var out syncBuffer
			cmd.Stdout, cmd.Stderr = &out, &out
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			exited := make(chan struct{})
			var waited error
			go func() {
				waited = cmd.Wait()
				close(exited)
			}()
			stop := func() {
				_ = exec.Command("taskkill", "/F", "/T", "/PID", fmt.Sprint(cmd.Process.Pid)).Run()
				select {
				case <-exited:
				case <-time.After(30 * time.Second):
				}
			}
			deadline := time.Now().Add(90 * time.Second)
			line := ""
			for {
				select {
				case <-exited:
					t.Fatalf("%s: the installer exited (%v) before slicc dialed the hub\n%s", sh.name, waited, ps1Redact(out.String(), tr.Token))
				default:
				}
				if len(attachRequests(h, tr.Token)) > 0 {
					line = ps1CommandLine(t, bin)
					if line != "" {
						break
					}
				}
				if time.Now().After(deadline) {
					stop()
					t.Fatalf("%s: slicc never dialed the hub from %s\n%s", sh.name, bin, ps1Redact(out.String(), tr.Token))
				}
				time.Sleep(200 * time.Millisecond)
			}
			stop()
			if strings.Contains(line, tr.Token) || strings.Contains(out.String(), tr.Token) {
				t.Fatalf("%s: the join URL reached slicc's command line or the output", sh.name)
			}
			if !strings.HasSuffix(strings.TrimSpace(line), " - cdp --port 0") {
				t.Fatalf("%s: slicc ran as %q, want %s - cdp --port 0", sh.name, line, bin)
			}
		}
	})
}

type ps1Echoed struct {
	Args []string `json:"args"`
	Cwd  string   `json:"cwd"`
}

func ps1Echo(t *testing.T, res result) ps1Echoed {
	t.Helper()
	var got ps1Echoed
	if err := json.Unmarshal([]byte(strings.TrimSpace(res.stdout)), &got); err != nil {
		t.Fatalf("the stand-in slicc printed no JSON (%v): %+v", err, res)
	}
	return got
}

func ps1Same(a, b string) bool {
	x, errA := os.Stat(a)
	y, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(x, y)
}

func ps1Says(out, want string) bool {
	squeeze := func(s string) string { return strings.Join(strings.Fields(s), "") }
	return strings.Contains(squeeze(out), squeeze(want))
}

func ps1HashBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func ps1Redact(s, token string) string {
	return strings.ReplaceAll(s, token, "<token>")
}

func ps1CommandLine(t *testing.T, exe string) string {
	t.Helper()
	query := "Get-CimInstance Win32_Process -Filter \"Name = 'slicc.exe'\" | Where-Object { $_.CommandLine -and $_.CommandLine.Contains(" + ps1Quote(exe) + ") } | Select-Object -First 1 -ExpandProperty CommandLine"
	out, err := exec.Command("powershell", "-NoLogo", "-NoProfile", "-NonInteractive", "-Command", query).Output()
	if err != nil {
		return ""
	}
	return string(bytes.TrimSpace(out))
}
