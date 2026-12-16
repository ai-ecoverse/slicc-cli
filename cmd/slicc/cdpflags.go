//go:build !wasip1

package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/ai-ecoverse/slicc-cli/internal/browser"
	capcdp "github.com/ai-ecoverse/slicc-cli/internal/caps/cdp"
	"github.com/ai-ecoverse/slicc-cli/internal/cdp"
	"github.com/ai-ecoverse/slicc-cli/internal/node"
	"github.com/ai-ecoverse/slicc-cli/internal/policy"
)

type singleCDP struct {
	v     *string
	twice *bool
}

func (s singleCDP) String() string {
	if s.v == nil {
		return ""
	}
	return *s.v
}

func (s singleCDP) Set(v string) error {
	if *s.v != "" {
		*s.twice = true
		return nil
	}
	*s.v = v
	return nil
}

var errOneCDP = errors.New("--cdp names one browser; use --cdp-extra for more")

func cdpTarget(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if strings.Contains(s, "://") {
		return s, nil
	}
	base, _, query, err := browser.SplitCDPURL(s)
	return cdp.WithQuery(base, query), err
}

func dialCDP(ctx context.Context, raw string) (*cdp.Client, string, error) {
	target, err := cdpTarget(raw)
	if err != nil {
		return nil, "", err
	}
	client, err := cdp.Dial(ctx, target)
	return client, target, err
}

type guardFunc func(context.Context, *policy.Policy, browser.Options, []uint16, []uint16, func(string, ...any)) error

func guardCDP(ctx context.Context, guard guardFunc, pol *policy.Policy, o browser.Options, urls []string, expose []uint16, logf func(string, ...any)) error {
	given, err := cdpPorts(urls...)
	if err != nil {
		return err
	}
	return guard(ctx, pol, o, given, expose, logf)
}

func cdpPorts(urls ...string) ([]uint16, error) {
	var ports []uint16
	for _, raw := range urls {
		if raw == "" {
			continue
		}
		base, _, err := browser.NormalizeCDPURL(raw)
		if err != nil {
			return nil, err
		}
		ports = append(ports, debugPort(base))
	}
	return ports, nil
}

func cdpBrowsers(ctx context.Context, seven string, extra, origins []string, pol *policy.Policy, hosts *policy.Hosts, logf, status func(string, ...any), bind *capcdp.FixtureBinding) (*capcdp.Registry, error) {
	r := capcdp.NewRegistry(logf)
	if err := r.Protect(origins); err != nil {
		return nil, err
	}
	r.BindFixture(bind)
	r.OnAdd(func(ctx context.Context, id string, hostports []string) {
		pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if err := pol.ProtectBrowser(pctx, id, hostports, hosts); err != nil {
			logf("cdp: browser %s: %v", id, err)
		}
		logf("cdp: browser %s endpoints denied to tcp: %v", id, pol.ProtectedEndpoints(id))
	})
	r.OnCheck(func(ctx context.Context, id string, hostports []string) {
		pctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		if err := pol.RefreshBrowser(pctx, id, hostports, hosts); err != nil {
			logf("cdp: browser %s: %v", id, err)
		}
	})
	add := func(raw string, isSeven bool) error {
		pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		_, err := r.Add(pctx, raw, isSeven)
		if errors.Is(err, capcdp.ErrUnguarded) {
			status("SLICC can't drive this browser through slicc: %v. The rest of the link works", err)
			return nil
		}
		if err != nil {
			return fmt.Errorf("browser %s: %w", cdp.Redact(raw), err)
		}
		return nil
	}
	if seven != "" {
		if err := add(seven, true); err != nil {
			return nil, err
		}
	}
	for _, raw := range extra {
		if err := add(raw, false); err != nil {
			return nil, err
		}
	}
	return r, nil
}

func cdpBrowsersFor(ctx context.Context, seven string, extra, origins []string, pol *policy.Policy, hosts *policy.Hosts, logf, status func(string, ...any), conn any, bind *capcdp.FixtureBinding) (*capcdp.Registry, error) {
	r, err := cdpBrowsers(ctx, seven, extra, origins, pol, hosts, logf, status, bind)
	if err != nil {
		return nil, err
	}
	if host, ok := conn.(interface{ HostTarget() string }); ok {
		r.SetHostTarget(host.HostTarget)
	}
	return r, nil
}

func followBrowsers(n *node.Node, r *capcdp.Registry, status func(string, ...any)) {
	if r.Len() == 0 {
		return
	}
	capcdp.Register(n, r)
	ids := make([]string, 0, r.Len())
	for _, b := range r.List() {
		ids = append(ids, b.ID)
	}
	status("cdp on (%s): SLICC gets full control of these browsers, except tabs, cookies and storage on sliccy.ai and the browser's privileged pages", strings.Join(ids, ", "))
}

func serveBrowsers(ctx context.Context, n *node.Node, r *capcdp.Registry) {
	if r.Len() == 0 {
		return
	}
	capcdp.Register(n, r)
	go r.Watch(ctx, 2*time.Second)
}
