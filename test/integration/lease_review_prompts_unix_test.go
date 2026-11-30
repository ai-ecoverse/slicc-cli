//go:build !windows

package integration

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const reviewPromptLeaves = "EOFAtBrowser EOFAtHub EOFAtJoinURL EOFAtLabel EOFAtRequesterPin FingerprintWrite JoinHostNotCanonical Order PinConflict"

const (
	reviewPinBlock = "\tpin, e := leaseDevice(hub)\n\tif e != nil {\n\t\treturn \"\", e\n\t}\n\tif _, e = fmt.Fprintf(cp.out, \"Broker SHA-256 fingerprint for %s: %s\\n\", hub, pin); e != nil {\n\t\treturn \"\", errors.New(\"could not show the broker fingerprint; nothing was dialed\")\n\t}\n\tif _, e = fmt.Fprintln(cp.out, \"Nothing has been dialed yet. Give this fingerprint to the requester over a channel you trust; the requester pins this broker with it.\"); e != nil {\n\t\treturn \"\", errors.New(\"could not show the broker fingerprint; nothing was dialed\")\n\t}\n"
	reviewAskBlock = "\trequesterPrompt := \"Requester's DTLS SHA-256 fingerprint, as the requester gave it to you over a channel you trust (not from the hub): \"\n\tif _, e = fmt.Fprint(cp.out, requesterPrompt); e != nil {\n\t\treturn \"\", errors.New(\"could not show the requester fingerprint prompt; nothing was dialed\")\n\t}\n"
)

func reviewPromptRun(t *testing.T, root, lease string) ([]byte, error) {
	t.Helper()
	scratch := t.TempDir()
	replacements := map[string]string{filepath.Join(root, leaseReviewTable.file): filepath.Join(root, leaseReviewTable.regress)}
	for dest, src := range leaseReviewTable.extra {
		replacements[filepath.Join(root, dest)] = filepath.Join(root, src)
	}
	if lease != "" {
		dst := filepath.Join(scratch, "lease.go")
		if err := os.WriteFile(dst, []byte(lease), 0600); err != nil {
			t.Fatal(err)
		}
		replacements[filepath.Join(root, "cmd/slicc/lease.go")] = dst
	}
	data, err := json.Marshal(map[string]any{"Replace": replacements})
	if err != nil {
		t.Fatal(err)
	}
	overlay := filepath.Join(scratch, "overlay.json")
	if err := os.WriteFile(overlay, data, 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "test", "-json", "-count=1", "-overlay", overlay, "-run", "^TestLeaseReviewPrompts$", "./cmd/slicc")
	cmd.Dir = root
	return cmd.CombinedOutput()
}

func reviewPromptOutcomes(t *testing.T, output []byte, err error) map[string]string {
	t.Helper()
	leaves := map[string]string{}
	ran := map[string]bool{}
	s := bufio.NewScanner(bytes.NewReader(output))
	s.Buffer(make([]byte, 4096), 2<<20)
	for s.Scan() {
		var ev struct{ Action, Test, Output string }
		if json.Unmarshal(s.Bytes(), &ev) != nil {
			t.Fatalf("not go test JSON: %s\n%s", s.Bytes(), output)
		}
		if strings.Contains(ev.Output, "panic:") || strings.Contains(ev.Output, "DATA RACE") || strings.Contains(ev.Output, "[build failed]") {
			t.Fatalf("unclean child run\n%s", output)
		}
		parent, leaf, ok := strings.Cut(ev.Test, "/")
		if !ok || parent != "TestLeaseReviewPrompts" || strings.Contains(leaf, "/") {
			continue
		}
		switch ev.Action {
		case "run":
			ran[leaf] = true
		case "pass", "fail", "skip":
			if _, dup := leaves[leaf]; dup || !ran[leaf] {
				t.Fatalf("leaf %s: outcome without a single run\n%s", leaf, output)
			}
			leaves[leaf] = ev.Action
		}
	}
	if s.Err() != nil {
		t.Fatal(s.Err())
	}
	names := make([]string, 0, len(leaves))
	reds := 0
	for name, outcome := range leaves {
		names = append(names, name)
		switch outcome {
		case "fail":
			reds++
		case "pass":
		default:
			t.Fatalf("leaf %s ended %s\n%s", name, outcome, output)
		}
	}
	slices.Sort(names)
	if strings.Join(names, " ") != reviewPromptLeaves {
		t.Fatalf("leaves %v, want exactly %s\n%s", names, reviewPromptLeaves, output)
	}
	var exit *exec.ExitError
	if reds == 0 && err != nil || reds > 0 && (!errors.As(err, &exit) || exit.ExitCode() != 1) {
		t.Fatalf("child result %v with %d red leaves\n%s", err, reds, output)
	}
	return leaves
}

func TestSignedLeaseReviewPromptMutants(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	if root, err = filepath.EvalSymlinks(root); err != nil {
		t.Fatal(err)
	}
	bin, err := os.ReadFile(binary)
	if err != nil {
		t.Fatal(err)
	}
	head, err := exec.Command("git", "-C", root, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(bin)
	t.Logf("ci-proof artifact=slicc source=build root=none sha256=%s head=%s", hex.EncodeToString(sum[:]), strings.TrimSpace(string(head)))
	src, err := os.ReadFile(filepath.Join(root, "cmd/slicc/lease.go"))
	if err != nil {
		t.Fatal(err)
	}
	mutants := []struct {
		name, from, to string
		named          []string
	}{
		{"ReorderPrompts", reviewPinBlock + reviewAskBlock, reviewAskBlock + reviewPinBlock, []string{"Order"}},
		{"WrongPinSlot", "if e := pairPin(label, strings.TrimSpace(string(requesterPin))); e != nil {", "_ = requesterPin\n\tif e := pairPin(label, pin); e != nil {", []string{"PinConflict"}},
	}
	for _, m := range mutants {
		if n := strings.Count(string(src), m.from); n != 1 {
			t.Fatalf("mutant %s anchor appears %d times in cmd/slicc/lease.go", m.name, n)
		}
	}
	out, err := reviewPromptRun(t, root, "")
	for leaf, outcome := range reviewPromptOutcomes(t, out, err) {
		if outcome != "pass" {
			t.Fatalf("baseline leaf %s ended %s\n%s", leaf, outcome, out)
		}
	}
	for _, m := range mutants {
		t.Run(m.name, func(t *testing.T) {
			t.Parallel()
			out, err := reviewPromptRun(t, root, strings.Replace(string(src), m.from, m.to, 1))
			var red, named, incidental []string
			for leaf, outcome := range reviewPromptOutcomes(t, out, err) {
				if outcome != "fail" {
					continue
				}
				red = append(red, leaf)
				if slices.Contains(m.named, leaf) {
					named = append(named, leaf)
				} else {
					incidental = append(incidental, leaf)
				}
			}
			for _, s := range [][]string{red, named, incidental} {
				slices.Sort(s)
			}
			t.Logf("ci-proof mutant=%s group=TestLeaseReviewPrompts red=%v named=%v incidental=%v", m.name, red, named, incidental)
			for _, want := range m.named {
				if !slices.Contains(named, want) {
					t.Errorf("named leaf %s survived mutant %s\n%s", want, m.name, out)
				}
			}
		})
	}
}
