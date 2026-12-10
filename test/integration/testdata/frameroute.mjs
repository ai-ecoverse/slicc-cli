import { WebSocket } from 'ws';
import { chromium } from 'playwright-core';

const [upstream, observerEndpoint, targetsJSON] = process.argv.slice(2);
const targets = JSON.parse(targetsJSON);
const STEP = 15000;
const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));
const short = (s) => String(s ?? '').replace(/\s+/g, ' ').slice(0, 240);
const refusal = (e) => String(e?.message ?? e).match(/slicc: refused: [^\n]*/)?.[0] ?? short(e?.message ?? e);

class Raw {
  static async open(url) {
    const raw = new Raw();
    raw.ws = new WebSocket(url, { maxPayload: 64 * 1024 * 1024, perMessageDeflate: false });
    raw.next = 0;
    raw.waiting = new Map();
    raw.ws.on('message', (data) => {
      const m = JSON.parse(data.toString());
      if (m.id === undefined) return;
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
  async send(method, params = {}, sessionId) {
    const id = ++this.next;
    const m = await new Promise((resolve) => {
      const timer = setTimeout(() => {
        this.waiting.delete(id);
        resolve({ error: { message: `${method} timed out` } });
      }, STEP);
      this.waiting.set(id, (r) => {
        clearTimeout(timer);
        resolve(r);
      });
      this.ws.send(JSON.stringify({ id, method, params, ...(sessionId ? { sessionId } : {}) }));
    });
    if (m.error) throw new Error(`${method}: ${m.error.message}`);
    return m.result;
  }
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

const version = await (await fetch(`${observerEndpoint}/json/version`)).json();
const observer = await Raw.open(version.webSocketDebuggerUrl);
let n = 0;
const uniq = () => `${Date.now().toString(36)}-${++n}`;

async function framedTab(target) {
  const host = target === 'seven' ? targets.sameSiteSeven : targets.apex;
  const src = `${targets[target]}/page?n=${uniq()}`;
  const mark = `${host}/host?n=${uniq()}&`;
  const url = `${mark}src=${encodeURIComponent(src)}`;
  const { targetId } = await observer.send('Target.createTarget', { url });
  const { sessionId: sid } = await observer.send('Target.attachToTarget', { targetId, flatten: true });
  await observer.send('Page.enable', {}, sid);
  await observer.send('Runtime.enable', {}, sid);
  const tab = { target, host, src, url, mark, targetId, sid };
  tab.framed = async () => {
    const tree = (await observer.send('Page.getFrameTree', {}, sid)).frameTree;
    const child = tree.frame.url === url && tree.childFrames?.find((c) => c.frame.url === src);
    if (!child) return false;
    const { targetInfos } = await observer.send('Target.getTargets');
    return !targetInfos.some((t) => t.type === 'iframe' && t.url === src);
  };
  tab.loaded = await until(async () => (await tab.framed()) && (await observer.send('Runtime.evaluate', { expression: 'document.readyState', returnByValue: true }, sid)).result.value === 'complete');
  return tab;
}

async function fetched(tab, url) {
  const { result } = await observer.send('Runtime.evaluate', { expression: `fetch(${JSON.stringify(url)}, {cache:'no-store'}).then((r) => r.text(), (e) => 'failed: ' + e)`, awaitPromise: true, returnByValue: true }, tab.sid);
  return result.value ?? '';
}

const tabs = [await framedTab('seven'), await framedTab('vault')];
const browser = await chromium.connectOverCDP(upstream, { timeout: STEP });

async function row(tab) {
  const r = { target: tab.target, framed: false, pageRoute: '', pageBody: '', contextRoute: '', contextBody: '', offline: '', harness: '' };
  const tag = uniq();
  try {
    if (!tab.loaded) throw new Error('the same-process protected frame did not load');
    const context = browser.contexts()[0];
    const page = await until(async () => {
      for (const p of context.pages()) {
        const cdp = await context.newCDPSession(p);
        try {
          const { targetInfo } = await cdp.send('Target.getTargetInfo');
          if (targetInfo.targetId === tab.targetId) return p;
        } finally {
          await cdp.detach().catch(() => {});
        }
      }
      return undefined;
    });
    if (!page) throw new Error(`Playwright did not see the framed page among ${JSON.stringify(browser.contexts().flatMap((c) => c.pages().map((p) => p.url())))}`);
    const body = (text) => ({ status: 200, contentType: 'text/plain', headers: { 'access-control-allow-origin': '*' }, body: text });
    r.pageRoute = await page.route(`${tab.host}/ping?n=${tag}-p*`, (route) => route.fulfill(body('routed-page'))).then(() => 'ok', refusal);
    r.pageBody = await fetched(tab, `${tab.host}/ping?n=${tag}-p1`);
    r.contextRoute = await context.route(`${tab.host}/ping?n=${tag}-c*`, (route) => route.fulfill(body('routed-context'))).then(() => 'ok', refusal);
    r.contextBody = await fetched(tab, `${tab.host}/ping?n=${tag}-c1`);
    r.offline = await context.setOffline(true).then(() => 'ok', refusal);
    await context.setOffline(false).catch(() => {});
    r.framed = await tab.framed();
    await page.unrouteAll().catch(() => {});
    await context.unrouteAll().catch(() => {});
  } catch (error) {
    r.harness = short(error?.message ?? error);
  }
  console.log('FRAMEROUTE ' + JSON.stringify(r));
}

for (const tab of tabs) await row(tab);
await browser.close().catch(() => {});
for (const tab of tabs) await observer.send('Target.closeTarget', { targetId: tab.targetId }).catch(() => {});
process.exit(0);
