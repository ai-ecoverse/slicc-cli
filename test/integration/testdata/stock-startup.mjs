import { createServer } from 'node:http';
import { chromium } from 'playwright-core';
import puppeteer from 'puppeteer-core';
import { WebSocket, WebSocketServer } from 'ws';

const [upstream, ordinaryBase, rawEndpoint] = process.argv.slice(2);
const STEP = 30000;
const LIMIT = 64 * 1024 * 1024;

function openUpstream() {
  const ws = new WebSocket(upstream, { maxPayload: LIMIT, perMessageDeflate: false });
  const queue = [];
  const send = (text) => {
    if (ws.readyState === WebSocket.OPEN) ws.send(text);
    else if (ws.readyState === WebSocket.CONNECTING) queue.push(text);
  };
  ws.on('open', () => {
    for (const text of queue.splice(0)) ws.send(text);
  });
  return { ws, send };
}

function browserSocket(client) {
  const { ws, send } = openUpstream();
  ws.on('message', (data) => {
    if (client.readyState === WebSocket.OPEN) client.send(data.toString());
  });
  ws.on('close', () => client.close(1011));
  ws.on('error', () => client.terminate());
  client.on('message', (data) => send(data.toString()));
  client.on('close', () => ws.close());
}

async function shortCall(method, params) {
  const { ws, send } = openUpstream();
  try {
    return await new Promise((resolve, reject) => {
      const timer = setTimeout(() => reject(new Error(`${method} timed out`)), STEP);
      ws.on('message', (data) => {
        const message = JSON.parse(data.toString());
        if (message.id !== 1) return;
        clearTimeout(timer);
        if (message.error) reject(new Error(message.error.message));
        else resolve(message.result);
      });
      ws.on('error', (error) => {
        clearTimeout(timer);
        reject(error);
      });
      send(JSON.stringify({ id: 1, method, params }));
    });
  } finally {
    ws.close();
  }
}

async function discovery(req, res) {
  const host = req.headers.host;
  const url = new URL(req.url, `http://${host}`);
  if (url.pathname === '/json/version' || url.pathname === '/json/version/') {
    const version = await shortCall('Browser.getVersion', {});
    res.writeHead(200, { 'content-type': 'application/json' });
    res.end(JSON.stringify({ Browser: version.product, 'Protocol-Version': version.protocolVersion, 'User-Agent': version.userAgent, 'V8-Version': version.jsVersion, 'WebKit-Version': '', webSocketDebuggerUrl: `ws://${host}/devtools/browser/stock` }));
    return;
  }
  res.writeHead(404);
  res.end('missing');
}

const proxy = createServer((req, res) => {
  discovery(req, res).catch((error) => {
    res.writeHead(500);
    res.end(String(error?.message ?? error));
  });
});
const wss = new WebSocketServer({ noServer: true, maxPayload: LIMIT, perMessageDeflate: false });
proxy.on('upgrade', (req, socket, head) => {
  wss.handleUpgrade(req, socket, head, (client) => browserSocket(client));
});
await new Promise((resolve) => proxy.listen(0, '127.0.0.1', resolve));
const endpoint = `http://127.0.0.1:${proxy.address().port}`;

const results = [];
const page = (n) => new URL(`/plain?n=${n}`, ordinaryBase).href;

function bounded(promise) {
  let timer;
  return Promise.race([promise, new Promise((_, reject) => { timer = setTimeout(() => reject(new Error('timed out')), STEP); })]).finally(() => clearTimeout(timer));
}

async function check(name, fn) {
  try {
    const { ok, detail } = await bounded(fn());
    results.push({ name, ok: Boolean(ok), detail: String(detail ?? '') });
  } catch (error) {
    const message = String(error?.message ?? error);
    results.push({ name, ok: false, detail: /slicc: refused/.test(message) ? 'refused' : message.split('\n')[0].slice(0, 160) });
  }
}

const covered = (n) => new URL(`/covered?n=${n}`, ordinaryBase).href;
const leaked = (text) => typeof text === 'string' && /__sliccStartup/.test(text);
const leakKind = (text) => (text.startsWith('((name') ? 'gate' : text.startsWith('Object.getOwnPropertyDescriptor') ? 'lookup' : 'other');

function rawBrowser() {
  return (async () => {
    const version = await (await fetch(`${rawEndpoint}/json/version`)).json();
    const ws = new WebSocket(version.webSocketDebuggerUrl, { maxPayload: LIMIT, perMessageDeflate: false });
    await new Promise((resolve, reject) => {
      ws.once('open', resolve);
      ws.once('error', reject);
    });
    const waiting = new Map();
    const events = [];
    let next = 0;
    ws.on('message', (data) => {
      const m = JSON.parse(data.toString());
      if (m.id === undefined) return void events.push(m);
      waiting.get(m.id)?.(m);
      waiting.delete(m.id);
    });
    const send = (method, params = {}, sessionId) =>
      new Promise((resolve) => {
        const id = ++next;
        waiting.set(id, resolve);
        ws.send(JSON.stringify({ id, method, params, ...(sessionId ? { sessionId } : {}) }));
      });
    return { send, events, close: () => ws.close() };
  })();
}

async function sourcesProbe(browser) {
  const raw = await rawBrowser();
  const p = await browser.newPage();
  const client = p._client();
  const parsed = [];
  const paused = [];
  const out = { clientParsed: 0, clientSources: 0, pauses: 0, pauseFrames: 0, pauseScopes: 0, precise: 0, bestEffort: 0 };
  const onParsed = (e) => parsed.push(e.scriptId);
  const onPaused = (e) => paused.push(e);
  client.on('Debugger.scriptParsed', onParsed);
  client.on('Debugger.paused', onPaused);
  try {
    await check('puppeteer start-up sources stay private', async () => {
      const target = p.target()._targetId;
      const { result } = await raw.send('Target.attachToTarget', { targetId: target, flatten: true });
      const rs = result.sessionId;
      await raw.send('Debugger.enable', {}, rs);
      await raw.send('Debugger.setSkipAllPauses', { skip: true }, rs);
      await client.send('Debugger.enable');
      await client.send('Profiler.enable');
      await client.send('Profiler.startPreciseCoverage', { callCount: true, detailed: true });
      await p.evaluateOnNewDocument('debugger; globalThis.__ppSources = location.href;');
      const url = covered('pp-sources');
      const gates = new Set();
      const pauseScripts = [];
      const loading = p.goto(url, { waitUntil: 'load' });
      const resumer = setInterval(() => {
        const e = paused.shift();
        if (!e) return;
        out.pauses++;
        (async () => {
          for (const f of e.callFrames) {
            pauseScripts.push(f.location.scriptId);
            for (const scope of f.scopeChain ?? []) {
              if (!scope.object?.objectId || scope.type === 'global') continue;
              const props = await client.send('Runtime.getProperties', { objectId: scope.object.objectId, ownProperties: true }).catch(() => undefined);
              if (props?.result?.some((x) => x.name === 'secret')) out.pauseScopes++;
            }
          }
          await client.send('Debugger.resume').catch(() => {});
        })();
      }, 50);
      await loading.finally(() => clearInterval(resumer));
      const ran = await p.evaluate(() => globalThis.__ppSources);
      for (const e of raw.events.filter((x) => x.sessionId === rs && x.method === 'Debugger.scriptParsed')) {
        const r = await raw.send('Debugger.getScriptSource', { scriptId: e.params.scriptId }, rs);
        const text = r.result?.scriptSource;
        if (leaked(text) || text === 'function(s,o){"use strict";this(s,o)}' || text === '(function(s,o){"use strict";this(s,o)})') gates.add(e.params.scriptId);
      }
      out.pauseFrames = pauseScripts.filter((id) => gates.has(id)).length;
      for (const id of parsed) {
        if (!gates.has(id)) continue;
        out.clientParsed++;
        const r = await client.send('Debugger.getScriptSource', { scriptId: id }).catch(() => undefined);
        if (leaked(r?.scriptSource)) out.clientSources++;
      }
      for (const id of gates) {
        const r = await client.send('Debugger.getScriptSource', { scriptId: id }).catch(() => undefined);
        if (leaked(r?.scriptSource)) out.clientSources++;
      }
      const rows = async (method) => {
        const r = await client.send(method).catch((error) => ({ error: String(error?.message ?? error) }));
        if (r.error) return /slicc: refused/.test(r.error) ? 'refused' : 'error';
        out[method + 'Rows'] = r.result.length;
        return r.result.filter((row) => gates.has(row.scriptId)).length;
      };
      out.precise = await rows('Profiler.takePreciseCoverage');
      out.bestEffort = await rows('Profiler.getBestEffortCoverage');
      await client.send('Profiler.stopPreciseCoverage').catch(() => {});
      await raw.send('Target.detachFromTarget', { sessionId: rs });
      out.gates = gates.size;
      out.ran = ran === url;
      const none = (v) => v === 0 || v === 'refused';
      const clean = [out.clientParsed, out.clientSources, out.pauseFrames, out.pauseScopes, out.precise, out.bestEffort].every(none);
      return { ok: clean && out.ran && out.gates > 0, detail: JSON.stringify(out) };
    });
  } finally {
    client.off('Debugger.scriptParsed', onParsed);
    client.off('Debugger.paused', onPaused);
    await p.close();
    raw.close();
  }
}

async function puppeteerCoverage(browser) {
  const p = await browser.newPage();
  const raw = p._client();
  const parsed = [];
  const note = (e) => parsed.push(e);
  raw.on('Debugger.scriptParsed', note);
  try {
    await check('puppeteer start-up script with JS coverage', async () => {
      await p.evaluateOnNewDocument(() => {
        globalThis.__ppCovered = location.href;
      });
      await p.coverage.startJSCoverage({ reportAnonymousScripts: true });
      const url = covered('pp-coverage');
      await p.goto(url, { waitUntil: 'load' });
      const ran = await p.evaluate(() => globalThis.__ppCovered);
      const used = await p.evaluate(() => inlineUsed() + externalUsed());
      let exposed = false;
      const kinds = [];
      for (const e of parsed) {
        const r = await raw.send('Debugger.getScriptSource', { scriptId: e.scriptId }).catch(() => undefined);
        if (leaked(r?.scriptSource)) {
          exposed = true;
          kinds.push(leakKind(r.scriptSource));
        }
      }
      const entries = await p.coverage.stopJSCoverage();
      const fixture = ['/covered', '/external.js'].filter((path) => entries.some((e) => new URL(e.url || 'about:blank', ordinaryBase).pathname === path && e.text?.length)).length;
      exposed ||= entries.some((e) => leaked(e.text) || leaked(e.url));
      return { ok: ran === url && used === 33 && fixture === 2 && !exposed, detail: `ran=${ran === url} used=${used} fixture=${fixture}/2 exposed=${exposed} kinds=${kinds.join('+')} parsed=${parsed.length}` };
    });
  } finally {
    raw.off('Debugger.scriptParsed', note);
    await p.close();
  }
}

async function playwrightCoverage(browser) {
  const context = await browser.newContext();
  try {
    await check('playwright start-up script with JS coverage', async () => {
      await context.addInitScript(() => {
        globalThis.__pwCovered = location.href;
      });
      const p = await context.newPage();
      await p.coverage.startJSCoverage({ reportAnonymousScripts: true });
      const url = covered('pw-coverage');
      await p.goto(url, { waitUntil: 'load' });
      const ran = await p.evaluate(() => globalThis.__pwCovered);
      const used = await p.evaluate(() => inlineUsed() + externalUsed());
      const entries = await p.coverage.stopJSCoverage();
      const fixture = ['/covered', '/external.js'].filter((path) => entries.some((e) => new URL(e.url || 'about:blank', ordinaryBase).pathname === path && e.source?.length)).length;
      const exposed = entries.some((e) => leaked(e.source) || leaked(e.url));
      return { ok: ran === url && used === 33 && fixture === 2 && !exposed, detail: `ran=${ran === url} used=${used} fixture=${fixture}/2 exposed=${exposed}` };
    });
  } finally {
    await context.close();
  }
}

async function playwright() {
  const browser = await chromium.connectOverCDP(endpoint, { timeout: STEP });
  try {
    const context = await browser.newContext();
    await check('playwright context.addInitScript', async () => {
      await context.addInitScript(() => {
        globalThis.__pwContextInit = 'ctx:' + location.href;
      });
      const p = await context.newPage();
      const url = page('pw-context');
      await p.goto(url, { waitUntil: 'load' });
      const got = await p.evaluate(() => globalThis.__pwContextInit);
      await p.close();
      return { ok: got === 'ctx:' + url, detail: got };
    });
    const p = await context.newPage();
    await check('playwright page.addInitScript', async () => {
      await p.addInitScript({ content: 'globalThis.__pwPageInit = location.href' });
      const url = page('pw-page');
      await p.goto(url, { waitUntil: 'load' });
      const got = await p.evaluate(() => globalThis.__pwPageInit);
      return { ok: got === url, detail: got };
    });
    await check('playwright page.exposeBinding current document', async () => {
      await p.exposeBinding('pwAdd', (source, a, b) => a + b);
      const got = await p.evaluate(() => globalThis.pwAdd(1, 1));
      return { ok: got === 2, detail: got };
    });
    await check('playwright page.exposeBinding next document', async () => {
      await p.goto(page('pw-binding'), { waitUntil: 'load' });
      const got = await p.evaluate(() => globalThis.pwAdd(2, 3));
      return { ok: got === 5, detail: got };
    });
    await check('playwright context.exposeFunction new page', async () => {
      await context.exposeFunction('pwMul', (a, b) => a * b);
      const q = await context.newPage();
      await q.goto(page('pw-function'), { waitUntil: 'load' });
      const got = await q.evaluate(() => globalThis.pwMul(3, 4));
      await q.close();
      return { ok: got === 12, detail: got };
    });
    await check('playwright evaluate without start-up scripts', async () => {
      const fresh = await browser.newContext();
      const q = await fresh.newPage();
      await q.goto(page('pw-plain'), { waitUntil: 'load' });
      const got = await q.evaluate(() => 6 * 7);
      await fresh.close();
      return { ok: got === 42, detail: got };
    });
    await check('playwright start-up script with route and offline on one page', async () => {
      const ctx = await browser.newContext();
      try {
        await ctx.addInitScript(() => {
          globalThis.__pwNet = location.href;
        });
        const q = await ctx.newPage();
        const routed = page('pw-net-routed');
        await q.route(routed, (route) => route.fulfill({ status: 200, contentType: 'text/html', body: '<title>routed</title>' }));
        await q.goto(routed, { waitUntil: 'load' });
        const first = await q.evaluate(() => [document.title, globalThis.__pwNet]);
        await q.unroute(routed);
        await ctx.setOffline(true);
        const offline = await q.goto(page('pw-net-offline')).then(() => 'loaded', () => 'rejected');
        await ctx.setOffline(false);
        const plain = page('pw-net-plain');
        await q.goto(plain, { waitUntil: 'load' });
        const last = await q.evaluate(() => globalThis.__pwNet);
        return { ok: first[0] === 'routed' && first[1] === routed && offline === 'rejected' && last === plain, detail: JSON.stringify([first, offline, last]) };
      } finally {
        await ctx.close();
      }
    });
    await context.close();
    await playwrightCoverage(browser);
  } finally {
    await browser.close().catch(() => {});
  }
}

async function puppeteerRow() {
  const browser = await puppeteer.connect({ browserURL: endpoint, protocolTimeout: STEP });
  try {
    const p = await browser.newPage();
    let script;
    await check('puppeteer evaluateOnNewDocument', async () => {
      script = await p.evaluateOnNewDocument(() => {
        globalThis.__ppInit = location.href;
      });
      const url = page('pp-init');
      await p.goto(url, { waitUntil: 'load' });
      const got = await p.evaluate(() => globalThis.__ppInit);
      return { ok: got === url, detail: got };
    });
    await check('puppeteer removeScriptToEvaluateOnNewDocument', async () => {
      if (!script) return { ok: false, detail: 'no script' };
      await p.removeScriptToEvaluateOnNewDocument(script.identifier);
      await p.goto(page('pp-removed'), { waitUntil: 'load' });
      const got = await p.evaluate(() => typeof globalThis.__ppInit);
      return { ok: got === 'undefined', detail: got };
    });
    await check('puppeteer exposeFunction current document', async () => {
      await p.exposeFunction('ppAdd', (a, b) => a + b);
      const got = await p.evaluate(() => globalThis.ppAdd(1, 1));
      return { ok: got === 2, detail: got };
    });
    await check('puppeteer exposeFunction next document', async () => {
      await p.goto(page('pp-function'), { waitUntil: 'load' });
      const got = await p.evaluate(() => globalThis.ppAdd(2, 3));
      return { ok: got === 5, detail: got };
    });
    await check('puppeteer evaluate without start-up scripts', async () => {
      const q = await browser.newPage();
      await q.goto(page('pp-plain'), { waitUntil: 'load' });
      const got = await q.evaluate(() => 6 * 7);
      await q.close();
      return { ok: got === 42, detail: got };
    });
    await check('puppeteer start-up script with interception, cache and offline on one page', async () => {
      const q = await browser.newPage();
      try {
        await q.evaluateOnNewDocument(() => {
          globalThis.__ppNet = location.href;
        });
        await q.setCacheEnabled(false);
        const routed = page('pp-net-routed');
        let intercepting = true;
        const handler = (req) => {
          if (!intercepting) return;
          if (req.url() === routed) req.respond({ status: 200, contentType: 'text/html', body: '<title>responded</title>' });
          else req.continue();
        };
        q.on('request', handler);
        await q.setRequestInterception(true);
        await q.goto(routed, { waitUntil: 'load' });
        const first = await q.evaluate(() => [document.title, globalThis.__ppNet]);
        intercepting = false;
        q.off('request', handler);
        await q.setRequestInterception(false);
        await q.setOfflineMode(true);
        const offline = await q.goto(page('pp-net-offline')).then(() => 'loaded', () => 'rejected');
        await q.setOfflineMode(false);
        await q.setCacheEnabled(true);
        const plain = page('pp-net-plain');
        await q.goto(plain, { waitUntil: 'load' });
        const last = await q.evaluate(() => globalThis.__ppNet);
        return { ok: first[0] === 'responded' && first[1] === routed && offline === 'rejected' && last === plain, detail: JSON.stringify([first, offline, last]) };
      } finally {
        await q.close();
      }
    });
    await p.close();
    await puppeteerCoverage(browser);
    await sourcesProbe(browser);
  } finally {
    await browser.disconnect();
  }
}

try {
  await playwright();
} catch (error) {
  results.push({ name: 'playwright', ok: false, detail: String(error?.message ?? error).split('\n')[0].slice(0, 160) });
}
try {
  await puppeteerRow();
} catch (error) {
  results.push({ name: 'puppeteer', ok: false, detail: String(error?.message ?? error).split('\n')[0].slice(0, 160) });
}
console.log('STOCKSTARTUP ' + JSON.stringify(results));
proxy.close();
process.exit(0);
