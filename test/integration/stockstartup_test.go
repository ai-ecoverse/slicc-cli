package integration

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

type stockStartupResult struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
}

func TestStockClientStartupScripts(t *testing.T) {
	if failed := runStockStartup(t); failed > 0 {
		t.Fatalf("%d stock start-up checks did not hold", failed)
	}
}

func TestStockStartupRowCatchesUnwithheldSources(t *testing.T) {
	if findChrome() == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("no Chrome found; set SLICC_TEST_CHROME")
		}
		t.Skip(harnessChromeNotice)
	}
	t.Setenv("SLICC_TEST_ATTACH_BINARY", buildStartupMutant(t, "func startupWithholdEnabled() bool {\n\treturn true\n}", "func startupWithholdEnabled() bool {\n\treturn false\n}"))
	results := stockStartupResults(t)
	for _, r := range results {
		if r.Name == "puppeteer start-up sources stay private" {
			t.Logf("mutant: %s ok=%v %s", r.Name, r.OK, r.Detail)
			if r.OK {
				t.Fatal("with the withholding removed, the stock row still passed")
			}
			return
		}
	}
	t.Fatal("the stock row did not report the sources check")
}

func stockStartupResults(t *testing.T) []stockStartupResult {
	t.Helper()
	env := setupProtect(t)
	fixture := startupFixture(t)
	ordinary := strings.Replace(fixture.URL, "127.0.0.1", "localhost", 1) + "/"
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancel()
	upstream := linkGuardUpstream(ctx, t, env)
	out, err := exec.CommandContext(ctx, requireNode(t), "testdata/stock-startup.mjs", upstream, ordinary, env.b.endpoint).CombinedOutput()
	var results []stockStartupResult
	found := false
	for _, line := range strings.Split(string(out), "\n") {
		if rest, ok := strings.CutPrefix(line, "STOCKSTARTUP "); ok {
			found = json.Unmarshal([]byte(rest), &results) == nil
		}
	}
	if err != nil || !found {
		t.Fatalf("stock start-up rows did not report: %v\n%s", err, out)
	}
	return results
}

func runStockStartup(t *testing.T) int {
	t.Helper()
	results := stockStartupResults(t)
	failed := 0
	seen := map[string]bool{}
	for _, r := range results {
		t.Logf("%s: ok=%v %s", r.Name, r.OK, r.Detail)
		want, known := stockStartupWant[r.Name]
		seen[r.Name] = known
		switch {
		case !known:
			failed++
		case want == "ok" && !r.OK, want == "refused" && (r.OK || r.Detail != "refused"):
			failed++
		}
	}
	for name := range stockStartupWant {
		if !seen[name] {
			failed++
		}
	}
	return failed
}

var stockStartupWant = map[string]string{
	"playwright context.addInitScript":                                           "ok",
	"playwright page.addInitScript":                                              "ok",
	"playwright page.exposeBinding current document":                             "refused",
	"playwright page.exposeBinding next document":                                "",
	"playwright context.exposeFunction new page":                                 "refused",
	"playwright evaluate without start-up scripts":                               "ok",
	"puppeteer evaluateOnNewDocument":                                            "ok",
	"puppeteer removeScriptToEvaluateOnNewDocument":                              "ok",
	"puppeteer exposeFunction current document":                                  "refused",
	"puppeteer exposeFunction next document":                                     "",
	"puppeteer evaluate without start-up scripts":                                "ok",
	"puppeteer start-up script with JS coverage":                                 "ok",
	"playwright start-up script with JS coverage":                                "ok",
	"puppeteer start-up sources stay private":                                    "ok",
	"playwright start-up script with route and offline on one page":              "ok",
	"puppeteer start-up script with interception, cache and offline on one page": "ok",
}
