package main

import (
	"fmt"
	"io"
	"os"

	"github.com/ai-ecoverse/slicc-cli/internal/joinurl"
)

var version = "dev"

const usage = `slicc: SLICC’s in-kernel command line

usage:
  slicc <join-url> prompt [--allsettled <quiet>] <text>
                            send a prompt to the remote agent and stream
                            the answer (--allsettled: until it has settled)
  slicc <join-url> watch    watch the remote agent as it works
  slicc <join-url> wait [--allsettled <quiet>] [--timeout <limit>]
                            wait until that agent has nothing left to do
  slicc <join-url> abort    abort that agent's run
  slicc <join-url> approvals [--watch]
                            list pending approvals on the remote instance
  slicc lease --help        request and use a read-only browser lease
  slicc tray                the local tray: its state and linked devices
  slicc tray url|rotate|unlink <device>|retry
                            print or rotate the join URL, drop a device,
                            reconnect (slicc tray --help)
  slicc ntfy                ntfy's client config: host, token set or not
  slicc ntfy setup|hook add <name>|hook list|hook rm <name>
                            give ntfy a token for SLICC's gateway, make
                            webhook URLs (slicc ntfy --help)
  slicc --version           print the version
  slicc --help              print this help

slicc reaches the other SLICC instance through the local link facade
(SLICC_LINK_URL). The tray and ntfy commands use the same facade for local
requests.
Other slicc commands aren't available inside SLICC.
`

func unavailable(stderr io.Writer, command string) int {
	fmt.Fprintf(stderr, "slicc: %s isn't available inside SLICC\n", command)
	return 2
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	switch args[0] {
	case "--version", "-V", "version":
		fmt.Fprintf(stdout, "slicc %s\n", version)
		return 0
	case "--help", "-h", "help":
		fmt.Fprint(stdout, usage)
		return 0
	case "lease":
		return runWasiLease(args[1:], stdout, stderr)
	case "tray":
		return runTray(args[1:], stdout, stderr)
	case "ntfy":
		return runNtfy(args[1:], os.Stdin, stdout, stderr)
	}
	if isJoinRef(args[0]) {
		join, err := readJoinRef(args[0], os.Stdin)
		if err == nil {
			_, err = joinurl.Parse(join)
		}
		if err != nil {
			fmt.Fprintf(stderr, "slicc: %v\n", err)
			return 2
		}
		args = append([]string{join}, args[1:]...)
	}
	if !looksLikeURL(args[0]) {
		return unavailable(stderr, args[0])
	}
	if _, err := joinurl.Parse(args[0]); err != nil {
		fmt.Fprintf(stderr, "slicc: %v\n", err)
		return 2
	}
	if len(args) < 2 {
		fmt.Fprint(stderr, "slicc: a join URL must be followed by a command: prompt, watch, wait, abort or approvals\n")
		return 2
	}
	switch args[1] {
	case "prompt", "watch", "wait", "abort", "approvals":
		return runAgent(args[1], args[0], args[2:], agentIO{stdin: os.Stdin, stdout: stdout, stderr: stderr})
	}
	return unavailable(stderr, args[1])
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}
