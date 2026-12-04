import { connectLeaseBroker } from "@ai-ecoverse/slicc-kernel/cloudflare";
import {
	b64,
	broken,
	carrier,
	encoder,
	fingerprint,
	hash,
	LEASE_CHANNEL,
	LeaseRecords,
	sockets,
	un64,
	upgrade,
} from "./lease-channel.mjs";
const refused = (why) => ({
	status: 1,
	stdout: "",
	stderr: JSON.stringify({ reason: why }) + "\n",
});
const ok = (s = "") => ({ status: 0, stdout: s, stderr: "" });
const denied = () => {
	throw Error("EACCES");
};
const keys = (v, ...names) =>
	Object.keys(v).length === names.length &&
	names.every((name) => Object.hasOwn(v, name));
function rule(raw) {
	if (
		typeof raw !== "string" ||
		!raw.startsWith("https://") ||
		encoder.encode(raw).length > 2048 ||
		/[\s\\*\p{Cc}]/u.test(raw)
	)
		throw Error("EINVAL");
	const u = new URL(raw);
	if (
		u.username ||
		u.password ||
		raw.includes("@") ||
		(u.origin !== raw && u.href !== raw)
	)
		throw Error("EINVAL");
	return { kind: u.origin === raw ? "origin" : "exact", url: raw };
}
function duration(s) {
	const m = typeof s === "string" && /^([1-9]\d{0,4})(s|m|h)$/.exec(s);
	if (!m) throw Error("EINVAL");
	const n = Number(m[1]) * (m[2] === "s" ? 1 : m[2] === "m" ? 60 : 3600);
	if (n > 86400) throw Error("EINVAL");
	return n;
}
async function proof(key, domain, n, binding) {
	const nonce = un64(n, 32);
	if (nonce.length !== 32 || binding.length !== 32) throw broken();
	const prefix = encoder.encode(domain + "\0");
	const msg = new Uint8Array(prefix.length + 64);
	msg.set(prefix);
	msg.set(nonce, prefix.length);
	msg.set(binding, prefix.length + 32);
	return b64(new Uint8Array(await crypto.subtle.sign("Ed25519", key, msg)));
}
function stop(j, reason) {
	if (j.phase === "ended") return;
	j.phase = "ended";
	j.reason = reason;
	clearTimeout(j.timer);
	j.keys = void 0;
	j.wire = void 0;
	j.pin = void 0;
	j.action?.resolve(refused(reason));
	j.action = void 0;
	j.raw?.close();
	j.raw = void 0;
	j.notify();
}
function deadline(j, ms, why) {
	clearTimeout(j.timer);
	j.timer = setTimeout(() => stop(j, why), ms);
}
async function identify(j) {
	const pair = await crypto.subtle.generateKey("Ed25519", false, [
		"sign",
		"verify",
	]);
	const { x } = await crypto.subtle.exportKey("jwk", pair.publicKey);
	if (!x || j.phase !== "starting") throw broken();
	j.jwk = { crv: "Ed25519", kty: "OKP", x };
	j.jkt = b64(await hash(encoder.encode(JSON.stringify(j.jwk))));
	if (j.phase !== "starting") throw broken();
	j.keys = pair;
	j.phase = "pending";
}
function expiration(jwt, j) {
	const parts = jwt.split(".");
	if (parts.length !== 3 || un64(parts[2], 64).length !== 64) throw broken();
	const h = JSON.parse(new TextDecoder().decode(un64(parts[0], 256)));
	if (
		!keys(h, "typ", "alg") ||
		h.typ !== "slicc-cdp-lease+jwt" ||
		h.alg !== "Ed25519"
	)
		throw broken();
	const p = JSON.parse(new TextDecoder().decode(un64(parts[1], 8192)));
	const exp = p.exp * 1e3;
	if (
		p.cnf?.jkt !== j.jkt ||
		!Array.isArray(p.allow) ||
		p.allow.length !== 1 ||
		p.allow[0]?.kind !== j.rule.kind ||
		p.allow[0]?.url !== j.rule.url ||
		!Number.isSafeInteger(exp) ||
		exp <= Date.now() ||
		exp > Date.now() + (j.ttl + 5) * 1e3
	)
		throw broken();
	return exp;
}
async function exchange(j, wire) {
	const key = j.keys?.privateKey;
	if (!key) throw broken();
	const challenge = await wire.read();
	if (challenge.type !== "challenge") throw broken();
	const offer = encoder.encode(
		JSON.stringify({ allow: [j.rule], ttlSeconds: j.ttl }),
	);
	await wire.write({
		jwk: j.jwk,
		offer: b64(offer),
		sig: await proof(
			key,
			LEASE_CHANNEL + ":request",
			challenge.nonce,
			await hash(offer),
		),
	});
	if ((await wire.read()).type !== "pending") throw broken();
	const grant = await wire.read();
	if (grant.type !== "grant" || typeof grant.jwt !== "string") throw broken();
	const expires = expiration(grant.jwt, j);
	await wire.write({
		sig: await proof(
			key,
			"slicc-cdp-lease-v1:data",
			grant.nonce,
			await hash(encoder.encode(grant.jwt)),
		),
	});
	if (
		(await wire.read()).type !== "ready" ||
		j.phase !== "pending" ||
		expires <= Date.now()
	)
		throw broken();
	j.wire = wire;
	j.exp = expires;
	j.phase = "active";
	deadline(j, expires - Date.now(), "E_EXPIRED");
	j.notify();
	for (;;) {
		const m = await wire.read();
		const a = j.action;
		if (j.phase !== "active" || !a || a.id !== m.id || Date.now() >= expires)
			throw broken();
		if (m.type === "result") {
			const v = m.result;
			if (
				!v ||
				typeof v !== "object" ||
				(v.text !== void 0 && typeof v.text !== "string")
			)
				throw broken();
			a.resolve(ok((v.text ?? "OK") + "\n"));
		} else if (
			m.type === "error" &&
			typeof m.reason === "string" &&
			/^E_[A-Z_]{1,24}$/.test(m.reason)
		) {
			a.resolve(refused(m.reason));
		} else throw broken();
		j.action = void 0;
	}
}
async function action(j, o, signal) {
	if (o.handle !== j.handle) return refused("E_REVOKED");
	if (j.phase !== "active" || !j.wire)
		return refused(j.phase === "ended" ? j.reason : "E_PENDING");
	if (Date.now() >= (j.exp ?? 0)) {
		stop(j, "E_EXPIRED");
		return refused(j.reason);
	}
	if (
		o.op === "goto" &&
		(j.rule.kind === "origin"
			? new URL(o.url).origin !== j.rule.url
			: o.url !== j.rule.url)
	)
		return refused("E_SCOPE");
	if (j.action) return refused("E_BUSY");
	const id = ++j.seq;
	let accept;
	const result = new Promise((r) => {
		accept = r;
	});
	j.action = { id, resolve: accept };
	const withdraw = () => stop(j, "E_OUTCOME_UNKNOWN");
	signal.addEventListener("abort", withdraw, { once: true });
	const timer = setTimeout(withdraw, 10000);
	try {
		await j.wire.write({
			id,
			op: o.op,
			args: o.op === "goto" ? { url: o.url } : {},
		});
		const reply = await result;
		if (
			reply.status === 0 &&
			(j.phase !== "active" || Date.now() >= j.exp || signal.aborted)
		)
			return refused(j.phase === "ended" ? j.reason : "E_EXPIRED");
		return reply;
	} catch {
		stop(j, "E_OUTCOME_UNKNOWN");
		return refused(j.reason);
	} finally {
		clearTimeout(timer);
		signal.removeEventListener("abort", withdraw);
	}
}
function facade(call) {
	const cut = new AbortController();
	let buf = new Uint8Array(0),
		used = false,
		closed = false;
	const done = (v) => {
		if (closed) return;
		closed = true;
		let body = encoder.encode(JSON.stringify(v));
		if (body.length > 65536) body = encoder.encode('{"reset":"EOVERFLOW"}');
		const frame = new Uint8Array(body.length + 5);
		frame[0] = 1;
		new DataView(frame.buffer).setUint32(1, body.length);
		frame.set(body, 5);
		conn.onmessage?.(frame);
		conn.onclose?.();
	};
	const conn = {
		onmessage: null,
		onclose: null,
		close() {
			if (!closed) cut.abort();
			closed = true;
		},
		send(bytes) {
			if (closed) return;
			if (used || bytes.length + buf.length > 8197) {
				cut.abort();
				return done({ reset: "EPROTO" });
			}
			const next = new Uint8Array(buf.length + bytes.length);
			next.set(buf);
			next.set(bytes, buf.length);
			buf = next;
			if (buf.length < 5) return;
			const len = new DataView(buf.buffer).getUint32(1);
			if (buf[0] !== 1 || len > 8192 || buf.length > len + 5)
				return done({ reset: "EPROTO" });
			if (buf.length < len + 5) return;
			used = true;
			try {
				const h = JSON.parse(
					new TextDecoder("utf-8", { fatal: true }).decode(buf.subarray(5)),
				);
				if (h?.v !== 1 || !keys(h, "v", "open") || h.open?.kind !== "lease")
					return done({ reset: "EOPNOTSUPP" });
				void call(h.open, cut.signal).then(
					(opened) => done({ opened }),
					(e) => done({ reset: e?.message === "EACCES" ? "EACCES" : "EINVAL" }),
				);
			} catch {
				done({ reset: "EPROTO" });
			}
		},
	};
	return conn;
}
function bindBroker(job, fingerprint) {
	if (typeof fingerprint !== "string" || !/^[a-f0-9]{64}$/.test(fingerprint))
		return { ok: false, reason: "E_INVALID" };
	if (!job || job.phase !== "pending")
		return { ok: false, reason: "E_REVOKED" };
	if (job.pin) return { ok: false, reason: "E_BUSY" };
	job.pin = fingerprint;
	return { ok: true };
}
const gateOps = new Set([
	"start",
	"pair",
	"status",
	"stop",
	"goto",
	"snapshot",
]);
function policyGate(check) {
	let pending = 0;
	return async (stamp, op, stage, signal) => {
		if (signal.aborted || pending >= 8) return false;
		if (!check) return true;
		pending++;
		const cut = new AbortController();
		const abort = () => cut.abort();
		signal.addEventListener("abort", abort, { once: true });
		const timer = setTimeout(abort, 5000);
		try {
			const interrupted = new Promise((resolve) =>
				cut.signal.addEventListener("abort", () => resolve(false), {
					once: true,
				}),
			);
			const result = Promise.resolve()
				.then(() => check(stamp, { op, stage, signal: cut.signal }))
				.then(
					(v) => v === true,
					() => false,
				)
				.finally(() => {
					pending--;
				});
			return await Promise.race([interrupted, result]);
		} finally {
			clearTimeout(timer);
			signal.removeEventListener("abort", abort);
		}
	};
}
export function createWorkerLeaseRequester(opts) {
	const { guestPair = true, once = false, onJob, check } = opts;
	if (check !== undefined && typeof check !== "function")
		throw Error("invalid Worker lease eligibility check");
	if (
		typeof guestPair !== "boolean" ||
		typeof once !== "boolean" ||
		(onJob !== undefined && typeof onJob !== "function")
	)
		throw Error("invalid Worker lease enrollment options");
	const url = new URL(opts.endpoint);
	if (
		(url.protocol !== "https:" &&
			!(url.protocol === "http:" && url.hostname === "127.0.0.1")) ||
		!/^https?:\/\/[a-z0-9.:-]+(?:\/[\w-]+)+$/.test(opts.endpoint) ||
		url.href !== opts.endpoint ||
		typeof opts.authorize !== "function"
	)
		throw Error("invalid Worker lease endpoint or policy");
	let job;
	let attempts = 0;
	let closed = false,
		used = false;
	function view(j) {
		if (!j || j.phase === "starting") return null;
		return {
			phase: j.phase,
			jkt: j.jkt ?? null,
			command: j.jkt && !opts.notifyOnly
				? `slicc lease worker --endpoint ${url.href} --to jkt:${j.jkt}`
				: null,
			scope: { ...j.rule },
			ttlSeconds: j.ttl,
			paired: Boolean(j.pin),
			...(j.phase === "active" ? { expires: j.exp } : {}),
			...(j.phase === "ended" ? { reason: j.reason } : {}),
		};
	}
	async function start(s, o, signal) {
		if (job && job.phase !== "ended") return refused("E_BUSY");
		if (closed || (once && used)) return refused("E_REVOKED");
		const scope = rule(o.allow),
			ttl = duration(o.for);
		if (new URL(scope.url).origin === url.origin) return refused("E_SCOPE");
		const j = {
			uid: s.uid,
			handle: crypto.randomUUID(),
			ttl,
			rule: scope,
			phase: "starting",
			reason: "E_REVOKED",
			seq: 0,
			notify: () => {
				try {
					onJob?.(view(j));
				} catch {
					stop(j, "E_UNAVAILABLE");
				}
			},
			timer: setTimeout(() => stop(j, "E_EXPIRED"), 3e5),
		};
		used = true;
		job = j;
		try {
			await identify(j);
			signal.throwIfAborted();
			j.notify();
			if (j.phase !== "pending") return refused(j.reason);
		} catch {
			stop(j, "E_UNAVAILABLE");
			return refused(j.reason);
		}
		if(opts.notifyOnly)return ok(`Lease: ${j.handle}\nWaiting for the operator's approval in the linked terminal.\n`);
		return ok(
			`Lease: ${j.handle}
slicc lease worker --endpoint ${url.href} --to jkt:${j.jkt}
`,
		);
	}
	const fresh = policyGate(check);
	const local = (s) =>
		!closed &&
		s.users === "enforce" &&
		Number.isSafeInteger(s.uid) &&
		s.uid >= 0 &&
		opts.authorize(s) === true;
	async function allowed(s, op, stage, signal, expected) {
		return (
			local(s) &&
			(await fresh(s, op, stage, signal)) &&
			job === expected &&
			!signal.aborted &&
			local(s)
		);
	}
	async function call(s, o, signal) {
		const initial = job;
		if (!gateOps.has(o.op)) throw Error("EINVAL");
		if (!(await allowed(s, o.op, "request", signal, initial))) return denied();
		if (o.op === "pair" && !guestPair) return denied();
		if (o.op === "start" && keys(o, "kind", "op", "allow", "for"))
			return start(s, o, signal);
		const j = job;
		if (o.op === "status" && keys(o, "kind", "op"))
			return ok(
				JSON.stringify(
					j?.uid === s.uid
						? {
								job: j.phase === "ended" ? "ended" : "running",
								active: j.phase === "active",
								...(j.phase === "ended" ? { reason: j.reason } : {}),
							}
						: { job: "none" },
				) + "\n",
			);
		if (!j) return refused("E_REVOKED");
		if (j.uid !== s.uid) return denied();
		if (o.op === "stop" && keys(o, "kind", "op")) {
			stop(j, "E_REVOKED");
			if (!once) job = void 0;
			return ok();
		}
		if (
			o.op === "pair" &&
			keys(o, "kind", "op", "broker") &&
			typeof o.broker === "string" &&
			/^[a-f0-9]{64}$/.test(o.broker)
		) {
			const pin = bindBroker(j, o.broker);
			if (!pin.ok) return refused(pin.reason);
			return ok(
				"Worker broker pinned; finish the review on the owner\u2019s machine.\n",
			);
		}
		if (o.op === "goto" && keys(o, "kind", "op", "handle", "url")) rule(o.url);
		else if (o.op !== "snapshot" || !keys(o, "kind", "op", "handle"))
			throw Error("EINVAL");
		const reply = await action(j, o, signal);
		if (reply.status === 0) {
			if (!(await allowed(s, o.op, "result", signal, j))) return denied();
			if (j.phase !== "active" || Date.now() >= j.exp)
				return refused(j.phase === "ended" ? j.reason : "E_EXPIRED");
		}
		return reply;
	}
	async function fetchBroker(req) {
		const no = () => new Response(null, { status: 403 });
		const j = job;
		if (
			req.url !== opts.endpoint ||
			req.method !== "GET" ||
			req.headers.get("Upgrade")?.toLowerCase() !== "websocket" ||
			req.headers.get("Sec-WebSocket-Protocol") !== LEASE_CHANNEL ||
			!j?.pin ||
			j.phase !== "pending" ||
			j.raw ||
			attempts >= 2
		)
			return no();
		let der;
		try {
			der = un64(req.headers.get("Slicc-Lease-Certificate"), 2048);
			if ((await fingerprint(der)) !== j.pin) return no();
		} catch {
			return no();
		}
		if (job !== j || j.raw || attempts >= 2 || j.phase !== "pending")
			return no();
		const [client, server] = sockets();
		attempts++;
		const raw = carrier(server, () => {
			if (j.raw === raw)
				stop(
					j,
					j.exp && Date.now() >= j.exp
						? "E_EXPIRED"
						: j.action
							? "E_OUTCOME_UNKNOWN"
							: "E_REVOKED",
				);
		});
		const timer = setTimeout(() => raw.close(), 1e4);
		void (async () => {
			let conn;
			try {
				conn = await connectLeaseBroker(raw, opts.tlsEngine, der, j.pin);
				clearTimeout(timer);
				if (job !== j || j.phase !== "pending" || j.raw) throw broken();
				j.raw = raw;
				await exchange(j, new LeaseRecords(conn));
			} catch {
			} finally {
				clearTimeout(timer);
				attempts--;
				conn?.close();
				raw.close();
			}
		})();
		return upgrade(client);
	}
	const facades = {
		link: {
			port: opts.port ?? 7400,
			hook: (s) => facade((o, signal) => call(s, o, signal)),
		},
	};
	return {
		facades,
		fetchBroker,
		job: () => view(job),
		pair(fingerprint, expectedJkt) {
			if (
				guestPair ||
				closed ||
				(expectedJkt !== undefined && job?.jkt !== expectedJkt)
			)
				return { ok: false, reason: "E_DENIED" };
			return bindBroker(job, fingerprint);
		},
		close() {
			closed = true;
			if (job) stop(job, "E_REVOKED");
		},
	};
}
