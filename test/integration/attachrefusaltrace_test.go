package integration

import (
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

type attachSighting struct {
	at     int64
	conn   int
	raw    bool
	what   string
	target string
}

type attachSightings struct {
	mu        sync.Mutex
	protected string
	sessions  map[string]string
	pending   map[string]string
	byTarget  map[string][]attachSighting
	dropped   int
}

func newAttachSightings(protected string) *attachSightings {
	return &attachSightings{protected: protected, sessions: map[string]string{}, pending: map[string]string{}, byTarget: map[string][]attachSighting{}}
}

func (s *attachSightings) class(raw string) string {
	u, err := url.Parse(raw)
	switch {
	case raw == "":
		return "empty"
	case err != nil:
		return "unparseable"
	case u.Scheme+"://"+u.Host == s.protected:
		return "protected"
	case u.Scheme == "http" || u.Scheme == "https":
		return "web"
	}
	return u.Scheme
}

func (s *attachSightings) record(conn int, raw, command bool, data []byte) {
	var m struct {
		ID      int64  `json:"id"`
		Method  string `json:"method"`
		Session string `json:"sessionId"`
		Params  struct {
			TargetID   string `json:"targetId"`
			SessionID  string `json:"sessionId"`
			URL        string `json:"url"`
			TargetInfo struct {
				ID  string `json:"targetId"`
				URL string `json:"url"`
			} `json:"targetInfo"`
		} `json:"params"`
		Result struct {
			SessionID string `json:"sessionId"`
		} `json:"result"`
		Error json.RawMessage `json:"error"`
	}
	if json.Unmarshal(data, &m) != nil {
		return
	}
	key := fmt.Sprintf("%d/%s/%d", conn, m.Session, m.ID)
	s.mu.Lock()
	defer s.mu.Unlock()
	var target, what string
	switch {
	case command:
		switch m.Method {
		case "Target.attachToTarget":
			target, what = m.Params.TargetID, "attach"
			s.pending[key] = target
		case "Target.closeTarget", "Target.detachFromTarget":
			target, what = m.Params.TargetID, strings.TrimPrefix(m.Method, "Target.")
			if target == "" {
				target = s.sessions[fmt.Sprintf("%d/%s", conn, m.Params.SessionID)]
			}
		case "Page.navigate":
			target, what = s.sessions[fmt.Sprintf("%d/%s", conn, m.Session)], "navigate>"+s.class(m.Params.URL)
		case "Runtime.evaluate", "Page.getFrameTree":
			target, what = s.sessions[fmt.Sprintf("%d/%s", conn, m.Session)], "read"
		}
	case m.Method == "":
		target = s.pending[key]
		delete(s.pending, key)
		if target == "" {
			return
		}
		what = "attached"
		if m.Error != nil {
			what = "attach-error"
		}
		if m.Result.SessionID != "" {
			s.sessions[fmt.Sprintf("%d/%s", conn, m.Result.SessionID)] = target
		}
	default:
		switch m.Method {
		case "Target.targetCreated", "Target.targetInfoChanged", "Target.attachedToTarget":
			target, what = m.Params.TargetInfo.ID, strings.TrimPrefix(m.Method, "Target.")+">"+s.class(m.Params.TargetInfo.URL)
			if m.Method == "Target.attachedToTarget" && m.Params.SessionID != "" {
				s.sessions[fmt.Sprintf("%d/%s", conn, m.Params.SessionID)] = target
			}
		case "Target.targetDestroyed", "Target.detachedFromTarget":
			target, what = m.Params.TargetID, strings.TrimPrefix(m.Method, "Target.")
		}
	}
	if target == "" || what == "" {
		return
	}
	now := time.Now().UnixMilli()
	list := s.byTarget[target]
	if last := len(list) - 1; what == "read" && last >= 0 && list[last].conn == conn && list[last].what == what {
		list[last].at = now
		return
	}
	if len(list) >= 160 {
		s.dropped++
		return
	}
	s.byTarget[target] = append(list, attachSighting{at: now, conn: conn, raw: raw, what: what, target: target})
}

func (s *attachSightings) lines() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for target, list := range s.byTarget {
		i := slices.IndexFunc(list, func(e attachSighting) bool { return e.raw && e.what == "navigate>data" })
		if i < 0 || stockID(target) == "" {
			continue
		}
		base := list[i].at
		parts := make([]string, 0, len(list))
		for _, e := range list {
			side := "slicc"
			if e.raw {
				side = "runner"
			}
			parts = append(parts, fmt.Sprintf("%s%d:%s@%+dms", side, e.conn, e.what, e.at-base))
		}
		out = append(out, fmt.Sprintf("%d %s: %s", base, target, strings.Join(parts, " ")))
	}
	slices.Sort(out)
	if s.dropped > 0 {
		out = append(out, fmt.Sprintf("dropped %d sightings", s.dropped))
	}
	return out
}

func logAttachRefusalSightings(t *testing.T, rows []guardRow, gates []*guardGate) {
	t.Helper()
	if !slices.ContainsFunc(rows, func(r guardRow) bool {
		return r.Guarded == "fail" && strings.Contains(string(r.Why), "client attach refused")
	}) {
		return
	}
	for i, g := range gates {
		if g.sightings == nil {
			continue
		}
		for _, line := range g.sightings.lines() {
			t.Logf("guard slot %d attach sightings %s", i, line)
		}
	}
}
