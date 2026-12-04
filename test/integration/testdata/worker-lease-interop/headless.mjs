import assert from "node:assert/strict";
import { spawn, spawnSync, execFileSync } from "node:child_process";

export async function headlessJourney({
	t,
	dev,
	native,
	env,
	origin,
	cdpPort,
	watch,
	until,
}) {
	const ttl = "2m";
	const call = async (path, body) => {
		const res = await fetch(dev.url + path, {
			method: "POST",
			headers: { "x-slicc-key": dev.key, "x-fixture-thread": "a" },
			body: JSON.stringify(body),
			signal: AbortSignal.timeout(10000),
		});
		assert.equal(res.status, 200);
		return res.json();
	};
	const cli = (...args) => call("/cone", args);
	const shell = (args) => {
		const p = spawn(
			"python3",
			[
				"-c",
				"import os,pty,sys;sys.exit(os.waitstatus_to_exitcode(pty.spawn([sys.executable,'-c',*sys.argv[1:]])))",
				"import fcntl,termios,struct,os,sys;fcntl.ioctl(1,termios.TIOCSWINSZ,struct.pack('HHHH',32,100,0,0));os.execv(sys.argv[1],sys.argv[1:])",
				native,
				...args,
			],
			{ env, stdio: ["pipe", "pipe", "pipe"] },
		);
		t.after(() => p.kill());
		const exit = new Promise((resolve, reject) => {
			p.once("exit", resolve);
			p.once("error", reject);
		});
		return {
			see: watch(p),
			type: (s) => p.stdin.write(s + "\n"),
			keys: (s) => p.stdin.write(s),
			exit,
		};
	};
	const review = (id) =>
		shell(["lease", "review", "--pending", ...(id ? [id] : [])]);
	const info = await call("/listen", { thread: "a", rotate: false });
	const p = spawn(
		native,
		[
			"lease",
			"listen",
			"--headless",
			"--no-notify",
			"--endpoint",
			dev.url + "/waiting/a",
			"--thread",
			"a",
		],
		{ env, stdio: ["ignore", "pipe", "pipe"] },
	);
	t.after(() => p.kill());
	const see = watch(p);
	const ticket = (kind, ...previous) =>
		see(
			new RegExp(
				"Local " +
					kind +
					" review pending. Run: slicc lease review --pending ((?!" +
					(previous.join("|") || "never-match") +
					")[\\w-]{24})",
			),
		).then((m) => m[1]);
	const connectTicket = await ticket("connect");
	const refused = spawnSync(
		native,
		["lease", "review", "--pending", connectTicket],
		{
			env,
			input: "CONNECT\nREMEMBER\nAPPROVE\n",
			encoding: "utf8",
			timeout: 4000,
		},
	);
	assert.notEqual(refused.status, 0);
	assert.match(refused.stderr, /requires a local operator terminal/);
	const connect = review();
	const [, pin] = await connect.see(/inbox for this thread:\s+([a-f0-9]{64})/);
	assert.equal(await call("/listener-pin", pin), true);
	await connect.see(/Type CONNECT/);
	connect.type("CONNECT");
	assert.equal(await connect.exit, 0);
	const trustTicket = await ticket("trust");
	const trust = review(trustTicket);
	const [, fp] = await trust.see(/Thread fingerprint \(JKT\): ([\w-]{43})/);
	assert.equal(fp, info.fingerprint);
	await trust.see(/Type ONCE or REMEMBER/);
	trust.type("ONCE");
	assert.equal(await trust.exit, 0);
	await until(
		async () => (await call("/listener-state", {})).waiting,
		"daemon not waiting after trust",
	);
	assert.deepEqual(JSON.parse((await cli("status")).stdout), { job: "none" });
	const start = async () => {
		const r = await cli("start", "--allow", origin, "--for", ttl);
		assert.equal(r.status, 0, r.stderr);
		return /^Lease: ([\w-]+)/m.exec(r.stdout)[1];
	};
	const read = (h) => cli("exec", "playwright-cli", "--lease", h, "snapshot");
	const withdrawn = await start();
	const choice = review(await ticket("browser"));
	await choice.see(/Local browser address/);
	assert.equal((await cli("stop")).status, 0);
	choice.keys("\x1b[200~http://127.0.0.1:" + cdpPort + "\x1b[201~\r");
	assert.equal(await choice.exit, 0);
	await see(/Request no longer pending/);
	await until(
		async () => (await call("/listener-state", {})).waiting,
		"withdrawn browser review ended the headless listener",
	);
	assert.match((await read(withdrawn)).stderr, /E_REVOKED/);
	const h = await start();
	const offer = await ticket("lease");
	assert.match((await read(h)).stderr, /E_PENDING/);
	const control = spawnSync(native, ["lease", "review", "--pending", offer], {
		env,
		input: "APPROVE\n",
		encoding: "utf8",
		timeout: 4000,
	});
	assert.notEqual(control.status, 0);
	assert.match((await read(h)).stderr, /E_PENDING/);
	const lagging = review(offer);
	const [, word] = await lagging.see(/Type (APPROVE [\w-]{6}) to continue/);
	const grant = review(offer);
	await grant.see(/Thread: a \(/);
	await grant.see(/Duration: 2m0s from approval/);
	const [, exact] = await grant.see(/Type (APPROVE [\w-]{6}) to continue/);
	assert.equal(word, exact);
	grant.type(exact);
	const [, id] = await grant.see(/slicc lease revoke ([\w-]{24})/);
	assert.equal(await grant.exit, 0);
	await until(
		async () => JSON.parse((await cli("status")).stdout).active,
		"grant inactive after review terminal exited",
	);
	assert.equal(
		(
			await cli(
				"exec",
				"playwright-cli",
				"--lease",
				h,
				"goto",
				origin + "/invoice",
			)
		).status,
		0,
	);
	assert.match((await read(h)).stdout, /Synthetic invoice 1042/);
	execFileSync(native, ["lease", "revoke", id], { env });
	await until(
		async () => (await call("/listener-state", {})).waiting,
		"no headless listener after revoke",
	);
	assert.match((await read(h)).stderr, /E_REVOKED/);
	const next = await start();
	const nextTicket = await ticket("lease", offer);
	lagging.type(word);
	assert.notEqual(await lagging.exit, 0);
	assert.match((await read(next)).stderr, /E_PENDING/);
	const deny = review(nextTicket);
	await deny.see(/Type APPROVE/);
	deny.type("");
	await deny.see(/Declined/);
	assert.equal(await deny.exit, 0);
	await until(
		async () => (await call("/listener-state", {})).waiting,
		"no headless listener after deny",
	);
	assert.notEqual((await read(next)).status, 0);
	const revoked = await start();
	await ticket("lease", offer, nextTicket);
	const exited = new Promise((resolve) => p.once("exit", resolve));
	p.kill("SIGTERM");
	await exited;
	await until(
		async () => (await call("/listener-state", {})).closed,
		"headless disconnect did not retire enrollment",
	);
	assert.notEqual((await read(revoked)).status, 0);
}
