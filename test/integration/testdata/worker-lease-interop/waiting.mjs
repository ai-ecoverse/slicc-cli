import assert from "node:assert/strict";
import { spawn, execFileSync } from "node:child_process";
import { readFile } from "node:fs/promises";
import { join } from "node:path";

export async function waitingJourney({
	t,
	dev,
	native,
	env,
	origin,
	cdpPort,
	watch,
	until,
	pkg,
}) {
	const req = async (thread, path, body) => {
		const r = await fetch(dev.url + path, {
			method: "POST",
			headers: { "x-slicc-key": dev.key, "x-fixture-thread": thread },
			body,
			signal: AbortSignal.timeout(10000),
		});
		assert.equal(r.status, 200, await (r.ok ? Promise.resolve("") : r.text()));
		return r.json();
	};
	const call = (thread, path, body) => req(thread, path, JSON.stringify(body));
	const cli = (thread, ...args) => call(thread, "/cone", args);
	const list = () =>
		execFileSync(native, ["lease", "trust", "list"], { env, encoding: "utf8" });
	async function open(thread, choice, rotate = false, pickBrowser = false) {
		const info = await call(thread, "/listen", { thread, rotate });
		assert.equal(info.waiting, false);
		const owner = spawn(
			"python3",
			[
				"-c",
				"import os,pty,sys;sys.exit(os.waitstatus_to_exitcode(pty.spawn([sys.executable,'-c',*sys.argv[1:]])))",
				"import fcntl,termios,struct,os,sys;fcntl.ioctl(1,termios.TIOCSWINSZ,struct.pack('HHHH',32,100,0,0));os.execv(sys.argv[1],sys.argv[1:])",
				native,
				"lease",
				"listen",
				"--endpoint",
				dev.url + "/waiting/" + thread,
				"--thread",
				thread,
				"--label",
				"Local " + thread,
				...(pickBrowser ? [] : ["--browser", "http://127.0.0.1:" + cdpPort]),
			],
			{ env, stdio: ["pipe", "pipe", "pipe"] },
		);
		t.after(() => {
			owner.stdin.end();
			owner.kill();
		});
		const exit = new Promise((resolve) => owner.once("exit", resolve));
		const see = watch(owner),
			[, pin] = await see(/Broker fingerprint: ([a-f0-9]{64})/);
		if (choice === "REMEMBER") {
			await see(/Type CONNECT/);
			owner.stdin.write("CONNECT\n");
			await see(/The inbox hasn't linked this terminal yet/);
			assert.equal(owner.exitCode, null, "an early CONNECT ended the listener");
			await see(/linked this terminal yet[\s\S]*Type CONNECT/);
		}
		assert.equal(await call(thread, "/listener-pin", pin), true);
		await see(/Type CONNECT/);
		owner.stdin.write("CONNECT\n");
		if (choice === "changed") {
			await see(/fingerprint CHANGED/);
			return info;
		}
		if (choice === "known") await see(/Remembered requester:/);
		else {
			const [, fp] = await see(/Ed25519 fingerprint \(JKT\): ([\w-]{43})/);
			assert.equal(fp, info.fingerprint);
			await see(/Type ONCE or REMEMBER/);
			if (choice === "REMEMBER")
				await new Promise((resolve) => setTimeout(resolve, 21000));
			owner.stdin.write(choice + "\n");
		}
		await until(
			async () => (await call(thread, "/listener-state", {})).waiting,
			"listener did not become trusted",
		);
		return { owner, see, info, exit };
	}
	const a = await open("a", "REMEMBER");
	assert.ok(list().includes(a.info.fingerprint));
	assert.throws(
		() =>
			execFileSync(native, ["lease", "trust", "forget", dev.url, "a"], {
				env,
				stdio: "pipe",
			}),
		/Command failed/,
	);
	assert.deepEqual(JSON.parse((await cli("a", "status")).stdout), {
		job: "none",
	});
	const start = async (thread, ttl) => {
		const r = await cli(thread, "start", "--allow", origin, "--for", ttl);
		assert.equal(r.status, 0, r.stderr);
		assert.doesNotMatch(r.stdout, /slicc lease worker/);
		return /^Lease: ([\w-]+)/m.exec(r.stdout)[1];
	};
	const action = (thread, h, ...op) =>
		cli(thread, "exec", "playwright-cli", "--lease", h, ...op);
	let h = await start("a", "10m");
	const [, word] = await a.see(/Type (APPROVE [\w-]{6}) to continue/);
	assert.match((await action("a", h, "snapshot")).stderr, /E_PENDING/);
	a.owner.stdin.write(word + "\n");
	const [, id] = await a.see(/slicc lease revoke ([\w-]{24})/);
	await until(
		async () => JSON.parse((await cli("a", "status")).stdout).active,
		"first request not active",
	);
	assert.equal((await action("a", h, "goto", origin + "/invoice")).status, 0);
	assert.match(
		(await action("a", h, "snapshot")).stdout,
		/Synthetic invoice 1042/,
	);
	for (const name of ["bin/slicc.wasm", "host/slicc-host.mjs", "package.json"])
		await req("b", "/put?f=" + name, await readFile(join(pkg, name)));
	const b = await open("b", "ONCE", false, true);
	assert.notEqual(b.info.fingerprint, a.info.fingerprint);
	assert.ok(!list().includes(b.info.fingerprint));
	assert.match((await action("b", h, "snapshot")).stderr, /E_REVOKED/);
	const beforeOpen = await start("b", "10m");
	await b.see(/Local browser address/);
	assert.equal((await cli("b", "stop")).status, 0);
	b.owner.stdin.write("\x1b[200~http://127.0.0.1:" + cdpPort + "\x1b[201~\r");
	await b.see(/Request no longer pending/);
	await until(
		async () => (await call("b", "/listener-state", {})).waiting,
		"pre-connect withdrawal retired the listener",
	);
	assert.match((await action("b", beforeOpen, "snapshot")).stderr, /E_REVOKED/);
	const bh = await start("b", "10m");
	const [, withdrawn] = await b.see(/Type (APPROVE [\w-]{6}) to continue/);
	assert.match((await action("b", bh, "snapshot")).stderr, /E_PENDING/);
	assert.equal((await cli("b", "stop")).status, 0);
	await until(
		async () => (await call("b", "/listener-state", {})).waiting,
		"withdrawn job left its reader running",
	);
	await start("b", "1m");
	await b.see(
		new RegExp(
			"Type APPROVE (?!" + withdrawn.slice(8) + ")[\\w-]{6} to continue",
		),
	);
	b.owner.stdin.write("\n");
	await until(
		async () => (await call("b", "/listener-state", {})).waiting,
		"new decision was consumed by withdrawn prompt",
	);
	assert.match(
		(await action("a", h, "snapshot")).stdout,
		/Synthetic invoice 1042/,
	);
	execFileSync(native, ["lease", "revoke", id], { env });
	await until(
		async () => (await call("a", "/listener-state", {})).waiting,
		"listener did not survive revoke",
	);
	assert.match((await action("a", h, "snapshot")).stderr, /E_REVOKED/);
	h = await start("a", "1m");
	const [, second] = await a.see(
		new RegExp("Type (APPROVE (?!" + word.slice(8) + ")[\\w-]{6}) to continue"),
	);
	assert.notEqual(second, word);
	assert.match((await action("a", h, "snapshot")).stderr, /E_PENDING/);
	a.owner.stdin.write("\n");
	await a.see(/Request not approved/);
	const next = await open("a", "known");
	assert.equal(next.info.fingerprint, a.info.fingerprint);
	assert.equal(
		await a.exit,
		1,
		"lost notice channel must not exit successfully",
	);
	const afterRestart = await start("a", "10m");
	await next.see(/Type APPROVE/);
	assert.match(
		(await action("a", afterRestart, "snapshot")).stderr,
		/E_PENDING/,
	);
	next.owner.stdin.write("\n");
	await next.see(/Request not approved/);
	const replacement = await open("a", "changed", true);
	assert.notEqual(replacement.fingerprint, a.info.fingerprint);
	assert.ok(list().includes(a.info.fingerprint));
	assert.ok(!list().includes(replacement.fingerprint));
	execFileSync(native, ["lease", "trust", "forget", dev.url, "a"], { env });
	assert.equal(list(), "");
}
