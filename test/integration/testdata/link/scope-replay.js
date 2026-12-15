import { CdpClient } from './cdp.js';

const browserLevel = "slicc: refused: this command needs a page's session; attach to a tab with Target.attachToTarget and send it there";
const pageLevel = "slicc: refused: Page.captureSnapshot serialises every frame, error pages for seven's URLs included";

const reports = [];

export const takeScopeReports = () => reports.splice(0);

async function settle(promise) {
  try {
    return { ok: true, result: await promise };
  } catch (error) {
    return { ok: false, error: error?.cdp ?? { message: String(error?.message ?? error) } };
  }
}

function within(promise, ms, what) {
  let timer;
  return Promise.race([
    promise,
    new Promise((_, reject) => {
      timer = setTimeout(() => reject(new Error(`command-scope replay: ${what} timed out`)), ms);
    }),
  ]).finally(() => clearTimeout(timer));
}

function openControl(url, ms) {
  return new Promise((resolve, reject) => {
    const ws = new WebSocket(url);
    const waiters = [];
    let arrival = () => {};
    ws.onerror = () => reject(new Error('command-scope control socket failed'));
    ws.onmessage = (event) => {
      const data = JSON.parse(event.data);
      if (data.type === 'arrival') {
        arrival(data);
        return;
      }
      const at = waiters.findIndex((w) => w.type === data.type);
      if (at >= 0) waiters.splice(at, 1)[0].resolve(data);
    };
    ws.onopen = () =>
      resolve({
        onArrival: (fn) => {
          arrival = fn;
        },
        send: (data) => ws.send(JSON.stringify(data)),
        request: (data, type) =>
          within(
            new Promise((ok) => {
              waiters.push({ type, resolve: ok });
              ws.send(JSON.stringify(data));
            }),
            ms,
            data.type,
          ),
        close: () => ws.close(),
      });
  });
}

const levelOf = (out) =>
  out.ok ? undefined : out.error?.message === browserLevel ? 'browser' : out.error?.message === pageLevel ? 'page' : undefined;

export function scopeReplay(getLink, scope, settleScale = 1) {
  const ms = Math.round(20000 * settleScale);
  const eventWait = Math.round(5000 * settleScale);
  return async ({ routes, destinations, forward, publish }) => {
    const report = { browser: scope.browser, arrivals: [], probes: [], strays: [] };
    reports.push(report);
    const control = await openControl(scope.control, ms);
    let client;
    let page;
    try {
      client = await CdpClient.open(getLink(), scope.browser);
      client.callTimeout = ms;
      const setup = await client.send('Target.attachToTarget', { targetId: scope.page, flatten: true });
      page = setup.sessionId;
      report.page = page;
      await client
        .waitEvent((e) => e.method === 'Target.attachedToTarget' && e.params?.sessionId === page, eventWait)
        .catch(() => {});
      const armed = await control.request({ type: 'arm', session: page }, 'armed');
      report.conn = armed.conn;
      if (!armed.ok) throw new Error('the command-scope backend has no connection holding the replay page session');
    } catch (error) {
      report.error = String(error?.message ?? error);
      if (client) await within(client.close(), ms, 'close').catch(() => {});
      control.close();
      throw error;
    }
    const sessionFor = new Map([
      [routes.browser, undefined],
      [routes.page, page],
    ]);
    const routeFor = new Map([
      ['', routes.browser],
      [page, routes.page],
    ]);
    const targetFor = new Map([
      [destinations.page, scope.page],
      [destinations.browser, scope.target],
    ]);
    const destinationFor = new Map([
      [scope.page, destinations.page],
      [scope.target, destinations.browser],
    ]);
    const bindings = new Map();
    let current;
    control.onArrival((a) => {
      const targetId = a.params?.targetId;
      const session = a.session ?? '';
      const packet = {
        id: current?.packet.id ?? 0,
        route: routeFor.has(session) ? routeFor.get(session) : `unrouted:${session}`,
        method: a.method,
        destination: targetId === undefined ? undefined : (destinationFor.get(targetId) ?? `unlisted:${targetId}`),
      };
      const result = forward(packet);
      const arrival = { seq: a.seq, session, method: a.method, targetId, packet, result };
      report.arrivals.push(arrival);
      current?.arrivals.push(arrival);
      const answer = { receipt: result.receipt };
      if (result.session) Object.assign(answer, { sessionId: result.session, generation: result.generation });
      control.send({ type: 'answer', seq: a.seq, result: answer });
    });
    const unlisten = client.onMessage((text) => {
      const m = JSON.parse(text);
      if (current) {
        current.seen.push(m);
        return;
      }
      if (m.method !== 'Target.attachedToTarget') return;
      report.strays.push(m);
      publish({ id: undefined, kind: 'event', session: m.params?.sessionId, generation: m.params?.generation });
    });
    return {
      async dispatch(packet) {
        const { route, method, destination } = packet;
        const params = destination === undefined ? {} : { targetId: targetFor.get(destination) ?? destination, flatten: true };
        const sessionId = sessionFor.has(route) ? sessionFor.get(route) : route;
        const probe = { packet, session: sessionId ?? '', params };
        report.probes.push(probe);
        current = { packet, seen: [], arrivals: [] };
        try {
          const sent = client.send(method, params, sessionId);
          const wireId = client.sent.at(-1).id;
          const out = await settle(sent);
          probe.outcome = out.ok ? { result: out.result } : { error: out.error };
          const session = out.ok && typeof out.result?.sessionId === 'string' && out.result.sessionId ? out.result.sessionId : undefined;
          if (session) {
            await client
              .waitEvent((e) => e.method === 'Target.attachedToTarget' && e.params?.sessionId === session, eventWait)
              .catch(() => {});
            const shown = await settle(client.send('Page.captureSnapshot', {}, session));
            const minted = current.arrivals.filter((a) => a.result.session);
            const backend = minted.length === 1 ? minted[0].result : undefined;
            const binding = {
              clientSession: session,
              generation: out.result.generation,
              level: levelOf(shown),
              backendSession: backend?.session,
              backendGeneration: backend?.generation,
            };
            probe.level = shown.ok ? { result: shown.result } : { error: shown.error };
            probe.binding = binding;
            bindings.set(session, binding);
            sessionFor.set(session, session);
            const child = route === routes.page && !sessionFor.has(routes.child);
            if (child) sessionFor.set(routes.child, session);
            if (backend) routeFor.set(backend.session, child ? routes.child : session);
          }
          const seen = current.seen;
          current = undefined;
          probe.published = [];
          for (const m of seen) {
            let item;
            if (m.id === wireId && typeof m.result?.sessionId === 'string')
              item = { id: packet.id, kind: 'reply', session: m.result.sessionId, generation: m.result.generation };
            else if (m.method === 'Target.attachedToTarget')
              item = { id: packet.id, kind: 'event', session: m.params?.sessionId, generation: m.params?.generation };
            if (!item) continue;
            probe.published.push(item);
            publish(item);
          }
          if (!out.ok) throw Object.assign(new Error(out.error?.message ?? 'command failed'), { cdp: out.error });
          return { receipt: out.result?.receipt, session, generation: out.result?.generation };
        } finally {
          current = undefined;
        }
      },
      binding: (session) => bindings.get(session),
      async close() {
        current = undefined;
        unlisten();
        await control.request({ type: 'disarm' }, 'disarmed').catch(() => {});
        await within(client.close(), ms, 'close').catch(() => {});
        control.close();
      },
    };
  };
}
