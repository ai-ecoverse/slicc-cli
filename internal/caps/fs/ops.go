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

func pathOp(m *Mount, op string, a args, scope string) (any, error) {
	switch op {
	case "stat", "mkdir", "rmdir", "unlink", "readlink", "setattr":
		p, err := a.path()
		if err != nil {
			return nil, err
		}
		t, err := m.resolve(p)
		if err != nil {
			return nil, err
		}
		if op == "rmdir" || op == "unlink" {
			if err := guard(t); err != nil {
				return nil, err
			}
		}
		return onePath(op, t, a, scope)
	case "rename":
		return rename(m, a)
	case "symlink":
		return symlink(m, a)
	case "statfs":
		if current().covers(m.Root) {
			return nil, fail("EACCES", fencedMessage)
		}
		return statfsOf(m.Root)
	}
	return nil, fail("EINVAL", "unknown op")
}

func onePath(op string, t target, a args, scope string) (any, error) {
	switch op {
	case "stat":
		st, err := lstatInfo(t.path)
		if err != nil {
			return nil, err
		}
		return st.keyed(scope, t.path), nil
	case "mkdir":
		return mkdir(t, a, scope)
	case "rmdir":
		if t.root {
			return nil, fail("EBUSY")
		}
		return empty{}, removeDir(t.path)
	case "unlink":
		if t.root {
			return nil, fail("EBUSY")
		}
		st, err := lstatInfo(t.path)
		if err != nil {
			return nil, err
		}
		if st.kind == KindDirectory {
			return nil, fail("EISDIR")
		}
		return empty{}, removeFile(t.path, st)
	case "readlink":
		target, err := os.Readlink(t.path)
		if err != nil {
			return nil, err
		}
		return struct {
			Target string `json:"target"`
		}{target}, nil
	}
	return empty{}, setattr(t.path, a)
}

const noCheckedMkdir = "this host can't bind a mkdir to its parent"

func mkdir(t target, a args, scope string) (any, error) {
	mode, hasMode, err := a.mode("mode")
	if err != nil {
		return nil, err
	}
	if !hasMode {
		mode = 0o777
	}
	var st info
	if a.has("parent") {
		st, err = checkedMkdir(t, a, scope, mode)
	} else if err = makeDir(t.path, mode); err == nil {
		st, _ = lstatInfo(t.path)
	}
	if err != nil {
		return nil, err
	}
	if st.kind != KindDirectory {
		return empty{}, nil
	}
	return attrOnly{st.attr()}, nil
}

func checkedMkdir(t target, a args, scope string, mode uint32) (info, error) {
	if scope == "" {
		return info{}, fail("ENOTSUP", noCheckedMkdir)
	}
	want, ok := a.str("parent")
	if !ok {
		return info{}, fail("ESTALE", staleParent)
	}
	if t.root {
		return info{}, fail("EEXIST", systemMessages["EEXIST"])
	}
	return makeDirIn(filepath.Dir(t.path), filepath.Base(t.path), scope, want, mode)
}

const noCheckedCreate = "this host can't bind a create to its parent"

func checkedCreate(m *Mount, rel string, a args, scope string, fl openFlags, mode uint32) (*os.File, info, target, error) {
	if scope == "" {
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
	up, err := m.resolve(strings.Join(parts[:len(parts)-1], "/"))
	if err != nil {
		return nil, info{}, target{}, moved(err)
	}
	d, err := openParent(up.path, scope, want)
	if err != nil {
		return nil, info{}, target{}, err
	}
	defer func() { _ = d.Close() }()
	t, err := m.resolve(rel)
	if err != nil {
		return nil, info{}, target{}, moved(err)
	}
	f, err := openIn(d, filepath.Base(t.path), fl, mode)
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

func rename(m *Mount, a args) (any, error) {
	fromRel, err := a.required("from")
	if err != nil {
		return nil, err
	}
	from, err := m.resolve(fromRel)
	if err != nil {
		return nil, err
	}
	toRel, err := a.required("to")
	if err != nil {
		return nil, err
	}
	to, err := m.resolve(toRel)
	if err != nil {
		return nil, err
	}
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
	if err := renamePath(from.path, to.path); err != nil {
		if errors.Is(err, syscall.EEXIST) || errors.Is(err, os.ErrExist) {
			return nil, fail("ENOTEMPTY")
		}
		return nil, err
	}
	return empty{}, nil
}

func symlink(m *Mount, a args) (any, error) {
	target, ok := a.str("target")
	if !ok || containsNUL(target) {
		return nil, fail("EINVAL")
	}
	p, err := a.path()
	if err != nil {
		return nil, err
	}
	t, err := m.resolve(p)
	if err != nil {
		return nil, err
	}
	if err := guard(t); err != nil {
		return nil, err
	}
	return empty{}, makeSymlink(target, t.path)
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

func setattr(p string, a args) error {
	mode, hasMode, err := a.mode("mode")
	if err != nil {
		return err
	}
	mtime, mtimeOK := a.number("mtime")
	if a.has("mtime") && (!mtimeOK || math.IsInf(mtime, 0) || math.Abs(mtime) > 8.64e15) {
		return fail("EINVAL")
	}
	var size int64
	if a.has("size") {
		if size, err = a.offset("size"); err != nil {
			return err
		}
	}
	st, err := lstatInfo(p)
	if err != nil {
		return err
	}
	if a.has("size") {
		if err := resize(p, st, size); err != nil {
			return err
		}
	}
	if hasMode {
		if st.kind == KindSymlink {
			return fail("EINVAL", "cannot chmod a symlink")
		}
		if err := changeMode(p, mode); err != nil {
			return err
		}
	}
	if a.has("mtime") {
		return setMtime(p, st, mtimeNs(mtime))
	}
	return nil
}

func resize(p string, st info, size int64) error {
	if st.kind == KindDirectory {
		return fail("EISDIR")
	}
	if !st.regular {
		return fail("EINVAL", "not a regular file")
	}
	f, err := openNoFollow(p, openFlags{write: true}, 0)
	if err != nil {
		return err
	}
	err = f.Truncate(size)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

func openTarget(m *Mount, rel string, fl openFlags, mode uint32) (*os.File, info, target, error) {
	t, err := m.resolve(rel)
	if err != nil {
		return nil, info{}, target{}, err
	}
	if leaf, err := lstatInfo(t.path); err == nil {
		switch leaf.kind {
		case KindSymlink:
			return nil, info{}, target{}, fail("ELOOP", "is a symlink")
		case KindDirectory:
			if fl.create && fl.exclusive {
				return nil, info{}, target{}, fail("EEXIST", systemMessages["EEXIST"])
			}
			return nil, info{}, target{}, fail("EISDIR")
		}
	}
	f, err := openNoFollow(t.path, fl, mode)
	if err != nil {
		return nil, info{}, target{}, err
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
		return nil, info{}, target{}, err
	}
	return f, st, t, nil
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
	if a.has("parent") {
		var scope string
		if scope, err = s.scope(l, m); err == nil {
			f, st, t, err = checkedCreate(m, p, a, scope, fl, mode)
		}
	} else {
		f, st, t, err = openTarget(m, p, fl, mode)
	}
	if err != nil {
		return nil, err
	}
	if !writing {
		_ = f.Close()
		f = nil
	}
	at("open", t.path)
	ss, err := s.session(l)
	var fh uint64
	if err == nil {
		fh, err = ss.add(&handle{m: m, path: p, full: t.path, lex: t.lex, long: longLeaf(t.path), file: f})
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
