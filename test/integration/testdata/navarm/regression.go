package cdp

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/ai-ecoverse/slicc-cli/internal/protect"
)

const (
	naTarget  = "NA-TARGET"
	naSession = "S-NA"
	naNav     = "S-NAV"
	naAttach  = 70
	naPage    = "https://ordinary.test/page"
)

type naWire struct {
	t      *testing.T
	g      *guard
	client []string
	chrome []string
}

func naNew(t *testing.T) *naWire {
	t.Helper()
	o, err := protect.New([]string{"https://seven.sliccy.ai"})
	if err != nil {
		t.Fatal(err)
	}
	g := newGuard(o, nil)
	g.relaySession = "RELAY"
	return &naWire{t: t, g: g}
}

func (w *naWire) take(v browserVerdict) {
	if v.forward != nil {
		w.client = append(w.client, string(v.forward))
	}
	for _, raw := range v.page {
		w.client = append(w.client, string(raw))
	}
	for _, raw := range v.send {
		w.chrome = append(w.chrome, string(raw))
	}
}

func (w *naWire) browser(m map[string]any) {
	w.take(w.g.fromBrowser(encode(m)))
}

func (w *naWire) attach() {
	c, n, ok := parseCommand(encode(map[string]any{"id": naAttach, "method": "Target.attachToTarget", "params": map[string]any{"targetId": naTarget, "flatten": true}}))
	if !ok {
		w.t.Fatal("parse attach")
	}
	pv := w.g.fromCommand(c, n, ok)
	if pv.reply != nil || pv.forward == nil {
		w.t.Fatalf("attach not forwarded: reply=%s", pv.reply)
	}
	for _, raw := range pv.send {
		w.chrome = append(w.chrome, string(raw))
	}
}

func (w *naWire) sent(session, method string) int64 {
	w.t.Helper()
	for i := len(w.chrome) - 1; i >= 0; i-- {
		var m struct {
			ID        int64          `json:"id"`
			Method    string         `json:"method"`
			SessionID string         `json:"sessionId"`
			Params    map[string]any `json:"params"`
		}
		if json.Unmarshal([]byte(w.chrome[i]), &m) == nil && m.Method == method && m.SessionID == session {
			return m.ID
		}
	}
	w.t.Fatalf("the guard never sent %s on %q: %q", method, session, w.chrome)
	return 0
}

func (w *naWire) answer(id int64, session string, result map[string]any) {
	w.browser(map[string]any{"id": id, "sessionId": session, "result": result})
}

func (w *naWire) fail(id int64, session string) {
	w.browser(map[string]any{"id": id, "sessionId": session, "error": map[string]any{"code": -32000, "message": "No target with given id found"}})
}

func (w *naWire) attachAnswers() []string {
	var out []string
	for _, raw := range w.client {
		var m struct {
			ID        *int64 `json:"id"`
			SessionID string `json:"sessionId"`
		}
		if json.Unmarshal([]byte(raw), &m) == nil && m.ID != nil && *m.ID == naAttach && m.SessionID == "" {
			out = append(out, raw)
		}
	}
	return out
}

func (w *naWire) passConfirm() {
	info := map[string]any{"targetId": naTarget, "type": "page", "url": naPage, "browserContextId": "CTX"}
	w.browser(map[string]any{"sessionId": "RELAY", "method": "Target.targetCreated", "params": map[string]any{"targetInfo": info}})
	w.attach()
	w.browser(map[string]any{"method": "Target.attachedToTarget", "params": map[string]any{"sessionId": naSession, "waitingForDebugger": false, "targetInfo": info}})
	w.browser(map[string]any{"id": naAttach, "result": map[string]any{"sessionId": naSession}})
	w.answer(w.sent("RELAY", "Target.getTargetInfo"), "RELAY", map[string]any{"targetInfo": info})
}

func (w *naWire) mustUnanswered(when string) {
	w.t.Helper()
	if got := w.attachAnswers(); len(got) != 0 {
		w.t.Fatalf("%s: the client got its attach answer before the target's navigation guard could fail a protected document: %q", when, got)
	}
}

func (w *naWire) mustAnswered(want string) {
	w.t.Helper()
	got := w.attachAnswers()
	if len(got) != 1 || !strings.Contains(got[0], want) {
		w.t.Fatalf("want exactly one attach answer containing %s, got %q (client=%q)", want, got, w.client)
	}
}

func TestNavArmAttachReply(t *testing.T) {
	t.Run("answered-after-fetch-armed", func(t *testing.T) {
		w := naNew(t)
		w.passConfirm()
		w.mustUnanswered("confirmed")
		w.answer(w.sent("RELAY", "Target.attachToTarget"), "RELAY", map[string]any{"sessionId": naNav})
		w.mustUnanswered("guard attached")
		w.answer(w.sent(naNav, "Fetch.enable"), naNav, map[string]any{})
		w.mustAnswered(`"sessionId":"` + naSession + `"`)
	})
	t.Run("answered-when-guard-attach-fails", func(t *testing.T) {
		w := naNew(t)
		w.passConfirm()
		w.fail(w.sent("RELAY", "Target.attachToTarget"), "RELAY")
		w.mustAnswered(`"sessionId":"` + naSession + `"`)
	})
	t.Run("answered-when-guard-session-lost", func(t *testing.T) {
		w := naNew(t)
		w.passConfirm()
		w.answer(w.sent("RELAY", "Target.attachToTarget"), "RELAY", map[string]any{"sessionId": naNav})
		w.browser(map[string]any{"method": "Target.detachedFromTarget", "params": map[string]any{"sessionId": naNav, "targetId": naTarget}})
		w.mustAnswered(`"sessionId":"` + naSession + `"`)
	})
	t.Run("refused-when-client-detached-before-armed", func(t *testing.T) {
		w := naNew(t)
		w.passConfirm()
		w.answer(w.sent("RELAY", "Target.attachToTarget"), "RELAY", map[string]any{"sessionId": naNav})
		w.browser(map[string]any{"method": "Target.detachedFromTarget", "params": map[string]any{"sessionId": naSession, "targetId": naTarget}})
		w.answer(w.sent(naNav, "Fetch.enable"), naNav, map[string]any{})
		w.mustAnswered("slicc: refused: ")
	})
	t.Run("refused-when-cut-before-armed", func(t *testing.T) {
		w := naNew(t)
		w.passConfirm()
		w.answer(w.sent("RELAY", "Target.attachToTarget"), "RELAY", map[string]any{"sessionId": naNav})
		w.browser(map[string]any{"sessionId": naNav, "method": "Page.frameNavigated", "params": map[string]any{"frame": map[string]any{"id": naTarget, "loaderId": "L2", "url": "https://seven.sliccy.ai/retire", "securityOrigin": "https://seven.sliccy.ai"}, "type": "Navigation"}})
		w.answer(w.sent(naNav, "Fetch.enable"), naNav, map[string]any{})
		w.mustAnswered("slicc: refused: ")
	})
}
