import { createServer } from 'node:http';
import { chromium } from 'playwright-core';
import puppeteer from 'puppeteer-core';
import { WebSocket, WebSocketServer } from 'ws';

const [upstream, ordinaryBase] = process.argv.slice(2);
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
    await p.close();
    await puppeteerCoverage(browser);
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
