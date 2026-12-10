import { CdpClient } from './cdp.js';

const reports = [];

export const takeTranscriptReports = () => reports.splice(0);

function within(promise, ms, what) {
  let timer;
  return Promise.race([
    promise,
    new Promise((_, reject) => {
      timer = setTimeout(() => reject(new Error(`transcript replay: ${what} timed out`)), ms);
    }),
  ]).finally(() => clearTimeout(timer));
}

function openSocket(url) {
  return new Promise((resolve, reject) => {
    const ws = new WebSocket(url);
    ws.onerror = () => reject(new Error(`transcript replay: ${url} failed`));
    ws.onopen = () => resolve(ws);
  });
}

async function openControl(url, ms, record) {
  const ws = await openSocket(url);
  const pending = new Map();
  const recorded = new Map();
  const watchers = new Set();
  let ref = 0;
  ws.onmessage = (event) => {
    const data = JSON.parse(event.data);
    if (data.type === 'wire') {
      record(data.message);
      const key = JSON.stringify(data.message);
      recorded.set(key, (recorded.get(key) ?? 0) + 1);
      for (const watch of [...watchers]) watch();
      return;
    }
    const waiter = pending.get(data.ref);
    if (!waiter) return;
    pending.delete(data.ref);
    if (data.ok) waiter.resolve(data);
    else waiter.reject(new Error(`transcript replay: ${data.error}`));
  };
  ws.onclose = () => {
    for (const waiter of pending.values()) waiter.reject(new Error('transcript replay: control closed'));
    pending.clear();
  };
  return {
    take(key) {
      const n = recorded.get(key) ?? 0;
      if (n === 0) return false;
      if (n === 1) recorded.delete(key);
      else recorded.set(key, n - 1);
      return true;
    },
    watch(fn) {
      watchers.add(fn);
      return () => watchers.delete(fn);
    },
    request(data) {
      ref += 1;
      const at = ref;
      return within(
        new Promise((resolve, reject) => {
          pending.set(at, { resolve, reject });
          ws.send(JSON.stringify({ ...data, ref: at }));
        }),
        ms,
        data.type,
      );
    },
    close: () => ws.close(),
  };
}

class RawClient {
  #next = 1;
  #pending = new Map();

  static async open(url, wire) {
    return new RawClient(await openSocket(url), wire);
  }

  constructor(ws, wire) {
    this.ws = ws;
    this.events = [];
    const queue = [];
    const flush = () => {
      while (queue.length && wire.take(queue[0].key)) this.#deliver(queue.shift().msg);
    };
    wire.watch(flush);
    ws.onmessage = (event) => {
      const msg = JSON.parse(event.data);
      queue.push({ key: JSON.stringify(msg), msg });
      flush();
    };
    ws.onclose = () => {
      for (const call of this.#pending.values()) call.reject(new Error('raw socket closed'));
      this.#pending.clear();
    };
  }

  #deliver(msg) {
    if (msg.id === undefined) {
      this.events.push(msg);
      return;
    }
    const call = this.#pending.get(msg.id);
    if (!call) return;
    this.#pending.delete(msg.id);
    if (msg.error) call.reject(Object.assign(new Error(msg.error.message), { cdp: msg.error }));
    else call.resolve(msg.result);
  }

  send(method, params = {}, sessionId) {
    const id = this.#next;
    this.#next += 1;
    const msg = { id, method, params };
    if (sessionId) msg.sessionId = sessionId;
    return new Promise((resolve, reject) => {
      this.#pending.set(id, { resolve, reject });
      this.ws.send(JSON.stringify(msg));
    });
  }

  async close() {
    this.ws.close();
  }
}

let gate = Promise.resolve();

function exclusive(fn) {
  const run = gate.then(fn, fn);
  gate = run.catch(() => {});
  return run;
}

const routeScenario = (name) => name === 'event-routes.foreign-target' || name === 'event-routes.unrecorded-session';

const brief = (m) => {
  const p = m.params ?? {};
  const hint = p.frame?.url ?? p.context?.origin ?? p.targetInfo?.url ?? p.payload ?? p.args?.[0]?.value ?? p.message?.text ?? p.entry?.text ?? p.exceptionDetails?.text ?? '';
  return `${m.method}${m.sessionId ? ' on ' + m.sessionId : ''}${hint ? ' ' + String(hint).slice(0, 120) : ''}`;
};

const witnessed = (client, control) => ({
  get events() {
    return client.events;
  },
  async send(method, params, sessionId) {
    const answer = await Promise.allSettled([client.send(method, params, sessionId)]);
    await control.request({ type: 'sync' });
    if (answer[0].status === 'rejected') throw answer[0].reason;
    return answer[0].value;
  },
});

export function transcriptReplay(getLink, opts, settleScale = 1) {
  const ms = Math.round(20000 * settleScale);
  return async ({ name, side, seed, record }) => {
    const report = { name, side, steps: [], wire: [] };
    reports.push(report);
    const control = await openControl(opts.control, ms, (m) => {
      if (report.wire.length < 300) report.wire.push(`${m.id ?? ''} ${m.method ?? (m.error ? 'error' : 'reply')}${m.sessionId ? ' on ' + m.sessionId : ''}${m.result ? ' ' + JSON.stringify(m.result).slice(0, 160) : ''}`);
      record(m);
    });
    let client;
    let observer;
    let sessionId;
    let opened;
    let closed = false;
    const fail = (error) => {
      report.error = String(error?.message ?? error);
      throw error;
    };
    try {
      if (side === 'control') {
        opened = await control.request({ type: 'open', name, side, seed });
        client = await RawClient.open(opened.ws, control);
        ({ sessionId } = await within(client.send('Target.attachToTarget', { targetId: opened.targetId, flatten: true }), ms, 'attach'));
        observer = await RawClient.open(opened.ws + '?private=1', { take: () => true, watch: () => () => {} });
        await within(observer.send('Target.attachToTarget', { targetId: opened.targetId, flatten: true }), ms, 'private attach');
      } else {
        await exclusive(async () => {
          opened = await control.request({ type: 'open', name, side, seed });
          client = await CdpClient.open(getLink(), opts.browser);
          client.callTimeout = ms;
          ({ sessionId } = await within(client.send('Target.attachToTarget', { targetId: opened.targetId, flatten: true }), ms, 'attach'));
        });
      }
    } catch (error) {
      await client?.close().catch(() => {});
      await observer?.close().catch(() => {});
      await control.request({ type: 'close' }).catch(() => {});
      control.close();
      fail(error);
    }
    let rootDrain = false;
    const drainOnce = async () => {
      const before = (await control.request({ type: 'drains' })).drains.length;
      if (!rootDrain) {
        try {
          await within(client.send('Runtime.runIfWaitingForDebugger', {}, sessionId), ms, 'drain');
        } catch {
          rootDrain = true;
          report.rootDrain = true;
        }
      }
      if (rootDrain) await within(client.send('Target.getTargets', {}), ms, 'root drain');
      const { drains } = await control.request({ type: 'drains' });
      if (drains.length !== before + 1) throw new Error('transcript replay: the drain did not reach the backend');
      return drains.at(-1);
    };
    const drain = async () => {
      if (closed) return;
      if (side === 'control') {
        await drainOnce();
        return;
      }
      let last = await drainOnce();
      for (let round = 0; round < 40; round += 1) {
        const next = await drainOnce();
        if (next === last) return;
        last = next;
      }
      throw new Error('transcript replay: the guard kept sending its own commands');
    };
    const close = async () => {
      if (closed) return;
      closed = true;
      try {
        const shown = await control.request({ type: 'report' }).catch(() => ({}));
        report.commands = shown.commands;
        report.unhandled = shown.unhandled;
        report.events = client.events.map(brief);
      } finally {
        await client.close().catch(() => {});
        await observer?.close().catch(() => {});
        await control.request({ type: 'close' }).catch(() => {});
        control.close();
      }
    };
    try {
      let privateSessionId;
      for (let round = 0; round < 20 && !privateSessionId; round += 1) {
        await drain();
        ({ privateSessionId } = await control.request({ type: 'sessions' }));
      }
      if (!privateSessionId && name.startsWith('event-routes.')) throw new Error('transcript replay: no private backend session for the page');
      if (routeScenario(name)) {
        await within(client.send('Target.setDiscoverTargets', { discover: true }), ms, 'discover');
        await within(client.send('Target.setAutoAttach', { autoAttach: true, waitForDebuggerOnStart: false, flatten: true }), ms, 'auto-attach');
        await drain();
      }
      {
        const root = seed.frameTree.frame;
        await control.request({ type: 'emit', message: { sessionId, method: 'Page.frameNavigated', params: { frame: root, type: 'Navigation' } } });
        await drain();
      }
      report.sessions = { sessionId, privateSessionId, unknownSessionId: opened.unknownSessionId, popupSessionId: opened.popupSessionId };
      return {
        client: side === 'control' || opts.unsynced ? client : witnessed(client, control),
        sessionId,
        privateSessionId,
        unknownSessionId: opened.unknownSessionId,
        popupSessionId: opened.popupSessionId,
        emit: async (message) => {
          report.steps.push(brief(message));
          await control.request({ type: 'emit', message });
        },
        drain,
        stage: async (result) => {
          await control.request({ type: 'stage', result });
        },
        commit: async () => {
          await control.request({ type: 'commit' });
        },
        close,
      };
    } catch (error) {
      await close().catch(() => {});
      fail(error);
    }
  };
}
