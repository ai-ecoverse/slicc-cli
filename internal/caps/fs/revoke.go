package fs

import (
	"sync"
)

const fencedReason = "EACCES: " + fencedMessage

var servers struct {
	sync.Mutex
	live map[*Server]bool
}

func enlist(s *Server) {
	servers.Lock()
	defer servers.Unlock()
	if servers.live == nil {
		servers.live = map[*Server]bool{}
	}
	servers.live[s] = true
}

func delist(s *Server) {
	servers.Lock()
	defer servers.Unlock()
	delete(servers.live, s)
}

func revokeAll(f *fenceSet) {
	servers.Lock()
	live := make([]*Server, 0, len(servers.live))
	for s := range servers.live {
		live = append(live, s)
	}
	servers.Unlock()
	for _, s := range live {
		s.revoke(f)
	}
}

func (s *Server) revoke(f *fenceSet) {
	s.mu.Lock()
	sessions := make([]*session, 0, len(s.sessions))
	for _, ss := range s.sessions {
		sessions = append(sessions, ss)
	}
	var watches []*watchStream
	for w := range s.watches {
		if w.fencedBy(f) {
			watches = append(watches, w)
		}
	}
	s.mu.Unlock()
	for _, ss := range sessions {
		ss.revoke(f)
	}
	for _, w := range watches {
		w.fail(fencedReason)
	}
}

func (ss *session) revoke(f *fenceSet) {
	ss.mu.Lock()
	all := make([]*handle, 0, len(ss.handles))
	for _, h := range ss.handles {
		all = append(all, h)
	}
	ss.mu.Unlock()
	for _, h := range all {
		if h.fencedBy(f) {
			h.shut()
		}
	}
}

func (h *handle) fencedBy(f *fenceSet) bool {
	return f.covers(h.full) || f.covers(h.long) || f.covers(h.lex)
}

func (h *handle) shut() {
	h.closing.Do(func() {
		if h.file != nil {
			_ = h.file.Close()
		}
	})
}

func (h *handle) refused() error {
	if h.fencedBy(current()) {
		h.shut()
		return fail("EACCES", fencedMessage)
	}
	return nil
}

func (w *watchStream) fencedBy(f *fenceSet) bool {
	for _, m := range w.mounts {
		if f.covers(m.Root) {
			return true
		}
	}
	return false
}
