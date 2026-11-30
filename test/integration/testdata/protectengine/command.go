package cdp

import (
	"bytes"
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
	o := protect.MustNew([]string{"https://extra.example"})
	if v := probe(o); v.forward != nil || !bytes.Contains(v.reply, []byte("slicc: refused:")) {
		t.Fatalf("ordinary destination with broken engine: forwarded=%t reply=%s", v.forward != nil, v.reply)
	}
	if o.ExtensionFrame("chrome-extension://ext/frame") || !o.MaskExtensionFrame("chrome-extension://ext/frame") {
		t.Fatal("engine error granted a frame exemption or skipped masking")
	}
}
