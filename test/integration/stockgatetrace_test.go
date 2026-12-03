package integration

import (
	"encoding/json"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

var stockOpaqueID = regexp.MustCompile(`^[0-9A-Fa-f]{32}$`)

func stockID(id string) string {
	if stockOpaqueID.MatchString(id) {
		return id
	}
	return ""
}

type stockGateEntry struct {
	Seq      int    `json:"seq"`
	At       int64  `json:"at"`
	Conn     int    `json:"conn"`
	Raw      bool   `json:"rawObserver"`
	Phase    string `json:"phase"`
	Method   string `json:"method"`
	ID       int64  `json:"id,omitempty"`
	Session  string `json:"session,omitempty"`
	Target   string `json:"target,omitempty"`
	Child    string `json:"child,omitempty"`
	Kind     string `json:"kind,omitempty"`
	Loader   string `json:"loader,omitempty"`
	ErrorDoc bool   `json:"errorDocument,omitempty"`
	Waiting  bool   `json:"waiting,omitempty"`
	Enable   bool   `json:"auto,omitempty"`
	Error    bool   `json:"error,omitempty"`
	Held     bool   `json:"gateHeld,omitempty"`
}
type stockGateKey struct {
	conn    int
	session string
	id      int64
}
type stockGateTrace struct {
	mu      sync.Mutex
	entries []stockGateEntry
	pending map[stockGateKey]stockGateEntry
	dropped int
}

func newStockGateTrace() *stockGateTrace {
	return &stockGateTrace{pending: make(map[stockGateKey]stockGateEntry)}
}

type stockGateFrame struct{ ID, LoaderID, URL string }
type stockGateMessage struct {
	ID                int64
	Method, SessionID string
	Error             json.RawMessage
	Params            struct {
		TargetID, SessionID, FrameID, LoaderID string
		AutoAttach, WaitingForDebugger         bool
		Frame                                  stockGateFrame
		TargetInfo                             struct{ Type, TargetID string }
	}
	Result struct {
		SessionID, TargetID string
		FrameTree           struct{ Frame stockGateFrame }
	}
}

func stockGateMethod(m string, cmd bool) bool {
	if cmd {
		switch m {
		case "Target.attachToTarget", "Target.createTarget", "Target.setAutoAttach", "Target.setDiscoverTargets", "Target.detachFromTarget", "Page.navigate", "Page.getFrameTree", "Fetch.failRequest", "Runtime.runIfWaitingForDebugger":
			return true
		}
		return false
	}
	switch m {
	case "Target.targetCreated", "Target.targetInfoChanged", "Target.attachedToTarget", "Target.targetDestroyed", "Target.detachedFromTarget", "Page.frameNavigated", "Page.frameStartedNavigating", "Page.frameStoppedLoading":
		return true
	}
	return false
}
func (t *stockGateTrace) record(conn int, raw, command, held bool, data []byte) {
	var m stockGateMessage
	if json.Unmarshal(data, &m) != nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	k := stockGateKey{conn, m.SessionID, m.ID}
	e := stockGateEntry{Conn: conn, Raw: raw, Session: stockID(m.SessionID), Method: m.Method, ID: m.ID, Held: held}
	switch {
	case command:
		if !stockGateMethod(m.Method, true) {
			return
		}
		e.Phase = "request"
		e.Target = stockID(m.Params.TargetID)
		e.Child = stockID(m.Params.SessionID)
		e.Enable = m.Params.AutoAttach
	case m.ID != 0:
		call, ok := t.pending[k]
		if !ok {
			return
		}
		delete(t.pending, k)
		e.Method, e.Target, e.Phase, e.Child, e.Error = call.Method, call.Target, "reply", stockID(m.Result.SessionID), m.Error != nil
		if m.Result.TargetID != "" {
			e.Target = stockID(m.Result.TargetID)
		}
		e.frame(m.Result.FrameTree.Frame)
	default:
		if !stockGateMethod(m.Method, false) {
			return
		}
		e.Phase = "event"
		e.Target = stockID(m.Params.TargetID)
		if i := m.Params.TargetInfo; i.TargetID != "" {
			e.Target = stockID(i.TargetID)
			if i.Type == "page" || i.Type == "tab" {
				e.Kind = i.Type
			}
		}
		e.Child, e.Waiting = stockID(m.Params.SessionID), m.Params.WaitingForDebugger
		if m.Params.FrameID != "" {
			e.Target, e.Loader = stockID(m.Params.FrameID), stockID(m.Params.LoaderID)
		}
		e.frame(m.Params.Frame)
	}
	if len(t.entries) >= 1024 {
		t.dropped++
		return
	}
	e.Seq = len(t.entries) + 1
	e.At = time.Now().UnixMilli()
	t.entries = append(t.entries, e)
	if command {
		t.pending[k] = e
	}
}
func (e *stockGateEntry) frame(f stockGateFrame) {
	if f.ID == "" {
		return
	}
	e.Target, e.Loader, e.ErrorDoc = stockID(f.ID), stockID(f.LoaderID), f.URL == "chrome-error://chromewebdata/"
}
func (t *stockGateTrace) snapshot() any {
	t.mu.Lock()
	defer t.mu.Unlock()
	return struct {
		Entries []stockGateEntry `json:"entries"`
		Dropped int              `json:"dropped"`
	}{append([]stockGateEntry(nil), t.entries...), t.dropped}
}

var stockPhase = regexp.MustCompile(`^.*cdp: sealed-tab phase=(hold|hold-tab|release-tab|cut|hold-child|release-child) target=([a-fA-F0-9]{32}) tab=([a-fA-F0-9]{32}) sid=([a-fA-F0-9]{32}) at=([0-9]{13})$`)

func stockDecisions(log, target string) []map[string]string {
	var rows []map[string]string
	for line := range strings.SplitSeq(log, "\n") {
		if !strings.Contains(line, "cdp: sealed-tab phase=") {
			continue
		}
		m := stockPhase.FindStringSubmatch(line)
		if m != nil && m[2] == target && len(rows) < 128 {
			rows = append(rows, map[string]string{"phase": m[1], "target": m[2], "tab": m[3], "session": m[4], "at": m[5]})
		}
	}
	return rows
}

func addStockGateTrace(t *testing.T, r *guardRow, trace *stockGateTrace, log string) {
	t.Helper()
	if trace == nil {
		return
	}
	diag := map[string]any{}
	if len(r.Diagnostics) != 0 {
		if err := json.Unmarshal(r.Diagnostics, &diag); err != nil {
			t.Fatal(err)
		}
	}
	if diag == nil {
		diag = map[string]any{}
	}
	traceRow, _ := diag["stockAttach"].(map[string]any)
	id, _ := traceRow["target"].(string)
	diag["stockDecisions"] = stockDecisions(log, id)
	diag["stockWire"] = trace.snapshot()
	b, err := json.Marshal(diag)
	if err != nil {
		t.Fatal(err)
	}
	r.Diagnostics = b
}
