import { WebSocket } from 'ws';

const [upstream, observerEndpoint, ordinary, seven] = process.argv.slice(2);
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const log = (...a) => console.log('PROBE', ...a.map((v) => (typeof v === 'string' ? v : JSON.stringify(v))));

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
  call(method, params = {}, sessionId) {
    const id = ++this.next;
    return new Promise((resolve) => {
      const t = setTimeout(() => resolve({ error: { message: 'timeout' } }), 20000);
      this.waiting.set(id, (m) => {
        clearTimeout(t);
        resolve(m);
      });
      this.ws.send(JSON.stringify({ id, method, params, ...(sessionId ? { sessionId } : {}) }));
    });
  }
}
const until = async (fn, ms = 8000) => {
  const end = Date.now() + ms;
  for (;;) {
    const v = await fn();
    if (v) return v;
    if (Date.now() > end) return undefined;
    await sleep(100);
  }
};
const brief = (e) => ({ m: e.method, url: e.params?.request?.url ?? e.params?.frame?.url ?? e.params?.targetInfo?.url, type: e.params?.resourceType ?? e.params?.type, id: e.params?.requestId, net: e.params?.networkId });

const version = await (await fetch(`${observerEndpoint}/json/version`)).json();
const observer = await Raw.open(version.webSocketDebuggerUrl);
const client = await Raw.open(upstream);
const start = `${ordinary}/doc?n=probe-start`;
const { result: created } = await observer.call('Target.createTarget', { url: start });
const targetId = created.targetId;
const { result: oa } = await observer.call('Target.attachToTarget', { targetId, flatten: true });
const obs = oa.sessionId;
await observer.call('Page.enable', {}, obs);
await observer.call('Network.enable', {}, obs);
const frame = async () => (await observer.call('Page.getFrameTree', {}, obs)).result?.frameTree?.frame;
await until(async () => (await frame())?.url === start);
const ca = await client.call('Target.attachToTarget', { targetId, flatten: true });
const sid = ca.result?.sessionId;
log('attach', ca.error ?? 'ok');
log('page.enable', (await client.call('Page.enable', {}, sid)).error ?? 'ok');
log('network.enable', (await client.call('Network.enable', {}, sid)).error ?? 'ok');
const failed = `${seven}/nowhere?n=probe`;
await observer.call('Runtime.evaluate', { expression: `setTimeout(()=>{location.href=${JSON.stringify(failed)}},0);1` }, obs);
log('sealed', Boolean(await until(async () => (await frame())?.unreachableUrl === failed)));
await sleep(500);
log('fetch.enable', (await client.call('Fetch.enable', { patterns: [{ urlPattern: '*' }], handleAuthRequests: true }, sid)).error ?? 'ok');
for (const [i, url] of [`${ordinary}/doc?n=probe-one`, `${ordinary}/doc?n=probe-two`].entries()) {
  const from = client.events.length;
  const nav = client.call('Page.navigate', { url }, sid);
  const pause = await until(() => client.events.slice(from).find((e) => e.method === 'Fetch.requestPaused' && e.params.request?.url === url));
  log(`round${i}.events`, client.events.slice(from).filter((e) => e.sessionId === sid && /^(Fetch|Network\.requestWillBeSent|Page\.frameNavigated|Page\.frameStartedNavigating)/.test(e.method)).map(brief));
  if (!pause) {
    log(`round${i}.nopause`, await Promise.race([nav, sleep(3000).then(() => 'pending')]));
    break;
  }
  const body = Buffer.from(`<title>probe-${i}</title>`).toString('base64');
  log(`round${i}.fulfill`, (await client.call('Fetch.fulfillRequest', { requestId: pause.params.requestId, responseCode: 200, body }, sid)).error ?? 'ok');
  log(`round${i}.nav`, await nav);
  log(`round${i}.frame`, Boolean(await until(async () => (await frame())?.url === url)));
  log(`round${i}.title`, (await client.call('Runtime.evaluate', { expression: 'document.title', returnByValue: true }, sid)).result?.result?.value);
  if (i === 0) {
    const f2 = client.events.length;
    const r = await observer.call('Runtime.evaluate', { expression: `fetch(${JSON.stringify(failed + '&hop')}, {mode:'no-cors', cache:'no-store'}).then(()=>true,()=>false)`, awaitPromise: true, returnByValue: true }, obs);
    log('hop', r.result?.result?.value, client.events.slice(f2).filter((e) => e.sessionId === sid).map(brief).slice(0, 20));
  }
}
log('fetch.disable', (await client.call('Fetch.disable', {}, sid)).error ?? 'ok');

async function hop(label, osid, csid, url) {
  const of = observer.events.length;
  const cf = client.events.length;
  const t0 = Date.now();
  const r = await observer.call('Runtime.evaluate', { expression: `fetch(${JSON.stringify(url)}, {mode:'no-cors', cache:'no-store'}).then(()=>true,(e)=>String(e))`, awaitPromise: true, returnByValue: true }, osid);
  const net = observer.events.slice(of).filter((e) => e.sessionId === osid && e.method.startsWith('Network.')).map((e) => [e.method, e.params.errorText ?? e.params.type ?? '']);
  log(label, { value: r.result?.result?.value, error: r.error?.message, ms: Date.now() - t0, net: net.slice(0, 12), client: client.events.slice(cf).filter((e) => e.sessionId === csid).map(brief).slice(0, 12) });
}

async function tab(url) {
  const { result } = await observer.call('Target.createTarget', { url });
  const { result: a } = await observer.call('Target.attachToTarget', { targetId: result.targetId, flatten: true });
  await observer.call('Page.enable', {}, a.sessionId);
  await observer.call('Network.enable', {}, a.sessionId);
  await until(async () => (await observer.call('Page.getFrameTree', {}, a.sessionId)).result?.frameTree?.frame?.url === url);
  const c = await client.call('Target.attachToTarget', { targetId: result.targetId, flatten: true });
  return { targetId: result.targetId, osid: a.sessionId, csid: c.result?.sessionId };
}

log('fetch.reenable', (await client.call('Fetch.enable', { patterns: [{ urlPattern: '*' }], handleAuthRequests: true }, sid)).error ?? 'ok');
await hop('hop.recovered.again', obs, sid, failed + '&again');
await client.call('Fetch.disable', {}, sid);
await hop('hop.recovered.nofetch', obs, sid, failed + '&nofetch');

const plain = await tab(`${ordinary}/doc?n=probe-plain`);
log('plain.fetch', (await client.call('Fetch.enable', { patterns: [{ urlPattern: '*' }], handleAuthRequests: true }, plain.csid)).error ?? 'ok');
await hop('hop.plain', plain.osid, plain.csid, `${seven}/nowhere?n=plain`);
await client.call('Fetch.disable', {}, plain.csid);
await hop('hop.plain.nofetch', plain.osid, plain.csid, `${seven}/nowhere?n=plain-nofetch`);

const locked = await tab(`${ordinary}/doc?n=probe-locked`);
await observer.call('Runtime.evaluate', { expression: `setTimeout(()=>{location.href=${JSON.stringify(seven + '/nowhere?n=locked')}},0);1` }, locked.osid);
await until(async () => (await observer.call('Page.getFrameTree', {}, locked.osid)).result?.frameTree?.frame?.unreachableUrl === seven + '/nowhere?n=locked');
const back = `${ordinary}/doc?n=probe-locked-back`;
await observer.call('Page.navigate', { url: back }, locked.osid);
await until(async () => (await observer.call('Page.getFrameTree', {}, locked.osid)).result?.frameTree?.frame?.url === back);
log('locked.fetch', (await client.call('Fetch.enable', { patterns: [{ urlPattern: '*' }], handleAuthRequests: true }, locked.csid)).error ?? 'ok');
await hop('hop.locked', locked.osid, locked.csid, `${seven}/nowhere?n=locked-hop`);
process.exit(0);
