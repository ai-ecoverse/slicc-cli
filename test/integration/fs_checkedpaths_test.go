package integration

import (
	"errors"
	"fmt"
	iofs "io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/ai-ecoverse/slicc-cli/internal/caps/fs"
)

type folderPair struct {
	name, dir, other string
}

func (e *linklessEnv) pair(t *testing.T, name string) folderPair {
	t.Helper()
	p := folderPair{name: name, dir: e.in(name), other: e.in(name + "-other")}
	for dir, content := range map[string]string{p.dir: "named", p.other: "another"} {
		if err := os.RemoveAll(dir); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(dir, "f.txt"), content)
		if err := os.Mkdir(filepath.Join(dir, "empty"), 0o755); err != nil {
			t.Fatal(err)
		}
		mustSymlink(t, content, filepath.Join(dir, "link"))
	}
	return p
}

func (p folderPair) exchange() error {
	return errors.Join(os.Rename(p.dir, p.dir+"-kept"), os.Rename(p.other, p.dir), os.Rename(p.dir+"-kept", p.other))
}

func (p folderPair) exchanged(t *testing.T) {
	t.Helper()
	if err := p.exchange(); err != nil {
		t.Fatal(err)
	}
}

func (p folderPair) used(t *testing.T) {
	t.Helper()
	made := filepath.Join(p.dir, "made.txt")
	writeFile(t, made, "made")
	if err := os.Remove(made); err != nil {
		t.Fatal(err)
	}
}

func contents(t *testing.T, roots ...string) string {
	t.Helper()
	var b strings.Builder
	for _, root := range roots {
		if err := filepath.WalkDir(root, func(p string, _ iofs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			fi, err := os.Lstat(p)
			if err != nil {
				return err
			}
			fmt.Fprintf(&b, "%s %v %d", strings.TrimPrefix(p, root), fi.Mode(), fi.ModTime().UnixNano())
			switch {
			case fi.Mode().IsRegular():
				data, err := os.ReadFile(p)
				fmt.Fprintf(&b, " %q\n", data)
				return err
			case fi.Mode()&os.ModeSymlink != 0:
				to, err := os.Readlink(p)
				fmt.Fprintf(&b, " %q\n", to)
				return err
			}
			b.WriteByte('\n')
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	return b.String()
}

func answered(r fsRes) string {
	r = maps.Clone(r)
	delete(r, "fh")
	return fmt.Sprint(r)
}

type parentCall struct {
	op, name string
	more     map[string]any
	writes   bool
}

var parentCalls = []parentCall{
	{"open", "f.txt", map[string]any{}, false},
	{"open", "f.txt", map[string]any{"write": true}, false},
	{"open", "f.txt", map[string]any{"write": true, "truncate": true}, true},
	{"stat", "f.txt", map[string]any{}, false},
	{"readlink", "link", map[string]any{}, false},
	{"unlink", "f.txt", map[string]any{}, true},
	{"rmdir", "empty", map[string]any{}, true},
	{"symlink", "new", map[string]any{"target": "x"}, true},
	{"setattr", "f.txt", map[string]any{"mode": 0o600}, true},
	{"setattr", "f.txt", map[string]any{"size": 2}, true},
	{"setattr", "f.txt", map[string]any{"mtime": 1000}, true},
}

func TestFSCheckedPaths(t *testing.T) {
	e := setupLasting(t)
	e.testCheckedPathsDeclared(t)
	if e.caps["project"]["checkedPaths"] != true {
		return
	}
	for _, c := range parentCalls {
		t.Run(fmt.Sprint(c.op, " parent ", c.more), func(t *testing.T) { e.testParent(t, c) })
	}
	for _, field := range []string{"fromParent", "toParent"} {
		t.Run("rename "+field, func(t *testing.T) { e.testRenameParent(t, field) })
	}
	t.Run("rename fromParent toParent", e.testRenameParents)
	t.Run("list directory", e.testListDirectory)
	t.Run("arguments", e.testCheckedPathsArguments)
}

func (e *linklessEnv) testCheckedPathsDeclared(t *testing.T) {
	for name, caps := range e.caps {
		if caps["checkedPaths"] != caps["checkedChmod"] {
			t.Fatalf("checkedPaths of %s: %v", name, caps)
		}
		if caps["checkedPaths"] == true {
			continue
		}
		c := &fsClient{p: e.c.p, mount: name}
		c.errno(t, "stat", linkless("x", "parent", "k"), "ENOTSUP")
		c.errno(t, "rename", map[string]any{"from": "x", "to": "y", "nofollow": true, "fromParent": "k"}, "ENOTSUP")
		if r := c.listWith(t, "", map[string]any{"nofollow": true, "directory": "k"}); r.reset() != "ENOTSUP" {
			t.Fatalf("list of %s: %v", name, r)
		}
		want := "EINVAL"
		if runtime.GOOS == "windows" {
			want = "ENOTSUP"
		}
		c.errno(t, "open", linkless("x", "parent", "k"), want)
	}
	if runtime.GOOS == "linux" && (e.caps["project"]["checkedPaths"] != true || e.caps["proc"]["checkedPaths"] != nil) {
		t.Fatalf("checkedPaths: %v", e.caps)
	}
}

func (e *linklessEnv) testParent(t *testing.T, c parentCall) {
	t.Cleanup(func() { fs.SetInterleave(nil) })
	p := e.pair(t, "pair")
	plain := plus(c.more, "path", "pair/"+c.name, "nofollow", true)
	args := plus(plain, "parent", keyOf(t, e.c, "pair"))
	p.exchanged(t)
	before := contents(t, p.dir, p.other)
	e.c.errno(t, c.op, args, "ESTALE")
	if after := contents(t, p.dir, p.other); after != before {
		t.Fatalf("a refused call changed\n%s to\n%s", before, after)
	}
	for _, point := range []string{"", "locate", "parent"} {
		p := e.pair(t, "pair")
		args := plus(plain, "parent", keyOf(t, e.c, "pair"))
		want := ""
		if !c.writes {
			want = answered(e.c.ok(t, c.op, plain))
		}
		p.used(t)
		named, other := contents(t, p.dir), contents(t, p.other)
		dir, another := p.dir, p.other
		if point != "" {
			onPoint(point, func() { _ = p.exchange() })
			dir, another = another, dir
		}
		r := e.c.ok(t, c.op, args)
		fs.SetInterleave(nil)
		if !c.writes && answered(r) != want {
			t.Fatalf("%q: %v, want %s", point, r, want)
		}
		if got := contents(t, another); got != other {
			t.Fatalf("%q changed the other folder\n%s to\n%s", point, other, got)
		}
		if got := contents(t, dir); (got != named) != c.writes {
			t.Fatalf("%q left the folder with\n%s", point, got)
		}
	}
}

func (e *linklessEnv) testRenameParent(t *testing.T, field string) {
	from, to := e.pair(t, "from"), e.pair(t, "to")
	keys := map[string]any{"fromParent": keyOf(t, e.c, "from"), "toParent": keyOf(t, e.c, "to")}
	args := map[string]any{"from": "from/f.txt", "to": "to/new.txt", "nofollow": true}
	one := from
	if field == "toParent" {
		one = to
	}
	one.exchanged(t)
	before := contents(t, from.dir, from.other, to.dir, to.other)
	e.c.errno(t, "rename", plus(args, field, keys[field]), "ESTALE")
	e.c.errno(t, "rename", plus(args, "fromParent", keys["fromParent"], "toParent", keys["toParent"]), "ESTALE")
	if after := contents(t, from.dir, from.other, to.dir, to.other); after != before {
		t.Fatalf("a refused rename changed\n%s to\n%s", before, after)
	}
	one.exchanged(t)
	one.used(t)
	e.c.ok(t, "rename", plus(args, field, keys[field]))
	if exists(filepath.Join(from.dir, "f.txt")) || readFile(t, filepath.Join(to.dir, "new.txt")) != "named" {
		t.Fatal("the rename moved nothing")
	}
}

func (e *linklessEnv) testRenameParents(t *testing.T) {
	t.Cleanup(func() { fs.SetInterleave(nil) })
	from, to := e.pair(t, "from"), e.pair(t, "to")
	args := map[string]any{
		"from": "from/f.txt", "to": "to/new.txt", "nofollow": true,
		"fromParent": keyOf(t, e.c, "from"), "toParent": keyOf(t, e.c, "to"),
	}
	before := contents(t, from.dir, from.other, to.dir, to.other)
	onPoint("parent", func() { _ = to.exchange() })
	e.c.errno(t, "rename", args, "ESTALE")
	fs.SetInterleave(nil)
	to.exchanged(t)
	if after := contents(t, from.dir, from.other, to.dir, to.other); after != before {
		t.Fatalf("a refused rename changed\n%s to\n%s", before, after)
	}
	others := contents(t, from.other, to.other)
	onPoint("rename", func() { _, _ = from.exchange(), to.exchange() })
	e.c.ok(t, "rename", args)
	fs.SetInterleave(nil)
	if after := contents(t, from.dir, to.dir); after != others {
		t.Fatalf("a rename changed the other folders\n%s to\n%s", others, after)
	}
	if exists(filepath.Join(from.other, "f.txt")) || readFile(t, filepath.Join(to.other, "new.txt")) != "named" {
		t.Fatal("the rename moved nothing")
	}
}

func (e *linklessEnv) testListDirectory(t *testing.T) {
	t.Cleanup(func() { fs.SetInterleave(nil) })
	p := e.pair(t, "many")
	for i := range 300 {
		writeFile(t, filepath.Join(p.dir, fmt.Sprintf("n%d", i)), "in")
		writeFile(t, filepath.Join(p.other, fmt.Sprintf("n%d", i)), "elsewhere")
	}
	args := map[string]any{"nofollow": true, "directory": keyOf(t, e.c, "many")}
	refused := func(when string) {
		t.Helper()
		before := contents(t, p.dir, p.other)
		if when != "" {
			before = contents(t, p.other, p.dir)
			onPoint(when, func() { _ = p.exchange() })
		}
		if r := e.c.listWith(t, "many", args); r.reset() != "ESTALE" || r.str("detail") == "" {
			t.Fatalf("%q: %v", when, r)
		}
		fs.SetInterleave(nil)
		if after := contents(t, p.dir, p.other); after != before {
			t.Fatalf("%q: a list changed\n%s to\n%s", when, before, after)
		}
		p.exchanged(t)
	}
	p.exchanged(t)
	refused("")
	p.used(t)
	want := e.c.list(t, "many")
	r := e.c.listWith(t, "many", args)
	got := map[string]fsRes{}
	entries, _ := r["entries"].([]any)
	for _, x := range entries {
		entry := fsRes(x.(map[string]any))
		got[entry.str("name")] = entry.obj("attr")
	}
	if r.reset() != "" || len(got) != 303 || fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("list with directory: %d entries, %q", len(got), r.reset())
	}
	refused("leaf")
	refused("batch")
	if r := e.c.listWith(t, "", map[string]any{"nofollow": true, "directory": keyOf(t, e.c, "")}); r.reset() != "" {
		t.Fatalf("list of the shared folder: %v", r)
	}
}

func (e *linklessEnv) testCheckedPathsArguments(t *testing.T) {
	p := e.pair(t, "args")
	key, root := keyOf(t, e.c, "args"), keyOf(t, e.c, "")
	mustSymlink(t, "args", e.in("args-link"))
	before := contents(t, p.dir)
	for _, r := range []struct {
		op   string
		args map[string]any
		want string
	}{
		{"stat", map[string]any{"path": "args/f.txt", "parent": key}, "EINVAL"},
		{"stat", linkless("", "parent", root), "EINVAL"},
		{"stat", linkless("args/f.txt", "parent", root), "ESTALE"},
		{"stat", linkless("args/f.txt", "parent", "forged"), "ESTALE"},
		{"stat", linkless("args/f.txt", "parent", 7), "ESTALE"},
		{"stat", linkless("args/f.txt", "parent", nil), "ESTALE"},
		{"stat", linkless("gone/f.txt", "parent", key), "ESTALE"},
		{"stat", linkless("args/f.txt/x", "parent", key), "ESTALE"},
		{"stat", linkless("args-link/f.txt", "parent", key), "ELOOP"},
		{"stat", linkless("args/gone", "parent", key), "ENOENT"},
		{"open", linkless("args/link", "parent", key), "ELOOP"},
		{"open", linkless("args/f.txt", "parent", key, "write", true, "create", true), "EINVAL"},
		{"setattr", linkless("args", "mode", 0o711, "parent", root, "directory", root), "ESTALE"},
		{"setattr", linkless("args", "mode", 0o711, "parent", key, "directory", key), "ESTALE"},
		{"rename", map[string]any{"from": "", "to": "args/x", "nofollow": true, "fromParent": root}, "EINVAL"},
		{"rename", map[string]any{"from": "args/f.txt", "to": "", "nofollow": true, "toParent": root}, "EINVAL"},
	} {
		e.c.errno(t, r.op, r.args, r.want)
	}
	for path, want := range map[string]string{"args-other": "ESTALE", "gone": "ESTALE", "args/f.txt": "ESTALE", "args-link": "ELOOP"} {
		if r := e.c.listWith(t, path, map[string]any{"nofollow": true, "directory": key}); r.reset() != want {
			t.Fatalf("list %s: %v, want %s", path, r, want)
		}
	}
	if r := e.c.listWith(t, "args", map[string]any{"directory": key}); r.reset() != "EINVAL" {
		t.Fatalf("list without nofollow: %v", r)
	}
	if after := contents(t, p.dir); after != before {
		t.Fatalf("a refused call changed\n%s to\n%s", before, after)
	}
	e.c.ok(t, "stat", linkless("args", "parent", root))
	e.c.ok(t, "stat", linkless(""))
	e.c.ok(t, "setattr", linkless("args", "mode", 0o711, "parent", root, "directory", key))
	if got := modeOf(t, p.dir); got != 0o711 {
		t.Fatalf("mode %o", got)
	}
}
