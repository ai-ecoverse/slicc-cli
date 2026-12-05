//go:build !wasip1

package main

import (
	"context"
	"io"
	"os"

	hostfs "github.com/ai-ecoverse/slicc-cli/internal/caps/fs"
	"github.com/ai-ecoverse/slicc-cli/internal/caps/kernelin"
	"github.com/ai-ecoverse/slicc-cli/internal/flow"
)

func (f defaultFlags) fallbackAllowed() bool {
	return !f.noFallback && len(f.browsers) == 0 && len(f.cdp) == 0 && f.profile == "" && f.six == nil
}

func (f defaultFlags) openFlags(adm admission) openFlags {
	if adm.mounts == nil {
		adm.mounts = []hostfs.Mount{}
	}
	if adm.rejected == nil {
		adm.rejected = []hostfs.Rejected{}
	}
	o := openFlags{
		page: f.page, origins: f.origins, name: f.name, allow: f.allow, deny: f.deny, expose: f.expose,
		kernelPort: f.kernel, noKernel: f.noKernel, mounts: f.mounts, noJerk: f.noJerk, compute: f.compute, loaded: &adm,
	}
	if o.noKernel || o.kernelPort == 0 {
		o.kernelPort = kernelin.DefaultPort
	}
	return o
}

func runFallback(f defaultFlags, adm admission, st *stopper, stdout, stderr io.Writer) int {
	tty := isTerminal(os.Stdin) && isTerminal(stdout)
	return serveOpen(f.openFlags(adm), openOptions{mode: "default", open: tty || f.open, json: f.json, notice: flow.FallbackNotice, keep: f.keep, st: st}, os.Stdin, stdout, stderr)
}

func servePairIn(ctx context.Context, f defaultFlags, adm admission, st *stopper, emit func(flow.Event), renew <-chan struct{}) int {
	return serveOpen(f.openFlags(adm), openOptions{mode: "default", open: true, ctx: ctx, emit: emit, renew: renew, st: st}, nil, io.Discard, io.Discard)
}
