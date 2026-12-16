package integration

import (
	"bytes"
	"testing"

	"github.com/ai-ecoverse/slicc-cli/test/integration/testdata/stage1"
)

func TestCDPPlacementFirstTree(t *testing.T) {
	t.Run("first-read-fresh", func(t *testing.T) {
		f := newPlFake(t)
		p := f.stream
		f.browser.SetChild("https://child.ordinary.test/doc")
		traced := len(f.browser.Trace())
		first := p.call("S", "Page.getFrameTree", map[string]any{})
		second := p.call("S", "Page.getFrameTree", map[string]any{})
		var own, client int
		for _, pk := range f.browser.Trace()[traced:] {
			if pk.Method == "Page.getFrameTree" && pk.Session == "S" {
				if pk.ID >= 1879048192 {
					own++
				} else {
					client++
				}
			}
		}
		frames := p.snapshot()
		t.Logf("ci-receipt first-tree first=%v second=%v guard-reads=%d client-reads=%d barriers=%v", first, second, own, client, plBarriersBetween(frames, first.seq, second.seq))
		if own != 1 || client != 2 {
			t.Fatalf("frame tree reads: guard %d, client %d", own, client)
		}
		if plChildFrames(t, first) != 1 {
			t.Fatalf("the first read lost its child frame: %s", first.data)
		}
		if first.status != plFresh || first.flags&plUnmodified == 0 || first.err {
			t.Fatalf("the first frame tree read on a new session %v", first)
		}
		if second.status != plFresh || second.gen != first.gen || len(plBarriersBetween(frames, first.seq, second.seq)) != 0 {
			t.Fatalf("the second read %v after %v", second, first)
		}
		if err := plStreamValid(p.nonce, frames); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("first-read-teaches", func(t *testing.T) {
		f := newPlFake(t)
		p := f.stream
		f.browser.Reply("Page.getFrameTree", func(pk stage1.Packet) any {
			tree := map[string]any{"frame": map[string]any{"id": "T", "url": "https://ordinary.test/doc", "securityOrigin": "https://ordinary.test", "loaderId": "generation"}}
			if pk.ID < 1879048192 {
				tree["childFrames"] = []any{map[string]any{"frame": map[string]any{"id": "C", "parentId": "T", "url": "https://child.ordinary.test/doc", "securityOrigin": "https://child.ordinary.test", "loaderId": "child-generation"}}}
			}
			return map[string]any{"frameTree": tree}
		})
		first := p.call("S", "Page.getFrameTree", map[string]any{})
		second := p.call("S", "Page.getFrameTree", map[string]any{})
		frames := p.snapshot()
		t.Logf("ci-receipt first-tree-teaches first=%v second=%v", first, second)
		if first.status == plFresh {
			t.Fatalf("a first read that taught the guard a child frame went out fresh: %v", first)
		}
		if second.status != plFresh || second.gen != first.gen {
			t.Fatalf("the second read %v after %v", second, first)
		}
		if err := plStreamValid(p.nonce, frames); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("first-read-protected-child", func(t *testing.T) {
		f := newPlFake(t)
		p := f.stream
		f.browser.SetChild("https://seven.placement.test/doc")
		first := p.call("S", "Page.getFrameTree", map[string]any{})
		t.Logf("ci-receipt first-tree-protected %v %s", first, plHeadOf(first.data))
		if first.status == plFresh && first.flags&plUnmodified != 0 && !first.err {
			t.Fatalf("a first read of a page with a protected child went out fresh and unmodified: %v", first)
		}
		if bytes.Contains(first.data, []byte("seven.placement.test/doc")) {
			t.Fatalf("the protected child's address reached the peer: %s", first.data)
		}
		if err := plStreamValid(p.nonce, p.snapshot()); err != nil {
			t.Fatal(err)
		}
	})
}
