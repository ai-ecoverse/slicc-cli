package integration

import (
	"strings"
	"testing"
)

func TestNtfyOnlyInsideSLICC(t *testing.T) {
	for _, args := range [][]string{{"ntfy"}, {"ntfy", "setup"}, {"ntfy", "hook", "add", "github"}} {
		out, errOut, code := slicc(t, args...)
		if code != 2 || out != "" || errOut != "slicc ntfy: only inside SLICC: in SLICC's terminal it gives ntfy a token for SLICC's gateway and makes webhook URLs\n" {
			t.Fatalf("%v: code %d, stdout %q, stderr %q", args, code, out, errOut)
		}
	}
	out, errOut, code := slicc(t, "ntfy", "--help")
	if code != 0 || errOut != "" || !strings.HasPrefix(out, "usage: slicc ntfy (only inside SLICC)\n") || strings.Contains(strings.ToLower(out), "seven") {
		t.Fatalf("code %d, stdout %q, stderr %q", code, out, errOut)
	}
}
