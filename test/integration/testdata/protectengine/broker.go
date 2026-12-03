package lease

import (
	"context"
	"strings"
	"testing"
)

func TestGuardConfigBeforeBrowser(t *testing.T) {
	b, err := New(context.Background(), "no-browser", "unused", []string{"https://extra.example"})
	if b != nil || err == nil || !strings.Contains(err.Error(), "protect: invalid extra origins") {
		t.Fatalf("broker startup: broker=%v error=%v", b, err)
	}
}
