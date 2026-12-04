package fs

import (
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/fence"
	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

const fencedMessage = "slicc never shares this path"

type fenceSet struct {
	keys []string
}

var fixedFence = sync.OnceValue(func() *fenceSet { return newFence(fence.Paths()) })

const linkedRefresh = 200 * time.Millisecond

var (
	gate      sync.RWMutex
	published atomic.Pointer[fenceSet]
	scan      struct {
		sync.Mutex
		at      time.Time
		learned map[string]bool
		keys    []string
	}
)

func refresh() {
	scan.Lock()
	defer scan.Unlock()
	first := published.Load() == nil
	if !first && time.Since(scan.at) < linkedRefresh {
		return
	}
	at("scan", "")
	found, _ := fence.Linked()
	if scan.learned == nil {
		scan.learned = map[string]bool{}
	}
	grown := false
	for _, k := range newFence(found).keys {
		if !scan.learned[k] {
			scan.learned[k] = true
			scan.keys = append(scan.keys, k)
			grown = true
		}
	}
	if grown || first {
		set := &fenceSet{keys: slices.Concat(fixedFence().keys, scan.keys)}
		at("publishing", "")
		gate.Lock()
		published.Store(set)
		gate.Unlock()
		if grown {
			revokeAll(set)
		}
	}
	scan.at = time.Now()
}

func current() *fenceSet {
	if f := published.Load(); f != nil {
		return f
	}
	return fixedFence()
}

func fenced() *fenceSet {
	refresh()
	return current()
}

func Published(p string) bool {
	return current().covers(p)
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
	switch runtime.GOOS {
	case "darwin":
		p = norm.NFD.String(cases.Fold().String(norm.NFD.String(p)))
	case "windows":
		p = strings.ToLower(p)
	}
	return p
}

func (f *fenceSet) covers(p string) bool {
	k := fenceKey(p)
	for _, fk := range f.keys {
		prefix := fk
		if !strings.HasSuffix(prefix, string(filepath.Separator)) {
			prefix += string(filepath.Separator)
		}
		if k == fk || strings.HasPrefix(k, prefix) {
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
