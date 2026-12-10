package integration

import (
	"context"
	"encoding/json"
	"os/exec"
	"strings"
	"testing"
	"time"
)

type fulfilledRow struct {
	Name      string `json:"name"`
	Routed    bool   `json:"routed"`
	Settled   string `json:"settled"`
	ErrorText string `json:"errorText"`
	MS        int64  `json:"ms"`
	Tag       string `json:"tag"`
	Harness   string `json:"harness"`
	Rejection string `json:"fulfilError"`
}

func measureFulfilledDocuments(t *testing.T) map[string]fulfilledRow {
	t.Helper()
	env := setupProtect(t)
	ordinary := strings.Replace(stockFixture(t).URL, "127.0.0.1", "localhost", 1)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	upstream := linkGuardUpstream(ctx, t, env)
	start := time.Now()
	out, err := exec.CommandContext(ctx, requireNode(t), "testdata/fulfilleddoc.mjs", upstream, env.b.endpoint, ordinary, env.seven).CombinedOutput()
	if err != nil {
		t.Fatalf("fulfilled documents: %v\n%s", err, out)
	}
	served := pageRequests.since(start)
	rows := map[string]fulfilledRow{}
	for _, line := range strings.Split(string(out), "\n") {
		if !strings.HasPrefix(line, "FULFILLED ") {
			continue
		}
		var r fulfilledRow
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "FULFILLED ")), &r); err != nil {
			t.Fatalf("bad row %q", line)
		}
		if r.Harness != "" || !r.Routed || r.Tag == "" {
			t.Fatalf("%s: incomplete: %+v", r.Name, r)
		}
		if strings.Contains(served, r.Tag+"-hop") {
			r.Settled += "+served"
		}
		rows[r.Name] = r
	}
	if len(rows) != 9 {
		t.Fatalf("want 9 rows, got %v\n%s", rows, out)
	}
	return rows
}

func TestCDPFulfilledDocumentsSettleProtectedRequests(t *testing.T) {
	rows := measureFulfilledDocuments(t)
	for _, name := range []string{"fulfilled", "fulfilled-all"} {
		r := rows[name]
		if r.Settled != "rejected" || !strings.HasPrefix(r.ErrorText, "net::ERR_BLOCKED_BY_CLIENT") || r.MS > 5000 {
			t.Errorf("%s: a protected request from a document the client fulfilled must be failed by the guard: %+v", name, r)
		}
	}
	for _, name := range []string{"continued", "continued-all"} {
		r := rows[name]
		if r.Settled != "resolved+served" {
			t.Errorf("%s: a protected request from a document the network served must continue untouched: %+v", name, r)
		}
	}
	for _, name := range []string{"live-only-fulfilled", "saturated-first", "saturated-last"} {
		r := rows[name]
		if r.Settled != "rejected" || !strings.HasPrefix(r.ErrorText, "net::ERR_BLOCKED_BY_CLIENT") || r.MS > 5000 {
			t.Errorf("%s: every live fulfilled document keeps its protected requests failed, also once the records are full: %+v", name, r)
		}
	}
	if r := rows["live-only-network"]; r.Settled != "resolved+served" {
		t.Errorf("records of documents that are gone must not count, so a network-served document keeps its protected requests continued: %+v", r)
	}
	if r := rows["fulfil-rejected"]; r.Rejection == "" || r.Settled != "resolved+served" {
		t.Errorf("a fulfil the browser rejects must leave no mark, so the document the network then serves keeps its protected requests continued: %+v", r)
	}
}

func TestCDPFulfilledDocumentsMutant(t *testing.T) {
	t.Setenv("SLICC_TEST_ATTACH_BINARY", buildSwitchesBinary(t, "internal/caps/cdp/recovery_switches.go", "test/integration/testdata/recovery/mutation_fulfilled_continued.go"))
	rows := measureFulfilledDocuments(t)
	for _, name := range []string{"fulfilled", "fulfilled-all"} {
		if r := rows[name]; strings.HasPrefix(r.ErrorText, "net::ERR_BLOCKED_BY_CLIENT") && r.Settled == "rejected" {
			t.Errorf("%s: without the rule the guard must not fail the request itself: %+v", name, r)
		}
	}
}
