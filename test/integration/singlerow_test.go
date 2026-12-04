package integration

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

var mutantFailLine = regexp.MustCompile(`(?m)^\s*--- FAIL: (\S+) \(`)

func requireMutantRed(t *testing.T, run, output string, err error) {
	t.Helper()
	if problem := mutantRedProblem(run, output, err); problem != "" {
		t.Fatalf("mutant (-run %s) %s\n%s", run, problem, output)
	}
}

func rowRun(row string) string {
	return "^" + strings.ReplaceAll(regexp.QuoteMeta(row), "/", "$/^") + "$"
}

func mutantRedProblem(run, output string, err error) string {
	var exit *exec.ExitError
	switch {
	case err == nil:
		return "passed"
	case !errors.As(err, &exit) || exit.ExitCode() != 1:
		return fmt.Sprintf("did not exit 1 from a test failure: %v", err)
	case strings.Contains(output, "[build failed]") || strings.Contains(output, "[setup failed]"):
		return "did not build, so no row ran"
	}
	segments, problem := runSegments(run)
	if problem != "" {
		return problem
	}
	for _, m := range mutantFailLine.FindAllStringSubmatch(output, -1) {
		if runSelects(segments, m[1]) {
			return ""
		}
	}
	return "printed no --- FAIL line for a row the run selects"
}

func runSegments(run string) ([]*regexp.Regexp, string) {
	var parts []string
	depth, class, start := 0, 0, 0
	for i := 0; i < len(run); i++ {
		switch run[i] {
		case '\\':
			i++
		case '[':
			class++
		case ']':
			class = max(class-1, 0)
		case '(':
			if class == 0 {
				depth++
			}
		case ')':
			if class == 0 {
				depth--
			}
		case '/':
			if class == 0 && depth == 0 {
				parts = append(parts, run[start:i])
				start = i + 1
			}
		}
	}
	parts = append(parts, run[start:])
	segments := make([]*regexp.Regexp, len(parts))
	for i, p := range parts {
		re, err := regexp.Compile(p)
		if err != nil || p == "" {
			return nil, fmt.Sprintf("has an unusable -run segment %q", p)
		}
		segments[i] = re
	}
	return segments, ""
}

func runSelects(segments []*regexp.Regexp, name string) bool {
	elements := strings.Split(name, "/")
	if len(elements) < len(segments) {
		return false
	}
	for i, re := range segments {
		if !re.MatchString(elements[i]) {
			return false
		}
	}
	return true
}

func requireSingleRowFailure(t *testing.T, ctx context.Context, row string, output []byte, err error) {
	t.Helper()
	log := string(output)
	if ctx.Err() != nil || strings.Contains(log, "panic:") || strings.Contains(log, "DATA RACE") {
		t.Fatalf("%s did not run to assertion failure: %v\n%s", row, err, log)
	}
	requireMutantRed(t, rowRun(row), log, err)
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
