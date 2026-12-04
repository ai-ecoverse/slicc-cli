export const LEASE_CHANNEL = "slicc-worker-lease-v1";
export const brokerName = "broker.slicc.invalid";
export const encoder = new TextEncoder();
const decoder = new TextDecoder("utf-8", { fatal: true });
export const broken = () => new Error("Worker lease channel closed");
export const hash = async (b) =>
	new Uint8Array(await crypto.subtle.digest("SHA-256", b));
export function b64(b) {
	return btoa(Array.from(b, (c) => String.fromCharCode(c)).join(""))
		.replaceAll("+", "-")
		.replaceAll("/", "_")
		.replace(/=+$/, "");
}
export function un64(s, max) {
	if (typeof s !== "string" || s.length > max * 2 || !/^[-\w]+$/.test(s))
		throw broken();
	const b = Uint8Array.from(
		atob(s.replaceAll("-", "+").replaceAll("_", "/")),
		(c) => c.charCodeAt(0),
	);
	if (b.length > max || b64(b) !== s) throw broken();
	return b;
}
export async function fingerprint(b) {
	return Array.from(await hash(b), (n) => n.toString(16).padStart(2, "0")).join(
		"",
	);
}
export function sockets() {
	const Pair = globalThis.WebSocketPair;
	const p = new Pair();
	p[1].binaryType = "arraybuffer";
	p[1].accept();
	return [p[0], p[1]];
}
export function upgrade(ws) {
	return new Response(null, {
		status: 101,
		webSocket: ws,
		headers: { "Sec-WebSocket-Protocol": LEASE_CHANNEL },
	});
}
export function carrier(ws, onClosed) {
	let closed = false,
		size = 0;
	const queue = [];
	let waiting;
	const close = () => {
		if (closed) return;
		closed = true;
		queue.length = 0;
		size = 0;
		waiting?.();
		try {
			ws.close(1e3);
		} finally {
			onClosed();
		}
	};
	ws.addEventListener("close", close);
	ws.addEventListener("error", close);
	ws.addEventListener("message", ({ data }) => {
		if (closed) return;
		if (
			!(data instanceof ArrayBuffer) ||
			!data.byteLength ||
			data.byteLength > 65536 ||
			queue.length >= 64 ||
			size + data.byteLength > 262144
		) {
			close();
			return;
		}
		size += data.byteLength;
		queue.push(new Uint8Array(data));
		waiting?.();
	});
	return {
		localAddr: "worker",
		remoteAddr: brokerName,
		async read() {
			while (!queue.length) {
				if (closed) throw broken();
				await new Promise((r) => {
					waiting = r;
				});
				waiting = void 0;
			}
			const next = queue.shift();
			size -= next.length;
			return next;
		},
		async write(b) {
			if (closed) throw broken();
			ws.send(b.slice());
			return b.length;
		},
		close,
		closeWrite: close,
	};
}
export class LeaseRecords {
	rest = new Uint8Array();
	conn;
	constructor(conn) {
		this.conn = conn;
	}
	async take(n) {
		const out = new Uint8Array(n);
		for (let at = 0; at < n; ) {
			if (!this.rest.length) {
				const chunk = await this.conn.read();
				if (!chunk?.length) throw broken();
				this.rest = chunk;
			}
			const k = Math.min(n - at, this.rest.length);
			out.set(this.rest.subarray(0, k), at);
			at += k;
			this.rest = this.rest.subarray(k);
		}
		return out;
	}
	async read() {
		const h = await this.take(4);
		const n = new DataView(h.buffer).getUint32(0);
		if (n < 1 || n > 65536) throw broken();
		const v = JSON.parse(decoder.decode(await this.take(n)));
		if (!v || typeof v !== "object" || Array.isArray(v)) throw broken();
		return v;
	}
	async write(v) {
		const b = encoder.encode(JSON.stringify(v));
		if (!b.length || b.length > 65536) throw broken();
		const out = new Uint8Array(b.length + 4);
		new DataView(out.buffer).setUint32(0, b.length);
		out.set(b, 4);
		for (let at = 0; at < out.length; ) {
			const n = await this.conn.write(out.subarray(at));
			if (n <= 0) throw broken();
			at += n;
		}
	}
}
