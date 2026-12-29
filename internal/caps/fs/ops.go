package fs

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/ai-ecoverse/slicc-cli/internal/link"
)

type Statfs struct {
	Bsize  int64  `json:"bsize"`
	Blocks uint64 `json:"blocks"`
	Bfree  uint64 `json:"bfree"`
	Bavail uint64 `json:"bavail"`
}

type openFlags struct {
	write     bool
	create    bool
	exclusive bool
	truncate  bool
}

type empty struct{}

type attrOnly struct {
	Attr Attr `json:"attr"`
}

func pathOp(m *Mount, op string, a args, k keys) (any, error) {
	switch op {
	case "stat", "mkdir", "rmdir", "unlink", "readlink", "setattr":
		if op == "setattr" && a.has("directory") && !m.Capabilities.CheckedChmod {
			return nil, fail("ENOTSUP", "this folder has no checkedChmod")
		}
		p, err := a.path()
		if err != nil {
			return nil, err
		}
		var t target
		if op == "mkdir" {
			t, err = m.locate(p, a.truthy("nofollow"))
		} else {
			t, err = m.locateIn(p, a, "parent", k)
		}
		if err != nil {
			return nil, err
		}
		defer t.close()
		if op == "rmdir" || op == "unlink" {
			if err := guard(t); err != nil {
				return nil, err
			}
		}
		return onePath(op, t, a, k)
	case "rename":
		return rename(m, a, k)
	case "symlink":
		return symlink(m, a, k)
	case "statfs":
		if current().covers(m.Root) {
			return nil, fail("EACCES", fencedMessage)
		}
		return statfsOf(m.Root)
	}
	return nil, fail("EINVAL", "unknown op")
}

func onePath(op string, t target, a args, k keys) (any, error) {
	switch op {
	case "stat":
		st, err := lstatInfo(t)
		if err != nil {
			return nil, err
		}
		return t.keyed(k, st), nil
	case "mkdir":
		return mkdir(t, a, k)
	case "rmdir":
		if t.root {
			return nil, fail("EBUSY")
		}
		return empty{}, removeDir(t)
	case "unlink":
		if t.root {
			return nil, fail("EBUSY")
		}
		st, err := lstatInfo(t)
		if err != nil {
			return nil, err
		}
		if st.kind == KindDirectory {
			return nil, fail("EISDIR")
		}
		return empty{}, removeFile(t, st)
	case "readlink":
		target, err := readLink(t)
		if err != nil {
			return nil, err
		}
		return struct {
			Target string `json:"target"`
		}{target}, nil
	}
	return empty{}, setattr(t, a, k)
}

const noCheckedMkdir = "this host can't bind a mkdir to its parent"

func mkdir(t target, a args, k keys) (any, error) {
	mode, hasMode, err := a.mode("mode")
	if err != nil {
		return nil, err
	}
	if !hasMode {
		mode = 0o777
	}
	if a.has("parent") {
		parent, err := checkedParent(t, a, k)
		if err != nil {
			return nil, err
		}
		if t.dir == nil {
			t.dir = parent
			defer t.close()
		}
	}
	if err := makeDir(t, mode); err != nil {
		return nil, err
	}
	st, _ := lstatInfo(t)
	if st.kind != KindDirectory {
		return empty{}, nil
	}
	return attrOnly{st.attr()}, nil
}

func checkedParent(t target, a args, k keys) (*os.File, error) {
	if k.scope == "" {
		return nil, fail("ENOTSUP", noCheckedMkdir)
	}
	want, ok := a.str("parent")
	if !ok {
		return nil, fail("ESTALE", staleParent)
	}
	if t.root {
		return nil, fail("EEXIST", systemMessages["EEXIST"])
	}
	if t.dir != nil {
		return t.dir, checkDir(t.dir, k, want, staleParent)
	}
	return openParent(filepath.Dir(t.path), k, want)
}

const noCheckedCreate = "this host can't bind a create to its parent"

func checkedCreate(m *Mount, rel string, a args, k keys, fl openFlags, mode uint32) (*os.File, info, target, error) {
	if k.scope == "" {
		return nil, info{}, target{}, fail("ENOTSUP", noCheckedCreate)
	}
	if !fl.exclusive {
		return nil, info{}, target{}, fail("EINVAL", "only an exclusive create takes a parent")
	}
	want, ok := a.str("parent")
	if !ok {
		return nil, info{}, target{}, fail("ESTALE", staleParent)
	}
	parts, err := segments(rel)
	if err != nil {
		return nil, info{}, target{}, err
	}
	if len(parts) == 0 {
		return nil, info{}, target{}, fail("EEXIST", systemMessages["EEXIST"])
	}
	t, err := m.locateUnder(parts, k, want, a.truthy("nofollow"))
	if err != nil {
		return nil, info{}, target{}, err
	}
	defer t.close()
	if t.nofollow {
		if leaf, err := lstatInfo(t); err == nil && leaf.kind == KindSymlink {
			return nil, info{}, target{}, fail("ELOOP", isSymlink)
		}
	}
	f, err := openNoFollow(t, fl, mode)
	if err != nil {
		return nil, info{}, target{}, err
	}
	st, err := fstatInfo(f)
	if err != nil {
		_ = f.Close()
		return nil, info{}, target{}, err
	}
	return f, st, t, nil
}

func (m *Mount) locateUnder(parts []string, k keys, want string, nofollow bool) (target, error) {
	rel := strings.Join(parts, "/")
	if nofollow {
		t, err := m.locate(rel, true)
		if err != nil {
			if code, _ := Errno(err); code == "ELOOP" {
				return target{}, err
			}
			return target{}, moved(err)
		}
		if err := checkDir(t.dir, k, want, staleParent); err != nil {
			t.close()
			return target{}, err
		}
		at("parent", t.path)
		return t, nil
	}
	up, err := m.resolve(strings.Join(parts[:len(parts)-1], "/"))
	if err != nil {
		return target{}, moved(err)
	}
	d, err := openParent(up.path, k, want)
	if err != nil {
		return target{}, err
	}
	t, err := m.resolve(rel)
	if err != nil {
		_ = d.Close()
		return target{}, moved(err)
	}
	t.dir = d
	return t, nil
}

func rename(m *Mount, a args, k keys) (any, error) {
	fromRel, err := a.required("from")
	if err != nil {
		return nil, err
	}
	from, err := m.locateIn(fromRel, a, "fromParent", k)
	if err != nil {
		return nil, err
	}
	defer from.close()
	toRel, err := a.required("to")
	if err != nil {
		return nil, err
	}
	to, err := m.locateIn(toRel, a, "toParent", k)
	if err != nil {
		return nil, err
	}
	defer to.close()
	if from.root || to.root {
		return nil, fail("EBUSY")
	}
	if err := guard(from); err != nil {
		return nil, err
	}
	if err := guard(to); err != nil {
		return nil, err
	}
	at("rename", from.path)
	if err := renamePath(from, to); err != nil {
		if errors.Is(err, syscall.EEXIST) || errors.Is(err, os.ErrExist) {
			return nil, fail("ENOTEMPTY")
		}
		return nil, err
	}
	return empty{}, nil
}

func symlink(m *Mount, a args, k keys) (any, error) {
	target, ok := a.str("target")
	if !ok || containsNUL(target) {
		return nil, fail("EINVAL")
	}
	p, err := a.path()
	if err != nil {
		return nil, err
	}
	t, err := m.locateIn(p, a, "parent", k)
	if err != nil {
		return nil, err
	}
	defer t.close()
	if err := guard(t); err != nil {
		return nil, err
	}
	return empty{}, makeSymlink(target, t)
}

func containsNUL(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] == 0 {
			return true
		}
	}
	return false
}

func mtimeNs(ms float64) int64 {
	sec := math.Floor(ms / 1000)
	return int64(sec)*1e9 + int64(math.Round((ms-sec*1000)*1e6))
}

func checkedChmod(t target, a args, k keys, mode uint32) error {
	if !a.has("mode") || a.has("size") || a.has("mtime") {
		return fail("EINVAL", "only a mode takes a directory")
	}
	want, ok := a.str("directory")
	if !ok {
		return fail("ESTALE", staleDirectory)
	}
	return changeDirMode(t, k, want, mode)
}

type change struct {
	mode    uint32
	size    int64
	mtimeNs int64
}

func (a args) change() (change, error) {
	mode, _, err := a.mode("mode")
	if err != nil {
		return change{}, err
	}
	mtime, mtimeOK := a.number("mtime")
	if a.has("mtime") && (!mtimeOK || math.IsInf(mtime, 0) || math.Abs(mtime) > 8.64e15) {
		return change{}, fail("EINVAL")
	}
	c := change{mode: mode, mtimeNs: mtimeNs(mtime)}
	if a.has("size") {
		c.size, err = a.offset("size")
	}
	return c, err
}

const noSetattrByHandle = "this folder has no setattrByHandle"

func (s *Server) setattrOpened(l *link.Link, m *Mount, a args) (any, error) {
	if !m.Capabilities.SetattrByHandle {
		return nil, fail("ENOTSUP", noSetattrByHandle)
	}
	if a.has("path") || a.has("parent") || a.has("directory") {
		return nil, fail("EINVAL", "an fh goes without path, parent and directory")
	}
	c, err := a.change()
	if err != nil {
		return nil, err
	}
	h, err := s.handleOf(l, m, a, false)
	if err != nil {
		return nil, err
	}
	if h.file == nil {
		return nil, fail("EBADF")
	}
	s.logf("fs setattr %s/%s", m.Name, h.path)
	gate.RLock()
	defer gate.RUnlock()
	if err := h.refused(); err != nil {
		return nil, err
	}
	if a.has("size") {
		if err := h.file.Truncate(c.size); err != nil {
			return nil, err
		}
	}
	if a.has("mode") {
		if err := changeOpenedMode(h.file, c.mode); err != nil {
			return nil, err
		}
	}
	if a.has("mtime") {
		if err := setOpenedMtime(h.file, c.mtimeNs); err != nil {
			return nil, err
		}
	}
	st, err := fstatInfo(h.file)
	if err != nil {
		return nil, err
	}
	return attrOnly{st.attr()}, nil
}

func setattr(t target, a args, k keys) error {
	c, err := a.change()
	if err != nil {
		return err
	}
	if a.has("directory") {
		return checkedChmod(t, a, k, c.mode)
	}
	st, err := lstatInfo(t)
	if err != nil {
		return err
	}
	if t.nofollow && st.kind == KindSymlink && (a.has("mode") || a.has("size")) {
		return fail("ELOOP", isSymlink)
	}
	at("leaf", t.path)
	if a.has("size") {
		if err := resize(t, st, c.size); err != nil {
			return err
		}
	}
	if a.has("mode") {
		if st.kind == KindSymlink {
			return fail("EINVAL", "cannot chmod a symlink")
		}
		if err := changeMode(t, c.mode); err != nil {
			return err
		}
	}
	if a.has("mtime") {
		return setMtime(t, st, c.mtimeNs)
	}
	return nil
}

func resize(t target, st info, size int64) error {
	if st.kind == KindDirectory {
		return fail("EISDIR")
	}
	if !st.regular {
		return fail("EINVAL", "not a regular file")
	}
	f, err := openNoFollow(t, openFlags{write: true}, 0)
	if err != nil {
		return err
	}
	err = f.Truncate(size)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

const isSymlink = "is a symlink"

func openTarget(t target, fl openFlags, mode uint32) (*os.File, info, error) {
	defer t.close()
	if leaf, err := lstatInfo(t); err == nil {
		switch leaf.kind {
		case KindSymlink:
			return nil, info{}, fail("ELOOP", isSymlink)
		case KindDirectory:
			if fl.create && fl.exclusive {
				return nil, info{}, fail("EEXIST", systemMessages["EEXIST"])
			}
			return nil, info{}, fail("EISDIR")
		}
	}
	at("leaf", t.path)
	f, err := openNoFollow(t, fl, mode)
	if err != nil {
		return nil, info{}, err
	}
	st, err := fstatInfo(f)
	switch {
	case err != nil:
	case st.kind == KindDirectory:
		err = fail("EISDIR")
	case !st.regular:
		err = fail("EINVAL", "not a regular file")
	}
	if err != nil {
		_ = f.Close()
		return nil, info{}, err
	}
	return f, st, nil
}

type opened struct {
	FH      uint64 `json:"fh"`
	Attr    Attr   `json:"attr"`
	Created bool   `json:"created,omitempty"`
}

func (s *Server) open(l *link.Link, m *Mount, a args, writing bool) (any, error) {
	mode, hasMode, err := a.mode("mode")
	if err != nil {
		return nil, err
	}
	if !hasMode {
		mode = 0o666
	}
	p, err := a.path()
	if err != nil {
		return nil, err
	}
	create := a.truthy("create")
	fl := openFlags{write: writing, create: create, exclusive: create && a.truthy("exclusive"), truncate: a.truthy("truncate")}
	if writing {
		s.ns.Lock()
		defer s.ns.Unlock()
	} else {
		s.ns.RLock()
		defer s.ns.RUnlock()
	}
	gate.RLock()
	defer gate.RUnlock()
	var f *os.File
	var st info
	var t target
	nofollow := a.truthy("nofollow")
	var k keys
	if a.has("parent") {
		if k, err = s.keys(l, m); err != nil {
			return nil, err
		}
	}
	if a.has("parent") && (create || !m.Capabilities.CheckedPaths) {
		f, st, t, err = checkedCreate(m, p, a, k, fl, mode)
	} else if t, err = m.locateIn(p, a, "parent", k); err == nil {
		f, st, err = openTarget(t, fl, mode)
	}
	if err != nil {
		return nil, err
	}
	identity := ""
	if !writing {
		identity = identityOf(f, st)
		_ = f.Close()
		f = nil
	}
	at("open", t.path)
	ss, err := s.session(l)
	var fh uint64
	if err == nil {
		fh, err = ss.add(&handle{m: m, path: p, full: t.path, lex: t.lex, long: longLeaf(t.path), nofollow: nofollow, identity: identity, file: f})
	}
	if err != nil {
		if f != nil {
			_ = f.Close()
		}
		return nil, err
	}
	if writing {
		s.logf("fs open %s/%s", m.Name, p)
	}
	return opened{FH: fh, Attr: st.attr(), Created: fl.exclusive}, nil
}

func (s *Server) forget(st *link.Stream, a args) error {
	m, err := s.mount(a)
	if err != nil {
		return err
	}
	h, err := s.handleOf(st.Link(), m, a, true)
	if err != nil {
		return err
	}
	h.shut()
	if err := st.Accept(empty{}); err != nil {
		return err
	}
	return st.CloseWrite()
}

func (s *Server) release(l *link.Link, m *Mount, a args) (any, error) {
	h, err := s.handleOf(l, m, a, true)
	if err != nil {
		return nil, err
	}
	defer h.shut()
	gate.RLock()
	defer gate.RUnlock()
	if h.file == nil || h.fencedBy(current()) {
		return empty{}, nil
	}
	st, err := fstatInfo(h.file)
	if err != nil {
		return nil, err
	}
	return attrOnly{st.attr()}, nil
}
