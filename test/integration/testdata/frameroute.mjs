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
const browser = await chromium.connectOverCDP(upstream, { timeout: STEP });
let n = 0;
const uniq = () => `${Date.now().toString(36)}-${++n}`;

async function framedHost(sid, target, host) {
  const src = `${targets[target]}/page?n=${uniq()}`;
  const url = `${host}/host?src=${encodeURIComponent(src)}&n=${uniq()}`;
  await observer.send('Page.navigate', { url }, sid);
  const child = await until(async () => {
    const tree = (await observer.send('Page.getFrameTree', {}, sid)).frameTree;
    return tree.frame.url === url && tree.childFrames?.find((c) => c.frame.url === src);
  });
  if (!child) return false;
  const { targetInfos } = await observer.send('Target.getTargets');
  return !targetInfos.some((t) => t.type === 'iframe' && t.url === src);
}

async function routedTitle(sid, url) {
  await observer.send('Page.navigate', { url }, sid);
  return (
    (await until(async () => {
      const { frame } = (await observer.send('Page.getFrameTree', {}, sid)).frameTree;
      if (frame.url !== url) return undefined;
      const { result } = await observer.send('Runtime.evaluate', { expression: 'document.title', returnByValue: true }, sid);
      return result.value || undefined;
    })) ?? ''
  );
}

async function row(target) {
  const r = { target, framed: false, pageRoute: '', pageTitle: '', contextRoute: '', contextTitle: '', offline: '', harness: '' };
  const host = target === 'seven' ? targets.sameSiteSeven : targets.apex;
  const tag = uniq();
  const context = await browser.newContext();
  try {
    const page = await context.newPage();
    const mark = `${targets.ordinary}/page?n=mark-${tag}`;
    await page.goto(mark, { waitUntil: 'load' });
    const found = await until(async () => (await observer.send('Target.getTargets')).targetInfos.find((t) => t.type === 'page' && t.url === mark));
    if (!found) throw new Error('the Playwright page was not found');
    const { sessionId: sid } = await observer.send('Target.attachToTarget', { targetId: found.targetId, flatten: true });
    await observer.send('Page.enable', {}, sid);
    await observer.send('Runtime.enable', {}, sid);
    if (!(await framedHost(sid, target, host))) throw new Error('the same-process protected frame did not load');
    r.framed = true;
    const body = (title) => ({ status: 200, contentType: 'text/html', body: `<!doctype html><title>${title}</title>` });
    r.pageRoute = await page.route(`${host}/page?n=${tag}-p*`, (route) => route.fulfill(body('routed-page'))).then(() => 'ok', refusal);
    r.pageTitle = await routedTitle(sid, `${host}/page?n=${tag}-p1`);
    if (!(await framedHost(sid, target, host))) throw new Error('the protected frame did not load again');
    r.contextRoute = await context.route(`${host}/page?n=${tag}-c*`, (route) => route.fulfill(body('routed-context'))).then(() => 'ok', refusal);
    r.contextTitle = await routedTitle(sid, `${host}/page?n=${tag}-c1`);
    if (!(await framedHost(sid, target, host))) throw new Error('the protected frame did not load a third time');
    r.offline = await context.setOffline(true).then(() => 'ok', refusal);
  } catch (error) {
    r.harness = short(error?.message ?? error);
  } finally {
    await context.close().catch(() => {});
  }
  console.log('FRAMEROUTE ' + JSON.stringify(r));
}

await row('seven');
await row('vault');
await browser.close().catch(() => {});
process.exit(0);
