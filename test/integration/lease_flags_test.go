package integration

import (
	"os/exec"
	"strings"
	"testing"
)

func TestSignedLeaseLeadingDashIDIsData(t *testing.T) {
	for _, id := range []string{"-" + strings.Repeat("a", 23), "--" + strings.Repeat("b", 22), "_" + strings.Repeat("c", 23)} {
		for _, op := range []string{"grant", "deny", "revoke"} {
			args := []string{"lease", op, id}
			want := "unknown or stale ID"
			if op == "grant" {
				args = append(args, "--add", "https://receipt.example/one", "--keep-expiry")
				want = "no matching proven request"
			}
			if _, errOut, code := slicc(t, args...); code != 1 || !strings.Contains(errOut, want) {
				t.Errorf("%s ID %q: %d %s", op, id, code, errOut)
			}
		}
	}
	for _, args := range [][]string{{"grant", "--keep-expiry", "--add", "https://receipt.example/one"}, {"grant", "--unknown", "--add", "https://receipt.example/one", "--keep-expiry"}, {"revoke", "--no-input"}, {"deny", "--"}, {"revoke", "--bad/" + strings.Repeat("a", 18)}, {"deny", "not-an-id"}, {"revoke", "-" + strings.Repeat("a", 24)}, {"status", "-" + strings.Repeat("a", 23)}, {"revoke", "-" + strings.Repeat("a", 23), "--typo"}} {
		if _, errOut, code := slicc(t, append([]string{"lease"}, args...)...); code != 1 || !strings.Contains(errOut, "usage: slicc lease") {
			t.Errorf("invalid/ambiguous %v: %d %s", args, code, errOut)
		}
	}
}

func TestSignedLeaseRejectsMixedOrUnsafeFollow(t *testing.T) {
	for _, extra := range [][]string{{"--exit"}, {"--mount", "private"}, {"--cdp", "http://127.0.0.1:1"}, {"--native-screen"}, {"--runner", "not-a-real-program"}, {"--signal-only"}, {"--lease-browser", "https://untrusted.invalid"}, {"--lease-browser", "http://127.0.0.1:9/secret"}, {"--lease-browser", ""}, {"--name", "bad label"}, {"--lease-ordinary-forms", "--exit"}} {
		args := append([]string{"-", "follow", "--lease-browser", "http://127.0.0.1:9", "--name", "fixture"}, extra...)
		cmd := exec.Command(binary, args...)
		cmd.Stdin = strings.NewReader("https://fixture.invalid/join/fixture.test\n")
		out, e := cmd.CombinedOutput()
		if e == nil || !strings.Contains(string(out), "lease-only follow requires") {
			t.Fatalf("%v: %s %v", extra, out, e)
		}
	}
}

func TestSignedLeaseOrdinaryFormFlags(t *testing.T) {
	cmd := exec.Command(binary, "-", "follow", "--name", "fixture", "--lease-ordinary-forms")
	cmd.Stdin = strings.NewReader("https://fixture.invalid/join/fixture.test\n")
	if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "--lease-ordinary-forms needs --lease-browser") {
		t.Fatalf("a form broker without a browser: %s %v", out, err)
	}
	grant := []string{"lease", "grant", "--no-input", "--link", "fixture", "--browser", "http://127.0.0.1:9", "--to", "jkt:" + strings.Repeat("A", 43), "--allow", "https://billing.example", "--for", "5m", "--ordinary-form"}
	for _, form := range []string{"http://billing.example/notes", "https://billing.example", "https://billing.example/notes?to=1", "https://billing.example/notes#a", "https://billing.example/*", "https://receipt.example/notes", "https://billing.example/a/../notes"} {
		if _, errOut, code := slicc(t, append(grant, form)...); code != 1 || !strings.Contains(errOut, "--ordinary-form needs the exact HTTPS address") {
			t.Errorf("%s: %d %s", form, code, errOut)
		}
	}
}
