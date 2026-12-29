package integration

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/caps/fs"
	"github.com/ai-ecoverse/slicc-cli/internal/node"
	"github.com/ai-ecoverse/slicc-cli/internal/policy"
)

type linklessEnv struct {
	*fsFixture
	c    *fsClient
	caps map[string]map[string]any
}

func setupLinkless(t *testing.T, base string, more ...string) *linklessEnv {
	t.Helper()
	f := newFSFixtureIn(t, base)
	env := setupInProcess(t, policy.Local(), func(n *node.Node) {
		srv := fs.Register(n, fs.Load(append([]string{f.folder}, more...), nil))
		t.Cleanup(func() { _ = srv.Close() })
	})
	t.Cleanup(func() { fs.SetInterleave(nil) })
	var h struct {
		Mounts []struct {
			Name         string         `json:"name"`
			Capabilities map[string]any `json:"capabilities"`
		} `json:"mounts"`
	}
	env.p.eval("linkTest.ready()", &h)
	e := &linklessEnv{fsFixture: f, c: &fsClient{p: env.p, mount: "project", secret: fsSecret}, caps: map[string]map[string]any{}}
	for _, m := range h.Mounts {
		e.caps[m.Name] = m.Capabilities
	}
	return e
}

func (e *linklessEnv) in(rel string) string {
	return filepath.Join(e.folder, filepath.FromSlash(rel))
}

func plus(args map[string]any, more ...any) map[string]any {
	out := maps.Clone(args)
	for i := 0; i < len(more); i += 2 {
		out[more[i].(string)] = more[i+1]
	}
	return out
}

func linkless(path string, more ...any) map[string]any {
	return plus(map[string]any{"path": path, "nofollow": true}, more...)
}

func (c *fsClient) listWith(t *testing.T, path string, args map[string]any) fsRes {
	t.Helper()
	return c.js(t, "list", c.mount, path, map[string]any{"args": args})
}

func (e *linklessEnv) tree(t *testing.T) {
	t.Helper()
	writeFile(t, e.in("real/sub/f.txt"), "inside")
	writeFile(t, filepath.Join(e.outside, "sub", "f.txt"), "elsewhere")
	mustSymlink(t, "real", e.in("dir-link"))
	mustSymlink(t, "sub", e.in("real/sub-link"))
	mustSymlink(t, "f.txt", e.in("real/sub/file-link"))
}

func same(t *testing.T, p, content string, mode os.FileMode) {
	t.Helper()
	fi, err := os.Lstat(p)
	if err != nil {
		t.Fatal(err)
	}
	if readFile(t, p) != content || fi.Mode() != mode || time.Since(fi.ModTime()) > time.Hour {
		t.Fatalf("%s changed: %q, %v, %v", filepath.Base(p), readFile(t, p), fi.Mode(), fi.ModTime())
	}
}

func onPoint(point string, do func()) {
	var once sync.Once
	fs.SetInterleave(func(pt, _ string) {
		if pt == point {
			once.Do(do)
		}
	})
}

type fsOp struct {
	op   string
	args map[string]any
}

var openOps = []fsOp{
	{"open", map[string]any{}},
	{"open", map[string]any{"write": true}},
	{"open", map[string]any{"write": true, "create": true}},
	{"open", map[string]any{"write": true, "create": true, "exclusive": true}},
	{"open", map[string]any{"write": true, "truncate": true}},
	{"setattr", map[string]any{"mode": 0o600}},
	{"setattr", map[string]any{"size": 0}},
}

var pathOps = append([]fsOp{
	{"stat", map[string]any{}},
	{"setattr", map[string]any{"mtime": 1000}},
	{"readlink", map[string]any{}},
	{"mkdir", map[string]any{}},
	{"symlink", map[string]any{"target": "x"}},
	{"rmdir", map[string]any{}},
	{"unlink", map[string]any{}},
}, openOps...)

func TestFSNoFollow(t *testing.T) {
	e := setupLinkless(t, t.TempDir())
	native := runtime.GOOS != "windows"
	if v, has := e.caps["project"]["nofollow"]; has != native || (native && v != true) {
		t.Fatalf("nofollow: %v", e.caps)
	}
	if !native {
		e.c.errno(t, "setattr", linkless("hello.txt", "size", 0), "ENOTSUP")
		e.c.errno(t, "unlink", linkless("hello.txt"), "ENOTSUP")
		if readFile(t, e.in("hello.txt")) != "hello" {
			t.Fatal("a refused call changed the file")
		}
		return
	}
	e.tree(t)
	t.Run("names on the way", e.testNoFollowOnTheWay)
	t.Run("the last name", e.testNoFollowLastName)
	t.Run("without links", e.testNoFollowPlain)
	t.Run("a parent key", e.testNoFollowParentKey)
	t.Run("names that change", e.testNoFollowChanges)
	t.Run("open files", e.testNoFollowReads)
	t.Run("lists", e.testNoFollowLists)
}

func (e *linklessEnv) testNoFollowOnTheWay(t *testing.T) {
	for _, o := range pathOps {
		for path, want := range map[string]string{
			"dir-link/sub/f.txt": "ELOOP", "real/sub-link/f.txt": "ELOOP", "dir-link/new": "ELOOP", "escape/key.txt": "ELOOP",
			"hello.txt/x": "ENOTDIR", "gone/x": "ENOENT", "../secret/key.txt": "EACCES",
		} {
			e.c.errno(t, o.op, plus(o.args, "path", path, "nofollow", true), want)
		}
	}
	e.c.errno(t, "rename", map[string]any{"from": "dir-link/sub/f.txt", "to": "moved", "nofollow": true}, "ELOOP")
	e.c.errno(t, "rename", map[string]any{"from": "hello.txt", "to": "dir-link/moved", "nofollow": true}, "ELOOP")
	for path, want := range map[string]string{"dir-link": "ELOOP", "real/sub-link": "ELOOP", "dir-link/sub": "ELOOP", "hello.txt": "ENOTDIR", "gone": "ENOENT"} {
		if r := e.c.listWith(t, path, map[string]any{"nofollow": true}); r.reset() != want {
			t.Fatalf("list %s: %v, want %s", path, r, want)
		}
	}
	same(t, e.in("real/sub/f.txt"), "inside", 0o644)
	same(t, e.in("hello.txt"), "hello", 0o644)
	if exists(e.in("real/new")) || exists(e.in("real/moved")) {
		t.Fatal("a refused call made something")
	}
	e.c.ok(t, "stat", map[string]any{"path": "dir-link/sub/f.txt"})
	e.c.ok(t, "setattr", map[string]any{"path": "real/sub-link/f.txt", "mode": 0o644})
	if l := e.c.list(t, "dir-link/sub"); l["f.txt"] == nil {
		t.Fatalf("a list through a link without nofollow: %v", l)
	}
}

func (e *linklessEnv) testNoFollowLastName(t *testing.T) {
	const link, file = "real/sub/file-link", "real/sub/f.txt"
	for _, o := range openOps {
		e.c.errno(t, o.op, plus(o.args, "path", link, "nofollow", true), "ELOOP")
	}
	mustSymlink(t, "absent", e.in("real/dangling"))
	e.c.errno(t, "open", linkless("real/dangling", "write", true, "create", true), "ELOOP")
	if exists(e.in("real/absent")) {
		t.Fatal("a refused open made a file")
	}
	e.c.ok(t, "setattr", linkless(link, "mtime", 86400000))
	own, err := os.Lstat(e.in(link))
	if err != nil {
		t.Fatal(err)
	}
	if own.ModTime().Unix() != 86400 {
		t.Fatalf("the link's time: %v", own.ModTime())
	}
	same(t, e.in(file), "inside", 0o644)
	if k := e.c.ok(t, "stat", linkless(link)).str("kind"); k != "symlink" {
		t.Fatalf("stat of a link: %q", k)
	}
	if to := e.c.ok(t, "readlink", linkless(link)).str("target"); to != "f.txt" {
		t.Fatalf("readlink: %q", to)
	}
	e.c.errno(t, "mkdir", linkless(link), "EEXIST")
	e.c.errno(t, "symlink", linkless(link, "target", "x"), "EEXIST")
	e.c.errno(t, "rmdir", linkless("dir-link"), "ENOTDIR")
	e.c.ok(t, "rename", map[string]any{"from": link, "to": "real/moved-link", "nofollow": true})
	writeFile(t, e.in("real/plain.txt"), "plain")
	e.c.ok(t, "rename", map[string]any{"from": "real/plain.txt", "to": "real/moved-link", "nofollow": true})
	same(t, e.in("real/moved-link"), "plain", 0o644)
	e.c.ok(t, "unlink", linkless("real/dangling"))
	same(t, e.in(file), "inside", 0o644)
}

func (e *linklessEnv) testNoFollowPlain(t *testing.T) {
	e.c.ok(t, "mkdir", linkless("made", "mode", 0o700))
	e.c.ok(t, "mkdir", linkless("made/deep"))
	r := e.c.ok(t, "open", linkless("made/deep/new.txt", "write", true, "create", true, "exclusive", true))
	if w := e.c.write(t, r.num("fh"), 0, text("content")); w.reset() != "" {
		t.Fatalf("write: %v", w)
	}
	e.c.ok(t, "release", map[string]any{"fh": r.num("fh")})
	e.c.ok(t, "setattr", linkless("made/deep/new.txt", "mode", 0o640, "size", 4))
	same(t, e.in("made/deep/new.txt"), "cont", 0o640)
	for _, path := range []string{"", "made", "made/deep", "made/deep/new.txt"} {
		if a, b := e.c.ok(t, "stat", linkless(path)), e.c.ok(t, "stat", map[string]any{"path": path}); fmt.Sprint(a) != fmt.Sprint(b) {
			t.Fatalf("stat %q: %v with nofollow, %v without", path, a, b)
		}
		if path == "made/deep/new.txt" {
			continue
		}
		a, b := e.c.listWith(t, path, map[string]any{"nofollow": true}), e.c.listWith(t, path, nil)
		if a.reset() != "" || fmt.Sprint(a) != fmt.Sprint(b) {
			t.Fatalf("list %q: %v with nofollow, %v without", path, a, b)
		}
	}
	e.c.ok(t, "symlink", linkless("made/link", "target", "deep"))
	e.c.ok(t, "unlink", linkless("made/link"))
	e.c.ok(t, "rename", map[string]any{"from": "made/deep/new.txt", "to": "made/new.txt", "nofollow": true})
	e.c.ok(t, "unlink", linkless("made/new.txt"))
	e.c.ok(t, "rmdir", linkless("made/deep"))
	e.c.errno(t, "rmdir", linkless(""), "EBUSY")
	e.c.errno(t, "unlink", linkless("made"), "EISDIR")
	e.c.errno(t, "open", linkless("made"), "EISDIR")
	e.c.errno(t, "unlink", linkless("made"), "EROFS", map[string]any{"readonly": true})
}

func (e *linklessEnv) testNoFollowParentKey(t *testing.T) {
	key := keyOf(t, e.c, "real")
	e.c.ok(t, "mkdir", linkless("real/keyed", "parent", key))
	r := e.c.ok(t, "open", plus(checkedCreateArgs("real/keyed.txt", key), "nofollow", true))
	e.c.ok(t, "release", map[string]any{"fh": r.num("fh")})
	for path, want := range map[string]string{"dir-link/x": "ELOOP", "real/sub/x": "ESTALE"} {
		e.c.errno(t, "mkdir", linkless(path, "parent", key), want)
		e.c.errno(t, "open", plus(checkedCreateArgs(path, key), "nofollow", true), want)
	}
	e.c.errno(t, "open", plus(checkedCreateArgs("real/sub-link", key), "nofollow", true), "ELOOP")
	if exists(e.in("real/x")) || exists(e.in("real/sub/x")) {
		t.Fatal("a refused call made something")
	}
}

func (e *linklessEnv) testNoFollowChanges(t *testing.T) {
	other := filepath.Join(e.outside, "sub", "f.txt")
	setup := func(t *testing.T) (dir string) {
		dir = e.in("turn")
		writeFile(t, filepath.Join(dir, "sub", "f.txt"), "inside")
		t.Cleanup(func() {
			fs.SetInterleave(nil)
			for _, p := range []string{dir, e.in("kept")} {
				if err := os.RemoveAll(p); err != nil {
					t.Error(err)
				}
			}
		})
		return dir
	}
	for _, o := range pathOps {
		t.Run(fmt.Sprint(o.op, o.args, " directory"), func(t *testing.T) {
			dir := setup(t)
			onPoint("locate", func() {
				_ = os.Rename(filepath.Join(dir, "sub"), e.in("kept"))
				_ = os.Symlink(filepath.Join(e.outside, "sub"), filepath.Join(dir, "sub"))
			})
			e.c.callOn(t, "project", o.op, plus(o.args, "path", "turn/sub/f.txt", "nofollow", true))
			same(t, other, "elsewhere", 0o644)
		})
	}
	for _, o := range openOps {
		t.Run(fmt.Sprint(o.op, o.args, " file"), func(t *testing.T) {
			dir := setup(t)
			onPoint("leaf", func() {
				_ = os.Remove(filepath.Join(dir, "sub", "f.txt"))
				_ = os.Symlink(other, filepath.Join(dir, "sub", "f.txt"))
			})
			want := "ELOOP"
			if o.args["exclusive"] == true {
				want = "EEXIST"
			}
			e.c.errno(t, o.op, plus(o.args, "path", "turn/sub/f.txt", "nofollow", true), want)
			same(t, other, "elsewhere", 0o644)
		})
	}
	t.Run("list", func(t *testing.T) {
		dir := setup(t)
		onPoint("leaf", func() {
			_ = os.Rename(filepath.Join(dir, "sub"), e.in("kept"))
			_ = os.Symlink(e.in("kept"), filepath.Join(dir, "sub"))
		})
		if r := e.c.listWith(t, "turn/sub", map[string]any{"nofollow": true}); r.reset() != "ELOOP" {
			t.Fatalf("list: %v", r)
		}
	})
}

func (e *linklessEnv) testNoFollowReads(t *testing.T) {
	writeFile(t, e.in("reads/sub/f.txt"), "inside")
	bare, _ := e.c.open(t, map[string]any{"path": "reads/sub/f.txt"})
	fh, attr := e.c.open(t, linkless("reads/sub/f.txt"))
	if r := e.c.read(t, fh, 0, 100, attr.str("etag")); r.reset() != "" || r.body(t) != "inside" {
		t.Fatalf("read: %v", r)
	}
	if err := os.Rename(e.in("reads/sub"), e.in("reads/kept")); err != nil {
		t.Fatal(err)
	}
	mustSymlink(t, "kept", e.in("reads/sub"))
	if r := e.c.read(t, fh, 0, 100, nil); r.reset() != "ELOOP" {
		t.Fatalf("read of a handle opened with nofollow: %v", r)
	}
	if r := e.c.read(t, bare, 0, 100, nil); r.reset() != "" || r.body(t) != "inside" {
		t.Fatalf("read of a handle opened without nofollow: %v", r)
	}
}

func (e *linklessEnv) testNoFollowLists(t *testing.T) {
	const files = 300
	many, other := e.in("lists/many"), filepath.Join(e.outside, "many")
	for i := range files {
		writeFile(t, filepath.Join(many, fmt.Sprintf("n%d", i)), "in")
		writeFile(t, filepath.Join(other, fmt.Sprintf("n%d", i)), "elsewhere")
	}
	turn := func() {
		_ = os.Rename(many, many+"-kept")
		_ = os.Symlink(other, many)
	}
	back := func() {
		_ = os.Remove(many)
		_ = os.Rename(many+"-kept", many)
	}
	var entries, batches atomic.Int32
	fs.SetInterleave(func(point, _ string) {
		switch point {
		case "entries":
			if entries.Add(1) == 2 {
				turn()
			}
		case "batch":
			if batches.Add(1) == 2 {
				back()
			}
		}
	})
	defer fs.SetInterleave(nil)
	r := e.c.listWith(t, "lists/many", map[string]any{"nofollow": true})
	list, _ := r["entries"].([]any)
	if r.reset() != "" || len(list) != files || entries.Load() < 3 {
		t.Fatalf("list: %d entries in %d batches, %q", len(list), entries.Load(), r.reset())
	}
	for _, x := range list {
		if entry := fsRes(x.(map[string]any)); entry.obj("attr").num("size") != 2 {
			t.Fatalf("an entry of another directory: %v", entry)
		}
	}
}

func modeOf(t *testing.T, p string) os.FileMode {
	t.Helper()
	fi, err := os.Lstat(p)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Mode().Perm()
}

func setupLasting(t *testing.T, more ...string) *linklessEnv {
	t.Helper()
	base := t.TempDir()
	if runtime.GOOS == "linux" {
		shm, err := os.MkdirTemp("/dev/shm", "slicc-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(shm) })
		base, more = shm, append(more, "/dev:dev", "/proc:proc")
	}
	return setupLinkless(t, base, more...)
}

func TestFSCheckedChmod(t *testing.T) {
	e := setupLasting(t)
	dir := e.in("dir")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	without := []*fsClient{}
	for name, caps := range e.caps {
		v, has := caps["checkedChmod"]
		if has && v != true {
			t.Fatalf("checkedChmod of %s: %v", name, caps)
		}
		if !has {
			without = append(without, &fsClient{p: e.c.p, mount: name})
		}
	}
	for _, c := range without {
		c.errno(t, "setattr", map[string]any{"path": "", "mode": 0o755, "directory": "k"}, "ENOTSUP")
	}
	if runtime.GOOS == "linux" && (e.caps["project"]["checkedChmod"] != true || e.caps["proc"]["checkedChmod"] != nil) {
		t.Fatalf("checkedChmod: %v", e.caps)
	}
	if e.caps["project"]["checkedChmod"] != true {
		return
	}
	if runtime.GOOS == "windows" {
		t.Fatalf("checkedChmod: %v", e.caps)
	}
	t.Run("changes the directory with the key", e.testCheckedChmodMakes)
	t.Run("refuses what the key does not name", e.testCheckedChmodRefuses)
	t.Run("a directory made again", e.testCheckedChmodReplaced)
	t.Run("a directory on another filesystem", e.testCheckedChmodElsewhere)
}

func (e *linklessEnv) testCheckedChmodMakes(t *testing.T) {
	dir, key := e.in("dir"), keyOf(t, e.c, "dir")
	if k := e.c.list(t, "")["dir"].str("directoryKey"); k != key {
		t.Fatalf("list has key %q, stat %q", k, key)
	}
	for i, args := range []map[string]any{{"path": "dir"}, linkless("dir")} {
		mode := 0o700 + i
		e.c.ok(t, "setattr", plus(args, "mode", mode, "directory", key))
		if got := modeOf(t, dir); got != os.FileMode(mode) {
			t.Fatalf("mode %o, want %o", got, mode)
		}
	}
	old := time.Unix(1000, 0)
	if err := os.Chtimes(dir, old, old); err != nil {
		t.Fatal(err)
	}
	e.c.ok(t, "rename", map[string]any{"from": "dir", "to": "dir2"})
	e.c.ok(t, "rename", map[string]any{"from": "dir2", "to": "dir"})
	if k := keyOf(t, e.c, "dir"); k != key {
		t.Fatalf("the key was %q and is %q", key, k)
	}
	e.c.ok(t, "setattr", map[string]any{"path": "dir", "mode": 0o755, "directory": key})
	e.c.ok(t, "setattr", map[string]any{"path": "", "mode": 0o750, "directory": keyOf(t, e.c, "")})
	if got := modeOf(t, e.folder); got != 0o750 {
		t.Fatalf("mode of the shared folder %o", got)
	}
	e.c.ok(t, "mkdir", map[string]any{"path": "dir/made", "parent": key})
}

func (e *linklessEnv) testCheckedChmodRefuses(t *testing.T) {
	key := keyOf(t, e.c, "dir")
	mustSymlink(t, "dir", e.in("to-dir"))
	for _, r := range []struct {
		args map[string]any
		want string
	}{
		{map[string]any{"path": "dir/made", "directory": key}, "ESTALE"},
		{map[string]any{"path": "hello.txt", "directory": key}, "ESTALE"},
		{map[string]any{"path": "to-dir", "directory": key}, "ESTALE"},
		{linkless("to-dir", "directory", key), "ELOOP"},
		{linkless("to-dir/made", "directory", keyOf(t, e.c, "dir/made")), "ELOOP"},
		{map[string]any{"path": "dir", "directory": "forged"}, "ESTALE"},
		{map[string]any{"path": "dir", "directory": ""}, "ESTALE"},
		{map[string]any{"path": "dir", "directory": 7}, "ESTALE"},
		{map[string]any{"path": "dir", "directory": nil}, "ESTALE"},
		{map[string]any{"path": "gone", "directory": key}, "ENOENT"},
		{map[string]any{"path": "dir", "directory": key, "mtime": 1}, "EINVAL"},
	} {
		e.c.errno(t, "setattr", plus(r.args, "mode", 0o711), r.want)
	}
	e.c.errno(t, "setattr", map[string]any{"path": "dir", "directory": key}, "EINVAL")
	e.c.errno(t, "setattr", map[string]any{"path": "dir", "mode": 0o711, "directory": key}, "EROFS", map[string]any{"readonly": true})
	for _, p := range []string{"dir", "dir/made"} {
		if got := modeOf(t, e.in(p)); got != 0o755 {
			t.Fatalf("a refused call set %s to %o", p, got)
		}
	}
	if got := modeOf(t, e.in("hello.txt")); got != 0o644 {
		t.Fatalf("a refused call set the file to %o", got)
	}
}

func (e *linklessEnv) testCheckedChmodReplaced(t *testing.T) {
	dir := e.in("again")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for range 20 {
		key := keyOf(t, e.c, "again")
		if seen[key] {
			t.Fatalf("a directory made later has the key %q again", key)
		}
		seen[key] = true
		if err := os.Remove(dir); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		e.c.errno(t, "setattr", map[string]any{"path": "again", "mode": 0o711, "directory": key}, "ESTALE")
	}
	key := keyOf(t, e.c, "again")
	defer fs.SetInterleave(nil)
	onPoint("chmod", func() {
		_ = os.Rename(dir, dir+"-kept")
		_ = os.Mkdir(dir, 0o755)
	})
	e.c.ok(t, "setattr", linkless("again", "mode", 0o711, "directory", key))
	if kept, now := modeOf(t, dir+"-kept"), modeOf(t, dir); kept != 0o711 || now != 0o755 {
		t.Fatalf("the directory with the key has mode %o, the other %o", kept, now)
	}
}

func (e *linklessEnv) testCheckedChmodElsewhere(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("only Linux has a folder with other filesystems inside")
	}
	dev := &fsClient{p: e.c.p, mount: "dev"}
	t.Run("with lasting keys", func(t *testing.T) { e.testElsewhereLasting(t, dev) })
	t.Run("without lasting keys", func(t *testing.T) { testElsewhereWeaker(t, dev) })
}

func (e *linklessEnv) testElsewhereLasting(t *testing.T, dev *fsClient) {
	host, err := os.MkdirTemp("/dev/shm", "slicc-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(host) })
	up := "shm/" + filepath.Base(host)
	dir, path := filepath.Join(host, "dir"), up+"/dir"
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	key := keyOf(t, dev, path)
	if strings.Count(key, ".v") != 1 {
		t.Fatalf("%s has key %q", path, key)
	}
	for at, listed := range map[string]string{path: dev.list(t, up)["dir"].str("directoryKey"), "shm": dev.list(t, "")["shm"].str("directoryKey")} {
		if k := keyOf(t, dev, at); k != listed {
			t.Fatalf("list has key %q for %s, stat %q", listed, at, k)
		}
	}
	for i, args := range []map[string]any{{"path": path}, linkless(path)} {
		mode := 0o750 + i
		dev.ok(t, "setattr", plus(args, "mode", mode, "directory", key))
		if got := modeOf(t, dir); got != os.FileMode(mode) {
			t.Fatalf("mode %o, want %o", got, mode)
		}
		for _, other := range []string{"forged", keyOf(t, dev, up), keyOf(t, dev, ""), keyOf(t, e.c, "dir")} {
			dev.errno(t, "setattr", plus(args, "mode", 0o711, "directory", other), "ESTALE")
		}
	}
	old := time.Unix(1000, 0)
	if err := os.Chtimes(dir, old, old); err != nil {
		t.Fatal(err)
	}
	if k := keyOf(t, dev, path); k != key {
		t.Fatalf("the key was %q and is %q", key, k)
	}
	dev.ok(t, "mkdir", map[string]any{"path": path + "/made", "parent": key})
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	dev.errno(t, "setattr", map[string]any{"path": path, "mode": 0o711, "directory": key}, "ESTALE")
	if got := modeOf(t, dir); got != 0o755 {
		t.Fatalf("a refused call set the mode to %o", got)
	}
}

func testElsewhereWeaker(t *testing.T, dev *fsClient) {
	mounted, tried := readFile(t, "/proc/self/mountinfo"), 0
	for _, path := range []string{"pts", "mqueue"} {
		if !strings.Contains(mounted, " /dev/"+path+" ") {
			continue
		}
		tried++
		fi, err := os.Stat("/dev/" + path)
		if err != nil {
			t.Fatal(err)
		}
		mode, key := int(fi.Mode().Perm()), keyOf(t, dev, path)
		if fi.Mode()&os.ModeSticky != 0 {
			mode |= 0o1000
		}
		if k := dev.list(t, "")[path].str("directoryKey"); k != key || strings.Contains(key, ".v") {
			t.Fatalf("%s has key %q in a list, %q in stat", path, k, key)
		}
		for _, args := range []map[string]any{{"path": path}, linkless(path)} {
			dev.errno(t, "setattr", plus(args, "mode", mode, "directory", key+"0"), "ESTALE")
			if os.Geteuid() == 0 {
				dev.ok(t, "setattr", plus(args, "mode", mode, "directory", key))
			} else {
				dev.errno(t, "setattr", plus(args, "mode", mode, "directory", key), "EPERM")
			}
		}
	}
	if tried == 0 {
		t.Fatal("/dev has no filesystem without lasting keys inside")
	}
}

func TestFSLinklessWalkRow(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("only Linux opens a directory name by name")
	}
	root := fenceHangRoot(t)
	data, err := json.Marshal(map[string]any{"Replace": map[string]string{
		filepath.Join(root, "internal/caps/fs/fslinkless_test.go"): filepath.Join(root, "test/integration/testdata/fslinkless/walk.go"),
	}})
	if err != nil {
		t.Fatal(err)
	}
	overlay := filepath.Join(t.TempDir(), "overlay.json")
	if err := os.WriteFile(overlay, data, 0o600); err != nil {
		t.Fatal(err)
	}
	fenceHangPasses(t, fenceHangPkg, []string{"TestLinklessWalk"}, overlay, "-race")
}
