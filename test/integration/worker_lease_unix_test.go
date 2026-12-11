//go:build unix

package integration

import (
	"context"
	"os"
	"os/exec"
	"testing"
	"time"
)

func TestWorkerLeaseJourney(t *testing.T) {
	node := requireKernel(t)
	chrome := findChrome()
	if chrome == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("Worker lease test requires Chrome on CI")
		}
		t.Skip(harnessChromeNotice)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 270*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, "--test", "testdata/worker-lease-interop/journey.mjs")
	cmd.Env = append(os.Environ(), "SLICC_LEASE_NATIVE="+binary, "SLICC_LEASE_WASI_DIR="+wasiPackage(t, node), "CHROME_PATH="+chrome, "WRANGLER_SEND_METRICS=false")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("Worker/native lease interop: %v\n%s", err, out)
	}
	t.Logf("%s", out)
}
