//go:build !wasip1

package main

import (
	"os"
	"strconv"
	"strings"

	"github.com/ai-ecoverse/slicc-cli/internal/lease"
)

const defaultLeaseHub = "https://www.sliccy.ai"

func configuredLeaseHub() string {
	if h := os.Getenv("SLICC_LEASE_HUB"); h != "" {
		return h
	}
	return defaultLeaseHub
}

const leaseJobUsage = `usage: slicc lease job --allow <HTTPS rule> [--allow <rule>]... --for <duration>
       slicc lease exec -- <command> [<arg>...]

slicc lease job holds one signed lease for a cooperative agent on this
machine: one holder key, one request, lease handle L1, kept across every
client run until the job stops. It prints the owner's review line and its
own fingerprint, reads the broker fingerprint from the owner, then leads a
fresh tray on --hub and prints the join URL for the owner's review.

slicc lease exec runs a native lease client, such as playwright-cli, with a
fresh socket pair on fd 3 and SLICC_LEASE_FD=3, and relays its one record
to the job named by SLICC_LEASE_JOB:

  SLICC_LEASE_JOB=<socket> slicc lease exec -- playwright-cli --lease L1 goto <url>
  SLICC_LEASE_JOB=<socket> slicc lease exec -- playwright-cli --lease L1 snapshot
  SLICC_LEASE_JOB=<socket> slicc lease exec -- playwright-cli --lease L1 fill <ref> <text>
  SLICC_LEASE_JOB=<socket> slicc lease exec -- playwright-cli --lease L1 click <ref>

The hub defaults to https://www.sliccy.ai. Set SLICC_LEASE_HUB on both sides
for a test hub. Only goto, snapshot, fill and click are relayed; goto outside
the --allow rules is refused (E_SCOPE) before anything reaches the broker. The
broker decides everything else: before approval calls get E_PENDING, after
slicc lease revoke they get E_REVOKED.

fill and click get E_UNSUPPORTED unless the owner adds
--ordinary-form <exact HTTPS address the form posts to> to the review line.
Then the snapshot names the refs of that one Note or Comment form. After each
fill or click, take a new snapshot. The form can be submitted once.

This is a cooperative tool, not an OS sandbox. The job socket sits in a
private directory, but any process of this OS user can use it, and a
process of the owner's OS user can reach the owner's lease control
sockets. Run untrusted agents as another OS user or in a sandbox.
The launcher runs on macOS and Linux.
`

func ruleArg(r lease.Rule) string {
	if r.Kind == "path-prefix" {
		return strings.TrimSuffix(r.URL, "/") + "/**"
	}
	return r.URL
}

func shellWord(s string) string {
	const safe = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789:/._~%@+=,-"
	if strings.ContainsFunc(s, func(c rune) bool { return !strings.ContainsRune(safe, c) }) {
		return "'" + s + "'"
	}
	return s
}

func ttlArg(secs int) string {
	switch {
	case secs%3600 == 0:
		return strconv.Itoa(secs/3600) + "h"
	case secs%60 == 0:
		return strconv.Itoa(secs/60) + "m"
	}
	return strconv.Itoa(secs) + "s"
}
