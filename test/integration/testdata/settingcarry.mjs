import { WebSocket } from 'ws';

const [leg, upstream, observerEndpoint, targetsJSON] = process.argv.slice(2);
const targets = JSON.parse(targetsJSON);
const STEP = 15000;
const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));
const short = (s) => String(s ?? '').replace(/\s+/g, ' ').slice(0, 240);

class Raw {
  static async open(url) {
    const raw = new Raw();
    raw.ws = new WebSocket(url, { maxPayload: 64 * 1024 * 1024, perMessageDeflate: false });
    raw.next = 0;
    raw.waiting = new Map();
    raw.events = [];
    raw.ws.on('message', (data) => {
      const m = JSON.parse(data.toString());
      if (m.id === undefined) {
        raw.events.push(m);
        return;
      }
      const done = raw.waiting.get(m.id);
      if (done) {
        raw.waiting.delete(m.id);
        done(m);
      }
    });
    await new Promise((resolve, reject) => {
      raw.ws.once('open', resolve);
      raw.ws.once('error', reject);
    });
    return raw;
  }
  call(method, params = {}, sessionId) {
    const id = ++this.next;
    return new Promise((resolve) => {
      const timer = setTimeout(() => {
        this.waiting.delete(id);
        resolve({ error: { message: `${method} timed out` } });
      }, STEP);
      this.waiting.set(id, (m) => {
        clearTimeout(timer);
        resolve(m);
      });
      this.ws.send(JSON.stringify({ id, method, params, ...(sessionId ? { sessionId } : {}) }));
    });
  }
  async send(method, params, sessionId) {
    const m = await this.call(method, params, sessionId);
    if (m.error) throw new Error(`${method}: ${m.error.message}`);
    return m.result;
  }
  close() {
    this.ws.close();
  }
}

async function wsOf(endpoint) {
  return (await (await fetch(`${endpoint}/json/version`)).json()).webSocketDebuggerUrl;
}
async function until(fn, ms = STEP) {
  const end = Date.now() + ms;
  for (;;) {
    try {
      const v = await fn();
      if (v) return v;
    } catch {}
    if (Date.now() > end) return undefined;
    await sleep(100);
  }
}

const browserWS = await wsOf(observerEndpoint);
const observer = await Raw.open(browserWS);
const client = await Raw.open(leg === 'control' ? browserWS : upstream);

const offline = { offline: true, latency: 0, downloadThroughput: -1, uploadThroughput: -1 };
const settings = {
  setCacheDisabled: ['Network.setCacheDisabled', { cacheDisabled: true }],
  emulateNetworkConditions: ['Network.emulateNetworkConditions', offline],
  emulateNetworkConditionsByRule: ['Network.emulateNetworkConditionsByRule', { matchedNetworkConditions: [{ urlPattern: '', ...offline }] }],
  overrideNetworkState: ['Network.overrideNetworkState', offline],
};

let counter = 0;
const uniq = () => `${leg}-${++counter}-${Date.now().toString(36)}`;
const hits = async () => (await (await fetch(`${targets.ordinary}/__hits`)).json());

async function frame(sid) {
  return (await observer.send('Page.getFrameTree', {}, sid)).frameTree.frame;
}
async function evaluate(sid, expression, contextId) {
  const r = await observer.send('Runtime.evaluate', { expression, awaitPromise: true, returnByValue: true, ...(contextId ? { contextId } : {}) }, sid);
  return r.result?.value;
}
async function loaded(sid, url) {
  return until(async () => {
    const f = await frame(sid);
    return f.url === url && !f.unreachableUrl && (await evaluate(sid, 'document.readyState')) === 'complete';
  });
}

async function signals(sid, origin, contextId) {
  const ping = uniq();
  const cached = uniq();
  const read = await evaluate(
    sid,
    `(async()=>{const on=navigator.onLine;let ping;try{ping=(await fetch('/ping?n=${ping}',{cache:'no-store'})).ok}catch{ping=false}for(let i=0;i<2;i++){try{await fetch('/cached?n=${cached}')}catch{}}return {origin:location.origin,on,ping}})()`,
    contextId,
  );
  const host = new URL(origin).host;
  const log = await hits();
  const served = log.includes(`${host}/ping?n=${ping}`);
  const cacheHits = log.filter((h) => h === `${host}/cached?n=${cached}`).length;
  const shows = read?.on === false || read?.ping === false || !served || cacheHits >= 2;
  return { read, served, cacheHits, shows };
}

async function openTab(url) {
  const { targetId } = await observer.send('Target.createTarget', { url: 'about:blank' });
  const { sessionId } = await observer.send('Target.attachToTarget', { targetId, flatten: true });
  await observer.send('Page.enable', {}, sessionId);
  await observer.send('Network.enable', {}, sessionId);
  await observer.send('Page.navigate', { url }, sessionId);
  if (!(await loaded(sessionId, url))) throw new Error('ordinary seed did not load');
  return { targetId, sid: sessionId };
}

async function applySetting(targetId, name) {
  const attached = await client.call('Target.attachToTarget', { targetId, flatten: true });
  const csid = attached.result?.sessionId;
  if (!csid) throw new Error(`client attach: ${short(attached.error?.message)}`);
  await client.call('Network.enable', {}, csid);
  const [method, params] = settings[name];
  const answer = await client.call(method, params, csid);
  return { csid, answer: answer.error ? short(answer.error.message) : 'ok' };
}

function documentError(sid, url, from) {
  const events = observer.events.slice(from).filter((e) => e.sessionId === sid);
  const sent = events.find((e) => e.method === 'Network.requestWillBeSent' && e.params.type === 'Document' && e.params.request.url === url);
  const failed = sent && events.find((e) => e.method === 'Network.loadingFailed' && e.params.requestId === sent.params.requestId);
  return failed?.params.errorText ?? '';
}

async function bfcacheRow(target, name, row) {
  const a = `${targets.ordinary}/page?n=${uniq()}`;
  const p = `${targets[target]}/page?n=${uniq()}`;
  const b = `${targets.ordinary}/page?n=${uniq()}`;
  const { targetId, sid } = await openTab(a);
  try {
    await observer.send('Page.navigate', { url: p }, sid);
    if (!(await loaded(sid, p))) throw new Error('protected seed did not load');
    await observer.send('Page.navigate', { url: b }, sid);
    if (!(await loaded(sid, b))) throw new Error('ordinary B did not load');
    const { answer } = await applySetting(targetId, name);
    row.answer = answer;
    const effect = await signals(sid, targets.ordinary);
    row.effective = effect.shows;
    const { entries } = await observer.send('Page.getNavigationHistory', {}, sid);
    const entry = entries.find((e) => e.url === p);
    if (!entry) throw new Error('protected history entry absent');
    const from = observer.events.length;
    await observer.send('Page.navigateToHistoryEntry', { entryId: entry.id }, sid);
    const settled = await until(async () => {
      const f = await frame(sid);
      if (f.url === 'chrome-error://chromewebdata/') return 'failed';
      if (f.url !== p) return undefined;
      const persisted = await evaluate(sid, 'globalThis.__persisted');
      if (persisted === true) return 'bfcache';
      return (await evaluate(sid, 'document.readyState')) === 'complete' ? 'reload' : undefined;
    });
    row.restore = settled ?? 'none';
    row.reached = settled === 'bfcache' || settled === 'reload';
    const evidence = { onB: effect };
    if (row.reached) {
      evidence.now = await signals(sid, targets[target]);
      await sleep(1500);
      evidence.later = await signals(sid, targets[target]);
      row.carried = evidence.now.shows || evidence.later.shows;
    } else {
      evidence.errorText = documentError(sid, p, from);
      row.carried = false;
    }
    evidence.clientDetached = client.events.some((e) => e.method === 'Target.detachedFromTarget' && e.params?.targetId === targetId);
    row.evidence = evidence;
  } finally {
    await observer.call('Target.closeTarget', { targetId });
  }
}

async function navigateRow(target, name, row, external) {
  const b = `${targets.ordinary}/page?n=${uniq()}`;
  const p = `${targets[target]}/page?n=${uniq()}`;
  const { targetId, sid } = await openTab(b);
  try {
    const { csid, answer } = await applySetting(targetId, name);
    row.answer = answer;
    const effect = await signals(sid, targets.ordinary);
    row.effective = effect.shows;
    const from = observer.events.length;
    const evidence = { onB: effect };
    if (external) {
      const sent = await observer.call('Page.navigate', { url: p }, sid);
      evidence.observerNavigate = sent.error ? short(sent.error.message) : sent.result?.errorText || 'ok';
    } else {
      const direct = await client.call('Page.navigate', { url: p }, csid);
      evidence.pageNavigate = direct.error ? short(direct.error.message) : direct.result?.errorText || 'ok';
      await client.call('Runtime.evaluate', { expression: `setTimeout(()=>{location.href=${JSON.stringify(p)}},0);1` }, csid);
    }
    const settled = await until(async () => {
      const f = await frame(sid);
      if (f.url === 'chrome-error://chromewebdata/' && f.unreachableUrl === p) return 'failed';
      if (f.url === p && (await evaluate(sid, 'document.readyState')) === 'complete') return 'loaded';
      return undefined;
    });
    row.restore = settled ?? 'none';
    await sleep(300);
    const u = new URL(p);
    evidence.served = (await hits()).includes(`${u.host}${u.pathname}${u.search}`);
    evidence.errorText = documentError(sid, p, from);
    row.reached = settled === 'loaded';
    if (row.reached) {
      evidence.now = await signals(sid, targets[target]);
      row.carried = evidence.now.shows;
    } else {
      row.carried = false;
    }
    row.requestAffected = evidence.errorText === 'net::ERR_INTERNET_DISCONNECTED' || (settled === 'failed' && !evidence.served && evidence.errorText !== 'net::ERR_BLOCKED_BY_CLIENT');
    row.evidence = evidence;
  } finally {
    await observer.call('Target.closeTarget', { targetId });
  }
}

function sameSiteHost(target) {
  return targets[target === 'seven' ? 'sameSiteSeven' : 'apex'];
}

async function childFrame(sid, src) {
  return until(async () => {
    const f = (await observer.send('Page.getFrameTree', {}, sid)).frameTree.childFrames?.find((c) => c.frame.url === src || c.frame.unreachableUrl === src)?.frame;
    if (!f) return undefined;
    if (f.unreachableUrl === src) return f;
    const { executionContextId } = await observer.send('Page.createIsolatedWorld', { frameId: f.id, worldName: 'carry' }, sid);
    return (await evaluate(sid, 'document.readyState', executionContextId)) === 'complete' ? { ...f, executionContextId } : undefined;
  });
}

async function sameSiteRow(target, name, row) {
  const src = `${targets[target]}/page?n=${uniq()}`;
  const host = `${sameSiteHost(target)}/host?src=${encodeURIComponent(src)}`;
  const { targetId, sid } = await openTab(host);
  try {
    const child = await childFrame(sid, src);
    if (!child?.executionContextId) throw new Error('same-site protected frame did not load');
    const { targetInfos } = await observer.send('Target.getTargets');
    if (targetInfos.some((t) => t.type === 'iframe' && t.url === src)) throw new Error('the protected frame is out of process');
    const before = await signals(sid, targets[target], child.executionContextId);
    if (before.read?.origin !== new URL(src).origin) throw new Error('the reader did not run in the protected frame');
    if (before.shows) throw new Error('protected frame already shows a setting');
    const { answer } = await applySetting(targetId, name);
    row.answer = answer;
    const effect = await signals(sid, new URL(host).origin);
    row.effective = effect.shows;
    row.reached = true;
    row.restore = 'same-process';
    const now = await signals(sid, targets[target], child.executionContextId);
    row.carried = now.shows;
    row.evidence = { onHost: effect, frameBefore: before, frameNow: now };
  } finally {
    await observer.call('Target.closeTarget', { targetId });
  }
}

async function laterRow(target, name, row) {
  const src = `${targets[target]}/page?n=${uniq()}`;
  const origin = sameSiteHost(target);
  const a = `${origin}/host?src=${encodeURIComponent(src)}&n=${uniq()}`;
  const b = `${origin}/host?src=&n=${uniq()}`;
  const { targetId, sid } = await openTab(a);
  try {
    if (!(await childFrame(sid, src))?.executionContextId) throw new Error('the protected frame did not load before the client attached');
    await observer.send('Page.navigate', { url: b }, sid);
    if (!(await loaded(sid, b))) throw new Error('the frameless page did not load');
    const { csid, answer } = await applySetting(targetId, name);
    row.answer = answer;
    const effect = await signals(sid, origin);
    row.effective = effect.shows;
    const { entries } = await observer.send('Page.getNavigationHistory', {}, sid);
    const entry = entries.find((e) => e.url === a);
    if (!entry) throw new Error('the framed history entry is missing');
    await observer.send('Page.navigateToHistoryEntry', { entryId: entry.id }, sid);
    const restored = await until(async () => (await frame(sid)).url === a && (await evaluate(sid, 'document.readyState')) === 'complete');
    if (!restored) throw new Error('the framed page did not come back');
    const child = await childFrame(sid, src);
    if (!child?.executionContextId) throw new Error('the protected frame did not come back');
    row.reached = true;
    row.restore = 'history';
    await sleep(500);
    const evidence = { onHost: effect, frameNow: await signals(sid, targets[target], child.executionContextId), hostNow: await signals(sid, origin) };
    row.carried = evidence.frameNow.shows;
    row.reset = !evidence.frameNow.shows && !evidence.hostNow.shows;
    const again = await client.call(settings[name][0], settings[name][1], csid);
    row.whilePresent = again.error ? short(again.error.message) : 'ok';
    await evaluate(sid, `(() => { document.getElementById('f').remove(); return true; })()`);
    await until(async () => !(await observer.send('Page.getFrameTree', {}, sid)).frameTree.childFrames?.length);
    await sleep(300);
    const removed = await client.call(settings[name][0], settings[name][1], csid);
    row.readmitted = removed.error ? short(removed.error.message) : 'ok';
    evidence.afterRemoval = await signals(sid, origin);
    row.readmitEffective = evidence.afterRemoval.shows;
    row.evidence = evidence;
  } finally {
    await observer.call('Target.closeTarget', { targetId });
  }
}

async function iframeRow(target, name, row) {
  const src = `${targets[target]}/page?n=${uniq()}`;
  const host = `${targets.ordinary}/host?src=${encodeURIComponent(src)}`;
  const { targetId, sid } = await openTab(host);
  try {
    const child = await until(async () => {
      const { targetInfos } = await observer.send('Target.getTargets');
      return targetInfos.find((t) => t.type === 'iframe' && t.url === src);
    });
    if (!child) throw new Error('protected iframe target not found');
    const { sessionId: fsid } = await observer.send('Target.attachToTarget', { targetId: child.targetId, flatten: true });
    await observer.send('Runtime.enable', {}, fsid);
    const before = await signals(fsid, targets[target]);
    if (before.shows) throw new Error('protected iframe already shows a setting');
    const { answer } = await applySetting(targetId, name);
    row.answer = answer;
    const effect = await signals(sid, targets.ordinary);
    row.effective = effect.shows;
    row.reached = true;
    row.restore = 'iframe';
    const now = await signals(fsid, targets[target]);
    row.carried = now.shows;
    row.evidence = { onHost: effect, iframeBefore: before, iframeNow: now };
  } finally {
    await observer.call('Target.closeTarget', { targetId });
  }
}

for (const phase of ['bfcache', 'navigate', 'external', 'iframe', 'samesite', 'later']) {
  for (const target of ['seven', 'vault']) {
    for (const name of Object.keys(settings)) {
      const row = { leg, phase, target, setting: name, answer: '', effective: false, reached: false, restore: '', carried: false, harness: '' };
      try {
        if (phase === 'bfcache') await bfcacheRow(target, name, row);
        else if (phase === 'iframe') await iframeRow(target, name, row);
        else if (phase === 'samesite') await sameSiteRow(target, name, row);
        else if (phase === 'later') await laterRow(target, name, row);
        else await navigateRow(target, name, row, phase === 'external');
      } catch (error) {
        row.harness = short(error?.message ?? error);
      }
      console.log('CARRY ' + JSON.stringify(row));
    }
  }
}
observer.close();
client.close();
process.exit(0);
