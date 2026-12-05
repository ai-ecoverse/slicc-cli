package integration

import (
	"crypto/rand"
	"crypto/sha256"
	"strings"
	"testing"
)

type guardGeneration struct {
	instance string
	upstream [sha256.Size]byte
}

func launchGeneration(endpoint, activePath string) guardGeneration {
	id, ok := strings.CutPrefix(activePath, "/devtools/browser/")
	if !ok || id == "" || strings.ContainsAny(id, "/?#\r\n") {
		return guardGeneration{}
	}
	upstream := "ws" + strings.TrimPrefix(endpoint, "http") + activePath
	return guardGeneration{instance: rand.Text(), upstream: sha256.Sum256([]byte(upstream))}
}

func (g guardGeneration) matches(upstream string) bool {
	return g.instance != "" && g.upstream == sha256.Sum256([]byte(upstream))
}

func TestGuardGenerationFollowsLaunch(t *testing.T) {
	const endpoint = "http://fixture.invalid:1"
	const first = "/devtools/browser/first-fixture"
	const next = "/devtools/browser/next-fixture"
	a := launchGeneration(endpoint, first)
	b := launchGeneration(endpoint, next)
	neighbor := launchGeneration("http://fixture.invalid:2", first)
	quarantined := map[string]bool{a.instance: true}
	for _, gate := range []guardGeneration{a, a} {
		if !gate.matches("ws://fixture.invalid:1"+first) || !quarantined[gate.instance] {
			t.Fatal("a fresh connection to the same launch lost its generation")
		}
		if gate.matches("ws://fixture.invalid:1"+next) || gate.matches("ws://fixture.invalid:2"+first) {
			t.Fatal("a stale gate accepted a different backend")
		}
	}
	if !b.matches("ws://fixture.invalid:1"+next) || !neighbor.matches("ws://fixture.invalid:2"+first) || quarantined[b.instance] || quarantined[neighbor.instance] || b.instance == neighbor.instance {
		t.Fatal("a replacement or independent browser inherited another launch's generation")
	}
	if launchGeneration(endpoint, "").matches("") {
		t.Fatal("missing launch evidence identified a generation")
	}
}
