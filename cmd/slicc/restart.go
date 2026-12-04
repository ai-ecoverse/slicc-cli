//go:build !wasip1

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/ai-ecoverse/slicc-cli/internal/flow"
	"github.com/ai-ecoverse/slicc-cli/internal/resume"
	"github.com/ai-ecoverse/slicc-cli/internal/telemetry"
	"github.com/ai-ecoverse/slicc-cli/internal/tui"
	"github.com/ai-ecoverse/slicc-cli/internal/update"
)

const resumeEnv = "SLICC_RESUME"

var resumed *resumeState

type resumeState = resume.State

type session = resume.Session

func takeResume() *resumeState {
	raw, ok := os.LookupEnv(resumeEnv)
	if !ok {
		return nil
	}
	_ = os.Unsetenv(resumeEnv)
	return resume.Decode(raw)
}

type restartPlan struct {
	exe  string
	args []string
	env  []string
}

var restart *restartPlan

func planRestart(exe string, args []string, r resumeState) error {
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	env := slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, resumeEnv+"=") })
	restart = &restartPlan{exe: exe, args: slices.Clone(args), env: append(env, resumeEnv+"="+string(b))}
	return nil
}

func (p *restartPlan) failed(stderr io.Writer, err error) int {
	fmt.Fprintf(stderr, "slicc: restarting %s: %v; the browsers are still running, run slicc to link them again\n", p.exe, err)
	return 1
}

func updatableExe() (string, bool) {
	if !update.IsReleaseVersion(version) {
		return "", false
	}
	exe, err := update.Executable()
	if err != nil || update.ManagedBy(exe, launcher, goInstalled) != update.Unmanaged {
		return "", false
	}
	return exe, true
}

func dashboardUpdate(ctx context.Context, exe string, send func(tea.Msg)) {
	status := statusTo(func(e flow.Event) { send(tui.EventMsg(e)) })
	send(checkAndApply(ctx, exe, status))
}

func checkAndApply(ctx context.Context, exe string, status func(string, ...any)) tui.UpdateMsg {
	checker := update.NewChecker()
	rel, err := checker.Latest(ctx)
	if err != nil {
		telemetry.ReportError(telemetry.Update, err)
		return tui.UpdateMsg{Line: "update: " + err.Error(), Failed: true}
	}
	if !update.IsNewer(rel.Version, version) {
		return tui.UpdateMsg{Line: fmt.Sprintf("slicc %s is up to date", update.Normalize(version))}
	}
	status("updating slicc %s to %s", update.Normalize(version), rel.Version)
	if err := checker.Apply(ctx, rel, exe); err != nil {
		telemetry.ReportError(telemetry.Update, err)
		return tui.UpdateMsg{Line: "update: " + err.Error(), Failed: true}
	}
	return tui.UpdateMsg{Line: fmt.Sprintf("updated to slicc %s (SHA256SUMS and attestation checked); restarting", rel.Version), Restart: true}
}
