package integration

import (
	"os/exec"
	"testing"
)

func TestGuardExclusiveExitRoutes(t *testing.T) {
	if out, err := exec.Command(requireNode(t), "testdata/exitroute.mjs").CombinedOutput(); err != nil {
		t.Fatalf("exclusive exit routes: %v\n%s", err, out)
	}
}

func TestGuardStockRoutesThroughWrappedClients(t *testing.T) {
	if out, err := exec.Command(requireNode(t), "testdata/stockroute.mjs").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
