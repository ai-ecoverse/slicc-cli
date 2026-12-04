package browser

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

type sixIdentityTree struct {
	base, home, six, alias, other string
}

func newSixIdentityTree(t *testing.T) sixIdentityTree {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	tree := sixIdentityTree{
		base:  base,
		home:  filepath.Join(base, "home"),
		six:   filepath.Join(base, "six"),
		alias: filepath.Join(base, "alias"),
		other: filepath.Join(base, "other"),
	}
	for _, d := range []string{tree.home, filepath.Join(tree.six, "Default"), filepath.Join(tree.alias, "seven-profiles"), tree.other} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return tree
}

func (tree sixIdentityTree) platform() platform {
	env := map[string]string{sixInfo.UserDataDirEnv: tree.six}
	get := func(k string) string { return env[k] }
	look := func(k string) (string, bool) { v, ok := env[k]; return v, ok }
	return Options{Home: tree.home, Getenv: get, LookupEnv: look}.withDefaults().platform(runtime.GOOS)
}

func (tree sixIdentityTree) matcher(t *testing.T) sixMatcher {
	t.Helper()
	m := newSixMatcher(tree.platform(), true)
	fi, err := os.Stat(tree.alias)
	if err != nil {
		t.Fatal(err)
	}
	m.ids = []os.FileInfo{fi}
	return m
}

func TestSixIdentityWalk(t *testing.T) {
	t.Run("constructor", func(t *testing.T) {
		tree := newSixIdentityTree(t)
		m := newSixMatcher(tree.platform(), true)
		want, err := os.Stat(tree.six)
		if err != nil {
			t.Fatal(err)
		}
		if len(m.ids) != 1 || !os.SameFile(m.ids[0], want) {
			t.Fatalf("identities %v, want only that of %s", m.ids, tree.six)
		}
	})
	t.Run("spelling-alone", func(t *testing.T) {
		tree := newSixIdentityTree(t)
		m := tree.matcher(t)
		m.ids = nil
		for _, d := range []string{tree.alias, filepath.Join(tree.alias, "seven-profiles")} {
			if m.within(d) {
				t.Fatalf("%s matched six's folder by its spelling", d)
			}
		}
		if !m.within(filepath.Join(tree.six, "seven-profiles")) {
			t.Fatalf("%s is not inside six's folder", tree.six)
		}
	})
	inside := map[string]func(sixIdentityTree) string{
		"folder":       func(tree sixIdentityTree) string { return tree.alias },
		"child":        func(tree sixIdentityTree) string { return filepath.Join(tree.alias, "seven-profiles") },
		"missing-deep": func(tree sixIdentityTree) string { return filepath.Join(tree.alias, "seven-profiles", "a", "b") },
	}
	for name, dir := range inside {
		t.Run("within/"+name, func(t *testing.T) {
			tree := newSixIdentityTree(t)
			if d := dir(tree); !tree.matcher(t).within(d) {
				t.Fatalf("%s shares six's folder identity but is not within it", d)
			}
		})
	}
	t.Run("within/relative", func(t *testing.T) {
		tree := newSixIdentityTree(t)
		m := tree.matcher(t)
		t.Chdir(tree.base)
		if d := filepath.Join("alias", "seven-profiles"); !m.within(d) {
			t.Fatalf("%s from %s is not within six's folder", d, tree.base)
		}
	})
	t.Run("prepare", func(t *testing.T) {
		tree := newSixIdentityTree(t)
		m := tree.matcher(t)
		for _, d := range []string{tree.alias, filepath.Join(tree.alias, "seven-profiles", "work")} {
			if !m.unsafeToPrepare(d) {
				t.Fatalf("%s may be prepared", d)
			}
		}
	})
	outside := map[string]func(sixIdentityTree) string{
		"sibling": func(tree sixIdentityTree) string { return tree.other },
		"parent":  func(tree sixIdentityTree) string { return tree.base },
		"missing": func(tree sixIdentityTree) string { return filepath.Join(tree.other, "a", "b") },
	}
	for name, dir := range outside {
		t.Run("outside/"+name, func(t *testing.T) {
			tree := newSixIdentityTree(t)
			m := tree.matcher(t)
			if d := dir(tree); m.within(d) || m.unsafeToPrepare(d) {
				t.Fatalf("%s is taken for six's folder", d)
			}
		})
	}
}
