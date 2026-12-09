package integration

import (
	"encoding/json"
	"errors"
	"fmt"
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

type guardExitLaunch struct {
	guardExitKey
	*chromeProc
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
			return errors.New("exclusive fixture process group or job still present")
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
	if life.confirm == nil {
		return errors.New("exclusive fixture process confirmation unavailable")
	}
	if err := life.confirm(profile); err != nil {
		return err
	}
	if err := os.RemoveAll(profile); err != nil {
		return errors.New("exclusive fixture profile removal failed")
	}
	if _, err := os.Lstat(profile); !errors.Is(err, os.ErrNotExist) {
		return errors.New("exclusive fixture profile absence unconfirmed")
	}
	return nil
}

func acknowledgeExitLeg(p *page, id string, launches map[string]*guardExitLaunch, retired map[string]bool) guardRetirement {
	p.t.Helper()
	b := launches[id]
	if b == nil || b.retire == nil || retired[id] {
		p.t.Fatal("unknown or already retired exclusive fixture generation")
	}
	start := time.Now()
	pid := b.cmd.Process.Pid
	if err := b.retire(); err != nil {
		p.t.Fatalf("X1 %s/%s/%s pid=%d retirement unconfirmed: %v", b.Target, b.Variant, b.Leg, pid, err)
	}
	var accepted bool
	p.evalWithin("linkTest.guard.retired("+jsArgs(id)+")", &accepted, 5*time.Second)
	if !accepted {
		p.t.Fatal("runner did not acknowledge exclusive fixture retirement")
	}
	retired[id] = true
	r := guardRetirement{guardExitKey: b.guardExitKey, PID: pid, DurationMS: time.Since(start).Milliseconds(), GroupEmpty: true, ProfileRemoved: true}
	p.t.Logf("X1 retirement target=%s variant=%s leg=%s pid=%d duration_ms=%d group_empty=%t profile_removed=%t", r.Target, r.Variant, r.Leg, r.PID, r.DurationMS, r.GroupEmpty, r.ProfileRemoved)
	return r
}

type exitLegEvidence struct {
	Contexts []struct {
		By string `json:"by"`
		ID string `json:"id"`
	} `json:"contexts"`
	Pages []struct {
		By       string `json:"by"`
		TargetID string `json:"targetId"`
		Context  string `json:"context"`
	} `json:"pages"`
	Reads []struct {
		By       string `json:"by"`
		Asked    string `json:"asked"`
		TargetID string `json:"targetId"`
		Context  string `json:"context"`
		Attached *bool  `json:"attached"`
	} `json:"reads"`
	Attaches []struct {
		By        string `json:"by"`
		TargetID  string `json:"targetId"`
		SessionID string `json:"sessionId"`
	} `json:"attaches"`
}

type exitPageContext struct {
	Context, Page string
	Reads         int
}

func exitLegPageContext(raw json.RawMessage, leg string) (exitPageContext, error) {
	var d struct {
		ExitEvidence map[string]exitLegEvidence `json:"exitEvidence"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &d) != nil {
		return exitPageContext{}, errors.New("no exit evidence")
	}
	e, ok := d.ExitEvidence[leg]
	if !ok {
		return exitPageContext{}, errors.New("no exit evidence for the leg")
	}
	creator := map[string]string{"control": "reader", "guarded": "client"}[leg]
	if creator == "" || len(e.Contexts) != 1 || e.Contexts[0].By != creator || e.Contexts[0].ID == "" {
		return exitPageContext{}, fmt.Errorf("want one context created by the %s, got %d", creator, len(e.Contexts))
	}
	ctx := e.Contexts[0].ID
	var pages []string
	for _, p := range e.Pages {
		if p.Context == ctx && p.TargetID != "" {
			pages = append(pages, p.TargetID)
		}
	}
	if len(pages) != 1 {
		return exitPageContext{}, fmt.Errorf("want one page in the owned context, got %d", len(pages))
	}
	page := pages[0]
	got := exitPageContext{Context: ctx, Page: page}
	released := false
	for _, r := range e.Reads {
		if r.Asked != page {
			continue
		}
		if r.TargetID != page || r.Context != ctx {
			return exitPageContext{}, errors.New("a read of the page named another target or context")
		}
		got.Reads++
		if r.By == "reader" && r.Attached != nil && !*r.Attached {
			released = true
		}
	}
	if !released {
		return exitPageContext{}, errors.New("the reader never saw the page released in its context")
	}
	if !slices.ContainsFunc(e.Attaches, func(a struct {
		By        string `json:"by"`
		TargetID  string `json:"targetId"`
		SessionID string `json:"sessionId"`
	}) bool {
		return a.By == "reader" && a.TargetID == page && a.SessionID != ""
	}) {
		return exitPageContext{}, errors.New("the reader never attached to the same page after the exit")
	}
	return got, nil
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
		i := slices.IndexFunc(sum.Results, func(r guardRow) bool {
			return r.ID == "X1.after-exit" && r.Variant == s.Variant && r.Target == s.Target
		})
		if i < 0 {
			continue
		}
		pc, err := exitLegPageContext(sum.Results[i].Diagnostics, s.Leg)
		if err != nil {
			t.Errorf("X1 %s/%s/%s: same page and context after the exit unproven: %v", s.Target, s.Variant, s.Leg, err)
			continue
		}
		t.Logf("X1 page-context target=%s variant=%s leg=%s context=%s page=%s reads=%d released=true reattached=true", s.Target, s.Variant, s.Leg, pc.Context, pc.Page, pc.Reads)
	}
}
