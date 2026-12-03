package integration

import (
	"runtime"
	"testing"
)

func TestProtectEngineDifferential(t *testing.T) {
	target := protectOverlayRun{pkg: "./internal/protect", file: "internal/protect/differential_test.go", regress: "test/integration/testdata/protectengine/differential.go", run: "^TestGuardEngine"}
	if out, err := protectOverlay(t, target, nil, nil); err != nil {
		t.Fatalf("guard classification: %v\n%s", err, out)
	}
}

func TestProtectDarwinUsesInterpreter(t *testing.T) {
	run := protectOverlayRun{pkg: "./internal/protect", file: "internal/protect/platform_test.go", regress: "test/integration/testdata/protectengine/platform.go", run: "^TestGuardEngineDarwin$"}
	if runtime.GOOS != "darwin" {
		run.extra = map[string]string{"internal/protect/runtime_other.go": "internal/protect/runtime_darwin.go"}
	}
	if out, err := protectOverlay(t, run, nil, nil); err != nil {
		t.Fatalf("darwin guard runtime: %v\n%s", err, out)
	}
}

func TestProtectEngineErrorRefusesCommand(t *testing.T) {
	target := protectOverlayRun{pkg: "./internal/caps/cdp", file: "internal/caps/cdp/engine_error_test.go", regress: "test/integration/testdata/protectengine/command.go", run: "^TestGuardEngineError$"}
	mutant := map[string]string{"engine.NewChecked(engineConfig(o.extra))": "engine.NewChecked(func() engine.Config { cfg := engineConfig(o.extra); cfg.Catalog = \"{}\"; return cfg }())"}
	for _, r := range []protectOverlayRun{target, {pkg: "./internal/lease", file: "internal/lease/engine_config_test.go", regress: "test/integration/testdata/protectengine/broker.go", run: "^TestGuardConfigBeforeBrowser$"}} {
		if out, err := protectOverlay(t, r, mutant, nil); err != nil {
			t.Fatalf("%s startup configuration: %v\n%s", r.pkg, err, out)
		}
	}
	ready := protectOverlayRun{pkg: "./internal/caps/cdp", file: "internal/caps/cdp/ready_test.go", regress: "test/integration/testdata/protectengine/readiness.go", run: "^TestGuardReadyBeforeOpened$"}
	if out, err := protectOverlay(t, ready, map[string]string{"_, err := o.classifier().Info()": "err:=fmt.Errorf(\"unready classifier\")"}, nil); err != nil {
		t.Fatalf("stream readiness: %v\n%s", err, out)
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
