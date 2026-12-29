package fs

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const (
	KindFile      = "file"
	KindDirectory = "directory"
	KindSymlink   = "symlink"
)

type info struct {
	kind    string
	regular bool
	size    int64
	mtimeNs int64
	atimeNs int64
	mode    uint32
	ino     uint64
	dev     uint64
}

type Attr struct {
	Kind  string  `json:"kind"`
	Size  int64   `json:"size"`
	Mtime float64 `json:"mtime"`
	Mode  uint32  `json:"mode"`
	Ino   uint64  `json:"ino"`
	Etag  string  `json:"etag"`

	DirectoryKey string `json:"directoryKey,omitempty"`
}

func (i info) etag() string {
	return `"` + strconv.FormatInt(i.size, 10) + "-" + strconv.FormatInt(i.mtimeNs, 10) + "-" + strconv.FormatUint(i.ino, 10) + `"`
}

func (i info) attr() Attr {
	return Attr{Kind: i.kind, Size: i.size, Mtime: float64(i.mtimeNs) / 1e6, Mode: i.mode & 0o7777, Ino: i.ino, Etag: i.etag()}
}

func (i info) key(scope string, birth int64) string {
	k := scope + "." + strconv.FormatUint(i.dev, 16) + "." + strconv.FormatUint(i.ino, 16)
	if birth != 0 {
		k += "." + strconv.FormatInt(birth, 16)
	}
	return k
}

type volume struct {
	id  string
	dev uint64
}

type keys struct {
	scope string
	volume
	listed map[uint64]bool
}

func (t target) keyed(k keys, i info) Attr {
	a := i.attr()
	if k.scope != "" && i.kind == KindDirectory {
		a.DirectoryKey = keyOf(t, k, i)
	}
	return a
}

const (
	staleParent    = "the parent directory changed since it was looked up"
	staleDirectory = "the directory changed since it was looked up"
)

func moved(err error) error {
	switch code, _ := Errno(err); code {
	case "ENOENT", "ENOTDIR", "ELOOP":
		return fail("ESTALE", staleParent)
	}
	return err
}

type target struct {
	path     string
	lex      string
	root     bool
	nofollow bool
	dir      *os.File
}

func (t target) close() {
	if t.dir != nil {
		_ = t.dir.Close()
	}
}

func segments(rel string) ([]string, error) {
	if strings.ContainsAny(rel, forbidden) {
		return nil, fail("EINVAL")
	}
	if strings.HasPrefix(rel, "/") {
		return nil, fail("EACCES", "absolute path")
	}
	var parts []string
	for _, p := range strings.Split(rel, "/") {
		switch p {
		case "", ".":
		case "..":
			return nil, fail("EACCES")
		default:
			parts = append(parts, p)
		}
	}
	return parts, nil
}

func within(root, p string) bool {
	if p == root {
		return true
	}
	prefix := root
	if !strings.HasSuffix(prefix, string(filepath.Separator)) {
		prefix += string(filepath.Separator)
	}
	return strings.HasPrefix(p, prefix)
}

func (m *Mount) resolve(rel string) (target, error) {
	parts, err := segments(rel)
	if err != nil {
		return target{}, err
	}
	if len(parts) == 0 {
		if current().covers(m.Root) {
			return target{}, fail("EACCES", fencedMessage)
		}
		return target{path: m.Root, lex: m.Root, root: true}, nil
	}
	lex := filepath.Join(append([]string{m.Root}, parts...)...)
	if current().covers(lex) {
		return target{}, fail("EACCES", fencedMessage)
	}
	parent := m.Root
	if len(parts) > 1 {
		if parent, err = realpath(filepath.Join(append([]string{m.Root}, parts[:len(parts)-1]...)...)); err != nil {
			return target{}, err
		}
		if !within(m.Root, parent) {
			return target{}, fail("EACCES")
		}
		if err := isDirectory(parent); err != nil {
			return target{}, err
		}
	}
	t := target{path: filepath.Join(parent, parts[len(parts)-1]), lex: lex}
	if f := current(); f.covers(t.path) || f.covers(longLeaf(t.path)) {
		return target{}, fail("EACCES", fencedMessage)
	}
	return t, nil
}

const noNoFollow = "this folder has no nofollow"

func (m *Mount) locate(rel string, nofollow bool) (target, error) {
	if !nofollow {
		return m.resolve(rel)
	}
	if !m.Capabilities.NoFollow {
		return target{}, fail("ENOTSUP", noNoFollow)
	}
	parts, err := segments(rel)
	if err != nil {
		return target{}, err
	}
	var dir *os.File
	if len(parts) > 0 {
		if current().covers(filepath.Join(append([]string{m.Root}, parts...)...)) {
			return target{}, fail("EACCES", fencedMessage)
		}
		if dir, err = openBelow(m.Root, parts[:len(parts)-1]); err != nil {
			return target{}, err
		}
	}
	t, err := m.resolve(rel)
	t.nofollow, t.dir = true, dir
	if err != nil {
		t.close()
		return target{}, err
	}
	at("locate", t.path)
	return t, nil
}

const noCheckedPaths = "this folder has no checkedPaths"

func (m *Mount) wanted(a args, field, stale string, k keys) (string, error) {
	if !m.Capabilities.CheckedPaths {
		return "", fail("ENOTSUP", noCheckedPaths)
	}
	if !a.truthy("nofollow") {
		return "", fail("EINVAL", field+" goes with nofollow")
	}
	want, ok := a.str(field)
	if !ok || k.id == "" {
		return "", fail("ESTALE", stale)
	}
	return want, nil
}

func (m *Mount) locateIn(rel string, a args, field string, k keys) (target, error) {
	if !a.has(field) {
		return m.locate(rel, a.truthy("nofollow"))
	}
	want, err := m.wanted(a, field, staleParent, k)
	if err != nil {
		return target{}, err
	}
	parts, err := segments(rel)
	if err != nil {
		return target{}, err
	}
	if len(parts) == 0 {
		return target{}, fail("EINVAL", "the shared folder has no parent")
	}
	return m.locateUnder(parts, k, want, true)
}

func guard(t target) error {
	if f := current(); f.guards(t.path) || f.guards(longLeaf(t.path)) {
		return fail("EACCES", fencedMessage)
	}
	return nil
}
