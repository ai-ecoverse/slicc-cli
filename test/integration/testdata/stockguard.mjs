import { createServer } from 'node:http';
import { chromium } from 'playwright-core';
import puppeteer from 'puppeteer-core';
import { WebSocket, WebSocketServer } from 'ws';

const [upstream, ordinary, protectedURL, which] = process.argv.slice(2);
const STEP = 60000;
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

let frameTrace;

function traceFrameMessage(data) {
  if (frameTrace.events.length >= 128) return;
  const { method, params, sessionId } = JSON.parse(data);
  if (!['Page.frameAttached', 'Page.frameStartedLoading', 'Page.frameNavigated', 'Page.frameDetached', 'Page.frameStoppedLoading', 'Page.lifecycleEvent', 'Page.domContentEventFired'].includes(method)) return;
  const { ids, events, start } = frameTrace;
  const alias = (id) => {
    if (!id) return 0;
    if (!ids.has(id)) ids.set(id, ids.size + 1);
    return ids.get(id);
  };
  const path = ['/frame', '/inner'].find((p) => params.frame?.url === new URL(p, ordinary).href);
  events.push([Date.now() - start, method, alias(sessionId), alias(params.frame?.id ?? params.frameId), alias(params.frame?.parentId ?? params.parentFrameId), path ?? params.name ?? '']);
}

function browserSocket(client) {
  const { ws, send } = openUpstream();
  ws.on('message', (data) => {
    if (frameTrace) traceFrameMessage(data);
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
    res.end(JSON.stringify({
      Browser: version.product,
      'Protocol-Version': version.protocolVersion,
      'User-Agent': version.userAgent,
      'V8-Version': version.jsVersion,
      'WebKit-Version': '',
      webSocketDebuggerUrl: `ws://${host}/devtools/browser/stock`,
    }));
    return;
  }
  if (url.pathname === '/json' || url.pathname === '/json/' || url.pathname === '/json/list' || url.pathname === '/json/list/') {
    const { targetInfos } = await shortCall('Target.getTargets', {});
    const list = (targetInfos ?? [])
      .filter((t) => t.type !== 'browser' && t.type !== 'tab')
      .map((t) => ({
        description: '',
        id: t.targetId,
        title: t.title,
        type: t.type,
        url: t.url,
        webSocketDebuggerUrl: `ws://${host}/devtools/page/${t.targetId}`,
      }));
    res.writeHead(200, { 'content-type': 'application/json' });
    res.end(JSON.stringify(list));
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

async function crossSiteFrame(page, url, frames) {
  const cross = new URL('/inner', url);
  cross.hostname = '127.0.0.1';
  await page.goto(new URL('/cross', url).href, { waitUntil: 'load' });
  const deadline = Date.now() + 20000;
  for (;;) {
    const found = frames().find((f) => f.url().startsWith(cross.href));
    if (found) return found;
    if (Date.now() > deadline) throw new Error(`cross-site iframe ${cross.href} never reached the client: ${frames().map((f) => f.url()).join(' ')}`);
    await new Promise((resolve) => setTimeout(resolve, 100));
  }
}

async function refusedCall(session, method, params) {
  try {
    await session.send(method, params);
  } catch (error) {
    if (String(error?.message ?? error).includes('slicc: refused')) return;
    throw error;
  }
  throw new Error(`${method} was not refused`);
}

async function windowControls(browser, url) {
  const page = await browser.contexts()[0].newPage();
  await page.goto(url, { waitUntil: 'domcontentloaded' });
  if ((await page.title()) !== 'stock guard') throw new Error('default context page did not load');
  const session = await page.context().newCDPSession(page);
  const own = await session.send('Browser.getWindowForTarget');
  if (typeof own.windowId !== 'number' || typeof own.bounds !== 'object') throw new Error(`own window read gave ${JSON.stringify(own)}`);
  const { bounds } = await session.send('Browser.getWindowBounds', { windowId: own.windowId });
  if (JSON.stringify(bounds) !== JSON.stringify(own.bounds)) throw new Error(`own window bounds ${JSON.stringify(bounds)} differ from ${JSON.stringify(own.bounds)}`);
  await refusedCall(session, 'Browser.getWindowBounds', { windowId: own.windowId + 1000 });
  await refusedCall(session, 'Browser.setWindowBounds', { windowId: own.windowId, bounds: { width: 800, height: 600 } });
  await refusedCall(session, 'Browser.setContentsSize', { windowId: own.windowId, width: 800, height: 600 });
  await refusedCall(session, 'Browser.close', {});
  await session.detach();
  const root = await browser.newBrowserCDPSession();
  await refusedCall(root, 'Browser.getWindowForTarget', {});
  await refusedCall(root, 'Browser.getWindowBounds', { windowId: own.windowId });
  await refusedCall(root, 'Browser.setWindowBounds', { windowId: own.windowId, bounds: { width: 800, height: 600 } });
  await refusedCall(root, 'Browser.close', {});
  await root.detach();
  if ((await page.evaluate(() => 6 * 7)) !== 42) throw new Error('page stopped answering');
  await page.close();
}

async function viaPlaywright(url, expectProtected) {
  const browser = await chromium.connectOverCDP(endpoint, { timeout: STEP });
  try {
    if (!expectProtected) await windowControls(browser, url);
    const context = await browser.newContext();
    const page = await context.newPage();
    if (expectProtected) {
      let refused = false;
      try {
        await page.goto(url, { timeout: 15000, waitUntil: 'domcontentloaded' });
      } catch {
        refused = true;
      }
      const body = refused ? '' : await page.content().catch(() => '');
      if (!refused && /vault|seven|sliccy/i.test(await page.title().catch(() => '')) && body.includes('beacon')) {
        throw new Error('protected page was driven');
      }
      return;
    }
    await page.goto(url, { waitUntil: 'domcontentloaded' });
    await page.fill('#name', 'playwright');
    await page.click('#go');
    if ((await page.textContent('#out')) !== 'hello playwright') throw new Error('fill/click failed');
    if ((await page.evaluate(() => 6 * 7)) !== 42) throw new Error('evaluate failed');
    const shot = await page.screenshot();
    if (shot.length < 100) throw new Error('empty screenshot');
    await context.addCookies([{ name: 's', value: '1', url }]);
    const cookies = await context.cookies();
    if (!cookies.some((c) => c.name === 's')) throw new Error('cookies missing');
    const popupOpened = Date.now();
    const popupPromise = page.waitForEvent('popup');
    await page.click('#pop');
    const popup = await popupPromise;
    await popup.waitForLoadState('domcontentloaded');
    console.log(`STOCKPOPUP playwright open-to-URL ms=${Date.now() - popupOpened} url=${popup.url()}`);
    await popup.close();
    await page.goto(new URL('/frame', url).href, { waitUntil: 'domcontentloaded' });
    const frame = page.frameLocator('#f');
    await frame.locator('#ibtn').click();
    const cross = await crossSiteFrame(page, url, () => page.frames());
    if ((await cross.textContent('title')) !== 'inner') throw new Error('cross-site iframe unreadable');
    await page.close();
    await context.close();
  } finally {
    await browser.close();
  }
}

async function viaPuppeteer(url, expectProtected) {
  const browser = await puppeteer.connect({ browserURL: endpoint, protocolTimeout: STEP });
  try {
    const page = await browser.newPage();
    if (expectProtected) {
      let refused = false;
      try {
        await page.goto(url, { timeout: 15000, waitUntil: 'domcontentloaded' });
      } catch {
        refused = true;
      }
      const title = refused ? '' : await page.title().catch(() => '');
      if (!refused && /vault|seven|sliccy/i.test(title)) throw new Error('protected page was driven');
      await page.close().catch(() => {});
      return;
    }
    await page.goto(url, { waitUntil: 'domcontentloaded' });
    if (!/^[0-9]+$/.test(await page.windowId())) throw new Error('own window id missing');
    await page.type('#name', 'puppeteer');
    await page.click('#go');
    if ((await page.$eval('#out', (el) => el.textContent)) !== 'hello puppeteer') throw new Error('type/click failed');
    if ((await page.evaluate(() => 6 * 7)) !== 42) throw new Error('evaluate failed');
    const shot = await page.screenshot();
    if (shot.length < 100) throw new Error('empty screenshot');
    await page.setCookie({ name: 's', value: '1', url });
    const cookies = await page.cookies();
    if (!cookies.some((c) => c.name === 's')) throw new Error('cookies missing');
    const popupOpened = Date.now();
    const popupPromise = new Promise((resolve) => page.once('popup', resolve));
    await page.click('#pop');
    const popup = await popupPromise;
    const wantPopup = new URL('/popup', url).href;
    const popupDeadline = Date.now() + 10000;
    for (;;) {
      const got = popup.url();
      if (got === wantPopup || got.startsWith(wantPopup)) break;
      if (Date.now() > popupDeadline) {
        throw new Error(`STOCKPOPUP puppeteer never reached ${wantPopup} within 10s: url=${got}`);
      }
      await new Promise((resolve) => setTimeout(resolve, 50));
    }
    console.log(`STOCKPOPUP puppeteer open-to-URL ms=${Date.now() - popupOpened} url=${popup.url()}`);
    await popup.close();
    frameTrace = { start: Date.now(), ids: new Map(), events: [] };
    await page.goto(new URL('/frame', url).href, { waitUntil: 'domcontentloaded' });
    const frame = page.frames().find((f) => f.url().includes('/inner'));
    frameTrace.events.push([Date.now() - frameTrace.start, 'goto resolved', Boolean(frame)]);
    if (!frame) await new Promise((resolve) => setTimeout(resolve, 1000));
    console.log('STOCKFRAME', JSON.stringify(frameTrace.events));
    frameTrace = undefined;
    if (!frame) throw new Error('iframe missing');
    await frame.click('#ibtn');
    const cross = await crossSiteFrame(page, url, () => page.frames());
    if ((await cross.$eval('title', (el) => el.textContent)) !== 'inner') throw new Error('cross-site iframe unreadable');
    await page.close();
  } finally {
    await browser.disconnect();
  }
}

const run = which === 'puppeteer' ? viaPuppeteer : viaPlaywright;
await run(ordinary, false);
await run(protectedURL, true);
console.log(`${which} ok`);
proxy.close();
process.exit(0);
