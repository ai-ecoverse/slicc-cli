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
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/ai-ecoverse/slicc-cli/internal/agentctl"
	"github.com/ai-ecoverse/slicc-cli/internal/facade"
	"github.com/ai-ecoverse/slicc-cli/internal/joinurl"
)

const wasiLeaseUsage = `usage: slicc lease start --allow <https-origin-or-url> [--allow <url>]... [--scope <scope>[,<scope>]...]... --for <duration>
       slicc lease expand <handle> [--allow <url>]... [--scope <scope>[,<scope>]...]...
       slicc lease pair <broker-sha256>
       slicc lease exec playwright-cli --lease <handle> <command> [args]
       slicc lease status | stop

Scopes: read (always), interact, eval, storage. --scopes and --can are aliases of --scope;
  each takes one or more scopes, space- or comma-separated.
Commands: goto <url>, snapshot, go-back, go-forward, reload (read);
  click|dblclick|hover|check|uncheck <ref>, fill <ref> <text>, type <text>,
  press <key>, select <ref> <value>, mousewheel <dx> <dy> (interact);
  eval <expression> (eval); cookie-list, cookie-get <name>, localstorage-list|sessionstorage-list,
  localstorage-get|sessionstorage-get <key> (storage).
Refs like e12 come from the latest snapshot.

Start prints a review command for the owner to run on the browser's machine.
Expand asks the owner for more scope on a running lease.
Pair prints a private reply for that review; pairing does not grant access.
Stop ends the requester job. Only the native owner can review, grant, extend or revoke.
`

var wasiBrokerPin = regexp.MustCompile(`^[0-9a-f]{64}$`)
var wasiHandle = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)
var wasiRef = regexp.MustCompile(`^e[1-9][0-9]{0,6}$`)
var wasiScopes = []string{"read", "interact", "eval", "storage"}

func wasiHTTPS(s string) bool {
	u, err := url.Parse(s)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && len(s) <= 2048 && !strings.ContainsAny(s, " \\") && !strings.ContainsFunc(s, unicode.IsControl)
}

func wasiScopeFlag(f string) bool { return f == "--scope" || f == "--scopes" || f == "--can" }

func wasiScopeValues(args []string, i int, can *[]string) (int, bool) {
	n := 0
	for ; i < len(args) && !strings.HasPrefix(args[i], "--"); i++ {
		for _, c := range strings.Split(args[i], ",") {
			if c == "" {
				continue
			}
			if !slices.Contains(wasiScopes, c) {
				return i, false
			}
			if !slices.Contains(*can, c) {
				*can = append(*can, c)
			}
			n++
		}
	}
	return i, n > 0
}

func wasiScopeFlags(args []string, open map[string]any, withFor bool) bool {
	var allow, can []string
	for i := 0; i < len(args); {
		f := args[i]
		if wasiScopeFlag(f) {
			next, ok := wasiScopeValues(args, i+1, &can)
			if !ok {
				return false
			}
			i = next
			continue
		}
		if i+1 >= len(args) {
			return false
		}
		v := args[i+1]
		i += 2
		switch f {
		case "--allow":
			if !wasiHTTPS(v) || slices.Contains(allow, v) || len(allow) == 8 {
				return false
			}
			allow = append(allow, v)
		case "--for":
			d, err := time.ParseDuration(v)
			if !withFor || err != nil || d <= 0 || len(v) > 16 || open["for"] != nil {
				return false
			}
			open["for"] = v
		default:
			return false
		}
	}
	switch {
	case len(allow) == 1 && withFor:
		open["allow"] = allow[0]
	case len(allow) > 0:
		open["allow"] = allow
	}
	if len(can) > 0 {
		open["can"] = can
	}
	if withFor {
		return len(allow) > 0 && open["for"] != nil
	}
	return len(allow)+len(can) > 0
}

func wasiExec(cmd string, rest []string) (string, map[string]any, bool) {
	n := len(rest)
	one := func(name string, ok func(string) bool) (map[string]any, bool) {
		if n != 1 || !ok(rest[0]) {
			return nil, false
		}
		return map[string]any{name: rest[0]}, true
	}
	ref := func(s string) bool { return wasiRef.MatchString(s) }
	text := func(s string) bool { return len(s) <= 4096 && utf8.ValidString(s) }
	switch cmd {
	case "snapshot", "reload":
		return cmd, map[string]any{}, n == 0
	case "go-back", "go-forward":
		return strings.TrimPrefix(cmd, "go-"), map[string]any{}, n == 0
	case "click", "dblclick", "hover", "check", "uncheck":
		a, ok := one("ref", ref)
		return cmd, a, ok
	case "fill":
		if n != 2 || !ref(rest[0]) || !text(rest[1]) {
			return "", nil, false
		}
		return cmd, map[string]any{"ref": rest[0], "text": rest[1]}, true
	case "type":
		a, ok := one("text", func(s string) bool { return s != "" && text(s) })
		return cmd, a, ok
	case "press":
		a, ok := one("key", func(s string) bool { return s != "" && len(s) <= 32 })
		return cmd, a, ok
	case "select":
		if n != 2 || !ref(rest[0]) || len(rest[1]) > 1024 {
			return "", nil, false
		}
		return cmd, map[string]any{"ref": rest[0], "value": rest[1]}, true
	case "mousewheel":
		if n != 2 {
			return "", nil, false
		}
		dx, e1 := strconv.Atoi(rest[0])
		dy, e2 := strconv.Atoi(rest[1])
		if e1 != nil || e2 != nil || dx < -10000 || dx > 10000 || dy < -10000 || dy > 10000 {
			return "", nil, false
		}
		return "scroll", map[string]any{"dx": dx, "dy": dy}, true
	case "eval":
		a, ok := one("expression", func(s string) bool { return s != "" && len(s) <= 6144 && utf8.ValidString(s) })
		return cmd, a, ok
	case "cookie-list":
		return "cookies", map[string]any{}, n == 0
	case "cookie-get":
		a, ok := one("name", func(s string) bool { return s != "" && len(s) <= 256 })
		return "cookies", a, ok
	case "localstorage-list", "sessionstorage-list":
		return "storage", map[string]any{"area": strings.TrimSuffix(cmd, "storage-list")}, n == 0
	case "localstorage-get", "sessionstorage-get":
		a, ok := one("key", func(s string) bool { return s != "" && len(s) <= 256 })
		if ok {
			a["area"] = strings.TrimSuffix(cmd, "storage-get")
		}
		return "storage", a, ok
	}
	return "", nil, false
}

func wasiLeaseOpen(args []string) map[string]any {
	if len(args) == 0 {
		return nil
	}
	open := map[string]any{"kind": "lease", "op": args[0]}
	switch args[0] {
	case "start":
		if !wasiScopeFlags(args[1:], open, true) {
			return nil
		}
	case "expand":
		if len(args) < 4 || !wasiHandle.MatchString(args[1]) {
			return nil
		}
		x := map[string]any{}
		if !wasiScopeFlags(args[2:], x, false) {
			return nil
		}
		if c, ok := x["can"].([]string); ok {
			x["can"] = slices.DeleteFunc(c, func(s string) bool { return s == "read" })
			if len(x["can"].([]string)) == 0 {
				delete(x, "can")
				if x["allow"] == nil {
					return nil
				}
			}
		}
		open["handle"], open["args"] = args[1], x
	case "pair":
		if len(args) != 2 || !wasiBrokerPin.MatchString(args[1]) {
			return nil
		}
		open["broker"] = args[1]
	case "exec":
		if len(args) < 5 || args[1] != "playwright-cli" || args[2] != "--lease" || !wasiHandle.MatchString(args[3]) {
			return nil
		}
		open["handle"] = args[3]
		switch {
		case args[4] == "snapshot" && len(args) == 5:
			open["op"] = "snapshot"
		case args[4] == "goto" && len(args) == 6 && wasiHTTPS(args[5]):
			open["op"], open["url"] = "goto", args[5]
		default:
			op, a, ok := wasiExec(args[4], args[5:])
			if !ok {
				return nil
			}
			open["op"], open["args"] = op, a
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
			fmt.Fprintln(stderr, "slicc lease: incompatible lease facade; update SLICC BIOS, or use its separate lease command")
			return 1
		case "EACCES":
			fmt.Fprintln(stderr, "slicc lease: access denied by this SLICC instance")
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
