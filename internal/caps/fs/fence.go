package fs

import (
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/browser"
	"github.com/ai-ecoverse/slicc-cli/internal/fence"
)

const fencedMessage = "slicc never shares this path"

type fenceSet struct {
	keys []string
}

var fixedFence = sync.OnceValue(func() *fenceSet { return newFence(fence.Paths()) })

const (
	linkedRefresh = 200 * time.Millisecond
	linkedWait    = 250 * time.Millisecond
)

type LinkFence struct {
	o     browser.Options
	fixed func() *fenceSet
	grown func(*fenceSet)

	mu      sync.Mutex
	set     *fenceSet
	at      time.Time
	learned map[string]bool
	keys    []string
	busy    chan struct{}
	walks   map[string]*walk
}

type walk struct {
	running bool
	used    bool
	last    []string
}

type pendingWalk struct {
	w     *walk
	done  chan struct{}
	fresh bool
}

func NewLinkFence(o browser.Options) *LinkFence {
	return &LinkFence{o: o, fixed: func() *fenceSet { return &fenceSet{} }, grown: func(*fenceSet) {}}
}

func (lf *LinkFence) Fenced(p string) bool {
	return lf.current().covers(p)
}

var linked = &LinkFence{fixed: fixedFence, grown: revokeAll}

func fenced() *fenceSet {
	return linked.current()
}

func (lf *LinkFence) current() *fenceSet {
	asked := time.Now()
	for {
		lf.mu.Lock()
		if lf.set != nil && asked.Sub(lf.at) < linkedRefresh {
			set := lf.set
			lf.mu.Unlock()
			return set
		}
		busy := lf.busy
		if busy == nil {
			busy = make(chan struct{})
			lf.busy = busy
			go lf.scan(time.Now(), busy)
		}
		lf.mu.Unlock()
		<-busy
	}
}

func (lf *LinkFence) scan(started time.Time, busy chan struct{}) {
	fixed := lf.fixed()
	found := lf.walkLinks(started.Add(linkedWait))
	lf.mu.Lock()
	if lf.learned == nil {
		lf.learned = map[string]bool{}
	}
	grown := false
	for _, k := range found {
		if !lf.learned[k] {
			lf.learned[k] = true
			lf.keys = append(lf.keys, k)
			grown = true
		}
	}
	if grown || lf.set == nil {
		lf.set = &fenceSet{keys: slices.Concat(fixed.keys, lf.keys)}
	}
	lf.at = started
	lf.busy = nil
	set := lf.set
	lf.mu.Unlock()
	close(busy)
	if grown {
		lf.grown(set)
	}
}

func (lf *LinkFence) walkLinks(deadline time.Time) []string {
	roots := browser.SixLinkRoots(lf.o)
	starts := slices.Clone(roots)
	if d := browser.SixLinkEnvDir(lf.o); d != "" {
		starts = append(starts, d)
	}
	lf.mu.Lock()
	if lf.walks == nil {
		lf.walks = map[string]*walk{}
	}
	for _, w := range lf.walks {
		w.used = false
	}
	lists := make([]pendingWalk, len(roots))
	for i, root := range roots {
		lists[i] = lf.startLocked("list\x00"+root, func() []string {
			entries, _ := browser.SixLinkEntries(lf.o, root)
			return entries
		})
	}
	lf.mu.Unlock()
	for _, entries := range lf.await(lists, deadline) {
		starts = append(starts, entries...)
	}
	lf.mu.Lock()
	chains := make([]pendingWalk, 0, len(starts))
	seen := map[string]bool{}
	for _, p := range starts {
		if !seen[p] {
			seen[p] = true
			chains = append(chains, lf.startLocked("walk\x00"+p, func() []string { return lf.chainKeys(p) }))
		}
	}
	lf.mu.Unlock()
	var keys []string
	for _, found := range lf.await(chains, deadline) {
		keys = append(keys, found...)
	}
	lf.mu.Lock()
	for k, w := range lf.walks {
		if !w.used && !w.running {
			delete(lf.walks, k)
		}
	}
	lf.mu.Unlock()
	return keys
}

func (lf *LinkFence) chainKeys(p string) []string {
	found, _ := browser.SixLinkChain(lf.o, p)
	var abs []string
	for _, q := range found {
		if q != "" && filepath.IsAbs(q) {
			abs = append(abs, filepath.Clean(q))
		}
	}
	return newFence(abs).keys
}

func (lf *LinkFence) startLocked(key string, fn func() []string) pendingWalk {
	w := lf.walks[key]
	if w == nil {
		w = &walk{}
		lf.walks[key] = w
	}
	w.used = true
	if w.running {
		return pendingWalk{w: w}
	}
	w.running = true
	done := make(chan struct{})
	go func() {
		out := fn()
		lf.mu.Lock()
		w.last, w.running = out, false
		lf.mu.Unlock()
		close(done)
	}()
	return pendingWalk{w: w, done: done, fresh: true}
}

func (lf *LinkFence) await(walks []pendingWalk, deadline time.Time) [][]string {
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	expired := false
	out := make([][]string, 0, len(walks))
	for _, pw := range walks {
		if pw.fresh && !expired {
			select {
			case <-pw.done:
			case <-timer.C:
				expired = true
			}
		}
		lf.mu.Lock()
		out = append(out, pw.w.last)
		lf.mu.Unlock()
	}
	return out
}

func newFence(paths []string) *fenceSet {
	f := &fenceSet{}
	seen := map[string]bool{}
	for _, p := range paths {
		for _, q := range []string{p, realOf(p)} {
			if k := fenceKey(q); k != "" && !seen[k] {
				seen[k] = true
				f.keys = append(f.keys, k)
			}
		}
	}
	return f
}

func realOf(p string) string {
	cur := filepath.Clean(p)
	var rest []string
	for {
		if r, err := realpath(cur); err == nil {
			if len(rest) == 0 {
				return r
			}
			return strings.TrimRight(r, string(filepath.Separator)) + string(filepath.Separator) + strings.Join(rest, string(filepath.Separator))
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return p
		}
		rest = append([]string{filepath.Base(cur)}, rest...)
		cur = parent
	}
}

func fenceKey(p string) string {
	if p == "" {
		return ""
	}
	if runtime.GOOS == "windows" {
		if rest, ok := strings.CutPrefix(p, `\\?\UNC\`); ok {
			p = `\\` + rest
		} else {
			p = strings.TrimPrefix(p, `\\?\`)
		}
	}
	p = filepath.Clean(p)
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		p = strings.ToLower(p)
	}
	return p
}

func (f *fenceSet) covers(p string) bool {
	k := fenceKey(p)
	for _, fk := range f.keys {
		if k == fk || strings.HasPrefix(k, fk+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

func (f *fenceSet) guards(p string) bool {
	k := strings.TrimRight(fenceKey(p), string(filepath.Separator)) + string(filepath.Separator)
	for _, fk := range f.keys {
		if strings.HasPrefix(fk, k) {
			return true
		}
	}
	return false
}

func Fenced(root string) bool {
	return fenced().covers(root)
}
