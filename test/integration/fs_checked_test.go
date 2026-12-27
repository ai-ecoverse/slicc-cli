package integration

import (
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/caps/fs"
	"github.com/ai-ecoverse/slicc-cli/internal/node"
	"github.com/ai-ecoverse/slicc-cli/internal/policy"
)

func exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

func TestFSCheckedMkdir(t *testing.T) {
	f := newFSFixture(t)
	env := setupInProcess(t, policy.Local(), func(n *node.Node) {
		srv := fs.Register(n, fs.Load([]string{f.folder, f.folder + ":again"}, nil))
		t.Cleanup(func() { _ = srv.Close() })
	})
	c := &fsClient{p: env.p, mount: "project", secret: fsSecret}
	again := &fsClient{p: env.p, mount: "again", secret: fsSecret}
	checked := runtime.GOOS != "windows"
	var h struct {
		Mounts []struct {
			Name         string         `json:"name"`
			Capabilities map[string]any `json:"capabilities"`
		} `json:"mounts"`
	}
	env.p.eval("linkTest.ready()", &h)
	if len(h.Mounts) != 2 {
		t.Fatalf("mounts %+v", h.Mounts)
	}
	for _, m := range h.Mounts {
		for _, name := range []string{"checkedMkdir", "checkedCreate"} {
			v, has := m.Capabilities[name]
			if has != checked || (checked && v != true) {
				t.Fatalf("%s of %s: %v", name, m.Name, m.Capabilities)
			}
		}
	}
	shared := filepath.Join(f.folder, "shared")
	if err := os.Mkdir(shared, 0o755); err != nil {
		t.Fatal(err)
	}
	if !checked {
		if k := c.ok(t, "stat", map[string]any{"path": "shared"}).str("directoryKey"); k != "" {
			t.Fatalf("a key without checkedMkdir: %q", k)
		}
		c.errno(t, "mkdir", map[string]any{"path": "shared/x", "parent": "k"}, "ENOTSUP")
		if exists(filepath.Join(shared, "x")) {
			t.Fatal("a refused mkdir created the directory")
		}
		return
	}
	key := c.ok(t, "stat", map[string]any{"path": "shared"}).str("directoryKey")
	if key == "" {
		t.Fatal("stat of a directory has no directoryKey")
	}
	if k := c.ok(t, "stat", map[string]any{"path": "hello.txt"}).str("directoryKey"); k != "" {
		t.Fatalf("a file has a directoryKey: %q", k)
	}
	listed := c.list(t, "")
	if listed["shared"].str("directoryKey") != key || listed["hello.txt"].str("directoryKey") != "" {
		t.Fatalf("list keys %v, stat key %q", listed, key)
	}
	if k := again.ok(t, "stat", map[string]any{"path": "shared"}).str("directoryKey"); k == "" || k == key {
		t.Fatalf("the same directory under another folder has key %q, project's is %q", k, key)
	}

	c.ok(t, "mkdir", map[string]any{"path": "shared/made", "parent": key})
	if !exists(filepath.Join(shared, "made")) {
		t.Fatal("the checked mkdir created nothing")
	}
	c.errno(t, "mkdir", map[string]any{"path": "shared/made", "parent": key}, "EEXIST")
	root := c.ok(t, "stat", map[string]any{"path": ""}).str("directoryKey")
	c.ok(t, "mkdir", map[string]any{"path": "top", "parent": root})
	c.ok(t, "mkdir", map[string]any{"path": "plain"})
	if !exists(filepath.Join(f.folder, "top")) || !exists(filepath.Join(f.folder, "plain")) {
		t.Fatal("mkdir at the root created nothing")
	}

	for _, refused := range []struct {
		c      *fsClient
		path   string
		parent any
	}{
		{again, "shared/other", key},
		{c, "shared/made/deep", key},
		{c, "shared/forged", "forged"},
		{c, "shared/number", 7},
		{c, "shared/root", root},
	} {
		refused.c.errno(t, "mkdir", map[string]any{"path": refused.path, "parent": refused.parent}, "ESTALE")
		if exists(filepath.Join(f.folder, filepath.FromSlash(refused.path))) {
			t.Fatalf("a refused mkdir created %s", refused.path)
		}
	}

	gone := filepath.Join(f.folder, "gone")
	if err := os.Mkdir(gone, 0o755); err != nil {
		t.Fatal(err)
	}
	goneKey := c.ok(t, "stat", map[string]any{"path": "gone"}).str("directoryKey")
	if err := os.Remove(gone); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	if err := os.Mkdir(gone, 0o755); err != nil {
		t.Fatal(err)
	}
	recreated := c.ok(t, "stat", map[string]any{"path": "gone"}).str("directoryKey")
	r := c.callOn(t, "project", "mkdir", map[string]any{"path": "gone/x", "parent": goneKey})
	switch {
	case recreated != goneKey && r.reset() != "ESTALE" && r.reset() != "ENOENT":
		t.Fatalf("mkdir under a deleted and recreated parent: %v", r)
	case recreated != goneKey && exists(filepath.Join(gone, "x")):
		t.Fatal("a mkdir under a deleted and recreated parent created the directory")
	case recreated == goneKey && r.reset() == "" && !exists(filepath.Join(gone, "x")):
		t.Fatalf("a mkdir that succeeded created nothing at the checked path: %v", r)
	}
	if exists(filepath.Join(f.folder, "x")) {
		t.Fatal("a mkdir under a recreated parent created a directory outside the checked path")
	}

	wx := filepath.Join(f.folder, "wx")
	if err := os.Mkdir(wx, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(wx, 0o333); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(wx, 0o755) })
	wxKey := c.ok(t, "stat", map[string]any{"path": "wx"}).str("directoryKey")
	if wxKey == "" {
		t.Fatal("a write-and-search-only directory has no key")
	}
	c.ok(t, "mkdir", map[string]any{"path": "wx/made", "parent": wxKey})
	if !exists(filepath.Join(wx, "made")) {
		t.Fatal("the checked mkdir under a 0333 parent created nothing")
	}

	if err := os.Rename(shared, shared+"-old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(shared, 0o755); err != nil {
		t.Fatal(err)
	}
	c.errno(t, "mkdir", map[string]any{"path": "shared/late", "parent": key}, "ESTALE")
	if exists(filepath.Join(shared, "late")) || exists(filepath.Join(shared+"-old", "late")) {
		t.Fatal("a mkdir under a replaced parent created the directory")
	}
	fresh := c.ok(t, "stat", map[string]any{"path": "shared"}).str("directoryKey")
	if fresh == "" || fresh == key {
		t.Fatalf("the replacement's key %q, the old one %q", fresh, key)
	}
	c.ok(t, "mkdir", map[string]any{"path": "shared/late", "parent": fresh})
	if !exists(filepath.Join(shared, "late")) {
		t.Fatal("a mkdir with the fresh key created nothing")
	}
	c.errno(t, "mkdir", map[string]any{"path": "x", "parent": root}, "EROFS", map[string]any{"readonly": true})
}

func attrFields(attr fsRes) string {
	return strings.Join(slices.Sorted(maps.Keys(attr)), ",")
}

func TestFSMkdirMode(t *testing.T) {
	f := newFSFixture(t)
	env := setupInProcess(t, policy.Local(), func(n *node.Node) {
		srv := fs.Register(n, fs.Load([]string{f.folder}, nil))
		t.Cleanup(func() { _ = srv.Close() })
	})
	c := &fsClient{p: env.p, mount: "project", secret: fsSecret}
	native := runtime.GOOS != "windows"
	fh, file := c.open(t, map[string]any{"path": "hello.txt"})
	c.ok(t, "release", map[string]any{"fh": fh})
	reference := func(mode os.FileMode) int {
		p := filepath.Join(f.base, "reference")
		if err := os.Mkdir(p, mode); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = os.Remove(p) }()
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		return int(fi.Mode().Perm())
	}
	usual := reference(0o777)
	for _, parent := range []string{"", "checked"} {
		if parent != "" && !native {
			continue
		}
		t.Run("parent "+parent, func(t *testing.T) {
			dir := filepath.Join(f.folder, "in"+parent)
			if err := os.Mkdir(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			mkdirArgs := func(name string, mode any) map[string]any {
				args := map[string]any{"path": "in" + parent + "/" + name}
				if parent != "" {
					args["parent"] = keyOf(t, c, "in"+parent)
				}
				if mode != nil {
					args["mode"] = mode
				}
				return args
			}
			for _, row := range []struct {
				name string
				mode any
				want int
			}{
				{"private", 0o700, 0o700},
				{"readable", 0o750, reference(0o750)},
				{"masked", 0o777, usual},
				{"usual", nil, usual},
			} {
				attr := c.ok(t, "mkdir", mkdirArgs(row.name, row.mode)).obj("attr")
				if attrFields(attr) != attrFields(file) || attr.str("kind") != "directory" {
					t.Fatalf("mkdir %s answers %v, open answers %v", row.name, attr, file)
				}
				st := c.ok(t, "stat", map[string]any{"path": "in" + parent + "/" + row.name})
				for k := range attr {
					if attr[k] != st[k] {
						t.Fatalf("mkdir %s answers %s %v, stat %v", row.name, k, attr[k], st[k])
					}
				}
				if !native {
					continue
				}
				fi, err := os.Stat(filepath.Join(dir, row.name))
				if err != nil {
					t.Fatal(err)
				}
				if int(fi.Mode().Perm()) != row.want || int(attr.num("mode")) != row.want {
					t.Fatalf("mkdir %s made %v and answered %o, want %o", row.name, fi.Mode(), int(attr.num("mode")), row.want)
				}
			}
			for _, mode := range []any{-1, 0o10000, 1.5, "0700", true} {
				c.errno(t, "mkdir", mkdirArgs("refused", mode), "EINVAL")
				if exists(filepath.Join(dir, "refused")) {
					t.Fatalf("a mkdir with mode %v created the directory", mode)
				}
			}
		})
	}
}

func checkedCreateArgs(path string, parent any) map[string]any {
	return map[string]any{
		"path": path, "write": true, "create": true, "exclusive": true, "truncate": false,
		"owner": map[string]any{"uid": 1000, "gid": 1000}, "parent": parent,
	}
}

func TestFSCheckedCreate(t *testing.T) {
	f := newFSFixture(t)
	env := setupInProcess(t, policy.Local(), func(n *node.Node) {
		srv := fs.Register(n, fs.Load([]string{f.folder, f.folder + ":again", f.folder + ":fixed:ro"}, nil))
		t.Cleanup(func() { _ = srv.Close() })
	})
	c := &fsClient{p: env.p, mount: "project", secret: fsSecret}
	sub := filepath.Join(f.folder, "shared", "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		c.errno(t, "open", checkedCreateArgs("shared/x", "k"), "ENOTSUP")
		if exists(filepath.Join(f.folder, "shared", "x")) {
			t.Fatal("a refused create made the file")
		}
		return
	}
	t.Run("creates in the checked folder", func(t *testing.T) { testCheckedCreateMakes(t, c, f.folder) })
	t.Run("refuses what the key does not name", func(t *testing.T) { testCheckedCreateRefuses(t, c, f) })
	t.Run("refuses a replaced folder", func(t *testing.T) { testCheckedCreateReplaced(t, c, f) })
}

func keyOf(t *testing.T, c *fsClient, path string) string {
	t.Helper()
	key := c.ok(t, "stat", map[string]any{"path": path}).str("directoryKey")
	if key == "" {
		t.Fatalf("stat of %q has no directoryKey", path)
	}
	return key
}

func testCheckedCreateMakes(t *testing.T, c *fsClient, folder string) {
	for path, parent := range map[string]string{
		"top.txt":             keyOf(t, c, ""),
		"shared/made.txt":     keyOf(t, c, "shared"),
		"shared/sub/deep.txt": c.list(t, "shared")["sub"].str("directoryKey"),
	} {
		r := c.ok(t, "open", checkedCreateArgs(path, parent))
		if a := r.obj("attr"); a.str("kind") != "file" || a.num("size") != 0 || r["created"] != true {
			t.Fatalf("create %s: %v", path, r)
		}
		if w := c.write(t, r.num("fh"), 0, text("new")); w.reset() != "" {
			t.Fatalf("write %s: %v", path, w)
		}
		c.ok(t, "release", map[string]any{"fh": r.num("fh")})
		if got := readFile(t, filepath.Join(folder, filepath.FromSlash(path))); got != "new" {
			t.Fatalf("%s has %q", path, got)
		}
	}

	plain := checkedCreateArgs("shared/plain.txt", nil)
	delete(plain, "parent")
	fh, attr := c.open(t, plain)
	c.ok(t, "release", map[string]any{"fh": fh})
	if made := c.ok(t, "stat", map[string]any{"path": "shared/made.txt"}); made.num("mode") != attr.num("mode") {
		t.Fatalf("a checked create has mode %o, an unchecked one %o", int(made.num("mode")), int(attr.num("mode")))
	}
	private := checkedCreateArgs("shared/private.txt", keyOf(t, c, "shared"))
	private["mode"] = 0o600
	fh, attr = c.open(t, private)
	c.ok(t, "release", map[string]any{"fh": fh})
	if attr.num("mode") != 0o600 {
		t.Fatalf("a checked create with mode 0600 has %o", int(attr.num("mode")))
	}
}

func testCheckedCreateRefuses(t *testing.T, c *fsClient, f *fsFixture) {
	key, root := keyOf(t, c, "shared"), keyOf(t, c, "")
	again := &fsClient{p: c.p, mount: "again", secret: fsSecret}
	fixed := &fsClient{p: c.p, mount: "fixed", secret: fsSecret}
	for _, refused := range []struct {
		c      *fsClient
		path   string
		parent any
		want   string
	}{
		{again, "shared/late", key, "ESTALE"},
		{c, "shared/sub/late", key, "ESTALE"},
		{c, "shared/late", root, "ESTALE"},
		{c, "shared/late", "forged", "ESTALE"},
		{c, "shared/late", 7, "ESTALE"},
		{c, "shared/late", nil, "ESTALE"},
		{fixed, "shared/late", keyOf(t, fixed, "shared"), "EROFS"},
		{c, "../late", root, "EACCES"},
		{c, "shared/../../late", root, "EACCES"},
		{c, filepath.Join(f.outside, "late"), root, "EACCES"},
	} {
		refused.c.errno(t, "open", checkedCreateArgs(refused.path, refused.parent), refused.want)
	}
	shared := checkedCreateArgs("shared/late", key)
	delete(shared, "exclusive")
	c.errno(t, "open", shared, "EINVAL")
	for _, dir := range []string{f.base, f.outside, f.folder, filepath.Join(f.folder, "shared"), filepath.Join(f.folder, "shared", "sub")} {
		if exists(filepath.Join(dir, "late")) {
			t.Fatalf("a refused create made %s", filepath.Join(dir, "late"))
		}
	}

	kept := filepath.Join(f.folder, "shared", "kept.txt")
	writeFile(t, kept, "kept")
	mustSymlink(t, filepath.Join(f.folder, "shared", "late"), filepath.Join(f.folder, "shared", "dangling"))
	for _, path := range []string{"shared/kept.txt", "shared/dangling"} {
		c.errno(t, "open", checkedCreateArgs(path, key), "EEXIST")
	}
	c.errno(t, "open", checkedCreateArgs("shared/sub", key), "EEXIST")
	c.errno(t, "open", checkedCreateArgs("", root), "EEXIST")
	if readFile(t, kept) != "kept" || exists(filepath.Join(f.folder, "shared", "late")) {
		t.Fatal("a create on an existing name changed something")
	}
}

func testCheckedCreateReplaced(t *testing.T, c *fsClient, f *fsFixture) {
	dir := filepath.Join(f.folder, "swap")
	for _, replaced := range []struct {
		name string
		with func(t *testing.T, old string)
	}{
		{"moved", func(*testing.T, string) {}},
		{"folder", func(t *testing.T, _ string) {
			if err := os.Mkdir(dir, 0o755); err != nil {
				t.Fatal(err)
			}
		}},
		{"file", func(t *testing.T, _ string) { writeFile(t, dir, "file") }},
		{"link to the moved folder", func(t *testing.T, old string) { mustSymlink(t, old, dir) }},
		{"link inside", func(t *testing.T, _ string) { mustSymlink(t, filepath.Join(f.folder, "shared"), dir) }},
		{"link outside", func(t *testing.T, _ string) { mustSymlink(t, f.outside, dir) }},
	} {
		t.Run(replaced.name, func(t *testing.T) {
			if err := os.Mkdir(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			key, old := keyOf(t, c, "swap"), dir+"-old"
			if err := os.Rename(dir, old); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _, _ = os.RemoveAll(dir), os.RemoveAll(old) })
			replaced.with(t, old)
			c.errno(t, "open", checkedCreateArgs("swap/replaced.txt", key), "ESTALE")
			for _, at := range []string{dir, old, f.outside, filepath.Join(f.folder, "shared")} {
				if exists(filepath.Join(at, "replaced.txt")) {
					t.Fatalf("a create under a replaced folder made a file in %s", at)
				}
			}
			moved := c.ok(t, "open", checkedCreateArgs("swap-old/fresh.txt", keyOf(t, c, "swap-old")))
			c.ok(t, "release", map[string]any{"fh": moved.num("fh")})
			if !exists(filepath.Join(old, "fresh.txt")) {
				t.Fatal("a create with a fresh key made nothing")
			}
		})
	}
}
