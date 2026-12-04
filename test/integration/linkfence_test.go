package integration

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	hostfs "github.com/ai-ecoverse/slicc-cli/internal/caps/fs"
)

type lstatGate struct {
	mu      sync.Mutex
	path    string
	entered int
	release chan struct{}
}

func (g *lstatGate) lstat(name string) (os.FileInfo, error) {
	g.mu.Lock()
	hold := g.release != nil && name == g.path
	release := g.release
	if hold {
		g.entered++
	}
	g.mu.Unlock()
	if hold {
		<-release
	}
	return os.Lstat(name)
}

func (g *lstatGate) hang(p string) func() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.path, g.release = p, make(chan struct{})
	release := g.release
	var once sync.Once
	return func() {
		once.Do(func() {
			g.mu.Lock()
			g.release = nil
			g.mu.Unlock()
			close(release)
		})
	}
}

func (g *lstatGate) count() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.entered
}

func fencedWithin(t *testing.T, lf *hostfs.LinkFence, p string) (bool, time.Duration) {
	t.Helper()
	start := time.Now()
	got := make(chan bool, 1)
	go func() { got <- lf.Fenced(p) }()
	select {
	case v := <-got:
		return v, time.Since(start)
	case <-time.After(10 * time.Second):
		t.Fatalf("a lookup of %s waited 10 s on a link target that doesn't answer", p)
	}
	return false, 0
}

func TestSixLinkFenceDoesNotWaitOnAHungTarget(t *testing.T) {
	h := newFakeHome(t)
	root := sixRootIn(h)
	ext := physicalTempDir(t)
	nas := filepath.Join(ext, "nas")
	makeSixTree(t, filepath.Join(nas, "six"), "")
	symlinkOrSkip(t, filepath.Join(nas, "six"), filepath.Join(root, "browser-coding-agent-chrome"))
	gate := &lstatGate{}
	o := h.options()
	o.Lstat = gate.lstat
	lf := hostfs.NewLinkFence(o)
	prefs := filepath.Join(nas, "six", "Default", "Preferences")
	if got, _ := fencedWithin(t, lf, prefs); !got {
		t.Fatalf("%s isn't fenced", prefs)
	}
	release := gate.hang(nas)
	t.Cleanup(release)
	elsewhere := filepath.Join(ext, "elsewhere")
	fastest := time.Hour
	for range 6 {
		time.Sleep(300 * time.Millisecond)
		got, took := fencedWithin(t, lf, elsewhere)
		if got {
			t.Fatalf("%s is fenced", elsewhere)
		}
		fastest = min(fastest, took)
		if got, _ := fencedWithin(t, lf, prefs); !got {
			t.Fatalf("%s was dropped from the fence while its link target didn't answer", prefs)
		}
	}
	if n := gate.count(); n != 1 {
		t.Fatalf("the walk to the hung target was started %d times while it hadn't returned", n)
	}
	if fastest >= 200*time.Millisecond {
		t.Fatalf("every lookup waited at least %v on a walk that was already hung", fastest)
	}
	local := filepath.Join(ext, "local")
	makeSixTree(t, local, "")
	symlinkOrSkip(t, local, filepath.Join(root, "browser-coding-agent-chrome-5720"))
	time.Sleep(300 * time.Millisecond)
	if got, _ := fencedWithin(t, lf, filepath.Join(local, "Default", "Preferences")); !got {
		t.Fatalf("a link made while another target hung isn't fenced: %s", local)
	}
	release()
	later := filepath.Join(nas, "later")
	makeSixTree(t, later, "")
	symlinkOrSkip(t, later, filepath.Join(root, "browser-coding-agent-chrome-5721"))
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if got, _ := fencedWithin(t, lf, filepath.Join(later, "Default", "Preferences")); got {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s, linked after the target answered again, is still shared", later)
		}
	}
}
