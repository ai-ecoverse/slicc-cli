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
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	blankOriginFixture = "test/integration/testdata/blankorigin/regression.go"
	blankOriginTest    = "internal/caps/cdp/blank_origin_test.go"
	blankOriginRun     = "^TestBlankOrigin"
)

type blankOriginMutation struct {
	name, file, anchor, replacement string
	named, incidental               []string
}

func blankOriginMutations() []blankOriginMutation {
	return []blankOriginMutation{
		{
			name: "SetupFrameRead", file: "conformance.go",
			anchor:      "\tif !nt.historyLocked && state == historyClean && url != \"\" && !nt.blankAnnounced {\n",
			named:       []string{"Frame/frame-tree", "FrameEvidence/target-info-url", "Ordinary"},
			incidental:  []string{"Attach/ordinary", "AttachWait/ordinary", "AttachWait/setup", "ClientCommit/ordinary", "Command/ordinary", "Commit/ordinary", "CommitScope/ordinary", "Context/ordinary", "Destroyed/ordinary", "Destroyed/pending-frame", "Destroyed/protected-frame", "ErrorDocument/frame-protected-origin", "ErrorDocument/ordinary", "ErrorDocument/protected-unreachable", "Events/ordinary", "Frame/ordinary", "FrameEvidence/ordinary", "FrameSequence/ordinary", "FrameSequence/ordinary-then-protected", "FrameSequence/protected-then-ordinary", "InFlight/ordinary", "LeaseOrder/context-during-runtime-enable", "LeaseOrder/ordinary", "Opaque/ordinary", "ProtectedCommit/ordinary", "ProtectedFrame/ordinary", "ProtectedFrame/protected-frame", "ProtectedTarget/ordinary", "SecondSession/ordinary", "SessionEvents/ordinary", "StickyProof/ordinary", "WaitingForDebugger/ordinary"},
			replacement: "\tif !nt.historyLocked && state == historyClean && url != \"\" {\n",
		},
		{
			name: "FrameOriginClassification", file: "conformance.go",
			anchor:      "\t\tout.origin = *f.SecurityOrigin\n",
			replacement: "\t\tout.origin = \"://\"\n",
			named:       []string{"ProtectedFrame/protected-frame"},
			incidental:  []string{"ErrorDocument/frame-protected-origin", "FrameSequence/ordinary-then-protected"},
		},
		{
			name: "CommitOriginClassification", file: "navguard.go",
			anchor:      "\tif g.o.Loaded(p.Frame.URL) || g.o.Loaded(p.Frame.SecurityOrigin) {\n\t\tif t := g.targets[nt.target]; t != nil {\n\t\t\treturn g.markLocked(t)\n\t\t}\n\t\treturn nil\n\t}\n",
			replacement: "\tif g.o.Loaded(p.Frame.URL) {\n\t\tif t := g.targets[nt.target]; t != nil {\n\t\t\treturn g.markLocked(t)\n\t\t}\n\t\treturn nil\n\t}\n",
			named:       []string{"ProtectedCommit/protected-origin"},
		},
		{
			name: "CommitProtection", file: "navguard.go",
			anchor:      "\tif g.o.Loaded(p.Frame.URL) || g.o.Loaded(p.Frame.SecurityOrigin) {\n\t\tif t := g.targets[nt.target]; t != nil {\n\t\t\treturn g.markLocked(t)\n\t\t}\n\t\treturn nil\n\t}\n",
			named:       []string{"InFlight/protected-document", "ProtectedCommit/protected-url"},
			incidental:  []string{"ProtectedCommit/protected-origin"},
			replacement: "\tif g.o.Loaded(p.Frame.URL) || g.o.Loaded(p.Frame.SecurityOrigin) {\n\t\treturn nil\n\t}\n",
		},
		{
			name:        "FrameReplyLiveness",
			file:        "conformance.go",
			anchor:      "\tif nt.done || g.navTargets[nt.target] != nt {\n\t\treturn nil\n\t}\n",
			replacement: "",
			named:       []string{"Destroyed/pending-frame", "Destroyed/protected-frame"},
		},
		{
			name:        "FrameReadCommitSequence",
			file:        "conformance.go",
			anchor:      "\tif nt.blankAnnounced && nt.commits != issued {\n\t\tif nt.historyLocked {\n\t\t\treturn g.deferInitialLocked(nt)\n\t\t}\n\t\tnt.settle(false)\n\t\treturn g.observeBlankAfterCommitLocked(nt)\n\t}\n",
			replacement: "",
			named:       []string{"FrameSequence/ordinary-then-protected", "FrameSequence/protected-then-ordinary"},
		},
		{
			name:        "ErrorFrameMark",
			file:        "conformance.go",
			anchor:      "if f, ok := parseInitialFrame(frame); ok && nt.blankAnnounced && !chromeErrorDocument(f.url) && (g.o.Loaded(f.url) || g.o.Loaded(f.origin)) {",
			replacement: "if f, ok := parseInitialFrame(frame); ok && nt.blankAnnounced && (g.o.Loaded(f.url) || g.o.Loaded(f.origin)) {",
			named:       []string{"ErrorDocument/frame-protected-origin"},
		},
		{
			name:        "TargetInfoMark",
			file:        "conformance.go",
			anchor:      "\tif t := g.targets[nt.target]; t != nil && nt.blankAnnounced && !chromeErrorDocument(url) && nt.commits == asked && g.navTargets[nt.target] == nt {\n\t\treturn g.markLocked(t)\n\t}\n",
			replacement: "\tif t := g.targets[nt.target]; t != nil && nt.blankAnnounced && !chromeErrorDocument(url) && nt.commits == asked && g.navTargets[nt.target] == nt {\n\t\treturn nil\n\t}\n",
			named:       []string{"ProtectedFrame/target-info-url"},
		},
		{
			name:        "TargetInfoCommitCount",
			file:        "conformance.go",
			anchor:      "\tif t := g.targets[nt.target]; t != nil && nt.blankAnnounced && !chromeErrorDocument(url) && nt.commits == asked && g.navTargets[nt.target] == nt {\n\t\treturn g.markLocked(t)\n\t}\n",
			replacement: "\tif t := g.targets[nt.target]; t != nil && nt.blankAnnounced && !chromeErrorDocument(url) && nt.commits >= asked && g.navTargets[nt.target] == nt {\n\t\treturn g.markLocked(t)\n\t}\n",
			named:       []string{"ProtectedFrame/target-info-with-new-commit"},
		},
		{
			name:        "TargetInfoRegistration",
			file:        "conformance.go",
			anchor:      "\tif t := g.targets[nt.target]; t != nil && nt.blankAnnounced && !chromeErrorDocument(url) && nt.commits == asked && g.navTargets[nt.target] == nt {\n\t\treturn g.markLocked(t)\n\t}\n",
			replacement: "\tif t := g.targets[nt.target]; t != nil && nt.blankAnnounced && !chromeErrorDocument(url) && nt.commits == asked {\n\t\treturn g.markLocked(t)\n\t}\n",
			named:       []string{"ProtectedFrame/target-info-for-destroyed-target"},
		},
		{
			name:        "RecoveryPageEnable",
			file:        "navguard.go",
			anchor:      "var errorPageRecovery = map[string]bool{\"Page.navigate\": true, \"Page.reload\": true, \"Page.navigateToHistoryEntry\": true, \"Page.close\": true}\n",
			replacement: "var errorPageRecovery = map[string]bool{\"Page.navigate\": true, \"Page.reload\": true, \"Page.navigateToHistoryEntry\": true, \"Page.close\": true, \"Page.enable\": true}\n",
			named:       []string{"ErrorRecovery/blank"},
			incidental:  []string{"ErrorDocument/frame-protected-origin", "ErrorDocument/protected-unreachable"},
		},
	}
}

func blankOriginApply(root string, mutation blankOriginMutation) (string, error) {
	path := filepath.Join(root, "internal/caps/cdp", mutation.file)
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	source := string(data)
	if mutation.anchor == "" || strings.Count(source, mutation.anchor) != 1 {
		return "", fmt.Errorf("%s: anchor in %s must occur exactly once", mutation.name, mutation.file)
	}
	return strings.Replace(source, mutation.anchor, mutation.replacement, 1), nil
}

func blankOriginTempFile(t *testing.T, dir, pattern string, data []byte) string {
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

func blankOriginOverlay(t *testing.T, root, scratch string, mutation blankOriginMutation, source string) string {
	t.Helper()
	replace := map[string]string{filepath.Join(root, blankOriginTest): filepath.Join(root, blankOriginFixture)}
	if mutation.file != "" {
		key := filepath.Join(root, "internal/caps/cdp", mutation.file)
		replace[key] = blankOriginTempFile(t, scratch, "source-*.go", []byte(source))
	}
	data, err := json.Marshal(map[string]any{"Replace": replace})
	if err != nil {
		t.Fatal(err)
	}
	return blankOriginTempFile(t, scratch, "overlay-*.json", data)
}

func blankOriginChild(t *testing.T, root, cache, overlay string) (string, int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	command := exec.CommandContext(ctx, "go", "test", "-count=1", "-overlay", overlay, "-v", "-run", blankOriginRun, "./internal/caps/cdp")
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

var blankOriginResult = regexp.MustCompile(`(?m)^\s*--- (PASS|FAIL|SKIP): TestBlankOrigin(\S+) \(`)

func blankOriginRows(output string) map[string]string {
	results := map[string]string{}
	parents := map[string]bool{}
	for _, match := range blankOriginResult.FindAllStringSubmatch(output, -1) {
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

func blankOriginCheck(t *testing.T, mutation blankOriginMutation, baseline, results map[string]string) {
	t.Helper()
	expected := slices.Concat(mutation.named, mutation.incidental)
	seen := map[string]bool{}
	for _, row := range expected {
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

func TestCDPBlankOriginRowsAndMutants(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	mutations := blankOriginMutations()
	sources := make([]string, len(mutations))
	for i, mutation := range mutations {
		sources[i], err = blankOriginApply(root, mutation)
		if err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("checked %d mutation anchors", len(mutations))
	scratch := t.TempDir()
	cache := t.TempDir()
	overlay := blankOriginOverlay(t, root, scratch, blankOriginMutation{}, "")
	output, code := blankOriginChild(t, root, cache, overlay)
	baseline := blankOriginRows(output)
	if code != 0 || len(baseline) != 74 {
		t.Fatalf("guard rows: exit %d\n%s", code, output)
	}
	for row, status := range baseline {
		if status != "PASS" {
			t.Fatalf("%s: got %s, want PASS\n%s", row, status, output)
		}
	}
	for i, mutation := range mutations {
		t.Run(mutation.name, func(t *testing.T) {
			overlay := blankOriginOverlay(t, root, scratch, mutation, sources[i])
			output, code := blankOriginChild(t, root, cache, overlay)
			if code != 1 {
				t.Errorf("guard rows: exit %d, want 1", code)
			}
			blankOriginCheck(t, mutation, baseline, blankOriginRows(output))
			if t.Failed() {
				t.Log(output)
			}
		})
	}
}
