package integration

import "testing"

func TestCDPBindingInstall(t *testing.T) {
	suite := protectOverlayRun{
		pkg: "./internal/caps/cdp", file: "internal/caps/cdp/binding_install_test.go", regress: "test/integration/testdata/recoverynav/install.go",
		extra: map[string]string{
			"internal/caps/cdp/recovery_nav_edges_test.go":     "test/integration/testdata/recoverynav/regression.go",
			"internal/caps/cdp/binding_publication_test.go":    "test/integration/testdata/recoverynav/binding.go",
			"internal/caps/cdp/binding_install_orders_test.go": "test/integration/testdata/recoverynav/installorders.go",
		}, run: "^TestBindingInstall",
	}
	if out, err := protectOverlay(t, suite, nil, nil); err != nil {
		t.Fatalf("binding installs: %v\n%s", err, out)
	}
}
