package fs

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"

	"github.com/ai-ecoverse/slicc-cli/internal/link"
)

const (
	chunk     = link.MaxPayload
	listBatch = 256
)

type readHead struct {
	Etag   string `json:"etag"`
	Size   int64  `json:"size"`
	Offset int64  `json:"offset"`
	Length int64  `json:"length"`
}

type pin struct {
	f     *os.File
	owned bool
	full  string
	long  string
	in    info
}

func (p pin) refused() error {
	if p.owned && (current().covers(p.full) || current().covers(p.long)) {
		return fail("EACCES", fencedMessage)
	}
	return nil
}

func (s *Server) pinned(m *Mount, h *handle) (pin, error) {
	s.ns.RLock()
	defer s.ns.RUnlock()
	gate.RLock()
	defer gate.RUnlock()
	if err := h.refused(); err != nil {
		return pin{}, err
	}
	p := pin{f: h.file}
	if h.file == nil {
		t, err := m.locate(h.path, h.nofollow)
		if err != nil {
			return pin{}, err
		}
		f, _, err := openTarget(t, openFlags{}, 0)
		if err != nil {
			return pin{}, err
		}
		p = pin{f: f, owned: true, full: t.path, long: longLeaf(t.path)}
	}
	in, err := fstatInfo(p.f)
	if err != nil {
		if p.owned {
			_ = p.f.Close()
		}
		return pin{}, err
	}
	p.in = in
	return p, nil
}

func (h *handle) matches(p pin, a args) bool {
	want, ok := a.str("ifMatch")
	return ok && want == p.in.etag() && identityOf(p.f, p.in) == h.identity
}

func (s *Server) read(st *link.Stream, m *Mount, a args) error {
	offset, err := a.offset("offset")
	if err != nil {
		return err
	}
	size, err := a.offset("size")
	if err != nil || size > MaxIO {
		return fail("EINVAL")
	}
	h, err := s.handleOf(st.Link(), m, a, false)
	if err != nil {
		return err
	}
	p, err := s.pinned(m, h)
	if err != nil {
		return err
	}
	if p.owned {
		defer func() { _ = p.f.Close() }()
	}
	f, in := p.f, p.in
	etag := in.etag()
	if h.file == nil && a.has("ifMatch") && !h.matches(p, a) {
		return fail("ESTALE")
	}
	end := min(offset+size, in.size)
	length := max(0, end-offset)
	if err := st.Accept(readHead{Etag: etag, Size: in.size, Offset: offset, Length: length}); err != nil {
		return err
	}
	buf := make([]byte, min(int64(chunk), max(length, 1)))
	for pos := offset; pos < end; {
		if err := refresh(); err != nil {
			return err
		}
		if err := h.refused(); err != nil {
			return err
		}
		if err := p.refused(); err != nil {
			return err
		}
		n, rerr := f.ReadAt(buf[:min(int64(len(buf)), end-pos)], pos)
		if n > 0 {
			if _, err := st.Write(buf[:n]); err != nil {
				return err
			}
			pos += int64(n)
		}
		if errors.Is(rerr, io.EOF) && pos < end {
			return fail("ESTALE")
		}
		if rerr != nil && !errors.Is(rerr, io.EOF) {
			return rerr
		}
	}
	return st.CloseWrite()
}

type pwriter struct {
	h     *handle
	pos   int64
	total int64
}

func (w *pwriter) Write(p []byte) (int, error) {
	if w.total+int64(len(p)) > MaxIO {
		return 0, fail("EINVAL")
	}
	if err := refresh(); err != nil {
		return 0, err
	}
	if err := w.h.refused(); err != nil {
		return 0, err
	}
	n, err := w.h.file.WriteAt(p, w.pos)
	w.pos += int64(n)
	w.total += int64(n)
	return n, err
}

func (s *Server) write(st *link.Stream, m *Mount, a args, readonly bool) error {
	if readonly {
		return fail("EROFS")
	}
	offset, err := a.offset("offset")
	if err != nil {
		return err
	}
	h, err := s.handleOf(st.Link(), m, a, false)
	if err != nil {
		return err
	}
	if h.file == nil {
		return fail("EBADF")
	}
	if err := h.refused(); err != nil {
		return err
	}
	if err := st.Accept(nil); err != nil {
		return err
	}
	if _, err := st.WriteTo(&pwriter{h: h, pos: offset}); err != nil {
		return err
	}
	return st.CloseWrite()
}

type entry struct {
	Name string `json:"name"`
	Attr Attr   `json:"attr"`
}

func (ls listing) batch(dir string) ([]byte, bool, error) {
	at("entries", dir)
	names, err := ls.d.Readdirnames(listBatch)
	done := errors.Is(err, io.EOF) || len(names) == 0
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, true, err
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	for _, name := range names {
		t := target{path: filepath.Join(dir, name)}
		if ls.nofollow {
			t.dir = ls.d
		}
		in, err := lstatInfo(t)
		if err != nil {
			continue
		}
		_ = enc.Encode(entry{Name: name, Attr: t.keyed(ls.keys, in)})
	}
	return buf.Bytes(), done, nil
}

type listing struct {
	d        *os.File
	dir      string
	lex      string
	keys     keys
	nofollow bool
}

func openListed(m *Mount, rel string, nofollow bool) (*os.File, target, error) {
	t, err := m.locate(rel, nofollow)
	if err != nil {
		return nil, target{}, err
	}
	defer t.close()
	own, err := lstatInfo(t)
	if err != nil {
		return nil, target{}, err
	}
	if t.nofollow && own.kind == KindSymlink {
		return nil, target{}, fail("ELOOP", isSymlink)
	}
	if own.kind != KindDirectory {
		return nil, target{}, fail("ENOTDIR")
	}
	at("leaf", t.path)
	d, err := openDir(t)
	return d, t, err
}

func checkedListed(m *Mount, rel string, a args, k keys) (*os.File, target, error) {
	want, err := m.wanted(a, "directory", staleDirectory, k)
	if err != nil {
		return nil, target{}, err
	}
	d, t, err := openListed(m, rel, true)
	if err != nil {
		if code, _ := Errno(err); code == "ENOENT" || code == "ENOTDIR" {
			err = fail("ESTALE", staleDirectory)
		}
		return nil, target{}, err
	}
	if err := checkDir(d, k, want, staleDirectory); err != nil {
		_ = d.Close()
		return nil, target{}, err
	}
	return d, t, nil
}

func (s *Server) openListing(m *Mount, a args, k keys) (listing, []byte, bool, error) {
	p, err := a.path()
	if err != nil {
		return listing{}, nil, true, err
	}
	s.ns.RLock()
	defer s.ns.RUnlock()
	gate.RLock()
	defer gate.RUnlock()
	var d *os.File
	var t target
	if a.has("directory") {
		d, t, err = checkedListed(m, p, a, k)
	} else {
		d, t, err = openListed(m, p, a.truthy("nofollow"))
	}
	if err != nil {
		return listing{}, nil, true, err
	}
	ls := listing{d: d, dir: t.path, lex: t.lex, keys: k, nofollow: t.nofollow}
	lines, done, err := ls.batch(t.path)
	if err != nil {
		_ = d.Close()
		return listing{}, nil, true, err
	}
	return ls, lines, done, nil
}

func (s *Server) nextListing(m *Mount, ls listing) ([]byte, bool, error) {
	d, dir := ls.d, ls.dir
	at("batch", dir)
	if err := refresh(); err != nil {
		return nil, true, err
	}
	s.ns.RLock()
	defer s.ns.RUnlock()
	rp, err := realpath(dir)
	if err != nil || !within(m.Root, rp) {
		return nil, true, fail("ESTALE", "the directory moved during the list")
	}
	if f := current(); f.covers(rp) || f.covers(longLeaf(rp)) || f.covers(ls.lex) {
		return nil, true, fail("EACCES", fencedMessage)
	}
	a, err1 := d.Stat()
	b, err2 := os.Stat(rp)
	if err1 != nil || err2 != nil || !os.SameFile(a, b) {
		return nil, true, fail("ESTALE", "the directory moved during the list")
	}
	return ls.batch(rp)
}

func (s *Server) list(st *link.Stream, m *Mount, a args) error {
	k, err := s.keys(st.Link(), m)
	if err != nil {
		return err
	}
	ls, lines, done, err := s.openListing(m, a, k)
	if err != nil {
		return err
	}
	defer func() { _ = ls.d.Close() }()
	if err := st.Accept(nil); err != nil {
		return err
	}
	for {
		if len(lines) > 0 {
			if _, err := st.Write(lines); err != nil {
				return err
			}
		}
		if done {
			return st.CloseWrite()
		}
		if lines, done, err = s.nextListing(m, ls); err != nil {
			return err
		}
	}
}
