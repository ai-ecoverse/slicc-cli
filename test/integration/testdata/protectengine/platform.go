package protect

import (
	"reflect"
	"testing"

	"github.com/ai-ecoverse/slicc-browsers/engine"
	"github.com/tetratelabs/wazero"
)

func TestGuardEngineDarwin(t *testing.T) {
	for _, extras := range [][]string{nil, {"https://extra.example"}} {
		cfg := engineConfig(extras)
		if !reflect.DeepEqual(cfg.RuntimeConfig, wazero.NewRuntimeConfigInterpreter()) {
			t.Fatalf("darwin runtime (extras %q) is not interpreter-only", extras)
		}
	}
	o := MustNew(nil)
	if o.classifier() == engine.Default() || o.classifier() != defaultClassifier() || o.classifier() != (*Origins)(nil).classifier() {
		t.Fatal("darwin must share the interpreter for guards without extras")
	}
}
