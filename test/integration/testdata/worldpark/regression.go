package cdp

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/ai-ecoverse/slicc-cli/internal/protect"
)

func worldGuard(t *testing.T) *guard {
	t.Helper()
	g := newGuard(protect.MustNew([]string{"http://127.0.0.1:7001"}), t.Logf)
	page := map[string]any{"targetId": "P", "type": "page", "url": "http://localhost:7002/nest", "attached": true}
	for _, ev := range []map[string]any{
		{"method": "Target.targetCreated", "params": map[string]any{"targetInfo": page}},
		{"method": "Target.attachedToTarget", "params": map[string]any{"sessionId": "S", "waitingForDebugger": false, "targetInfo": page}},
	} {
		g.fromBrowser(encode(ev))
	}
	g.mu.Lock()
	ready := make(chan struct{})
	close(ready)
	g.navTargets["P"] = &navTarget{target: "P", session: "S", ready: ready, done: true}
	g.mu.Unlock()
	return g
}

func worldCmd(id int64, frame string) *command {
	return &command{id: id, method: "Page.createIsolatedWorld", session: "S", params: map[string]any{"frameId": frame, "worldName": "w"}}
}

func treeReply(id int64, tree any) []byte {
	return encode(map[string]any{"id": id, "sessionId": "S", "result": map[string]any{"frameTree": tree}})
}

func fr(id, parent, url, origin string, kids ...any) map[string]any {
	f := map[string]any{"id": id, "url": url, "securityOrigin": origin}
	if parent != "" {
		f["parentId"] = parent
	}
	return map[string]any{"frame": f, "childFrames": kids}
}

var nestTree = fr("P", "", "http://localhost:7002/nest", "http://localhost:7002",
	fr("A", "P", "about:blank", "http://localhost:7002", fr("B", "A", "http://localhost:7002/inner", "http://localhost:7002")),
	fr("X", "P", "http://127.0.0.1:7001/x", "http://127.0.0.1:7001", fr("Y", "X", "about:blank", "http://127.0.0.1:7001")),
	map[string]any{"frame": map[string]any{"id": "E", "parentId": "P", "url": "chrome-error://chromewebdata/", "securityOrigin": "://", "unreachableUrl": "http://127.0.0.1:7001/blocked"}})

func probeID(t *testing.T, send [][]byte) int64 {
	t.Helper()
	for _, m := range send {
		var c struct {
			ID     int64  `json:"id"`
			Method string `json:"method"`
		}
		if json.Unmarshal(m, &c) == nil && c.Method == "Page.getFrameTree" {
			return c.ID
		}
	}
	t.Fatalf("no private Page.getFrameTree in %q", send)
	return 0
}

func forwarded(v pageVerdict) bool { return v.forward != nil && v.reply == nil && v.wait == nil }

func refusedWith(v pageVerdict) string {
	var m struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(v.reply, &m)
	return m.Error.Message
}

func reattachWorldPage(t *testing.T, g *guard) {
	t.Helper()
	page := map[string]any{"targetId": "P", "type": "page", "url": "http://localhost:7002/nest", "attached": true}
	g.fromBrowser(encode(map[string]any{"method": "Target.targetCreated", "params": map[string]any{"targetInfo": page}}))
	g.fromBrowser(encode(map[string]any{"method": "Target.attachedToTarget", "params": map[string]any{"sessionId": "S", "waitingForDebugger": false, "targetInfo": page}}))
	g.mu.Lock()
	ready := make(chan struct{})
	close(ready)
	g.navTargets["P"] = &navTarget{target: "P", session: "S", ready: ready, done: true}
	g.mu.Unlock()
}

func TestClientFrameTreeClassifiesPreexistingFrames(t *testing.T) {
	g := worldGuard(t)
	v := g.fromCommand(&command{id: 1, method: "Page.getFrameTree", session: "S"}, 1, true)
	if !forwarded(v) {
		t.Fatal("client tree call not forwarded")
	}
	g.fromBrowser(treeReply(1, nestTree))
	for i, f := range []string{"A", "B"} {
		if v := g.fromCommand(worldCmd(int64(20+i), f), int64(20+i), true); !forwarded(v) {
			t.Fatalf("world for ordinary pre-existing frame %s not forwarded at once: wait=%v reply=%s", f, v.wait != nil, v.reply)
		}
	}
	for i, f := range []string{"X", "Y", "E"} {
		v := g.fromCommand(worldCmd(int64(30+i), f), int64(30+i), true)
		if v.wait != nil || !strings.HasPrefix(refusedWith(v), "slicc: refused: ") {
			t.Fatalf("world for %s under a protected frame: wait=%v reply=%s", f, v.wait != nil, v.reply)
		}
	}
}

func fillAncestryDisputedCap(t *testing.T, g *guard, page string, session string, startID int64) {
	t.Helper()
	for round := 0; round < 3; round++ {
		kids := make([]any, 0, 2000)
		for i := 0; i < 2000; i++ {
			kids = append(kids, fr("R"+itoa(int64(round))+"F"+itoa(int64(i)), "WRONG", "http://localhost:7002/inner", "http://localhost:7002"))
		}
		tree := fr(page, "", "http://localhost:7002/nest", "http://localhost:7002", kids...)
		id := startID + int64(round)
		g.fromCommand(&command{id: id, method: "Page.getFrameTree", session: session}, id, true)
		g.fromBrowser(encode(map[string]any{"id": id, "sessionId": session, "result": map[string]any{"frameTree": tree}}))
	}
}

func attachWorldPage(t *testing.T, g *guard, id, session, url string) {
	t.Helper()
	page := map[string]any{"targetId": id, "type": "page", "url": url, "attached": true}
	g.fromBrowser(encode(map[string]any{"method": "Target.targetCreated", "params": map[string]any{"targetInfo": page}}))
	g.fromBrowser(encode(map[string]any{"method": "Target.attachedToTarget", "params": map[string]any{"sessionId": session, "waitingForDebugger": false, "targetInfo": page}}))
	g.mu.Lock()
	ready := make(chan struct{})
	close(ready)
	g.navTargets[id] = &navTarget{target: id, session: session, ready: ready, done: true}
	g.mu.Unlock()
}
