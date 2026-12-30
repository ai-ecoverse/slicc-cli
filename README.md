# slicc-cli

![A waffle pocket knife with a network plug, a key, a browser window, a folder and a blade folded out](https://raw.githubusercontent.com/ai-ecoverse/slicc-cli/main/docs/hero.webp)

`slicc` is the command line of SLICC, the agent that runs in a browser tab on `*.sliccy.ai`. It is one small binary for macOS, Windows and Linux, plus a WASI build that runs inside SLICC itself. It launches and links browsers, and lends a machine's network, compute, browsers and folders to a running SLICC instance. `npx sliccy@latest` and Sliccstart.app run this binary. It replaces slicc-node and slicc-swift.

## Why it exists

SLICC lives in a browser tab, so on its own it can't open a socket, drive another browser, run a program or read your disk. `slicc` can, and hands those powers to SLICC over a peer-to-peer WebRTC link, one capability at a time: the network, a shell over SSH, browsers over CDP, kernel services and host folders. You decide what each link offers.

## Install

On macOS and Linux:

```
curl -fsSL https://get.sliccy.ai/slicc | sh
```

On Windows, in Windows PowerShell 5.1 or PowerShell 7:

```
irm https://get.sliccy.ai/slicc.ps1 | iex
```

Both check the download against the release's `SHA256SUMS` and install without `sudo` or administrator rights, to `~/.local/bin` or `%LOCALAPPDATA%\Programs\slicc` (added to your user `PATH`). `… | sh -s -- --help` lists their options. The same scripts are attached to every [release](https://github.com/ai-ecoverse/slicc-cli/releases) as `install.sh` and `install.ps1`.

Other ways:

| how | command | notes |
| --- | --- | --- |
| npm | `npm install -g @ai-ecoverse/slicc`, or `npx @ai-ecoverse/slicc` | a small Node launcher that runs the right platform binary |
| npm, short name | `npx sliccy@latest` | the same launcher; `sliccy`'s version is slicc's major plus 6 (`sliccy@7.76.8` runs slicc 1.76.8) |
| Go | `go install github.com/ai-ecoverse/slicc-cli/cmd/slicc@latest` | needs Go 1.27.4 or newer; built on your machine, so unsigned |
| by hand | the [GitHub releases](https://github.com/ai-ecoverse/slicc-cli/releases) | `slicc-<os>-<arch>` for darwin, linux and windows on amd64 and arm64 |

**Updating and verifying.** `slicc update` replaces the running binary with the latest release after checking `SHA256SUMS` and its build provenance attestation (`--check` only reports); npm, Go and app-bundle installs update their own way. To check a download yourself, run `shasum -a 256 -c SHA256SUMS --ignore-missing` next to it, and `gh attestation verify SHA256SUMS --repo ai-ecoverse/slicc-cli --signer-workflow ai-ecoverse/slicc-shared-web/.github/workflows/pipeline.yml` for its provenance. The macOS binaries are signed and notarized; the Windows ones are unsigned, so SmartScreen may warn.

## Quick start

```
slicc
```

A picker lists this machine's browsers. Enter launches the best match in a separate SLICC profile (or attaches to one running with CDP), opens SLICC in it and links them. The dashboard then shows the browsers, the link and what it offers; `c` changes the capabilities, `m` shares a folder, `d` detaches and leaves the browsers running, `q` quits and closes the browsers this run launched.

With no SLICC profile and no CDP endpoint, `slicc` links SLICC in your everyday browser instead. `--yes` or `--plain` skips the picker; `--json` prints NDJSON events.

## Three ways to link

| where SLICC runs | command | what SLICC gets |
| --- | --- | --- |
| a browser `slicc` controls over CDP, on this machine | `slicc`, or `slicc attach --cdp <url>` for a browser you started with remote debugging | this machine's network and LAN, CDP for that browser and any extras you pick, kernel services, and folders and a shell if you share them |
| your everyday browser (Chrome, Edge or Firefox), on this machine, without CDP | `slicc open`, or `slicc pair` to print the pairing URL for an open SLICC tab | the same, without `cdp` |
| any browser, on another machine | in SLICC's Network panel, *Link a device*, then `slicc <join-url> follow` here | only what you offer with flags: `--exit` for the network (public addresses only), `--runner` for a shell, `--cdp` for a browser, `--mount` for a folder |

**Everyday browser.** `slicc open` opens a one-time pairing URL; you confirm in SLICC, and both sides pin each other's certificate, so the paired SLICC instance relinks by itself after a reload or restart. `slicc unpair` lists or forgets paired SLICC instances. Safari and other WebKit browsers can't reach `slicc` on loopback from an `https` page.

**Remote.** The join URL is a long-lived secret. Pass `-` (stdin) or `@<file>` in its place to keep it out of `ps`. `follow` reconnects by itself and stops when SLICC unlinks the device.

## Commands

| command | what it does |
| --- | --- |
| `slicc` | pick a browser, open SLICC in it and link it (see [Quick start](#quick-start)) |
| `slicc attach --cdp <url>` | link an open SLICC tab in a running CDP browser |
| `slicc open`, `slicc pair`, `slicc unpair` | link SLICC in your everyday browser, print a pairing URL, forget paired SLICC instances |
| `slicc <join-url> follow` | lend this machine to SLICC on another machine |
| `slicc <join-url> prompt <text>` | send SLICC's agent a prompt and stream its answer |
| `slicc <join-url> watch`, `wait`, `abort` | follow the agent, wait until it has nothing left to do, or abort its run |
| `slicc <join-url> agents [--watch \| --cones]` | list SLICC's agents with their status, queue and model, or its cones |
| `slicc <join-url> approvals [--watch]`, `decide <id> once\|always\|deny\|stop` | list what SLICC's agents wait for a person to allow, and answer one |
| `slicc <join-url> cdp [--port 9333]` | serve SLICC's browser on this machine as a CDP endpoint for Playwright, Puppeteer and other CDP clients |
| `slicc tray [-a] [-q] [--json]` | list the `slicc` processes on this machine that hold a link |
| `slicc browsers [--json]` | list running CDP endpoints and installed browsers, best match first |
| `slicc launch [--browser <id>] [--profile <name>]` | launch a browser with CDP in a SLICC profile and print its CDP URL |
| `slicc lease …` | give an agent read access to one task tab in your browser, with your approval (see [Signed leases](#signed-leases-one-task-tab)) |
| `slicc ntfy setup`, `slicc ntfy hook add\|list\|rm` | inside SLICC: give ntfy a token for SLICC's gateway and make webhook URLs (see [Webhooks with ntfy](#webhooks-with-ntfy)) |
| `slicc install jerk` | install [slicc-jerk](https://github.com/ai-ecoverse/slicc-jerk#readme), which gets tokens for SLICC's vault |
| `slicc update [--check]` | update this binary |
| `slicc capabilities [--json]` | what this `slicc` offers a program that drives it |

The agent commands (`prompt`, `watch`, `wait`, `abort`, `agents`, `approvals`, `decide`, `cdp`) take `--cdp <url>` instead of a join URL to link to SLICC on this machine. `slicc <command> --help` lists every flag.

## Options you'll use

| option | on | what it does |
| --- | --- | --- |
| `--mount <path>[:<name>][:ro]` | `slicc`, `attach`, `open`, `follow` | share a folder with SLICC's kernel, read-only with `:ro` (see [Host folders](#host-folders)) |
| `--runner <argv…> [--]` | the same | offer a shell over SSH; each command runs as `<argv…> <command>`, for example `--runner bash -c` or `--runner docker exec -i box sh -c --` |
| `--exit` | `follow` | offer this machine's network (public addresses only, unless `--allow`) |
| `--allow <rule>`, `--deny <rule>` | all linking commands | open or close addresses, as `CIDR` or `CIDR:port` (see [Network policy](#network-policy)) |
| `--cdp <url>` | `slicc`, `follow` | add a CDP browser; on `follow`, the only way to offer one |
| `--cdp-extra <url>` | `attach` | another browser SLICC may drive besides the one it runs in |
| `--browser <id>`, `--profile <name>`, `--headless` | `slicc`, `launch` | choose the browser and SLICC profile, or run without a window |
| `--no-slicc-flags` | `launch` | leave out the flags and prefs that keep a background SLICC tab running (no background throttling or tab freezing) |
| `--kernel-port <n>`, `--no-kernel` | local linking commands | where kernel services listen (default 80, or a spare port), or none |
| `--jerk`, `--jerk-seal`, `--no-jerk` | `follow`; `slicc`, `attach` | offer slicc-jerk's sign-ins and token sealing (opt-in on `follow`, on by default locally) |
| `--json` | most commands | machine-readable output (see [Driving slicc from a program](#driving-slicc-from-a-program-slicc-capabilities)) |

Kernel services make SLICC's in-kernel servers reachable at `http://<port>.kernel.localhost/`, from this machine only.

## Remote control: `slicc prompt`, `watch`, `wait` and `abort`

These talk to SLICC's agent ([slicc-agent](https://github.com/ai-ecoverse/slicc-agent#readme)) over a link that offers SLICC nothing. A local link may control the agent; a remote device only once *Allow remote control* is on for it in SLICC's Linked devices.

```
slicc <join-url> prompt "summarize today's mail"
slicc <join-url> prompt --allsettled 30s @task.md    # wait until the agent and its scoops are done
slicc <join-url> watch --since <entry-id>            # follow the agent, resuming where you left off
slicc <join-url> wait --timeout 10m
slicc <join-url> abort
```

- `prompt` streams the assistant's text to stdout and tool calls, notices and errors to stderr. When SLICC is busy the prompt queues as a follow-up; `--steer` steers the running turn and `--reject` gives up instead. Ctrl-C leaves the run going in SLICC, unless `--abort-on-interrupt`.
- `--cone <id|name>` reaches another cone than the one SLICC's tab shows; `slicc <join-url> agents --cones` lists them.
- `--json` prints SLICC's events as NDJSON. Exit codes: 0 done, 1 failed, 2 usage, 3 not allowed, 124 `wait` timed out, 130 interrupted.

Prompt text and event contents never go to logs or telemetry.

## Approvals: `slicc approvals` and `slicc decide`

SLICC files what its agents want a person to allow (a guest's tool call, `sudo`, a capture) as approvals. `slicc approvals [--watch]` lists them with the judge's verdict and time left (`no limit` when an approval never expires), and shows characters that hide or reorder text by their code, such as `<U+202E>`; `slicc decide <id> once|always|deny|stop [--reason <text>]` answers one, so a policy or another app can answer for you. Both need the remote-control permission. Inside SLICC, `decide` doesn't exist: an agent there can never answer its own approvals.

## Agent inventory: `slicc agents`

`slicc agents [--watch]` lists the cone SLICC's tab shows and its live scoops, with status, queue and model. It is read-only and carries no prompt, transcript, name, path or credential. `--cones` lists every cone by id and name, for `--cone`.

## Driving SLICC's browser from another computer: `slicc <join-url> cdp`

`slicc <join-url> cdp` serves SLICC's browser on this machine's loopback, as Chrome serves its own debugging port, so stock clients drive it:

```
slicc @join.txt cdp --port 9333
# then, in Playwright: chromium.connectOverCDP("http://127.0.0.1:9333")
```

Every connection goes through SLICC's guard, so SLICC's pages and the vault stay out of reach, and *Browser* must be on for this device in SLICC's Linked devices. The endpoint has no token: any program on this machine can use it while it runs.

## Running links: `slicc tray`

```
PID   MODE    SLICC           DEVICE     STATE                   OFFERS
4121  follow  SLICC on macOS  3fa9…c210  connected 2h            exit,ssh,fs:proj
6012  attach  SLICC           -          connected 1d            exit,cdp,kernel:80
7104  cdp     SLICC on macOS  3fa9…c210  connected 5m            cdp:9333
```

`slicc tray` lists this machine's `slicc` processes that hold a link, as `screen -ls` does; `-q` prints PIDs, `-a` adds known trays not followed now. Each process serves an owner-only control socket answering `status`, `stop` and `detach`. Inside SLICC, `slicc tray` shows the local tray (see [Inside SLICC](#inside-slicc)).

## Host folders

`--mount ~/project` shares a folder with SLICC's kernel, which mounts it with its `hostfs` driver (in SLICC: `mount -t hostfs <device>/project /mnt/p`). Add `:<name>` to choose the name SLICC sees and `:ro` to make it read-only. Nothing outside a shared folder is reachable, symlinks included, and names never reveal host paths. Some folders are never shared, even inside one that is: slicc's own config (its keys and tray state), browser profiles, and slicc-jerk's and fnox's files. In the dashboard, `m` shares another folder while the link is up. SLICC six's form, `--mount <os-path>:<vfs-path>`, is refused with a hint. On macOS and Linux, a file or folder SLICC creates lands in the very folder SLICC checked: if something replaced that folder in the meantime, the create fails rather than landing in the replacement. There, a call can also ask the host to follow no links, set attributes on an open file and, on some filesystems, name the parent folder it means or check a directory's key. On Windows, SLICC's kernel checks the folders above instead.

## Network policy

A link's network is checked on every address actually connected, after DNS, so a name can't rebind past it. A refusal is `EACCES`.

| mode | allowed by default |
| --- | --- |
| local (`slicc`, `attach`, `open`) | the internet, this machine and the LAN |
| remote (`follow --exit`) | public addresses only: no loopback, private, CGNAT or tailnet, link-local or cloud-metadata ranges |

`--allow` and `--deny` take `CIDR` or `CIDR:port`, repeatable; the most specific rule wins, and `--deny 127.0.0.0/8` or `--deny 192.168.0.0/16` takes loopback or the LAN back out of a local link. In every mode, browser debugging ports on this machine (9222–9229, every running browser's `--remote-debugging-port`, and the ports of browsers `slicc` drives) stay closed whatever `--allow` says, so SLICC never gets raw CDP around its guard; only `--expose-debug-port <port>` opens one.

## Signed leases: one task tab

A lease lets an agent outside SLICC, or a native agent on this machine, read one task tab in a browser you choose, for a limited time, after you approve it in a terminal. The requester supplies a review command with its key's thumbprint:

```
slicc lease review --to jkt:<thumbprint> --allow https://billing.example --for 1h
```

Review walks you through choosing a browser, pairing with the requester, and checking the exact sites and duration before you press Allow. A lease grants navigation and top-document snapshots (`read`) on the allowed sites only; `interact`, `eval` and `storage` must be asked for and granted separately. An allowed site still runs its own scripts with your session. `slicc lease status` lists grants and `slicc lease revoke <lease>` ends one at once. Any process of your OS user can approve through the broker's control socket, so run untrusted local agents as another user or in a sandbox. `slicc lease job` and `slicc lease listen` are the requester and waiting-terminal sides; see their `--help`.

**Letting it submit one form.** To also let the requester leave a note, add the exact address the form posts to:

```
slicc lease review --to jkt:<thumbprint> --allow https://billing.example --ordinary-form https://billing.example/notes --for 1h
```

It can then fill one Note or Comment field and submit that form once; everything else stays read-only. The form must have only that field and its button, and the browser window has to be in front while the form is used. Approve it only on a site you trust: the site's own scripts can send the text elsewhere, even before the submit. If a submit ends with `E_OUTCOME_UNKNOWN`, look at the page before you allow another one.

## Driving slicc from a program: `slicc capabilities`

`slicc capabilities --json` is the handshake for a program that drives `slicc`, such as a native app: one JSON document listing its commands, their `--json` output and the agent and control-socket operations. With `--json`, the linking commands, `launch` and `cdp` print NDJSON lifecycle events (`linked`, `link-lost`, `reconnecting`, `error`, `closed`, …), and `browsers`, `unpair` and `capabilities` print one document. Fields may be added; existing ones keep their meaning. [`test/integration/testdata/native/`](test/integration/testdata/native/) has a checked fixture for each format. Join URLs, tokens and `--cdp` paths never appear in this output.

## Inside SLICC

`@ai-ecoverse/wasi-slicc` is `slicc` built for [SLICC’s kernel](https://github.com/ai-ecoverse/slicc-kernel#readme). From one SLICC instance you can prompt, watch and abort an agent on another, list its approvals, manage your local tray, and give ntfy a token and webhook URLs. In the SLICC terminal:

```
slicc <join-url> prompt "…"     # also watch, wait, abort and approvals
slicc tray                      # the local tray and linked devices
slicc tray url | rotate | unlink <device> | retry
slicc ntfy setup [--rotate]     # ntfy's token for SLICC's gateway
slicc ntfy hook add <name> | hook list | hook rm <name>
slicc lease start --allow https://example.com --for 2m
```

SLICC's page holds the WebRTC link; the program reaches it through the kernel's link facade at `SLICC_LINK_URL` (`tcp://127.0.0.1:<port>`), with slicc-kernel 1.92.0 or later. Only root and `sudo` members (cones) may use it, with kernel users `enforce`. `decide`, `follow`, `attach`, `open`, `agents` and `update` aren't available there.

### Webhooks with ntfy

[`ntfy`](https://github.com/ai-ecoverse/homescoop/tree/main/packages/wasi-ntfy/package#readme) in SLICC talks to SLICC's ntfy gateway at `https://ntfy.sliccy.ai`. `slicc ntfy setup` gets the calling kernel user its own token from SLICC and writes `default-host` and `default-token` into `${XDG_CONFIG_HOME:-$HOME/.config}/ntfy/client.yml` with mode 0600. Every other setting in that file stays as it is, `subscribe:` entries included. It refuses a file it can't parse and says why, never prints the token, and leaves the file as it was when run again. `--rotate` makes a new token first: the old one stops working, hooks keep working. `slicc ntfy` shows what the file says (its host, and whether the token is `sealed` or `plain`) without asking SLICC.

When SLICC seals the token in its vault, no program sees it, ntfy included (older SLICC releases hand out the token itself, and `slicc` still takes that): `client.yml` gets only its placeholder (`fnox_proxy_…`), and the vault puts the token into the `Authorization` header of ntfy's requests to the gateway. That needs root's policy for the user's secret, `NTFY_TOKEN_U<uid>`; `slicc ntfy setup` prints it on stderr with the name and placeholder filled in, and root adds it once, since a rotation keeps the placeholder:

```toml
# /etc/fnox/config.toml
[secrets]
NTFY_TOKEN_U1000 = { provider = "seven", value = "fnox_proxy_…" }

[[proxy.rules]]
secret = "NTFY_TOKEN_U1000"
domain = "ntfy.sliccy.ai"
header = "authorization"
scheme = "bearer"
methods = ["GET", "POST", "PUT"]
paths = ["/", "/*", "/*/json", "/*/sse", "/*/raw", "/*/auth"]

# /etc/slicc/secrets-policy.toml
[exits]
NTFY_TOKEN_U1000 = ["page"]
```

There is no `[exec]` line for it, so `fnox exec` never hands the token to a program. Until root adds the policy, and while the vault is locked, ntfy's requests are refused (`ntfy sub` keeps retrying). `slicc` takes a sealed token only for `https://ntfy.sliccy.ai`, and a secret name only of the form `NTFY_TOKEN_U<uid>`.

`slicc ntfy hook add <name> [--topic <topic>] [--secret <s> | --secret-file <file>|-]` makes a webhook URL and prints only that; the hook's messages arrive on the topic `<name>` (or `--topic`). With a secret, the gateway checks GitHub, Stripe, Standard Webhooks, Slack and GitLab signatures; `--secret-file -` reads it from stdin and keeps it out of `ps`. `slicc ntfy hook list [--json]` lists your hooks and `slicc ntfy hook rm <name>` deletes one. SLICC keeps the gateway's owner secret; `slicc` only asks the link facade.

```sh
slicc ntfy setup
mkdir -p ~/.slicc/webhooks && echo '{"target":"cone","message":"GitHub event"}' > ~/.slicc/webhooks/github.json
url=$(echo "$secret" | slicc ntfy hook add github --secret-file -)   # give $url to GitHub
ntfy sub github 'agent send cone --lick=webhook --source github "$NTFY_RAW"'                    # a lick per event
ntfy sub github 'agent --async --name gh-event --prompt "Handle this GitHub event: $NTFY_RAW"'  # a sub-agent per event
```

Anyone who can post to a hook URL chooses every `$NTFY_*` value the command gets: treat them as untrusted, quote them, and never `eval` them. In the kernel's crontab, `@reboot ntfy sub --from-config` keeps the `subscribe:` entries running across reloads.

## Web pages in sprinkles

When `slicc` links SLICC over CDP (`slicc`, `slicc attach`), a sprinkle can show any web page in a `<slicc-framebuster>` frame, also one that refuses framing: for that frame only, `slicc` lifts `X-Frame-Options` and CSP `frame-ancestors` from the page's responses, and sends the page your first-party cookies as a tab would.

`slicc` also puts [mcpcat](https://github.com/ai-ecoverse/mcpcat)'s annotation editor into that frame, as slicc-extension does: the page gets an **Annotate** button, and each batch you send with **Send to agent** goes to the frame's component in SLICC, which hands it to the sprinkle. Only the framebuster frame gets the editor, never frames inside the page, other frames in SLICC's tab, or a document of SLICC's own origin; the batch goes to SLICC's origin only and carries annotations, nothing else.

## Coming from SLICC six or slicc-node

- **SLICC six** stays available as `npx sliccy@6`; six's flags make `slicc` print that command. `slicc --profile six` uses six's Chrome profile in place, writing nothing to it, and plain `slicc` opens SLICC there on `https://www.sliccy.ai/7/` when that profile holds six's data, so six moves into SLICC 7.
- **slicc-node** users run `slicc open` instead: no proxy port and no key, and `--page`, `--origin`, `--mount` and `--kernel-port` work as before.

## What you can rely on

- **Only what you offer crosses a link.** Each link carries the capabilities its HELLO lists and nothing else; remote links offer nothing unless you pass a flag for it.
- **SLICC's own pages stay out of reach.** With `cdp`, SLICC gets full control of every browser you list, the one it runs in included, so list only browsers you'd let it use as you. The exceptions are SLICC's own origin, the vault, and the browser's privileged pages (settings, password manager, extension pages, `file://`), which `slicc`'s guard keeps out of reach.
- **Pairings are pinned.** Links check each side's certificate fingerprint; the tray hub never sees link traffic.
- **Secrets stay out of output.** Join URLs, pairing tokens, `--cdp` paths and queries, credentials and prompt text never go to logs, errors, `--json` output or telemetry.
- **Downloads are checked.** `install.sh`, `install.ps1`, `slicc update` and `slicc install` verify `SHA256SUMS`, and `update` and `install` also the build provenance attestation.
- **Telemetry is minimal.** Release builds send which subcommand ran and fixed operational error sources, sampled 1 in 100, through [go-optel](https://github.com/ai-ecoverse/go-optel), with no arguments, URLs or paths. `SLICC_NO_TELEMETRY=1` turns it off.
- **Compatibility.** macOS, Linux and Windows 10+ on amd64 and arm64, as static binaries; Chromium browsers from version 116.

## How it fits

| repo | role |
| --- | --- |
| [slicc-bios](https://github.com/ai-ecoverse/slicc-bios#readme) | SLICC's page, and the other end of every link |
| [slicc-agent](https://github.com/ai-ecoverse/slicc-agent#readme) | the agent `prompt`, `watch`, `agents` and `approvals` talk to |
| [slicc-kernel](https://github.com/ai-ecoverse/slicc-kernel#readme) | SLICC's kernel, where kernel services and the WASI build run |
| [slicc-browsers](https://github.com/ai-ecoverse/slicc-browsers#readme) | the browser catalog and the guard rules shared by every SLICC tool |
| [slicc-cdp](https://github.com/ai-ecoverse/slicc-cdp#readme) | `playwright-cli`, which shares `slicc`'s browser profiles |
| [slicc-extension](https://github.com/ai-ecoverse/slicc-extension#readme) | the browser extension, an alternative to a CDP link |
| [slicc-jerk](https://github.com/ai-ecoverse/slicc-jerk#readme) | gets tokens on this machine for SLICC's vault |

## Development

Go 1.27.4 or newer, golangci-lint 2.15.0 or newer and Node 24 or newer. `npm ci`, then:

| command | what it does |
| --- | --- |
| `npm run build` | build `bin/slicc` (it reports `dev`) |
| `npm run lint` | the slicc lint tools, `gofmt`, `go mod tidy -diff`, `go vet` for every OS, golangci-lint |
| `npm test` | the integration tests in [`test/integration/`](test/integration/), which build the binary and drive it |
| `npm run dist` | cross-build every target into `artifacts/release/`, unsigned |

The integration tests specify `slicc`'s behaviour, the link protocol included, and a behaviour change comes with one. CI ([`ci.yml`](.github/workflows/ci.yml), the shared [slicc-shared-web](https://github.com/ai-ecoverse/slicc-shared-web#readme) pipeline) runs lint, the tests on Linux and AI reviews on every pull request; `windows.yml` runs the Windows tests on `main`. semantic-release releases from `main`: `fix:`, `feat:` and `perf:` titles release. The GitHub release stays a draft until its `SHA256SUMS.sigstore.json` is attached and verifies, and only then becomes latest, so `install.sh` and `slicc update` keep taking the previous release until then. [AGENTS.md](AGENTS.md) has the repository's rules.

### Rotating the trusted root

`slicc` verifies attestations against Sigstore's public-good trusted root, embedded as `internal/attest/trusted_root.json`. `TestTheEmbeddedSigstoreTrustedRootIsCurrent` fails when Sigstore publishes a new one. To rotate: run `node scripts/sigstore-root.mjs --write`, review the diff (new Fulcio certificates or Rekor keys, `validFor` ranges) against Sigstore's announcement, since the script doesn't check TUF signatures, and open a `fix:` pull request so a release ships it.
