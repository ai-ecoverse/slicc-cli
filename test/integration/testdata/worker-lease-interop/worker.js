import { DurableObject } from "cloudflare:workers";
import {
	compiledTlsEngine,
	createCloudflareKernel,
} from "@ai-ecoverse/slicc-kernel/cloudflare";
import { createWorkerLeaseRequester } from "@ai-ecoverse/wasi-slicc/cloudflare/browser-lease.mjs";
import {
	createWaitingWorkerRequester,
	loadThreadIdentity,
} from "@ai-ecoverse/wasi-slicc/cloudflare/thread-requester.mjs";
import factory from "@ai-ecoverse/wasm-tls-engine";
import wasm from "./engine.wasm";

export class LeaseFixture extends DurableObject {
	enroll(origin) {
		this.requester?.close();
		this.events = [];
		this.block = null;
		this.requester = createWorkerLeaseRequester({
			endpoint: origin + "/owner",
			guestPair: false,
			once: true,
			onJob: (view) => this.events.push(view.phase),
			check: async (s, { op, stage, signal }) => {
				await Promise.resolve();
				if (op === "snapshot" && stage === "result") {
					if (this.block === "throw") throw Error("unavailable");
					if (this.block === "timeout")
						await new Promise((resolve) =>
							signal.addEventListener("abort", resolve, { once: true }),
						);
				}
				return !(op === "snapshot" && stage === this.block);
			},
			authorize: (s) => s.user === "cone",
			tlsEngine: compiledTlsEngine(factory, wasm),
		});
	}
	async init(origin) {
		this.enroll(origin);
		const kernel = await createCloudflareKernel({
			loader: this.env.LOADER,
			users: "enforce",
			facades: {
				link: {
					port: 7400,
					hook: (s, info) => this.requester.facades.link.hook(s, info),
				},
			},
		});
		await kernel.users.add({ name: "cone" });
		await kernel.users.add({ name: "other" });
		return kernel;
	}
	async fetch(req) {
		const u = new URL(req.url);
		const kernel = await (this.boot ??= this.init(u.origin));
		if (u.pathname === "/owner") return this.requester.fetchBroker(req);
		if (u.pathname.startsWith("/waiting/"))
			return (
				this.waiting?.fetchBroker(req) ?? new Response(null, { status: 403 })
			);
		if (
			req.headers.get("x-slicc-key") !== this.env.KEY ||
			req.method !== "POST"
		)
			return new Response(null, { status: 403 });
		if (u.pathname === "/listen") {
			const { thread, rotate } = await req.json();
			this.waiting?.close();
			this.requester.close();
			if (rotate) await this.ctx.storage.delete("slicc:thread-identity:v1");
			const identity = await loadThreadIdentity(this.ctx.storage, thread);
			this.waiting = createWaitingWorkerRequester({
				identity,
				endpoint: u.origin + "/waiting/" + thread,
				authorize: (s) => s.user === "cone",
				tlsEngine: compiledTlsEngine(factory, wasm),
			});
			this.requester = this.waiting;
			return Response.json(this.waiting.connection());
		}
		if (u.pathname === "/listener-pin")
			return Response.json(this.waiting.enrollBroker(await req.json()));
		if (u.pathname === "/listener-state")
			return Response.json(this.waiting.connection());
		if (u.pathname === "/job") return Response.json(this.requester.job());
		if (u.pathname === "/events") return Response.json(this.events);
		if (u.pathname === "/enroll") {
			this.enroll(u.origin);
			return Response.json(true);
		}
		if (u.pathname === "/block") {
			this.block = await req.json();
			return Response.json(true);
		}
		if (u.pathname === "/pair") {
			const { jkt, pin } = await req.json();
			return Response.json(this.requester.pair(pin, jkt));
		}
		if (u.pathname === "/put") {
			const f = u.searchParams.get("f");
			if (
				!["bin/slicc.wasm", "host/slicc-host.mjs", "package.json"].includes(f)
			)
				return new Response(null, { status: 400 });
			await kernel.writeFile(
				"/node_modules/@ai-ecoverse/wasi-slicc/" + f,
				new Uint8Array(await req.arrayBuffer()),
			);
			return Response.json({ ok: true });
		}
		if (u.pathname !== "/cone" && u.pathname !== "/other")
			return new Response(null, { status: 404 });
		const args = await req.json();
		return Response.json(
			await kernel.run(["slicc", "lease", ...args], {
				cwd: "/",
				user: u.pathname.slice(1),
			}),
		);
	}
}
export default {
	fetch(req, env) {
		if (new URL(req.url).hostname !== "127.0.0.1")
			return new Response(null, { status: 403 });
		const name =
			new URL(req.url).pathname.startsWith("/waiting/b") ||
			req.headers.get("x-fixture-thread") === "b"
				? "b"
				: "a";
		return env.JOBS.get(env.JOBS.idFromName("local-test-" + name)).fetch(req);
	},
};
