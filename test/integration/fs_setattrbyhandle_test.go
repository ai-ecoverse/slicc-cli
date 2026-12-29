package integration

import (
	"fmt"
	"os"
	"runtime"
	"testing"
)

func TestFSSetattrByHandle(t *testing.T) {
	e := setupLinkless(t, t.TempDir())
	native := runtime.GOOS != "windows"
	if v, has := e.caps["project"]["setattrByHandle"]; has != native || (native && v != true) {
		t.Fatalf("setattrByHandle: %v", e.caps)
	}
	if !native {
		fh, _ := e.c.open(t, map[string]any{"path": "hello.txt", "write": true})
		e.c.errno(t, "setattr", map[string]any{"fh": fh, "size": 0}, "ENOTSUP")
		e.c.ok(t, "release", map[string]any{"fh": fh})
		same(t, e.in("hello.txt"), "hello", 0o666)
		return
	}
	for _, change := range []map[string]any{
		{"size": 2}, {"size": 9}, {"mode": 0o600}, {"mtime": 86400500}, {"size": 3, "mode": 0o640, "mtime": 1000},
	} {
		t.Run(fmt.Sprint("setattr fh ", change), func(t *testing.T) { e.testSetattrFH(t, change) })
	}
	t.Run("setattr fh arguments", e.testSetattrFHArguments)
}

func (e *linklessEnv) testSetattrFH(t *testing.T, change map[string]any) {
	file, kept := e.in("file.txt"), e.in("kept.txt")
	for _, p := range []string{file, kept} {
		if err := os.RemoveAll(p); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(t, file, "opened")
	fh, opened := e.c.open(t, map[string]any{"path": "file.txt", "write": true})
	if err := os.Rename(file, kept); err != nil {
		t.Fatal(err)
	}
	writeFile(t, file, "another")
	before := contents(t, file)
	attr := e.c.ok(t, "setattr", plus(change, "fh", fh, "nofollow", true)).obj("attr")
	if after := contents(t, file); after != before {
		t.Fatalf("the file at the name changed from %s to %s", before, after)
	}
	for _, k := range []string{"size", "mode", "mtime"} {
		want, asked := change[k]
		switch {
		case asked && attr.num(k) != float64(want.(int)):
			t.Fatalf("%s %v, want %v", k, attr[k], want)
		case !asked && k != "mtime" && attr[k] != opened[k]:
			t.Fatalf("%s was %v and is %v", k, opened[k], attr[k])
		}
	}
	if st := e.c.ok(t, "stat", map[string]any{"path": "kept.txt"}); fmt.Sprint(st) != fmt.Sprint(attr) || attr["ino"] != opened["ino"] {
		t.Fatalf("setattr answers %v, stat %v", attr, st)
	}
	if got := readFile(t, kept); len(got) != int(attr.num("size")) {
		t.Fatalf("the open file has %q", got)
	}
	e.c.ok(t, "release", map[string]any{"fh": fh})
}

func (e *linklessEnv) testSetattrFHArguments(t *testing.T) {
	path := map[string]any{"path": "hello.txt"}
	reading, _ := e.c.open(t, path)
	writing, attr := e.c.open(t, plus(path, "write", true))
	before := contents(t, e.in("hello.txt"))
	for _, r := range []struct {
		args map[string]any
		want string
	}{
		{map[string]any{"fh": reading, "size": 0}, "EBADF"},
		{map[string]any{"fh": reading, "mode": 0o600}, "EBADF"},
		{map[string]any{"fh": 9999, "size": 0}, "EBADF"},
		{map[string]any{"fh": nil, "size": 0}, "EBADF"},
		{map[string]any{"fh": writing, "size": 0, "path": "hello.txt"}, "EINVAL"},
		{map[string]any{"fh": writing, "size": 0, "parent": "k"}, "EINVAL"},
		{map[string]any{"fh": writing, "mode": 0o600, "directory": "k"}, "EINVAL"},
		{map[string]any{"fh": writing, "size": -1}, "EINVAL"},
		{map[string]any{"fh": writing, "mode": "600"}, "EINVAL"},
		{map[string]any{"fh": writing, "mtime": "1"}, "EINVAL"},
	} {
		e.c.errno(t, "setattr", r.args, r.want)
	}
	e.c.errno(t, "setattr", map[string]any{"fh": writing, "size": 0}, "EROFS", map[string]any{"readonly": true})
	if got := e.c.ok(t, "setattr", map[string]any{"fh": writing}).obj("attr"); fmt.Sprint(got) != fmt.Sprint(attr) {
		t.Fatalf("setattr answers %v, open %v", got, attr)
	}
	e.c.ok(t, "release", map[string]any{"fh": writing})
	e.c.errno(t, "setattr", map[string]any{"fh": writing, "size": 0}, "EBADF")
	if after := contents(t, e.in("hello.txt")); after != before {
		t.Fatalf("a refused call changed %s to %s", before, after)
	}
	e.c.ok(t, "release", map[string]any{"fh": reading})
}
