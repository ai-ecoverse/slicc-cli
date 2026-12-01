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
	extraCookiesFixture = "test/integration/testdata/extracookies/regression.go"
	extraCookiesTest    = "internal/caps/cdp/extra_cookies_test.go"
	extraCookiesRun     = "^TestExtraCookies"
	extraCookiesRows    = 52
	extraCookiesNet     = "internal/caps/cdp/guard_net.go"
)

type extraCookiesMutation struct {
	name, anchor, replacement string
	named, incidental         []string
}

func extraCookiesMutations() []extraCookiesMutation {
	return []extraCookiesMutation{
		{
			name:        "SevenBlockedStrips",
			anchor:      "\tcase d.sentSeven || marked:\n",
			replacement: "\tcase d.seven || marked:\n",
			named:       extraCookiesRed(extraCookiesOrders("TestExtraCookies/ordinary/seven-host-blocked"), extraCookiesOrders("TestExtraCookies/ordinary/seven-parent-blocked"), extraCookiesOrders("TestExtraCookies/ordinary/vault-blocked"), extraCookiesOrders("TestExtraCookiesHarnessSequence/ordinary")),
		},
		{
			name:        "SevenSentKeeps",
			anchor:      "\tcase d.sentSeven || marked:\n",
			replacement: "\tcase marked:\n",
			named:       extraCookiesRed(extraCookiesOrders("TestExtraCookies/protected-first/seven-host-sent"), extraCookiesOrders("TestExtraCookies/protected-first/seven-parent-sent"), extraCookiesOrders("TestExtraCookies/protected-first/seven-bare-parent-sent"), extraCookiesOrders("TestExtraCookies/protected-first/vault-sent"), extraCookiesOrders("TestExtraCookies/protected-first/sliccy-apex-sent"), extraCookiesOrders("TestExtraCookies/protected-first/seven-exempted-sent")),
			incidental:  extraCookiesRed(extraCookiesOrders("TestExtraCookies/protected-first/seven-blocked-then-sent"), extraCookiesOrders("TestExtraCookies/protected-first/seven-sent-then-blocked"), extraCookiesOrders("TestExtraCookies/protected-first/seven-missing-reasons"), extraCookiesOrders("TestExtraCookies/protected-first/seven-reasons-not-a-list"), extraCookiesOrders("TestExtraCookies/protected-first/seven-empty-reason"), extraCookiesOrders("TestExtraCookies/protected-first/seven-non-string-reason"), extraCookiesOrders("TestExtraCookies/protected-first/seven-line-blocked")),
		},
		{
			name:        "MarkedKeeps",
			anchor:      "\tcase d.sentSeven || marked:\n",
			replacement: "\tcase d.sentSeven:\n",
			named:       extraCookiesRed(extraCookiesOrders("TestExtraCookies/protected-first/seven-url"), []string{"TestExtraCookiesUnknown/protected-first/expired"}, []string{"TestExtraCookiesUnknown/protected-first/no-request-id"}),
			incidental:  extraCookiesRed(extraCookiesOrders("TestExtraCookies/protected-first/seven-url-blocked-seven")),
		},
		{
			name:        "CredentialBlockedStrips",
			anchor:      "\tcase d.sentCredential || cred:\n",
			replacement: "\tcase d.credential || cred:\n",
			named:       extraCookiesRed(extraCookiesOrders("TestExtraCookies/ordinary/credential-blocked")),
		},
		{
			name:        "CredentialSentKeeps",
			anchor:      "\tcase d.sentCredential || cred:\n",
			replacement: "\tcase cred:\n",
			named:       extraCookiesRed(extraCookiesOrders("TestExtraCookies/protected-first/credential-sent"), extraCookiesOrders("TestExtraCookies/protected-first/credential-parent-sent")),
			incidental:  extraCookiesRed(extraCookiesOrders("TestExtraCookies/protected-first/credential-sent-then-blocked"), extraCookiesOrders("TestExtraCookies/protected-first/ambiguous-line-blocked")),
		},
		{
			name:        "LineBlocked",
			anchor:      "\tif _, hasLine := e[\"cookieLine\"]; hasLine {\n\t\treturn true\n\t}\n",
			replacement: "",
			named:       extraCookiesRed(extraCookiesOrders("TestExtraCookies/protected-first/seven-line-blocked"), extraCookiesOrders("TestExtraCookies/protected-first/ambiguous-line-blocked")),
		},
		{
			name:        "EmptyReasonBlocked",
			anchor:      "\t\tif s, _ := r.(string); s == \"\" {\n",
			replacement: "\t\tif s, _ := r.(string); s == \"\" && false {\n",
			named:       extraCookiesRed(extraCookiesOrders("TestExtraCookies/protected-first/seven-empty-reason"), extraCookiesOrders("TestExtraCookies/protected-first/seven-non-string-reason")),
		},
		{
			name:        "ReasonsNotAListBlocked",
			anchor:      "\treasons, _ := e[\"blockedReasons\"].([]any)\n",
			replacement: "\treasons, isList := e[\"blockedReasons\"].([]any)\n\tif !isList {\n\t\treturn false\n\t}\n",
			named:       extraCookiesRed(extraCookiesOrders("TestExtraCookies/protected-first/seven-missing-reasons"), extraCookiesOrders("TestExtraCookies/protected-first/seven-reasons-not-a-list")),
		},
		{
			name:        "SevenLastEntryWins",
			anchor:      "\t\t\td.sentSeven = d.sentSeven || sent\n",
			replacement: "\t\t\td.sentSeven = sent\n",
			named:       extraCookiesRed(extraCookiesOrders("TestExtraCookies/protected-first/seven-sent-then-blocked")),
		},
		{
			name:        "CredentialLastEntryWins",
			anchor:      "\t\t\td.sentCredential = d.sentCredential || sent\n",
			replacement: "\t\t\td.sentCredential = sent\n",
			named:       extraCookiesRed(extraCookiesOrders("TestExtraCookies/protected-first/credential-sent-then-blocked")),
		},
		{
			name:        "BlockedSevenListed",
			anchor:      "\t\tif g.sevenCookie(c) || isString && g.sevenCookieLine(line) {\n",
			replacement: "\t\tif (g.sevenCookie(c) || isString && g.sevenCookieLine(line)) && sent {\n",
			named:       extraCookiesRed(extraCookiesOrders("TestExtraCookies/ordinary/seven-host-blocked"), extraCookiesOrders("TestExtraCookies/ordinary/seven-parent-blocked"), extraCookiesOrders("TestExtraCookies/ordinary/vault-blocked"), extraCookiesOrders("TestExtraCookiesHarnessSequence/ordinary")),
			incidental:  extraCookiesRed(extraCookiesOrders("TestExtraCookies/protected-first/seven-blocked-then-sent"), extraCookiesOrders("TestExtraCookies/protected-first/seven-sent-then-blocked"), extraCookiesOrders("TestExtraCookies/protected-first/seven-url-blocked-seven"), []string{"TestExtraCookiesUnknown/protected-first/expired"}, []string{"TestExtraCookiesUnknown/protected-first/no-request-id"}),
		},
		{
			name:        "BlockedCredentialListed",
			anchor:      "\t\tif credentialCookie(c) || hasLine && (!isString || credentialCookieLine(line)) {\n",
			replacement: "\t\tif (credentialCookie(c) || hasLine && (!isString || credentialCookieLine(line))) && sent {\n",
			named:       extraCookiesRed(extraCookiesOrders("TestExtraCookies/ordinary/credential-blocked")),
			incidental:  extraCookiesRed(extraCookiesOrders("TestExtraCookies/protected-first/credential-sent-then-blocked")),
		},
	}
}

func extraCookiesOrders(row string) []string {
	return []string{row + "/request-first", row + "/extra-first"}
}

func extraCookiesRed(sets ...[]string) []string {
	var out []string
	for _, s := range sets {
		out = append(out, s...)
	}
	return out
}

func extraCookiesApply(root string, mutation extraCookiesMutation) (string, error) {
	data, err := os.ReadFile(filepath.Join(root, extraCookiesNet))
	if err != nil {
		return "", err
	}
	source := string(data)
	if mutation.anchor == "" || strings.Count(source, mutation.anchor) != 1 {
		return "", fmt.Errorf("%s: anchor in %s must occur exactly once", mutation.name, extraCookiesNet)
	}
	return strings.Replace(source, mutation.anchor, mutation.replacement, 1), nil
}

func extraCookiesTempFile(t *testing.T, dir, pattern string, data []byte) string {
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

func extraCookiesOverlay(t *testing.T, root, scratch, source string) string {
	t.Helper()
	replace := map[string]string{filepath.Join(root, extraCookiesTest): filepath.Join(root, extraCookiesFixture)}
	if source != "" {
		replace[filepath.Join(root, extraCookiesNet)] = extraCookiesTempFile(t, scratch, "source-*.go", []byte(source))
	}
	data, err := json.Marshal(map[string]any{"Replace": replace})
	if err != nil {
		t.Fatal(err)
	}
	return extraCookiesTempFile(t, scratch, "overlay-*.json", data)
}

func extraCookiesChild(t *testing.T, root, overlay string) (string, int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	command := exec.CommandContext(ctx, "go", "test", "-count=1", "-overlay", overlay, "-v", "-run", extraCookiesRun, "./internal/caps/cdp")
	command.Dir = root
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

var extraCookiesResult = regexp.MustCompile(`(?m)^\s*--- (PASS|FAIL|SKIP): (TestExtraCookies\S*) \(`)

func extraCookiesParse(output string) map[string]string {
	results := map[string]string{}
	parents := map[string]bool{}
	for _, match := range extraCookiesResult.FindAllStringSubmatch(output, -1) {
		name := match[2]
		results[name] = match[1]
		if cut := strings.LastIndexByte(name, '/'); cut >= 0 {
			for p := name[:cut]; ; {
				parents[p] = true
				i := strings.LastIndexByte(p, '/')
				if i < 0 {
					break
				}
				p = p[:i]
			}
		}
	}
	for name := range parents {
		delete(results, name)
	}
	return results
}

func extraCookiesCheck(t *testing.T, mutation extraCookiesMutation, baseline, results map[string]string) {
	t.Helper()
	if len(mutation.named) == 0 {
		t.Errorf("%s names no failing row", mutation.name)
	}
	red := map[string]bool{}
	for _, row := range append(append([]string{}, mutation.named...), mutation.incidental...) {
		if baseline[row] != "PASS" || red[row] {
			t.Errorf("invalid failing row %q", row)
		}
		red[row] = true
	}
	for row := range baseline {
		want := "PASS"
		if red[row] {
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

func TestCDPExtraCookiesRowsAndMutants(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	mutations := extraCookiesMutations()
	sources := make([]string, len(mutations))
	for i, mutation := range mutations {
		sources[i], err = extraCookiesApply(root, mutation)
		if err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("checked %d mutation anchors", len(mutations))
	scratch := t.TempDir()
	output, code := extraCookiesChild(t, root, extraCookiesOverlay(t, root, scratch, ""))
	baseline := extraCookiesParse(output)
	if code != 0 || len(baseline) != extraCookiesRows {
		t.Fatalf("guard rows: %d rows, exit %d\n%s", len(baseline), code, output)
	}
	for row, status := range baseline {
		if status != "PASS" {
			t.Fatalf("%s: got %s, want PASS\n%s", row, status, output)
		}
	}
	for i, mutation := range mutations {
		t.Run(mutation.name, func(t *testing.T) {
			output, code := extraCookiesChild(t, root, extraCookiesOverlay(t, root, scratch, sources[i]))
			if code != 1 {
				t.Errorf("guard rows: exit %d, want 1", code)
			}
			extraCookiesCheck(t, mutation, baseline, extraCookiesParse(output))
			if t.Failed() {
				t.Log(output)
			}
		})
	}
}
