import { WebSocket } from 'ws';

const [upstream, observerEndpoint, ordinary, seven, only] = process.argv.slice(2);
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

class Raw {
  static async open(url) {
    const raw = new Raw();
    raw.ws = new WebSocket(url, { maxPayload: 64 * 1024 * 1024, perMessageDeflate: false });
    raw.next = 0;
    raw.waiting = new Map();
    raw.events = [];
    raw.listeners = new Set();
    raw.ws.on('message', (data) => {
      const m = JSON.parse(data.toString());
      if (m.id === undefined) {
        raw.events.push(m);
        for (const fn of raw.listeners) fn(m);
      } else raw.waiting.get(m.id)?.(m);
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
        this.waiting.delete(id);
        resolve(m);
      });
      this.ws.send(JSON.stringify({ id, method, params, ...(sessionId ? { sessionId } : {}) }));
    });
  }
  next_(match, ms = 5000) {
    return new Promise((resolve) => {
      const t = setTimeout(() => {
        this.listeners.delete(fn);
        resolve(undefined);
      }, ms);
      const fn = (m) => {
        if (!match(m)) return;
        clearTimeout(t);
        this.listeners.delete(fn);
        resolve(m);
      };
      this.listeners.add(fn);
    });
  }
}
const until = async (fn, ms = 10000) => {
  const end = Date.now() + ms;
  for (;;) {
    const v = await fn();
    if (v) return v;
    if (Date.now() > end) return undefined;
    await sleep(25);
  }
};

const version = await (await fetch(`${observerEndpoint}/json/version`)).json();
const observer = await Raw.open(version.webSocketDebuggerUrl);
const client = await Raw.open(upstream);

async function open(tag) {
  const start = `${ordinary}/doc?n=${tag}-start`;
  const { result } = await observer.call('Target.createTarget', { url: start });
  const targetId = result.targetId;
  const obs = (await observer.call('Target.attachToTarget', { targetId, flatten: true })).result.sessionId;
  await observer.call('Page.enable', {}, obs);
  await observer.call('Network.enable', {}, obs);
  const frame = async () => (await observer.call('Page.getFrameTree', {}, obs)).result?.frameTree?.frame;
  await until(async () => (await frame())?.url === start);
  const sid = (await client.call('Target.attachToTarget', { targetId, flatten: true })).result?.sessionId;
  return { targetId, obs, sid, frame };
}

async function hop(obs, tag) {
  const url = `${seven}/nowhere?n=${tag}-hop`;
  const from = observer.events.length;
  const r = await observer.call('Runtime.evaluate', { expression: `fetch(${JSON.stringify(url)}, {mode:'no-cors', cache:'no-store'}).then(()=>'resolved',(e)=>'rejected')`, awaitPromise: true, returnByValue: true }, obs, 12000);
  const events = observer.events.slice(from).filter((e) => e.sessionId === obs);
  const sent = events.find((e) => e.method === 'Network.requestWillBeSent' && e.params.request.url === url);
  const failed = sent && events.find((e) => e.method === 'Network.loadingFailed' && e.params.requestId === sent.params.requestId);
  return { settled: r.result?.result?.value ?? r.error?.message, errorText: failed?.params.errorText ?? '' };
}

async function continueResponse(count) {
  const tag = `cr-${Date.now().toString(36)}`;
  const row = { name: 'continue-response', tag, count };
  const t = await open(tag);
  try {
    await client.call('Network.enable', {}, t.sid);
    await client.call('Fetch.enable', { patterns: [{ urlPattern: `${ordinary}/doc?n=${tag}-nav-*`, requestStage: 'Response' }] }, t.sid);
    let responseStage = 0;
    let other = 0;
    const answer = (m) => {
      if (m.sessionId !== t.sid || m.method !== 'Fetch.requestPaused') return;
      if (m.params.responseStatusCode !== undefined && m.params.resourceType === 'Document') {
        responseStage++;
        client.call('Fetch.continueResponse', { requestId: m.params.requestId }, t.sid);
      } else {
        other++;
        client.call('Fetch.continueRequest', { requestId: m.params.requestId }, t.sid);
      }
    };
    client.listeners.add(answer);
    let last = '';
    let navigated = 0;
    for (let i = 0; i < count; i++) {
      last = `${ordinary}/doc?n=${tag}-nav-${i}`;
      const r = await observer.call('Page.navigate', { url: last }, t.obs);
      if (r.error || r.result?.errorText) break;
      navigated++;
    }
    client.listeners.delete(answer);
    row.navigated = navigated;
    row.responseStage = responseStage;
    row.other = other;
    row.committed = Boolean(await until(async () => (await t.frame())?.url === last));
    await client.call('Fetch.disable', {}, t.sid);
    Object.assign(row, await hop(t.obs, tag));
  } catch (e) {
    row.harness = String(e);
  } finally {
    await observer.call('Target.closeTarget', { targetId: t.targetId });
  }
  console.log('RETIRE ' + JSON.stringify(row));
}

async function disableCycles(count) {
  const tag = `dis-${Date.now().toString(36)}`;
  const row = { name: 'disable', tag, count, sealed: 0, enabled: 0, paused: 0, disabled: 0, landed: 0 };
  const t = await open(tag);
  try {
    for (let i = 0; i < count; i++) {
      const failed = `${seven}/retire/${tag}-${i}`;
      await observer.call('Page.navigate', { url: failed }, t.obs);
      const sealed = await until(async () => {
        const f = await t.frame();
        return f?.url === 'chrome-error://chromewebdata/' && f.unreachableUrl === failed;
      }, 5000);
      if (!sealed) break;
      row.sealed++;
      const on = await client.call('Fetch.enable', { patterns: [{ urlPattern: '*' }] }, t.sid);
      if (on.error) {
        row.enableError = on.error.message;
        break;
      }
      row.enabled++;
      const dest = `${ordinary}/doc?n=${tag}-d-${i}`;
      const pause = client.next_((m) => m.sessionId === t.sid && m.method === 'Fetch.requestPaused' && m.params.request?.url === dest, 4000);
      const nav = client.call('Page.navigate', { url: dest }, t.sid);
      if (await pause) row.paused++;
      else row.firstMissing ??= i;
      const off = await client.call('Fetch.disable', {}, t.sid);
      if (off.error) {
        row.disableError = off.error.message;
        break;
      }
      row.disabled++;
      await nav;
      if (await until(async () => (await t.frame())?.url === dest, 5000)) row.landed++;
      else break;
    }
  } catch (e) {
    row.harness = String(e);
  } finally {
    await observer.call('Target.closeTarget', { targetId: t.targetId });
  }
  console.log('RETIRE ' + JSON.stringify(row));
}

if (!only || only === 'continue-response') await continueResponse(1100);
if (!only || only === 'disable') await disableCycles(270);
process.exit(0);
