package integration

import (
	"context"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestCDPStockDownloadControls(t *testing.T) {
	node := requireNode(t)
	s := newCDPSevenDriving(t, true)
	c := s.start(t, nil)
	for _, which := range []string{"playwright-connect", "playwright-connect-no-defaults", "playwright-new-context", "playwright-new-context-no-downloads", "puppeteer-connect", "puppeteer-browser-context"} {
		t.Run(which, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			out, err := exec.CommandContext(ctx, node, "testdata/stock-download-controls.mjs", c.url, s.origin+"/cdpin.html", which).CombinedOutput()
			if err != nil || !strings.Contains(string(out), which+" ok") {
				t.Errorf("%s: %v\n%s", which, err, out)
			}
		})
	}
}
