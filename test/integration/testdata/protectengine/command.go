package cdp

import (
	"testing"

	"github.com/ai-ecoverse/slicc-cli/internal/protect"
)

func TestGuardEngineError(t *testing.T) {
	cmd := []byte(`{"id":17,"method":"Target.createTarget","params":{"url":"https://ordinary.example/"}}`)
	probe := func(o *protect.Origins) pageVerdict {
		g := newGuard(o, t.Logf)
		return g.fromCommand(parseCommand(cmd))
	}
	if v := probe(nil); v.forward == nil || v.reply != nil {
		t.Fatalf("ordinary control did not forward: %+v", v)
	}
	r := NewRegistry(t.Logf)
	if err := r.Protect([]string{"https://extra.example"}); err == nil || r.protected != nil {
		t.Fatalf("invalid engine accepted at configuration: %v", err)
	}
	o := r.origins()
	if v := probe(o); v.forward == nil {
		t.Fatal("rejected config replaced prior guard")
	}
	o = protect.MustNew(nil)
	if _, err := protect.New([]string{"https://extra.example"}); err == nil {
		t.Fatal("broken configuration did not return an error")
	}
	if !o.MaskExtensionFrame("chrome-extension://ext/frame") {
		t.Fatal("failed configuration opened extension frames")
	}
	g := newGuard(o, t.Logf)
	g.noteExtensionFrameURLLocked("page", "child", "chrome-extension://ext/frame")
	if reason := g.extensionGateReasonLocked(&command{method: "Page.startScreencast"}, "page"); reason != protect.PresentReason() {
		t.Fatalf("extensionframe.go: extensionFrameURLLocked lost the present-method refusal after an engine error: %q", reason)
	}
}
