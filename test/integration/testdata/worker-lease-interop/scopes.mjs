import assert from "node:assert/strict";
import { spawn } from "node:child_process";

class Screen {
	constructor(rows, cols) {
		this.rows = rows;
		this.cols = cols;
		this.clear();
		this.pending = "";
	}
	clear() {
		this.grid = Array.from({ length: this.rows }, () =>
			Array(this.cols).fill(" "),
		);
		this.r = 0;
		this.c = 0;
		this.last = " ";
		this.top = 0;
		this.bottom = this.rows - 1;
	}
	blank() {
		return Array(this.cols).fill(" ");
	}
	scroll(n = 1, from = this.top) {
		for (let i = 0; i < n; i++) {
			this.grid.splice(from, 1);
			this.grid.splice(this.bottom, 0, this.blank());
		}
	}
	down(n = 1, from = this.top) {
		for (let i = 0; i < n; i++) {
			this.grid.splice(this.bottom, 1);
			this.grid.splice(from, 0, this.blank());
		}
	}
	put(ch) {
		if (this.c >= this.cols) {
			this.c = 0;
			this.lf();
		}
		this.grid[this.r][this.c++] = ch;
		this.last = ch;
	}
	lf() {
		if (this.r === this.bottom) this.scroll();
		else if (this.r < this.rows - 1) this.r++;
	}
	csi(params, final, priv) {
		const n = params.map((p) => (p === "" ? NaN : Number(p)));
		const a = (i, d = 1) => (Number.isNaN(n[i]) || n[i] === void 0 ? d : n[i]);
		const row = this.grid[this.r];
		if (priv && final !== "J" && final !== "K") {
			if ((final === "h" || final === "l") && params.includes("1049"))
				this.clear();
			return;
		}
		switch (final) {
			case "H":
			case "f":
				this.r = Math.min(this.rows - 1, a(0) - 1);
				this.c = Math.min(this.cols - 1, a(1) - 1);
				break;
			case "A":
				this.r = Math.max(0, this.r - a(0));
				break;
			case "B":
				this.r = Math.min(this.rows - 1, this.r + a(0));
				break;
			case "C":
				this.c = Math.min(this.cols - 1, this.c + a(0));
				break;
			case "D":
				this.c = Math.max(0, this.c - a(0));
				break;
			case "G":
				this.c = Math.min(this.cols - 1, a(0) - 1);
				break;
			case "d":
				this.r = Math.min(this.rows - 1, a(0) - 1);
				break;
			case "J": {
				const m = a(0, 0);
				if (m === 2 || m === 3)
					this.grid.forEach((l) => l.fill(" "));
				else if (m === 0) {
					row.fill(" ", this.c);
					for (let i = this.r + 1; i < this.rows; i++) this.grid[i].fill(" ");
				} else {
					row.fill(" ", 0, this.c + 1);
					for (let i = 0; i < this.r; i++) this.grid[i].fill(" ");
				}
				break;
			}
			case "K": {
				const m = a(0, 0);
				if (m === 0) row.fill(" ", this.c);
				else if (m === 1) row.fill(" ", 0, this.c + 1);
				else row.fill(" ");
				break;
			}
			case "X":
				row.fill(" ", this.c, Math.min(this.cols, this.c + a(0)));
				break;
			case "b":
				for (let i = 0; i < a(0); i++) this.put(this.last);
				break;
			case "L":
				if (this.r >= this.top && this.r <= this.bottom) this.down(a(0), this.r);
				break;
			case "M":
				if (this.r >= this.top && this.r <= this.bottom) this.scroll(a(0), this.r);
				break;
			case "r":
				this.top = a(0) - 1;
				this.bottom = Math.min(this.rows - 1, a(1, this.rows) - 1);
				this.r = 0;
				this.c = 0;
				break;
			case "T":
				this.down(a(0));
				break;
			case "P":
				row.splice(this.c, a(0));
				while (row.length < this.cols) row.push(" ");
				break;
			case "@":
				row.splice(this.c, 0, ...Array(a(0)).fill(" "));
				row.length = this.cols;
				break;
			case "S":
				this.scroll(a(0));
				break;
		}
	}
	write(data) {
		const s = this.pending + data;
		this.pending = "";
		let i = 0;
		while (i < s.length) {
			const ch = s[i];
			if (ch === "\x1b") {
				const rest = s.slice(i);
				const csi = /^\x1b\[([<>=?]?)([0-9;:]*)([ -/]*)([@-~])/.exec(rest);
				if (csi) {
					this.csi(csi[2].split(";"), csi[4], csi[1]);
					i += csi[0].length;
					continue;
				}
				const osc = /^\x1b\][^\x07\x1b]*(\x07|\x1b\\)/.exec(rest);
				if (osc) {
					i += osc[0].length;
					continue;
				}
				if (rest.length < 2 || /^\x1b(\[[<>=?]?[0-9;:]*[ -/]*|\][^\x07\x1b]*)$/.test(rest)) {
					this.pending = rest;
					return;
				}
				const two = rest[1];
				if (two === "M") {
					if (this.r === this.top) this.down();
					else if (this.r > 0) this.r--;
				}
				i += two === "(" || two === ")" ? 3 : 2;
				continue;
			}
			if (ch === "\r") this.c = 0;
			else if (ch === "\n") this.lf();
			else if (ch === "\b") this.c = Math.max(0, this.c - 1);
			else if (ch === "\t") this.c = Math.min(this.cols - 1, (this.c + 8) & ~7);
			else if (ch >= " ") this.put(ch);
			i++;
		}
	}
	text() {
		return this.grid.map((l) => l.join("").trimEnd()).join("\n");
	}
}

export async function scopesJourney({ t, dev, native, env, origin, cdpPort, until }) {
	const call = async (path, body) => {
		const r = await fetch(dev.url + path, {
			method: "POST",
			headers: { "x-slicc-key": dev.key, "x-fixture-thread": "a" },
			body: JSON.stringify(body),
			signal: AbortSignal.timeout(20000),
		});
		assert.equal(r.status, 200);
		return r.json();
	};
	const cli = (...args) => call("/cone", args);
	const open = async (rows, cols, extra = [], slow = false) => {
		const info = await call("/listen", { thread: "a", rotate: false });
		const owner = spawn(
			"python3",
			[
				"-c",
				"import os,pty,sys;sys.exit(os.waitstatus_to_exitcode(pty.spawn([sys.executable,'-c',*sys.argv[1:]])))",
				`import fcntl,termios,struct,os,sys;fcntl.ioctl(1,termios.TIOCSWINSZ,struct.pack('HHHH',${rows},${cols},0,0));os.execv(sys.argv[1],sys.argv[1:])`,
				native,
				"lease",
				"listen",
				"--endpoint",
				dev.url + "/waiting/a",
				"--thread",
				"a",
				...extra,
			],
			{ env: { ...env, TERM: "xterm-256color", NO_COLOR: "1", SLICC_DISCOVERY: "isolated" }, stdio: ["pipe", "pipe", "pipe"] },
		);
		t.after(() => owner.kill());
		const c = { owner, raw: "", exit: new Promise((resolve) => owner.once("exit", resolve)) };
		const screen = new Screen(rows, cols);
		owner.stdout.setEncoding("utf8");
		owner.stdout.on("data", (d) => {
			c.raw += d;
			screen.write(d);
		});
		owner.stderr.on("data", (d) => (c.raw += d));
		c.text = () => screen.text();
		c.see = (re) =>
			until(() => {
				const m = re.exec(screen.text());
				if (m) return m;
				if (owner.exitCode !== null)
					throw Error("console exited: " + screen.text() + c.raw.slice(-400));
			}, "console never showed " + re + "\n" + screen.text());
		c.press = async (...keys) => {
			for (const k of keys) {
				owner.stdin.write(k);
				await new Promise((r) => setTimeout(r, 80));
			}
		};
		if (!extra.includes("--browser")) {
			await c.see(/YOUR TURN\] Choose the browser the agent will use/);
			await c.see(/No running browser was found/);
			await c.press("m", "http://127.0.0.1:" + cdpPort, "\r");
		}
		await c.see(/YOUR AGENT\] Link this terminal to your agent/);
		const [, pin] = await c.see(/^ {4}([a-f0-9]{64})$/m);
		if (slow) {
			await c.see(/Not linked yet\./);
			assert.equal(owner.exitCode, null, "the console gave up before the inbox linked it");
			await c.press("c");
			await new Promise((r) => setTimeout(r, 300));
			assert.equal(owner.exitCode, null, "a stray key ended the link wait");
		}
		assert.equal(await call("/listener-pin", pin), true);
		await c.see(/YOUR TURN\] Is this the thread you linked\?/);
		const [, fp] = await c.see(/^ {4}([\w-]{43})$/m);
		assert.equal(fp, info.fingerprint);
		await c.press("o");
		await until(
			async () => (await call("/listener-state", {})).waiting,
			"console listener did not become trusted",
		);
		await c.see(/WAITING\] . Waiting for the agent to ask for access/);
		return c;
	};
	const first = await open(50, 120, [], true);
	const { see, press, exit } = first;
	const started = await cli(
		"start",
		"--allow",
		origin,
		"--scope",
		"interact",
		"eval",
		"--can",
		"storage",
		"--for",
		"2m",
	);
	assert.equal(started.status, 0, started.stderr);
	const h = /^Lease: ([\w-]+)/m.exec(started.stdout)[1];
	const act = (...args) => cli("exec", "playwright-cli", "--lease", h, ...args);
	await see(/YOUR TURN\] The agent asks for browser access/);
	await see(/For 2 min in http:\/\/127\.0\.0\.1:\d+/);
	await see(/storage\s+read cookies and site storage/);
	assert.match((await act("snapshot")).stderr, /E_PENDING/);
	await press("j", "j", "j", "j", " ", "a");
	await until(
		async () => JSON.parse((await cli("status")).stdout).active,
		"console approval did not reach the requester",
	);
	let status = JSON.parse((await cli("status")).stdout);
	assert.deepEqual(status.can, ["read", "interact", "eval"]);
	assert.deepEqual(status.allow, [{ kind: "origin", url: origin }]);
	await see(/ACTIVE\] The agent can use the browser/);
	assert.equal((await act("goto", origin + "/form")).status, 0);
	const snap = await act("snapshot");
	assert.equal(snap.status, 0, snap.stderr);
	const field = /- textbox "Name" \[(e\d+)\]/.exec(snap.stdout)?.[1];
	const button = /- button "Greet" \[(e\d+)\]/.exec(snap.stdout)?.[1];
	assert.ok(field && button, snap.stdout);
	assert.equal((await act("fill", field, "Ada")).status, 0);
	const clicked = await act("click", button);
	assert.equal(clicked.status, 0, clicked.stderr);
	const later = (await act("snapshot")).stdout;
	assert.match(later, /Hello Ada/);
	const box = /- checkbox "Notify" \[(e\d+)\]/.exec(later)?.[1];
	const shadow = /- button "Shadow" \[(e\d+)\]/.exec(later)?.[1];
	assert.ok(box && shadow, later);
	assert.match(later, /^# Other page$/m);
	assert.match(later, /- link "Other page" \[e\d+\] \/other/);
	assert.match((await act("check", button)).stderr, /E_NOT_ACTIONABLE/);
	assert.match((await act("uncheck", field)).stderr, /E_NOT_ACTIONABLE/);
	const checked = await act("check", box);
	assert.equal(checked.status, 0, checked.stderr);
	assert.match((await act("snapshot")).stdout, /- checkbox "Notify" \[e\d+\] checked/);
	const inner = /- textbox "Inner" \[(e\d+)\]/.exec(later)?.[1];
	assert.ok(inner, later);
	const deep = await act("fill", inner, "deep");
	assert.equal(deep.status, 0, deep.stderr);
	assert.match((await act("snapshot")).stdout, /- textbox "Inner" \[e\d+\] value="deep"/);
	const pressed = await act("click", shadow);
	assert.equal(pressed.status, 0, pressed.stderr);
	assert.match((await act("snapshot")).stdout, /Shadow clicked/);
	const wrapper = /- button "Wrapper" \[(e\d+)\]/.exec(later)?.[1];
	assert.ok(wrapper, later);
	for (const op of ["click", "dblclick", "hover"])
		assert.match((await act(op, wrapper)).stderr, /E_SCOPE/, op);
	const inside = await act("eval", "() => document.body.dataset.inside ?? null");
	assert.equal(inside.stdout, "null\n", inside.stderr);
	const framed = await act("eval", "() => { document.querySelector('iframe').contentDocument.getElementById('f').focus(); return document.activeElement.localName }");
	assert.equal(framed.stdout, JSON.stringify("iframe") + "\n", framed.stderr);
	assert.match((await act("type", "typed into the frame")).stderr, /E_SCOPE/);
	assert.match((await act("press", "x")).stderr, /E_SCOPE/);
	const frameValue = await act("eval", "() => document.querySelector('iframe').contentDocument.getElementById('f').value");
	assert.equal(frameValue.stdout, JSON.stringify("") + "\n");
	const refocused = await act("fill", field, "Ada");
	assert.equal(refocused.status, 0, refocused.stderr);
	const evaluated = await act("eval", "() => document.title + ':' + localStorage.getItem('k')");
	assert.equal(evaluated.status, 0, evaluated.stderr);
	assert.equal(evaluated.stdout, JSON.stringify("Lease form:v1") + "\n");
	const thrown = await act("eval", "() => { throw new Error('boom') }");
	assert.equal(thrown.status, 1);
	assert.match(thrown.stderr, /boom/);
	assert.match((await act("cookie-list")).stderr, /E_SCOPE/);
	assert.match((await act("localstorage-list")).stderr, /E_SCOPE/);
	assert.match((await act("click", "e999")).stderr, /E_STALE/);
	assert.match(
		(await act("goto", "https://other.example.test/x")).stderr,
		/E_SCOPE/,
	);
	const sent = async (op, name, ...rest) => {
		assert.equal((await act("goto", origin + "/form")).status, 0);
		const page = (await act("snapshot")).stdout;
		const ref = new RegExp('- \\w+ "' + name + '" \\[(e\\d+)\\]').exec(page)?.[1];
		assert.ok(ref, page);
		return act(op, ref, ...rest);
	};
	for (const [name, q] of [["Query", "lease"], ["Go", "go"]]) {
		const typed = await sent("fill", name, q);
		assert.equal(typed.status, 0, typed.stderr);
		const submitted = await act("press", "Enter");
		assert.equal(submitted.status, 0, name + " " + submitted.stderr);
		assert.match((await act("snapshot")).stdout, new RegExp("# Sent " + q), name);
	}
	for (const [op, name, q, ...rest] of [["click", "Down", "down"], ["dblclick", "Down", "down"], ["click", "Leave", "hover"], ["fill", "Wipe", "wipe", ""]]) {
		const r = await sent(op, name, ...rest);
		assert.equal(r.status, 0, op + " " + r.stderr);
		assert.match((await act("snapshot")).stdout, new RegExp("# Sent " + q), op);
	}
	const twice = await sent("dblclick", "Twice");
	assert.equal(twice.status, 0, twice.stderr);
	assert.match((await act("snapshot")).stdout, /- button "Pressed once"/);
	const hovered = await sent("click", "Hovered");
	assert.equal(hovered.status, 0, hovered.stderr);
	assert.match((await act("snapshot")).stdout, /- button "Clicked"/);
	assert.equal((await act("goto", origin + "/form")).status, 0);
	const asked = await cli("expand", h, "--scopes", "storage");
	assert.equal(asked.status, 0, asked.stderr);
	assert.match(asked.stdout, /waiting for the owner/);
	await see(/YOUR TURN\] The agent asks for more access/);
	await see(/▶ storage: read cookies and site storage/);
	await see(/expand\s+storage\s+asked/);
	await press("y");
	await until(
		async () => JSON.parse((await cli("status")).stdout).can?.includes("storage"),
		"approved ask did not reach the requester",
	);
	assert.match((await act("localstorage-get", "k")).stdout, /"v1"/);
	const long = "preference.workspace.layout.sidebar";
	const one = await act("localstorage-get", long);
	assert.equal(one.status, 0, one.stderr);
	assert.equal(JSON.parse(one.stdout)[long].length, 5000);
	await see(/storage\s+local preference\.workspace\.layout\.sidebar\s+ok/);
	const all = await act("localstorage-list");
	assert.equal(all.status, 0, all.stderr);
	const listed = JSON.parse(all.stdout);
	assert.equal(listed[long].length, 5000);
	assert.equal(Object.getOwnPropertyDescriptor(listed, "__proto__")?.value, "own");
	assert.equal(listed.sep, "left\u2028right\u0085end");
	const sep = await act("localstorage-get", "sep");
	assert.equal(JSON.parse(sep.stdout).sep, "left\u2028right\u0085end", sep.stdout);
	assert.equal((await act("goto", origin + "/same")).status, 0);
	const state = async () => (await act("eval", "() => history.state?.n ?? null")).stdout;
	await until(async () => (await state()) === "1\n", "same-URL history entry never appeared");
	const back = await act("go-back");
	assert.equal(back.status, 0, back.stderr);
	assert.equal(await state(), "null\n");
	const forward = await act("go-forward");
	assert.equal(forward.status, 0, forward.stderr);
	assert.equal(await state(), "1\n");
	const pushed = await act("eval", "() => { history.pushState({ n: 2 }, '', location.href); return 1 }");
	assert.equal(pushed.status, 0, pushed.stderr);
	assert.equal(pushed.stdout, "1\n");
	assert.equal(await state(), "2\n");
	const push = /- button "Push" \[(e\d+)\]/.exec((await act("snapshot")).stdout)?.[1];
	assert.ok(push);
	const clickPushed = await act("click", push);
	assert.equal(clickPushed.status, 0, clickPushed.stderr);
	assert.equal(await state(), "3\n");
	assert.equal((await act("goto", origin + "/other")).status, 0);
	const other = (await act("snapshot")).stdout;
	const del = /- button "Delete" \[(e\d+)\]/.exec(other)?.[1];
	assert.ok(del && ![field, button, box, shadow].includes(del), other);
	assert.match((await act("click", button)).stderr, /E_STALE/);
	await see(/click\s+e\d+\s+E_STALE/);
	assert.equal((await act("goto", origin + "/form")).status, 0);
	const cookies = JSON.parse((await act("cookie-list")).stdout);
	assert.ok(cookies.some((c) => c.name === "fixture" && c.value === "private" && c.httpOnly));
	const hostile = "sid\x1b]52;c;aGk=\x07\x1b[2J";
	const named = await act("cookie-get", hostile);
	assert.equal(named.status, 0, named.stderr);
	await see(/cookies\s+sid\\x1b\]52;c;aGk=\\a\\x1b\[2J\s+ok/);
	assert.ok(!first.raw.includes("\x1b]52;c;aGk="), "the console wrote the requester's escape sequence to the terminal");
	const before = Date.parse(JSON.parse((await cli("status")).stdout).expires);
	await press("e");
	await until(
		async () =>
			Date.parse(JSON.parse((await cli("status")).stdout).expires) >= before + 290000,
		"extension did not reach the requester",
	);
	await see(/Extended to/);
	const slow = act("eval", "() => new Promise((r) => setTimeout(() => r(document.title), 3000))");
	await new Promise((r) => setTimeout(r, 1000));
	await press("s");
	await see(/YOUR TURN\] Change what the agent may do/);
	await press("j", "j", "j", " ", "\x1b");
	await until(
		async () => !JSON.parse((await cli("status")).stdout).can.includes("eval"),
		"revoked eval scope did not reach the requester",
	);
	const withheld = await slow;
	assert.notEqual(withheld.status, 0);
	assert.equal(withheld.stdout, "");
	assert.match(withheld.stderr, /E_SCOPE/);
	await see(/eval\s+\(\) => new Promise.*E_SCOPE/);
	assert.match((await act("eval", "1")).stderr, /E_SCOPE/);
	await see(/WHAT THE AGENT RAN\s+\d+ so far/);
	await see(/ACTIVE\] The agent can use the browser/);
	await press("r", "r");
	await until(
		async () => !JSON.parse((await cli("status")).stdout).active,
		"console revoke did not end the lease",
	);
	assert.match((await act("snapshot")).stderr, /E_REVOKED/);
	await see(/Waiting for the agent to ask for access/);
	await see(/EARLIER THIS SESSION/);
	await press("q", "q");
	assert.equal(await exit, 0);
	assert.match(first.raw, /browser lease ended/);
	assert.match(first.raw, /You quit\. The agent has no browser access\./);
	const small = await open(24, 80, ["--browser", "http://127.0.0.1:" + cdpPort]);
	const sites = ["--allow", origin];
	for (let i = 1; i < 8; i++) sites.push("--allow", origin + "/r/" + i);
	const wide = await cli("start", ...sites, "--scope", "interact,eval,storage", "--for", "2m");
	assert.equal(wide.status, 0, wide.stderr);
	await small.see(/more lines below/);
	await small.see(/a approve/);
	assert.doesNotMatch(small.text(), /storage\s+read cookies/);
	await small.press("a");
	await small.see(/Some of the request is still below/);
	assert.equal(JSON.parse((await cli("status")).stdout).active, false);
	await small.press(..."jjjjjjjjjjj");
	await small.see(/storage\s+read cookies/);
	await small.press("a");
	await until(
		async () => JSON.parse((await cli("status")).stdout).active,
		"scrolled review did not approve",
	);
	assert.deepEqual(JSON.parse((await cli("status")).stdout).can, ["read", "interact", "eval", "storage"]);
	await small.see(/ACTIVE\] The agent can use the browser/);
	for (let i = 0; i < 12; i++) await cli("exec", "playwright-cli", "--lease", /^Lease: ([\w-]+)/m.exec(wide.stdout)[1], "snapshot");
	await small.see(/WHAT THE AGENT RAN\s+1\d so far/);
	await small.press("?");
	await small.see(/DETAILS/);
	await small.see(/holder\s+jkt:[\w-]{43}/);
	await small.see(/lease\s+[\w-]{24}/);
	await small.press("?");
	await small.see(/WHAT THE AGENT RAN/);
	await small.press("q", "q");
	assert.equal(await small.exit, 0, small.raw.slice(-400));
	assert.doesNotMatch(small.raw, /slicc lease: /);
}
