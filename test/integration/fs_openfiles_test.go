package integration

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/caps/fs"
)

func TestFSOpenFiles(t *testing.T) {
	work := t.TempDir()
	e := setupLasting(t, work+":work")
	for _, write := range []bool{false, true} {
		t.Run(fmt.Sprint("open attr write:", write), func(t *testing.T) { e.testOpenAttr(t, write) })
	}
	t.Run("write fh", e.testWriteFH)
	t.Run("read ifMatch", e.testReadIfMatch)
	for name, dir := range map[string]string{"project": e.folder, "work": work} {
		t.Run("read ifMatch in "+name, func(t *testing.T) {
			if e.caps[name]["checkedChmod"] != true {
				t.Skip("no lasting keys on this filesystem")
			}
			testReadIfMatchAgain(t, &fsClient{p: e.c.p, mount: name}, dir)
		})
	}
}

func (e *linklessEnv) twoFiles(t *testing.T) (file, other string) {
	t.Helper()
	file, other = e.in("file.txt"), e.in("other.txt")
	when := time.Unix(1000, 0)
	for p, content := range map[string]string{file: "first", other: "other"} {
		if err := os.RemoveAll(p); err != nil {
			t.Fatal(err)
		}
		writeFile(t, p, content)
		if err := os.Chtimes(p, when, when); err != nil {
			t.Fatal(err)
		}
	}
	return file, other
}

func (e *linklessEnv) testOpenAttr(t *testing.T, write bool) {
	file, other := e.twoFiles(t)
	if err := os.Chmod(other, 0o444); err != nil {
		t.Fatal(err)
	}
	want := e.c.ok(t, "stat", map[string]any{"path": "file.txt"})
	t.Cleanup(func() { fs.SetInterleave(nil) })
	onPoint("stat", func() {
		_ = os.Rename(file, file+"-kept")
		_ = os.Rename(other, file)
	})
	fh, attr := e.c.open(t, map[string]any{"path": "file.txt", "write": write})
	fs.SetInterleave(nil)
	now := e.c.ok(t, "stat", map[string]any{"path": "file.txt"})
	for _, k := range []string{"mode", "ino", "etag"} {
		if attr[k] == nil || attr[k] != want[k] || attr[k] == now[k] {
			t.Fatalf("open answers %s %v, the opened file has %v, the one at the name %v", k, attr[k], want[k], now[k])
		}
	}
	e.c.ok(t, "release", map[string]any{"fh": fh})
}

func (e *linklessEnv) testWriteFH(t *testing.T) {
	file, other := e.twoFiles(t)
	fh, _ := e.c.open(t, map[string]any{"path": "file.txt", "write": true})
	if err := os.Rename(file, file+"-kept"); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(other, file); err != nil {
		t.Fatal(err)
	}
	if w := e.c.write(t, fh, 0, text("wrote")); w.reset() != "" {
		t.Fatalf("write: %v", w)
	}
	if r := e.c.read(t, fh, 0, 100, nil); r.reset() != "" || r.body(t) != "wrote" {
		t.Fatalf("read: %v", r)
	}
	if kept, now := readFile(t, file+"-kept"), readFile(t, file); kept != "wrote" || now != "other" {
		t.Fatalf("the opened file has %q, the one at the name %q", kept, now)
	}
	e.c.ok(t, "release", map[string]any{"fh": fh})
}

func (e *linklessEnv) testReadIfMatch(t *testing.T) {
	file, other := e.twoFiles(t)
	fh, attr := e.c.open(t, map[string]any{"path": "file.txt"})
	etag := attr.str("etag")
	if r := e.c.read(t, fh, 0, 100, etag); r.reset() != "" || r.body(t) != "first" {
		t.Fatalf("read: %v", r)
	}
	st := e.c.ok(t, "stat", map[string]any{"path": "other.txt"})
	if st["size"] != attr["size"] || st["mtime"] != attr["mtime"] || st.str("etag") == etag {
		t.Fatalf("two files: %v and %v", attr, st)
	}
	if err := os.Rename(other, file); err != nil {
		t.Fatal(err)
	}
	if r := e.c.read(t, fh, 0, 100, etag); r.reset() != "ESTALE" {
		t.Fatalf("read of another file: %v", r)
	}
	if r := e.c.read(t, fh, 0, 100, nil); r.reset() != "" || r.body(t) != "other" {
		t.Fatalf("read without ifMatch: %v", r)
	}
	e.c.ok(t, "release", map[string]any{"fh": fh})
}

func testReadIfMatchAgain(t *testing.T, c *fsClient, dir string) {
	const rounds = 20
	p, when, alike := filepath.Join(dir, "again.txt"), time.Unix(1000, 0), 0
	put := func(content string) {
		t.Helper()
		if err := os.RemoveAll(p); err != nil {
			t.Fatal(err)
		}
		writeFile(t, p, content)
		if err := os.Chtimes(p, when, when); err != nil {
			t.Fatal(err)
		}
	}
	for range rounds {
		put("first")
		fh, attr := c.open(t, map[string]any{"path": "again.txt"})
		etag := attr.str("etag")
		if r := c.read(t, fh, 0, 100, etag); r.reset() != "" || r.body(t) != "first" {
			t.Fatalf("read: %v", r)
		}
		put("other")
		if c.ok(t, "stat", map[string]any{"path": "again.txt"}).str("etag") == etag {
			alike++
		}
		if r := c.read(t, fh, 0, 100, etag); r.reset() != "ESTALE" {
			t.Fatalf("read of another file: %v", r)
		}
		c.ok(t, "release", map[string]any{"fh": fh})
	}
	t.Logf("%d of %d etags alike", alike, rounds)
}
