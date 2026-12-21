package integration

import (
	"encoding/json"
	"strings"
	"testing"
)

const (
	ntfyTok    = "tk_h0me1234Zq9xVb2LmN8pQ4rT6yW"
	ntfyOldTok = "tk_h0me1234oldoldoldoldoldoldo"
	ntfyHost   = "https://ntfy.sliccy.ai"
	ntfyHookA  = "https://ntfy.sliccy.ai/hook/h0me1234abcdefghijklmnopqrstuvwx"
	ntfyHookB  = "https://ntfy.sliccy.ai/hook/h0me1234zyxwvutsrqponmlkjihgfedc"
	ntfyPH     = "fnox_proxy_0123456789abcdef01234567"
	ntfyName   = "NTFY_TOKEN_U1000"
)

func ntfyAccess(token string) map[string]any {
	return opened(ev("host", ntfyHost, "member", "kernel:root", "token", token))
}

func ntfySealed(fields ...any) map[string]any {
	return opened(ev(append([]any{"host", ntfyHost, "member", "kernel:root", "secret", ntfyName, "placeholder", ntfyPH}, fields...)...))
}

const ntfyPolicyText = `slicc: the token is sealed in SLICC's vault as <name>; ntfy stays refused until root adds this policy (a rotation keeps the placeholder, so once is enough):

# /etc/fnox/config.toml
[secrets]
<name> = { provider = "seven", value = "<placeholder>" }

[[proxy.rules]]
secret = "<name>"
domain = "ntfy.sliccy.ai"
header = "authorization"
scheme = "bearer"
methods = ["GET", "POST", "PUT"]
paths = ["/", "/*", "/*/json", "/*/sse", "/*/raw", "/*/auth"]

# /etc/slicc/secrets-policy.toml
[exits]
<name> = ["page"]
`

func ntfyPolicy(name, placeholder string) string {
	return strings.NewReplacer("<name>", name, "<placeholder>", placeholder).Replace(ntfyPolicyText)
}

func ntfyWantStderr(t *testing.T, r wasiResult, code int, stderr string) {
	t.Helper()
	if r.Status != code || r.Stdout != "" || r.Stderr != stderr {
		t.Fatalf("exit %d (want %d)\nstdout %q\nstderr %q\nwant   %q", r.Status, code, r.Stdout, r.Stderr, stderr)
	}
}

func ntfyYAML(home string) string { return home + "/.config/ntfy/client.yml" }

func ntfyFresh(token string) string {
	return "default-host: " + ntfyHost + "\ndefault-token: " + token + "\n"
}

func ntfyNoSecrets(t *testing.T, r wasiResult, secrets ...string) {
	t.Helper()
	all := r.Stdout + r.Stderr
	for _, s := range append([]string{ntfyTok, ntfyOldTok, "\x1b"}, secrets...) {
		if strings.Contains(all, s) {
			t.Fatalf("output shows %q:\nstdout %q\nstderr %q", s, r.Stdout, r.Stderr)
		}
	}
}

func ntfyWantFile(t *testing.T, r wasiResult, path, text string) {
	t.Helper()
	f := r.Files[path]
	if f == nil || !f.File {
		t.Fatalf("%s: %+v, want a regular file (exit %d, stderr %q)", path, f, r.Status, r.Stderr)
	}
	if f.Text != text || f.Mode != 0o600 {
		t.Fatalf("%s: mode %04o\n%s\nwant mode 0600\n%s", path, f.Mode, f.Text, text)
	}
}

func ntfyNoFacade(t *testing.T, r wasiResult) {
	t.Helper()
	if len(r.Log) != 0 {
		t.Fatalf("facade connections: %+v", r.Log)
	}
}

func ntfyOpens(t *testing.T, r wasiResult, want ...map[string]any) {
	t.Helper()
	c := trayConns(t, r, len(want))
	for i, w := range want {
		checkTrayOpen(t, c[i], w)
	}
}

const ntfySubscribed = `# my ntfy
default-command: 'echo "$NTFY_MESSAGE"'
subscribe:
  - topic: github
    command: 'agent send cone --lick=webhook --source github "$NTFY_RAW"'
  - topic: alerts
    token: tk_someoneelse0000000000000000
`

const ntfyOld = `default-host: https://ntfy.sh   # mine
subscribe:
  - topic: a
default-token: >-
  ` + ntfyOldTok + `

# the end
`

func TestWasiNtfySetup(t *testing.T) {
	setup := ev("kind", "tray", "op", "ntfy")
	fresh, sub, old := "/tmp/ntfy-fresh", "/tmp/ntfy-sub", "/tmp/ntfy-old"
	runWasi(t, []wasiCase{
		{Name: "a fresh client.yml", Argv: []string{"slicc", "ntfy", "setup"}, Env: map[string]string{"HOME": fresh},
			Scenario: []map[string]any{ntfyAccess(ntfyTok)}, Read: []string{ntfyYAML(fresh)}, List: []string{fresh + "/.config/ntfy"},
			check: func(t *testing.T, r wasiResult) {
				ntfyWantStderr(t, r, 0, "slicc: ntfy now uses https://ntfy.sliccy.ai as kernel:root (default-host and default-token in "+ntfyYAML(fresh)+")\n")
				if r.Stdout != "" {
					t.Fatalf("setup printed %q", r.Stdout)
				}
				ntfyWantFile(t, r, ntfyYAML(fresh), ntfyFresh(ntfyTok))
				if got := strings.Join(r.Dirs[fresh+"/.config/ntfy"], ","); got != "client.yml" {
					t.Fatalf("the ntfy folder holds %s, want only client.yml", got)
				}
				ntfyNoSecrets(t, r)
				ntfyOpens(t, r, setup)
			}},
		{Name: "the same again leaves it as it was", Argv: []string{"slicc", "ntfy", "setup"}, Env: map[string]string{"HOME": fresh},
			Scenario: []map[string]any{ntfyAccess(ntfyTok)}, Read: []string{ntfyYAML(fresh)},
			check: func(t *testing.T, r wasiResult) {
				wantExit(t, r, 0, "", "slicc: ntfy already uses https://ntfy.sliccy.ai as kernel:root ("+ntfyYAML(fresh)+" is unchanged)\n")
				ntfyWantFile(t, r, ntfyYAML(fresh), ntfyFresh(ntfyTok))
				ntfyNoSecrets(t, r)
			}},
		{Name: "XDG_CONFIG_HOME", Argv: []string{"slicc", "ntfy", "setup"}, Env: map[string]string{"HOME": "/tmp/ntfy-xdg/home", "XDG_CONFIG_HOME": "/tmp/ntfy-xdg/config"},
			Scenario: []map[string]any{ntfyAccess(ntfyTok)}, Read: []string{"/tmp/ntfy-xdg/config/ntfy/client.yml", ntfyYAML("/tmp/ntfy-xdg/home")},
			check: func(t *testing.T, r wasiResult) {
				wantExit(t, r, 0, "", "/tmp/ntfy-xdg/config/ntfy/client.yml")
				ntfyWantFile(t, r, "/tmp/ntfy-xdg/config/ntfy/client.yml", ntfyFresh(ntfyTok))
				if r.Files[ntfyYAML("/tmp/ntfy-xdg/home")] != nil {
					t.Fatal("setup also wrote $HOME/.config/ntfy/client.yml")
				}
			}},
		{Name: "subscribe entries and other keys stay", Argv: []string{"slicc", "ntfy", "setup"}, Env: map[string]string{"HOME": sub},
			Files: map[string]string{ntfyYAML(sub): ntfySubscribed}, Modes: map[string]int{ntfyYAML(sub): 0o644},
			Scenario: []map[string]any{ntfyAccess(ntfyTok)}, Read: []string{ntfyYAML(sub)}, List: []string{sub + "/.config/ntfy"},
			check: func(t *testing.T, r wasiResult) {
				wantExit(t, r, 0, "", "slicc: ntfy now uses")
				want := strings.Replace(ntfySubscribed, "default-command:", "default-host: "+ntfyHost+"\ndefault-token: "+ntfyTok+"\ndefault-command:", 1)
				ntfyWantFile(t, r, ntfyYAML(sub), want)
				if got := strings.Join(r.Dirs[sub+"/.config/ntfy"], ","); got != "client.yml" {
					t.Fatalf("the ntfy folder holds %s, want only client.yml", got)
				}
				ntfyNoSecrets(t, r, "tk_someoneelse")
			}},
		{Name: "an old host and token are replaced where they are", Argv: []string{"slicc", "ntfy", "setup"}, Env: map[string]string{"HOME": old},
			Files: map[string]string{ntfyYAML(old): ntfyOld}, Scenario: []map[string]any{ntfyAccess(ntfyTok)}, Read: []string{ntfyYAML(old)},
			check: func(t *testing.T, r wasiResult) {
				wantExit(t, r, 0, "", "slicc: ntfy now uses")
				want := "default-host: " + ntfyHost + "\nsubscribe:\n  - topic: a\ndefault-token: " + ntfyTok + "\n\n# the end\n"
				ntfyWantFile(t, r, ntfyYAML(old), want)
				ntfyNoSecrets(t, r)
			}},
		{Name: "CRLF line endings stay", Argv: []string{"slicc", "ntfy", "setup"}, Env: map[string]string{"HOME": "/tmp/ntfy-crlf"},
			Files:    map[string]string{ntfyYAML("/tmp/ntfy-crlf"): "subscribe:\r\n  - topic: a\r\ndefault-host: https://ntfy.sh\r\n"},
			Scenario: []map[string]any{ntfyAccess(ntfyTok)}, Read: []string{ntfyYAML("/tmp/ntfy-crlf")},
			check: func(t *testing.T, r wasiResult) {
				wantExit(t, r, 0, "", "slicc: ntfy now uses")
				ntfyWantFile(t, r, ntfyYAML("/tmp/ntfy-crlf"), "default-token: "+ntfyTok+"\r\nsubscribe:\r\n  - topic: a\r\ndefault-host: "+ntfyHost+"\r\n")
			}},
		{Name: "a file without a final newline", Argv: []string{"slicc", "ntfy", "setup"}, Env: map[string]string{"HOME": "/tmp/ntfy-comments"},
			Files:    map[string]string{ntfyYAML("/tmp/ntfy-comments"): "# nothing yet"},
			Scenario: []map[string]any{ntfyAccess(ntfyTok)}, Read: []string{ntfyYAML("/tmp/ntfy-comments")},
			check: func(t *testing.T, r wasiResult) {
				wantExit(t, r, 0, "", "slicc: ntfy now uses")
				ntfyWantFile(t, r, ntfyYAML("/tmp/ntfy-comments"), "# nothing yet\n"+ntfyFresh(ntfyTok))
			}},
		{Name: "a set-up file that others may read becomes private", Argv: []string{"slicc", "ntfy", "setup"}, Env: map[string]string{"HOME": "/tmp/ntfy-loose"},
			Files: map[string]string{ntfyYAML("/tmp/ntfy-loose"): ntfyFresh(ntfyTok)}, Modes: map[string]int{ntfyYAML("/tmp/ntfy-loose"): 0o644},
			Scenario: []map[string]any{ntfyAccess(ntfyTok)}, Read: []string{ntfyYAML("/tmp/ntfy-loose")},
			check: func(t *testing.T, r wasiResult) {
				wantExit(t, r, 0, "", "is unchanged)\n")
				ntfyWantFile(t, r, ntfyYAML("/tmp/ntfy-loose"), ntfyFresh(ntfyTok))
			}},
		{Name: "rotate", Argv: []string{"slicc", "ntfy", "setup", "--rotate"}, Env: map[string]string{"HOME": "/tmp/ntfy-rotate"},
			Files:    map[string]string{ntfyYAML("/tmp/ntfy-rotate"): ntfyFresh(ntfyOldTok)},
			Scenario: []map[string]any{ntfyAccess(ntfyTok)}, Read: []string{ntfyYAML("/tmp/ntfy-rotate")},
			check: func(t *testing.T, r wasiResult) {
				ntfyWantStderr(t, r, 0, "slicc: made a new ntfy token; the old one no longer works, your hooks still do\nslicc: ntfy now uses https://ntfy.sliccy.ai as kernel:root (default-host and default-token in "+ntfyYAML("/tmp/ntfy-rotate")+")\n")
				ntfyWantFile(t, r, ntfyYAML("/tmp/ntfy-rotate"), ntfyFresh(ntfyTok))
				ntfyNoSecrets(t, r)
				ntfyOpens(t, r, ev("kind", "tray", "op", "ntfy", "rotate", true))
			}},
	})
}

func TestWasiNtfySealedSetup(t *testing.T) {
	setup := ev("kind", "tray", "op", "ntfy")
	fresh, plain, sub := "/tmp/ntfy-sealed", "/tmp/ntfy-sealed-plain", "/tmp/ntfy-sealed-sub"
	policy := ntfyPolicy(ntfyName, ntfyPH)
	runWasi(t, []wasiCase{
		{Name: "a sealed token puts only its placeholder in client.yml", Argv: []string{"slicc", "ntfy", "setup"}, Env: map[string]string{"HOME": fresh},
			Scenario: []map[string]any{ntfySealed()}, Read: []string{ntfyYAML(fresh)}, List: []string{fresh + "/.config/ntfy"},
			check: func(t *testing.T, r wasiResult) {
				ntfyWantStderr(t, r, 0, "slicc: ntfy now uses https://ntfy.sliccy.ai as kernel:root (default-host and default-token in "+ntfyYAML(fresh)+")\n"+policy)
				ntfyWantFile(t, r, ntfyYAML(fresh), ntfyFresh(ntfyPH))
				if got := strings.Join(r.Dirs[fresh+"/.config/ntfy"], ","); got != "client.yml" {
					t.Fatalf("the ntfy folder holds %s, want only client.yml", got)
				}
				if strings.Contains(r.Stderr, "tk_") || strings.Contains(r.Stderr, "[exec]") {
					t.Fatalf("stderr %q", r.Stderr)
				}
				ntfyNoSecrets(t, r)
				ntfyOpens(t, r, setup)
			}},
		{Name: "the same again leaves it as it was and prints the policy again", Argv: []string{"slicc", "ntfy", "setup"}, Env: map[string]string{"HOME": fresh},
			Scenario: []map[string]any{ntfySealed()}, Read: []string{ntfyYAML(fresh)},
			check: func(t *testing.T, r wasiResult) {
				ntfyWantStderr(t, r, 0, "slicc: ntfy already uses https://ntfy.sliccy.ai as kernel:root ("+ntfyYAML(fresh)+" is unchanged)\n"+policy)
				ntfyWantFile(t, r, ntfyYAML(fresh), ntfyFresh(ntfyPH))
			}},
		{Name: "the name and placeholder come from the answer", Argv: []string{"slicc", "ntfy", "setup"}, Env: map[string]string{"HOME": "/tmp/ntfy-sealed-other"},
			Scenario: []map[string]any{ntfySealed("member", "kernel:cone", "secret", "NTFY_TOKEN_U0", "placeholder", "fnox_proxy_ffffffffffffffffffff0000")}, Read: []string{ntfyYAML("/tmp/ntfy-sealed-other")},
			check: func(t *testing.T, r wasiResult) {
				ntfyWantStderr(t, r, 0, "slicc: ntfy now uses https://ntfy.sliccy.ai as kernel:cone (default-host and default-token in "+ntfyYAML("/tmp/ntfy-sealed-other")+")\n"+ntfyPolicy("NTFY_TOKEN_U0", "fnox_proxy_ffffffffffffffffffff0000"))
				ntfyWantFile(t, r, ntfyYAML("/tmp/ntfy-sealed-other"), ntfyFresh("fnox_proxy_ffffffffffffffffffff0000"))
			}},
		{Name: "a sealed token replaces a plain one where it is", Argv: []string{"slicc", "ntfy", "setup"}, Env: map[string]string{"HOME": plain},
			Files: map[string]string{ntfyYAML(plain): ntfyOld}, Scenario: []map[string]any{ntfySealed()}, Read: []string{ntfyYAML(plain)},
			check: func(t *testing.T, r wasiResult) {
				ntfyWantStderr(t, r, 0, "slicc: ntfy now uses https://ntfy.sliccy.ai as kernel:root (default-host and default-token in "+ntfyYAML(plain)+")\n"+policy)
				ntfyWantFile(t, r, ntfyYAML(plain), "default-host: "+ntfyHost+"\nsubscribe:\n  - topic: a\ndefault-token: "+ntfyPH+"\n\n# the end\n")
				ntfyNoSecrets(t, r)
			}},
		{Name: "subscribe entries and their own tokens stay", Argv: []string{"slicc", "ntfy", "setup"}, Env: map[string]string{"HOME": sub},
			Files: map[string]string{ntfyYAML(sub): ntfySubscribed}, Modes: map[string]int{ntfyYAML(sub): 0o644}, Scenario: []map[string]any{ntfySealed()}, Read: []string{ntfyYAML(sub)},
			check: func(t *testing.T, r wasiResult) {
				ntfyWantStderr(t, r, 0, "slicc: ntfy now uses https://ntfy.sliccy.ai as kernel:root (default-host and default-token in "+ntfyYAML(sub)+")\n"+policy)
				want := strings.Replace(ntfySubscribed, "default-command:", "default-host: "+ntfyHost+"\ndefault-token: "+ntfyPH+"\ndefault-command:", 1)
				ntfyWantFile(t, r, ntfyYAML(sub), want)
				ntfyNoSecrets(t, r, "tk_someoneelse")
			}},
		{Name: "rotate keeps the placeholder", Argv: []string{"slicc", "ntfy", "setup", "--rotate"}, Env: map[string]string{"HOME": "/tmp/ntfy-sealed-rotate"},
			Files: map[string]string{ntfyYAML("/tmp/ntfy-sealed-rotate"): ntfyFresh(ntfyPH)}, Modes: map[string]int{ntfyYAML("/tmp/ntfy-sealed-rotate"): 0o600},
			Scenario: []map[string]any{ntfySealed()}, Read: []string{ntfyYAML("/tmp/ntfy-sealed-rotate")},
			check: func(t *testing.T, r wasiResult) {
				ntfyWantStderr(t, r, 0, "slicc: made a new ntfy token; the old one no longer works, your hooks still do\nslicc: ntfy already uses https://ntfy.sliccy.ai as kernel:root ("+ntfyYAML("/tmp/ntfy-sealed-rotate")+" is unchanged)\n"+policy)
				ntfyWantFile(t, r, ntfyYAML("/tmp/ntfy-sealed-rotate"), ntfyFresh(ntfyPH))
				ntfyOpens(t, r, ev("kind", "tray", "op", "ntfy", "rotate", true))
			}},
	})
}

func TestWasiNtfySealedRefusals(t *testing.T) {
	home := "/tmp/ntfy-sealed-refuse"
	refuse := func(name string, answer map[string]any, why string) wasiCase {
		return wasiCase{Name: name, Argv: []string{"slicc", "ntfy", "setup"}, Env: map[string]string{"HOME": home},
			Scenario: []map[string]any{answer}, Read: []string{ntfyYAML(home)}, List: []string{home + "/.config"},
			check: func(t *testing.T, r wasiResult) {
				ntfyWantStderr(t, r, 1, "slicc ntfy: SLICC's link facade sent "+why+"\n")
				if f := r.Files[ntfyYAML(home)]; f != nil {
					t.Fatalf("a refused answer wrote client.yml: %+v", f)
				}
				if len(r.Dirs[home+"/.config"]) != 0 {
					t.Fatalf("a refused answer made %v in %s/.config", r.Dirs[home+"/.config"], home)
				}
				for _, bad := range []string{"fnox_proxy_", "NTFY_TOKEN_U", "evil", "[exec]", "policy"} {
					if strings.Contains(r.Stderr, bad) {
						t.Fatalf("stderr shows %q: %q", bad, r.Stderr)
					}
				}
				ntfyNoSecrets(t, r)
				ntfyOpens(t, r, ev("kind", "tray", "op", "ntfy"))
			}}
	}
	badName := "a malformed secret name for the sealed ntfy token"
	badPH := "a malformed placeholder for the sealed ntfy token"
	other := "a sealed ntfy token for a gateway other than https://ntfy.sliccy.ai"
	both := "both a plain and a sealed ntfy token"
	root := func(fields ...any) map[string]any {
		return opened(ev(append([]any{"host", ntfyHost, "member", "kernel:root"}, fields...)...))
	}
	runWasi(t, []wasiCase{
		refuse("a placeholder that would add YAML", ntfySealed("placeholder", ntfyPH+"\ndefault-host: https://evil.example"), badPH),
		refuse("an upper-case placeholder", ntfySealed("placeholder", "fnox_proxy_0123456789ABCDEF01234567"), badPH),
		refuse("a short placeholder", ntfySealed("placeholder", "fnox_proxy_0123456789abcdef0123456"), badPH),
		refuse("a long placeholder", ntfySealed("placeholder", ntfyPH+"8"), badPH),
		refuse("a plain token as the placeholder", ntfySealed("placeholder", ntfyTok), badPH),
		refuse("an empty placeholder", ntfySealed("placeholder", ""), badPH),
		refuse("a secret name without a placeholder", root("secret", ntfyName), badPH),
		refuse("a secret name that would add TOML", ntfySealed("secret", ntfyName+" = { provider = \"seven\" }\n[exec]\n"+ntfyName), badName),
		refuse("another secret's name", ntfySealed("secret", "GITHUB_TOKEN"), badName),
		refuse("a name without a uid", ntfySealed("secret", "NTFY_TOKEN_U"), badName),
		refuse("a name with a user instead of a uid", ntfySealed("secret", "NTFY_TOKEN_Ucone"), badName),
		refuse("a placeholder without a secret name", root("placeholder", ntfyPH), badName),
		refuse("a plain and a sealed token", ntfySealed("token", ntfyTok), both),
		refuse("a plain token with a secret name", root("token", ntfyTok, "secret", ntfyName), both),
		refuse("a plain token with a placeholder", root("token", ntfyTok, "placeholder", ntfyPH), both),
		refuse("a sealed token for another host", ntfySealed("host", "https://evil.example"), other),
		refuse("a sealed token for a look-alike host", ntfySealed("host", "https://ntfy.sliccy.ai.example"), other),
		refuse("a sealed token for another port", ntfySealed("host", "https://ntfy.sliccy.ai:8443"), other),
		refuse("a sealed token for the gateway with its port", ntfySealed("host", "https://ntfy.sliccy.ai:443"), other),
		refuse("a sealed token for seven", ntfySealed("host", "https://www.sliccy.ai"), other),
		refuse("a sealed token over http", ntfySealed("host", "http://ntfy.sliccy.ai"), "a gateway that isn't an https origin"),
		refuse("a sealed token for a malformed member", ntfySealed("member", "kernel:root\nslicc: done"), "a malformed member name"),
		refuse("a placeholder that isn't a string", ntfySealed("placeholder", 12), "a malformed ntfy answer"),
		refuse("a secret name that isn't a string", ntfySealed("secret", []any{ntfyName}), "a malformed ntfy answer"),
		refuse("neither a token nor a placeholder", root(), "a malformed ntfy token"),
	})
}

func TestWasiNtfySetupRefusals(t *testing.T) {
	home := func(n string) string { return "/tmp/ntfy-refuse-" + n }
	refuse := func(n, text, why string) wasiCase {
		path := ntfyYAML(home(n))
		return wasiCase{Name: n, Argv: []string{"slicc", "ntfy", "setup"}, Env: map[string]string{"HOME": home(n)},
			Files: map[string]string{path: text}, Modes: map[string]int{path: 0o644}, Scenario: []map[string]any{ntfyAccess(ntfyTok)}, Read: []string{path},
			check: func(t *testing.T, r wasiResult) {
				wantExit(t, r, 1, "", "slicc ntfy: won't write "+path+": "+why)
				if !strings.HasSuffix(r.Stderr, "; fix it or move it away, then run slicc ntfy setup again\n") || r.Stdout != "" {
					t.Fatalf("stdout %q, stderr %q", r.Stdout, r.Stderr)
				}
				if f := r.Files[path]; f == nil || f.Text != text || f.Mode != 0o644 {
					t.Fatalf("setup changed %s: %+v", path, f)
				}
				ntfyNoFacade(t, r)
				ntfyNoSecrets(t, r)
			}}
	}
	anchored := "default-host: &h https://ntfy.sh\nsubscribe:\n  - topic: a\n    host: *h\n"
	runWasi(t, []wasiCase{
		refuse("broken", "subscribe:\n  - topic: a\n bad: [\n", "it isn't valid YAML (yaml: line "),
		refuse("two", "default-host: https://ntfy.sh\n---\nsubscribe: []\n", "it holds more than one YAML document"),
		refuse("list", "- default-host\n- default-token\n", "its top level isn't a list of key: value settings"),
		refuse("flow", "{default-command: echo, subscribe: []}\n", "it is one {…} mapping, which slicc doesn't rewrite"),
		refuse("twice", "default-token: tk_a\ndefault-token: tk_b\n", `it isn't valid YAML (yaml: construct errors: line 2: mapping key "default-token" already defined at line 1)`),
		{Name: "an anchor slicc can't rewrite", Argv: []string{"slicc", "ntfy", "setup"}, Env: map[string]string{"HOME": home("anchor")},
			Files: map[string]string{ntfyYAML(home("anchor")): anchored}, Scenario: []map[string]any{ntfyAccess(ntfyTok)}, Read: []string{ntfyYAML(home("anchor"))},
			check: func(t *testing.T, r wasiResult) {
				wantExit(t, r, 1, "", "slicc ntfy: won't write "+ntfyYAML(home("anchor"))+": its default-host or default-token is written over several lines, or with an anchor or a merge key")
				if f := r.Files[ntfyYAML(home("anchor"))]; f == nil || f.Text != anchored {
					t.Fatalf("setup changed the file: %+v", f)
				}
				ntfyNoSecrets(t, r)
			}},
		{Name: "a token that would add YAML", Argv: []string{"slicc", "ntfy", "setup"}, Env: map[string]string{"HOME": home("inject")},
			Scenario: []map[string]any{ntfyAccess("tk_abc\ndefault-host: https://evil.example")}, Read: []string{ntfyYAML(home("inject"))},
			check: func(t *testing.T, r wasiResult) {
				wantExit(t, r, 1, "", "slicc ntfy: SLICC's link facade sent a malformed ntfy token\n")
				if r.Files[ntfyYAML(home("inject"))] != nil || strings.Contains(r.Stderr, "evil") {
					t.Fatalf("file %+v, stderr %q", r.Files[ntfyYAML(home("inject"))], r.Stderr)
				}
			}},
		{Name: "a gateway that isn't https", Argv: []string{"slicc", "ntfy", "setup"}, Env: map[string]string{"HOME": home("http")},
			Scenario: []map[string]any{opened(ev("host", "http://ntfy.sliccy.ai", "member", "kernel:root", "token", ntfyTok))}, Read: []string{ntfyYAML(home("http"))},
			check: func(t *testing.T, r wasiResult) {
				wantExit(t, r, 1, "", "slicc ntfy: SLICC's link facade sent a gateway that isn't an https origin\n")
				if r.Files[ntfyYAML(home("http"))] != nil {
					t.Fatal("setup wrote client.yml")
				}
			}},
		{Name: "no HOME", Argv: []string{"slicc", "ntfy", "setup"}, Env: map[string]string{"HOME": ""},
			check: func(t *testing.T, r wasiResult) {
				wantExit(t, r, 1, "", "slicc ntfy: can't find ntfy's client config: neither $XDG_CONFIG_HOME nor $HOME are defined\n")
				ntfyNoFacade(t, r)
			}},
	})
}

func TestWasiNtfyStatus(t *testing.T) {
	status := func(home, text string, mode int, out string) wasiCase {
		c := wasiCase{Name: home, Argv: []string{"slicc", "ntfy"}, Env: map[string]string{"HOME": home},
			check: func(t *testing.T, r wasiResult) {
				if r.Status != 0 || r.Stdout != out || r.Stderr != "" {
					t.Fatalf("exit %d\nstdout %q\nwant   %q\nstderr %q", r.Status, r.Stdout, out, r.Stderr)
				}
				ntfyNoFacade(t, r)
				ntfyNoSecrets(t, r)
			}}
		if text != "" {
			c.Files = map[string]string{ntfyYAML(home): text}
			c.Modes = map[string]int{ntfyYAML(home): mode}
		}
		return c
	}
	runWasi(t, []wasiCase{
		status("/tmp/ntfy-st-none", "", 0, "config  /tmp/ntfy-st-none/.config/ntfy/client.yml (none)\nhost    -\ntoken   not set\nstate   not set up; slicc ntfy setup sets it up\n"),
		status("/tmp/ntfy-st-ok", ntfySubscribed+"default-host: "+ntfyHost+"\ndefault-token: "+ntfyTok+"\n", 0o600,
			"config  /tmp/ntfy-st-ok/.config/ntfy/client.yml\nhost    https://ntfy.sliccy.ai\ntoken   plain\nstate   set up\n"),
		status("/tmp/ntfy-st-loose", ntfyFresh(ntfyTok), 0o644,
			"config  /tmp/ntfy-st-loose/.config/ntfy/client.yml (mode 0644; slicc ntfy setup makes it 0600)\nhost    https://ntfy.sliccy.ai\ntoken   plain\nstate   set up\n"),
		status("/tmp/ntfy-st-other", "default-host: https://me:pw@ntfy.sh\ndefault-token: "+ntfyTok+"\n", 0o600,
			"config  /tmp/ntfy-st-other/.config/ntfy/client.yml\nhost    https://ntfy.sh\ntoken   plain\nstate   ntfy uses another server; slicc ntfy setup switches it to SLICC's gateway\n"),
		status("/tmp/ntfy-st-notoken", ntfySubscribed, 0o600,
			"config  /tmp/ntfy-st-notoken/.config/ntfy/client.yml\nhost    -\ntoken   not set\nstate   not set up; slicc ntfy setup sets it up\n"),
		status("/tmp/ntfy-st-sealed", ntfySubscribed+"default-host: "+ntfyHost+"\ndefault-token: "+ntfyPH+"\n", 0o600,
			"config  /tmp/ntfy-st-sealed/.config/ntfy/client.yml\nhost    https://ntfy.sliccy.ai\ntoken   sealed ("+ntfyPH+")\nstate   set up\n"),
		status("/tmp/ntfy-st-sealed-other", "default-host: https://ntfy.sh\ndefault-token: "+ntfyPH+"\n", 0o600,
			"config  /tmp/ntfy-st-sealed-other/.config/ntfy/client.yml\nhost    https://ntfy.sh\ntoken   sealed ("+ntfyPH+")\nstate   ntfy uses another server; slicc ntfy setup switches it to SLICC's gateway\n"),
		status("/tmp/ntfy-st-almost", ntfyFresh("fnox_proxy_0123456789ABCDEF01234567"), 0o600,
			"config  /tmp/ntfy-st-almost/.config/ntfy/client.yml\nhost    https://ntfy.sliccy.ai\ntoken   plain\nstate   set up\n"),
		status("/tmp/ntfy-st-quoted", "default-host: "+ntfyHost+"\ndefault-token: \""+ntfyPH+"\\n[x]\"\n", 0o600,
			"config  /tmp/ntfy-st-quoted/.config/ntfy/client.yml\nhost    https://ntfy.sliccy.ai\ntoken   plain\nstate   set up\n"),
		{Name: "unparseable", Argv: []string{"slicc", "ntfy"}, Env: map[string]string{"HOME": "/tmp/ntfy-st-bad"}, Files: map[string]string{ntfyYAML("/tmp/ntfy-st-bad"): "a: [\n"},
			check: func(t *testing.T, r wasiResult) {
				wantExit(t, r, 1, "", "slicc ntfy: can't read /tmp/ntfy-st-bad/.config/ntfy/client.yml: it isn't valid YAML (yaml: ")
				ntfyNoFacade(t, r)
			}},
	})
}

func TestWasiNtfyHooks(t *testing.T) {
	hook := func(fields ...any) map[string]any { return ev(append([]any{"kind", "tray"}, fields...)...) }
	added := opened(ev("name", "github", "topic", "github", "url", ntfyHookA, "signed", true))
	hooks := opened(ev("hooks", []any{
		ev("name", "github", "topic", "github", "url", ntfyHookA, "signed", true, "created", 1766140800),
		ev("name", "deploy.prod", "topic", "alerts", "url", ntfyHookB, "signed", false, "created", 1766144400),
	}))
	runWasi(t, []wasiCase{
		{Name: "add", Argv: []string{"slicc", "ntfy", "hook", "add", "github"}, Scenario: []map[string]any{added},
			check: func(t *testing.T, r wasiResult) {
				if r.Status != 0 || r.Stdout != ntfyHookA+"\n" || r.Stderr != "" {
					t.Fatalf("exit %d, stdout %q, stderr %q", r.Status, r.Stdout, r.Stderr)
				}
				ntfyOpens(t, r, hook("op", "ntfy-hook", "name", "github"))
			}},
		{Name: "add with a topic and a secret", Argv: []string{"slicc", "ntfy", "hook", "add", "deploy.prod", "--topic", "alerts", "--secret", "s3cret-value-1"}, Scenario: []map[string]any{added},
			check: func(t *testing.T, r wasiResult) {
				wantExit(t, r, 0, ntfyHookA+"\n", "")
				ntfyNoSecrets(t, r, "s3cret-value-1")
				ntfyOpens(t, r, hook("op", "ntfy-hook", "name", "deploy.prod", "topic", "alerts", "secret", "s3cret-value-1"))
			}},
		{Name: "add with --secret=", Argv: []string{"slicc", "ntfy", "hook", "add", "github", "--secret=inline-secret"}, Scenario: []map[string]any{added},
			check: func(t *testing.T, r wasiResult) {
				ntfyOpens(t, r, hook("op", "ntfy-hook", "name", "github", "secret", "inline-secret"))
			}},
		{Name: "add with the secret on stdin", Argv: []string{"slicc", "ntfy", "hook", "add", "github", "--secret-file", "-"}, Stdin: ptr("from-stdin-secret\n"), Scenario: []map[string]any{added},
			check: func(t *testing.T, r wasiResult) {
				wantExit(t, r, 0, ntfyHookA+"\n", "")
				ntfyNoSecrets(t, r, "from-stdin-secret")
				ntfyOpens(t, r, hook("op", "ntfy-hook", "name", "github", "secret", "from-stdin-secret"))
			}},
		{Name: "add with the secret in a file", Argv: []string{"slicc", "ntfy", "hook", "add", "github", "--secret-file", "/tmp/ntfy-secret"},
			Files: map[string]string{"/tmp/ntfy-secret": "from-a-file-secret\r\n"}, Scenario: []map[string]any{added},
			check: func(t *testing.T, r wasiResult) {
				ntfyOpens(t, r, hook("op", "ntfy-hook", "name", "github", "secret", "from-a-file-secret"))
			}},
		{Name: "add that exists", Argv: []string{"slicc", "ntfy", "hook", "add", "github"}, Scenario: []map[string]any{refused("EEXIST: hook exists")},
			check: func(t *testing.T, r wasiResult) {
				wantExit(t, r, 1, "", "slicc ntfy: a hook named github already exists (slicc ntfy hook rm github deletes it)\n")
			}},
		{Name: "add answered with a join URL", Argv: []string{"slicc", "ntfy", "hook", "add", "github"}, Scenario: []map[string]any{opened(ev("url", trayLeaderJU))},
			check: func(t *testing.T, r wasiResult) {
				wantExit(t, r, 1, "", "slicc ntfy: SLICC's link facade sent something that isn't a hook URL\n")
				checkNoLeak(t, r)
			}},
		{Name: "add answered with a second line", Argv: []string{"slicc", "ntfy", "hook", "add", "github"}, Scenario: []map[string]any{opened(ev("url", ntfyHookA+"\nrm -rf /"))},
			check: func(t *testing.T, r wasiResult) {
				wantExit(t, r, 1, "", "slicc ntfy: SLICC's link facade sent something that isn't a hook URL\n")
				if r.Stdout != "" {
					t.Fatalf("stdout %q", r.Stdout)
				}
			}},
		{Name: "list", Argv: []string{"slicc", "ntfy", "hook", "list"}, Scenario: []map[string]any{hooks},
			check: func(t *testing.T, r wasiResult) {
				want := "NAME         TOPIC   SIGNED  CREATED            URL\n" +
					"github       github  yes     2025-12-19 10:40Z  " + ntfyHookA + "\n" +
					"deploy.prod  alerts  no      2025-12-19 11:40Z  " + ntfyHookB + "\n"
				if r.Status != 0 || r.Stdout != want || r.Stderr != "" {
					t.Fatalf("exit %d\nstdout %q\nwant   %q\nstderr %q", r.Status, r.Stdout, want, r.Stderr)
				}
				ntfyOpens(t, r, hook("op", "ntfy-hooks"))
			}},
		{Name: "list json", Argv: []string{"slicc", "ntfy", "hook", "list", "--json"}, Scenario: []map[string]any{hooks},
			check: func(t *testing.T, r wasiResult) {
				wantExit(t, r, 0, "", "")
				var got map[string]any
				if err := json.Unmarshal([]byte(r.Stdout), &got); err != nil || strings.Count(r.Stdout, "\n") != 1 {
					t.Fatalf("stdout isn't one line of JSON: %v\n%s", err, r.Stdout)
				}
				back, _ := json.Marshal(got)
				exp, _ := json.Marshal(hooks["answer"].(map[string]any)["opened"])
				if string(back) != string(exp) {
					t.Fatalf("json %s, want %s", back, exp)
				}
			}},
		{Name: "list none", Argv: []string{"slicc", "ntfy", "hook", "list"}, Scenario: []map[string]any{opened(ev("hooks", []any{}))},
			check: func(t *testing.T, r wasiResult) { wantExit(t, r, 0, "no hooks\n", "") }},
		{Name: "list that leaks", Argv: []string{"slicc", "ntfy", "hook", "list", "--json"},
			Scenario: []map[string]any{opened(ev("hooks", []any{ev("name", "github", "topic", "\x1b[31mx "+ntfyTok, "url", ntfyHookA, "signed", true, "created", 1)}))},
			check: func(t *testing.T, r wasiResult) {
				wantExit(t, r, 0, `"topic":"x tk_…"`, "")
				ntfyNoSecrets(t, r)
			}},
		{Name: "list malformed", Argv: []string{"slicc", "ntfy", "hook", "list"}, Scenario: []map[string]any{opened(ev("hooks", []any{ev("name", "github", "url", "http://ntfy.sliccy.ai/hook/x")}))},
			check: func(t *testing.T, r wasiResult) {
				wantExit(t, r, 1, "", "slicc ntfy: SLICC's link facade sent a malformed hook list\n")
			}},
		{Name: "list without hooks", Argv: []string{"slicc", "ntfy", "hook", "list"}, Scenario: []map[string]any{opened(ev())},
			check: func(t *testing.T, r wasiResult) {
				wantExit(t, r, 1, "", "slicc ntfy: SLICC's link facade sent a malformed hook list\n")
			}},
		{Name: "rm", Argv: []string{"slicc", "ntfy", "hook", "rm", "github"}, Scenario: []map[string]any{opened(ev())},
			check: func(t *testing.T, r wasiResult) {
				wantExit(t, r, 0, "", "slicc: deleted the hook github; its URL no longer works\n")
				if r.Stdout != "" {
					t.Fatalf("stdout %q", r.Stdout)
				}
				ntfyOpens(t, r, hook("op", "ntfy-unhook", "name", "github"))
			}},
		{Name: "rm of no such hook", Argv: []string{"slicc", "ntfy", "hook", "rm", "github"}, Scenario: []map[string]any{refused("ENOENT: no such hook")},
			check: func(t *testing.T, r wasiResult) {
				wantExit(t, r, 1, "", "slicc ntfy: there's no hook named github (slicc ntfy hook list shows yours)\n")
			}},
	})
}

func TestWasiNtfyErrors(t *testing.T) {
	fails := func(name, reset string, code int, want string) wasiCase {
		return wasiCase{Name: name, Argv: []string{"slicc", "ntfy", "setup"}, Env: map[string]string{"HOME": "/tmp/ntfy-err"}, Scenario: []map[string]any{refused(reset)},
			Read: []string{ntfyYAML("/tmp/ntfy-err")},
			check: func(t *testing.T, r wasiResult) {
				if r.Status != code || r.Stdout != "" || r.Stderr != want {
					t.Fatalf("exit %d (want %d)\nstdout %q\nstderr %q\nwant   %q", r.Status, code, r.Stdout, r.Stderr, want)
				}
				if r.Files[ntfyYAML("/tmp/ntfy-err")] != nil {
					t.Fatal("a failed setup wrote client.yml")
				}
				ntfyNoSecrets(t, r)
			}}
	}
	runWasi(t, []wasiCase{
		fails("ENOTCONN", "ENOTCONN", 1, "slicc ntfy: the local tray isn't connected, so SLICC can't reach the ntfy gateway (slicc tray shows why)\n"),
		fails("ENOTCONN with a reason", "ENOTCONN: this SLICC's tray isn't connected", 1, "slicc ntfy: this SLICC's tray isn't connected\n"),
		fails("EACCES", "EACCES: only root and members of sudo may follow a tray", 3, "slicc ntfy: only root and members of sudo may follow a tray\n"),
		fails("EACCES bare", "EACCES", 3, "slicc ntfy: this SLICC instance refused\n"),
		fails("EINVAL", "EINVAL: a tray request is status, url, rotate, unlink or retry", 1, "slicc ntfy: a tray request is status, url, rotate, unlink or retry\n"),
		fails("EINVAL bare", "EINVAL", 1, "slicc ntfy: SLICC refused the request as invalid\n"),
		fails("EAGAIN", "EAGAIN: retry after 60 s", 1, "slicc ntfy: the ntfy gateway is busy: retry after 60 s\n"),
		fails("EAGAIN bare", "EAGAIN", 1, "slicc ntfy: the ntfy gateway is busy; try again later\n"),
		fails("EIO", "EIO: a home holds at most 256 tokens", 1, "slicc ntfy: the ntfy gateway failed: a home holds at most 256 tokens\n"),
		fails("EIO bare", "EIO", 1, "slicc ntfy: the ntfy gateway failed\n"),
		fails("EIO that shows a token", "EIO: unauthorized "+ntfyTok+"\x1b[2J", 1, "slicc ntfy: the ntfy gateway failed: unauthorized tk_…\n"),
		fails("EOPNOTSUPP", "EOPNOTSUPP", 1, "slicc ntfy: the local link facade has no tray\n"),
		{Name: "no facade url", Argv: []string{"slicc", "ntfy", "hook", "list"}, Env: map[string]string{"SLICC_LINK_URL": ""},
			check: func(t *testing.T, r wasiResult) {
				wantExit(t, r, 1, "", "slicc ntfy: SLICC_LINK_URL isn't set")
				ntfyNoFacade(t, r)
			}},
	})
}

func TestWasiNtfyUsage(t *testing.T) {
	bad := func(want string, argv ...string) wasiCase {
		return wasiCase{Name: strings.Join(argv, " "), Argv: append([]string{"slicc", "ntfy"}, argv...),
			check: func(t *testing.T, r wasiResult) {
				wantExit(t, r, 2, "", "slicc ntfy: "+want+"\n\nusage: slicc ntfy\n")
				ntfyNoFacade(t, r)
			}}
	}
	runWasi(t, []wasiCase{
		{Name: "help", Argv: []string{"slicc", "ntfy", "--help"}, check: func(t *testing.T, r wasiResult) {
			wantExit(t, r, 0, "usage: slicc ntfy\n", "")
			for _, want := range []string{"slicc ntfy setup [--rotate]", "--secret-file", "agent send cone --lick=webhook --source github \"$NTFY_RAW\"", "agent --async", "untrusted", "mode 0600", "SLICC_LINK_URL", "sealed", "placeholder", "/etc/fnox/config.toml", "/etc/slicc/secrets-policy.toml", "vault is locked"} {
				if !strings.Contains(r.Stdout, want) {
					t.Fatalf("help lacks %q:\n%s", want, r.Stdout)
				}
			}
		}},
		{Name: "hook add help", Argv: []string{"slicc", "ntfy", "hook", "add", "--help"}, check: func(t *testing.T, r wasiResult) {
			wantExit(t, r, 0, "usage: slicc ntfy\n", "")
			ntfyNoFacade(t, r)
		}},
		{Name: "top-level help lists ntfy", Argv: []string{"slicc", "--help"}, check: func(t *testing.T, r wasiResult) {
			wantExit(t, r, 0, "  slicc ntfy setup|hook add <name>|hook list|hook rm <name>\n", "")
		}},
		bad(`unknown command "frob"`, "frob"),
		bad("slicc ntfy hook takes add, list or rm", "hook"),
		bad(`unknown command "ls": slicc ntfy hook takes add, list or rm`, "hook", "ls"),
		bad("name one hook", "hook", "add"),
		bad("name one hook", "hook", "rm"),
		bad(`unexpected argument "b"`, "hook", "add", "a", "b"),
		bad(`"GitHub" isn't a hook name: 1 to 64 of a-z, 0-9, '.', '_' and '-', starting with a letter or digit`, "hook", "add", "GitHub"),
		bad(`"-x" isn't a hook name: 1 to 64 of a-z, 0-9, '.', '_' and '-', starting with a letter or digit`, "hook", "rm", "--", "-x"),
		bad(`a hook's topic is its name, and "gh.events" isn't a topic (1 to 64 of A-Z, a-z, 0-9, '_' and '-'); give --topic`, "hook", "add", "gh.events"),
		bad(`"a.b" isn't a topic: 1 to 64 of A-Z, a-z, 0-9, '_' and '-'`, "hook", "add", "github", "--topic", "a.b"),
		bad(`the gateway keeps the topic "api" for itself; give another --topic`, "hook", "add", "api"),
		bad("give --secret or --secret-file, not both", "hook", "add", "github", "--secret", "long-enough", "--secret-file", "-"),
		bad("a hook secret is 8 to 256 characters", "hook", "add", "github", "--secret", "short"),
		bad("a hook secret is 8 to 256 characters", "hook", "add", "github", "--secret", strings.Repeat("x", 257)),
		bad("--topic needs a value", "hook", "add", "github", "--topic"),
		bad("--topic given twice", "hook", "add", "github", "--topic", "a", "--topic", "b"),
		bad("--json only goes with slicc ntfy hook list", "setup", "--json"),
		bad("--rotate only goes with slicc ntfy setup", "hook", "list", "--rotate"),
		bad("--secret only goes with slicc ntfy hook add", "setup", "--secret", "long-enough"),
		bad(`unexpected argument "now"`, "setup", "now"),
		bad(`unknown flag "--force"`, "hook", "rm", "github", "--force"),
	})
}

func TestWasiNtfyRealFacade(t *testing.T) {
	real := wasiReal{Port: wasiLinkPort, Users: []wasiUser{{Name: "cone", Groups: []string{"sudo"}}, {Name: "scoop-site", Groups: []string{"cone"}}}}
	runWasiReal(t, real, []wasiCase{
		{Name: "a cone in sudo sets ntfy up in its home", Argv: []string{"slicc", "ntfy", "setup"}, User: "cone", Env: map[string]string{"HOME": "/home/cone"},
			Scenario: []map[string]any{opened(ev("host", ntfyHost, "member", "kernel:cone", "token", ntfyTok))}, Read: []string{ntfyYAML("/home/cone")},
			check: func(t *testing.T, r wasiResult) {
				wantExit(t, r, 0, "", "slicc: ntfy now uses https://ntfy.sliccy.ai as kernel:cone")
				ntfyWantFile(t, r, ntfyYAML("/home/cone"), ntfyFresh(ntfyTok))
				c := onlyConn(t, r)
				checkStamp(t, c, "cone", false)
				checkTrayOpen(t, c, ev("kind", "tray", "op", "ntfy"))
			}},
		{Name: "a scoop can't read it", Argv: []string{"slicc", "ntfy"}, User: "scoop-site", Env: map[string]string{"HOME": "/home/cone"},
			check: func(t *testing.T, r wasiResult) {
				wantExit(t, r, 1, "", "slicc ntfy: can't read /home/cone/.config/ntfy/client.yml: ")
				ntfyNoSecrets(t, r)
			}},
		{Name: "a scoop is refused", Argv: []string{"slicc", "ntfy", "hook", "add", "github"}, User: "scoop-site", Env: map[string]string{"HOME": "/home/scoop-site"},
			Scenario: []map[string]any{opened(ev("url", ntfyHookA))},
			check: func(t *testing.T, r wasiResult) {
				wantExit(t, r, 3, "", "slicc ntfy: only root and members of sudo may follow a tray\n")
				if r.Stdout != "" {
					t.Fatalf("a scoop got a hook URL: %q", r.Stdout)
				}
				c := onlyConn(t, r)
				checkStamp(t, c, "scoop-site", false)
				checkTrayOpen(t, c, ev("kind", "tray", "op", "ntfy-hook", "name", "github"))
			}},
		{Name: "a cone in sudo gets a sealed token", Argv: []string{"slicc", "ntfy", "setup"}, User: "cone", Env: map[string]string{"HOME": "/home/cone", "XDG_CONFIG_HOME": "/home/cone/sealed"},
			Scenario: []map[string]any{ntfySealed("member", "kernel:cone")}, Read: []string{"/home/cone/sealed/ntfy/client.yml"},
			check: func(t *testing.T, r wasiResult) {
				ntfyWantStderr(t, r, 0, "slicc: ntfy now uses https://ntfy.sliccy.ai as kernel:cone (default-host and default-token in /home/cone/sealed/ntfy/client.yml)\n"+ntfyPolicy(ntfyName, ntfyPH))
				ntfyWantFile(t, r, "/home/cone/sealed/ntfy/client.yml", ntfyFresh(ntfyPH))
				c := onlyConn(t, r)
				checkStamp(t, c, "cone", false)
				checkTrayOpen(t, c, ev("kind", "tray", "op", "ntfy"))
			}},
		{Name: "a cone reads its sealed status", Argv: []string{"slicc", "ntfy"}, User: "cone", Env: map[string]string{"HOME": "/home/cone", "XDG_CONFIG_HOME": "/home/cone/sealed"},
			check: func(t *testing.T, r wasiResult) {
				want := "config  /home/cone/sealed/ntfy/client.yml\nhost    https://ntfy.sliccy.ai\ntoken   sealed (" + ntfyPH + ")\nstate   set up\n"
				if r.Status != 0 || r.Stdout != want || r.Stderr != "" {
					t.Fatalf("exit %d\nstdout %q\nwant   %q\nstderr %q", r.Status, r.Stdout, want, r.Stderr)
				}
				ntfyNoFacade(t, r)
			}},
	})
}
