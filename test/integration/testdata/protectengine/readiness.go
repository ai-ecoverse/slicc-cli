package cdp

import (
	"github.com/ai-ecoverse/slicc-cli/internal/protect"
	"testing"
)

type readinessStream struct {
	relayStream
	accepted bool
	reset    bool
}

func (s *readinessStream) Accept(any) error   { s.accepted = true; return nil }
func (s *readinessStream) Reset(string) error { s.reset = true; return nil }
func TestGuardReadyBeforeOpened(t *testing.T) {
	s := &readinessStream{}
	rl := &relay{s: s, g: newGuard(protect.MustNew(nil), nil)}
	if err := rl.acceptGuarded(Opened{}); err == nil || s.accepted || !s.reset {
		t.Fatalf("unready classifier opened stream: err=%v accepted=%t reset=%t", err, s.accepted, s.reset)
	}
}
