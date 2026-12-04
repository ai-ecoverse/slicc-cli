package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/ai-ecoverse/slicc-cli/internal/agentctl"
)

const agentCone = "cone"

type coneLine struct {
	T    string `json:"t"`
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
}

func resolveCone(ctx context.Context, f *agentFlags, aio agentIO, l agentctl.Link) int {
	err := findCone(ctx, f, aio, l)
	if err == nil {
		return -1
	}
	return coneExit(ctx, *f, aio, err)
}

func findCone(ctx context.Context, f *agentFlags, aio agentIO, l agentctl.Link) error {
	if f.cone == "" || f.coneID != "" {
		return nil
	}
	list, err := agentctl.Cones(ctx, l)
	if err != nil {
		return err
	}
	c, err := agentctl.ResolveCone(list, f.cone)
	if err != nil {
		return err
	}
	f.coneID = c.ID
	reportCone(*f, aio, c)
	return nil
}

func coneExit(ctx context.Context, f agentFlags, aio agentIO, err error) int {
	switch {
	case ctx.Err() != nil:
		return exitInterrupted
	case errors.Is(err, agentctl.ErrNotAllowed):
		fmt.Fprintf(aio.stderr, "slicc %s: %s\n", f.verb, refusedMessage(err))
		return exitNoControl
	}
	return agentFail(aio, f.verb, err)
}

func reportCone(f agentFlags, aio agentIO, c agentctl.Cone) {
	if f.json {
		b, _ := json.Marshal(coneLine{T: agentCone, ID: c.ID, Name: c.Name})
		_, _ = aio.stdout.Write(append(b, '\n'))
		return
	}
	fmt.Fprintf(aio.stderr, "slicc: on cone %s\n", agentctl.ConeLabel(c))
}

func coneFailed(err error) bool {
	var (
		gone      *agentctl.GoneConeError
		missing   *agentctl.NoConeError
		ambiguous *agentctl.AmbiguousConeError
	)
	switch {
	case errors.As(err, &gone), errors.As(err, &missing), errors.As(err, &ambiguous):
		return true
	}
	return errors.Is(err, agentctl.ErrUntargeted) || errors.Is(err, agentctl.ErrNoCones)
}
