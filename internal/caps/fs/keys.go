package fs

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
)

const maxKeys = 1024

type identity struct {
	m        *Mount
	dev, ino uint64
}

type heldDir struct {
	id   identity
	file *os.File
}

type keys struct {
	prefix string
	minted uint64
	pins   map[string]heldDir
	byID   map[identity]string
	order  []string
}

func newKeys() keys {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return keys{prefix: hex.EncodeToString(b), pins: map[string]heldDir{}, byID: map[identity]string{}}
}

func (k *keys) drop(m *Mount) {
	kept := k.order[:0]
	for _, key := range k.order {
		p := k.pins[key]
		if m != nil && p.id.m != m {
			kept = append(kept, key)
			continue
		}
		_ = p.file.Close()
		delete(k.pins, key)
		delete(k.byID, p.id)
	}
	k.order = kept
}

func (ss *session) key(m *Mount, p string, in info) string {
	if !checkedMkdirSupported || ss == nil || in.kind != KindDirectory {
		return ""
	}
	f, err := openSearch(p)
	if err != nil {
		return ""
	}
	got, err := fstatInfo(f)
	id := identity{m: m, dev: in.dev, ino: in.ino}
	if err != nil || got.kind != KindDirectory || got.dev != in.dev || got.ino != in.ino {
		_ = f.Close()
		return ""
	}
	ss.mu.Lock()
	defer ss.mu.Unlock()
	if key, ok := ss.keys.byID[id]; ok || ss.closed {
		_ = f.Close()
		return key
	}
	k := &ss.keys
	k.minted++
	key := k.prefix + "." + strconv.FormatUint(k.minted, 36)
	k.pins[key] = heldDir{id: id, file: f}
	k.byID[id] = key
	k.order = append(k.order, key)
	if len(k.order) > maxKeys {
		old := k.pins[k.order[0]]
		_ = old.file.Close()
		delete(k.pins, k.order[0])
		delete(k.byID, old.id)
		k.order = k.order[1:]
	}
	return key
}

func (ss *session) mkdirIn(m *Mount, p, want string) error {
	d, err := openSearch(filepath.Dir(p))
	if errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ENOTDIR) || errors.Is(err, syscall.ELOOP) {
		return fail("ESTALE", staleParent)
	}
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	got, err := fstatInfo(d)
	if err != nil {
		return err
	}
	ss.mu.Lock()
	defer ss.mu.Unlock()
	held, ok := ss.keys.pins[want]
	if !ok || got.kind != KindDirectory || held.id != (identity{m: m, dev: got.dev, ino: got.ino}) {
		return fail("ESTALE", staleParent)
	}
	return mkdirAt(d, filepath.Base(p))
}
