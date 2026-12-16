package integration

import "testing"

func TestCDPHistoryReadWaitsForTheWindowCommitInTheGuard(t *testing.T) {
	out, err := protectOverlay(t, protectOverlayRun{
		pkg: "./internal/caps/cdp", file: "internal/caps/cdp/history_settle_test.go", regress: "test/integration/testdata/recoverynav/historysettle.go",
		extra: map[string]string{
			"internal/caps/cdp/recovery_nav_edges_test.go": "test/integration/testdata/recoverynav/regression.go",
			"internal/caps/cdp/history_read_test.go":       "test/integration/testdata/recoverynav/historyread.go",
		},
		run: "^TestHistoryReadWaitsForTheWindowCommit$", race: true,
	}, nil, nil)
	if err != nil {
		t.Fatalf("history window hold: %v\n%s", err, out)
	}
}
