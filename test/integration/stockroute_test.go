package integration

import (
	"os/exec"
	"testing"
)

func TestGuardStockRoutesThroughWrappedClients(t *testing.T) {
	if out, err := exec.Command(requireNode(t), "testdata/stockroute.mjs").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
