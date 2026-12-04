package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/ai-ecoverse/slicc-cli/internal/agentctl"
	"github.com/ai-ecoverse/slicc-cli/internal/facade"
	"github.com/ai-ecoverse/slicc-cli/internal/joinurl"
)

const wasiLeaseUsage = `usage: slicc lease start --allow <https-origin-or-url> --for <duration>
       slicc lease pair <broker-sha256>
       slicc lease exec playwright-cli --lease <handle> goto <https-url>
       slicc lease exec playwright-cli --lease <handle> snapshot
       slicc lease status | stop

Start prints a review command for the owner to run on the browser's machine.
Pair prints a private reply for that review; pairing does not grant access.
Stop ends the requester job. Only the native owner can review, grant or revoke.
`

var wasiBrokerPin = regexp.MustCompile(`^[0-9a-f]{64}$`)
var wasiHandle = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)

func wasiHTTPS(s string) bool {
	u, err := url.Parse(s)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && len(s) <= 2048 && !strings.ContainsAny(s, " \\") && !strings.ContainsFunc(s, unicode.IsControl)
}

func wasiLeaseOpen(args []string) map[string]string {
	if len(args) == 0 {
		return nil
	}
	open := map[string]string{"kind": "lease", "op": args[0]}
	switch args[0] {
	case "start":
		if len(args) != 5 {
			return nil
		}
		for i := 1; i < len(args); i += 2 {
			switch args[i] {
			case "--allow":
				if !wasiHTTPS(args[i+1]) || open["allow"] != "" {
					return nil
				}
				open["allow"] = args[i+1]
			case "--for":
				d, err := time.ParseDuration(args[i+1])
				if err != nil || d <= 0 || len(args[i+1]) > 16 || open["for"] != "" {
					return nil
				}
				open["for"] = args[i+1]
			default:
				return nil
			}
		}
	case "pair":
		if len(args) != 2 || !wasiBrokerPin.MatchString(args[1]) {
			return nil
		}
		open["broker"] = args[1]
	case "exec":
		if len(args) < 5 || args[1] != "playwright-cli" || args[2] != "--lease" || !wasiHandle.MatchString(args[3]) {
			return nil
		}
		open["op"], open["handle"] = args[4], args[3]
		switch {
		case args[4] == "snapshot" && len(args) == 5:
		case args[4] == "goto" && len(args) == 6 && wasiHTTPS(args[5]):
			open["url"] = args[5]
		default:
			return nil
		}
	case "status", "stop":
		if len(args) != 1 {
			return nil
		}
	default:
		return nil
	}
	return open
}

func validWasiPair(s string) bool {
	r, ok := strings.CutPrefix(strings.TrimSuffix(s, "\n"), "slicc-pair-v1:")
	pin, address, found := strings.Cut(r, ":")
	u, err := joinurl.Parse(address)
	return ok && found && wasiBrokerPin.MatchString(pin) && len(address) <= 4096 && !strings.ContainsFunc(address, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) && err == nil && u.RawQuery == ""
}

func wasiLeaseFail(stderr io.Writer, err error) int {
	var re *agentctl.ResetError
	if errors.As(err, &re) && re.Remote {
		switch re.Code {
		case "EOPNOTSUPP", "EPROTO":
			fmt.Fprintln(stderr, "slicc lease: incompatible lease facade; update Seven BIOS, or use its separate lease command")
			return 1
		case "EACCES":
			fmt.Fprintln(stderr, "slicc lease: access denied by this seven")
			return 3
		}
	}
	fmt.Fprintf(stderr, "slicc lease: %s\n", scrub(err.Error()))
	return 1
}

func runWasiLease(args []string, stdout, stderr io.Writer) int {
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h" || args[0] == "help") {
		fmt.Fprint(stdout, wasiLeaseUsage)
		return 0
	}
	open := wasiLeaseOpen(args)
	if open == nil {
		fmt.Fprint(stderr, wasiLeaseUsage)
		return 2
	}
	raw, err := facade.Call(context.Background(), os.Getenv(facade.EnvURL), open, time.Minute, facade.Dial)
	if err != nil {
		return wasiLeaseFail(stderr, err)
	}
	var r struct {
		Status *int    `json:"status"`
		Stdout *string `json:"stdout"`
		Stderr *string `json:"stderr"`
	}
	if json.Unmarshal(raw, &r) != nil || r.Status == nil || *r.Status < 0 || *r.Status > 255 || r.Stdout == nil || r.Stderr == nil {
		return wasiLeaseFail(stderr, errors.New("malformed lease reply"))
	}
	out := agentctl.Clean(*r.Stdout)
	if open["op"] == "pair" && *r.Status == 0 {
		if *r.Stdout != "Worker broker pinned; finish the review on the owner’s machine.\n" && !validWasiPair(*r.Stdout) {
			return wasiLeaseFail(stderr, errors.New("invalid private pairing reply"))
		}
	} else {
		out = joinURLs.ReplaceAllString(out, "<join-url>")
	}
	fmt.Fprint(stdout, out)
	fmt.Fprint(stderr, joinURLs.ReplaceAllString(agentctl.Clean(*r.Stderr), "<join-url>"))
	return *r.Status
}
