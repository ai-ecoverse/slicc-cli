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
process.exit(0);
