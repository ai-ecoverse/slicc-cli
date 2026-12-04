import { DurableObject } from "cloudflare:workers";
import {
	compiledTlsEngine,
	createCloudflareKernel,
} from "@ai-ecoverse/slicc-kernel/cloudflare";
import { createWorkerLeaseRequester } from "@ai-ecoverse/wasi-slicc/cloudflare/browser-lease.mjs";
import factory from "@ai-ecoverse/wasm-tls-engine";
import wasm from "./engine.wasm";

export class LeaseFixture extends DurableObject {
	async init(origin) {
		this.requester = createWorkerLeaseRequester({
			endpoint: origin + "/owner",
			authorize: (s) => s.user === "cone",
			tlsEngine: compiledTlsEngine(factory, wasm),
		});
		const kernel = await createCloudflareKernel({
			loader: this.env.LOADER,
			users: "enforce",
			facades: this.requester.facades,
		});
		await kernel.users.add({ name: "cone" });
		await kernel.users.add({ name: "other" });
		return kernel;
	}
	async fetch(req) {
		const u = new URL(req.url);
		const kernel = await (this.boot ??= this.init(u.origin));
		if (u.pathname === "/owner") return this.requester.fetchBroker(req);
		if (
			req.headers.get("x-slicc-key") !== this.env.KEY ||
			req.method !== "POST"
		)
			return new Response(null, { status: 403 });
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
		return env.JOBS.get(env.JOBS.idFromName("local-test")).fetch(req);
	},
};
