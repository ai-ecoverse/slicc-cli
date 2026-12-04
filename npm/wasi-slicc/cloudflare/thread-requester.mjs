import { connectLeaseBroker } from "@ai-ecoverse/slicc-kernel/cloudflare";
import { createWorkerLeaseRequester } from "./browser-lease.mjs";
import {
	LEASE_CHANNEL,
	LeaseRecords,
	b64,
	un64,
	hash,
	encoder,
	fingerprint,
	broken,
	sockets,
	carrier,
	upgrade,
} from "./lease-channel.mjs";

const validThread = (s) =>
	typeof s === "string" && /^[A-Za-z0-9_-]{1,128}$/.test(s);
const concat = (...parts) => {
	const bytes = new Uint8Array(parts.reduce((n, p) => n + p.length, 0));
	let at = 0;
	for (const p of parts) {
		bytes.set(p, at);
		at += p.length;
	}
	return bytes;
};
async function transcript(kind, binding, body) {
	return concat(
		encoder.encode("slicc-thread-requester-v1:" + kind + "\0"),
		binding,
		await hash(body),
	);
}

export async function loadThreadIdentity(storage, thread) {
	if (!validThread(thread)) throw Error("invalid requester thread");
	const slot = "slicc:thread-identity:v1";
	let stored = await storage.get(slot);
	if (stored === undefined) {
		const keys = await crypto.subtle.generateKey("Ed25519", true, [
			"sign",
			"verify",
		]);
		const x = b64(
			new Uint8Array(await crypto.subtle.exportKey("raw", keys.publicKey)),
		);
		const privateBytes = new Uint8Array(
			await crypto.subtle.exportKey("pkcs8", keys.privateKey),
		);
		try {
			const record = { thread, x, privateBytes };
			stored = await storage.transaction(async (tx) => {
				const before = await tx.get(slot);
				if (before !== undefined) return before;
				await tx.put(slot, record);
				return record;
			});
		} finally {
			if (stored?.privateBytes === privateBytes)
				stored = { ...stored, privateBytes: privateBytes.slice() };
			privateBytes.fill(0);
		}
	}
	if (
		stored?.thread !== thread ||
		!(stored.privateBytes instanceof Uint8Array) ||
		stored.privateBytes.length > 256 ||
		un64(stored.x, 32).length !== 32
	)
		throw Error("damaged or foreign thread identity");
	const jwk = Object.freeze({ crv: "Ed25519", kty: "OKP", x: stored.x });
	const key = await crypto.subtle.importKey(
		"pkcs8",
		stored.privateBytes,
		"Ed25519",
		false,
		["sign"],
	);
	const fingerprint = b64(await hash(encoder.encode(JSON.stringify(jwk))));
	const publicKey = await crypto.subtle.importKey(
		"jwk",
		jwk,
		"Ed25519",
		false,
		["verify"],
	);
	const challenge = crypto.getRandomValues(new Uint8Array(32));
	const testSig = await crypto.subtle.sign("Ed25519", key, challenge);
	if (!(await crypto.subtle.verify("Ed25519", publicKey, testSig, challenge)))
		throw Error("thread identity key mismatch");
	return Object.freeze({
		thread,
		fingerprint,
		jwk,
		sign: async (bytes) =>
			b64(new Uint8Array(await crypto.subtle.sign("Ed25519", key, bytes))),
	});
}

export function createWaitingWorkerRequester(opts) {
	const { identity, endpoint } = opts;
	const url = new URL(endpoint);
	if (
		!validThread(identity?.thread) ||
		!identity.jwk ||
		typeof identity.sign !== "function"
	)
		throw Error("missing thread requester identity");
	if (opts.once === true)
		throw Error("a waiting requester hosts separately approved sessions");
	let pin,
		active,
		pinDeadline = 0,
		closed = false,
		attempts = 0;
	const child = createWorkerLeaseRequester({
		...opts,
		guestPair: false,
		once: false,
		notifyOnly: true,
		authorize: (s) =>
			Boolean(active?.trusted) && !closed && opts.authorize(s) === true,
		onJob(view) {
			if (view.phase === "pending") {
				const a = active;
				if (!a?.trusted || a.job || !child.pair(pin, view.jkt).ok) {
					throw broken();
				}
				const id = b64(crypto.getRandomValues(new Uint8Array(18)));
				a.job = { id, jkt: view.jkt };
				void announce(a, a.job, ++a.seq).catch(() => a.raw.close());
			}
			if (view.phase === "ended" && active?.job?.jkt === view.jkt)
				active.job.retired = true;
			opts.onJob?.(view);
		},
	});
	async function announce(a, job, seq) {
		const body = encoder.encode(JSON.stringify([seq, job.id, job.jkt]));
		const sig = await identity.sign(await transcript("job", a.binding, body));
		if (a !== active || closed || a.job !== job) throw broken();
		await a.wire.write({ seq, job: job.id, holder: job.jkt, sig });
	}
	async function serve(a) {
		const challenge = await a.wire.read();
		if (challenge.type !== "identify") throw broken();
		const nonce = un64(challenge.nonce, 32);
		if (nonce.length !== 32) throw broken();
		const msg = await transcript(
			"identity",
			nonce,
			encoder.encode(endpoint + "\0" + identity.thread + "\0" + pin),
		);
		a.binding = await hash(msg);
		const sig = await identity.sign(msg);
		await a.wire.write({
			type: "identity",
			thread: identity.thread,
			jwk: identity.jwk,
			sig,
		});
		if ((await a.wire.read()).type !== "trusted" || a !== active || closed)
			throw broken();
		a.trusted = true;
		for (;;) {
			const reply = await a.wire.read();
			if (reply.type !== "finished" || !a.job || reply.seq !== a.seq)
				throw broken();
			a.job = null;
		}
	}
	const no = () => new Response(null, { status: 403 });
	async function fetchBroker(req) {
		if (
			closed ||
			!pin ||
			req.method !== "GET" ||
			req.headers.get("Upgrade")?.toLowerCase() !== "websocket" ||
			req.headers.get("Sec-WebSocket-Protocol") !== LEASE_CHANNEL
		)
			return no();
		if (
			active?.trusted &&
			active.job &&
			req.url === endpoint + "/job/" + active.job.id
		) {
			const job = active.job;
			const gone = () =>
				new Response(null, {
					status: 410,
					headers: { "Cache-Control": "no-store" },
				});
			if (job.retired) return gone();
			const response = await child.fetchBroker(new Request(endpoint, req));
			return response.status === 403 && job.retired ? gone() : response;
		}
		if (
			req.url !== endpoint ||
			active ||
			attempts >= 2 ||
			Date.now() >= pinDeadline
		)
			return no();
		let der;
		try {
			der = un64(req.headers.get("Slicc-Lease-Certificate"), 2048);
			if ((await fingerprint(der)) !== pin) return no();
		} catch {
			return no();
		}
		if (closed || active || attempts >= 2 || Date.now() >= pinDeadline)
			return no();
		attempts++;
		const [client, ws] = sockets();
		const raw = carrier(ws, () => {
			if (active?.raw === raw) close();
		});
		const timer = setTimeout(() => raw.close(), 10000);
		void (async () => {
			let conn;
			try {
				conn = await connectLeaseBroker(raw, opts.tlsEngine, der, pin);
				if (closed || active) throw broken();
				clearTimeout(timer);
				const a = {
					raw,
					wire: new LeaseRecords(conn),
					seq: 0,
					trusted: false,
					job: null,
				};
				active = a;
				await serve(a);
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
	function close() {
		if (closed) return;
		closed = true;
		const a = active;
		active = undefined;
		pin = undefined;
		child.close();
		a?.raw.close();
	}
	return {
		facades: child.facades,
		fetchBroker,
		job: child.job,
		close,
		enrollBroker(value) {
			if (
				closed ||
				pin ||
				typeof value !== "string" ||
				!/^[a-f0-9]{64}$/.test(value)
			)
				return false;
			pinDeadline = Date.now() + 300000;
			pin = value;
			return true;
		},
		connection() {
			return {
				thread: identity.thread,
				fingerprint: identity.fingerprint,
				command: `slicc lease listen --endpoint ${url.href} --thread ${identity.thread}`,
				closed,
				waiting: !closed && Boolean(active?.trusted) && !active.job,
			};
		},
	};
}
