package integration

import "testing"

func TestProtectEngineDifferential(t *testing.T) {
	target := protectOverlayRun{pkg: "./internal/protect", file: "internal/protect/differential_test.go", regress: "test/integration/testdata/protectengine/differential.go", run: "^TestGuardEngine"}
	if out, err := protectOverlay(t, target, nil, nil); err != nil {
		t.Fatalf("guard classification: %v\n%s", err, out)
	}
}

func TestProtectEngineErrorRefusesCommand(t *testing.T) {
	target := protectOverlayRun{pkg: "./internal/caps/cdp", file: "internal/caps/cdp/engine_error_test.go", regress: "test/integration/testdata/protectengine/command.go", run: "^TestGuardEngineError$"}
	mutant := map[string]string{"engine.Config{ExtraOrigins: o.extra}": "engine.Config{ExtraOrigins: o.extra, Catalog: \"{}\"}"}
	if out, err := protectOverlay(t, target, mutant, nil); err != nil {
		t.Fatalf("guard error: %v\n%s", err, out)
	}
}

func TestVersionDoesNotInstantiateGuardEngine(t *testing.T) {
	target := protectOverlayRun{pkg: "./cmd/slicc", file: "cmd/slicc/engine_lazy_test.go", regress: "test/integration/testdata/protectengine/version.go", run: "^TestGuardEngineLazy$"}
	signature := "func (o *Origins) classifier() *engine.Engine {"
	mutant := map[string]string{signature: signature + "\n\tif os.Getenv(\"SLICC_FIXTURE_WRITE\") == \"\" { panic(\"guard engine used\") }"}
	if out, err := protectOverlay(t, target, mutant, nil); err != nil {
		t.Fatalf("version: %v\n%s", err, out)
	}
}
