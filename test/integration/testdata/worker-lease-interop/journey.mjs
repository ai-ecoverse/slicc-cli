import { waitingJourney } from "./waiting.mjs";
import { headlessJourney } from "./headless.mjs";
import { scopesJourney } from "./scopes.mjs";
import assert from "node:assert/strict";
import { spawn, execFileSync } from "node:child_process";
import { createHash, X509Certificate } from "node:crypto";
import { mkdtemp, readFile, writeFile, copyFile, rm } from "node:fs/promises";
import { createServer } from "node:https";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";
import { fileURLToPath } from "node:url";
import { unstable_dev } from "wrangler";

const {
	SLICC_LEASE_NATIVE: native,
	SLICC_LEASE_WASI_DIR: pkg,
	CHROME_PATH: chrome,
} = process.env;
const modules = fileURLToPath(
	new URL("../../../../node_modules/", import.meta.url),
);
async function until(f, label) {
	const deadline = Date.now() + 20000;
	for (;;) {
		const v = await f();
		if (v) return v;
		if (Date.now() > deadline) throw Error(label);
		await new Promise((r) => setTimeout(r, 50));
	}
}
function watch(child) {
	let s = "";
	for (const stream of [child.stdout, child.stderr])
		stream.on("data", (b) => {
			s += b;
			if (s.length > 65536) s = s.slice(-65536);
		});
	return (re) =>
		until(
			() => {
				const match = re.exec(s);
				if (match) return match;
				if (child.exitCode !== null)
					throw Error("process exited: " + s.slice(-1200));
			},
			"did not see " + re + "; " + s.slice(-600),
		);
}
test("workerd WASI requester and native terminal: signed-in scope, denial and revoke (no Seven or helper)", {
	timeout: 240000,
}, async (t) => {
	assert.ok(
		native && pkg && chrome,
		"set SLICC_LEASE_NATIVE, SLICC_LEASE_WASI_DIR and CHROME_PATH",
	);
	const dir = await mkdtemp(join(tmpdir(), "sl-worker-"));
	t.after(() => rm(dir, { recursive: true, force: true }));
	execFileSync(
		"openssl",
		[
			"req",
			"-x509",
			"-newkey",
			"rsa:2048",
			"-nodes",
			"-days",
			"1",
			"-subj",
			"/CN=billing.example.test",
			"-keyout",
			join(dir, "key"),
			"-out",
			join(dir, "cert"),
		],
		{ stdio: "ignore" },
	);
	const key = await readFile(join(dir, "key")),
		cert = await readFile(join(dir, "cert"));
	const pin = createHash("sha256")
		.update(
			new X509Certificate(cert).publicKey.export({
				format: "der",
				type: "spki",
			}),
		)
		.digest("base64");
	let offsite = 0,
		signedIn = false;
	const site = createServer({ key, cert }, (req, res) => {
		if (req.headers.host.startsWith("other.")) offsite++;
		res.setHeader("Content-Type", "text/html");
		if (req.url === "/form") {
			res.end(
				"<html><head><title>Lease form</title></head><body><h1>Form</h1><label>Name <input id=n></label> <button onclick=\"document.getElementById('out').textContent='Hello '+document.getElementById('n').value\">Greet</button><p id=out></p><form action=/sent><input name=q aria-label=Query></form><input aria-label=Go onkeydown=\"if(event.key==='Enter')location='/sent?q='+this.value\"><button onmousedown=\"location='/sent?q=down'\">Down</button><button onmousedown=\"this.textContent=event.detail>1?'Pressed twice':'Pressed once';if(event.detail<2){history.replaceState(null,'',location.href);for(const t=Date.now();Date.now()-t<100;);}\">Twice</button><button onmouseover=\"history.replaceState(null,'',location.href);for(const t=Date.now();Date.now()-t<100;);\" onclick=\"this.textContent='Clicked'\">Hovered</button><button onmouseover=\"location='/sent?q=hover'\" onclick=\"this.textContent='Clicked'\">Leave</button><input aria-label=Wipe value=x onkeydown=\"if(event.key==='Delete')location='/sent?q=wipe'\"><label><input type=checkbox id=c> Notify</label><div id=h></div><h2><a href=/other>Other page</a></h2><iframe srcdoc='<input id=f>'></iframe><div id=wrap role=button aria-label=Wrapper style='position:relative;width:240px;height:80px'><iframe srcdoc='<button style=&quot;width:100%;height:100%&quot; onclick=&quot;parent.document.body.dataset.inside=1&quot; onmouseover=&quot;parent.document.body.dataset.inside=1&quot;>Inside</button>' style='position:absolute;inset:0;width:100%;height:100%;border:0'></iframe></div><script>localStorage.setItem('k','v1');localStorage.setItem('__proto__','own');localStorage.setItem('sep','left\\u2028right\\u0085end');localStorage.setItem('preference.workspace.layout.sidebar','x'.repeat(5000));document.getElementById('h').attachShadow({mode:'open'}).innerHTML='<input aria-label=Inner><button>Shadow</button>';document.getElementById('h').shadowRoot.querySelector('button').onclick=()=>{document.getElementById('out').textContent='Shadow clicked'}</script></body></html>",
			);
			return;
		}
		if (req.url === "/same") {
			res.end("<html><head><title>Same</title><script>history.pushState({ n: 1 }, '', location.href)</script></head><body><h1>Same</h1><button onclick=\"history.pushState({ n: 3 }, '', location.href)\">Push</button></body></html>");
			return;
		}
		if (req.url.startsWith("/sent?")) {
			res.end("<html><body><h1>Sent " + new URL(req.url, origin).searchParams.get("q") + "</h1></body></html>");
			return;
		}
		if (req.url === "/other") {
			res.end("<html><body><h1>Other</h1><button>Delete</button></body></html>");
			return;
		}
		if (req.url === "/signin") {
			res.setHeader("Set-Cookie", "fixture=private; HttpOnly; Secure; Path=/");
			signedIn = true;
		}
		res.end(
			"<html><body>" +
				(req.headers.cookie === "fixture=private"
					? "Synthetic invoice 1042"
					: "Signed out") +
				"</body></html>",
		);
	});
	await new Promise((r) => site.listen(0, "127.0.0.1", r));
	t.after(() => {
		site.closeAllConnections();
		site.close();
	});
	const port = site.address().port,
		origin = "https://billing.example.test:" + port;
	const browser = spawn(
		chrome,
		[
			"--headless",
			"--no-sandbox",
			"--no-first-run",
			"--disable-default-apps",
			"--disable-background-networking",
			"--no-proxy-server",
			"--remote-debugging-port=0",
			"--user-data-dir=" + join(dir, "profile"),
			"--ignore-certificate-errors-spki-list=" + pin,
			"--host-resolver-rules=MAP *.example.test 127.0.0.1",
			origin + "/signin",
		],
		{ stdio: ["ignore", "pipe", "pipe"] },
	);
	t.after(() => browser.kill());
	const [, cdpPort] = await watch(browser)(
		/DevTools listening on ws:\/\/127\.0\.0\.1:(\d+)/,
	);
	await until(() => signedIn, "synthetic sign-in");
	const cfg = JSON.parse(
		await readFile(new URL("./wrangler.json", import.meta.url)),
	);
	const tlsDir = join(modules, "@ai-ecoverse/wasm-tls-engine/dist");
	cfg.alias = {
		"@ai-ecoverse/slicc-kernel/cloudflare": join(
			modules,
			"@ai-ecoverse/slicc-kernel/dist/cloudflare.js",
		),
		"@ai-ecoverse/wasm-tls-engine": join(tlsDir, "slicc-tls-engine.mjs"),
		"@ai-ecoverse/wasm-tls-engine/slicc-tls-engine.wasm": join(
			tlsDir,
			"slicc-tls-engine.wasm",
		),
		"@ai-ecoverse/wasi-slicc/cloudflare/thread-requester.mjs": join(
			pkg,
			"cloudflare/thread-requester.mjs",
		),
		"@ai-ecoverse/wasi-slicc/cloudflare/browser-lease.mjs": join(
			pkg,
			"cloudflare/browser-lease.mjs",
		),
	};
	await copyFile(
		join(tlsDir, "slicc-tls-engine.wasm"),
		join(dir, "engine.wasm"),
	);
	const config = join(dir, "wrangler.json");
	await writeFile(config, JSON.stringify(cfg));
	await copyFile(
		new URL("./worker.js", import.meta.url),
		join(dir, "worker.js"),
	);
	const keyForFixture = crypto.randomUUID();
	const server = await unstable_dev(join(dir, "worker.js"), {
		config,
		local: true,
		ip: "127.0.0.1",
		port: 0,
		inspectorPort: 0,
		persist: false,
		logLevel: "error",
		vars: { KEY: keyForFixture },
		experimental: {
			disableExperimentalWarning: true,
			disableDevRegistry: true,
			watch: false,
		},
	});
	t.after(() => server.stop());
	const dev = { url: "http://127.0.0.1:" + server.port, key: keyForFixture };
	const post = async (path, body) => {
		const r = await fetch(dev.url + path, {
			method: "POST",
			headers: { "x-slicc-key": dev.key },
			body,
			signal: AbortSignal.timeout(12000),
		});
		assert.equal(r.status, 200);
		return r.json();
	};
	for (const file of ["bin/slicc.wasm", "host/slicc-host.mjs", "package.json"])
		await post("/put?f=" + file, await readFile(join(pkg, file)));
	const cli = (...args) => post("/cone", JSON.stringify(args));
	const start = await cli("start", "--allow", origin, "--for", "2m");
	assert.equal(start.status, 0, start.stderr);
	const handle = /Lease: ([\w-]+)/.exec(start.stdout)[1];
	const jkt = /--to (jkt:[\w-]{43})/.exec(start.stdout)[1];
	const act = (...args) =>
		cli("exec", "playwright-cli", "--lease", handle, ...args);
	assert.match((await act("snapshot")).stderr, /E_PENDING/);
	const env = {
		PATH: process.env.PATH,
		HOME: dir,
		TMPDIR: dir,
		XDG_CONFIG_HOME: join(dir, "cfg"),
		XDG_RUNTIME_DIR: dir,
		TERM: "dumb",
		SLICC_NO_UPDATE_CHECK: "1",
		SLICC_NO_TELEMETRY: "1",
	};
	function terminal(jkt) {
		const owner = spawn(
			"python3",
			[
				"-c",
				"import pty,sys;pty.spawn(sys.argv[1:])",
				native,
				"lease",
				"worker",
				"--endpoint",
				dev.url + "/owner",
				"--to",
				jkt,
				"--browser",
				"http://127.0.0.1:" + cdpPort,
			],
			{ env, stdio: ["pipe", "pipe", "pipe"] },
		);
		t.after(() => {
			owner.stdin.end();
			owner.kill();
		});
		return { owner, see: watch(owner) };
	}
	const { owner, see } = terminal(jkt);
	const [, broker] = await see(/slicc lease pair ([a-f0-9]{64})/);
	const pending = await post("/job", "{}");
	assert.equal(pending.jkt, jkt.slice(4));
	assert.equal(
		pending.command,
		"slicc lease worker --endpoint " + dev.url + "/owner --to " + jkt,
	);
	assert.ok(!("handle" in pending));
	assert.deepEqual(pending.scope, { kind: "origin", url: origin });
	assert.equal(pending.ttlSeconds, 120);
	const pair = async (jkt, pin) =>
		(await post("/pair", JSON.stringify({ jkt, pin }))).ok;
	assert.equal((await cli("pair", broker)).status, 3);
	assert.equal(await pair("different-holder", broker), false);
	assert.equal(await pair(pending.jkt, broker), true);
	assert.equal(await pair(pending.jkt, broker), false);
	assert.equal((await post("/job", "{}")).paired, true);
	await see(/Type CONNECT/);
	owner.stdin.write("CONNECT\n");
	const [, decision] = await see(/Type (APPROVE [\w-]{6}) to continue/);
	assert.match((await act("snapshot")).stderr, /E_PENDING/);
	owner.stdin.write(decision + "\n");
	const [, id] = await see(/slicc lease revoke ([\w-]{24})/);
	await until(
		async () => JSON.parse((await cli("status")).stdout).active,
		"DO did not receive the grant",
	);
	assert.equal(
		(
			await post(
				"/other",
				JSON.stringify([
					"exec",
					"playwright-cli",
					"--lease",
					handle,
					"snapshot",
				]),
			)
		).status,
		3,
	);
	const goto = await act("goto", origin + "/invoice");
	assert.equal(goto.status, 0, goto.stderr);
	const snap = await act("snapshot");
	assert.equal(snap.status, 0, snap.stderr);
	assert.match(snap.stdout, /Synthetic invoice 1042/);
	assert.ok((await post("/job", "{}")).expires > Date.now());
	for (const stage of ["request", "result", "throw", "timeout"]) {
		await post("/block", JSON.stringify(stage));
		const r = await act("snapshot");
		assert.equal(r.status, 3);
		assert.equal(r.stdout, "");
	}
	await post("/block", "null");
	assert.match(
		(await act("goto", "https://other.example.test:" + port + "/private"))
			.stderr,
		/E_SCOPE/,
	);
	assert.equal(offsite, 0);
	assert.deepEqual(await post("/events", "{}"), ["pending", "active"]);
	execFileSync(native, ["lease", "revoke", id], { env, stdio: "pipe" });
	await see(/Lease ended/);
	assert.match((await act("snapshot")).stderr, /E_REVOKED/);
	for (const mode of ["wrong broker", "wrong holder", "deny", "expire"]) {
		assert.equal((await cli("stop")).status, 0);
		const reused = await cli("start", "--allow", origin, "--for", "2m");
		assert.match(reused.stderr, /E_REVOKED/);
		assert.equal((await post("/events", "{}")).at(-1), "ended");
		await post("/enroll", "{}");
		const next = await cli(
			"start",
			"--allow",
			origin,
			"--for",
			mode === "expire" ? "4s" : "2m",
		);
		assert.equal(next.status, 0, next.stderr);
		const jkt = /--to (jkt:[\w-]{43})/.exec(next.stdout)[1];
		const h = /Lease: ([\w-]+)/.exec(next.stdout)[1];
		const { owner: p, see: screen } = terminal(
			mode === "wrong holder"
				? "jkt:" + Buffer.alloc(32, 3).toString("base64url")
				: jkt,
		);
		const [, pin] = await screen(/slicc lease pair ([a-f0-9]{64})/);
		assert.equal(
			await pair(jkt.slice(4), mode === "wrong broker" ? "0".repeat(64) : pin),
			true,
		);
		await screen(/Type CONNECT/);
		p.stdin.write("CONNECT\n");
		if (mode === "wrong broker") {
			await screen(/did not accept/);
		} else if (mode === "wrong holder") {
			await screen(/failed holder verification/);
		} else {
			const [, word] = await screen(/Type (APPROVE [\w-]{6}) to continue/);
			if (mode === "deny") {
				p.stdin.write("\n");
				await screen(/not approved/);
			} else {
				p.stdin.write(word + "\n");
				await screen(/slicc lease revoke/);
				await screen(/Lease ended/);
			}
		}
		const blocked = await cli(
			"exec",
			"playwright-cli",
			"--lease",
			h,
			"snapshot",
		);
		assert.notEqual(blocked.status, 0);
		assert.equal(blocked.stdout, "");
		if (mode === "expire") assert.match(blocked.stderr, /E_EXPIRED/);
	}
	await waitingJourney({
		t,
		dev,
		native,
		env,
		origin,
		cdpPort,
		watch,
		until,
		pkg,
	});
	await headlessJourney({ t, dev, native, env, origin, cdpPort, watch, until });
	await scopesJourney({ t, dev, native, env, origin, cdpPort, until });
});
