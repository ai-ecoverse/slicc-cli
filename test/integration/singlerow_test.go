package integration

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"testing"
)

func requireSingleRowFailure(t *testing.T, ctx context.Context, row string, output []byte, err error) {
	t.Helper()
	var exit *exec.ExitError
	log := string(output)
	if ctx.Err() != nil || !errors.As(err, &exit) || exit.ExitCode() != 1 || strings.Contains(log, "panic:") || strings.Contains(log, "[build failed]") || strings.Contains(log, "DATA RACE") {
		t.Fatalf("%s did not run to assertion failure: %v\n%s", row, err, log)
	}
	leafFailures := 0
	for line := range strings.SplitSeq(log, "\n") {
		f := strings.Fields(line)
		if len(f) < 3 || f[0] != "---" {
			continue
		}
		if f[1] != "FAIL:" || (f[2] != row && !strings.HasPrefix(row, f[2]+"/")) {
			t.Fatalf("unexpected test outcome for %s: %s", row, line)
		}
		if f[2] == row {
			leafFailures++
		}
	}
	if leafFailures != 1 {
		t.Fatalf("want exactly one assertion failure at %s, got %d\n%s", row, leafFailures, log)
	}
}
