package integration

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCDPCacheNamesPublication(t *testing.T) {
	suite := protectOverlayRun{pkg: "./internal/caps/cdp", file: "internal/caps/cdp/cache_names_test.go", regress: "test/integration/testdata/recoverynav/cachenames.go", extra: map[string]string{"internal/caps/cdp/recovery_nav_edges_test.go": "test/integration/testdata/recoverynav/regression.go"}, run: "^TestCacheNamesPublication$"}
	if out, err := protectOverlay(t, suite, nil, nil); err != nil {
		t.Fatalf("cache-name publication: %v\n%s", err, out)
	}
	for _, m := range []struct{ name, file, from, to, row string }{
		{"PublishRawArray", "internal/caps/cdp/cachenames.go", "Result: r.Result})}", "Result: append(r.Result[:0:0], m.Result...)})}", "cacheNames.origin-rejects-partition"},
		{"LosePartitionScope", "internal/protect/cachenames.go", "Params: f.Params, Page: f.Page", "Params: json.RawMessage(`{\"securityOrigin\":\"https://example.test\"}`), Page: f.Page", "cacheNames.exact-partition-and-origin"},
		{"IgnoreMixedWitness", "internal/protect/cachenames.go", " || requireMixed && !placed.Mixed", "", "contradictory-proof"},
		{"AdmitUnscopedCommand", "internal/protect/cachenames.go", "err != nil || verdict.Action != \"allow\" || verdict.ReplyFilter != filter", "err != nil && verdict.Action != \"allow\" && verdict.ReplyFilter != filter", "invalid-selector"},
		{"RebindScopeDuringRead", "internal/caps/cdp/cachenames.go", "!bytes.Equal(r.params, encode(c.params))", "false && !bytes.Equal(r.params, encode(c.params))", "rebound-during-read"},
		{"IgnoreRevision", "internal/caps/cdp/cachenames.go", " || g.cacheNamesStampLocked(m.SessionID) != call.stamp", "", "stale-child"},
	} {
		t.Run(m.name, func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join("../..", m.file))
			if err != nil {
				t.Fatal(err)
			}
			s := string(data)
			if n := strings.Count(s, m.from); n != 1 {
				t.Fatalf("%s: got %d mutation anchors", m.file, n)
			}
			run := suite
			run.run += "/^" + m.row + "$"
			out, err := protectOverlay(t, run, nil, map[string]string{m.file: strings.Replace(s, m.from, m.to, 1)})
			if err == nil || !strings.Contains(out, "--- FAIL: TestCacheNamesPublication/"+m.row+" ") {
				t.Fatalf("%s did not fail %s: %v\n%s", m.name, m.row, err, out)
			}
		})
	}
}
