package integration

import "testing"

func TestCDPConsoleChildFrames(t *testing.T) {
	suite := protectOverlayRun{pkg: "./internal/caps/cdp", file: "internal/caps/cdp/consolechildren_test.go", regress: "test/integration/testdata/recoverynav/consolechildren.go", extra: map[string]string{"internal/caps/cdp/console_test.go": "test/integration/testdata/recoverynav/console.go", "internal/caps/cdp/consoleorders_test.go": "test/integration/testdata/recoverynav/consoleorders.go", "internal/caps/cdp/rn_test.go": "test/integration/testdata/recoverynav/regression.go", "internal/caps/cdp/binding_test.go": "test/integration/testdata/recoverynav/binding.go"}, run: "^TestConsoleChildFrames$"}
	if out, err := protectOverlay(t, suite, nil, nil); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
