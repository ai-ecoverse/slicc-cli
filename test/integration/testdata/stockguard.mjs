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

const windowMethods = new Set(['Browser.getWindowForTarget', 'Browser.setWindowBounds']);
const windowCalls = [];

function noteWindowCall(pending, text) {
  const m = JSON.parse(text);
  if (windowMethods.has(m.method)) pending.set(`${m.sessionId ?? ''}:${m.id}`, { method: m.method, params: m.params });
}

function noteWindowAnswer(pending, text) {
  const m = JSON.parse(text);
  if (m.id === undefined) return;
  const key = `${m.sessionId ?? ''}:${m.id}`;
  const call = pending.get(key);
  if (!call) return;
  pending.delete(key);
  windowCalls.push({ ...call, session: m.sessionId, result: m.result, error: m.error });
}

function browserSocket(client) {
  const { ws, send } = openUpstream();
  const pending = new Map();
  ws.on('message', (data) => {
    noteWindowAnswer(pending, data.toString());
    if (frameTrace) traceFrameMessage(data);
    if (client.readyState === WebSocket.OPEN) client.send(data.toString());
  });
  ws.on('close', () => client.close(1011));
  ws.on('error', () => client.terminate());
  client.on('message', (data) => {
    noteWindowCall(pending, data.toString());
    send(data.toString());
  });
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

function openRaw() {
  const { ws, send } = openUpstream();
  const waiting = new Map();
  let next = 0;
  ws.on('message', (data) => {
    const message = JSON.parse(data.toString());
    const done = waiting.get(message.id);
    if (!done) return;
    waiting.delete(message.id);
    done(message);
  });
  const call = (method, params) =>
    new Promise((resolve) => {
      const id = ++next;
      const timer = setTimeout(() => {
        waiting.delete(id);
        resolve({ error: { message: `${method} timed out` } });
      }, STEP);
      waiting.set(id, (message) => {
        clearTimeout(timer);
        resolve(message);
      });
      send(JSON.stringify({ id, method, params }));
    });
  return { call, close: () => ws.close() };
}

function contextIds(answer, what) {
  const ids = answer.result?.browserContextIds;
  if (answer.error || !Array.isArray(ids)) throw new Error(`${what} did not list browser contexts: ${JSON.stringify(answer)}`);
  return ids;
}

function refusedAnswer(answer, what) {
  if (!String(answer.error?.message ?? '').includes('slicc: refused')) throw new Error(`${what} was not refused: ${JSON.stringify(answer)}`);
}

async function refusedPromise(promise, what) {
  try {
    await promise;
  } catch (error) {
    if (String(error?.message ?? error).includes('slicc: refused')) return;
    throw error;
  }
  throw new Error(`${what} was not refused`);
}

async function playwrightCookies(browser, url) {
  const shared = browser.contexts()[0];
  await shared.addCookies([{ name: 'stock-default', value: 'd', url }]);
  if (!(await shared.cookies(url)).some((c) => c.name === 'stock-default' && c.value === 'd')) throw new Error('default context cookie missing');
  await refusedPromise(shared.clearCookies(), 'clearing the default context');
  const own = await browser.newContext();
  await own.addCookies([{ name: 'stock-own', value: 'o', url }]);
  const mine = await own.cookies(url);
  if (!mine.some((c) => c.name === 'stock-own' && c.value === 'o')) throw new Error('owned context cookie missing');
  if (mine.some((c) => c.name === 'stock-default')) throw new Error('default context cookie in an owned context');
  if ((await shared.cookies(url)).some((c) => c.name === 'stock-own')) throw new Error('owned context cookie in the default context');
  const page = await own.newPage();
  await page.goto(url, { waitUntil: 'domcontentloaded' });
  await page.evaluate(() => localStorage.setItem('stock-state', 's'));
  const state = await own.storageState();
  if (!state.cookies.some((c) => c.name === 'stock-own' && c.value === 'o')) throw new Error(`storageState lost the cookie: ${JSON.stringify(state.cookies)}`);
  if (!state.origins.some((o) => o.localStorage.some((e) => e.name === 'stock-state' && e.value === 's'))) throw new Error(`storageState lost localStorage: ${JSON.stringify(state.origins)}`);
  await page.close();
  const closedState = await outcome(own.storageState());
  const closedOrigins = closedState.ok ? closedState.value.origins.some((o) => o.localStorage.some((e) => e.name === 'stock-state' && e.value === 's')) : closedState.error;
  await own.clearCookies();
  if ((await own.cookies(url)).some((c) => c.name === 'stock-own')) throw new Error('owned context clear left the cookie');
  if (!(await shared.cookies(url)).some((c) => c.name === 'stock-default' && c.value === 'd')) throw new Error('default context cookie lost after the refused and owned clears');
  await own.close();
  const restored = await browser.newContext({ storageState: { cookies: state.cookies, origins: [] } });
  if (!(await restored.cookies(url)).some((c) => c.name === 'stock-own' && c.value === 'o')) throw new Error('restored context lacks the cookie');
  await restored.close();
  const raw = openRaw();
  const pages = async () => {
    const listed = await raw.call('Target.getTargets', {});
    if (listed.error || !Array.isArray(listed.result?.targetInfos)) throw new Error(`target listing failed: ${JSON.stringify(listed)}`);
    return listed.result.targetInfos.filter((t) => t.type === 'page').length;
  };
  try {
    const contexts = browser.contexts().length;
    const before = await pages();
    const restore = await outcome(browser.newContext({ storageState: state }));
    let restored = 'refused';
    if (restore.ok) {
      const check = await restore.value.newPage();
      await check.goto(url, { waitUntil: 'domcontentloaded' });
      const value = await check.evaluate(() => localStorage.getItem('stock-state'));
      await restore.value.close();
      if (value !== 's') throw new Error(`restored localStorage is ${JSON.stringify(value)}`);
      restored = 'ok';
    } else {
      if (!restore.error.includes('slicc: refused')) throw new Error(`restoring localStorage failed without a refusal: ${restore.error}`);
      restored = `refused: ${restore.error.slice(0, 200)}`;
    }
    if (browser.contexts().length !== contexts) throw new Error('a restore left a context behind');
    if ((await pages()) !== before) throw new Error('a restore left a page behind');
    console.log(`STOCK1250 restore=${restored} closedOrigins=${closedOrigins}`);
    if (restored !== 'ok' || closedOrigins !== true) throw new Error(`localStorage of closed origins: restore=${restored} collected=${closedOrigins}`);
  } finally {
    raw.close();
  }
  console.log(`STOCKCOOKIES playwright default=${(await shared.cookies(url)).length} state=${state.cookies.length}/${state.origins.length}`);
}

async function puppeteerCookies(browser, url) {
  const domain = new URL(url).hostname;
  const shared = browser.defaultBrowserContext();
  await shared.setCookie({ name: 'stock-pdefault', value: 'd', domain, path: '/' });
  if (!(await shared.cookies()).some((c) => c.name === 'stock-pdefault' && c.value === 'd')) throw new Error('default context cookie missing');
  const own = await browser.createBrowserContext();
  await own.setCookie({ name: 'stock-pown', value: 'o', domain, path: '/' });
  const mine = await own.cookies();
  if (!mine.some((c) => c.name === 'stock-pown' && c.value === 'o')) throw new Error('owned context cookie missing');
  if (mine.some((c) => c.name === 'stock-pdefault')) throw new Error('default context cookie in an owned context');
  if ((await shared.cookies()).some((c) => c.name === 'stock-pown')) throw new Error('owned context cookie in the default context');
  await own.deleteMatchingCookies({ name: 'stock-pown' });
  if ((await own.cookies()).some((c) => c.name === 'stock-pown')) throw new Error('owned context delete left the cookie');
  if (!(await shared.cookies()).some((c) => c.name === 'stock-pdefault' && c.value === 'd')) throw new Error('default context cookie lost after the owned delete');
  await own.close();
  await shared.deleteMatchingCookies({ name: 'stock-pdefault' });
  if ((await shared.cookies()).some((c) => c.name === 'stock-pdefault')) throw new Error('default context delete left the cookie');
  console.log('STOCKCOOKIES puppeteer ok');
}

async function contextLifecycle(browser, url) {
  const own = await browser.createBrowserContext();
  const page = await own.newPage();
  await page.goto(url, { waitUntil: 'domcontentloaded' });
  const raw = openRaw();
  const other = openRaw();
  try {
    const made = await raw.call('Target.createBrowserContext', { disposeOnDetach: true });
    const rawId = made.result?.browserContextId;
    if (!rawId) throw new Error(`raw createBrowserContext failed: ${JSON.stringify(made)}`);
    const mine = await raw.call('Target.getBrowserContexts', {});
    const mineIds = contextIds(mine, 'the creating connection');
    if (!mineIds.includes(rawId) || mineIds.includes(own.id)) throw new Error(`own listing wrong: ${JSON.stringify(mine)}`);
    const theirs = await other.call('Target.getBrowserContexts', {});
    const theirIds = contextIds(theirs, 'another connection');
    if (theirIds.some((id) => id === rawId || id === own.id)) throw new Error(`another connection lists these contexts: ${JSON.stringify(theirs)}`);
    refusedAnswer(await raw.call('Target.createBrowserContext', { originsWithUniversalNetworkAccess: [new URL(url).origin] }), 'a context with universal network access');
    refusedAnswer(await other.call('Target.disposeBrowserContext', { browserContextId: own.id }), 'disposing another connection\'s context');
    refusedAnswer(await other.call('Target.disposeBrowserContext', { browserContextId: rawId }), 'disposing another connection\'s context');
    refusedAnswer(await other.call('Target.createTarget', { url: 'about:blank', browserContextId: rawId }), 'opening in another connection\'s context');
    if ((await page.evaluate(() => 6 * 7)) !== 42) throw new Error('own context page gone after a refused disposal');
    const disposed = await raw.call('Target.disposeBrowserContext', { browserContextId: rawId });
    if (disposed.error) throw new Error(`own disposal failed: ${JSON.stringify(disposed)}`);
    refusedAnswer(await raw.call('Target.disposeBrowserContext', { browserContextId: rawId }), 'a second disposal');
    const after = await raw.call('Target.getBrowserContexts', {});
    if (contextIds(after, 'the creating connection after disposal').includes(rawId)) throw new Error(`disposed context still listed: ${JSON.stringify(after)}`);
    console.log(`STOCKCONTEXT puppeteer own=${mineIds.length} other=${theirIds.length} default=${typeof theirs.result.defaultBrowserContextId}`);
  } finally {
    raw.close();
    other.close();
  }
  await page.close();
  await own.close();
  if (browser.browserContexts().includes(own)) throw new Error('closed context still listed by puppeteer');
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
  await refusedCall(session, 'Browser.setWindowBounds', { windowId: own.windowId, bounds: { left: 0, top: 0 } });
  await refusedCall(session, 'Browser.setWindowBounds', { windowId: own.windowId, bounds: { width: 800, height: 600, left: 0 } });
  await refusedCall(session, 'Browser.setWindowBounds', { windowId: own.windowId + 1000, bounds: { width: 800, height: 600 } });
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

async function viewport(page) {
  return page.evaluate(() => ({ width: window.innerWidth, height: window.innerHeight }));
}

function answeredWindowCalls(method, from) {
  return windowCalls.slice(from).filter((c) => c.method === method);
}

async function pageGeometry(browser, url) {
  const from = windowCalls.length;
  const context = await browser.newContext({});
  const page = await context.newPage();
  await page.goto(url, { waitUntil: 'domcontentloaded' });
  const first = await viewport(page);
  if (first.width !== 1280 || first.height !== 720) throw new Error(`default viewport is ${JSON.stringify(first)}`);
  const lookups = answeredWindowCalls('Browser.getWindowForTarget', from);
  const opened = answeredWindowCalls('Browser.setWindowBounds', from);
  if (lookups.length !== 1 || lookups[0].error || typeof lookups[0].result?.windowId !== 'number') throw new Error(`window lookup on open: ${JSON.stringify(lookups)}`);
  const windowId = lookups[0].result.windowId;
  if (!opened.length || opened.some((c) => c.error || c.params?.windowId !== windowId || c.session !== lookups[0].session)) throw new Error(`window resize on open: ${JSON.stringify(opened)}`);
  const resizedFrom = windowCalls.length;
  await page.setViewportSize({ width: 1000, height: 600 });
  const second = await viewport(page);
  if (second.width !== 1000 || second.height !== 600) throw new Error(`resized viewport is ${JSON.stringify(second)}`);
  const resized = answeredWindowCalls('Browser.setWindowBounds', resizedFrom);
  if (!resized.length || resized.some((c) => c.error || c.params?.windowId !== windowId)) throw new Error(`window resize: ${JSON.stringify(resized)}`);
  const session = await context.newCDPSession(page);
  const again = await session.send('Browser.getWindowForTarget');
  if (again.windowId !== windowId) throw new Error(`page window id ${again.windowId} differs from the lookup ${windowId}`);
  await session.detach();
  console.log(`STOCKWINDOW playwright windowId=${windowId} open=${JSON.stringify(opened.map((c) => c.params.bounds))} resize=${JSON.stringify(resized.map((c) => c.params.bounds))} viewport=${JSON.stringify(first)}->${JSON.stringify(second)}`);
  await page.close();
  await context.close();
}

async function outcome(promise) {
  try {
    return { ok: true, value: await promise };
  } catch (error) {
    return { ok: false, error: String(error?.message ?? error) };
  }
}

async function expectRejection(promise, pattern, what) {
  try {
    await promise;
  } catch (error) {
    if (pattern.test(String(error?.message ?? error))) return;
    throw new Error(`${what} rejected with ${error?.message ?? error}`);
  }
  throw new Error(`${what} did not reject`);
}

async function pageCount(evaluate, key) {
  return Number(await evaluate(`fetch('/counter?${key}').then((r) => r.text())`));
}

async function playwrightNetwork(browser, url) {
  const context = await browser.newContext();
  const page = await context.newPage();
  await page.goto(url, { waitUntil: 'domcontentloaded' });
  const doc = (tag) => new URL(`/doc?n=${tag}-${Date.now()}`, url).href;
  const seen = [];
  const routed = doc('route');
  const handler = async (route) => {
    seen.push(route.request().url());
    const n = seen.length;
    if (n === 1) await route.continue();
    else if (n === 2) await route.fulfill({ status: 200, contentType: 'text/html', body: '<title>fulfilled</title>' });
    else await route.abort('failed');
  };
  await page.route(routed, handler);
  await page.goto(routed, { waitUntil: 'domcontentloaded' });
  if ((await page.title()) !== 'doc') throw new Error(`route.continue gave ${await page.title()}`);
  await page.goto(routed, { waitUntil: 'domcontentloaded' });
  if ((await page.title()) !== 'fulfilled') throw new Error(`route.fulfill gave ${await page.title()}`);
  await expectRejection(page.goto(routed, { waitUntil: 'domcontentloaded' }), /ERR_FAILED/, 'route.abort');
  if (seen.length !== 3) throw new Error(`route saw ${seen.length} requests`);
  await page.unroute(routed, handler);
  await page.goto(url, { waitUntil: 'domcontentloaded' });
  await context.setOffline(true);
  await expectRejection(page.goto(doc('offline'), { waitUntil: 'domcontentloaded' }), /ERR_INTERNET_DISCONNECTED/, 'offline goto');
  await context.setOffline(false);
  await page.goto(url, { waitUntil: 'domcontentloaded' });
  if ((await page.evaluate(() => 6 * 7)) !== 42) throw new Error('page unusable after setOffline(false)');
  await context.close();
  console.log('STOCKNETWORK playwright route continue/fulfill/abort, unroute, setOffline ok');
}

async function puppeteerNetwork(browser, url) {
  const page = await browser.newPage();
  await page.goto(url, { waitUntil: 'domcontentloaded' });
  const evaluate = (expression) => page.evaluate(expression);
  const key = `pcache-${Date.now()}`;
  await page.setCacheEnabled(false);
  const a = await pageCount(evaluate, key);
  const b = await pageCount(evaluate, key);
  await page.setCacheEnabled(true);
  if (b !== a + 1) throw new Error(`setCacheEnabled(false) left the cache on: ${a} then ${b}`);
  const routed = new URL(`/doc?n=pint-${Date.now()}`, url).href;
  let seen = 0;
  let intercepting = true;
  const handler = (req) => {
    if (!intercepting) return;
    if (req.url() !== routed) {
      req.continue();
      return;
    }
    seen++;
    if (seen === 1) req.continue();
    else if (seen === 2) req.respond({ status: 200, contentType: 'text/html', body: '<title>responded</title>' });
    else req.abort('failed');
  };
  page.on('request', handler);
  await page.setRequestInterception(true);
  await page.goto(routed, { waitUntil: 'domcontentloaded' });
  if ((await page.title()) !== 'doc') throw new Error(`request.continue gave ${await page.title()}`);
  await page.goto(routed, { waitUntil: 'domcontentloaded' });
  if ((await page.title()) !== 'responded') throw new Error(`request.respond gave ${await page.title()}`);
  await expectRejection(page.goto(routed, { waitUntil: 'domcontentloaded' }), /ERR_FAILED/, 'request.abort');
  intercepting = false;
  page.off('request', handler);
  await page.setRequestInterception(false);
  if (seen !== 3) throw new Error(`interception saw ${seen} requests`);
  await page.goto(url, { waitUntil: 'domcontentloaded' });
  await page.setOfflineMode(true);
  await expectRejection(page.goto(new URL(`/doc?n=poff-${Date.now()}`, url).href, { waitUntil: 'domcontentloaded' }), /ERR_INTERNET_DISCONNECTED/, 'offline goto');
  await page.setOfflineMode(false);
  await page.goto(url, { waitUntil: 'domcontentloaded' });
  if ((await page.evaluate(() => 6 * 7)) !== 42) throw new Error('page unusable after setOfflineMode(false)');
  await page.close();
  console.log('STOCKNETWORK puppeteer setCacheEnabled, setRequestInterception continue/respond/abort, setOfflineMode ok');
}

async function viaPlaywright(url, expectProtected) {
  const browser = await chromium.connectOverCDP(endpoint, { timeout: STEP });
  try {
    if (!expectProtected) {
      await windowControls(browser, url);
      await pageGeometry(browser, url);
      await playwrightCookies(browser, url);
      await playwrightNetwork(browser, url);
    }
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
    await contextLifecycle(browser, url);
    await puppeteerCookies(browser, url);
    await puppeteerNetwork(browser, url);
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
