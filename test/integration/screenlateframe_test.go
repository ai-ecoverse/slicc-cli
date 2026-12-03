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
	screenLateConn      = "internal/caps/screen/record.go"
	screenLateStream    = "internal/link/stream.go"
	screenLateHold      = "test/integration/testdata/screenlateframe/hold.go"
	screenLateHoldDest  = "internal/link/late_frame_hold.go"
	screenLateCheck     = "CheckFrame(f, jpeg, *target, b.frameSeq, limits)"
	screenLateLapse     = "\t\tcase errors.Is(e, ErrAccess) && conn.begun:\n\t\t\tif b.takeStream(s, generation) {\n\t\t\t\t_ = s.Reset(\"ETIMEDOUT\")\n\t\t\t}\n"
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
	"TestScreenLateFrameRevokeBeforeEnqueueAdmitsNothing",
	"TestScreenLateFrameHeldAtLockNotForwarded",
	"TestScreenLateFrameHeldForBufferRoomNotForwarded",
	"TestScreenLateFrameHeldWithoutCreditStalls",
	"TestScreenLateFrameRevokeBeforeLaterChunkAdmitsNothing",
	"TestScreenLateFrameHeldAtStreamLockNotForwarded",
	"TestScreenLateFrameRevokeNotBlockedByStreamLock",
	"TestScreenLateFrameStalledWriterKeepsReplacement",
	"TestScreenLateFrameSCTPLockRevokeAdmitsNothing",
	"TestScreenLateFrameSCTPLockPastDeadlineNotAdmitted",
	"TestScreenLateFrameSCTPLockOverAgeNotAdmitted",
	"TestScreenLateFrameStalledWriterKeepsPendingReplacement",
	"TestScreenLateFrameRevokeMidRecordResetsAccess",
	"TestScreenLateFrameLapseBeforeFirstChunkKeepsStream",
	"TestScreenLateFrameLapseMidRecordResetsTimeout",
	"TestScreenLateFrameLapseRecoveredWritesNoTail",
	"TestScreenLateFrameLapseDetachesBeforeReset",
}

type screenLateEdit struct{ file, anchor, to string }

type screenLateMutant struct {
	name  string
	edits []screenLateEdit
	red   []string
}

var screenLateIncidental = map[string][]string{"CommitGenerationUnchecked": screenLateRed("SCTPLockRevokeAdmitsNothing")}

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
		{"AgedPastDecision", []screenLateEdit{broker("\tif time.Since(started) > holdLimit {\n\t\tb.mu.Unlock()\n\t\treturn nil\n\t}\n", "")}, screenLateRed("AgedAuthorizedNotForwarded", "HeldAtLockNotForwarded")},
		{"SendAgeRemoved", []screenLateEdit{{screenLateConn, "!c.begun && time.Since(c.started) > holdLimit", "false"}}, screenLateRed("HeldForBufferRoomNotForwarded", "HeldWithoutCreditStalls", "HeldAtStreamLockNotForwarded", "SCTPLockOverAgeNotAdmitted")},
		{"AgeSampledAtRead", []screenLateEdit{{screenLateTransport, "r.header, r.started)", "r.header, func() time.Time {\n\t\t\tif time.Since(r.started) > 500*time.Millisecond {\n\t\t\t\treturn r.started\n\t\t\t}\n\t\t\treturn time.Now().Add(time.Hour)\n\t\t}())"}}, screenLateRed("HeldAtLockNotForwarded", "HeldForBufferRoomNotForwarded", "HeldAtStreamLockNotForwarded", "SCTPLockOverAgeNotAdmitted")},
		{"HeldDropsWithoutCredit", []screenLateEdit{{screenLateStream, "\tcase len(p) > Window-s.outstanding:\n\t\treturn false, nil\n\t}\n\tif commit != nil {\n\t\tif e := commit(); e != nil {\n\t\t\treturn false, e\n\t\t}\n\t}\n", "\t}\n\tif commit != nil {\n\t\tif e := commit(); e != nil {\n\t\t\treturn false, e\n\t\t}\n\t}\n\tif len(p) > Window-s.outstanding {\n\t\treturn false, nil\n\t}\n"}}, screenLateRed("HeldWithoutCreditStalls", "SCTPLockOverAgeNotAdmitted")},
		{"HeldResets", []screenLateEdit{broker("\t\tcase errors.Is(e, errHeld), errors.Is(e, ErrAccess):\n", "\t\tcase errors.Is(e, ErrAccess):\n")}, screenLateRed("HeldForBufferRoomNotForwarded", "HeldAtStreamLockNotForwarded", "SCTPLockOverAgeNotAdmitted")},
		{"CommitGenerationUnchecked", []screenLateEdit{{screenLateConn, "c.b.generation.Load() != c.generation || ", ""}}, screenLateRed("RevokeBeforeEnqueueAdmitsNothing", "RevokeBeforeLaterChunkAdmitsNothing", "RevokeMidRecordResetsAccess")},
		{"CommitBeforeStreamLock", []screenLateEdit{{screenLateStream, "\tif !s.mu.TryLock() {\n\t\treturn false, nil\n\t}\n\tdefer s.mu.Unlock()\n\treturn s.tryWriteLocked(p, commit)\n", "\tif e := commit(); e != nil {\n\t\treturn false, e\n\t}\n\ts.mu.Lock()\n\tdefer s.mu.Unlock()\n\treturn s.tryWriteLocked(p, nil)\n"}}, screenLateRed("HeldWithoutCreditStalls", "HeldAtStreamLockNotForwarded", "SCTPLockOverAgeNotAdmitted")},
		{"SendUnderBrokerLock", []screenLateEdit{
			{screenLateConn, "\treturn c.s.TryWriteCommit(p, c.commit)\n", "\tc.b.mu.Lock()\n\tdefer c.b.mu.Unlock()\n\treturn c.s.TryWriteCommit(p, c.commit)\n"},
			{screenLateConn, "func (c *frameConn) commit() error {\n\tc.b.mu.Lock()\n\tdefer c.b.mu.Unlock()\n", "func (c *frameConn) commit() error {\n"},
			{screenLateStream, "\tif !s.mu.TryLock() {\n\t\treturn false, nil\n\t}\n", "\ts.mu.Lock()\n"},
		}, screenLateRed("RevokeNotBlockedByStreamLock", "SCTPLockRevokeAdmitsNothing")},
		{"AdmitDeadlineUnchecked", []screenLateEdit{{screenLateConn, "\tif c.expired() {\n\t\treturn os.ErrDeadlineExceeded\n\t}\n", ""}}, screenLateRed("SCTPLockPastDeadlineNotAdmitted")},
		{"StallOwnerUnchecked", []screenLateEdit{broker("\tif !b.ownsLocked(grant) {\n", "\tif grant == nil {\n")}, screenLateRed("StalledWriterKeepsReplacement", "StalledWriterKeepsPendingReplacement")},
		{"RevokeResetsTimeout", []screenLateEdit{broker("go func() { _ = s.Reset(code) }()", "go func() { _ = s.Reset(\"ETIMEDOUT\") }()")}, screenLateRed("SCTPLockRevokeAdmitsNothing", "RevokeMidRecordResetsAccess")},
		{"LapseResetRemoved", []screenLateEdit{broker(screenLateLapse, "")}, screenLateRed("LapseMidRecordResetsTimeout", "LapseRecoveredWritesNoTail", "LapseDetachesBeforeReset")},
		{"LapseResetUngated", []screenLateEdit{broker("generation != b.generation.Load() || b.active != s", "b.active != s")}, screenLateRed("RevokeMidRecordResetsAccess")},
		{"LapseResetsUnbegun", []screenLateEdit{broker("errors.Is(e, ErrAccess) && conn.begun:", "errors.Is(e, ErrAccess):")}, screenLateRed("LapseBeforeFirstChunkKeepsStream")},
		{"LapseResetsAccess", []screenLateEdit{broker(screenLateLapse, strings.Replace(screenLateLapse, "ETIMEDOUT", "EACCES", 1))}, screenLateRed("LapseMidRecordResetsTimeout", "LapseDetachesBeforeReset")},
		{"LapseResetBeforeDetach", []screenLateEdit{broker("\t\t\tif b.takeStream(s, generation) {\n\t\t\t\t_ = s.Reset(\"ETIMEDOUT\")\n\t\t\t}\n", "\t\t\tif generation == b.generation.Load() {\n\t\t\t\t_ = s.Reset(\"ETIMEDOUT\")\n\t\t\t\tb.clearStream(s)\n\t\t\t}\n")}, screenLateRed("LapseDetachesBeforeReset")},
		{"StallResetsAccess", []screenLateEdit{broker("b.revokeGrant(\"stalled\", \"ETIMEDOUT\", generation.binding)", "b.revokeGrant(\"stalled\", \"EACCES\", generation.binding)")}, screenLateRed("SCTPLockPastDeadlineNotAdmitted")},
		{"StallUnscoped", []screenLateEdit{broker("b.revokeGrant(\"stalled\", \"ETIMEDOUT\", generation.binding)", "b.Revoke(\"stalled\")")}, screenLateRed("StalledWriterKeepsReplacement", "SCTPLockPastDeadlineNotAdmitted", "StalledWriterKeepsPendingReplacement")},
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
		{"TrimmedWireHeader", []screenLateEdit{{screenLateConn, "header: h, body: body", "header: bytes.TrimSpace(h), body: body"}}, screenLateRed("WireHeaderOneOverCloses")},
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
	replace := map[string]string{filepath.Join(root, screenLateDest): filepath.Join(root, screenLateFixture), filepath.Join(root, screenLateHoldDest): filepath.Join(root, screenLateHold)}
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
				if slices.Contains(screenLateIncidental[m.name], row) && (results[row] == "PASS" || results[row] == "FAIL") {
					continue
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
