package integration

import (
	"bytes"
	"context"
	"debug/buildinfo"
	"encoding/json"
	"os"
	"os/exec"
	"reflect"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ai-ecoverse/mcpcat/annotations"
	"github.com/ai-ecoverse/slicc-cli/internal/cdp"
	"github.com/ai-ecoverse/slicc-cli/internal/framebuster"
)

const annotationFrames = `((frames) => {
	window.fbBatches = [];
	addEventListener('message', (event) => {
		if (!event.data || event.data.type !== 'slicc-framebuster:batch') return;
		const frame = [...document.querySelectorAll('iframe')].find((f) => f.contentWindow === event.source);
		const plain = (v) => v === null || ['string', 'number', 'boolean'].includes(typeof v) ||
			(Array.isArray(v) ? v.every(plain) : Object.getPrototypeOf(v) === Object.prototype && Object.values(v).every(plain));
		fbBatches.push({ origin: event.origin, frame: frame ? frame.dataset.tag : '', plain: plain(event.data), data: event.data });
	});
	for (const f of frames) {
		const el = document.createElement('iframe');
		el.dataset.tag = f.tag;
		if (f.mark) el.setAttribute('data-slicc-framebuster', '');
		el.style.cssText = 'position:fixed;border:0;left:' + f.left + 'px;top:0;width:640px;height:480px';
		el.src = f.src;
		document.body.appendChild(el);
	}
	return true;
})`

type annotationFrame struct {
	t  *testing.T
	s  *cdp.Session
	id string
}

func (f annotationFrame) eval(expr string, out any) {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := f.s.Evaluate(ctx, expr, cdp.EvaluateOptions{ReturnByValue: true}, out); err != nil {
		f.t.Fatalf("evaluate %s in frame %s: %v", expr, f.id, err)
	}
}

func (f annotationFrame) until(what, expr string) {
	f.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		var ok bool
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := f.s.Evaluate(ctx, expr, cdp.EvaluateOptions{ReturnByValue: true}, &ok)
		cancel()
		if err == nil && ok {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	f.t.Fatalf("frame %s: %s never held (%s)", f.id, what, expr)
}

type domNode struct {
	NodeID     int       `json:"nodeId"`
	NodeName   string    `json:"nodeName"`
	NodeValue  string    `json:"nodeValue"`
	Children   []domNode `json:"children"`
	ShadowRoot []domNode `json:"shadowRoots"`
}

func (n domNode) text() string {
	var b strings.Builder
	var walk func(domNode)
	walk = func(n domNode) {
		if n.NodeName == "#text" {
			b.WriteString(n.NodeValue)
		}
		for _, c := range n.Children {
			walk(c)
		}
	}
	walk(n)
	return strings.TrimSpace(b.String())
}

func (f annotationFrame) button(label string) (int, bool) {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var doc struct {
		Root domNode `json:"root"`
	}
	if err := f.s.Call(ctx, "DOM.getDocument", map[string]any{"depth": -1, "pierce": true}, &doc); err != nil {
		f.t.Fatal(err)
	}
	id := 0
	var walk func(domNode)
	walk = func(n domNode) {
		if id == 0 && n.NodeName == "BUTTON" && n.text() == label {
			id = n.NodeID
		}
		for _, c := range n.Children {
			walk(c)
		}
		for _, c := range n.ShadowRoot {
			walk(c)
		}
	}
	walk(doc.Root)
	return id, id != 0
}

func (f annotationFrame) press(label string) {
	f.t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if id, ok := f.button(label); ok {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			var node struct {
				Object struct {
					ObjectID string `json:"objectId"`
				} `json:"object"`
			}
			if err := f.s.Call(ctx, "DOM.resolveNode", map[string]any{"nodeId": id}, &node); err != nil {
				f.t.Fatal(err)
			}
			if err := f.s.Call(ctx, "Runtime.callFunctionOn", map[string]any{"objectId": node.Object.ObjectID, "functionDeclaration": "function () { this.click(); }"}, nil); err != nil {
				f.t.Fatal(err)
			}
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	f.t.Fatalf("frame %s: no %q button in the annotation editor", f.id, label)
}

func TestFramebusterShipsTheMcpcatAnnotationBundleItExpects(t *testing.T) {
	info, err := buildinfo.ReadFile(binary)
	if err != nil {
		t.Fatal(err)
	}
	list := exec.Command("go", "list", "-m", "-f", "{{.Version}}", "github.com/ai-ecoverse/mcpcat")
	list.Dir = "../.."
	out, err := list.Output()
	if err != nil {
		t.Fatal(err)
	}
	want := strings.TrimSpace(string(out))
	var shipped *debug.Module
	for _, m := range info.Deps {
		if m.Path == "github.com/ai-ecoverse/mcpcat" {
			shipped = m
		}
	}
	if shipped == nil || shipped.Version != want || shipped.Replace != nil {
		t.Fatalf("slicc ships mcpcat %+v, go.mod requires %s", shipped, want)
	}
	b := annotations.Bundled()
	var raw annotations.Bundle
	dec := json.NewDecoder(bytes.NewReader(annotations.JSON()))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&raw); err != nil {
		t.Fatalf("mcpcat %s annotations.json: %v", want, err)
	}
	if !reflect.DeepEqual(raw, b) {
		t.Fatalf("mcpcat %s: Bundled() is not its annotations.json", want)
	}
	if b.AnnotationsVersion != 1 || b.Bytes <= 0 || len(b.Keys) == 0 || !slices.Contains(b.Keys, "id") {
		t.Fatalf("mcpcat %s bundles annotations v%d (%d bytes, keys %v), the framebuster speaks v1", want, b.AnnotationsVersion, b.Bytes, b.Keys)
	}
	keys, _ := json.Marshal(b.Keys)
	api, editor := framebuster.AnnotationScripts("slicc-annotations-test")
	for _, part := range []struct{ script, fn string }{{api, b.API}, {editor, b.Editor}, {editor, b.Accept}, {editor, string(keys)}, {editor, "ANNOTATION_BYTES = " + strconv.Itoa(b.Bytes) + ";"}} {
		if strings.TrimSpace(part.fn) == "" || !strings.Contains(part.script, part.fn) {
			t.Fatalf("an annotation script lacks mcpcat %s's %.80q", want, part.fn)
		}
	}
	for _, s := range []string{api, editor} {
		if strings.Contains(s, "/*") || !strings.Contains(s, `"slicc-annotations-test"`) || !strings.Contains(s, "window.parent !== window.top") {
			t.Fatalf("an annotation script lacks its gate or channel, or keeps a comment:\n%.300s", s)
		}
	}
}

func TestFramebusterGivesAMarkedFrameMcpcatsAnnotationEditor(t *testing.T) {
	if findChrome() == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("CI Chrome required")
		}
		t.Skip(harnessChromeNotice)
	}
	fixture, _ := framebusterFixture(t)
	port := fixture.URL[strings.LastIndexByte(fixture.URL, ':')+1:]
	seven := "http://seven.protected.test:" + port
	framed := "http://frame.other.test:" + port
	b := launchBrowserOn(t, 0, "--site-per-process", "--disable-features=LocalNetworkAccessChecks", "--unsafely-treat-insecure-origin-as-secure="+seven, "--host-resolver-rules=MAP *.test 127.0.0.1")
	host := b.openPage(t, seven+"/seven")
	env := &linkEnv{t: t, b: b, origin: seven, p: host}
	env.a = startAttach(t, "--cdp", b.endpoint, "--origin", seven, "--name", "framebuster-annotations")
	env.waitUp("")
	var ok bool
	host.eval(annotationFrames+"("+jsArgs([]map[string]any{
		{"tag": "an-marked", "src": framed + "/nestsame?tag=an-marked", "mark": true, "left": 0},
		{"tag": "an-plain", "src": framed + "/plain?tag=an-plain", "left": 700},
	})+")", &ok)
	fb := framebusterBrowser{t: t, b: b}
	marked := fb.eventually("an-marked", "loaded")
	plain := fb.eventually("an-plain", "loaded")
	frame := func(id string) annotationFrame {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		s, err := b.client.Attach(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Detach(context.Background()) })
		return annotationFrame{t: t, s: s, id: id}
	}
	m := frame(marked)
	m.until("the page API", "typeof document.oai?.annotation?.request === 'function'")
	failNode := func() {
		if t.Failed() {
			t.Fatalf("node:\n%s", env.a.stderr.String())
		}
	}

	t.Run("an-unmarked-frame-gets-nothing", func(t *testing.T) {
		var kind string
		annotationFrame{t: t, s: frame(plain).s, id: plain}.eval("typeof document.oai", &kind)
		if kind != "undefined" {
			t.Fatalf("an unmarked frame has document.oai (%s)", kind)
		}
	})

	t.Run("a-frame-inside-the-framed-page-gets-nothing", func(t *testing.T) {
		m.until("the inner frame to load", "frames[0]?.document?.getElementById('t')?.textContent === 'an-marked-inner'")
		var kind string
		m.eval("typeof frames[0].document.oai", &kind)
		if kind != "undefined" {
			t.Fatalf("a frame inside the framebuster frame has document.oai (%s)", kind)
		}
	})

	t.Run("a-sent-batch-reaches-the-parent-as-plain-json", func(t *testing.T) {
		m.eval("(document.oai.annotation.request(document.getElementById('t'), { initialComment: 'Make it bigger' }), true)", &ok)
		m.press("Save")
		m.press("Send 1 to agent")
		var batches []struct {
			Origin string `json:"origin"`
			Frame  string `json:"frame"`
			Plain  bool   `json:"plain"`
			Data   struct {
				Type        string `json:"type"`
				V           int    `json:"v"`
				Annotations []struct {
					Kind    string `json:"kind"`
					URL     string `json:"url"`
					Comment string `json:"comment"`
					Target  struct {
						Tag  string `json:"tag"`
						Text string `json:"text"`
					} `json:"target"`
				} `json:"annotations"`
			} `json:"data"`
		}
		deadline := time.Now().Add(15 * time.Second)
		for time.Now().Before(deadline) && len(batches) == 0 {
			host.eval("fbBatches", &batches)
			time.Sleep(100 * time.Millisecond)
		}
		if len(batches) != 1 {
			t.Fatalf("batches at the parent: %+v, want 1", batches)
		}
		got := batches[0]
		if got.Origin != framed || got.Frame != "an-marked" || !got.Plain || got.Data.Type != framebuster.BatchType || got.Data.V != 1 || len(got.Data.Annotations) != 1 {
			t.Fatalf("batch %+v", got)
		}
		a := got.Data.Annotations[0]
		if a.Kind != "element" || a.Comment != "Make it bigger" || a.Target.Tag != "p" || !strings.HasPrefix(a.Target.Text, "an-marked") || !strings.HasSuffix(a.URL, "tag=an-marked") {
			t.Fatalf("annotation %+v", a)
		}
	})
	failNode()

	t.Run("a-later-document-in-the-frame-gets-the-editor-too", func(t *testing.T) {
		m.eval("(location.href = '/ancestors?tag=an-next', true)", &ok)
		next := fb.eventually("an-next", "loaded")
		n := frame(next)
		n.until("the page API after a navigation", "typeof document.oai?.annotation?.request === 'function'")
	})
	failNode()
}
