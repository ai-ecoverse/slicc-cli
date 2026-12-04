package browser

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"unicode"
)

type procHit struct {
	pid      int
	port     int
	dir      string
	exe      string
	headless bool
}

type procCommand struct {
	pid int
	cmd string
}

func parseProcessTable(out []byte, windows bool, self int) []procHit {
	var hits []procHit
	for _, c := range processCommands(out, windows, self) {
		if h, ok := argvHit(c.pid, c.cmd); ok {
			hits = append(hits, h)
		}
	}
	return hits
}

func processCommands(out []byte, windows bool, self int) []procCommand {
	if windows {
		return parseCIM(out, self)
	}
	return parsePS(string(out), self)
}

func parsePS(text string, self int) []procCommand {
	var cmds []procCommand
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		i := strings.IndexFunc(line, unicode.IsSpace)
		if i < 0 {
			continue
		}
		pid, err := strconv.Atoi(line[:i])
		if err != nil || pid <= 0 || pid == self {
			continue
		}
		cmds = append(cmds, procCommand{pid: pid, cmd: strings.TrimSpace(line[i:])})
	}
	return cmds
}

func parseCIM(out []byte, self int) []procCommand {
	out = bytes.TrimSpace(out)
	if len(out) == 0 {
		return nil
	}
	var rows []map[string]any
	if out[0] == '{' {
		var one map[string]any
		if json.Unmarshal(out, &one) != nil {
			return nil
		}
		rows = append(rows, one)
	} else if json.Unmarshal(out, &rows) != nil {
		return nil
	}
	var cmds []procCommand
	for _, r := range rows {
		pid := jsonInt(r["ProcessId"])
		cmd, ok := r["CommandLine"].(string)
		if !ok || pid <= 0 || pid == self {
			continue
		}
		cmds = append(cmds, procCommand{pid: pid, cmd: cmd})
	}
	return cmds
}

func jsonInt(v any) int {
	switch t := v.(type) {
	case float64:
		if t >= 0 && t == float64(int(t)) {
			return int(t)
		}
	case string:
		if n, err := strconv.Atoi(t); err == nil {
			return n
		}
	}
	return -1
}

func argvHit(pid int, cmd string) (procHit, bool) {
	if isWrapper(cmd) || displayExecutable(cmd) == "" {
		return procHit{}, false
	}
	port, ok := debuggingPort(cmd)
	if !ok {
		return procHit{}, false
	}
	return procHit{pid: pid, port: port, dir: flagValue(cmd, catalog.Discovery.Process.UserDataDirFlag), exe: displayExecutable(cmd), headless: hasFlag(cmd, "--headless")}, true
}

func hasFlag(cmd, flag string) bool {
	for _, f := range strings.Fields(cmd) {
		if f == flag || strings.HasPrefix(f, flag+"=") {
			return true
		}
	}
	return false
}

func headExecutable(cmd string) string {
	cmd = strings.TrimSpace(cmd)
	if strings.HasPrefix(cmd, `"`) || strings.HasPrefix(cmd, "'") {
		return quotedToken(cmd)
	}
	if f := strings.Fields(cmd); len(f) > 0 {
		return f[0]
	}
	return ""
}

func displayExecutable(cmd string) string {
	cmd = strings.TrimSpace(cmd)
	if strings.HasPrefix(cmd, `"`) || strings.HasPrefix(cmd, "'") {
		if q := quotedToken(cmd); q != "" {
			return q
		}
	}
	var parts []string
	for _, f := range strings.Fields(cmd) {
		if strings.HasPrefix(f, "-") {
			break
		}
		parts = append(parts, f)
	}
	return strings.Join(parts, " ")
}

func quotedToken(s string) string {
	if s == "" {
		return ""
	}
	rest := s[1:]
	if i := strings.IndexByte(rest, s[0]); i >= 0 {
		return rest[:i]
	}
	return rest
}

func isWrapper(cmd string) bool {
	head := headExecutable(cmd)
	if head == "" {
		return false
	}
	base := strings.ToLower(head[strings.LastIndexAny(head, `/\`)+1:])
	for _, suffix := range catalog.Discovery.Process.WrapperSuffixes {
		if s, ok := strings.CutSuffix(base, suffix); ok {
			base = s
			break
		}
	}
	for _, w := range catalog.Discovery.Process.Wrappers {
		if strings.EqualFold(base, w) {
			return true
		}
	}
	return false
}

func debuggingPort(cmd string) (int, bool) {
	marker := catalog.Discovery.Process.PortFlag
	rest := cmd
	for {
		i := strings.Index(rest, marker)
		if i < 0 {
			return 0, false
		}
		after := rest[i+len(marker):]
		if digits, ok := portDigits(after); ok {
			n, err := strconv.Atoi(digits)
			if err != nil || n > 65535 {
				return 0, false
			}
			return n, true
		}
		rest = rest[i+1:]
	}
}

func portDigits(after string) (string, bool) {
	var body string
	switch {
	case strings.HasPrefix(after, "="):
		body = after[1:]
	case after != "" && unicode.IsSpace(rune(after[0])):
		body = strings.TrimLeftFunc(after, unicode.IsSpace)
	default:
		return "", false
	}
	n := 0
	for n < len(body) && body[n] >= '0' && body[n] <= '9' {
		n++
	}
	if n == 0 {
		return "", false
	}
	return body[:n], true
}

func flagValue(cmd, marker string) string {
	start := 0
	for {
		rel := strings.Index(cmd[start:], marker)
		if rel < 0 {
			return ""
		}
		i := start + rel
		after := i + len(marker)
		if v, ok := quotedSwitch(cmd, i, after); ok {
			return v
		}
		if i > 0 && !unicode.IsSpace(rune(cmd[i-1])) {
			start = i + 1
			continue
		}
		rest := cmd[after:]
		switch {
		case strings.HasPrefix(rest, "="):
			return takeValue(rest[1:])
		case rest != "" && unicode.IsSpace(rune(rest[0])):
			return takeValue(strings.TrimLeftFunc(rest, unicode.IsSpace))
		}
		start = after
	}
}

func quotedSwitch(cmd string, i, after int) (string, bool) {
	if i == 0 || !strings.HasPrefix(cmd[after:], "=") || !strings.ContainsRune(`"'`, rune(cmd[i-1])) {
		return "", false
	}
	if i > 1 && !unicode.IsSpace(rune(cmd[i-2])) {
		return "", false
	}
	q := cmd[i-1]
	rest := cmd[after+1:]
	end := strings.IndexByte(rest, q)
	if end < 0 || (end+1 < len(rest) && !unicode.IsSpace(rune(rest[end+1]))) {
		return "", false
	}
	return rest[:end], true
}

func takeValue(s string) string {
	p := catalog.Discovery.Process
	for _, q := range p.ValueQuotes {
		if strings.HasPrefix(s, q) {
			return quotedToken(s)
		}
	}
	if strings.HasPrefix(s, p.ValueStop) {
		return ""
	}
	end := len(s)
	for i, r := range s {
		if unicode.IsSpace(r) && strings.HasPrefix(strings.TrimLeftFunc(s[i:], unicode.IsSpace), p.ValueStop) {
			end = i
			break
		}
	}
	return strings.TrimRightFunc(s[:end], unicode.IsSpace)
}

func underLegacyProfiles(dir string) bool {
	legacy := catalog.Profiles.LegacyRoot
	parts := strings.FieldsFunc(dir, func(r rune) bool { return r == '/' || r == '\\' })
	for i := 0; i+len(legacy) <= len(parts); i++ {
		match := true
		for j, l := range legacy {
			if !strings.EqualFold(parts[i+j], l) {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

func processCandidates(ctx context.Context, o Options, d discovery, six sixMatcher) []candidate {
	return candidatesFrom(processHits(ctx, o, d), six)
}

func processHits(ctx context.Context, o Options, d discovery) []procHit {
	if !d.process {
		return nil
	}
	table := o.Processes
	if table == nil {
		table = processTable
	}
	out, err := table(ctx)
	if err != nil {
		return nil
	}
	return parseProcessTable(out, runtime.GOOS == "windows", os.Getpid())
}

func candidatesFrom(hits []procHit, six sixMatcher) []candidate {
	var cands []candidate
	owners := six.owners(hits)
	for _, h := range hits {
		isSix := six.is(h.dir)
		if d, ok := owners[h.pid]; ok && !isSix {
			h.dir, isSix = d, true
		}
		app := ""
		if h.exe != "" {
			app = processApp(h.exe)
		}
		if h.port > 0 {
			cands = append(cands, candidate{base: "http://127.0.0.1:" + strconv.Itoa(h.port), source: SourceProcess, app: app, headless: h.headless, dir: h.dir, six: isSix})
			continue
		}
		if h.dir == "" || (underLegacyProfiles(h.dir) && !isSix) {
			continue
		}
		port, ws, err := ReadActivePort(h.dir)
		if err != nil {
			continue
		}
		cands = append(cands, candidate{base: "http://127.0.0.1:" + strconv.Itoa(port), wsPath: ws, source: SourceProcess, app: app, headless: h.headless, dir: h.dir, six: isSix})
	}
	return cands
}

func RunningSessions(ctx context.Context, o Options) []Entry {
	d := discoveryFor(o)
	o = o.withDefaults()
	seen := make(map[string]bool)
	var sessions []Endpoint
	for _, c := range processCandidates(ctx, o, d, newSixMatcher(o.platform(runtime.GOOS), d.profiles)) {
		if seen[c.base] {
			continue
		}
		seen[c.base] = true
		name := c.app
		if name == "" {
			name = "Browser session"
		}
		name = strconv.QuoteToGraphic(name)
		dir := strconv.QuoteToGraphic(c.dir)
		sessions = append(sessions, Endpoint{Name: name[1 : len(name)-1], CDP: c.base, UserDataDir: dir[1 : len(dir)-1], Source: c.source, Six: c.six, headless: c.headless})
	}
	return Rank(sessions, nil)
}

func commandError(name string, err error) error {
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		if line, _, _ := strings.Cut(strings.TrimSpace(string(exit.Stderr)), "\n"); line != "" {
			return fmt.Errorf("%s: %v: %s", name, err, line)
		}
	}
	if strings.HasPrefix(err.Error(), name) || strings.Contains(err.Error(), `"`+name+`"`) {
		return err
	}
	return fmt.Errorf("%s: %v", name, err)
}
