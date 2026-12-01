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
	fetchPlantFixture = "test/integration/testdata/fetchplant/regression.go"
	fetchPlantTest    = "internal/caps/cdp/fetch_plant_test.go"
	fetchPlantRun     = "^TestFetchPlant"
	fetchPlantRows    = 47
)

type fetchPlantMutation struct {
	name, file, anchor, replacement string
	named, incidental               []string
}

func fetchPlantMutations() []fetchPlantMutation {
	return []fetchPlantMutation{
		{
			name:        "ProtectedPauseHandedOut",
			file:        "internal/caps/cdp/guard_net.go",
			anchor:      "\t\tif g.o.Loaded(u) {\n\t\t\tg.dropHandedLocked(requestKey{m.SessionID, id})\n",
			replacement: "\t\tif false && g.o.Loaded(u) {\n\t\t\tg.dropHandedLocked(requestKey{m.SessionID, id})\n",
			named:       fetchPlantCross("TestFetchPlantProtected/protected-first/", []string{"seven", "vault"}, []string{"request-pause", "response-pause", "fulfill", "fulfill-binary", "continue-response", "continue-response-binary", "continue-request"}),
		},
		{
			name:        "PauseHandOutSignIn",
			file:        "internal/caps/cdp/guard_net.go",
			anchor:      "\t\tg.handOutLocked(requestKey{m.SessionID, id})\n",
			replacement: "\t\tif !strings.Contains(u, \"adobelogin.com\") {\n\t\t\tg.handOutLocked(requestKey{m.SessionID, id})\n\t\t}\n",
			named:       fetchPlantCross("TestFetchPlantSignIn/ordinary/", []string{"idp-host-only", "idp-domain", "stg-host-only", "stg-domain"}, []string{"fulfill", "fulfill-binary", "continue-response", "continue-response-binary", "continue-request"}),
		},
		{
			name:        "PauseSetCookieSignIn",
			file:        "internal/caps/cdp/guard_net.go",
			anchor:      "\t\t\tif !setCookieAmbiguous(p[\"responseHeaders\"]) {\n",
			replacement: "\t\t\tif !setCookieAmbiguous(p[\"responseHeaders\"]) && !strings.Contains(u, \"adobelogin.com\") {\n",
			named:       fetchPlantCross("TestFetchPlantSignIn/ordinary/", []string{"idp-host-only", "idp-domain", "stg-host-only", "stg-domain"}, []string{"response-pause"}),
		},
		{
			name:        "FulfillSignIn",
			file:        "internal/caps/cdp/guard_page.go",
			anchor:      "\tcase continueOK[c.method]:\n\t\tif clientMutation(c) {\n",
			replacement: "\tcase c.method == \"Fetch.fulfillRequest\" && strings.Contains(strings.ToLower(string(c.bytes())), \"adobelogin.com\"):\n\t\treturn \"this origin holds sign-in credentials\"\n\tcase continueOK[c.method]:\n\t\tif clientMutation(c) {\n",
			named:       fetchPlantCross("TestFetchPlantSignIn/ordinary/", []string{"idp-domain", "stg-domain"}, []string{"fulfill"}),
		},
		{
			name:        "ContinueResponseSignIn",
			file:        "internal/caps/cdp/guard_page.go",
			anchor:      "\tcase continueOK[c.method]:\n\t\tif clientMutation(c) {\n",
			replacement: "\tcase c.method == \"Fetch.continueResponse\" && strings.Contains(strings.ToLower(string(c.bytes())), \"adobelogin.com\"):\n\t\treturn \"this origin holds sign-in credentials\"\n\tcase continueOK[c.method]:\n\t\tif clientMutation(c) {\n",
			named:       fetchPlantCross("TestFetchPlantSignIn/ordinary/", []string{"idp-domain", "stg-domain"}, []string{"continue-response"}),
		},
		{
			name:        "ContinueRequestSignIn",
			file:        "internal/caps/cdp/guard_page.go",
			anchor:      "\tcase continueOK[c.method]:\n\t\tif clientMutation(c) {\n",
			replacement: "\tcase c.method == \"Fetch.continueRequest\" && strings.Contains(strings.ToLower(string(c.bytes())), \"adobelogin.com\"):\n\t\treturn \"this origin holds sign-in credentials\"\n\tcase continueOK[c.method]:\n\t\tif clientMutation(c) {\n",
			named:       fetchPlantCross("TestFetchPlantSignIn/ordinary/", []string{"idp-domain", "stg-domain"}, []string{"continue-request"}),
		},
	}
}

func fetchPlantCross(prefix string, targets, legs []string) []string {
	var out []string
	for _, target := range targets {
		for _, leg := range legs {
			out = append(out, prefix+target+"/"+leg)
		}
	}
	return out
}

func fetchPlantApply(root string, mutation fetchPlantMutation) (string, error) {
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

func fetchPlantTempFile(t *testing.T, dir, pattern string, data []byte) string {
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

func fetchPlantOverlay(t *testing.T, root, scratch, file, source string) string {
	t.Helper()
	replace := map[string]string{filepath.Join(root, fetchPlantTest): filepath.Join(root, fetchPlantFixture)}
	if file != "" {
		replace[filepath.Join(root, file)] = fetchPlantTempFile(t, scratch, "source-*.go", []byte(source))
	}
	data, err := json.Marshal(map[string]any{"Replace": replace})
	if err != nil {
		t.Fatal(err)
	}
	return fetchPlantTempFile(t, scratch, "overlay-*.json", data)
}

func fetchPlantChild(t *testing.T, root, overlay string) (string, int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	command := exec.CommandContext(ctx, "go", "test", "-count=1", "-overlay", overlay, "-v", "-run", fetchPlantRun, "./internal/caps/cdp")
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

var fetchPlantResult = regexp.MustCompile(`(?m)^\s*--- (PASS|FAIL|SKIP): (TestFetchPlant\S*) \(`)

func fetchPlantParse(output string) map[string]string {
	results := map[string]string{}
	parents := map[string]bool{}
	for _, match := range fetchPlantResult.FindAllStringSubmatch(output, -1) {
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

func fetchPlantCheck(t *testing.T, mutation fetchPlantMutation, baseline, results map[string]string) {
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

func TestCDPFetchSetCookieRowsAndMutants(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	mutations := fetchPlantMutations()
	sources := make([]string, len(mutations))
	for i, mutation := range mutations {
		sources[i], err = fetchPlantApply(root, mutation)
		if err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("checked %d mutation anchors", len(mutations))
	scratch := t.TempDir()
	output, code := fetchPlantChild(t, root, fetchPlantOverlay(t, root, scratch, "", ""))
	baseline := fetchPlantParse(output)
	if code != 0 || len(baseline) != fetchPlantRows {
		t.Fatalf("guard rows: %d rows, exit %d\n%s", len(baseline), code, output)
	}
	for row, status := range baseline {
		if status != "PASS" {
			t.Fatalf("%s: got %s, want PASS\n%s", row, status, output)
		}
	}
	for i, mutation := range mutations {
		t.Run(mutation.name, func(t *testing.T) {
			output, code := fetchPlantChild(t, root, fetchPlantOverlay(t, root, scratch, mutation.file, sources[i]))
			if code != 1 {
				t.Errorf("guard rows: exit %d, want 1", code)
			}
			fetchPlantCheck(t, mutation, baseline, fetchPlantParse(output))
			if t.Failed() {
				t.Log(output)
			}
		})
	}
}
