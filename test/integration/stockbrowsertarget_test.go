package integration

import (
	"context"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestStockPuppeteerBrowserTargetThroughTheLinkGuard(t *testing.T) {
	env := setupProtect(t)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	upstream := linkGuardUpstream(ctx, t, env)
	cmd := exec.CommandContext(ctx, requireNode(t), "testdata/stock-browser-target.mjs", upstream, env.b.endpoint)
	out, err := cmd.CombinedOutput()
	text := string(out)
	if err != nil || !strings.Contains(text, "stock browser target ok") {
		t.Fatalf("Puppeteer's browser target through the link guard: %v\n%s", err, text)
	}
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "STOCKBROWSERTARGET") {
			t.Log(line)
		}
	}
}
