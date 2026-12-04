package integration

import (
	"context"
	"os/exec"
	"strings"
	"testing"
	"time"
)

var stockDownloadControls = []string{"playwright-connect", "playwright-connect-no-defaults", "playwright-new-context", "playwright-new-context-downloads", "playwright-new-context-no-downloads", "puppeteer-connect", "puppeteer-browser-context", "playwright-permissions", "puppeteer-permissions"}

func runStockDownloadControls(t *testing.T, endpoint, url, title string, controls ...string) {
	t.Helper()
	node := requireNode(t)
	for _, which := range controls {
		t.Run(which, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			out, err := exec.CommandContext(ctx, node, "testdata/stock-download-controls.mjs", endpoint, url, which, title).CombinedOutput()
			if err != nil || !strings.Contains(string(out), which+" ok") {
				t.Errorf("%s: %v\n%s", which, err, out)
			}
		})
	}
}

func TestCDPStockDownloadControls(t *testing.T) {
	s := newCDPSevenDriving(t, true)
	c := s.start(t, nil)
	runStockDownloadControls(t, c.url, s.origin+"/cdpin.html", "cdp endpoint fixture", stockDownloadControls...)
}

func TestStockDownloadControlsThroughTheLinkGuard(t *testing.T) {
	env := setupProtect(t)
	fixture := stockFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancel()
	upstream := linkGuardUpstream(ctx, t, env)
	runStockDownloadControls(t, upstream, strings.Replace(fixture.URL, "127.0.0.1", "localhost", 1)+"/", "stock guard", append(stockDownloadControls, "playwright-download-cancel")...)
}
