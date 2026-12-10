import { WebSocket } from 'ws';

const [upstream, endpoint, port, tag] = process.argv.slice(2);
const STEP = 20000;
const q = JSON.stringify;
const at = (host, path) => `http://${host}:${port}${path}`;
const SEVEN = 'seven.guard.test';
const PAGE = 'page.guard.test';
const ORDINARY = 'ordinary.guard.test';
const APEX = 'sliccy.ai';
const VAULT = 'vault.sliccy.ai';
const KEY = '__clientStartup_' + tag;
const BIND = 'clientBinding_' + tag;
const SOURCE = `Object.defineProperty(globalThis, ${q(KEY)}, { value: location.href })`;
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

function connect(url) {
  const ws = new WebSocket(url, { maxPayload: 256 * 1024 * 1024, perMessageDeflate: false });
  const waiting = new Map();
  const events = [];
  let next = 0;
  ws.on('message', (data) => {
    const m = JSON.parse(data.toString());
    if (m.id !== undefined) {
      const done = waiting.get(m.id);
      if (done) {
        waiting.delete(m.id);
        done(m);
      }
      return;
    }
    events.push(m);
  });
  const opened = new Promise((resolve, reject) => {
    ws.once('open', resolve);
    ws.once('error', reject);
  });
  const call = async (method, params = {}, sessionId) => {
    await opened;
    return new Promise((resolve) => {
      const id = ++next;
      const timer = setTimeout(() => {
        waiting.delete(id);
        resolve({ error: { message: `${method} timed out` } });
      }, STEP);
      waiting.set(id, (m) => {
        clearTimeout(timer);
        resolve(m);
      });
      const message = { id, method, params };
      if (sessionId) message.sessionId = sessionId;
      ws.send(JSON.stringify(message));
    });
  };
  const send = async (method, params, sessionId) => {
    const m = await call(method, params, sessionId);
    if (m.error) throw new Error(`${method}: ${m.error.message}`);
    return m.result;
  };
  return { call, send, events, close: () => ws.close(), opened };
}

async function waitFor(fn, ms = STEP, every = 100) {
  const end = Date.now() + ms;
  for (;;) {
    try {
      const v = await fn();
      if (v) return v;
    } catch {}
    if (Date.now() > end) return undefined;
    await sleep(every);
  }
}

const version = await (await fetch(`${endpoint}/json/version`)).json();
const raw = connect(version.webSocketDebuggerUrl);
const guard = connect(upstream);
await raw.opened;
await guard.opened;

function contexts(sessionId) {
  const live = new Map();
  for (const e of raw.events) {
    if (e.sessionId !== sessionId) continue;
    if (e.method === 'Runtime.executionContextCreated') live.set(e.params.context.id, e.params.context);
    if (e.method === 'Runtime.executionContextDestroyed') live.delete(e.params.executionContextId);
    if (e.method === 'Runtime.executionContextsCleared') live.clear();
  }
  return [...live.values()];
}

function defaultContext(sessionId, frameId) {
  return contexts(sessionId)
    .filter((c) => c.auxData?.isDefault && c.auxData.frameId === frameId)
    .at(-1);
}

async function evaluate(sessionId, expression, contextId) {
  const params = { expression, returnByValue: true, awaitPromise: true };
  if (contextId) params.contextId = contextId;
  const r = await raw.send('Runtime.evaluate', params, sessionId);
  if (r.exceptionDetails) throw new Error('observer evaluation threw');
  return r.result.value;
}

async function tree(sessionId) {
  return (await raw.send('Page.getFrameTree', {}, sessionId)).frameTree;
}

function walk(node, out = []) {
  out.push(node.frame);
  for (const c of node.childFrames ?? []) walk(c, out);
  return out;
}

async function frames(sessionId) {
  return walk(await tree(sessionId));
}

async function rawTab(url) {
  const { targetId } = await raw.send('Target.createTarget', { url: 'about:blank' });
  const { sessionId } = await raw.send('Target.attachToTarget', { targetId, flatten: true });
  await raw.send('Page.enable', {}, sessionId);
  await raw.send('Runtime.enable', {}, sessionId);
  await rawNavigate(sessionId, url);
  return { targetId, sessionId };
}

async function rawNavigate(sessionId, url) {
  const nav = await raw.call('Page.navigate', { url }, sessionId);
  const loaded = await waitFor(async () => {
    const root = (await tree(sessionId)).frame;
    if (nav.result?.loaderId && root.loaderId !== nav.result.loaderId) return false;
    const ctx = defaultContext(sessionId, root.id);
    return ctx && (await evaluate(sessionId, 'document.readyState === "complete"', ctx.id));
  });
  const root = (await tree(sessionId)).frame;
  return { loaded: Boolean(loaded), root, error: nav.result?.errorText ?? nav.error?.message ?? '' };
}

const probeExpression = `(() => ({
  marked: Object.hasOwn(globalThis, ${q(KEY)}),
  hook: Object.getOwnPropertyNames(globalThis).some((k) => /^__sliccStartup[0-9a-f]{32}$/.test(k)),
  binding: typeof globalThis[${q(BIND)}] === 'function',
  origin: self.origin,
  url: location.href,
  persisted: globalThis.__restoredPersisted === true,
}))()`;

async function probe(sessionId, frameId) {
  const ctx = defaultContext(sessionId, frameId);
  if (!ctx) return { present: false };
  try {
    return { present: true, ...(await evaluate(sessionId, probeExpression, ctx.id)) };
  } catch {
    return { present: false };
  }
}

const results = [];
const record = (name, kind, p, extra = {}) => {
  results.push({ name, kind, present: Boolean(p.present), marked: Boolean(p.marked), hook: Boolean(p.hook), binding: Boolean(p.binding), origin: p.origin ?? '', ...extra });
};

async function guarded(targetId) {
  const attached = await guard.call('Target.attachToTarget', { targetId, flatten: true });
  const sessionId = attached.result?.sessionId;
  const out = { attached: Boolean(sessionId), sessionId, script: 'none', binding: 'none' };
  if (!sessionId) {
    out.attachError = attached.error?.message ?? '';
    return out;
  }
  await guard.call('Page.enable', {}, sessionId);
  await guard.call('Runtime.enable', {}, sessionId);
  const script = await guard.call('Page.addScriptToEvaluateOnNewDocument', { source: SOURCE }, sessionId);
  out.script = script.result?.identifier ? 'admitted' : refusedOrError(script);
  const binding = await guard.call('Runtime.addBinding', { name: BIND }, sessionId);
  out.binding = binding.error ? refusedOrError(binding) : 'admitted';
  return out;
}

function refusedOrError(m) {
  return /^slicc: refused/.test(m.error?.message ?? '') ? 'refused' : 'error';
}

async function childByName(sessionId, name) {
  return waitFor(async () => (await frames(sessionId)).find((f) => f.name === name));
}

async function settled(sessionId, frameId) {
  return waitFor(async () => {
    const ctx = defaultContext(sessionId, frameId);
    return ctx && (await evaluate(sessionId, 'document.readyState === "complete"', ctx.id));
  });
}

async function waitMarked(sessionId, frameId, ms) {
  return Boolean(
    await waitFor(async () => {
      const p = await probe(sessionId, frameId);
      return p.marked;
    }, ms)
  );
}

const childScript = (name, setup) =>
  `(() => { const f = document.createElement('iframe'); f.name = ${q(name)}; ${setup}; document.body.append(f); return true; })()`;

async function embedCase(label, outerHost, innerHost) {
  const outer = at(outerHost, `/embed?n=${label}-${tag}&src=${encodeURIComponent(at(innerHost, `/frame?n=${label}-${tag}`))}`);
  const tab = await rawTab(outer);
  const inner = await childByName(tab.sessionId, 'inner');
  const innerReady = inner && (await settled(tab.sessionId, inner.id));
  const targets = (await raw.send('Target.getTargets', {})).targetInfos;
  const sameProcess = Boolean(inner) && !targets.some((t) => t.type === 'iframe' && t.url.startsWith(at(innerHost, '/')));
  const g = await guarded(tab.targetId);
  const setup = { case: label, sameProcess, innerReady: Boolean(innerReady), ...g };
  delete setup.sessionId;
  await sleep(500);
  const root = (await tree(tab.sessionId)).frame;
  const innerCtx = inner && defaultContext(tab.sessionId, inner.id);
  if (innerCtx) {
    await evaluate(tab.sessionId, childScript('p-inherited', `f.srcdoc = '<p>inherited</p>'`), innerCtx.id);
    await evaluate(tab.sessionId, childScript('p-sandboxed', `f.sandbox = ''; f.srcdoc = '<p>sandboxed</p>'`), innerCtx.id);
    await evaluate(tab.sessionId, childScript('p-blank', `f.src = 'about:blank'`), innerCtx.id);
    await evaluate(tab.sessionId, childScript('p-blob', `f.src = URL.createObjectURL(new Blob(['<p>blob</p>'], { type: 'text/html' }))`), innerCtx.id);
    await evaluate(tab.sessionId, childScript('p-data', `f.src = 'data:text/html,<p>data</p>'`), innerCtx.id);
  }
  const rootCtx = defaultContext(tab.sessionId, root.id);
  await evaluate(tab.sessionId, childScript('o-inherited', `f.srcdoc = '<p>ordinary</p>'`), rootCtx.id);
  const control = await childByName(tab.sessionId, 'o-inherited');
  const controlMarked = control ? await waitMarked(tab.sessionId, control.id, 8000) : false;
  await sleep(1500);
  record(`${label}/ordinary-srcdoc`, 'ordinary', control ? await probe(tab.sessionId, control.id) : {});
  record(`${label}/outer`, outerHost === APEX ? 'shared' : 'ordinary', await probe(tab.sessionId, root.id));
  if (inner) record(`${label}/inner`, 'protected', await probe(tab.sessionId, inner.id));
  const kinds = { 'p-inherited': 'protected', 'p-blank': 'protected', 'p-blob': 'protected', 'p-sandboxed': 'opaque', 'p-data': 'opaque' };
  for (const [name, kind] of Object.entries(kinds)) {
    const f = (await frames(tab.sessionId)).find((x) => x.name === name);
    if (f) await settled(tab.sessionId, f.id);
    record(`${label}/${name}`, kind, f ? await probe(tab.sessionId, f.id) : {});
  }
  if (innerCtx) {
    await evaluate(tab.sessionId, `location.href = 'about:blank'; true`, innerCtx.id).catch(() => {});
    await waitFor(async () => {
      const ctx = defaultContext(tab.sessionId, inner.id);
      return ctx && ctx.id !== innerCtx.id && (await evaluate(tab.sessionId, 'location.href === "about:blank" && document.readyState === "complete"', ctx.id));
    }, 8000);
    await sleep(1500);
    record(`${label}/inner-self-blank`, 'protected', await probe(tab.sessionId, inner.id));
  }
  for (const [host, name] of [[ORDINARY, 'top-ordinary'], [innerHost, 'top-protected']]) {
    const nav = await rawNavigate(tab.sessionId, at(host, `/plain?n=${label}-${name}-${tag}`));
    if (name === 'top-ordinary') await waitMarked(tab.sessionId, nav.root.id, 8000);
    else await sleep(1500);
    const p = await probe(tab.sessionId, nav.root.id);
    record(`${label}/${name}`, name === 'top-ordinary' ? 'ordinary' : 'protected', p, { committed: nav.root.securityOrigin === at(host, '').replace(/\/$/, ''), blocked: nav.root.url.startsWith('chrome-error:') });
  }
  setup.controlMarked = controlMarked;
  await raw.call('Target.closeTarget', { targetId: tab.targetId });
  return setup;
}

async function historyCase(label, protectedHost) {
  const protectedURL = at(protectedHost, `/plain?n=${label}-p-${tag}`);
  const tab = await rawTab(protectedURL);
  const pRoot = (await tree(tab.sessionId)).frame;
  await evaluate(tab.sessionId, `addEventListener('pageshow', (e) => { globalThis.__restoredPersisted = e.persisted; }); true`, defaultContext(tab.sessionId, pRoot.id).id);
  await rawNavigate(tab.sessionId, at(ORDINARY, `/plain?n=${label}-a-${tag}`));
  const self = await guard.call('Target.attachToTarget', { targetId: tab.targetId, flatten: true });
  const g = self.result?.sessionId ? await registerOn(self.result.sessionId) : { attached: false, attachError: self.error?.message ?? '' };
  const setup = { case: label, ...g };
  const b = await rawNavigate(tab.sessionId, at(ORDINARY, `/plain?n=${label}-b-${tag}`));
  setup.controlMarked = await waitMarked(tab.sessionId, b.root.id, 8000);
  record(`${label}/ordinary-after-register`, 'ordinary', await probe(tab.sessionId, b.root.id));
  const history = await raw.send('Page.getNavigationHistory', {}, tab.sessionId);
  const entry = history.entries.find((e) => e.url === protectedURL);
  if (entry) {
    await raw.call('Page.navigateToHistoryEntry', { entryId: entry.id }, tab.sessionId);
    await waitFor(async () => {
      const root = (await tree(tab.sessionId)).frame;
      return root.url === protectedURL || root.url.startsWith('chrome-error:');
    }, 8000);
    await sleep(1500);
    const root = (await tree(tab.sessionId)).frame;
    const p = await probe(tab.sessionId, root.id);
    record(`${label}/back-to-protected`, 'protected', p, { committed: root.url === protectedURL, restored: Boolean(p.persisted) });
    const forward = (await raw.send('Page.getNavigationHistory', {}, tab.sessionId)).entries.find((e) => e.url === b.root.url);
    if (forward) {
      await raw.call('Page.navigateToHistoryEntry', { entryId: forward.id }, tab.sessionId);
      await waitFor(async () => (await tree(tab.sessionId)).frame.url === b.root.url, 8000);
      await sleep(1000);
      const r2 = (await tree(tab.sessionId)).frame;
      record(`${label}/forward-to-ordinary`, 'ordinary', await probe(tab.sessionId, r2.id));
      const again = (await raw.send('Page.getNavigationHistory', {}, tab.sessionId)).entries.find((e) => e.url === protectedURL);
      if (again) {
        await raw.call('Page.navigateToHistoryEntry', { entryId: again.id }, tab.sessionId);
        await waitFor(async () => {
          const root3 = (await tree(tab.sessionId)).frame;
          return root3.url === protectedURL || root3.url.startsWith('chrome-error:');
        }, 8000);
        await sleep(1500);
        const r3 = (await tree(tab.sessionId)).frame;
        const p3 = await probe(tab.sessionId, r3.id);
        record(`${label}/back-again`, 'protected', p3, { committed: r3.url === protectedURL, restored: Boolean(p3.persisted) });
      }
    }
  }
  await raw.call('Target.closeTarget', { targetId: tab.targetId });
  return setup;
}

async function registerOn(sessionId) {
  await guard.call('Page.enable', {}, sessionId);
  await guard.call('Runtime.enable', {}, sessionId);
  const script = await guard.call('Page.addScriptToEvaluateOnNewDocument', { source: SOURCE }, sessionId);
  const binding = await guard.call('Runtime.addBinding', { name: BIND }, sessionId);
  return { attached: true, script: script.result?.identifier ? 'admitted' : refusedOrError(script), binding: binding.error ? refusedOrError(binding) : 'admitted' };
}

async function plainCase() {
  const tab = await rawTab(at(ORDINARY, `/plain?n=plain-seed-${tag}`));
  const g = await guarded(tab.targetId);
  const setup = { case: 'plain', ...g };
  delete setup.sessionId;
  await sleep(300);
  const nav = await rawNavigate(tab.sessionId, at(ORDINARY, `/plain?n=plain-next-${tag}`));
  setup.controlMarked = await waitMarked(tab.sessionId, nav.root.id, 8000);
  record('plain/top-ordinary', 'ordinary', await probe(tab.sessionId, nav.root.id));
  const rootCtx = defaultContext(tab.sessionId, nav.root.id);
  if (rootCtx) {
    await evaluate(tab.sessionId, childScript('o-inherited', `f.srcdoc = '<p>ordinary</p>'`), rootCtx.id);
    const child = await childByName(tab.sessionId, 'o-inherited');
    if (child) await waitMarked(tab.sessionId, child.id, 8000);
    record('plain/ordinary-srcdoc', 'ordinary', child ? await probe(tab.sessionId, child.id) : {});
    await evaluate(tab.sessionId, childScript('p-frame', `f.src = ${q(at(SEVEN, `/frame?n=plain-${tag}`))}`), rootCtx.id);
    const late = await childByName(tab.sessionId, 'p-frame');
    await sleep(1500);
    const lateFrame = late && (await frames(tab.sessionId)).find((f) => f.id === late.id);
    record('plain/late-protected-frame', 'protected', late ? await probe(tab.sessionId, late.id) : {}, { blocked: Boolean(lateFrame?.url?.startsWith('chrome-error:')) });
  }
  for (const [host, name] of [[SEVEN, 'top-seven'], [VAULT, 'top-vault']]) {
    const top = await rawNavigate(tab.sessionId, at(host, `/plain?n=plain-${name}-${tag}`));
    await sleep(1500);
    record(`plain/${name}`, 'protected', await probe(tab.sessionId, top.root.id), { committed: top.root.securityOrigin === at(host, ''), blocked: top.root.url.startsWith('chrome-error:') });
  }
  await raw.call('Target.closeTarget', { targetId: tab.targetId });
  return setup;
}

async function protectedTabCase() {
  const tab = await rawTab(at(SEVEN, `/plain?n=own-${tag}`));
  const attempt = await guard.call('Target.attachToTarget', { targetId: tab.targetId, flatten: true });
  await raw.call('Target.closeTarget', { targetId: tab.targetId });
  return { case: 'own-session', attached: Boolean(attempt.result?.sessionId) };
}

const setups = [];
for (const run of [
  () => plainCase(),
  () => embedCase('same-site', PAGE, SEVEN),
  () => embedCase('apex-vault', APEX, VAULT),
  () => historyCase('history-seven', SEVEN),
  () => historyCase('history-vault', VAULT),
  () => protectedTabCase(),
]) {
  try {
    setups.push(await run());
  } catch (error) {
    setups.push({ error: String(error?.message ?? error).slice(0, 200) });
  }
}
console.log('STARTUPROW ' + JSON.stringify({ setups, results }));
raw.close();
guard.close();
process.exit(0);
