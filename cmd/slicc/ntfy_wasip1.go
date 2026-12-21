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
	"text/tabwriter"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/ai-ecoverse/slicc-cli/internal/agentctl"
	"github.com/ai-ecoverse/slicc-cli/internal/facade"
)

const ntfyGateway = "https://ntfy.sliccy.ai"

const ntfyUsage = `usage: slicc ntfy
       slicc ntfy setup [--rotate]
       slicc ntfy hook add <name> [--topic <topic>] [--secret <s> | --secret-file <file>|-]
       slicc ntfy hook list [--json]
       slicc ntfy hook rm <name>

SLICC's ntfy gateway, https://ntfy.sliccy.ai: a token for ntfy, and webhook
URLs whose messages arrive on an ntfy topic. Each kernel user has its own.

  slicc ntfy          what ntfy's client config says: its path, the host and
                      whether the token is sealed (the file holds only a
                      placeholder for it) or plain. It asks SLICC nothing
  slicc ntfy setup    put default-host and default-token into
                      ${XDG_CONFIG_HOME:-$HOME/.config}/ntfy/client.yml with
                      mode 0600, keeping its other settings. It never prints
                      the token. When SLICC seals the token in its vault,
                      the file gets its placeholder, and setup prints the
                      secret's name and the policy root adds for it.
                      --rotate first makes a new token: the old one stops
                      working, your hooks keep working
  slicc ntfy hook add <name>
                      make a webhook URL and print only that. Its messages go
                      to the topic <name>, or --topic. With a secret
                      (--secret-file - reads it from stdin), the gateway
                      checks GitHub, Stripe, Standard Webhooks, Slack and
                      GitLab signatures
  slicc ntfy hook list
                      your hooks and their URLs; --json prints SLICC's answer
                      as JSON
  slicc ntfy hook rm <name>
                      delete a hook; its URL stops working

After setup, ntfy needs no URL or token:

  echo "$secret" | slicc ntfy hook add github --secret-file -
  ntfy sub github 'agent send cone --lick=webhook --source github "$NTFY_RAW"'
  ntfy sub github 'agent --async --name gh-event --prompt "Handle this GitHub event: $NTFY_RAW"'

The first makes each message a lick for the cone, the second starts a
sub-agent per message. Anyone who can post to a hook URL chooses every
$NTFY_* value: treat them as untrusted, quote them, and never eval them.

A sealed token never reaches a program: SLICC's vault puts it into the
Authorization header of ntfy's requests to the gateway, and only once root
has added that policy to /etc/fnox/config.toml and
/etc/slicc/secrets-policy.toml. Until then, and while the vault is locked,
ntfy's requests are refused.

slicc asks the local link facade (SLICC_LINK_URL), which only root and
members of sudo may use. SLICC keeps the gateway's owner secret.

exit status: 0 on success, 1 on failure, 2 for bad usage, 3 when this SLICC instance
refuses.
`

const (
	ntfyMaxSecretFile = 4 << 10
	ntfyMinSecret     = 8
	ntfyMaxSecret     = 256
)

var (
	ntfyTokens      = regexp.MustCompile(`tk_[A-Za-z0-9]+`)
	ntfyTokenRe     = regexp.MustCompile(`^tk_[A-Za-z0-9]{1,256}$`)
	ntfyPlaceholder = regexp.MustCompile(`^fnox_proxy_[0-9a-f]{24}$`)
	ntfySecretRe    = regexp.MustCompile(`^NTFY_TOKEN_U[0-9]+$`)
	ntfyHostRe      = regexp.MustCompile(`^https://[A-Za-z0-9](?:[A-Za-z0-9.-]{0,251}[A-Za-z0-9])?(?::[0-9]{1,5})?$`)
	ntfyMemberRe    = regexp.MustCompile(`^[a-z]{1,16}(:[A-Za-z0-9._-]{1,128})?$`)
	ntfyHookName    = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
	ntfyTopicRe     = regexp.MustCompile(`^[-_A-Za-z0-9]{1,64}$`)
	ntfyReserved    = map[string]bool{"api": true, "file": true, "hook": true, "v1": true}
	ntfyValueFlag   = map[string]bool{"--topic": true, "--secret": true, "--secret-file": true}
)

type ntfyOpen struct {
	Kind   string `json:"kind"`
	Op     string `json:"op"`
	Rotate bool   `json:"rotate,omitempty"`
	Name   string `json:"name,omitempty"`
	Topic  string `json:"topic,omitempty"`
	Secret string `json:"secret,omitempty"`
}

type ntfyArgs struct {
	pos    []string
	flags  map[string]string
	rotate bool
	json   bool
}

type ntfyUsageError string

func (e ntfyUsageError) Error() string { return string(e) }

func parseNtfyArgs(args []string) (ntfyArgs, bool, error) {
	a := ntfyArgs{flags: map[string]string{}}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			a.pos = append(a.pos, arg)
			continue
		}
		name, value, inline := strings.Cut(arg, "=")
		switch {
		case name == "--help" || name == "-h":
			return a, true, nil
		case name == "--":
			a.pos = append(a.pos, args[i+1:]...)
			return a, false, nil
		case (name == "--rotate" || name == "--json") && !inline:
			a.rotate = a.rotate || name == "--rotate"
			a.json = a.json || name == "--json"
		case ntfyValueFlag[name]:
			if !inline {
				if i+1 >= len(args) {
					return a, false, ntfyUsageError(name + " needs a value")
				}
				i++
				value = args[i]
			}
			if _, twice := a.flags[name]; twice {
				return a, false, ntfyUsageError(name + " given twice")
			}
			a.flags[name] = value
		default:
			return a, false, ntfyUsageError(fmt.Sprintf("unknown flag %q", scrub(name)))
		}
	}
	return a, false, nil
}

func (a ntfyArgs) check(names int, flags ...string) error {
	allowed := map[string]bool{}
	for _, f := range flags {
		allowed[f] = true
	}
	switch {
	case a.rotate && !allowed["--rotate"]:
		return ntfyUsageError("--rotate only goes with slicc ntfy setup")
	case a.json && !allowed["--json"]:
		return ntfyUsageError("--json only goes with slicc ntfy hook list")
	}
	for _, f := range []string{"--topic", "--secret", "--secret-file"} {
		if _, given := a.flags[f]; given && !allowed[f] {
			return ntfyUsageError(f + " only goes with slicc ntfy hook add")
		}
	}
	switch {
	case len(a.pos) < names:
		return ntfyUsageError("name one hook")
	case len(a.pos) > names:
		return ntfyUsageError(fmt.Sprintf("unexpected argument %q", scrub(a.pos[names])))
	}
	return nil
}

func runNtfy(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	a, help, err := parseNtfyArgs(args)
	if help {
		fmt.Fprint(stdout, ntfyUsage)
		return 0
	}
	if err == nil {
		var code int
		code, err = a.run(stdin, stdout, stderr)
		if err == nil {
			return code
		}
	}
	var ue ntfyUsageError
	if errors.As(err, &ue) {
		fmt.Fprintf(stderr, "slicc ntfy: %s\n\n%s", ue, ntfyUsage)
		return 2
	}
	return ntfyFail(stderr, err, "")
}

func (a ntfyArgs) run(stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	sub := ""
	if len(a.pos) > 0 {
		sub, a.pos = a.pos[0], a.pos[1:]
	}
	switch sub {
	case "":
		if err := a.check(0); err != nil {
			return 0, err
		}
		return ntfyStatus(stdout, stderr), nil
	case "setup":
		if err := a.check(0, "--rotate"); err != nil {
			return 0, err
		}
		return ntfySetup(a.rotate, stderr), nil
	case "hook":
		return a.hook(stdin, stdout, stderr)
	}
	return 0, ntfyUsageError(fmt.Sprintf("unknown command %q", scrub(sub)))
}

func (a ntfyArgs) hook(stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	if len(a.pos) == 0 {
		return 0, ntfyUsageError("slicc ntfy hook takes add, list or rm")
	}
	op := a.pos[0]
	a.pos = a.pos[1:]
	switch op {
	case "add":
		if err := a.check(1, "--topic", "--secret", "--secret-file"); err != nil {
			return 0, err
		}
		open, err := a.hookOpen(stdin)
		if err != nil {
			return 0, err
		}
		return ntfyHookAdd(open, stdout, stderr), nil
	case "list":
		if err := a.check(0, "--json"); err != nil {
			return 0, err
		}
		return ntfyHookList(a.json, stdout, stderr), nil
	case "rm":
		if err := a.check(1); err != nil {
			return 0, err
		}
		if err := checkHookName(a.pos[0]); err != nil {
			return 0, err
		}
		return ntfyHookRm(a.pos[0], stderr), nil
	}
	return 0, ntfyUsageError(fmt.Sprintf("unknown command %q: slicc ntfy hook takes add, list or rm", scrub(op)))
}

func checkHookName(name string) error {
	if !ntfyHookName.MatchString(name) {
		return ntfyUsageError(fmt.Sprintf("%q isn't a hook name: 1 to 64 of a-z, 0-9, '.', '_' and '-', starting with a letter or digit", scrub(name)))
	}
	return nil
}

func checkTopic(topic string, named bool) error {
	switch {
	case !ntfyTopicRe.MatchString(topic) && !named:
		return ntfyUsageError(fmt.Sprintf("a hook's topic is its name, and %q isn't a topic (1 to 64 of A-Z, a-z, 0-9, '_' and '-'); give --topic", scrub(topic)))
	case !ntfyTopicRe.MatchString(topic):
		return ntfyUsageError(fmt.Sprintf("%q isn't a topic: 1 to 64 of A-Z, a-z, 0-9, '_' and '-'", scrub(topic)))
	case ntfyReserved[topic]:
		return ntfyUsageError(fmt.Sprintf("the gateway keeps the topic %q for itself; give another --topic", topic))
	}
	return nil
}

func (a ntfyArgs) hookOpen(stdin io.Reader) (ntfyOpen, error) {
	name := a.pos[0]
	open := ntfyOpen{Kind: "tray", Op: "ntfy-hook", Name: name}
	if err := checkHookName(name); err != nil {
		return open, err
	}
	topic, named := a.flags["--topic"]
	if !named {
		topic = name
	}
	if err := checkTopic(topic, named); err != nil {
		return open, err
	}
	if named {
		open.Topic = topic
	}
	secret, given := a.flags["--secret"]
	file, fromFile := a.flags["--secret-file"]
	switch {
	case given && fromFile:
		return open, ntfyUsageError("give --secret or --secret-file, not both")
	case fromFile:
		s, err := readSecret(file, stdin)
		if err != nil {
			return open, err
		}
		secret, given = s, true
	}
	if given {
		if n := utf8.RuneCountInString(secret); n < ntfyMinSecret || n > ntfyMaxSecret {
			return open, ntfyUsageError(fmt.Sprintf("a hook secret is %d to %d characters", ntfyMinSecret, ntfyMaxSecret))
		}
		open.Secret = secret
	}
	return open, nil
}

func readSecret(path string, stdin io.Reader) (string, error) {
	r := stdin
	where := "stdin"
	if path != "-" {
		f, err := os.Open(path)
		if err != nil {
			return "", fmt.Errorf("can't read the secret: %w", err)
		}
		defer func() { _ = f.Close() }()
		r, where = f, path
	}
	b, err := io.ReadAll(io.LimitReader(r, ntfyMaxSecretFile+1))
	if err != nil {
		return "", fmt.Errorf("can't read the secret from %s: %w", where, err)
	}
	if len(b) > ntfyMaxSecretFile {
		return "", ntfyUsageError("the secret in " + where + " is larger than 4 KiB")
	}
	return strings.TrimRight(string(b), "\r\n"), nil
}

func ntfyCall(open ntfyOpen) (json.RawMessage, error) {
	raw := os.Getenv(facade.EnvURL)
	if _, err := facade.ParseURL(raw); err != nil {
		return nil, err
	}
	if err := facade.Ready(); err != nil {
		return nil, err
	}
	return facade.Call(context.Background(), raw, open, trayAnswerWait, facade.Dial)
}

func ntfyScrub(s string) string {
	return ntfyTokens.ReplaceAllString(scrub(s), "tk_…")
}

func ntfyStatus(stdout, stderr io.Writer) int {
	path, err := ntfyConfigPath()
	if err != nil {
		return ntfyFail(stderr, err, "")
	}
	nf, err := loadNtfyFile(path)
	if err != nil {
		fmt.Fprintf(stderr, "slicc ntfy: can't read %s: %s\n", ntfyScrub(path), ntfyScrub(err.Error()))
		return 1
	}
	config := ntfyScrub(path)
	if !nf.exists {
		config += " (none)"
	} else if nf.moded && nf.mode&0o077 != 0 {
		config += fmt.Sprintf(" (mode %04o; slicc ntfy setup makes it 0600)", nf.mode)
	}
	host, token := nf.cfg.value(ntfyHostKey), nf.cfg.value(ntfyTokenKey)
	state := "not set up; slicc ntfy setup sets it up"
	switch {
	case host != "" && strings.TrimSuffix(host, "/") != ntfyGateway:
		state = "ntfy uses another server; slicc ntfy setup switches it to SLICC's gateway"
	case host != "" && token != "":
		state = "set up"
	}
	fmt.Fprintf(stdout, "config  %s\nhost    %s\ntoken   %s\nstate   %s\n", config, dash(shownHost(host)), shownToken(token), state)
	return 0
}

func shownToken(token string) string {
	switch {
	case ntfyPlaceholder.MatchString(token):
		return "sealed (" + token + ")"
	case token != "":
		return "plain"
	}
	return "not set"
}

func shownHost(host string) string {
	if u, err := url.Parse(host); err == nil && u.User != nil {
		u.User = nil
		host = u.String()
	}
	return ntfyScrub(host)
}

type ntfyAccess struct {
	Host        string  `json:"host"`
	Member      string  `json:"member"`
	Token       *string `json:"token"`
	Secret      *string `json:"secret"`
	Placeholder *string `json:"placeholder"`
}

func (acc ntfyAccess) sealed() bool { return acc.Secret != nil || acc.Placeholder != nil }

func (acc ntfyAccess) check() error {
	switch {
	case !ntfyHostRe.MatchString(acc.Host):
		return errors.New("SLICC's link facade sent a gateway that isn't an https origin")
	case acc.Token != nil && acc.sealed():
		return errors.New("SLICC's link facade sent both a plain and a sealed ntfy token")
	case !acc.sealed() && !ntfyTokenRe.MatchString(deref(acc.Token)):
		return errors.New("SLICC's link facade sent a malformed ntfy token")
	case acc.sealed() && !ntfySecretRe.MatchString(deref(acc.Secret)):
		return errors.New("SLICC's link facade sent a malformed secret name for the sealed ntfy token")
	case acc.sealed() && !ntfyPlaceholder.MatchString(deref(acc.Placeholder)):
		return errors.New("SLICC's link facade sent a malformed placeholder for the sealed ntfy token")
	case acc.sealed() && acc.Host != ntfyGateway:
		return errors.New("SLICC's link facade sent a sealed ntfy token for a gateway other than " + ntfyGateway)
	case !ntfyMemberRe.MatchString(acc.Member):
		return errors.New("SLICC's link facade sent a malformed member name")
	}
	return nil
}

func (acc ntfyAccess) value() string {
	if acc.sealed() {
		return *acc.Placeholder
	}
	return *acc.Token
}

const ntfyPolicy = `
# /etc/fnox/config.toml
[secrets]
%[1]s = { provider = "seven", value = "%[2]s" }

[[proxy.rules]]
secret = "%[1]s"
domain = "%[3]s"
header = "authorization"
scheme = "bearer"
methods = ["GET", "POST", "PUT"]
paths = ["/", "/*", "/*/json", "/*/sse", "/*/raw", "/*/auth"]

# /etc/slicc/secrets-policy.toml
[exits]
%[1]s = ["page"]
`

func ntfySealedPolicy(stderr io.Writer, acc ntfyAccess) {
	fmt.Fprintf(stderr, "slicc: the token is sealed in SLICC's vault as %s; ntfy stays refused until root adds this policy (a rotation keeps the placeholder, so once is enough):\n", *acc.Secret)
	fmt.Fprintf(stderr, ntfyPolicy, *acc.Secret, *acc.Placeholder, strings.TrimPrefix(ntfyGateway, "https://"))
}

func ntfySetup(rotate bool, stderr io.Writer) int {
	path, err := ntfyConfigPath()
	if err != nil {
		return ntfyFail(stderr, err, "")
	}
	if _, err := loadNtfyFile(path); err != nil {
		return ntfyRefuse(stderr, path, err)
	}
	raw, err := ntfyCall(ntfyOpen{Kind: "tray", Op: "ntfy", Rotate: rotate})
	if err != nil {
		return ntfyFail(stderr, err, "")
	}
	var acc ntfyAccess
	if json.Unmarshal(raw, &acc) != nil {
		err = errors.New("SLICC's link facade sent a malformed ntfy answer")
	} else {
		err = acc.check()
	}
	if err != nil {
		return ntfyFail(stderr, err, "")
	}
	if rotate {
		fmt.Fprintln(stderr, "slicc: made a new ntfy token; the old one no longer works, your hooks still do")
	}
	changed, err := saveNtfyFile(path, acc.Host, acc.value())
	if err != nil {
		code := ntfyRefuse(stderr, path, err)
		if rotate {
			fmt.Fprintln(stderr, "slicc ntfy: SLICC keeps the new token; slicc ntfy setup writes it there once that works")
		}
		return code
	}
	if changed {
		fmt.Fprintf(stderr, "slicc: ntfy now uses %s as %s (default-host and default-token in %s)\n", acc.Host, acc.Member, ntfyScrub(path))
	} else {
		fmt.Fprintf(stderr, "slicc: ntfy already uses %s as %s (%s is unchanged)\n", acc.Host, acc.Member, ntfyScrub(path))
	}
	if acc.sealed() {
		ntfySealedPolicy(stderr, acc)
	}
	return 0
}

func ntfyRefuse(stderr io.Writer, path string, err error) int {
	var why *ntfyRefusal
	if errors.As(err, &why) {
		fmt.Fprintf(stderr, "slicc ntfy: won't write %s: %s; fix it or move it away, then run slicc ntfy setup again\n", ntfyScrub(path), ntfyScrub(why.why))
		return 1
	}
	fmt.Fprintf(stderr, "slicc ntfy: can't write %s: %s\n", ntfyScrub(path), ntfyScrub(err.Error()))
	return 1
}

type ntfyHook struct {
	Name    string  `json:"name"`
	Topic   string  `json:"topic"`
	URL     string  `json:"url"`
	Signed  bool    `json:"signed"`
	Created float64 `json:"created"`
}

func ntfyHookURL(s string) bool {
	if len(s) > 2048 || strings.ContainsFunc(s, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) {
		return false
	}
	u, err := url.Parse(s)
	return err == nil && u.Scheme == "https" && u.Host != "" && u.User == nil && u.RawQuery == "" && u.Fragment == "" && strings.HasPrefix(u.Path, "/hook/") && len(u.Path) > len("/hook/")
}

func ntfyHookAdd(open ntfyOpen, stdout, stderr io.Writer) int {
	raw, err := ntfyCall(open)
	if err != nil {
		return ntfyFail(stderr, err, open.Name)
	}
	var h ntfyHook
	if json.Unmarshal(raw, &h) != nil || !ntfyHookURL(h.URL) {
		return ntfyFail(stderr, errors.New("SLICC's link facade sent something that isn't a hook URL"), "")
	}
	fmt.Fprintln(stdout, h.URL)
	return 0
}

func ntfyHookList(asJSON bool, stdout, stderr io.Writer) int {
	raw, err := ntfyCall(ntfyOpen{Kind: "tray", Op: "ntfy-hooks"})
	if err != nil {
		return ntfyFail(stderr, err, "")
	}
	var list struct {
		Hooks *[]ntfyHook `json:"hooks"`
	}
	malformed := json.Unmarshal(raw, &list) != nil || list.Hooks == nil
	for _, h := range deref(list.Hooks) {
		malformed = malformed || h.Name == "" || !ntfyHookURL(h.URL)
	}
	if malformed {
		return ntfyFail(stderr, errors.New("SLICC's link facade sent a malformed hook list"), "")
	}
	if asJSON {
		var v any
		_ = json.Unmarshal(raw, &v)
		body, _ := json.Marshal(ntfyCleanJSON(v))
		fmt.Fprintf(stdout, "%s\n", body)
		return 0
	}
	if len(*list.Hooks) == 0 {
		fmt.Fprintln(stdout, "no hooks")
		return 0
	}
	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tTOPIC\tSIGNED\tCREATED\tURL")
	for _, h := range *list.Hooks {
		created := "-"
		if h.Created > 0 {
			created = time.Unix(int64(h.Created), 0).UTC().Format("2006-01-02 15:04Z")
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", ntfyScrub(h.Name), dash(ntfyScrub(h.Topic)), map[bool]string{true: "yes", false: "no"}[h.Signed], created, h.URL)
	}
	_ = tw.Flush()
	return 0
}

func deref[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}

func ntfyCleanJSON(v any) any {
	switch x := v.(type) {
	case map[string]any:
		for k, e := range x {
			x[k] = ntfyCleanJSON(e)
		}
	case []any:
		for i, e := range x {
			x[i] = ntfyCleanJSON(e)
		}
	case string:
		return ntfyTokens.ReplaceAllString(agentctl.Clean(x), "tk_…")
	}
	return v
}

func ntfyHookRm(name string, stderr io.Writer) int {
	if _, err := ntfyCall(ntfyOpen{Kind: "tray", Op: "ntfy-unhook", Name: name}); err != nil {
		return ntfyFail(stderr, err, name)
	}
	fmt.Fprintf(stderr, "slicc: deleted the hook %s; its URL no longer works\n", name)
	return 0
}

var ntfyCodes = map[string]string{
	"EACCES":     "this SLICC instance refused",
	"ENOTCONN":   "the local tray isn't connected, so SLICC can't reach the ntfy gateway (slicc tray shows why)",
	"EOPNOTSUPP": "the local link facade has no tray",
	"EINVAL":     "SLICC refused the request as invalid",
	"EAGAIN":     "the ntfy gateway is busy; try again later",
	"EIO":        "the ntfy gateway failed",
	"EEXIST":     "that hook already exists",
	"ENOENT":     "there's no such hook",
}

func ntfyRemote(re *agentctl.ResetError, name string) string {
	msg := ntfyScrub(re.Message)
	switch {
	case re.Code == "EEXIST" && name != "":
		return fmt.Sprintf("a hook named %s already exists (slicc ntfy hook rm %s deletes it)", name, name)
	case re.Code == "ENOENT" && name != "":
		return fmt.Sprintf("there's no hook named %s (slicc ntfy hook list shows yours)", name)
	case re.Code == "EAGAIN" && msg != "":
		return "the ntfy gateway is busy: " + msg
	case re.Code == "EIO" && msg != "":
		return "the ntfy gateway failed: " + msg
	case msg != "":
		return msg
	case ntfyCodes[re.Code] != "":
		return ntfyCodes[re.Code]
	}
	return ntfyScrub(re.Code)
}

func ntfyFail(stderr io.Writer, err error, name string) int {
	var re *agentctl.ResetError
	if errors.As(err, &re) && re.Remote {
		fmt.Fprintf(stderr, "slicc ntfy: %s\n", ntfyRemote(re, name))
		if re.Code == "EACCES" {
			return 3
		}
		return 1
	}
	fmt.Fprintf(stderr, "slicc ntfy: %s\n", ntfyScrub(err.Error()))
	return 1
}
