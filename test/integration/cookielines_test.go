package integration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

const (
	cookieLinesFixture = "test/integration/testdata/cookielines/regression.go"
	cookieLinesTest    = "internal/caps/cdp/cookie_lines_test.go"
	cookieLinesRun     = "^TestCookieLines"
	cookieLinesRows    = 51
)

type cookieLinesMutation struct {
	name, file, anchor, replacement string
	red                             []string
}

func cookieLinesMutations() []cookieLinesMutation {
	return []cookieLinesMutation{
		{
			name: "AmbiguousLineOpen", file: "internal/caps/cdp/guard_cookielines.go",
			anchor:      "func cookieLineAmbiguous(line string) bool {\n\t_, ok := cookieLineDomains(line)\n\treturn !ok\n}",
			replacement: "func cookieLineAmbiguous(line string) bool {\n\t_, ok := cookieLineDomains(line)\n\t_ = ok\n\treturn false\n}",
			red:         []string{"Ambiguous/protected-first/control-character", "Ambiguous/protected-first/mixed", "Ambiguous/protected-first/non-ascii-domain", "Ambiguous/protected-first/non-host-domain", "Associated/protected-first/ambiguous-line", "HeadersText", "Issues/protected-first/raw-line-ambiguous", "RedirectEvent", "ResponseEvent/protected-first/ambiguous-line", "ResponseExtra/protected-first/ambiguous-header", "ResponseExtra/protected-first/ambiguous-text", "SetCookieHeaders/protected-first/list", "SetCookieHeaders/protected-first/map", "SetCookieHeaders/protected-first/second-line", "SetCookieHeaders/protected-first/set-cookie2"},
		},
		{
			name: "IssueRawLineAmbiguousOpen", file: "internal/caps/cdp/guard_cookielines.go",
			anchor:      "\t\treturn g.sevenCookieLine(s) || cookieLineAmbiguous(s)\n",
			replacement: "\t\treturn g.sevenCookieLine(s)\n",
			red:         []string{"Issues/protected-first/raw-line-ambiguous"},
		},
		{
			name: "IssueRawLineProtectedDropped", file: "internal/caps/cdp/guard_cookielines.go",
			anchor:      "\t\treturn g.sevenCookieLine(s) || cookieLineAmbiguous(s)\n",
			replacement: "\t\treturn cookieLineAmbiguous(s)\n",
			red:         []string{"Issues/protected-first/raw-line-protected-domain", "Issues/protected-first/raw-line-seven-host"},
		},
		{
			name: "AssociatedAmbiguousKept", file: "internal/caps/cdp/guard_net.go",
			anchor:      "\t\tif hasLine && (!isString || cookieLineAmbiguous(line)) {\n",
			replacement: "\t\tif hasLine && false && (!isString || cookieLineAmbiguous(line)) {\n",
			red:         []string{"Associated/protected-first/ambiguous-line", "Associated/protected-first/non-string-line"},
		},
		{
			name: "AssociatedNonStringKept", file: "internal/caps/cdp/guard_net.go",
			anchor:      "\t\tif hasLine && (!isString || cookieLineAmbiguous(line)) {\n",
			replacement: "\t\tif hasLine && isString && cookieLineAmbiguous(line) {\n",
			red:         []string{"Associated/protected-first/non-string-line"},
		},
		{
			name: "AssociatedAmbiguousKeepsCookieHeader", file: "internal/caps/cdp/guard_net.go",
			anchor:      "\tcase d.sentAmbiguous:\n",
			replacement: "\tcase false && d.sentAmbiguous:\n",
			red:         []string{"Associated/protected-first/ambiguous-line", "Associated/protected-first/non-string-line"},
		},
		{
			name: "AssociatedProtectedDropped", file: "internal/caps/cdp/guard_net.go",
			anchor:      "\t\tif protected || isString && g.sevenCookieLine(line) {\n",
			replacement: "\t\tif false && (protected || isString && g.sevenCookieLine(line)) {\n",
			red:         []string{"Associated/protected-first/protected-line", "Associated/protected-first/seven-cookie"},
		},
		{
			name: "SetCookieMapIgnored", file: "internal/caps/cdp/guard_net.go",
			anchor:      "\t\t\t\tif strings.EqualFold(k, n) && (!ok || setCookieValueMatch(s, bad)) {\n",
			replacement: "\t\t\t\tif false && strings.EqualFold(k, n) && (!ok || setCookieValueMatch(s, bad)) {\n",
			red:         []string{"RedirectEvent", "ResponseEvent/protected-first/ambiguous-line", "ResponseExtra/protected-first/ambiguous-header", "SetCookieHeaders/protected-first/map", "SetCookieHeaders/protected-first/second-line", "SetCookieHeaders/protected-first/set-cookie2"},
		},
		{
			name: "SetCookieListIgnored", file: "internal/caps/cdp/guard_net.go",
			anchor:      "\t\t\t\tif strings.EqualFold(n, want) && (!ok || setCookieValueMatch(s, bad)) {\n",
			replacement: "\t\t\t\tif false && strings.EqualFold(n, want) && (!ok || setCookieValueMatch(s, bad)) {\n",
			red:         []string{"SetCookieHeaders/protected-first/list"},
		},
		{
			name: "SecondLineIgnored", file: "internal/caps/cdp/guard_net.go",
			anchor:      "\tfor _, line := range strings.Split(value, \"\\n\") {\n\t\tif bad(line) {",
			replacement: "\tfor _, line := range strings.Split(value, \"\\n\")[:1] {\n\t\tif bad(line) {",
			red:         []string{"SetCookieHeaders/protected-first/second-line"},
		},
		{
			name: "HeadersTextIgnored", file: "internal/caps/cdp/guard_net.go",
			anchor:      "(setCookieMatch(r[\"headers\"], bad) || setCookieLinesMatch(r, \"headersText\", bad))",
			replacement: "(setCookieMatch(r[\"headers\"], bad))",
			red:         []string{"HeadersText", "ResponseExtra/protected-first/ambiguous-text"},
		},
		{
			name: "ResponseEventAmbiguousOpen", file: "internal/caps/cdp/guard_net.go",
			anchor:      "\t\t\tif g.responseGuarded(r) {\n\t\t\t\treturn true, stripCookieResponse(r) || changed, nil",
			replacement: "\t\t\tif false && g.responseGuarded(r) {\n\t\t\t\treturn true, stripCookieResponse(r) || changed, nil",
			red:         []string{"ResponseEvent/protected-first/ambiguous-line"},
		},
		{
			name: "RedirectAmbiguousOpen", file: "internal/caps/cdp/guard_net.go",
			anchor:      "\t\t\tif !g.responseGuarded(redirect) {\n\t\t\t\treturn true, changed, nil\n\t\t\t}",
			replacement: "\t\t\tif true {\n\t\t\t\treturn true, changed, nil\n\t\t\t}",
			red:         []string{"RedirectEvent"},
		},
		{
			name: "ResponseExtraAmbiguousOpen", file: "internal/caps/cdp/guard_net.go",
			anchor:      "\tif !marked && !g.responseGuarded(p) && !guardedPartition {\n",
			replacement: "\tif !marked && !guardedPartition {\n",
			red:         []string{"ResponseExtra/protected-first/ambiguous-header", "ResponseExtra/protected-first/ambiguous-text"},
		},
		{
			name: "TrustTokensProtectedOpen", file: "internal/caps/cdp/guard_cookielines.go",
			anchor:      "; g.o.Loaded(o) {\n",
			replacement: "; false && g.o.Loaded(o) {\n",
			red:         []string{"TrustTokens"},
		},
		{
			name: "TrustTokensKindDropped", file: "internal/caps/cdp/guard_page.go",
			anchor:      "\tcase \"Storage.getTrustTokens\":\n\t\treturn kindTrustTokens\n",
			replacement: "",
			red:         []string{"ResultKinds"},
		},
		{
			name: "AffectedURLsKindDropped", file: "internal/caps/cdp/guard_page.go",
			anchor:      "\tcase \"Storage.getAffectedUrlsForThirdPartyCookieMetadata\":\n\t\treturn kindAffectedURLs\n",
			replacement: "",
			red:         []string{"ResultKinds"},
		},
		{
			name: "StorageDepthOpen", file: "internal/caps/cdp/guard_cookielines.go",
			anchor:      "func tooDeep(v any, depth int) bool {\n\tif depth > maxScanDepth {\n\t\treturn true\n\t}",
			replacement: "func tooDeep(v any, depth int) bool {\n\tif depth > maxScanDepth {\n\t\treturn false\n\t}",
			red:         []string{"StorageDepth/event", "StorageDepth/protected-first/dom-storage-too-deep", "StorageDepth/protected-first/indexeddb-too-deep", "StorageDepth/protected-first/storage-too-deep", "StorageDepth/rule"},
		},
		{
			name: "StorageMethodNarrowed", file: "internal/caps/cdp/guard_cookielines.go",
			anchor:      "\t\t\treturn !storageExempt[method]\n",
			replacement: "\t\t\treturn false\n",
			red:         []string{"StorageDepth/protected-first/dom-storage-too-deep", "StorageDepth/protected-first/indexeddb-too-deep", "StorageDepth/protected-first/storage-too-deep", "StorageDepth/rule"},
		},
		{
			name: "StorageEventDepthOpen", file: "internal/caps/cdp/guard_browser.go",
			anchor:      "\treturn ok && (g.eventProtected(p, 0) || tooDeep(p, 0))",
			replacement: "\treturn ok && g.eventProtected(p, 0)",
			red:         []string{"StorageDepth/event"},
		},
	}
}

func cookieLinesApply(root string, mutation cookieLinesMutation) (string, error) {
	data, err := os.ReadFile(filepath.Join(root, mutation.file))
	if err != nil {
		return "", err
	}
	source := string(data)
	if mutation.anchor == "" || strings.Count(source, mutation.anchor) != 1 {
		return "", fmt.Errorf("%s: anchor in %s must occur exactly once", mutation.name, mutation.file)
	}
	return strings.Replace(source, mutation.anchor, mutation.replacement, 1), nil
}

func cookieLinesTempFile(t *testing.T, dir, pattern string, data []byte) string {
	t.Helper()
	file, err := os.CreateTemp(dir, pattern)
	if err != nil {
		t.Fatal(err)
	}
	_, writeErr := file.Write(data)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		t.Fatal(err)
	}
	return file.Name()
}

func cookieLinesOverlay(t *testing.T, root, scratch string, mutation cookieLinesMutation, source string) string {
	t.Helper()
	replace := map[string]string{filepath.Join(root, cookieLinesTest): filepath.Join(root, cookieLinesFixture)}
	if mutation.file != "" {
		replace[filepath.Join(root, mutation.file)] = cookieLinesTempFile(t, scratch, "source-*.go", []byte(source))
	}
	data, err := json.Marshal(map[string]any{"Replace": replace})
	if err != nil {
		t.Fatal(err)
	}
	return cookieLinesTempFile(t, scratch, "overlay-*.json", data)
}

func cookieLinesChild(t *testing.T, root, cache, overlay string) (string, int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	command := exec.CommandContext(ctx, "go", "test", "-count=1", "-overlay", overlay, "-v", "-run", cookieLinesRun, "./internal/caps/cdp")
	command.Dir = root
	command.Env = append(os.Environ(), "GOCACHE="+cache)
	output, err := command.CombinedOutput()
	if err == nil {
		return string(output), 0
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) || ctx.Err() != nil {
		t.Fatalf("guard test: %v, context: %v\n%s", err, ctx.Err(), output)
	}
	return string(output), exit.ExitCode()
}

var cookieLinesResult = regexp.MustCompile(`(?m)^\s*--- (PASS|FAIL|SKIP): TestCookieLines(\S+) \(`)

func cookieLinesParse(output string) map[string]string {
	results := map[string]string{}
	parents := map[string]bool{}
	for _, match := range cookieLinesResult.FindAllStringSubmatch(output, -1) {
		name := match[2]
		results[name] = match[1]
		if cut := strings.LastIndexByte(name, '/'); cut >= 0 {
			parents[name[:cut]] = true
		}
	}
	for name := range parents {
		delete(results, name)
	}
	return results
}

func cookieLinesCheck(t *testing.T, mutation cookieLinesMutation, baseline, results map[string]string) {
	t.Helper()
	seen := map[string]bool{}
	for _, row := range mutation.red {
		if baseline[row] != "PASS" || seen[row] {
			t.Errorf("invalid failing row %q", row)
		}
		seen[row] = true
	}
	for row := range baseline {
		want := "PASS"
		if seen[row] {
			want = "FAIL"
		}
		if got := results[row]; got != want {
			t.Errorf("%s: got %q, want %s", row, got, want)
		}
	}
	for row := range results {
		if baseline[row] != "PASS" {
			t.Errorf("unexpected row %q", row)
		}
	}
}

func TestCDPCookieLinesRowsAndMutants(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	mutations := cookieLinesMutations()
	sources := make([]string, len(mutations))
	for i, mutation := range mutations {
		sources[i], err = cookieLinesApply(root, mutation)
		if err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("checked %d mutation anchors", len(mutations))
	scratch := t.TempDir()
	cache := t.TempDir()
	overlay := cookieLinesOverlay(t, root, scratch, cookieLinesMutation{}, "")
	output, code := cookieLinesChild(t, root, cache, overlay)
	baseline := cookieLinesParse(output)
	if code != 0 || len(baseline) != cookieLinesRows {
		t.Fatalf("guard rows: %d rows, exit %d\n%s", len(baseline), code, output)
	}
	for row, status := range baseline {
		if status != "PASS" {
			t.Fatalf("%s: got %s, want PASS\n%s", row, status, output)
		}
	}
	for i, mutation := range mutations {
		t.Run(mutation.name, func(t *testing.T) {
			overlay := cookieLinesOverlay(t, root, scratch, mutation, sources[i])
			output, code := cookieLinesChild(t, root, cache, overlay)
			if code != 1 {
				t.Errorf("guard rows: exit %d, want 1", code)
			}
			cookieLinesCheck(t, mutation, baseline, cookieLinesParse(output))
			if t.Failed() {
				t.Log(output)
			}
		})
	}
}
