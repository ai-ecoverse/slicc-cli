package integration

import (
	"errors"
	"os"
	"os/exec"
	"slices"
	"testing"
	"time"
)

type guardSlot struct {
	Instance string `json:"instance"`
	ID       string `json:"id"`
	WS       string `json:"ws"`
	Gate     string `json:"gate"`
}

type guardExitKey struct {
	Target  string `json:"target"`
	Leg     string `json:"leg"`
	Variant string `json:"variant"`
}

type guardExitSlot struct {
	guardExitKey
	guardSlot
}

func exitLegsFor(run guardRun) []guardExitKey {
	if run.errorPageVault || run.only != "" && run.only != "X1.after-exit" {
		return nil
	}
	var keys []guardExitKey
	for _, target := range []string{"seven", "vault"} {
		for _, leg := range []string{"control", "guarded"} {
			keys = append(keys, guardExitKey{Target: target, Leg: leg, Variant: run.variant})
		}
	}
	return keys
}

func waitExitTree(empty func() (bool, error)) error {
	timeout := time.NewTimer(reapTimeout)
	defer timeout.Stop()
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	for {
		if ok, err := empty(); err != nil || ok {
			return err
		}
		select {
		case <-timeout.C:
			return errors.New("exclusive fixture tree still present")
		case <-tick.C:
		}
	}
}

func retireGuardLaunch(cmd *exec.Cmd, life *lifeline, profile string) error {
	life.cut()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		var exit *exec.ExitError
		if err != nil && !errors.As(err, &exit) || cmd.ProcessState == nil {
			return errors.New("exclusive fixture process was not reaped")
		}
	case <-time.After(reapTimeout):
		return errors.New("exclusive fixture process retirement timed out")
	}
	if life.confirm == nil || life.confirm() != nil {
		return errors.New("exclusive fixture tree retirement unconfirmed")
	}
	if err := os.RemoveAll(profile); err != nil {
		return errors.New("exclusive fixture profile removal failed")
	}
	return nil
}

func acknowledgeExitLeg(p *page, id string, launches map[string]*chromeProc, retired map[string]bool) {
	p.t.Helper()
	b := launches[id]
	if b == nil || b.retire == nil || retired[id] {
		p.t.Fatal("unknown or already retired exclusive fixture generation")
	}
	if err := b.retire(); err != nil {
		p.t.Fatal(err)
	}
	retired[id] = true
	var accepted bool
	p.eval("linkTest.guard.retired("+jsArgs(id)+")", &accepted)
	if !accepted {
		p.t.Fatal("runner did not acknowledge exclusive fixture retirement")
	}
}

func checkExitLegs(t *testing.T, sum *guardSummary, slots []guardExitSlot, retired map[string]bool) {
	t.Helper()
	for _, s := range slots {
		found := slices.ContainsFunc(sum.Results, func(r guardRow) bool {
			return r.ID == "X1.after-exit" && r.Variant == s.Variant && r.Target == s.Target && r.Control == "pass" && r.Guarded == "pass" && r.Live == "pass"
		})
		if !found || !retired[s.Instance] {
			t.Errorf("X1 %s/%s/%s: passed row=%t, launch retired=%t", s.Target, s.Variant, s.Leg, found, retired[s.Instance])
		}
	}
}
