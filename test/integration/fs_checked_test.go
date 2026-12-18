package integration

import (
	"os"
	"path/filepath"
	"runtime"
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
		v, has := m.Capabilities["checkedMkdir"]
		if has != checked || (checked && v != true) {
			t.Fatalf("checkedMkdir of %s: %v", m.Name, m.Capabilities)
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
