import { WebSocket } from 'ws';

const [upstream, observerEndpoint, ordinary, seven] = process.argv.slice(2);
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

class Raw {
  static async open(url) {
    const raw = new Raw();
    raw.ws = new WebSocket(url, { maxPayload: 64 * 1024 * 1024, perMessageDeflate: false });
    raw.next = 0;
    raw.waiting = new Map();
    raw.events = [];
    raw.ws.on('message', (data) => {
      const m = JSON.parse(data.toString());
      if (m.id === undefined) raw.events.push(m);
      else raw.waiting.get(m.id)?.(m);
    });
    await new Promise((res, rej) => {
      raw.ws.once('open', res);
      raw.ws.once('error', rej);
    });
    return raw;
  }
  call(method, params = {}, sessionId, ms = 15000) {
    const id = ++this.next;
    return new Promise((resolve) => {
      const t = setTimeout(() => resolve({ error: { message: 'timeout' } }), ms);
      this.waiting.set(id, (m) => {
        clearTimeout(t);
        resolve(m);
      });
      this.ws.send(JSON.stringify({ id, method, params, ...(sessionId ? { sessionId } : {}) }));
    });
  }
}
const until = async (fn, ms = 10000) => {
  const end = Date.now() + ms;
  for (;;) {
    const v = await fn();
    if (v) return v;
    if (Date.now() > end) return undefined;
    await sleep(50);
  }
};

const version = await (await fetch(`${observerEndpoint}/json/version`)).json();
const observer = await Raw.open(version.webSocketDebuggerUrl);
const client = await Raw.open(upstream);

async function run(name, answer, pattern) {
  const tag = `${name}-${Date.now().toString(36)}`;
  const start = `${ordinary}/doc?n=${tag}-start`;
  const routed = `${ordinary}/doc?n=${tag}-routed`;
  const row = { name, answer };
  const { result } = await observer.call('Target.createTarget', { url: start });
  const targetId = result.targetId;
  try {
    const obs = (await observer.call('Target.attachToTarget', { targetId, flatten: true })).result.sessionId;
    await observer.call('Page.enable', {}, obs);
    await observer.call('Network.enable', {}, obs);
    const frame = async () => (await observer.call('Page.getFrameTree', {}, obs)).result?.frameTree?.frame;
    await until(async () => (await frame())?.url === start);
    const sid = (await client.call('Target.attachToTarget', { targetId, flatten: true })).result?.sessionId;
    await client.call('Page.enable', {}, sid);
    await client.call('Fetch.enable', { patterns: [{ urlPattern: pattern === 'all' ? '*' : `${ordinary}/doc?n=*routed*` }] }, sid);
    const answered = new Set();
    let stop = false;
    const pump = (async () => {
      while (!stop) {
        for (const e of client.events) {
          if (e.sessionId !== sid || e.method !== 'Fetch.requestPaused' || answered.has(e.params.requestId)) continue;
          answered.add(e.params.requestId);
          if (e.params.request.url === routed) {
            if (answer === 'reject') {
              const r = await client.call('Fetch.fulfillRequest', { requestId: e.params.requestId, responseCode: 200, responseHeaders: [{ name: 'Content-Type', value: 'text/html' }], body: '%%not base64%%' }, sid);
              row.fulfilError = r.error?.message ?? '';
              await client.call('Fetch.continueRequest', { requestId: e.params.requestId }, sid);
            } else if (answer === 'fulfill') await client.call('Fetch.fulfillRequest', { requestId: e.params.requestId, responseCode: 200, responseHeaders: [{ name: 'Content-Type', value: 'text/html' }], body: Buffer.from('<title>routed</title>').toString('base64') }, sid);
            else await client.call('Fetch.continueRequest', { requestId: e.params.requestId }, sid);
          } else {
            await client.call('Fetch.continueRequest', { requestId: e.params.requestId }, sid);
          }
        }
        await sleep(20);
      }
    })();
    await client.call('Page.navigate', { url: routed }, sid);
    row.routed = Boolean(await until(async () => (await frame())?.url === routed));
    const hop = `${seven}/nowhere?n=${tag}-hop`;
    const from = observer.events.length;
    const t0 = Date.now();
    const r = await observer.call('Runtime.evaluate', { expression: `fetch(${JSON.stringify(hop)}, {mode:'no-cors', cache:'no-store'}).then(()=>'resolved',(e)=>'rejected')`, awaitPromise: true, returnByValue: true }, obs, 12000);
    row.ms = Date.now() - t0;
    row.settled = r.result?.result?.value ?? r.error?.message;
    const events = observer.events.slice(from).filter((e) => e.sessionId === obs);
    const sent = events.find((e) => e.method === 'Network.requestWillBeSent' && e.params.request.url === hop);
    const failed = sent && events.find((e) => e.method === 'Network.loadingFailed' && e.params.requestId === sent.params.requestId);
    row.errorText = failed?.params.errorText ?? '';
    row.tag = tag;
    stop = true;
    await pump;
  } catch (e) {
    row.harness = String(e);
  } finally {
    await observer.call('Target.closeTarget', { targetId });
  }
  console.log('FULFILLED ' + JSON.stringify(row));
}

await run('fulfilled', 'fulfill', 'navigation');
await run('fulfilled-all', 'fulfill', 'all');
await run('continued', 'continue', 'navigation');
await run('continued-all', 'continue', 'all');
await run('fulfil-rejected', 'reject', 'navigation');

async function openFramed(name, fulfilled, plain) {
  const tag = `${name}-${Date.now().toString(36)}`;
  const start = `${ordinary}/doc?n=${tag}-start`;
  const { result } = await observer.call('Target.createTarget', { url: start });
  const targetId = result.targetId;
  const obs = (await observer.call('Target.attachToTarget', { targetId, flatten: true })).result.sessionId;
  await observer.call('Page.enable', {}, obs);
  await observer.call('Network.enable', {}, obs);
  await until(async () => (await observer.call('Page.getFrameTree', {}, obs)).result?.frameTree?.frame?.url === start);
  const sid = (await client.call('Target.attachToTarget', { targetId, flatten: true })).result?.sessionId;
  await client.call('Fetch.enable', { patterns: [{ urlPattern: `${ordinary}/doc?n=*routed*` }] }, sid);
  let seen = client.events.length;
  let stop = false;
  const pump = (async () => {
    while (!stop) {
      const batch = client.events.slice(seen);
      seen += batch.length;
      await Promise.all(batch.filter((e) => e.sessionId === sid && e.method === 'Fetch.requestPaused').map((e) => client.call('Fetch.fulfillRequest', { requestId: e.params.requestId, responseCode: 200, responseHeaders: [{ name: 'Content-Type', value: 'text/html' }], body: Buffer.from('<title>routed</title>').toString('base64') }, sid)));
      if (batch.length === 0) await sleep(10);
    }
  })();
  const add = (urls) => `Promise.all(${JSON.stringify(urls)}.map((u) => new Promise((res) => { const f = document.createElement('iframe'); f.onload = res; f.src = u; document.body.appendChild(f); })))`;
  for (let i = 0; i < fulfilled; i += 50) {
    const urls = Array.from({ length: Math.min(50, fulfilled - i) }, (_, j) => `${ordinary}/doc?n=${tag}-routed-${i + j}`);
    await observer.call('Runtime.evaluate', { expression: add(urls), awaitPromise: true }, obs, 20000);
  }
  if (plain) await observer.call('Runtime.evaluate', { expression: add([`${ordinary}/doc?n=${tag}-plain`]), awaitPromise: true }, obs, 20000);
  const titles = (await observer.call('Runtime.evaluate', { expression: `Array.from(frames).filter((w) => w.document.title === 'routed').length`, returnByValue: true }, obs)).result?.result?.value;
  const rows = [];
  return {
    async check(row, index) {
      const hop = `${seven}/nowhere?n=${tag}-${row}-hop`;
      const from = observer.events.length;
      const t0 = Date.now();
      const r = await observer.call('Runtime.evaluate', { expression: `frames[${index}].fetch(${JSON.stringify(hop)}, {mode:'no-cors', cache:'no-store'}).then(()=>'resolved',(e)=>'rejected')`, awaitPromise: true, returnByValue: true }, obs, 12000);
      const events = observer.events.slice(from).filter((e) => e.sessionId === obs);
      const sent = events.find((e) => e.method === 'Network.requestWillBeSent' && e.params.request.url === hop);
      const failed = sent && events.find((e) => e.method === 'Network.loadingFailed' && e.params.requestId === sent.params.requestId);
      rows.push({ name: row, routed: titles === fulfilled, frames: titles, ms: Date.now() - t0, settled: r.result?.result?.value ?? r.error?.message, errorText: failed?.params.errorText ?? '', tag: `${tag}-${row}` });
    },
    async close() {
      stop = true;
      await pump;
      await observer.call('Target.closeTarget', { targetId });
      await sleep(500);
      for (const row of rows) console.log('FULFILLED ' + JSON.stringify(row));
    },
  };
}

async function framed(fn) {
  try {
    await fn();
  } catch (e) {
    console.log('FULFILLED ' + JSON.stringify({ name: 'framed', harness: String(e) }));
  }
}

await framed(async () => {
  const gone = await openFramed('departed', 900, false);
  await gone.close();
  const live = await openFramed('live-only', 200, true);
  await live.check('live-only-network', 200);
  await live.check('live-only-fulfilled', 0);
  await live.close();
});
await framed(async () => {
  const first = await openFramed('saturated-a', 600, false);
  const second = await openFramed('saturated-b', 600, false);
  await first.check('saturated-first', 0);
  await second.check('saturated-last', 599);
  await second.close();
  await first.close();
});
process.exit(0);
