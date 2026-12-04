package fs

import (
	"os"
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

type fenceEntry struct {
	path  string
	fold  string
	depth int
}

type fenceSet struct {
	keys []fenceEntry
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
		keys    []fenceEntry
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
		if !scan.learned[k.path] {
			scan.learned[k.path] = true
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
				f.keys = append(f.keys, fenceEntry{path: k, fold: foldName(k), depth: depthOf(k)})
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
	if runtime.GOOS == "windows" {
		p = strings.ToLower(p)
	}
	return p
}

func foldName(p string) string {
	if runtime.GOOS != "darwin" {
		return p
	}
	ascii := true
	for i := 0; i < len(p) && ascii; i++ {
		ascii = p[i] < 0x80
	}
	if ascii {
		return strings.ToLower(p)
	}
	return decompose(cases.Fold().String(decompose(p)))
}

func decompose(s string) string {
	out := make([]rune, 0, len(s))
	for _, r := range s {
		for _, d := range norm.NFD.String(string(r)) {
			out = append(out, d)
			for i := len(out) - 1; i > 0; i-- {
				c := combining(out[i])
				if c == 0 || combining(out[i-1]) <= c {
					break
				}
				out[i], out[i-1] = out[i-1], out[i]
			}
		}
	}
	return string(out)
}

func combining(r rune) uint8 {
	return norm.NFD.PropertiesString(string(r)).CCC()
}

func depthOf(p string) int {
	return len(strings.Split(strings.TrimRight(p, string(filepath.Separator)), string(filepath.Separator)))
}

func leading(p string, n int) string {
	return strings.Join(strings.Split(p, string(filepath.Separator))[:n], string(filepath.Separator))
}

func under(p, root string) bool {
	if p == root {
		return true
	}
	prefix := root
	if !strings.HasSuffix(prefix, string(filepath.Separator)) {
		prefix += string(filepath.Separator)
	}
	return strings.HasPrefix(p, prefix)
}

func sameEntry(a, b string) bool {
	fa, err := os.Lstat(a)
	if err != nil {
		return true
	}
	fb, err := os.Lstat(b)
	if err != nil {
		return true
	}
	return os.SameFile(fa, fb)
}

func (f *fenceSet) covers(p string) bool {
	k := fenceKey(p)
	if k == "" {
		return false
	}
	folded := ""
	for _, fk := range f.keys {
		if under(k, fk.path) {
			return true
		}
		if runtime.GOOS != "darwin" {
			continue
		}
		if folded == "" {
			folded = foldName(k)
		}
		if under(folded, fk.fold) && sameEntry(leading(k, fk.depth), fk.path) {
			return true
		}
	}
	return false
}

func (f *fenceSet) guards(p string) bool {
	k := strings.TrimRight(fenceKey(p), string(filepath.Separator))
	folded := ""
	for _, fk := range f.keys {
		if strings.HasPrefix(fk.path, k+string(filepath.Separator)) {
			return true
		}
		if runtime.GOOS != "darwin" {
			continue
		}
		if folded == "" {
			folded = foldName(k)
		}
		if strings.HasPrefix(fk.fold, folded+string(filepath.Separator)) && sameEntry(k, leading(fk.path, depthOf(k))) {
			return true
		}
	}
	return false
}

func Fenced(root string) bool {
	return fenced().covers(root)
}
