//go:build !windows

package integration

import (
	"context"
	"encoding/json"
	"errors"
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
	screenLateFixture   = "test/integration/testdata/screenlateframe/regression.go"
	screenLateDest      = "internal/caps/screen/late_frame_test.go"
	screenLateBroker    = "internal/caps/screen/broker.go"
	screenLateTransport = "internal/caps/screen/transport.go"
	screenLateCheck     = "CheckFrame(f, jpeg, *target, b.frameSeq, limits)"
	screenLateRecord    = "\t\tb.revoked, b.revokedLimits, b.revokedUntil = b.binding, b.limits, invalidation.until\n"
)

var screenLateRows = []string{
	"TestScreenLateFrameBeforeRevokedReply",
	"TestScreenLateFrameAfterRevokedReply",
	"TestScreenLateFrameInsideTheFrameDecision",
	"TestScreenLateFrameAgedAuthorizedNotForwarded",
	"TestScreenLateFrameAfterNewGrantCloses",
	"TestScreenLateFrameForAnotherBindingCloses",
	"TestScreenLateFrameAgedForAnotherBindingCloses",
	"TestScreenLateFrameAfterConfirmationWindowCloses",
	"TestScreenLateFrameWindowStartsAtFirstInvalidation",
	"TestScreenLateFrameMalformedCloses",
	"TestScreenLateFrameCaseVariantKeyCloses",
	"TestScreenLateFrameHeaderOverLimitCloses",
	"TestScreenLateFrameBodyOverLimitCloses",
	"TestScreenLateFrameReplayCloses",
	"TestScreenLateFrameOverlappingRevokesAndRegrant",
	"TestScreenLateFrameWireHeaderAtLimit",
	"TestScreenLateFrameWireHeaderOneOverCloses",
}

type screenLateEdit struct{ file, anchor, to string }

type screenLateMutant struct {
	name  string
	edits []screenLateEdit
	red   []string
}

func screenLateRed(names ...string) []string {
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = "TestScreenLateFrame" + n
	}
	return out
}

func screenLateMutants() []screenLateMutant {
	broker := func(anchor, to string) screenLateEdit { return screenLateEdit{screenLateBroker, anchor, to} }
	discarded := screenLateRed("BeforeRevokedReply", "AfterRevokedReply", "InsideTheFrameDecision", "OverlappingRevokesAndRegrant", "WireHeaderAtLimit")
	echo := screenLateRed("BeforeRevokedReply", "AfterRevokedReply", "AfterNewGrantCloses", "ForAnotherBindingCloses", "AgedForAnotherBindingCloses", "AfterConfirmationWindowCloses", "MalformedCloses", "CaseVariantKeyCloses", "HeaderOverLimitCloses", "BodyOverLimitCloses", "ReplayCloses", "OverlappingRevokesAndRegrant", "WireHeaderAtLimit", "WireHeaderOneOverCloses")
	return []screenLateMutant{
		{"DiscardRemoved", []screenLateEdit{{screenLateTransport, "e != nil && !errors.Is(e, errLate)", "e != nil"}}, discarded},
		{"RevokedNotRecorded", []screenLateEdit{broker(screenLateRecord, "")}, screenLateRed("BeforeRevokedReply", "AfterRevokedReply", "OverlappingRevokesAndRegrant", "WireHeaderAtLimit")},
		{"RefuseAfterCommit", []screenLateEdit{
			broker("\tauthorized := b.authorized == nil || b.authorized()\n\tgeneration := b.generation.Load()\n\tif !authorized || !generation.enabled() || b.binding == nil || b.closed.Load() {\n", "\tgeneration := b.generation.Load()\n\tif !generation.enabled() || b.binding == nil || b.closed.Load() || !(b.authorized == nil || b.authorized()) {\n"),
			broker("\tb.frameAt = now\n\tb.tokens -= float64(len(jpeg))\n", "\tif generation != b.generation.Load() {\n\t\tb.mu.Unlock()\n\t\treturn ErrAccess\n\t}\n\tb.frameAt = now\n\tb.tokens -= float64(len(jpeg))\n"),
		}, screenLateRed("InsideTheFrameDecision")},
		{"AgeDropFirst", []screenLateEdit{{screenLateTransport, "\t\tif e = c.broker.frame(", "\t\tif time.Since(r.started) > 500*time.Millisecond {\n\t\t\tcontinue\n\t\t}\n\t\tif e = c.broker.frame("}}, screenLateRed("AgedAuthorizedNotForwarded", "AgedForAnotherBindingCloses")},
		{"AgedForwarded", []screenLateEdit{broker("\tif aged {\n\t\tb.mu.Unlock()\n\t\treturn nil\n\t}\n", "")}, screenLateRed("AgedAuthorizedNotForwarded")},
		{"AnyBinding", []screenLateEdit{broker(screenLateCheck, "CheckFrame(f, jpeg, f.Binding, b.frameSeq, limits)")}, screenLateRed("ForAnotherBindingCloses", "AgedForAnotherBindingCloses")},
		{"NoWindow", []screenLateEdit{broker("!time.Now().Before(until)", "until.IsZero()")}, screenLateRed("AfterConfirmationWindowCloses", "WindowStartsAtFirstInvalidation")},
		{"DeadlineAtDetach", []screenLateEdit{broker(screenLateRecord, "\t\tb.revoked, b.revokedLimits, b.revokedUntil = b.binding, b.limits, time.Now().Add(LeaseMillis*time.Millisecond)\n")}, screenLateRed("WindowStartsAtFirstInvalidation")},
		{"LateChecksSkipped", []screenLateEdit{broker("\tif e := "+screenLateCheck+"; e != nil {\n\t\treturn e\n\t}\n", "")}, screenLateRed("ForAnotherBindingCloses", "AgedForAnotherBindingCloses", "MalformedCloses", "BodyOverLimitCloses", "ReplayCloses")},
		{"NoCanonicalKeys", []screenLateEdit{broker(" || !canonicalFrame(header)", "")}, screenLateRed("CaseVariantKeyCloses")},
		{"NoHeaderLimit", []screenLateEdit{broker(" || len(header) > limits.HeaderBytes", "")}, screenLateRed("HeaderOverLimitCloses", "WireHeaderOneOverCloses")},
		{"GrantLimitsIgnored", []screenLateEdit{broker(screenLateCheck, "CheckFrame(f, jpeg, *target, b.frameSeq, DefaultLimits())")}, screenLateRed("BodyOverLimitCloses")},
		{"UnownedDetach", []screenLateEdit{
			broker(" else if invalidation.binding != b.generation.Load().binding {\n\t\tb.mu.Unlock()\n\t\treturn false\n\t}", ""),
			broker("if had {\n"+screenLateRecord, "if had && invalidation.binding == b.binding {\n"+screenLateRecord),
		}, screenLateRed("OverlappingRevokesAndRegrant")},
		{"TrimmedWireHeader", []screenLateEdit{{"internal/caps/screen/record.go", "header: h, body: body", "header: bytes.TrimSpace(h), body: body"}}, screenLateRed("WireHeaderOneOverCloses")},
		{"ExclusiveHeaderLimit", []screenLateEdit{broker("len(header) > limits.HeaderBytes", "len(header) >= limits.HeaderBytes")}, screenLateRed("WireHeaderAtLimit")},
		{"SlowDiscardRemoved", []screenLateEdit{{screenLateTransport, "e != nil && !errors.Is(e, errLate) {", "e != nil {\n\t\t\ttime.Sleep(100 * time.Millisecond)"}}, discarded},
		{"DiscardReaderExits", []screenLateEdit{{screenLateTransport, "e != nil && !errors.Is(e, errLate) {", "errors.Is(e, errLate) {\n\t\t\treturn\n\t\t} else if e != nil {"}}, discarded},
		{"FreshCLIRevokeRemoved", []screenLateEdit{{screenLateFixture, "\tb.Revoke(\"stopped\")\n", ""}}, screenLateRed("OverlappingRevokesAndRegrant")},
		{"DoubleRevokedReply", []screenLateEdit{{screenLateTransport, "reply.Session = m.Session\n\t\treturn c.queue(reply)", "reply.Session = m.Session\n\t\treturn c.queue(reply) && c.queue(reply)"}}, echo},
		{"NullSessionReply", []screenLateEdit{{screenLateTransport, "reply.Session = m.Session", "reply.Session = nil"}}, echo},
		{"ReplayAccepted", []screenLateEdit{broker(screenLateCheck, "CheckFrame(f, jpeg, *target, \"0\", limits)")}, screenLateRed("ReplayCloses")},
	}
}

var screenLateResult = regexp.MustCompile(`(?m)^--- (PASS|FAIL|SKIP): (TestScreenLateFrame\w+) \(`)

func screenLateRun() string {
	return "^(" + strings.Join(screenLateRows, "|") + ")$"
}

func screenLateChild(t *testing.T, root, scratch, name string, edits []screenLateEdit) (map[string]string, int, string) {
	t.Helper()
	replace := map[string]string{filepath.Join(root, screenLateDest): filepath.Join(root, screenLateFixture)}
	sources := map[string]string{}
	for _, edit := range edits {
		source, ok := sources[edit.file]
		if !ok {
			data, err := os.ReadFile(filepath.Join(root, edit.file))
			if err != nil {
				t.Fatal(err)
			}
			source = string(data)
		}
		if strings.Count(source, edit.anchor) != 1 {
			t.Fatalf("%s: anchor %q in %s must occur exactly once", name, edit.anchor, edit.file)
		}
		sources[edit.file] = strings.Replace(source, edit.anchor, edit.to, 1)
	}
	for file, source := range sources {
		path := filepath.Join(scratch, name+"-"+filepath.Base(file))
		if err := os.WriteFile(path, []byte(source), 0o600); err != nil {
			t.Fatal(err)
		}
		if file == screenLateFixture {
			file = screenLateDest
		}
		replace[filepath.Join(root, file)] = path
	}
	overlay, err := json.Marshal(map[string]any{"Replace": replace})
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(scratch, name+".json")
	if err = os.WriteFile(file, overlay, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	command := exec.CommandContext(ctx, "go", "test", "-count=1", "-overlay", file, "-v", "-run", screenLateRun(), "./internal/caps/screen")
	command.Dir = root
	output, err := command.CombinedOutput()
	code := 0
	var exit *exec.ExitError
	if errors.As(err, &exit) && ctx.Err() == nil {
		code = exit.ExitCode()
	} else if err != nil {
		t.Fatalf("%s: %v\n%s", name, err, output)
	}
	results := map[string]string{}
	for _, match := range screenLateResult.FindAllStringSubmatch(string(output), -1) {
		results[match[2]] = match[1]
	}
	if len(results) != len(screenLateRows) {
		t.Fatalf("%s: %d rows, exit %d\n%s", name, len(results), code, output)
	}
	return results, code, string(output)
}

func TestScreenLateFrameRowsAndMutants(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	scratch := t.TempDir()
	results, code, output := screenLateChild(t, root, scratch, "baseline", nil)
	if code != 0 {
		t.Fatalf("baseline: exit %d, want 0\n%s", code, output)
	}
	for _, row := range screenLateRows {
		if results[row] != "PASS" {
			t.Fatalf("%s: got %q, want PASS\n%s", row, results[row], output)
		}
	}
	slots := make(chan struct{}, 4)
	for _, m := range screenLateMutants() {
		t.Run(m.name, func(t *testing.T) {
			t.Parallel()
			slots <- struct{}{}
			defer func() { <-slots }()
			results, code, output := screenLateChild(t, root, scratch, m.name, m.edits)
			if code != 1 {
				t.Errorf("exit %d, want 1", code)
			}
			for _, row := range screenLateRows {
				want := "PASS"
				if slices.Contains(m.red, row) {
					want = "FAIL"
				}
				if results[row] != want {
					t.Errorf("%s: got %q, want %s", row, results[row], want)
				}
			}
			if t.Failed() {
				t.Log(output)
			}
		})
	}
}
