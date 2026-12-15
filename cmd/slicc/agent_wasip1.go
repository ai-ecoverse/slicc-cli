package main

import (
	"context"
	"os"

	"github.com/ai-ecoverse/slicc-cli/internal/agentctl"
	"github.com/ai-ecoverse/slicc-cli/internal/facade"
)

const (
	interruptAborts = false

	promptSynopsis = ""
	promptHow      = `Inside SLICC, slicc reaches the remote agent through the local link facade
(SLICC_LINK_URL). The remote SLICC instance must allow this one to control
it (Linked devices). The link offers nothing to the remote instance.
Ctrl-C ends slicc, and the run goes on there.
`
	promptFlags = ""
	promptExit  = `this instance or the local link facade refuses, 130 on Ctrl-C.
`

	watchSynopsis = ""
	watchFlags    = ""
	watchExit     = `130 on Ctrl-C, 1 when the link can't be set up for good, 2 for
bad usage, 3 when the remote instance denies control or the local link
facade refuses.
`

	waitSynopsis = ""
	waitFlags    = ""
	waitExit     = `this instance or the local link facade refuses, 124 on timeout, 130 on
Ctrl-C.
`

	approvalsSynopsis = ""

	abortSynopsis = ""
	abortFlags    = ""
)

type facadeLinks struct {
	url  string
	join string
}

func (f agentFlags) links(context.Context, agentIO, func(string, ...any)) (agentLinks, error) {
	raw := os.Getenv(facade.EnvURL)
	if _, err := facade.ParseURL(raw); err != nil {
		return nil, err
	}
	if err := facade.Ready(); err != nil {
		return nil, err
	}
	return facadeLinks{url: raw, join: f.joinURL}, nil
}

func (fl facadeLinks) next(context.Context) (agentctl.Link, error) {
	return facade.New(fl.url, fl.join, facade.Dial)
}

func (facadeLinks) close() {}

const (
	agentsUsage = ""
	decideUsage = ""
)

func checkDecide(agentFlags, agentIO) int { return 2 }

func runDecide(context.Context, agentFlags, agentIO) int { return 2 }

func agentsCommand(context.Context, agentFlags, agentIO) int { return 2 }
