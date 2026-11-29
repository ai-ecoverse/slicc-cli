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
	const nav = "navguard.go"
	const setup = "conformance.go"
	const bound = "\t\tif nt.originReads >= maxOriginReads {\n"
	return []blankOriginMutation{
		{
			name:   "SessionCommandCheck",
			file:   nav,
			anchor: "\t\tif g.originUnprovenLocked(nt) {\n\t\t\treturn refusedGuard + \": \" + refusedUnproven\n\t\t}\n",
			named:  []string{"Command/unconfirmed", "SecondSession/auto-attach"},
			incidental: []string{
				"SetupOutcome/unreadable-frame",
				"ClientCommit/client-first", "ClientCommit/confirm-frame", "CommitScope/child-frame",
				"CommitScope/no-origin", "CommitScope/other-frame", "ErrorDocument/commit",
				"ErrorDocument/context", "ErrorDocument/frame-protected-origin", "ErrorDocument/ordinary-proof",
				"ErrorDocument/protected-unreachable", "ErrorRecovery/blank", "FrameEvidence/other-frame",
				"ReadBound/blank-url", "SessionEvents/nested-attach-and-detach", "WaitingForDebugger/non-waiting-resume",
				"WaitingForDebugger/resume",
			},
		},
		{
			name:        "FailedGuardClassification",
			file:        nav,
			anchor:      "return nt != nil && nt.blankAnnounced && !nt.originProof && !nt.failed",
			replacement: "return nt != nil && nt.blankAnnounced && !nt.originProof",
			named:       []string{"SetupOutcome/enable-error", "SetupOutcome/idle-bound"},
		},
		{
			name:   "BrowserAttachCheck",
			file:   "guard_page.go",
			anchor: "\tif c.method == \"Target.attachToTarget\" && k == \"targetId\" && g.originUnprovenLocked(g.navTargets[s]) {\n\t\treturn refusedGuard + \": \" + refusedUnproven\n\t}\n",
			named:  []string{"Attach/unconfirmed"},
			incidental: []string{
				"SetupOutcome/unreadable-frame",
				"ErrorDocument/frame-read", "ReadBound/empty-url",
			},
		},
		{
			name:   "BrowserAttachWait",
			file:   "unknown.go",
			anchor: "\tif c.method == \"Target.attachToTarget\" && nt != nil && nt.blankAnnounced && !nt.done && !g.targetProtectedLocked(id) {\n\t\treturn nt.ready\n\t}\n",
			named:  []string{"AttachWait/setup"},
			incidental: []string{
				"LeaseOrder/context-during-runtime-enable",
			},
		},
		{
			name: "SessionEventCheck", file: "guard_browser.go",
			anchor:      "\tif v, handled := g.unprovenSessionEventLocked(&m, data); handled {\n\t\treturn v\n\t}\n",
			named:       []string{"Events/unconfirmed", "ClientCommit/client-first"},
			replacement: "",
			incidental: []string{
				"SecondSession/auto-attach", "SessionEvents/nested-attach-and-detach",
			},
		},
		{
			name: "SetupFrameRead", file: "conformance.go",
			anchor:      "\t\tif !nt.historyLocked && state == historyClean && url != \"\" && !unproven {\n",
			named:       []string{"Ordinary", "Frame/frame-tree", "FrameEvidence/target-info-url"},
			replacement: "\t\tif !nt.historyLocked && state == historyClean && url != \"\" {\n",
			incidental: []string{
				"Attach/ordinary", "AttachWait/ordinary", "AttachWait/setup",
				"ClientCommit/ordinary", "Command/ordinary", "Commit/ordinary",
				"CommitScope/ordinary", "Context/ordinary", "Destroyed/ordinary",
				"Destroyed/pending-frame", "Destroyed/protected-frame", "ErrorDocument/ordinary",
				"Events/ordinary", "Frame/ordinary", "FrameEvidence/ordinary",
				"FrameSequence/ordinary", "FrameSequence/ordinary-then-protected", "FrameSequence/protected-then-ordinary",
				"InFlight/ordinary", "LeaseOrder/ordinary", "Opaque/empty-scheme",
				"Opaque/null", "Opaque/ordinary", "ProtectedCommit/ordinary",
				"ProtectedFrame/ordinary", "ProtectedFrame/protected-frame", "ProtectedTarget/ordinary",
				"ProvenReadBudget/context-during-read", "ProvenReadBudget/ordinary", "ReadBound/blank-url",
				"ReadBound/ordinary", "SecondSession/ordinary", "SessionEvents/ordinary",
				"StickyProof/ordinary", "WaitingForDebugger/ordinary", "WaitingForDebugger/resume",
			},
		},
		{
			name:        "AnnouncementEvidence",
			file:        nav,
			anchor:      "\t\tnt.blankAnnounced = true\n",
			replacement: "\t\tnt.blankAnnounced = true\n\t\tnt.originProof = true\n",
			named:       []string{"Command/unconfirmed", "Attach/unconfirmed", "Events/unconfirmed"},
			incidental: []string{
				"SetupOutcome/unreadable-frame",
				"Attach/ordinary", "AttachWait/ordinary", "AttachWait/setup",
				"ClientCommit/client-first", "ClientCommit/confirm-frame", "ClientCommit/ordinary",
				"Command/ordinary", "Commit/ordinary", "CommitScope/child-frame",
				"CommitScope/no-origin", "CommitScope/ordinary", "CommitScope/other-frame",
				"Context/ordinary", "Destroyed/ordinary", "Destroyed/pending-frame",
				"Destroyed/protected-frame", "ErrorDocument/commit", "ErrorDocument/context",
				"ErrorDocument/frame-protected-origin", "ErrorDocument/frame-read", "ErrorDocument/ordinary",
				"ErrorDocument/ordinary-proof", "ErrorDocument/protected-unreachable", "ErrorRecovery/blank",
				"Events/ordinary", "Frame/frame-tree", "Frame/ordinary",
				"FrameEvidence/ordinary", "FrameEvidence/other-frame", "FrameEvidence/target-info-url",
				"FrameSequence/ordinary", "FrameSequence/ordinary-then-protected", "FrameSequence/protected-then-ordinary",
				"InFlight/ordinary", "InFlight/protected-document", "LeaseOrder/ordinary",
				"Opaque/ordinary", "Ordinary", "ProtectedCommit/ordinary",
				"ProtectedCommit/protected-origin", "ProtectedCommit/protected-url", "ProtectedFrame/ordinary",
				"ProtectedFrame/protected-frame", "ProtectedTarget/ordinary", "ProvenReadBudget/context-during-read",
				"ProvenReadBudget/ordinary", "ReadBound/blank-url", "ReadBound/empty-url",
				"ReadBound/ordinary", "SecondSession/auto-attach", "SecondSession/ordinary",
				"SessionEvents/nested-attach-and-detach", "SessionEvents/ordinary", "SessionEvents/received-message",
				"StickyProof/ordinary", "WaitingForDebugger/non-waiting-resume", "WaitingForDebugger/ordinary",
				"WaitingForDebugger/resume",
			},
		},
		{
			name: "FrameOriginClassification", file: "conformance.go",
			anchor:      "\t\tout.origin = *f.SecurityOrigin\n",
			replacement: "\t\tout.origin = \"://\"\n",
			named:       []string{"ProtectedFrame/protected-frame"},
			incidental: []string{
				"FrameSequence/ordinary-then-protected",
			},
		},
		{
			name: "CommitOriginClassification", file: "navguard.go",
			anchor:      "\tif g.o.Loaded(p.Frame.URL) || g.o.Loaded(p.Frame.SecurityOrigin) {\n\t\tif t := g.targets[nt.target]; t != nil {\n\t\t\treturn g.markLocked(t)\n\t\t}\n\t\treturn nil\n\t}\n",
			replacement: "\tif g.o.Loaded(p.Frame.URL) {\n\t\tif t := g.targets[nt.target]; t != nil {\n\t\t\treturn g.markLocked(t)\n\t\t}\n\t\treturn nil\n\t}\n",
			named:       []string{"ProtectedCommit/protected-origin"},
		},
		{
			name: "ContextEvidence", file: "contextmark.go",
			anchor:      "\tif created && nt.blankAnnounced && origin != \"\" && !chromeErrorDocument(origin) && !contextOriginProtected(g.o, origin) {\n\t\tnt.originProof = true\n\t}\n",
			named:       []string{"Context/default-context"},
			replacement: "",
			incidental: []string{
				"LeaseOrder/context-during-runtime-enable", "ProvenReadBudget/context-during-read", "StickyProof/context-destroyed",
				"StickyProof/contexts-cleared", "WaitingForDebugger/resume",
			},
		},
		{
			name: "CommitEvidence", file: "navguard.go",
			anchor:      "\tif p.Frame.URL != \"\" && p.Frame.SecurityOrigin != \"\" {\n\t\tnt.originProof = true\n\t}\n",
			named:       []string{"Commit/blank-document", "Commit/ordinary-document"},
			replacement: "",
			incidental: []string{
				"ClientCommit/client-first", "ClientCommit/confirm-frame", "CommitScope/child-frame",
				"CommitScope/no-origin", "CommitScope/other-frame", "ProtectedFrame/target-info-with-new-commit",
				"SessionEvents/received-message", "StickyProof/commit-without-origin",
			},
		},
		{
			name:        "BlankURLReadLimit",
			file:        setup,
			anchor:      bound,
			replacement: "\t\tif g.targets[nt.target].url == \"\" && nt.originReads >= maxOriginReads {\n",
			named:       []string{"ReadBound/blank-url"},
			incidental: []string{
				"SetupOutcome/unreadable-frame",
				"Attach/unconfirmed", "ClientCommit/client-first", "ClientCommit/confirm-frame",
				"Command/unconfirmed", "Commit/blank-document", "Commit/ordinary-document",
				"CommitScope/child-frame", "CommitScope/no-origin", "CommitScope/other-frame",
				"Context/default-context", "ErrorDocument/commit", "ErrorDocument/context",
				"ErrorDocument/ordinary-proof", "ErrorRecovery/blank", "Events/unconfirmed",
				"FrameEvidence/other-frame", "InFlight/protected-document", "ProtectedCommit/protected-origin",
				"ProtectedCommit/protected-url", "SecondSession/auto-attach", "SessionEvents/nested-attach-and-detach",
				"SessionEvents/received-message", "StickyProof/commit-without-origin", "StickyProof/context-destroyed",
				"StickyProof/contexts-cleared", "WaitingForDebugger/non-waiting-resume", "WaitingForDebugger/resume",
			},
		},
		{
			name:        "EmptyURLReadLimit",
			file:        setup,
			anchor:      bound,
			replacement: "\t\tif g.targets[nt.target].url != \"\" && nt.originReads >= maxOriginReads {\n",
			named:       []string{"ReadBound/empty-url"},
		},
		{
			name: "CommitProtection", file: "navguard.go",
			anchor:      "\tif g.o.Loaded(p.Frame.URL) || g.o.Loaded(p.Frame.SecurityOrigin) {\n\t\tif t := g.targets[nt.target]; t != nil {\n\t\t\treturn g.markLocked(t)\n\t\t}\n\t\treturn nil\n\t}\n",
			named:       []string{"ProtectedCommit/protected-url", "InFlight/protected-document"},
			replacement: "\tif g.o.Loaded(p.Frame.URL) || g.o.Loaded(p.Frame.SecurityOrigin) {\n\t\treturn nil\n\t}\n",
		},
		{
			name:        "ErrorCommitEvidence",
			file:        "navguard.go",
			anchor:      "\tif chromeErrorDocument(p.Frame.URL) {\n\t\treturn nil\n\t}\n",
			replacement: "",
			named:       []string{"ErrorDocument/commit"},
			incidental: []string{
				"ErrorDocument/ordinary-proof", "ErrorRecovery/blank",
			},
		},
		{
			name:        "ErrorFrameEvidence",
			file:        "conformance.go",
			anchor:      "\tif nt.blankAnnounced && status == historyClean {\n\t\tnt.originProof = true\n\t}\n",
			replacement: "\tif nt.blankAnnounced && (status == historyClean || chromeErrFresh) {\n\t\tnt.originProof = true\n\t}\n",
			named:       []string{"ErrorDocument/frame-read"},
		},
		{
			name:        "LiveOriginEvidence",
			file:        "navguard.go",
			anchor:      "\tsend = append(send, g.contextMarkNavLocked(nt, m)...)\n",
			replacement: "\tdefaultOrigin := nt.defaultOrigin\n\tsend = append(send, g.contextMarkNavLocked(nt, m)...)\n\tif nt.blankAnnounced && (defaultOrigin != \"\" && nt.defaultOrigin == \"\" || nt.commits != before) {\n\t\tnt.originProof = false\n\t}\n",
			named:       []string{"StickyProof/context-destroyed", "StickyProof/contexts-cleared", "StickyProof/commit-without-origin"},
		},
		{
			name:        "SettledResume",
			file:        "navguard.go",
			anchor:      "\treturn g.held[s.id] == nil && g.originUnprovenLocked(g.navTargets[s.target])\n",
			replacement: "\tnt := g.navTargets[s.target]\n\treturn g.held[s.id] == nil && g.originUnprovenLocked(nt) && (!s.waiting || !nt.done)\n",
			named:       []string{"WaitingForDebugger/resume"},
			incidental: []string{
				"InFlight/protected-document",
			},
		},
		{
			name:        "ReceivedMessageCheck",
			file:        "guard_browser.go",
			anchor:      "if g.sessionRefusedLocked(p.SessionID) || g.sessionOriginUnprovenLocked(p.SessionID) {",
			replacement: "if g.sessionRefusedLocked(p.SessionID) {",
			named:       []string{"SessionEvents/received-message"},
		},
		{
			name:        "FrameReplyLiveness",
			file:        "conformance.go",
			anchor:      "\tif nt.done || g.navTargets[nt.target] != nt {\n\t\treturn nil\n\t}\n",
			replacement: "",
			named:       []string{"Destroyed/pending-frame", "Destroyed/protected-frame"},
		},
		{
			name:        "ReadLimitBoundary",
			file:        "conformance.go",
			anchor:      "\t\tif nt.originReads >= maxOriginReads {\n",
			replacement: "\t\tif nt.originReads > maxOriginReads {\n",
			named:       []string{"ReadBound/blank-url", "ReadBound/empty-url"},
		},
		{
			name:        "ProvenReadAccounting",
			file:        "conformance.go",
			anchor:      "\tif nt.blankAnnounced && !nt.originProof {\n",
			replacement: "\tif nt.blankAnnounced {\n",
			named:       []string{"ProvenReadBudget/context-during-read"},
		},
		{
			name:        "CommitSession",
			file:        "navguard.go",
			anchor:      " || nt.session == \"\" || m.SessionID != nt.session",
			replacement: "",
			named:       []string{"ClientCommit/client-first", "ClientCommit/confirm-frame"},
		},
		{
			name:        "OrdinaryErrorProof",
			file:        "errorproof.go",
			anchor:      "\tif nt := g.navTargets[id]; st == errorProofOrdinary && nt != nil && nt.blankAnnounced {\n\t\tnt.originProof = true\n\t}\n",
			replacement: "",
			named:       []string{"ErrorDocument/ordinary-proof"},
		},
		{
			name:        "FrameReadCommitSequence",
			file:        "conformance.go",
			anchor:      "\tif nt.blankAnnounced && nt.commits != issued {\n\t\treturn g.deferInitialLocked(nt)\n\t}\n",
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
			anchor:      "\t\t\tif t := g.targets[nt.target]; t != nil && nt.blankAnnounced && !infoBad && !chromeErrorDocument(url) && nt.commits == asked && g.navTargets[nt.target] == nt {\n\t\t\t\treturn g.markLocked(t)\n\t\t\t}\n",
			replacement: "\t\t\tif t := g.targets[nt.target]; t != nil && nt.blankAnnounced && !infoBad && !chromeErrorDocument(url) && nt.commits == asked && g.navTargets[nt.target] == nt {\n\t\t\t\treturn nil\n\t\t\t}\n",
			named:       []string{"ProtectedFrame/target-info-url"},
		},
		{
			name:        "UnprovenResume",
			file:        "navguard.go",
			anchor:      "\treturn g.held[s.id] == nil && g.originUnprovenLocked(g.navTargets[s.target])\n",
			replacement: "\treturn false\n",
			named:       []string{"WaitingForDebugger/non-waiting-resume"},
			incidental: []string{
				"InFlight/protected-document", "ProtectedCommit/protected-origin", "ProtectedCommit/protected-url",
				"WaitingForDebugger/resume",
			},
		},
		{
			name:        "TargetInfoCommitCount",
			file:        "conformance.go",
			anchor:      "\t\t\tif t := g.targets[nt.target]; t != nil && nt.blankAnnounced && !infoBad && !chromeErrorDocument(url) && nt.commits == asked && g.navTargets[nt.target] == nt {\n\t\t\t\treturn g.markLocked(t)\n\t\t\t}\n",
			replacement: "\t\t\tif t := g.targets[nt.target]; t != nil && nt.blankAnnounced && !infoBad && !chromeErrorDocument(url) && nt.commits >= asked && g.navTargets[nt.target] == nt {\n\t\t\t\treturn g.markLocked(t)\n\t\t\t}\n",
			named:       []string{"ProtectedFrame/target-info-with-new-commit"},
		},
		{
			name:        "TargetInfoRegistration",
			file:        "conformance.go",
			anchor:      "\t\t\tif t := g.targets[nt.target]; t != nil && nt.blankAnnounced && !infoBad && !chromeErrorDocument(url) && nt.commits == asked && g.navTargets[nt.target] == nt {\n\t\t\t\treturn g.markLocked(t)\n\t\t\t}\n",
			replacement: "\t\t\tif t := g.targets[nt.target]; t != nil && nt.blankAnnounced && !infoBad && !chromeErrorDocument(url) && nt.commits == asked {\n\t\t\t\treturn g.markLocked(t)\n\t\t\t}\n",
			named:       []string{"ProtectedFrame/target-info-for-destroyed-target"},
		},
		{
			name:        "RecoveryPageEnable",
			file:        "navguard.go",
			anchor:      "var errorPageRecovery = map[string]bool{\"Page.navigate\": true, \"Page.reload\": true, \"Page.navigateToHistoryEntry\": true, \"Page.close\": true}\n",
			replacement: "var errorPageRecovery = map[string]bool{\"Page.navigate\": true, \"Page.reload\": true, \"Page.navigateToHistoryEntry\": true, \"Page.close\": true, \"Page.enable\": true}\n",
			named:       []string{"ErrorRecovery/blank"},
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
	if code != 0 || len(baseline) != 80 {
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
