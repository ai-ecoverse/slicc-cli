package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

type slotTrace struct {
	slot   int
	b      *chromeProc
	mu     sync.Mutex
	pages  map[string]bool
	closes int
}

func traceToken(s string) string {
	if len(s) != 32 {
		return "-"
	}
	for _, c := range s {
		if !strings.ContainsRune("0123456789abcdefABCDEF", c) {
			return "-"
		}
	}
	return s
}
func (s *slotTrace) log(format string, args ...any) {
	fmt.Printf("SLOT at=%d slot=%d pid=%d "+format+"\n", append([]any{time.Now().UnixMilli(), s.slot, s.b.cmd.Process.Pid}, args...)...)
}
func (s *slotTrace) process() string {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", s.b.cmd.Process.Pid))
	if err != nil {
		return "proc-absent"
	}
	n := strings.LastIndex(string(b), ") ")
	if n < 0 {
		return "unknown"
	}
	f := strings.Fields(string(b[n+2:]))
	if len(f) < 50 {
		return "short-stat"
	}
	v, _ := strconv.Atoi(f[49])
	return fmt.Sprintf("state=%s exitStatus=%d signal=%d", f[0], v>>8, v&127)
}
func (s *slotTrace) wire(m gateCommand, raw bool) {
	switch m.Method {
	case "Browser.close", "Browser.crash", "Page.crash", "Page.close", "Target.closeTarget", "Target.disposeBrowserContext":
	default:
		return
	}
	var p struct{ TargetID, BrowserContextID string }
	_ = json.Unmarshal(m.Params, &p)
	s.mu.Lock()
	defer s.mu.Unlock()
	if m.Method == "Browser.close" {
		s.closes++
	}
	s.log("wire=%s raw=%t id=%s ctx=%s sid=%s pages=%d", m.Method, raw, traceToken(p.TargetID), traceToken(p.BrowserContextID), traceToken(m.Session), len(s.pages))
}
func (s *slotTrace) health(phase string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.log("health=%s %s pages=%d browserClose=%d", phase, s.process(), len(s.pages), s.closes)
}
func openSlotTrace(t *testing.T, b *chromeProc, slot int) *slotTrace {
	t.Helper()
	s := &slotTrace{slot: slot, b: b, pages: map[string]bool{}}
	sub := b.client.Subscribe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for e := range sub.Events() {
			if e.Method != "Target.targetCreated" && e.Method != "Target.targetDestroyed" && e.Method != "Target.targetCrashed" {
				continue
			}
			var p struct {
				TargetID   string
				TargetInfo struct{ TargetID, Type string }
			}
			_ = json.Unmarshal(e.Params, &p)
			s.mu.Lock()
			if p.TargetInfo.Type == "page" && e.Method == "Target.targetCreated" {
				s.pages[p.TargetInfo.TargetID] = true
				s.log("event=create-page id=%s pages=%d", traceToken(p.TargetInfo.TargetID), len(s.pages))
			} else if s.pages[p.TargetID] {
				if e.Method == "Target.targetDestroyed" {
					delete(s.pages, p.TargetID)
				}
				s.log("event=%s id=%s pages=%d", e.Method, traceToken(p.TargetID), len(s.pages))
			}
			s.mu.Unlock()
		}
		s.health("observer-end")
	}()
	t.Cleanup(func() { s.health("before-harness-kill"); sub.Close(); <-done })
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := b.client.Call(ctx, "", "Target.setDiscoverTargets", map[string]any{"discover": true, "filter": []any{map[string]any{"type": "page"}, map[string]any{"exclude": true}}}, nil); err != nil {
		t.Fatal(err)
	}
	return s
}
