package integration

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/browser"
	hostfs "github.com/ai-ecoverse/slicc-cli/internal/caps/fs"
)

func physicalTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func isFenced(t *testing.T, p string) bool {
	t.Helper()
	for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		switch err := hostfs.Check(p); {
		case err == nil:
			return false
		case errors.Is(err, hostfs.ErrFenced):
			return true
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s is still unchecked", p)
		}
	}
}

func TestSixLinkChainsAreFollowedHopByHop(t *testing.T) {
	t.Run("a chain of links that ends nowhere yet", func(t *testing.T) {
		h := newFakeHome(t)
		root := sixRootIn(h)
		ext := physicalTempDir(t)
		symlinkOrSkip(t, filepath.Join(ext, "hop"), filepath.Join(root, "browser-coding-agent-chrome"))
		symlinkOrSkip(t, "final", filepath.Join(ext, "hop"))
		dirs := browser.PrivateDirs(h.options())
		if !slices.Contains(dirs, filepath.Join(ext, "final")) {
			t.Errorf("the deny set leaves out where the chain ends, %s", filepath.Join(ext, "final"))
		}
		for _, d := range dirs {
			if rel, err := filepath.Rel(d, ext); err == nil && !strings.HasPrefix(rel, "..") {
				t.Errorf("the deny set holds %s, which is or holds the folder the chain runs through", d)
			}
		}
	})

	t.Run("a loop", func(t *testing.T) {
		h := newFakeHome(t)
		root := sixRootIn(h)
		ext := physicalTempDir(t)
		symlinkOrSkip(t, filepath.Join(ext, "a"), filepath.Join(root, "browser-coding-agent-chrome"))
		symlinkOrSkip(t, "b", filepath.Join(ext, "a"))
		symlinkOrSkip(t, "a", filepath.Join(ext, "b"))
		done := make(chan []string, 1)
		go func() { done <- browser.PrivateDirs(h.options()) }()
		select {
		case got := <-done:
			if !slices.Contains(got, filepath.Join(ext, "a")) || !slices.Contains(got, filepath.Join(ext, "b")) {
				t.Errorf("the deny set leaves out the links of the loop")
			}
		case <-time.After(10 * time.Second):
			t.Fatal("following a loop of links never ended")
		}
	})

	t.Run("a relative link in a symlinked root", func(t *testing.T) {
		h := newFakeHome(t)
		root := sixRootIn(h)
		phys := filepath.Join(physicalTempDir(t), "deep", "profiles")
		if err := os.MkdirAll(phys, 0o755); err != nil {
			t.Fatal(err)
		}
		symlinkOrSkip(t, phys, root)
		makeSixTree(t, filepath.Join(filepath.Dir(phys), "six-data"), "")
		symlinkOrSkip(t, filepath.Join("..", "six-data"), filepath.Join(phys, "browser-coding-agent-chrome"))
		got := browser.PrivateDirs(h.options())
		if !slices.Contains(got, filepath.Join(filepath.Dir(phys), "six-data")) {
			t.Errorf("the target next to the physical root is left out")
		}
		if lexical := filepath.Join(filepath.Dir(root), "six-data"); slices.Contains(got, lexical) {
			t.Errorf("the target was resolved against the root's own spelling, %s", lexical)
		}
	})
}

func TestSixLinkFenceFollowsLaterChanges(t *testing.T) {
	h := newFakeHome(t)
	for k, v := range envMap(h.env) {
		switch k {
		case "HOME", "USERPROFILE", "LOCALAPPDATA", "APPDATA", "XDG_STATE_HOME", "XDG_CONFIG_HOME":
			t.Setenv(k, v)
		}
	}
	root := sixRootIn(h)
	ext := physicalTempDir(t)
	symlinkOrSkip(t, filepath.Join(ext, "hop"), filepath.Join(root, "browser-coding-agent-chrome"))
	symlinkOrSkip(t, filepath.Join(ext, "b"), filepath.Join(root, "browser-coding-agent-chrome-5720"))
	symlinkOrSkip(t, "a", filepath.Join(ext, "b"))
	symlinkOrSkip(t, "b", filepath.Join(ext, "a"))
	isFenced(t, ext)
	fencedSoon := func(t *testing.T, p string) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); !isFenced(t, p); {
			if time.Now().After(deadline) {
				t.Fatalf("%s is still shared", p)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	t.Run("a link made after the share started", func(t *testing.T) {
		makeSixTree(t, filepath.Join(ext, "later"), "")
		symlinkOrSkip(t, "later", filepath.Join(ext, "hop"))
		fencedSoon(t, filepath.Join(ext, "later", "Default", "Preferences"))
	})
	t.Run("a loop that was repaired", func(t *testing.T) {
		makeSixTree(t, filepath.Join(ext, "repaired"), "")
		if err := os.Remove(filepath.Join(ext, "a")); err != nil {
			t.Fatal(err)
		}
		symlinkOrSkip(t, "repaired", filepath.Join(ext, "a"))
		fencedSoon(t, filepath.Join(ext, "repaired", "Default", "Preferences"))
	})
	if isFenced(t, filepath.Join(ext, "elsewhere")) {
		t.Errorf("%s, next to six's linked profiles, is fenced", filepath.Join(ext, "elsewhere"))
	}
}

func TestSixLinkFenceKeepsWhatItLearnedWhenAScanFails(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a folder this user can't read")
	}
	h := newFakeHome(t)
	for k, v := range envMap(h.env) {
		switch k {
		case "HOME", "USERPROFILE", "LOCALAPPDATA", "APPDATA", "XDG_STATE_HOME", "XDG_CONFIG_HOME":
			t.Setenv(k, v)
		}
	}
	root := sixRootIn(h)
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	isFenced(t, root)
	ext := physicalTempDir(t)
	makeSixTree(t, filepath.Join(ext, "data"), "")
	symlinkOrSkip(t, filepath.Join(ext, "data"), filepath.Join(root, "browser-coding-agent-chrome"))
	prefs := filepath.Join(ext, "data", "Default", "Preferences")
	for deadline := time.Now().Add(5 * time.Second); !isFenced(t, prefs); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%s is still shared", prefs)
		}
	}
	if err := os.Chmod(root, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(root, 0o755) })
	for end := time.Now().Add(time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if !isFenced(t, prefs) {
			t.Fatalf("a scan that couldn't read six's profiles folder dropped %s from the fence", prefs)
		}
	}
}

func TestSixLinkFenceKeepsWhatItLearnedPastTheHopLimit(t *testing.T) {
	h := newFakeHome(t)
	for k, v := range envMap(h.env) {
		switch k {
		case "HOME", "USERPROFILE", "LOCALAPPDATA", "APPDATA", "XDG_STATE_HOME", "XDG_CONFIG_HOME":
			t.Setenv(k, v)
		}
	}
	root := sixRootIn(h)
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	isFenced(t, root)
	ext := physicalTempDir(t)
	makeSixTree(t, filepath.Join(ext, "six-data"), "")
	entry := filepath.Join(root, "browser-coding-agent-chrome")
	symlinkOrSkip(t, filepath.Join(ext, "six-data"), entry)
	prefs := filepath.Join(ext, "six-data", "Default", "Preferences")
	for deadline := time.Now().Add(5 * time.Second); !isFenced(t, prefs); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%s is still shared", prefs)
		}
	}
	const links = 400
	for i := 1; i <= links; i++ {
		next := "six-data"
		if i < links {
			next = fmt.Sprintf("l%d", i+1)
		}
		symlinkOrSkip(t, next, filepath.Join(ext, fmt.Sprintf("l%d", i)))
	}
	if err := os.Remove(entry); err != nil {
		t.Fatal(err)
	}
	symlinkOrSkip(t, filepath.Join(ext, "l1"), entry)
	for end := time.Now().Add(time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if !isFenced(t, prefs) {
			t.Fatalf("a chain longer than the hop limit dropped %s from the fence", prefs)
		}
	}
	if stop := filepath.Join(ext, "l40"); !isFenced(t, stop) {
		t.Errorf("%s, near where the scan stopped, is still shared", stop)
	}
}
