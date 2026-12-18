package cdp

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/ai-ecoverse/slicc-cli/internal/protect"
)

const (
	ftSeven    = "https://seven.sliccy.ai"
	ftOrdinary = "https://ordinary.test"
	ftSecret   = "ftsecretchild"
)

func ftGuard(t *testing.T) *guard {
	t.Helper()
	o, err := protect.New([]string{ftSeven})
	if err != nil {
		t.Fatal(err)
	}
	g := newGuard(o, t.Logf)
	g.relaySession = "RELAY"
	g.targets["PAGE"] = &target{id: "PAGE", typ: "page", url: ftOrdinary + "/host", ctx: "default", document: "L1", documentRevision: 1}
	g.sessions["S"] = &session{id: "S", target: "PAGE", typ: "page"}
	g.navTargets["PAGE"] = &navTarget{target: "PAGE", session: "S", done: true, fetchArmed: true}
	return g
}

func ftEvent(g *guard, method string, params map[string]any) {
	raw, _ := json.Marshal(map[string]any{"method": method, "sessionId": "S", "params": params})
	g.fromBrowser(raw)
}

func ftContext(g *guard, id int64, frame, origin string) {
	ftEvent(g, "Runtime.executionContextCreated", map[string]any{"context": map[string]any{
		"id": id, "origin": origin, "name": "", "uniqueId": "U" + itoa(id),
		"auxData": map[string]any{"isDefault": true, "frameId": frame},
	}})
}

var ftLocks = []struct {
	name string
	lock func(*testing.T, *guard)
}{
	{"world", func(t *testing.T, g *guard) {
		ftContext(g, 7, "CHILD", ftSeven)
	}},
	{"navigated", func(t *testing.T, g *guard) {
		ftEvent(g, "Page.frameAttached", map[string]any{"frameId": "CHILD", "parentFrameId": "PAGE"})
		ftEvent(g, "Page.frameNavigated", map[string]any{"frame": map[string]any{"id": "CHILD", "parentId": "PAGE", "loaderId": "LC", "url": ftSeven + "/page?" + ftSecret, "securityOrigin": ftSeven}, "type": "Navigation"})
	}},
	{"mark", func(t *testing.T, g *guard) {
		ftEvent(g, "Page.frameAttached", map[string]any{"frameId": "CHILD", "parentFrameId": "PAGE"})
		g.mu.Lock()
		defer g.mu.Unlock()
		g.applyChildDocMarksLocked("S", &childDocStripState{origins: g.o, session: "S", hitProtected: true, markFrames: []string{"CHILD"}})
	}},
}

func ftLocked(t *testing.T, g *guard) {
	t.Helper()
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.frameLockLocked("PAGE", true) {
		t.Fatal("the fixture must lock the page's frame content")
	}
}

func ftTree(root string, children ...string) string {
	tree := `{"frame":{"id":"PAGE","loaderId":"L1","url":"` + root + `","securityOrigin":"` + strings.TrimSuffix(root, "/host") + `","mimeType":"text/html"}`
	if len(children) > 0 {
		tree += `,"childFrames":[` + strings.Join(children, ",") + `]`
	}
	return `{"frameTree":` + tree + `}}`
}

func ftChild(id, url, origin string, children ...string) string {
	node := `{"frame":{"id":"` + id + `","parentId":"PAGE","loaderId":"L` + id + `","url":"` + url + `","securityOrigin":"` + origin + `","mimeType":"text/html"}`
	if len(children) > 0 {
		node += `,"childFrames":[` + strings.Join(children, ",") + `]`
	}
	return node + `}`
}

func ftProtectedTree() string {
	grand := `{"frame":{"id":"GRAND","parentId":"CHILD","loaderId":"LG","url":"` + ftOrdinary + `/inner","securityOrigin":"` + ftOrdinary + `","mimeType":"text/html"}}`
	return ftTree(ftOrdinary+"/host", ftChild("CHILD", ftSeven+"/page?"+ftSecret, ftSeven, grand))
}

func ftAsk(g *guard, id int64, method string, params map[string]any) pageVerdict {
	if params == nil {
		params = map[string]any{}
	}
	c := &command{id: id, method: method, session: "S", params: params}
	return g.fromCommand(c, c.id, true)
}

func ftAnswer(t *testing.T, g *guard, id int64, result string) map[string]any {
	t.Helper()
	v := g.fromBrowser([]byte(`{"id":` + itoa(id) + `,"sessionId":"S","result":` + result + `}`))
	if v.forward == nil {
		t.Fatalf("the answer to %d was not forwarded", id)
	}
	out := g.scrub(v.forward)
	var m map[string]any
	if json.Unmarshal(out, &m) != nil {
		t.Fatalf("bad answer %s", out)
	}
	return m
}

func ftRefusal(id int64) string {
	return `{"error":{"code":-32000,"message":"slicc: refused: target is on seven's origin"},"id":` + itoa(id) + `,"sessionId":"S"}`
}

func TestFramedTreeAnswersTheMainFrame(t *testing.T) {
	for _, lk := range ftLocks {
		t.Run(lk.name, func(t *testing.T) {
			g := ftGuard(t)
			lk.lock(t, g)
			ftLocked(t, g)
			v := ftAsk(g, 20, "Page.getFrameTree", nil)
			if v.forward == nil {
				t.Fatalf("Page.getFrameTree on a page holding a protected frame must reach the browser: reply=%s", v.reply)
			}
			m := ftAnswer(t, g, 20, ftProtectedTree())
			if m["error"] != nil {
				t.Fatalf("the frame tree must be answered: %v", m)
			}
			res, _ := m["result"].(map[string]any)
			tree, _ := res["frameTree"].(map[string]any)
			frame, _ := tree["frame"].(map[string]any)
			if frame["id"] != "PAGE" || frame["loaderId"] != "L1" || frame["url"] != ftOrdinary+"/host" {
				t.Fatalf("the main frame must be answered as the browser reported it: %v", frame)
			}
			raw, _ := json.Marshal(m)
			for _, hidden := range []string{"CHILD", "GRAND", ftSecret, "seven.sliccy.ai", "childFrames"} {
				if strings.Contains(string(raw), hidden) {
					t.Fatalf("the answer shows %q from below the main frame: %s", hidden, raw)
				}
			}
		})
	}
	if !t.Failed() {
		t.Log("row framedtree-main-frame PASS")
	}
}

func TestFramedTreeKeepsContentLocked(t *testing.T) {
	for _, lk := range ftLocks {
		t.Run(lk.name, func(t *testing.T) {
			g := ftGuard(t)
			lk.lock(t, g)
			ftLocked(t, g)
			asks := []struct {
				method string
				params map[string]any
			}{
				{"Page.getResourceTree", nil},
				{"DOM.getDocument", nil},
				{"DOMSnapshot.captureSnapshot", nil},
				{"Page.getFrameTree", map[string]any{"frameId": "CHILD"}},
				{"Debugger.enable", nil},
			}
			for i, a := range asks {
				id := int64(30 + i)
				v := ftAsk(g, id, a.method, a.params)
				if v.forward != nil || v.reply == nil || !strings.Contains(string(v.reply), `"error"`) {
					t.Fatalf("%s %v must stay refused on a page holding a protected frame: reply=%s forward=%s", a.method, a.params, v.reply, v.forward)
				}
			}
		})
	}
	if !t.Failed() {
		t.Log("row framedtree-content-locked PASS")
	}
}

func TestFramedTreeRefusesAProtectedMainFrame(t *testing.T) {
	g := ftGuard(t)
	ftLocks[0].lock(t, g)
	ftLocked(t, g)
	if v := ftAsk(g, 40, "Page.getFrameTree", nil); v.forward == nil {
		t.Fatalf("Page.getFrameTree must reach the browser: reply=%s", v.reply)
	}
	m := ftAnswer(t, g, 40, ftTree(ftSeven+"/host"))
	if m["error"] == nil {
		t.Fatalf("a main frame on a protected origin must stay refused: %v", m)
	}
	if !t.Failed() {
		t.Log("row framedtree-protected-main-frame PASS")
	}
}

func TestFramedTreeRefusesALatchedMainFrame(t *testing.T) {
	g := ftGuard(t)
	ftLocks[1].lock(t, g)
	ftContext(g, 8, "PAGE", ftSeven)
	if v := ftAsk(g, 45, "Page.getFrameTree", nil); v.forward != nil || v.reply == nil {
		t.Fatalf("a page whose main frame ran protected content must keep refusing the frame tree: reply=%s forward=%s", v.reply, v.forward)
	}
	if !t.Failed() {
		t.Log("row framedtree-latched-main-frame PASS")
	}
}

func TestFramedTreeLeavesOrdinaryPagesWhole(t *testing.T) {
	g := ftGuard(t)
	if v := ftAsk(g, 50, "Page.getFrameTree", nil); v.forward == nil {
		t.Fatalf("Page.getFrameTree on an ordinary page must reach the browser: reply=%s", v.reply)
	}
	m := ftAnswer(t, g, 50, ftTree(ftOrdinary+"/host", ftChild("SIB", ftOrdinary+"/sib", ftOrdinary)))
	raw, _ := json.Marshal(m)
	if m["error"] != nil || !strings.Contains(string(raw), `"SIB"`) {
		t.Fatalf("an ordinary page's frame tree must keep its child frames: %s", raw)
	}
	if !t.Failed() {
		t.Log("row framedtree-ordinary-whole PASS")
	}
}

func TestFramedTreeOutOfProcessFrameUnchanged(t *testing.T) {
	g := ftGuard(t)
	g.mu.Lock()
	g.targets["IF"] = &target{id: "IF", typ: "iframe", url: ftSeven + "/page", ctx: "default", parentFrame: "PAGE", protected: true}
	oopif := g.iframeProtectedLocked("PAGE")
	g.mu.Unlock()
	if !oopif {
		t.Fatal("the fixture must protect the page through an out-of-process frame")
	}
	if v := ftAsk(g, 55, "Page.getFrameTree", nil); string(v.reply) != ftRefusal(55) {
		t.Fatalf("a page holding a protected out-of-process frame keeps refusing the frame tree: reply=%s forward=%s", v.reply, v.forward)
	}
	if !t.Failed() {
		t.Log("row framedtree-oopif-unchanged PASS")
	}
}

func TestFramedTreeLeaseReadsUnchanged(t *testing.T) {
	g := ftGuard(t)
	g.leaseFrameReads = true
	ftLocks[1].lock(t, g)
	if v := ftAsk(g, 60, "Page.getFrameTree", nil); string(v.reply) != ftRefusal(60) {
		t.Fatalf("local streams keep refusing the frame tree on a page holding a protected frame: reply=%s forward=%s", v.reply, v.forward)
	}
	if !t.Failed() {
		t.Log("row framedtree-lease-unchanged PASS")
	}
}
