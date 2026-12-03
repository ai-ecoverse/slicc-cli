package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/ai-ecoverse/slicc-cli/internal/protect"
)

func TestGuardEngineLazy(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run([]string{"--version"}, &stdout, &stderr); code != 0 || !strings.HasPrefix(stdout.String(), "slicc ") || stderr.Len() != 0 {
		t.Fatalf("version: exit %d stdout=%q stderr=%q", code, &stdout, &stderr)
	}
	defer func() {
		if recover() != "guard engine used" {
			t.Fatal("instrumented guard decision was not reached")
		}
	}()
	protect.MustNew([]string{"https://extra.example"}).Loaded("https://ordinary.example/")
}
