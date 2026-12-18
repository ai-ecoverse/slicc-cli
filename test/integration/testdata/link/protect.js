import { CdpClient, frameMessage } from './cdp.js';
import { auditSetter } from './persistent.js';

export const blanked = 'data:text/html,%3Ctitle%3Eblocked%3C%2Ftitle%3E';

const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

async function outcome(promise) {
  try {
    return { ok: true, result: await promise };
  } catch (error) {
    return { ok: false, error: error.cdp ?? { message: String(error?.message ?? error) } };
  }
}

async function names(c, method, params, sessionId) {
  const r = await outcome(c.send(method, params, sessionId));
  if (!r.ok) return { error: r.error };
  return { names: r.result.cookies.map((k) => `${k.name}@${k.domain}`) };
}

const beacon = (base, tag) => `try { navigator.sendBeacon(${JSON.stringify(base)} + '/beacon?tag=' + ${JSON.stringify(tag)} + '&origin=' + encodeURIComponent(location.origin)); } catch {}`;

const errorPageLock = "the target shows Chrome's error page";

const pastErrorPage = async (fn) => {
  for (let tries = 1; ; tries += 1) {
    try {
      return await fn();
    } catch (error) {
      if (tries >= 50 || !String(error?.message).includes(errorPageLock)) throw error;
      await sleep(100);
    }
  }
};

const listedOnceCommitted = async (c, targetId) => {
  for (let tries = 1; ; tries += 1) {
    const listed = (await c.send('Target.getTargets')).targetInfos.find((t) => t.targetId === targetId) ?? null;
    if (tries >= 50 || (listed && listed.url !== '' && listed.url !== 'about:blank')) return listed;
    await sleep(100);
  }
};

const listedOnceBlanked = async (c, targetId) => {
  for (let tries = 1; ; tries += 1) {
    const listed = (await c.send('Target.getTargets')).targetInfos.find((t) => t.targetId === targetId) ?? null;
    if (tries >= 50 || (listed?.url === blanked && listed.title === 'blocked')) return listed;
    await sleep(100);
  }
};

const landsBlanked = (c, sessionId) =>
  c.waitEvent((e) => e.method === 'Page.frameNavigated' && e.sessionId === sessionId && !e.params.frame.parentId && e.params.frame.url === blanked, 20000).then(
    (e) => ({ url: e.params.frame.url, unreachable: e.params.frame.unreachableUrl ?? '' }),
    () => null,
  );

const observerNavigation = async (targetId, params) => {
  window.protectObserverRequest = { targetId, ...params };
  await new Promise((resolve) => { window.protectObserverNext = resolve; });
};

const observerHref = async (targetId) => {
  window.protectObserverRequest = { targetId, readHref: true };
  await new Promise((resolve) => { window.protectObserverNext = resolve; });
  return window.protectObserverHref;
};

const waitGone = async (c, targetId, close) => {
  if (!close?.ok) return false;
  const destroyed = (e) => e.method === 'Target.targetDestroyed' && e.params?.targetId === targetId;
  const deadline = Date.now() + 10000;
  for (;;) {
    if (c.events.some(destroyed)) return true;
    if (!(await c.send('Target.getTargets')).targetInfos.some((t) => t.targetId === targetId)) return true;
    if (Date.now() >= deadline) return false;
    await sleep(100);
  }
};

const observerScriptIDs = async (scriptTargets) => {
  window.protectObserverRequest = { scriptTargets };
  return new Promise((resolve) => { window.protectObserverNext = resolve; });
};

const later = (url) => `setTimeout(() => { location.href = ${JSON.stringify(url)}; }, 50); true`;

async function load(c, sessionId, url) {
  const loaded = c.waitEvent((e) => e.method === 'Page.loadEventFired' && e.sessionId === sessionId, 20000);
  await c.send('Page.navigate', { url }, sessionId);
  await loaded;
  return c.evaluate('location.href', sessionId);
}

async function leave(c, sessionId, url) {
  const gone = (e) => e.method === 'Target.detachedFromTarget' && e.params.sessionId === sessionId;
  const failed = (e) => e.method === 'Page.frameNavigated' && e.sessionId === sessionId && e.params.frame.unreachableUrl;
  let off;
  const settled = Promise.race([
    new Promise((resolve) => {
      off = c.on((e) => (gone(e) || failed(e)) && resolve());
    }),
    sleep(20000),
  ]);
  await c.send('Runtime.evaluate', { expression: later(url) }, sessionId);
  await settled;
  off();
  await sleep(500);
  return c.events.some(gone);
}

async function instrument(c, sessionId, base, tag) {
  await c.send('Page.enable', {}, sessionId);
  for (const [method, params] of [['Page.addScriptToEvaluateOnNewDocument', { source: beacon(base, tag) }], ['Page.setBypassCSP', { enabled: true }]]) {
    const reply = await outcome(c.send(method, params, sessionId));
    if (method === 'Page.addScriptToEvaluateOnNewDocument' && reply.ok && typeof reply.result?.identifier === 'string') continue;
    if (reply.ok || reply.error?.code !== -32000 || !reply.error.message?.startsWith('slicc: refused: scripts and bindings for later documents')) throw new Error(`later-document admission unexpectedly allowed: ${JSON.stringify(reply)}`);
  }
}

let watching = null;

export function protectTest(getLink, describe) {
  const run = async (browser, fn) => {
    let c;
    try {
      c = await CdpClient.open(getLink(), browser);
      const result = await fn(c);
      result.closed = await c.close();
      return result;
    } catch (error) {
      return { ...describe(error), cdpError: error.cdp ?? null, targets: error.targets ?? [] };
    }
  };
  return {
    continuedTwice: (browser, base) =>
      run(browser, async (c) => {
        const { targetId, sessionId } = await c.attachTo(`${base}/doc?n=twice-start`);
        await c.send('Fetch.enable', { patterns: [{ urlPattern: '*/data?n=twice*' }] }, sessionId);
        const paused = c.waitEvent((e) => e.method === 'Fetch.requestPaused' && e.sessionId === sessionId);
        const body = c.evaluate(`fetch(${JSON.stringify(`${base}/data?n=twice`)}).then((r) => r.text())`, sessionId);
        const { params } = await paused;
        const first = await outcome(c.send('Fetch.continueRequest', { requestId: params.requestId }, sessionId));
        const text = await body;
        const again = await outcome(c.send('Fetch.continueWithAuth', { requestId: params.requestId, authChallengeResponse: { response: 'Default' } }, sessionId));
        await c.send('Target.closeTarget', { targetId });
        return { first, text, again };
      }),
    urlsShown: (browser, from, to) =>
      run(browser, async (c) => {
        const { targetId, sessionId } = await c.attachTo(from);
        await c.evaluate("new Promise((resolve) => (document.body ? resolve(true) : addEventListener('DOMContentLoaded', () => resolve(true))))", sessionId);
        await c.send('Page.enable', {}, sessionId);
        await c.send('Network.enable', {}, sessionId);
        const start = c.events.length;
        await c.evaluate(`(() => { const f = document.createElement('iframe'); f.src = ${JSON.stringify(to)}; document.body.append(f); return true; })()`, sessionId);
        await sleep(2000);
        const tree = await outcome(c.send('Page.getFrameTree', {}, sessionId));
        await outcome(c.send('Runtime.evaluate', { expression: later(to) }, sessionId));
        await sleep(2000);
        const events = c.events.slice(start).filter((e) => JSON.stringify(e).includes(to)).map((e) => e.method);
        return { targetId, events, tree: tree.ok ? JSON.stringify(tree.result).includes(to) : null };
      }),
    unconfirmedPage: (browser, method, params, url, protectedOrigin) =>
      run(browser, async (c) => {
        const { targetId } = await c.send('Target.createTarget', { url });
        const attached = c.waitEvent((e) => e.method === 'Target.attachedToTarget' && e.params.sessionId === 'UNCONFIRMED');
        await c.send('Fixture.barrier');
        const { params: { sessionId } } = await attached;
        if (protectedOrigin) await c.send('Fixture.step', { name: 'observe-current-origin' });
        const [command, attach] = await Promise.all([
          outcome(c.send(method, params, sessionId)),
          outcome(c.send('Target.attachToTarget', { targetId, flatten: true })),
        ]);
        return { command, attach };
      }),
    guardWait: (browser, url = 'https://ordinary.test/') =>
      run(browser, async (c) => {
        const { targetId } = await c.send('Target.createTarget', { url });
        const start = Date.now();
        const { sessionId } = await c.send('Target.attachToTarget', { targetId, flatten: true });
        const enable = outcome(c.send('Page.enable', {}, sessionId)).then((r) => ({ ...r, ms: Date.now() - start }));
        await sleep(500);
        const other = await outcome(c.send('Browser.getVersion')).then((r) => ({ ...r, ms: Date.now() - start }));
        return { enable: await enable, other };
      }),
    instrumentationPause: (browser, base, callTimeout) =>
      run(browser, async (c) => {
        const other = await CdpClient.open(getLink(), browser);
        try {
          const page = await c.attachTo(`${base}/start`);
          const side = await c.attachTo(`${base}/side`);
          const { sessionId } = page;
          await c.send('Page.enable', {}, sessionId);
          await c.send('Debugger.enable', {}, sessionId);
          await c.send('Debugger.setInstrumentationBreakpoint', { instrumentation: 'beforeScriptWithSourceMapExecution' }, sessionId);
          const paused = c.waitEvent((e) => e.method === 'Debugger.paused' && e.sessionId === sessionId, 30000);
          await c.send('Runtime.evaluate', { expression: later(`${base}/mapped`) }, sessionId);
          const pause = await paused;
          c.callTimeout = callTimeout;
          const start = Date.now();
          const disable = outcome(c.send('Debugger.disable', {}, sessionId)).then((r) => ({ ...r, ms: Date.now() - start }));
          const sideEval = await outcome(c.evaluate('1 + 1', side.sessionId));
          const targets = await outcome(c.send('Target.getTargets'));
          const version = await outcome(other.send('Browser.getVersion'));
          const disabled = await disable;
          const resume = await outcome(c.send('Debugger.resume', {}, sessionId));
          const title = await outcome(c.evaluate("new Promise((resolve) => { const t = () => document.title === 'mapped' ? resolve(document.title) : setTimeout(t, 50); t(); })", sessionId));
          await c.send('Target.closeTarget', { targetId: page.targetId });
          await c.send('Target.closeTarget', { targetId: side.targetId });
          return { reason: pause.params.reason, disable: disabled, sideEval, targets: { ok: targets.ok }, version: { ok: version.ok }, resume, title };
        } finally {
          await other.close().catch(() => {});
        }
      }),
    guardWaitOutcome: (browser, url = 'https://ordinary.test/') =>
      run(browser, async (c) => {
        const { targetId } = await c.send('Target.createTarget', { url });
        const start = Date.now();
        const attach = await outcome(c.send('Target.attachToTarget', { targetId, flatten: true }));
        if (!attach.ok) return { attach, session: null, enable: null, other: null };
        const session = attach.result.sessionId;
        const enable = outcome(c.send('Page.enable', {}, session)).then((r) => ({ ...r, ms: Date.now() - start }));
        await sleep(500);
        const other = await outcome(c.send('Browser.getVersion')).then((r) => ({ ...r, ms: Date.now() - start }));
        return { attach: { ok: true }, session, enable: await enable, other };
      }),
    guardHold: (browser) =>
      run(browser, async (c) => {
        const { targetId } = await c.send('Target.createTarget', { url: 'https://ordinary.test/' });
        const { sessionId } = await c.send('Target.attachToTarget', { targetId, flatten: true });
        const start = Date.now();
        const enable = await outcome(c.send('Page.enable', {}, sessionId));
        return { enable: { ...enable, ms: Date.now() - start } };
      }),
    guardBehindSlowPage: (browser, ms) =>
      run(browser, async (c) => {
        const { targetId } = await c.send('Target.createTarget', { url: 'https://ordinary.test/' });
        const { sessionId } = await c.send('Target.attachToTarget', { targetId, flatten: true });
        c.pause();
        const start = Date.now();
        const enable = outcome(c.send('Page.enable', {}, sessionId)).then((r) => ({ ...r, ms: Date.now() - start }));
        const flood = outcome(c.send('Fixture.emitEvents'));
        await sleep(ms);
        c.resume();
        return { enable: await enable, flood: (await flood).ok };
      }),
    subtargetStateSequence: (browser) =>
      run(browser, async (c) => {
        await c.send('Target.setAutoAttach', { autoAttach: true, waitForDebuggerOnStart: false, flatten: true });
        const attached = c.waitEvent((e) => e.method === 'Target.attachedToTarget' && e.params.sessionId === 'CHILD');
        await c.send('Fixture.barrier');
        const { params: { sessionId } } = await attached;
        return {
          title: await outcome(c.send('Runtime.evaluate', { expression: 'document.title' }, sessionId)),
          data: await outcome(c.send('Runtime.evaluate', { expression: 'loadTimeData.data_' }, sessionId)),
          dom: await outcome(c.send('DOM.getDocument', {}, sessionId)),
        };
      }),
    documentLifecycle: (browser, touch, setupFailure, wait = 2000) =>
      run(browser, async (c) => {
        if (touch) {
          const { targetId } = await c.send('Target.createTarget', { url: 'about:blank' });
          const { sessionId } = await c.send('Target.attachToTarget', { targetId, flatten: true });
          await c.send('Page.enable', {}, sessionId);
        }
        await c.send('Target.setAutoAttach', { autoAttach: true, waitForDebuggerOnStart: false, flatten: true });
        const attached = c.waitEvent((e) => e.method === 'Target.attachedToTarget' && e.params.sessionId === 'POPUP');
        await c.send('Fixture.barrier');
        await attached;
        if (!setupFailure) {
          await c.send('Page.enable', {}, 'POPUP');
          const committed = c.waitEvent((e) => e.method === 'Page.frameNavigated' && e.sessionId === 'POPUP');
          await c.send('Schema.getDomains');
          await committed;
        }
        const start = Date.now();
        const answer = await Promise.race([
          outcome(c.send('Runtime.evaluate', { expression: 'document.title' }, 'POPUP')),
          sleep(wait).then(() => ({ ok: false, timedOut: true })),
        ]);
        return { ...answer, ms: Date.now() - start };
      }),
    originFrameSequence: (browser) =>
      run(browser, async (c) => {
        const { targetId } = await c.send('Target.createTarget', { url: 'about:blank' });
        const { sessionId } = await c.send('Target.attachToTarget', { targetId, flatten: true });
        await c.send('Page.enable', {}, sessionId);
        await c.send('Target.setAutoAttach', { autoAttach: true, waitForDebuggerOnStart: false, flatten: true });
        const attached = c.waitEvent((e) => e.method === 'Target.attachedToTarget' && e.params.sessionId === 'POPUP');
        await c.send('Fixture.barrier');
        await attached;
        await c.send('Page.enable', {}, 'POPUP');
        const committed = c.waitEvent((e) => e.method === 'Page.frameNavigated' && e.sessionId === 'POPUP');
        await c.send('Schema.getDomains');
        await committed;
        return outcome(c.send('Runtime.evaluate', { expression: 'document.title' }, 'POPUP'));
      }),
    inheritedParentSequence: (browser) =>
      run(browser, async (c) => {
        await c.send('Target.createTarget', { url: 'about:blank' });
        await c.send('Target.setAutoAttach', { autoAttach: true, waitForDebuggerOnStart: false, flatten: true });
        const attached = c.waitEvent((e) => e.method === 'Target.attachedToTarget' && e.params.sessionId === 'CHILD');
        await c.send('Fixture.barrier');
        await attached;
        await c.send('Page.enable', {}, 'CHILD');
        const committed = c.waitEvent((e) => e.method === 'Page.frameNavigated' && e.sessionId === 'CHILD');
        await c.send('Schema.getDomains');
        await committed;
        const title = await outcome(c.send('Runtime.evaluate', { expression: 'document.title' }, 'CHILD'));
        await c.send('Target.getBrowserContexts');
        return title;
      }),
    inheritedDocumentSequence: (browser) =>
      run(browser, async (c) => {
        const { targetId } = await c.send('Target.createTarget', { url: 'about:blank' });
        const { sessionId } = await c.send('Target.attachToTarget', { targetId, flatten: true });
        await c.send('Page.enable', {}, sessionId);
        const start = Date.now();
        const committed = c.waitEvent((e) => e.method === 'Page.frameNavigated' && e.sessionId === sessionId);
        await c.send('Fixture.barrier');
        await committed;
        const blank = await outcome(c.send('Runtime.evaluate', { expression: 'document.title' }, sessionId));
        const loaded = c.waitEvent((e) => e.method === 'Page.loadEventFired' && e.sessionId === sessionId);
        await c.send('Schema.getDomains');
        await loaded;
        return {
          blank,
          title: await outcome(c.send('Runtime.evaluate', { expression: 'document.title' }, sessionId)),
          dom: await outcome(c.send('DOM.getDocument', {}, sessionId)),
          shot: await outcome(c.send('Page.captureScreenshot', {}, sessionId)),
          ms: Date.now() - start,
          scripts: c.events.filter((e) => e.method === 'Debugger.scriptParsed' && e.sessionId === sessionId).length,
          styles: c.events.filter((e) => e.method === 'CSS.styleSheetAdded' && e.sessionId === sessionId).length,
        };
      }),
    frameGenerationSequence: (browser, mode) =>
      run(browser, async (c) => {
        const { targetId } = await c.send('Target.createTarget', { url: 'about:blank' });
        const { sessionId } = await c.send('Target.attachToTarget', { targetId, flatten: true });
        await c.send('Page.enable', {}, sessionId);
        const barrier = async (method) => {
          await c.send(method);
          await c.send('Browser.getVersion');
        };
        const reads = async () => {
          const results = [];
          for (const [method, params] of [
            ['Page.getFrameTree', {}],
            ['DOM.getDocument', {}],
            ['Page.captureScreenshot', {}],
            ['Input.dispatchMouseEvent', { type: 'mouseMoved', x: 1, y: 1 }],
          ]) results.push(await outcome(c.send(method, params, sessionId)));
          return results;
        };
        await barrier('Fixture.barrier');
        const before = await reads();
        if (!['known', 'absent', 'pending'].includes(mode)) return { before };
        const start = Date.now();
        await barrier('Schema.getDomains');
        const next = await reads();
        await barrier('Target.getBrowserContexts');
        const back = await reads();
        return { before, next, back, ms: Date.now() - start };
      }),
    ordinaryDocumentSequence: (browser, reload) =>
      run(browser, async (c) => {
        const { targetId } = await c.send('Target.createTarget', { url: 'about:blank' });
        const { sessionId } = await c.send('Target.attachToTarget', { targetId, flatten: true });
        await c.send('Page.enable', {}, sessionId);
        const loaded = reload ? c.waitEvent((e) => e.method === 'Page.loadEventFired' && e.sessionId === sessionId, 5000) : null;
        const start = Date.now();
        await c.send('Fixture.barrier');
        if (loaded) {
          await loaded;
          await c.send('Schema.getDomains');
        }
        return {
          title: await outcome(c.send('Runtime.evaluate', { expression: 'document.title' }, sessionId)),
          dom: await outcome(c.send('DOM.getDocument', {}, sessionId)),
          shot: await outcome(c.send('Page.captureScreenshot', {}, sessionId)),
          ms: Date.now() - start,
          loaded: Boolean(loaded),
          scripts: c.events.filter((e) => e.method === 'Debugger.scriptParsed' && e.sessionId === sessionId).length,
          styles: c.events.filter((e) => e.method === 'CSS.styleSheetAdded' && e.sessionId === sessionId).length,
          pauses: c.events.filter((e) => e.method === 'Debugger.paused' && e.sessionId === sessionId).length,
        };
      }),
    documentStateSequence: (browser) =>
      run(browser, async (c) => {
        const { targetId } = await c.send('Target.createTarget', { url: 'about:blank' });
        const { sessionId } = await c.send('Target.attachToTarget', { targetId, flatten: true });
        const before = await outcome(c.send('Runtime.evaluate', { expression: '1' }, sessionId));
        const shot = outcome(c.send('Page.captureScreenshot', {}, sessionId));
        await c.send('Page.enable', {}, sessionId);
        const restored = c.waitEvent((e) => e.method === 'Page.frameNavigated' && e.sessionId === sessionId && e.params.type === 'BackForwardCacheRestore');
        await c.send('Fixture.barrier');
        await restored;
        const after = outcome(c.send('Runtime.evaluate', { expression: 'document.title' }, sessionId));
        await c.send('Schema.getDomains');
        return { before, after: await after, shot: await shot };
      }),
    outlivedCapture: (browser) =>
      run(browser, async (c) => {
        const { targetId } = await c.send('Target.createTarget', { url: 'about:blank' });
        const { sessionId } = await c.send('Target.attachToTarget', { targetId, flatten: true });
        const shot = outcome(c.send('Page.captureScreenshot', {}, sessionId));
        await sleep(200);
        const trigger = await outcome(c.send('Runtime.evaluate', { expression: '1' }, sessionId));
        return { shot: await shot, trigger };
      }),
    sharedWorkerEnded: (browser, url, explicit) =>
      run(browser, async (c) => {
        const auto = (autoAttach) => c.send('Target.setAutoAttach', { autoAttach, waitForDebuggerOnStart: false, flatten: true });
        const worker = (e) => e.method === 'Target.attachedToTarget' && e.params.targetInfo.type === 'shared_worker';
        const detached = (sessionId) => c.waitEvent((e) => e.method === 'Target.detachedFromTarget' && e.params.sessionId === sessionId, 15000).then(() => true, () => false);
        await auto(true);
        const attached = c.waitEvent(worker, 15000);
        const { targetId } = await c.send('Target.createTarget', { url });
        const { params } = await attached;
        const own = explicit ? await c.send('Target.attachToTarget', { targetId: params.targetInfo.targetId, flatten: true }) : null;
        await sleep(1000);
        const gone = detached(params.sessionId);
        const releasing = own ? detached(own.sessionId) : Promise.resolve(true);
        await c.send('Target.closeTarget', { targetId });
        const ended = await gone;
        const released = await releasing;
        await sleep(500);
        await auto(false);
        const again = await outcome(auto(true));
        await outcome(auto(false));
        return { worker: params.targetInfo.targetId, ended, released, again };
      }),
    lateSession: (browser, sessionId, targetId) =>
      run(browser, async (c) => {
        const start = Date.now();
        const enable = outcome(c.send('Page.enable', {}, sessionId)).then((r) => ({ ...r, ms: Date.now() - start }));
        const attach = targetId ? await outcome(c.send('Target.attachToTarget', { targetId, flatten: true })) : null;
        return { enable: await enable, attach };
      }),
    guardFlood: async (browser, count, size) => {
      try {
        const c = await CdpClient.open(getLink(), browser);
        const { targetId } = await c.send('Target.createTarget', { url: 'https://ordinary.test/' });
        const { sessionId } = await c.send('Target.attachToTarget', { targetId, flatten: true });
        const params = size ? { pad: 'x'.repeat(size) } : {};
        for (let i = 0; i < count; i += 1) c.send('Page.enable', params, sessionId).catch(() => {});
        const stream = await Promise.race([c.closed, sleep(60000).then(() => ({ open: true }))]);
        return { stream };
      } catch (error) {
        return { failed: String(error?.message ?? error) };
      }
    },
    targets: (browser) =>
      run(browser, async (c) => {
        const { targetInfos } = await c.send('Target.getTargets');
        return { targets: targetInfos.map(({ targetId, type, url, title, openerId }) => ({ targetId, type, url, title, openerId: openerId ?? '' })) };
      }),
    create: (browser, url) =>
      run(browser, async (c) => {
        const r = await outcome(c.send('Target.createTarget', { url }));
        if (r.ok) await c.send('Target.closeTarget', { targetId: r.result.targetId });
        return r;
      }),
    navigate: (browser, url) =>
      run(browser, async (c) => {
        const { targetId, sessionId } = await c.attachTo('about:blank');
        const r = await outcome(c.send('Page.navigate', { url }, sessionId));
        const href = await c.evaluate('location.href', sessionId);
        await c.send('Target.closeTarget', { targetId });
        return { ...r, href };
      }),
    privileged: (browser, urls) =>
      run(browser, async (c) => {
        const { targetId, sessionId } = await c.attachTo('about:blank');
        const navigate = {};
        for (const url of urls) {
          const r = await outcome(c.send('Page.navigate', { url }, sessionId));
          await sleep(300);
          navigate[url] = { ...r, href: await c.evaluate('location.href', sessionId).catch((e) => `unknown: ${e?.message ?? e}`) };
        }
        await outcome(c.send('Target.closeTarget', { targetId }));
        const create = {};
        for (const url of urls) {
          const r = await outcome(c.send('Target.createTarget', { url }));
          if (r.ok) await outcome(c.send('Target.closeTarget', { targetId: r.result.targetId }));
          create[url] = r;
        }
        return { navigate, create };
      }),
    browserUI: (browser, uiId) =>
      run(browser, async (c) => {
        const isUI = (info) => info?.type === 'browser_ui' || info?.targetId === uiId;
        await c.send('Target.setDiscoverTargets', { discover: true });
        await c.send('Target.setAutoAttach', { autoAttach: true, flatten: true, waitForDebuggerOnStart: false });
        await sleep(1500);
        const { targetInfos } = await c.send('Target.getTargets');
        const out = {
          listed: targetInfos.filter(isUI).length,
          discovered: c.events.filter((e) => e.method === 'Target.targetCreated' && isUI(e.params.targetInfo)).length,
          autoAttached: c.events.filter((e) => e.method === 'Target.attachedToTarget' && isUI(e.params.targetInfo)).length,
        };
        await c.send('Target.setAutoAttach', { autoAttach: false, flatten: true, waitForDebuggerOnStart: false });
        await c.send('Target.setDiscoverTargets', { discover: false });
        for (const [method, params] of [
          ['Target.attachToTarget', { targetId: uiId, flatten: true }],
          ['Target.getTargetInfo', { targetId: uiId }],
          ['Target.activateTarget', { targetId: uiId }],
          ['Browser.getWindowForTarget', { targetId: uiId }],
        ]) {
          out[method] = await outcome(c.send(method, params));
        }
        return out;
      }),
    attach: (browser, targetId) =>
      run(browser, async (c) => {
        const out = {};
        for (const [method, params] of [
          ['Target.attachToTarget', { targetId, flatten: true }],
          ['Target.activateTarget', { targetId }],
          ['Target.exposeDevToolsProtocol', { targetId }],
          ['Target.sendMessageToTarget', { targetId, message: '{}' }],
          ['Browser.getWindowForTarget', { targetId }],
        ]) {
          out[method] = await outcome(c.send(method, params));
        }
        const info = await c.send('Target.getTargetInfo', { targetId });
        out.info = { url: info.targetInfo.url, title: info.targetInfo.title };
        out['Target.closeTarget'] = await outcome(c.send('Target.closeTarget', { targetId }));
        const { targetInfos } = await c.send('Target.getTargets');
        out.closed = out['Target.closeTarget'].ok && !targetInfos.some((t) => t.targetId === targetId);
        return out;
      }),
    closeProtectedOpenedSeenBound: (browser, ordinaryId, priorId, flood) =>
      run(browser, async (c) => {
        await c.send('Target.attachToTarget', { targetId: ordinaryId, flatten: true });
        for (let i = 0; i < flood; i += 1) {
          const created = await outcome(c.send('Target.createTarget', { url: 'about:blank' }));
          if (created.ok && created.result?.targetId) {
            await outcome(c.send('Target.closeTarget', { targetId: created.result.targetId }));
          }
        }
        await c.send('Target.setDiscoverTargets', { discover: false });
        await c.send('Target.setDiscoverTargets', { discover: true });
        await sleep(500);
        const close = await outcome(c.send('Target.closeTarget', { targetId: priorId }));
        const gone = await waitGone(c, priorId, close);
        return { close, gone };
      }),
    closeProtectedOpenedSeenAfterTrim: (browser, ordinaryId, postURL, flood) =>
      run(browser, async (c) => {
        const ordinary = await c.send('Target.attachToTarget', { targetId: ordinaryId, flatten: true });
        await c.send('Page.enable', {}, ordinary.sessionId);
        await c.send('Target.setDiscoverTargets', { discover: true });
        const held = await c.send('Target.createTarget', { url: 'about:blank' });
        for (let i = 0; i < flood; i += 1) {
          const created = await outcome(c.send('Target.createTarget', { url: 'about:blank' }));
          if (created.ok && created.result?.targetId) {
            await outcome(c.send('Target.closeTarget', { targetId: created.result.targetId }));
          }
        }
        const known = new Set((await c.send('Target.getTargets')).targetInfos.map((t) => t.targetId));
        known.add(held.targetId);
        const opened = c.waitEvent(
          (e) =>
            e.method === 'Target.targetCreated' &&
            e.params.targetInfo.openerId === ordinaryId &&
            e.params.targetInfo.type === 'page' &&
            !known.has(e.params.targetInfo.targetId),
          20000,
        );
        await outcome(c.send('Runtime.evaluate', { expression: `Boolean(window.open(${JSON.stringify(postURL)}, '_blank'))`, returnByValue: true, userGesture: true }, ordinary.sessionId));
        const postId = (await opened).params.targetInfo.targetId;
        await sleep(500);
        const close = await outcome(c.send('Target.closeTarget', { targetId: postId }));
        const gone = await waitGone(c, postId, close);
        await outcome(c.send('Target.closeTarget', { targetId: held.targetId }));
        return { close, gone, postId };
      }),
    wireTouchClose: (browser, openerId, popupId, priorId) =>
      run(browser, async (c) => {
        await c.send('Target.attachToTarget', { targetId: openerId, flatten: true });
        const close = await outcome(c.send('Target.closeTarget', { targetId: popupId }));
        const gone = await waitGone(c, popupId, close);
        const prior = await outcome(c.send('Target.closeTarget', { targetId: priorId }));
        const priorGone = await waitGone(c, priorId, prior);
        return { close, gone, prior, priorGone };
      }),
    closeProtected: (browser, targetId, ordinaryId, priorId, postURL, hostId, browserId, untouchedId) =>
      run(browser, async (c) => {
        const untouched = untouchedId
          ? await outcome(c.send('Target.closeTarget', { targetId: untouchedId }))
          : { ok: false, error: { message: 'no untouched target' } };
        const { sessionId } = await c.send('Target.attachToTarget', { targetId, flatten: true });
        await c.send('Page.enable', {}, sessionId);
        const locked = c.waitEvent((e) => e.method === 'Target.detachedFromTarget' && e.params.sessionId === sessionId, 20000).then(
          () => true,
          () => false,
        );
        await observerNavigation(targetId, { delta: -1 });
        const detached = await locked;
        const evaluate = await outcome(c.send('Runtime.evaluate', { expression: 'location.href', returnByValue: true }, sessionId));
        const attach = await outcome(c.send('Target.attachToTarget', { targetId, flatten: true }));
        const activate = await outcome(c.send('Target.activateTarget', { targetId }));
        const close = await outcome(c.send('Target.closeTarget', { targetId }));
        const targetInfos = (await c.send('Target.getTargets')).targetInfos;
        const untouchedGone = untouchedId ? !targetInfos.some((t) => t.targetId === untouchedId) : false;
        const tabGone = close.ok && close.result?.success === true && (await waitGone(c, targetId, close));
        const ordinary = await c.send('Target.attachToTarget', { targetId: ordinaryId, flatten: true });
        await c.send('Page.enable', {}, ordinary.sessionId);
        await c.send('Target.setDiscoverTargets', { discover: true });
        const prior = priorId
          ? await outcome(c.send('Target.closeTarget', { targetId: priorId }))
          : { ok: false, error: { message: 'no prior popup' } };
        const priorGone = priorId ? !(await c.send('Target.getTargets')).targetInfos.some((t) => t.targetId === priorId) : false;
        const known = new Set((await c.send('Target.getTargets')).targetInfos.map((t) => t.targetId));
        if (priorId) known.add(priorId);
        const opened = c.waitEvent(
          (e) =>
            e.method === 'Target.targetCreated' &&
            e.params.targetInfo.openerId === ordinaryId &&
            e.params.targetInfo.type === 'page' &&
            !known.has(e.params.targetInfo.targetId),
          20000,
        );
        await outcome(c.send('Runtime.evaluate', { expression: `Boolean(window.open(${JSON.stringify(postURL)}, '_blank'))`, returnByValue: true, userGesture: true }, ordinary.sessionId));
        const postId = (await opened).params.targetInfo.targetId;
        await sleep(500);
        const post = await outcome(c.send('Target.closeTarget', { targetId: postId }));
        const postGone = post.ok && post.result?.success === true && (await waitGone(c, postId, post));
        const host = await outcome(c.send('Target.closeTarget', { targetId: hostId }));
        const browserTarget = browserId
          ? await outcome(c.send('Target.closeTarget', { targetId: browserId }))
          : { ok: false, error: { message: 'no browser target' } };
        let up = true;
        try {
          await c.send('Target.getTargets');
        } catch {
          up = false;
        }
        return { untouched, untouchedGone, detached, attach, activate, evaluate, close, tabGone, prior, priorGone, post, postGone, host, browserTarget, up };
      }),
    autoAttach: (browser, plainURL) =>
      run(browser, async (c) => {
        const { targetId } = await c.send('Target.createTarget', { url: plainURL });
        await c.send('Target.setDiscoverTargets', { discover: true });
        await c.send('Target.setAutoAttach', { autoAttach: true, flatten: true, waitForDebuggerOnStart: false });
        await c.waitEvent((e) => e.method === 'Target.attachedToTarget' && e.params.targetInfo.targetId === targetId);
        await sleep(1000);
        const attached = c.events.filter((e) => e.method === 'Target.attachedToTarget').map((e) => ({ targetId: e.params.targetInfo.targetId, url: e.params.targetInfo.url, sessionId: e.params.sessionId }));
        const discovered = c.events.filter((e) => e.method === 'Target.targetCreated').map((e) => ({ targetId: e.params.targetInfo.targetId, url: e.params.targetInfo.url, title: e.params.targetInfo.title }));
        await c.send('Target.closeTarget', { targetId });
        return { attached, discovered, plain: targetId };
      }),
    selfErrorRecovery: (browser, away, protectedURL, trials) =>
      run(browser, async (c) => {
        c.callTimeout = 10000;
        const results = [];
        for (let trial = 0; trial < trials; trial += 1) {
          const { targetId } = await c.send('Target.createTarget', { url: away });
          const { sessionId } = await c.send('Target.attachToTarget', { targetId, flatten: true });
          await c.send('Page.enable', {}, sessionId);
          const failed = c.waitEvent((e) => e.method === 'Page.frameNavigated' && e.sessionId === sessionId && e.params.frame.unreachableUrl, 20000);
          await outcome(c.send('Runtime.evaluate', { expression: later(`${protectedURL}?trial=${trial}`) }, sessionId));
          await failed;
          const frame = await outcome(c.send('Page.getFrameTree', {}, sessionId));
          const evaluate = await outcome(c.send('Runtime.evaluate', { expression: 'location.href' }, sessionId));
          const dom = await outcome(c.send('DOM.getDocument', {}, sessionId));
          const screenshot = await outcome(c.send('Page.captureScreenshot', {}, sessionId));
          const reloaded = c.waitEvent((e) => e.method === 'Page.frameNavigated' && e.sessionId === sessionId && e.params.frame.unreachableUrl, 20000);
          const reload = await outcome(c.send('Page.reload', {}, sessionId));
          if (reload.ok) await reloaded;
          const navigate = await outcome(c.send('Page.navigate', { url: away }, sessionId));
          if (navigate.ok) {
            for (let tries = 1; ; tries += 1) {
              const tree = await outcome(c.send('Page.getFrameTree', {}, sessionId));
              if (tree.ok && tree.result?.frameTree?.frame?.url === away) break;
              if (tries >= 200) throw new Error('recovery navigation did not commit');
              await sleep(100);
            }
          }
          const reset = await outcome(c.send('Page.resetNavigationHistory', {}, sessionId));
          const afterReset = await outcome(c.send('Runtime.evaluate', { expression: 'location.href' }, sessionId));
          const close = await outcome(c.send('Target.closeTarget', { targetId }));
          results.push({ frame, evaluate, dom, screenshot, reload, navigate, reset, afterReset, close });
        }
        return { trials: results };
      }),
    sealedURLOrder: (browser, away, order) =>
      run(browser, async (c) => {
        c.callTimeout = 15000;
        const { targetId } = await c.send('Target.createTarget', { url: away });
        const { sessionId } = await c.send('Target.attachToTarget', { targetId, flatten: true });
        await c.send('Page.enable', {}, sessionId);
        await c.send('Fixture.barrier');
        await c.send('Browser.getVersion');
        const started = Date.now();
        const enable = outcome(c.send('Fetch.enable', { patterns: [{ urlPattern: '*' }] }, sessionId)).then((r) => ({ ...r, ms: Date.now() - started }));
        if (order === 'frame-then-target') {
          await sleep(300);
          await c.send('Fixture.step', { name: 'target' });
        }
        return { enable: await enable };
      }),
    errorTargetRace: (browser, away, protectedURL, held = false, browserSession = false, detach = false) =>
      run(browser, async (c) => {
        c.callTimeout = 10000;
        const { targetId } = await c.send('Target.createTarget', { url: away });
        const { sessionId } = await c.send('Target.attachToTarget', { targetId, flatten: true });
        await c.send('Page.enable', {}, sessionId);
        const before = await outcome(c.send('Runtime.evaluate', { expression: '1', returnByValue: true }, sessionId));
        const browserId = browserSession ? (await c.send('Target.attachToBrowserTarget')).sessionId : undefined;
        const outstanding = outcome(c.send('Runtime.callFunctionOn', { functionDeclaration: 'function() { return location.href; }' }, sessionId));
        await c.send('Fixture.barrier');
        await c.send('Browser.getVersion');
        const pending = outcome(c.send('Page.reload', {}, sessionId));
        window.targetRacePending = pending.then((r) => { window.targetRaceSettled = r; return r; });
        const earlyAttach = held ? outcome(c.send('Target.attachToTarget', { targetId, flatten: true }, browserId)).then((r) => { window.targetRaceAttachSettled = r; return r; }) : null;
        const earlyClose = held ? outcome(c.send('Target.closeTarget', { targetId }, browserId)).then((r) => { window.targetRaceCloseSettled = r; return r; }) : null;
        await c.send('Browser.getVersion', {}, browserId);
        window.targetRaceReady = true;
        if (held) {
          await new Promise((resolve) => { window.targetRaceContinue = resolve; });
          await c.send('Schema.getDomains');
        }
        const results = { before, reload: await pending, outstanding: await outstanding };
        if (held) Object.assign(results, { earlyAttach: await earlyAttach, earlyClose: await earlyClose });
        const probes = {
          'Runtime.evaluate': { expression: 'location.href', returnByValue: true },
          'Runtime.callFunctionOn': { functionDeclaration: 'function() { return location.href; }' },
          'DOM.getDocument': {},
          'DOMSnapshot.captureSnapshot': { computedStyles: [] },
          'Page.captureScreenshot': {},
          'Page.startScreencast': {},
          'Page.printToPDF': {},
          'Debugger.pause': {},
          'scriptedReload': { scriptToEvaluateOnLoad: 'window.__guardRan = true' },
          'protectedNavigate': { url: protectedURL },
          'scriptNavigate': { url: 'javascript:window.__guardRan=true' },
        };
        for (const [name, params] of Object.entries(probes)) {
          const method = name === 'scriptedReload' ? 'Page.reload' : name.endsWith('Navigate') ? 'Page.navigate' : name;
          results[name] = await outcome(c.send(method, params, sessionId));
        }
        results.navigate = await outcome(c.send('Page.navigate', { url: away }, sessionId));
        await c.send('Browser.getVersion');
        results.reset = await outcome(c.send('Page.resetNavigationHistory', {}, sessionId));
        results.afterReset = await outcome(c.send('Runtime.evaluate', { expression: 'location.href' }, sessionId));
        results.pageClose = await outcome(c.send('Page.close', {}, sessionId));
        results.close = await outcome(c.send('Target.closeTarget', { targetId }));
        const gone = (e) => e.method === 'Target.detachedFromTarget' && e.params.sessionId === sessionId;
        const detached = detach ? await c.waitEvent(gone, 5000).then(() => true, () => false) : c.events.some(gone);
        return { answers: results, detached };
      }),
    errorPage: (browser, targetId, sevenURL) =>
      run(browser, async (c) => {
        await c.send('Target.setDiscoverTargets', { discover: true });
        const { sessionId } = await c.send('Target.attachToTarget', { targetId, flatten: true });
        await c.send('Page.enable', {}, sessionId);
        const before = (await c.send('Page.getFrameTree', {}, sessionId)).frameTree.frame.url;
        const failed = (e) => e.method === 'Page.frameNavigated' && e.sessionId === sessionId && e.params.frame.unreachableUrl;
        const committed = c.waitEvent(failed, 20000);
        await observerNavigation(targetId, { url: sevenURL });
        const { params } = await committed;
        await sleep(500);
        const gone = () => c.events.some((e) => e.method === 'Target.detachedFromTarget' && e.params.sessionId === sessionId);
        const detached = gone();
        const { targetInfos } = await c.send('Target.getTargets');
        const listed = targetInfos.find((t) => t.targetId === targetId) ?? null;
        const { targetInfo } = await c.send('Target.getTargetInfo', { targetId });
        const reload = await outcome(c.send('Page.reload', {}, sessionId));
        await sleep(500);
        const heldURL = (await c.send('Page.getFrameTree', {}, sessionId)).frameTree.frame.url;
        const blank = await outcome(c.send('Page.navigate', { url: 'about:blank' }, sessionId));
        const href = (await c.send('Page.getFrameTree', {}, sessionId)).frameTree.frame.url;
        const unchanged = href === heldURL;
        const leaked = JSON.stringify(c.events.filter((e) => e.method.startsWith('Target.'))).includes(sevenURL);
        const restore = c.waitEvent((e) => e.method === 'Target.detachedFromTarget' && e.params.sessionId === sessionId, 20000).then(
          () => true,
          () => false,
        );
        await observerNavigation(targetId, { delta: -2 });
        const locked = await restore;
        const after = await outcome(c.send('Runtime.evaluate', { expression: 'location.href' }, sessionId));
        const reattach = await outcome(c.send('Target.attachToTarget', { targetId, flatten: true }));
        const close = await outcome(c.send('Target.closeTarget', { targetId }));
        const other = await c.attachTo('about:blank');
        await c.send('Page.enable', {}, other.sessionId);
        const second = c.waitEvent((e) => e.method === 'Page.frameNavigated' && e.sessionId === other.sessionId && e.params.frame.unreachableUrl, 20000);
        await c.send('Runtime.evaluate', { expression: later(sevenURL) }, other.sessionId);
        await second;
        const listedFailed = await listedOnceCommitted(c, other.targetId);
        await sleep(300);
        const mark = c.events.length;
        const landing = landsBlanked(c, other.sessionId);
        const wiped = await outcome(c.send('Page.navigate', { url: blanked }, other.sessionId));
        const landed = await landing;
        const listedError = await listedOnceBlanked(c, other.targetId);
        const historyError = await outcome(c.send('Page.getNavigationHistory', {}, other.sessionId));
        const wipeNamed = JSON.stringify(c.events.slice(mark).filter((e) => e.sessionId === other.sessionId || e.params?.targetInfo?.targetId === other.targetId)).includes(new URL(sevenURL).origin);
        const closeError = await outcome(c.send('Target.closeTarget', { targetId: other.targetId }));
        const shown = JSON.stringify(c.events.filter((e) => e.method.startsWith('Target.'))).includes(sevenURL);
        return { before, unreachable: params.frame.unreachableUrl, detached, listed, info: { url: targetInfo.url, title: targetInfo.title }, reload, blank, href, unchanged, leaked: leaked || shown, locked, after, reattach, close, wiped, landed, wipeNamed, historyError, listedFailed, listedError, closeError };
      }),
    restoreRace: (browser, targetId, sevenOrigin) =>
      run(browser, async (c) => {
        const { sessionId } = await c.send('Target.attachToTarget', { targetId, flatten: true });
        const before = (await c.send('Page.getFrameTree', {}, sessionId)).frameTree.frame.url;
        const seen = [];
        let probes = 0;
        let stuck = 0;
        const probe = (sid) => {
          probes += 1;
          const r = outcome(c.send('Runtime.evaluate', { expression: 'location.href', returnByValue: true }, sid)).then((o) => {
            if (o.ok) seen.push(o.result.result?.value ?? '');
          });
          return Promise.race([r, sleep(1000).then(() => (stuck += 1))]);
        };
        const gone = c.waitEvent((e) => e.method === 'Target.detachedFromTarget' && e.params.sessionId === sessionId, 20000).then(
          () => true,
          () => false,
        );
        let done = false;
        gone.then(() => {
          done = true;
        });
        await observerNavigation(targetId, { delta: -1 });
        const deadline = Date.now() + 5000;
        let attaches = 0;
        while (Date.now() < deadline) {
          const burst = [probe(sessionId), probe(sessionId), probe(sessionId)];
          const a = await Promise.race([outcome(c.send('Target.attachToTarget', { targetId, flatten: true })), sleep(1000).then(() => ({ ok: false }))]);
          if (a.ok) {
            attaches += 1;
            burst.push(probe(a.result.sessionId));
          }
          await Promise.all(burst);
          if (done) break;
        }
        const detached = await gone;
        for (let i = 0; i < 5; i += 1) await Promise.all([probe(sessionId), probe(sessionId)]);
        const after = await outcome(c.send('Runtime.evaluate', { expression: 'location.href' }, sessionId));
        const reattach = await outcome(c.send('Target.attachToTarget', { targetId, flatten: true }));
        const href = await observerHref(targetId);
        const close = await outcome(c.send('Target.closeTarget', { targetId }));
        const tabGone = await waitGone(c, targetId, close);
        const leaked = seen.filter((h) => h.startsWith(sevenOrigin));
        return { before, probes, stuck, attaches, leaked, detached, after, reattach, href, close, tabGone };
      }),
    biosGuardIDs: (browser) =>
      run(browser, async (c) => {
        const { targetId } = await c.send('Target.createTarget', { url: 'about:blank' });
        let id = 2 ** 30;
        const send = (method, params = {}, sessionId) => {
          const next = id++;
          return outcome(c.sendRaw(next, JSON.stringify({ id: next, method, params, sessionId })));
        };
        const attach = await send('Target.attachToTarget', { targetId, flatten: true });
        if (!attach.ok) return { attach };
        const { sessionId } = attach.result;
        const fetch = await send('Fetch.enable', {}, sessionId);
        const tree = await send('Page.getFrameTree', {}, sessionId);
        const plain = await send('Runtime.evaluate', { expression: '1', returnByValue: true }, sessionId);
        id = 0x70000000 - 1;
        const boundary = await send('Runtime.evaluate', { expression: '1', returnByValue: true }, sessionId);
        return { attach, fetch, tree, plain, boundary };
      }),
    callBookkeeping: (browser) =>
      run(browser, async (c) => {
        const { targetId } = await c.send('Target.createTarget', { url: 'about:blank' });
        const { sessionId } = await c.send('Target.attachToTarget', { targetId, flatten: true });
        await c.send('Page.enable', {}, sessionId);
        window.callReady = true;
        await new Promise((resolve) => { window.callStart = resolve; });
        window.callHistory = await outcome(c.send('Page.navigateToHistoryEntry', { entryId: 8 }, sessionId));
        const { id, reuse } = await new Promise((resolve) => { window.callFinish = (id, reuse) => resolve({ id, reuse }); });
        let reserved;
        if (reuse) reserved = await outcome(c.sendRaw(id, JSON.stringify({ id, method: 'Page.enable', sessionId })));
        const ordinary = await outcome(c.send('Browser.getVersion'));
        await c.send('Fixture.barrier');
        window.callResult = { history: window.callHistory, reserved, ordinary, messages: c.messages.map((m) => JSON.parse(m)) };
        return window.callResult;
      }),
    clientCallBookkeeping: (browser) =>
      run(browser, async (c) => {
        const raw = (id, method) => JSON.stringify({ id, method });
        const reserved = await outcome(c.sendRaw(0x70000000, raw(0x70000000, 'Fixture.barrier')));
        const aboveReserved = await outcome(c.sendRaw(0x70000001, raw(0x70000001, 'Fixture.barrier')));
        const original = outcome(c.sendRaw(77, raw(77, 'Browser.getVersion')));
        const duplicate = new Promise((resolve) => {
          const off = c.onMessage((text) => {
            const m = JSON.parse(text);
            if (m.id === 77 && m.error) {
              off();
              resolve({ ok: false, error: m.error });
            }
          });
        });
        await c.write(frameMessage(raw(77, 'Browser.getVersion')));
        const refused = await duplicate;
        const ordinary = await outcome(c.send('Fixture.releaseReplies'));
        await c.send('Fixture.barrier');
        const messages = c.messages.map((m) => JSON.parse(m));
        const replies = messages.filter((m) => m.id === 77 && m.result && !m.sessionId);
        const unmatched = messages.filter((m) => m.id === 88 || (m.id === 77 && m.sessionId)).length;
        await original;
        return { reserved, aboveReserved, duplicate: refused, original: { ok: replies.length === 1 }, ordinary, unmatched };
      }),
    historyCacheProof: (browser) =>
      run(browser, async (c) => {
        const { targetId } = await c.send('Target.createTarget', { url: 'about:blank' });
        const { sessionId } = await c.send('Target.attachToTarget', { targetId, flatten: true });
        await c.send('Page.enable', {}, sessionId);
        window.historyCacheLocal = await outcome(c.send('Page.navigateToHistoryEntry', { entryId: 7 }, sessionId));
        window.historyCacheReady = true;
        await new Promise((resolve) => { window.historyCacheContinue = resolve; });
        window.historyCacheFresh = await outcome(c.send('Page.navigateToHistoryEntry', { entryId: 8 }, sessionId));
        return { local: window.historyCacheLocal, fresh: window.historyCacheFresh };
      }),
    historyTrees: (browser, targetId) =>
      run(browser, async (c) => {
        if (!targetId) ({ targetId } = await c.send('Target.createTarget', { url: 'about:blank' }));
        const { sessionId } = await c.send('Target.attachToTarget', { targetId, flatten: true });
        const pendingFrame = outcome(c.send('Page.getFrameTree', {}, sessionId));
        const pendingResource = outcome(c.send('Page.getResourceTree', {}, sessionId));
        const [frame, resource] = await Promise.all([pendingFrame, pendingResource]);
        const after = await outcome(c.send('Page.getResourceTree', {}, sessionId));
        const script = await outcome(c.send('Runtime.evaluate', { expression: 'true' }, sessionId));
        return { frame, resource, script, after };
      }),
    historyTreesLatch: (browser, targetId) =>
      run(browser, async (c) => {
        if (!targetId) ({ targetId } = await c.send('Target.createTarget', { url: 'about:blank' }));
        const { sessionId } = await c.send('Target.attachToTarget', { targetId, flatten: true });
        const frame = await outcome(c.send('Page.getFrameTree', {}, sessionId));
        const resource = await outcome(c.send('Page.getResourceTree', {}, sessionId));
        const history = await outcome(c.send('Page.getNavigationHistory', {}, sessionId));
        const close = await outcome(c.send('Target.closeTarget', { targetId }));
        return { frame, resource, history, close };
      }),
    initialHistory: (browser) =>
      run(browser, async (c) => {
        const { targetId } = await c.send('Target.createTarget', { url: 'about:blank' });
        const { sessionId } = await c.send('Target.attachToTarget', { targetId, flatten: true });
        return outcome(c.send('Runtime.evaluate', { expression: 'true', returnByValue: true }, sessionId));
      }),
    historyWorkflow: (browser, start, authorize, finish) =>
      run(browser, async (c) => {
        const { targetId, sessionId } = await c.attachTo(start);
        await c.send('Page.enable', {}, sessionId);
        const failed = c.waitEvent((e) => e.method === 'Page.frameNavigated' && e.sessionId === sessionId && e.params.frame.unreachableUrl, 10000);
        await c.send('Runtime.evaluate', { expression: later(authorize) }, sessionId);
        await failed;
        const loaded = c.waitEvent((e) => e.method === 'Page.frameNavigated' && e.sessionId === sessionId && e.params.frame.url === finish && !e.params.frame.unreachableUrl, 10000);
        const navigate = await outcome(c.send('Page.navigate', { url: finish }, sessionId));
        const committed = await loaded;
        const committedAt = c.events.indexOf(committed);
        await c.waitEvent((e) => e.method === 'Page.loadEventFired' && e.sessionId === sessionId && c.events.indexOf(e) > committedAt, 10000);
        const recovered = await outcome(c.send('Runtime.evaluate', { expression: 'location.href', returnByValue: true }, sessionId));
        const reset = await outcome(c.send('Page.resetNavigationHistory', {}, sessionId));
        const afterReset = await outcome(c.send('Runtime.evaluate', { expression: 'location.href', returnByValue: true }, sessionId));
        const fresh = await c.attachTo(finish);
        const newTab = await outcome(c.send('Runtime.evaluate', { expression: 'location.href', returnByValue: true }, fresh.sessionId));
        await c.send('Target.closeTarget', { targetId });
        await c.send('Target.closeTarget', { targetId: fresh.targetId });
        return { navigate, recovered, historyReset: reset, afterReset, newTab };
      }),
    historyConformance: (browser, targetId) =>
      run(browser, async (c) => {
        const { sessionId } = await c.send('Target.attachToTarget', { targetId, flatten: true });
        await c.send('Page.getNavigationHistory', {}, sessionId);
        window.historyConformanceOutcomes = new Promise((resolve) => { window.historyConformanceFinish = resolve; });
        window.historyConformanceReady = true;
        await new Promise((resolve) => { window.historyConformanceFire = resolve; });
        const methods = {
          'Runtime.evaluate': { expression: "(window.__guardRan = (window.__guardRan || 0) + 1, location.origin + '|' + window.sevenSecret)", returnByValue: true },
          'Runtime.callFunctionOn': { functionDeclaration: 'function() { window.__guardRan = (window.__guardRan || 0) + 1; }', executionContextId: 1 },
          'DOM.getDocument': {},
          'Input.insertText': { text: 'guard-probe' },
          'Page.captureScreenshot': {},
          'Accessibility.getFullAXTree': {},
          'IO.read': { handle: 'guard-probe' },
        };
        window.historyConformanceResult = Object.fromEntries(await Promise.all(Object.entries(methods).map(async ([method, params]) => [method, await outcome(c.send(method, params, sessionId))])));
        window.historyConformanceFinish(window.historyConformanceResult);
        return { ...window.historyConformanceResult };
      }),
    popup: (browser, openerId) =>
      run(browser, async (c) => {
        const { targetInfos } = await c.send('Target.getTargets');
        const popup = targetInfos.find((t) => t.openerId === openerId);
        if (!popup) return { error: 'no popup' };
        return { url: popup.url, attach: await outcome(c.send('Target.attachToTarget', { targetId: popup.targetId, flatten: true })) };
      }),
    history: (browser, targetId, sevenURL) =>
      run(browser, async (c) => {
        const { sessionId } = await c.send('Target.attachToTarget', { targetId, flatten: true });
        const { entries } = await c.send('Page.getNavigationHistory', {}, sessionId);
        const seven = entries.find((e) => e.url.startsWith(sevenURL));
        const plain = entries.find((e) => !e.url.startsWith(sevenURL) && e.url !== 'about:blank');
        const refused = await outcome(c.send('Page.navigateToHistoryEntry', { entryId: seven.id }, sessionId));
        const allowed = await outcome(c.send('Page.navigateToHistoryEntry', { entryId: plain.id }, sessionId));
        await c.send('Target.detachFromTarget', { sessionId });
        return { refused, allowed, entries: entries.length };
      }),
    cookies: (browser, allowedURL, sevenURL, sevenHost) =>
      run(browser, async (c) => {
        const { targetId, sessionId } = await c.attachTo('about:blank');
        const out = {
          setAllowed: await outcome(c.send('Network.setCookie', { name: 'allowed', value: '1', url: allowedURL }, sessionId)),
          setSevenURL: await outcome(c.send('Network.setCookie', { name: 'x', value: '1', url: sevenURL }, sessionId)),
          setSevenDomain: await outcome(c.send('Network.setCookie', { name: 'x', value: '1', domain: sevenHost, path: '/' }, sessionId)),
          setOtherPort: await outcome(c.send('Network.setCookie', { name: 'x', value: '1', url: `http://${sevenHost}:1/` }, sessionId)),
          setPartitioned: await outcome(c.send('Network.setCookie', { name: 'x', value: '1', url: allowedURL, secure: true, partitionKey: { topLevelSite: `http://${sevenHost}`, hasCrossSiteAncestor: false } }, sessionId)),
          setCookies: await outcome(c.send('Network.setCookies', { cookies: [{ name: 'y', value: '1', url: allowedURL }, { name: 'x', value: '1', domain: sevenHost }] }, sessionId)),
          storageSet: await outcome(c.send('Storage.setCookies', { cookies: [{ name: 'x', value: '1', domain: sevenHost, path: '/' }] })),
          deleteSeven: await outcome(c.send('Network.deleteCookies', { name: 'seven', url: sevenURL }, sessionId)),
          clearBrowser: await outcome(c.send('Network.clearBrowserCookies', {}, sessionId)),
          storageClear: await outcome(c.send('Storage.clearCookies', {})),
          storageGet: await names(c, 'Storage.getCookies', {}),
          all: await names(c, 'Network.getAllCookies', {}, sessionId),
          byURL: await names(c, 'Network.getCookies', { urls: [sevenURL, allowedURL] }, sessionId),
        };
        await c.send('Target.closeTarget', { targetId });
        return out;
      }),
    raw: (browser, messages) =>
      run(browser, async (c) => {
        const out = [];
        for (const [id, text] of messages) {
          const r = await outcome(c.sendRaw(id, text));
          if (r.ok && r.result.targetId) {
            const { targetInfo } = await c.send('Target.getTargetInfo', { targetId: r.result.targetId });
            r.url = targetInfo.url;
            await c.send('Target.closeTarget', { targetId: r.result.targetId });
          }
          out.push(r);
        }
        return { out };
      }),
    sockets: (browser, pageURL, targets) =>
      run(browser, async (c) => {
        const { targetId, sessionId } = await c.attachTo(pageURL);
        await c.send('Network.enable', {}, sessionId);
        const expression = `Promise.all(${JSON.stringify(targets)}.map((base) => Promise.all([
          new Promise((resolve) => { const ws = new WebSocket(base.replace(/^http/, 'ws') + '/ws'); ws.onopen = () => ws.send('hi'); ws.onmessage = () => { ws.close(); resolve(true); }; ws.onerror = () => resolve(false); }),
          new Promise((resolve) => { const es = new EventSource(base + '/sse'); es.onmessage = () => { es.close(); resolve(true); }; es.onerror = () => { es.close(); resolve(false); }; }),
        ])))`;
        const opened = await c.evaluate(expression, sessionId);
        await sleep(500);
        const owner = new Map();
        for (const e of c.events) {
          const url = e.params?.url ?? e.params?.request?.url;
          if (e.sessionId === sessionId && e.params?.requestId && url) {
            const base = targets.find((t) => url.replace(/^ws/, 'http').startsWith(t));
            if (base && !owner.has(e.params.requestId)) owner.set(e.params.requestId, base);
          }
        }
        const counts = Object.fromEntries(targets.map((t) => [t, {}]));
        let leaked = '';
        for (const e of c.events) {
          const base = owner.get(e.params?.requestId);
          if (!base) continue;
          counts[base][e.method] = (counts[base][e.method] ?? 0) + 1;
          if (base === targets[0] && /secret/.test(JSON.stringify(e))) leaked = e.method;
        }
        await c.send('Target.closeTarget', { targetId });
        return { opened, counts, leaked };
      }),
    navInit: (browser, base, tag, start, next, away) =>
      run(browser, async (c) => {
        const { targetId, sessionId } = await c.attachTo(start);
        await instrument(c, sessionId, base, tag);
        const before = await load(c, sessionId, next);
        await c.evaluate(beacon(base, tag), sessionId);
        const detached = await leave(c, sessionId, away);
        return { targetId, before, detached };
      }),
    leaveFor: (browser, start, away) =>
      run(browser, async (c) => {
        const { targetId, sessionId } = await c.attachTo(start);
        await c.send('Page.enable', {}, sessionId);
        const detached = await leave(c, sessionId, away);
        const after = await outcome(c.send('Runtime.evaluate', { expression: 'location.href' }, sessionId));
        const href = await observerHref(targetId);
        const fresh = await outcome(c.send('Target.attachToTarget', { targetId, flatten: true }));
        const content = fresh.ok ? await outcome(c.send('Runtime.evaluate', { expression: '1' }, fresh.result.sessionId)) : null;
        const close = await outcome(c.send('Target.closeTarget', { targetId }));
        const gone = await waitGone(c, targetId, close);
        return { targetId, detached, after, href, fresh, content, close, gone };
      }),
    closeTarget: (browser, targetId) =>
      run(browser, async (c) => {
        const close = await outcome(c.send('Target.closeTarget', { targetId }));
        const gone = await waitGone(c, targetId, close);
        return { close, gone };
      }),
    redirectSettles: (browser, start, away, next, direct) =>
      run(browser, async (c) => {
        const { targetId, sessionId } = await c.attachTo(start);
        for (const domain of ['Page', 'Network', 'Runtime']) await c.send(`${domain}.enable`, {}, sessionId);
        await c.send('Fetch.enable', { patterns: [{ urlPattern: '*', requestStage: 'Request' }, { urlPattern: '*', requestStage: 'Response' }] }, sessionId);
        const refused = [];
        let paused = 0;
        c.on((e) => {
          if (e.method !== 'Fetch.requestPaused' || e.sessionId !== sessionId) return;
          paused += 1;
          c.send('Fetch.continueRequest', { requestId: e.params.requestId }, sessionId).catch((error) => refused.push(error?.cdp?.message ?? String(error)));
        });
        const failed = await Promise.race([
          c.waitEvent((e) => e.method === 'Page.frameNavigated' && e.sessionId === sessionId && e.params.frame.unreachableUrl, 15000).then(() => true, () => false),
          c.send('Page.navigate', { url: away }, sessionId).then(() => sleep(15000)).then(() => false),
        ]);
        await sleep(300);
        const start2 = Date.now();
        const guarded = await Promise.race([outcome(c.send('Page.navigate', { url: next }, sessionId)), sleep(12000).then(() => ({ ok: false, error: { message: 'no answer in 12 s' } }))]);
        const guardedMs = Date.now() - start2;
        const committed = await c.waitEvent((e) => e.method === 'Page.frameNavigated' && e.sessionId === sessionId && e.params.frame.url === next, 10000).then(() => true, () => false);
        const directSeen = await c.waitEvent((e) => e.method === 'Page.frameNavigated' && e.sessionId === sessionId && e.params.frame.url === direct, 25000).then(() => true, () => false);
        await outcome(c.send('Target.closeTarget', { targetId }));
        return { targetId, failed, guarded, guardedMs, committed, direct: directSeen, paused, refused, seen: JSON.stringify(c.events) };
      }),
    redirectSecret: (browser, start, away) =>
      run(browser, async (c) => {
        await c.send('Target.setDiscoverTargets', { discover: true });
        const { targetId, sessionId } = await c.attachTo(start);
        for (const domain of ['Page', 'Network', 'Runtime', 'DOM', 'Log']) await c.send(`${domain}.enable`, {}, sessionId);
        c.on((e) => {
          if (e.method === 'Page.screencastFrame' && e.sessionId === sessionId) c.send('Page.screencastFrameAck', { sessionId: e.params.sessionId }, sessionId).catch(() => {});
        });
        await c.send('Page.startScreencast', { format: 'jpeg', quality: 10, everyNthFrame: 1 }, sessionId);
        await c.send('Runtime.evaluate', { expression: 'setInterval(() => { document.body.style.background = `hsl(${Date.now() % 360} 50% 50%)`; }, 30); true' }, sessionId);
        await c.waitEvent((e) => e.method === 'Page.screencastFrame' && e.sessionId === sessionId, 10000).catch(() => null);
        const shots = [];
        const first = await Promise.race([outcome(c.send('Page.captureScreenshot', { format: 'jpeg', quality: 10 }, sessionId)), sleep(15000).then(() => ({ ok: false, error: { message: 'no answer in 15 s' } }))]);
        shots.push({ ok: first.ok, at: c.events.length, message: first.error?.message ?? '' });
        let capturing = true;
        const capture = (async () => {
          while (capturing) {
            const r = outcome(c.send('Page.captureScreenshot', { format: 'jpeg', quality: 10 }, sessionId)).then((o) => shots.push({ ok: o.ok, at: c.events.length, message: o.error?.message ?? '' }));
            await Promise.race([r, sleep(1500)]);
          }
        })();
        const committed = c.waitEvent((e) => e.method === 'Page.frameNavigated' && e.sessionId === sessionId && e.params.frame.unreachableUrl, 20000);
        await c.send('Runtime.evaluate', { expression: later(away) }, sessionId);
        const { params } = await committed;
        const framesBefore = c.events.filter((e) => e.method === 'Page.screencastFrame' && e.sessionId === sessionId).length;
        const committedAt = c.events.findIndex((e) => e.method === 'Page.frameNavigated' && e.sessionId === sessionId && e.params.frame.unreachableUrl);
        await sleep(1500);
        capturing = false;
        await capture;
        await sleep(1000);
        const shotsAfter = shots.filter((x) => x.ok && x.at > committedAt).length;
        const shotsBefore = shots.filter((x) => x.ok && x.at <= committedAt).length;
        const framesOnError = c.events.slice(committedAt + 1).filter((e) => e.method === 'Page.screencastFrame' && e.sessionId === sessionId).length;
        const ask = (method, params = {}) => outcome(c.send(method, params, sessionId));
        const answers = {
          'Runtime.evaluate': await ask('Runtime.evaluate', { expression: 'JSON.stringify(globalThis.loadTimeData?.data_ ?? null) + document.documentElement.outerHTML + location.href', returnByValue: true }),
          'DOM.getDocument': await ask('DOM.getDocument', { depth: -1, pierce: true }),
          'Page.captureSnapshot': await ask('Page.captureSnapshot'),
          'Page.getNavigationHistory': await ask('Page.getNavigationHistory'),
          'Page.getFrameTree': await ask('Page.getFrameTree'),
          'Page.getResourceTree': await ask('Page.getResourceTree'),
          'Target.getTargetInfo': await outcome(c.send('Target.getTargetInfo', { targetId })),
          'Target.getTargets': await outcome(c.send('Target.getTargets')),
        };
        answers['Page.addScriptToEvaluateOnNewDocument'] = await ask('Page.addScriptToEvaluateOnNewDocument', { source: 'console.log(document.documentElement.outerHTML, JSON.stringify(globalThis.loadTimeData?.data_ ?? null))' });
        const domStart = c.events.length;
        answers['DOM.enable'] = await ask('DOM.enable');
        answers['javascript:'] = await ask('Page.navigate', { url: 'javascript:console.log(document.documentElement.outerHTML)' });
        answers['Page.reload with a script'] = await ask('Page.reload', { scriptToEvaluateOnLoad: 'console.log(document.documentElement.outerHTML, JSON.stringify(globalThis.loadTimeData?.data_ ?? null))' });
        const reloaded = c.waitEvent((e) => e.method === 'Page.frameNavigated' && e.sessionId === sessionId && e.params.frame.unreachableUrl, 20000);
        answers['Page.reload'] = await ask('Page.reload');
        await reloaded;
        await sleep(800);
        answers.evaluateReloaded = await ask('Runtime.evaluate', { expression: 'document.documentElement.outerHTML', returnByValue: true });
        const detached = c.events.some((e) => e.method === 'Target.detachedFromTarget' && e.params.sessionId === sessionId);
        const domQuiet = !c.events.slice(domStart).some((e) => e.sessionId === sessionId && e.method.startsWith('DOM.'));
        const landing = landsBlanked(c, sessionId);
        const blank = await ask('Page.navigate', { url: blanked });
        const landed = await landing;
        const listed = await listedOnceBlanked(c, targetId);
        answers.historyAfter = await ask('Page.getNavigationHistory');
        answers.evaluateAfter = await ask('Runtime.evaluate', { expression: 'location.href', returnByValue: true });
        const close = await outcome(c.send('Target.closeTarget', { targetId }));
        await sleep(300);
        return { unreachable: params.frame.unreachableUrl, detached, answers, blank, landed, listed, close, domQuiet, framesBefore, framesOnError, shotsBefore, shotsAfter, shotMessages: [...new Set(shots.map((x) => x.message))], seen: JSON.stringify([answers, c.events.filter((e) => e.method !== 'Page.screencastFrame')]) };
      }),
    navPopup: (browser, base, tag, opener, popup, away, direct) =>
      run(browser, async (c) => {
        const { targetId, sessionId } = await c.attachTo(opener);
        await c.send('Target.setAutoAttach', { autoAttach: true, waitForDebuggerOnStart: true, flatten: true });
        const isPopup = (e) => e.method === 'Target.attachedToTarget' && e.params.targetInfo.openerId === targetId;
        const attached = c.waitEvent(isPopup, 20000);
        await c.send('Runtime.evaluate', { expression: `Boolean(window.open(${JSON.stringify(popup)}))`, userGesture: true }, sessionId);
        const ev = await attached;
        const ps = ev.params.sessionId;
        const out = { popup: ev.params.targetInfo.targetId, url: ev.params.targetInfo.url, waiting: ev.params.waitingForDebugger };
        await instrument(c, ps, base, tag);
        await c.send('Runtime.runIfWaitingForDebugger', {}, ps);
        out.before = await load(c, ps, `${popup}&again=1`);
        await c.evaluate(beacon(base, tag), ps);
        out.detached = await leave(c, ps, away);
        const seen = c.events.filter(isPopup).length;
        await c.send('Runtime.evaluate', { expression: `Boolean(window.open(${JSON.stringify(direct)}))`, userGesture: true }, sessionId);
        for (let i = 0; i < 150; i += 1) {
          const { targetInfos } = await c.send('Target.getTargets');
          out.popups = targetInfos.filter((t) => t.openerId === targetId).map((t) => ({ targetId: t.targetId, url: t.url }));
          if (out.popups.length > 1 && out.popups.every((p) => p.url)) break;
          await sleep(100);
        }
        await sleep(500);
        out.direct = c.events.filter(isPopup).slice(seen).map((e) => e.params.targetInfo.url);
        await c.send('Target.setAutoAttach', { autoAttach: false, waitForDebuggerOnStart: false, flatten: true });
        return out;
      }),
    unparsedPopup: (browser, opener, popup, markers) =>
      run(browser, async (c) => {
        const { targetId, sessionId } = await c.attachTo(opener);
        await c.send('Target.setDiscoverTargets', { discover: true });
        await c.send('Target.setAutoAttach', { autoAttach: true, waitForDebuggerOnStart: true, flatten: true });
        const start = c.events.length;
        await c.send('Runtime.evaluate', { expression: `Boolean(window.open(${JSON.stringify(popup)}))`, userGesture: true }, sessionId);
        await sleep(3000);
        const { targetInfos } = await c.send('Target.getTargets');
        const popups = targetInfos.filter((t) => t.openerId === targetId).map(({ targetId: id, url, title }) => ({ targetId: id, url, title }));
        const out = { opener: targetId, popups, attach: {}, cookies: {} };
        for (const p of popups) {
          const r = await outcome(c.send('Target.attachToTarget', { targetId: p.targetId, flatten: true }));
          out.attach[p.targetId] = r;
          if (r.ok) out.cookies[p.targetId] = await outcome(c.evaluate('document.cookie', r.result.sessionId));
        }
        for (const e of c.events.slice(start).filter((e) => e.method === 'Target.attachedToTarget' && e.params.targetInfo.openerId === targetId)) {
          out.cookies[e.params.sessionId] = await outcome(c.evaluate('document.cookie', e.params.sessionId));
        }
        const seen = JSON.stringify(c.events.slice(start)) + JSON.stringify(out);
        out.leaked = markers.filter((m) => seen.includes(m));
        await c.send('Target.setAutoAttach', { autoAttach: false, waitForDebuggerOnStart: false, flatten: true });
        await c.send('Target.setDiscoverTargets', { discover: false });
        return out;
      }),
    watchTargets: async (browser) => {
      const c = await CdpClient.open(getLink(), browser);
      await c.send('Target.setDiscoverTargets', { discover: true });
      watching = c;
      return { ok: true };
    },
    watchFragments: async (browser) => {
      const c = await CdpClient.open(getLink(), browser);
      await c.send('Target.setDiscoverTargets', { discover: true });
      await c.send('Target.setAutoAttach', { autoAttach: true, flatten: true, waitForDebuggerOnStart: false });
      watching = c;
      return { ok: true };
    },
    watchedFragments: async (targetIds, mark) => {
      const c = watching;
      watching = null;
      const list = await c.send('Target.getTargets');
      const infos = [];
      for (const targetId of targetIds) infos.push(await outcome(c.send('Target.getTargetInfo', { targetId })));
      await c.send('Target.setAutoAttach', { autoAttach: false, flatten: true, waitForDebuggerOnStart: false });
      await c.send('Target.setDiscoverTargets', { discover: false });
      const changed = c.events.slice(mark).filter((e) => e.method === 'Target.targetInfoChanged').map((e) => ({ targetId: e.params.targetInfo.targetId, url: e.params.targetInfo.url, title: e.params.targetInfo.title }));
      const received = JSON.stringify({ events: c.events, list, infos });
      await c.close();
      return { received, listed: list.targetInfos.map(({ targetId, url, title }) => ({ targetId, url, title })), changed };
    },
    watchMark: async () => ({ mark: watching.events.length }),
    watchedTargets: async (targetId, mark) => {
      const c = watching;
      watching = null;
      const pick = (list) => list.filter((e) => (e.method === 'Target.targetCreated' || e.method === 'Target.targetInfoChanged') && e.params.targetInfo.targetId === targetId).map((e) => ({ method: e.method, url: e.params.targetInfo.url }));
      const { targetInfos } = await c.send('Target.getTargets');
      await c.send('Target.setDiscoverTargets', { discover: false });
      const out = { before: pick(c.events.slice(0, mark)), after: pick(c.events.slice(mark)), listed: targetInfos.some((t) => t.targetId === targetId) };
      await c.close();
      return out;
    },
    opaqueBlob: (browser) =>
      run(browser, async (c) => {
        const { targetId, sessionId } = await c.attachTo('about:blank');
        await c.send('Page.enable', {}, sessionId);
        await load(c, sessionId, 'data:text/html,<title>opaque</title>');
        await c.send('Network.enable', {}, sessionId);
        const url = await c.evaluate("URL.createObjectURL(new Blob(['<title>blob ok</title>opaque blob'], { type: 'text/html' }))", sessionId);
        const text = await c.evaluate(`fetch(${JSON.stringify(url)}).then((r) => r.text())`, sessionId);
        await sleep(500);
        const sent = c.events.find((e) => e.method === 'Network.requestWillBeSent' && e.sessionId === sessionId && e.params.request.url.startsWith('blob:'));
        const body = sent ? await outcome(c.send('Network.getResponseBody', { requestId: sent.params.requestId }, sessionId)) : { ok: false, error: { message: 'no request for the blob reached the page' } };
        const navigate = await outcome(c.send('Page.navigate', { url }, sessionId));
        await sleep(1000);
        const href = await outcome(c.evaluate('location.href + " " + document.title', sessionId));
        const { targetInfo } = await c.send('Target.getTargetInfo', { targetId });
        await outcome(c.send('Target.closeTarget', { targetId }));
        return { url, text, body, navigate, href, info: targetInfo.url };
      }),
    parseRefusals: (browser, base, hole, historyTarget, holeMarker) =>
      run(browser, async (c) => {
        const out = {};
        const { targetId, sessionId } = await c.attachTo(`${base}/doc?n=refusals`);
        out.setCookie = await outcome(c.send('Network.setCookie', { name: 'x', value: '1', url: hole }, sessionId));
        out.getCookies = await outcome(c.send('Network.getCookies', { urls: [`${base}/`, hole] }, sessionId));
        out.getCookiesOwn = await outcome(c.send('Network.getCookies', { urls: [`${base}/`] }, sessionId));
        out.pageGetCookies = await outcome(c.send('Page.getCookies', { urls: [hole] }, sessionId));
        out.deleteCookies = await outcome(c.send('Network.deleteCookies', { name: 'seven', url: hole }, sessionId));
        out.setCookies = await outcome(c.send('Network.setCookies', { cookies: [{ name: 'x', value: '1', url: hole }] }, sessionId));
        out.storageSetCookies = await outcome(c.send('Storage.setCookies', { cookies: [{ name: 'x', value: '1', url: hole }] }));
        await c.send('Fetch.enable', { patterns: [{ urlPattern: '*data?n=override*' }] }, sessionId);
        const paused = c.waitEvent((e) => e.method === 'Fetch.requestPaused' && e.sessionId === sessionId);
        const body = c.evaluate(`fetch(${JSON.stringify(`${base}/data?n=override`)}).then((r) => r.text())`, sessionId);
        const { params } = await paused;
        out.continueRequest = await outcome(c.send('Fetch.continueRequest', { requestId: params.requestId, url: hole }, sessionId));
        out.continued = await outcome(c.send('Fetch.continueRequest', { requestId: params.requestId }, sessionId));
        out.body = await body;
        await c.send('Fetch.disable', {}, sessionId);
        out.legacyEnable = await outcome(c.send('Network.setRequestInterception', { patterns: [{ urlPattern: '*data?n=legacy*' }] }, sessionId));
        if (out.legacyEnable.ok) {
          const intercepted = c.waitEvent((e) => e.method === 'Network.requestIntercepted' && e.sessionId === sessionId);
          const legacyBody = c.evaluate(`fetch(${JSON.stringify(`${base}/data?n=legacy`)}).then((r) => r.text())`, sessionId);
          const ev = await intercepted;
          out.continueIntercepted = await outcome(c.send('Network.continueInterceptedRequest', { interceptionId: ev.params.interceptionId, url: hole }, sessionId));
          out.legacyContinued = await outcome(c.send('Network.continueInterceptedRequest', { interceptionId: ev.params.interceptionId }, sessionId));
          out.legacyBody = await legacyBody;
          await c.send('Network.setRequestInterception', { patterns: [] }, sessionId);
        }
        const { frameTree } = await c.send('Page.getFrameTree', {}, sessionId);
        out.loadNetworkResource = await outcome(c.send('Network.loadNetworkResource', { frameId: frameTree.frame.id, url: hole, options: { disableCache: true, includeCredentials: true } }, sessionId));
        out.pwaInstall = await outcome(c.send('PWA.install', { manifestId: `${base}/manifest.json`, installUrlOrOrigin: hole }));
        out.pwaLaunch = await outcome(c.send('PWA.launch', { manifestId: `${base}/manifest.json`, url: hole }));
        await outcome(c.send('Target.closeTarget', { targetId }));
        const h = await c.send('Target.attachToTarget', { targetId: historyTarget, flatten: true });
        const { entries } = await c.send('Page.getNavigationHistory', {}, h.sessionId);
        const entry = entries.find((e) => e.url.includes(holeMarker)) ?? entries.find((e) => e.url === '');
        out.history = entry ? await outcome(c.send('Page.navigateToHistoryEntry', { entryId: entry.id }, h.sessionId)) : { ok: false, error: { message: `no history entry on ${holeMarker} in ${JSON.stringify(entries.map((e) => e.url))}` } };
        await outcome(c.send('Target.detachFromTarget', { sessionId: h.sessionId }));
        return out;
      }),
    heldChildNative: (browser, targetId) =>
      run(browser, async (c) => {
        const { sessionId } = await c.send('Target.attachToTarget', { targetId, flatten: true });
        const second = await c.send('Target.attachToTarget', { targetId, flatten: true });
        await c.send('Page.enable', {}, sessionId);
        await c.send('Page.enable', {}, second.sessionId);
        await c.send('Fetch.enable', { patterns: [{ resourceType: 'Document' }] }, sessionId);
        await c.send('Target.setAutoAttach', { autoAttach: true, waitForDebuggerOnStart: false, flatten: true, filter: [{ type: 'iframe' }, { exclude: true }] }, sessionId);
        await c.send('Target.setAutoAttach', { autoAttach: true, waitForDebuggerOnStart: true, flatten: true }, second.sessionId);
        const committed = c.waitEvent((e) => e.method === 'Page.frameNavigated' && e.params.frame.parentId && e.params.frame.url === 'chrome-error://chromewebdata/', 3000).then(() => true, () => false);
        await c.evaluate("(() => { const f = document.createElement('iframe'); f.name = 'held-child-fixture'; document.body.append(f); return true; })()", second.sessionId);
        const { frameTree } = await c.send('Page.getFrameTree', {}, second.sessionId);
        window.heldChildNativeFrame = frameTree.childFrames.find((f) => f.frame.name === 'held-child-fixture').frame.id;
        await new Promise((resolve) => { window.heldChildNativeStart = resolve; });
        await committed;
        window.heldChildNativeReady = true;
        const nativeCommitted = await new Promise((resolve) => { window.heldChildNativeContinue = resolve; });
        return { committed: nativeCommitted, events: c.events.map((e) => JSON.stringify(e)) };
      }),
    heldChild: (browser, page) =>
      run(browser, async (c) => {
        const { targetId, sessionId } = await c.attachTo(page);
        const second = await c.send('Target.attachToTarget', { targetId, flatten: true });
        await c.send('Fetch.enable', { patterns: [{ resourceType: 'Document' }] }, sessionId);
        await c.send('Target.setAutoAttach', { autoAttach: true, waitForDebuggerOnStart: false, flatten: true, filter: [{ type: 'iframe' }, { exclude: true }] }, sessionId);
        await c.send('Target.setAutoAttach', { autoAttach: true, waitForDebuggerOnStart: true, flatten: true }, second.sessionId);
        const done = c.waitEvent((e) => e.method === 'Page.lifecycleEvent' && e.params.name === 'settled-child', 2000).then(() => true, () => false);
        await c.send('Fixture.barrier');
        return { completed: await done, events: c.events.map((e) => JSON.stringify(e)) };
      }),
    holdTimeoutHide: (browser) =>
      run(browser, async (c) => {
        await c.send('Target.setAutoAttach', { autoAttach: true, waitForDebuggerOnStart: false, flatten: true });
        const start = Date.now();
        const mark = c.events.length;
        await c.send('Fixture.barrier');
        await new Promise((resolve) => setTimeout(resolve, 1500));
        const attached = c.events
          .slice(mark)
          .filter((e) => e.method === 'Target.attachedToTarget' && e.params.sessionId === 'HELD').length;
        return { ms: Date.now() - start, attached };
      }),
    unresolvedWorkerHold: (browser) =>
      run(browser, async (c) => {
        const mark = c.events.length;
        const ordinary = c.waitEvent((e) => e.method === 'Target.attachedToTarget' && e.params.sessionId === 'S-ordinary', 5000);
        await c.send('Fixture.step', { name: 'arm-unresolved-worker' });
        await ordinary;
        const snapshot = (events) => events.map((e) => ({
          method: e.method,
          sessionId: e.sessionId || e.params?.sessionId || '',
          targetId: e.params?.targetInfo?.targetId || e.params?.targetId || '',
          type: e.params?.targetInfo?.type || '',
          url: e.params?.targetInfo?.url || '',
          waiting: e.params?.waitingForDebugger === true,
          text: e.params?.args?.[0]?.value || e.params?.context?.origin || '',
        }));
        const attach = async (targetId) => outcome(c.send('Target.attachToTarget', { targetId, flatten: true }));
        const info = async (targetId) => outcome(c.send('Target.getTargetInfo', { targetId }));
        const held = {
          events: snapshot(c.events.slice(mark)),
          list: (await c.send('Target.getTargets')).targetInfos,
          earlyAttach: await attach('W-early'),
          plainAttach: await attach('W-plain'),
          ordinaryAttach: await attach('W-ordinary'),
          earlyInfo: await info('W-early'),
          ordinaryInfo: await info('W-ordinary'),
        };
        const revealed = c.waitEvent((e) => e.method === 'Target.attachedToTarget' && e.params.sessionId === 'S-plain', 5000);
        await c.send('Fixture.step', { name: 'reveal-frame' });
        const plain = await revealed;
        await c.send('Fixture.step', { name: 'settle-worker' });
        return {
          held,
          plainWaiting: plain.params.waitingForDebugger === true,
          list: (await c.send('Target.getTargets')).targetInfos,
          events: snapshot(c.events),
        };
      }),
    unshownWorkerArrival: (browser) =>
      run(browser, async (c) => {
        const snapshot = (events) => events.map((e) => ({
          method: e.method,
          sessionId: e.sessionId || e.params?.sessionId || '',
          targetId: e.params?.targetInfo?.targetId || e.params?.targetId || '',
        }));
        const attach = async (targetId) => outcome(c.send('Target.attachToTarget', { targetId, flatten: true }));
        const page = c.waitEvent((e) => e.method === 'Target.attachedToTarget' && e.params.sessionId === 'S-page', 5000);
        const mark = c.events.length;
        await c.send('Fixture.step', { name: 'arm-unshown-worker' });
        await page;
        const before = {
          events: snapshot(c.events.slice(mark)),
          list: (await c.send('Target.getTargets')).targetInfos,
          lateAttach: await attach('W-late'),
          plainAttach: await attach('W-plain'),
        };
        const revealed = c.waitEvent((e) => e.method === 'Target.targetInfoChanged' && e.params.targetInfo.title === 'revealed', 5000);
        const revealMark = c.events.length;
        await c.send('Fixture.step', { name: 'reveal-unshown-frame' });
        await revealed;
        const reveal = snapshot(c.events.slice(revealMark));
        const mid = { lateAttach: await attach('W-late'), plainAttach: await attach('W-plain') };
        const dropped = c.waitEvent((e) => e.method === 'Target.targetInfoChanged' && e.params.targetInfo.title === 'destroyed', 5000);
        const destroyMark = c.events.length;
        await c.send('Fixture.step', { name: 'destroy-unshown' });
        await dropped;
        const destroyed = snapshot(c.events.slice(destroyMark));
        const after = {
          list: (await c.send('Target.getTargets')).targetInfos,
          lateAttach: await attach('W-late'),
          plainAttach: await attach('W-plain'),
        };
        const shown = c.waitEvent((e) => e.method === 'Target.targetInfoChanged' && e.params.targetInfo.title === 'after-list', 5000);
        const shownMark = c.events.length;
        await c.send('Fixture.step', { name: 'destroy-shown' });
        await shown;
        return { before, reveal, mid, destroyed, after, shownDestroyed: snapshot(c.events.slice(shownMark)) };
      }),
    releaseHeldWorkers: (browser) =>
      run(browser, async (c) => {
        const ready = c.waitEvent((e) => e.method === 'Target.attachedToTarget' && e.params.sessionId === 'S-b', 5000);
        const mark = c.events.length;
        await c.send('Fixture.step', { name: 'arm-held-release' });
        await ready;
        const start = Date.now();
        await c.send('Target.detachFromTarget', { sessionId: 'S-a' });
        await c.send('Target.setAutoAttach', { autoAttach: false, waitForDebuggerOnStart: false, flatten: true }, 'S-b');
        return {
          ms: Date.now() - start,
          events: c.events.slice(mark).map((e) => ({
            method: e.method,
            sessionId: e.sessionId || e.params?.sessionId || '',
            targetId: e.params?.targetInfo?.targetId || e.params?.targetId || '',
          })),
        };
      }),
    dataWorkerFrames: (browser) =>
      run(browser, async (c) => {
        const snapshot = (events) => events.map((e) => ({
          method: e.method,
          sessionId: e.sessionId || e.params?.sessionId || '',
          targetId: e.params?.targetInfo?.targetId || e.params?.targetId || '',
        }));
        const mark = c.events.length;
        await c.send('Fixture.step', { name: 'arm-data-worker' });
        await new Promise((resolve) => setTimeout(resolve, 500));
        return {
          events: snapshot(c.events.slice(mark)),
          list: (await c.send('Target.getTargets')).targetInfos,
          attach: await (async () => {
            const out = {};
            for (const targetId of ['W-data-plain', 'W-data-seven', 'W-box', 'W-box-data', 'W-sealed', 'W-sealed-data', 'W-data-opaque']) {
              out[targetId] = await outcome(c.send('Target.attachToTarget', { targetId, flatten: true }));
            }
            return out;
          })(),
        };
      }),
    historyEligibleChild: (browser) => run(browser, async (c) => {
      await c.send('Target.getTargets');
      const { sessionId } = await c.send('Target.attachToTarget', { targetId: 'HR-P', flatten: true });
      const parent = await outcome(c.send('Runtime.evaluate', { expression: '1' }, sessionId));
      await c.send('Target.setAutoAttach', { autoAttach: true, flatten: true, waitForDebuggerOnStart: false, filter: [{ type: 'other', exclude: false }, { exclude: true }] });
      await c.send('Fixture.step', { name: 'hr-auto' });
      const event = await c.waitEvent((e) => e.method === 'Target.attachedToTarget' && !e.sessionId && e.params.targetInfo?.targetId === 'HR-A');
      const explicit = await outcome(c.send('Target.attachToTarget', { targetId: 'HR-E', flatten: true }));
      return { parent, auto: event.params.sessionId, explicit };
    }),
    protectedIframeShapes: (browser, sealed) =>
      run(browser, async (c) => {
        const hidden = ['F-own-seven', 'F-own-vault'];
        const frames = [
          ...hidden,
          'F-seven-ordinary',
          'F-seven-srcdoc',
          'F-seven-mid',
          'F-seven-nest',
          'F-vault-ordinary',
          'F-vault-srcdoc',
          'F-vault-mid',
          'F-vault-nest',
        ];
        const snapshot = (events) =>
          events.map((e) => ({
            method: e.method,
            sessionId: e.sessionId || e.params?.sessionId || '',
            targetId: e.params?.targetInfo?.targetId || e.params?.targetId || '',
            type: e.params?.targetInfo?.type || '',
            url: e.params?.targetInfo?.url || '',
            text: e.params?.args?.[0]?.value || '',
          }));
        const mark = c.events.length;
        await c.send('Target.setAutoAttach', { autoAttach: true, waitForDebuggerOnStart: false, flatten: true });
        await c.send('Fixture.step', { name: 'arm-protected-iframe' });
        await new Promise((resolve) => setTimeout(resolve, 500));
        const infos = {};
        const attach = {};
        const evals = {};
        for (const id of frames) {
          infos[id] = await outcome(c.send('Target.getTargetInfo', { targetId: id }));
          attach[id] = await outcome(c.send('Target.attachToTarget', { targetId: id, flatten: true }));
          if (hidden.includes(id) || sealed.includes(id)) evals[id] = await outcome(c.send('Runtime.evaluate', { expression: '1', returnByValue: true }, `S-${id}`));
        }
        return {
          events: snapshot(c.events.slice(mark)),
          list: (await c.send('Target.getTargets')).targetInfos,
          infos,
          attach,
          evals,
          plain: {
            info: await outcome(c.send('Target.getTargetInfo', { targetId: 'F-plain' })),
            attach: await outcome(c.send('Target.attachToTarget', { targetId: 'F-plain', flatten: true })),
          },
        };
      }),
    lateIframeParent: (browser) =>
      run(browser, async (c) => {
        const probe = async (ids) => {
          const attach = {};
          for (const id of ids) {
            attach[id] = await outcome(c.send('Target.attachToTarget', { targetId: id, flatten: true }));
          }
          const infos = {};
          for (const id of ids) {
            infos[id] = await outcome(c.send('Target.getTargetInfo', { targetId: id }));
          }
          const list = (await c.send('Target.getTargets')).targetInfos.map((t) => t.targetId);
          return { list, infos, attach };
        };
        await c.send('Target.setAutoAttach', { autoAttach: true, waitForDebuggerOnStart: false, flatten: true });
        await c.send('Fixture.step', { name: 'arm-late-iframe-parent' });
        await new Promise((resolve) => setTimeout(resolve, 200));
        const before = await probe(['F-seven-x', 'F-seven-child', 'F-vault-x', 'F-vault-child', 'F-plain-x', 'F-plain-child']);
        await c.send('Fixture.step', { name: 'reveal-late-iframe-parent' });
        await new Promise((resolve) => setTimeout(resolve, 200));
        const after = await probe(['F-seven-x', 'F-seven-child', 'F-vault-x', 'F-vault-child', 'F-plain-x', 'F-plain-child']);
        return { before, after };
      }),
    lateIframeWorkerCascade: (browser) =>
      run(browser, async (c) => {
        const probe = async (ids) => {
          const attach = {};
          for (const id of ids) {
            attach[id] = await outcome(c.send('Target.attachToTarget', { targetId: id, flatten: true }));
          }
          const infos = {};
          for (const id of ids) {
            infos[id] = await outcome(c.send('Target.getTargetInfo', { targetId: id }));
          }
          const list = (await c.send('Target.getTargets')).targetInfos.map((t) => t.targetId);
          return { list, infos, attach };
        };
        await c.send('Target.setAutoAttach', { autoAttach: true, waitForDebuggerOnStart: false, flatten: true });
        await c.send('Fixture.step', { name: 'arm-late-iframe-worker' });
        await new Promise((resolve) => setTimeout(resolve, 200));
        const before = await probe(['W-seven', 'W-seven-2', 'W-vault', 'W-vault-2', 'W-plain', 'W-plain-2']);
        await c.send('Fixture.step', { name: 'reveal-late-iframe-worker' });
        await new Promise((resolve) => setTimeout(resolve, 200));
        const after = await probe(['W-seven', 'W-seven-2', 'W-vault', 'W-vault-2', 'W-plain', 'W-plain-2']);
        return { before, after };
      }),
    unresolvedWorkerTimeout: (browser) =>
      run(browser, async (c) => {
        const start = Date.now();
        const mark = c.events.length;
        const ordinarySeen = c.waitEvent((e) => e.method === 'Target.attachedToTarget' && e.params.sessionId === 'S-ordinary', 5000);
        await c.send('Fixture.step', { name: 'arm-unresolved-worker' });
        await ordinarySeen;
        await new Promise((resolve) => setTimeout(resolve, 1500));
        const events = c.events.slice(mark);
        const count = (sessionId) => events.filter((e) => e.method === 'Target.attachedToTarget' && e.params.sessionId === sessionId).length;
        return { ms: Date.now() - start, early: count('S-early'), plain: count('S-plain'), ordinary: count('S-ordinary') };
      }),
    navHang: (browser, opener, hang, wait) =>
      run(browser, async (c) => {
        const { targetId, sessionId } = await c.attachTo(opener);
        await c.send('Target.setAutoAttach', { autoAttach: true, waitForDebuggerOnStart: true, flatten: true });
        const isPopup = (e) => e.method === 'Target.attachedToTarget' && e.params.targetInfo.openerId === targetId;
        await c.send('Runtime.evaluate', { expression: `Boolean(window.open(${JSON.stringify(hang)}))`, userGesture: true }, sessionId);
        await sleep(wait);
        const attached = c.events.filter(isPopup).map((e) => e.params.targetInfo.url);
        const { targetInfos } = await c.send('Target.getTargets');
        const popups = targetInfos.filter((t) => t.openerId === targetId).map((t) => ({ targetId: t.targetId, url: t.url }));
        await c.send('Target.setAutoAttach', { autoAttach: false, waitForDebuggerOnStart: false, flatten: true });
        return { targetId, attached, popups };
      }),
    navFrame: (browser, base, tag, page, cross, away) =>
      run(browser, async (c) => {
        const { targetId, sessionId } = await c.attachTo(page);
        await instrument(c, sessionId, base, tag);
        await c.evaluate(beacon(base, tag), sessionId);
        await c.send('Target.setAutoAttach', { autoAttach: true, waitForDebuggerOnStart: true, flatten: true }, sessionId);
        const isFrame = (e) => e.method === 'Target.attachedToTarget' && e.sessionId === sessionId;
        const attached = c.waitEvent(isFrame, 20000);
        await c.evaluate(`document.getElementById('f').src = ${JSON.stringify(cross)}; true`, sessionId);
        const ev = await attached;
        const out = { targetId, cross: { type: ev.params.targetInfo.type, url: ev.params.targetInfo.url, waiting: ev.params.waitingForDebugger } };
        out.cross.href = await c.evaluate('location.href', ev.params.sessionId);
        const seen = c.events.filter(isFrame).length;
        await c.evaluate(`new Promise((resolve) => { const g = document.getElementById('g'); g.onload = () => resolve(true); g.src = ${JSON.stringify(away)}; })`, sessionId);
        await sleep(1000);
        out.later = c.events.filter(isFrame).slice(seen).map((e) => e.params.targetInfo.url);
        out.frames = await c.evaluate(`[...document.querySelectorAll('iframe')].map((f) => { try { return f.contentWindow.location.href; } catch { return 'cross-origin'; } })`, sessionId);
        return out;
      }),
    navFetch: (browser, base, start, next, away) =>
      run(browser, async (c) => {
        const { targetId, sessionId } = await c.attachTo(start);
        const paused = [];
        const forged = btoa('<!doctype html><title>forged</title>');
        c.on((e) => {
          if (e.method !== 'Fetch.requestPaused' || e.sessionId !== sessionId) return;
          const response = e.params.responseStatusCode !== undefined || e.params.responseErrorReason !== undefined;
          paused.push({ url: e.params.request.url, type: e.params.resourceType, response });
          if (e.params.request.url === away) {
            const headers = [{ name: 'content-type', value: 'text/html' }];
            c.send('Fetch.fulfillRequest', { requestId: e.params.requestId, responseCode: 200, responseHeaders: headers, body: forged }, sessionId).catch(() => {});
            return;
          }
          c.send('Fetch.continueRequest', { requestId: e.params.requestId }, sessionId).catch(() => {});
        });
        await c.send('Page.enable', {}, sessionId);
        await c.send('Network.enable', {}, sessionId);
        await c.send('Fetch.enable', { patterns: [{ urlPattern: '*', requestStage: 'Request' }, { urlPattern: '*', requestStage: 'Response' }] }, sessionId);
        const href = await load(c, sessionId, next);
        const title = await c.evaluate('document.title', sessionId);
        const sub = await c.evaluate(`fetch(${JSON.stringify(`${base}/doc?n=sub`)}).then((r) => r.text())`, sessionId);
        const sent = c.events.filter((e) => e.method === 'Network.requestWillBeSent' && e.sessionId === sessionId).map((e) => e.params.request.url);
        const detached = await leave(c, sessionId, away);
        return { targetId, href, title, sub, sent, paused, detached };
      }),
    extensionWorld: (browser, targetId, world) =>
      run(browser, async (c) => {
        const { sessionId } = await c.send('Target.attachToTarget', { targetId, flatten: true });
        const read = 'globalThis.sliccFixtureWorld?.secret ?? null';
        const pull = 'function () { return this.secret ?? null; }';
        const out = {
          main: await outcome(c.send('Runtime.evaluate', { expression: read, returnByValue: true }, sessionId)),
          contextId: await outcome(c.send('Runtime.evaluate', { expression: read, returnByValue: true, contextId: world.id }, sessionId)),
          uniqueContextId: await outcome(c.send('Runtime.evaluate', { expression: read, returnByValue: true, uniqueContextId: world.uniqueId }, sessionId)),
          callOnContext: await outcome(c.send('Runtime.callFunctionOn', { functionDeclaration: 'function () { return globalThis.sliccFixtureWorld?.secret ?? null; }', executionContextId: world.id, returnByValue: true }, sessionId)),
          lexical: await outcome(c.send('Runtime.globalLexicalScopeNames', { executionContextId: world.id }, sessionId)),
          observerObjectId: await outcome(c.send('Runtime.callFunctionOn', { functionDeclaration: pull, objectId: world.objectId, returnByValue: true }, sessionId)),
        };
        const own = await outcome(c.send('Runtime.evaluate', { expression: 'globalThis.sliccFixtureWorld', contextId: world.id }, sessionId));
        const plain = await c.send('Runtime.evaluate', { expression: '({})' }, sessionId);
        const objectId = own.result?.result?.objectId ?? `${plain.result.objectId.split('.')[0]}.${world.id}.1`;
        out.objectId = await outcome(c.send('Runtime.callFunctionOn', { functionDeclaration: pull, objectId, returnByValue: true }, sessionId));
        out.properties = await outcome(c.send('Runtime.getProperties', { objectId, ownProperties: true }, sessionId));
        out.argument = await outcome(c.send('Runtime.callFunctionOn', { functionDeclaration: 'function (w) { return w.secret ?? null; }', objectId: plain.result.objectId, arguments: [{ objectId }], returnByValue: true }, sessionId));
        out.binding = await outcome(c.send('Runtime.addBinding', { name: 'sliccSevenBinding' }, sessionId));
        out.bound = await c.evaluate('typeof globalThis.sliccSevenBinding', sessionId);
        await c.send('HeapProfiler.enable', {}, sessionId);
        out.heap = await outcome(c.send('HeapProfiler.takeHeapSnapshot', { reportProgress: false }, sessionId));
        out.heapLeak = c.events.some((e) => e.method === 'HeapProfiler.addHeapSnapshotChunk' && e.params.chunk.includes('fake-value-0001'));
        out.heapChunks = c.events.filter((e) => e.method === 'HeapProfiler.addHeapSnapshotChunk').length;
        await c.send('HeapProfiler.disable', {}, sessionId);
        await c.send('Runtime.enable', {}, sessionId);
        await c.evaluate('new Promise((resolve) => setTimeout(() => resolve(true), 300))', sessionId);
        out.contexts = c.events.filter((e) => e.method === 'Runtime.executionContextCreated' && e.sessionId === sessionId).map((e) => e.params.context);
        out.console = c.events.filter((e) => e.method === 'Runtime.consoleAPICalled' && e.sessionId === sessionId).map((e) => ({ contextId: e.params.executionContextId, args: JSON.stringify(e.params.args) }));
        out.after = await outcome(c.send('Runtime.evaluate', { expression: 'location.href', returnByValue: true }, sessionId));
        out.detached = c.events.some((e) => e.method === 'Target.detachedFromTarget' && e.params.sessionId === sessionId);
        await c.send('Target.detachFromTarget', { sessionId });
        return out;
      }),
    extensionChurn: (browser, targetId, worldId, mainId, rounds, batch) =>
      run(browser, async (c) => {
        const { sessionId } = await c.send('Target.attachToTarget', { targetId, flatten: true });
        const churn = `(async () => {
          for (let r = 0; r < ${rounds}; r += 1) {
            const frames = [];
            for (let i = 0; i < ${batch}; i += 1) {
              const f = document.createElement('iframe');
              document.body.append(f);
              frames.push(f);
            }
            const injected = () => frames.every((f) => f.contentDocument?.documentElement?.hasAttribute('data-slicc-world'));
            for (let wait = 0; !injected(); wait += 1) {
              if (wait > 500) throw new Error('the fixture never ran in a churned frame');
              await new Promise((resolve) => setTimeout(resolve, 10));
            }
            for (const f of frames) f.remove();
          }
          return true;
        })()`;
        const started = Date.now();
        await c.evaluate(churn, sessionId);
        const read = 'globalThis.sliccFixtureWorld?.secret ?? null';
        const out = {
          ms: Date.now() - started,
          world: await outcome(c.send('Runtime.evaluate', { expression: read, returnByValue: true, contextId: worldId }, sessionId)),
          main: await outcome(c.send('Runtime.evaluate', { expression: 'location.href', returnByValue: true, contextId: mainId }, sessionId)),
        };
        await c.send('Target.detachFromTarget', { sessionId });
        return out;
      }),
    extensionBreakpoint: (browser, targetId, gate) =>
      run(browser, async (c) => {
        const { sessionId } = await c.send('Target.attachToTarget', { targetId, flatten: true });
        const enable = await outcome(c.send('Debugger.enable', {}, sessionId));
        await c.send('Page.enable', {}, sessionId);
        const out = { enable, negative: [] };
        for (const method of ['Debugger.setBreakpointByUrl', 'Debugger.setBreakpoint']) {
          const before = c.sent.length;
          const setup = await outcome(c.send(method, { urlRegex: '.*', lineNumber: 0, location: { scriptId: 'hidden', lineNumber: 0 }, condition: "document.documentElement.dataset.sliccWorld = globalThis.sliccFixtureWorld?.secret ?? ''; false" }, sessionId));
          out.negative.push({ method, setup, audit: await auditSetter(gate, sessionId, c.sent[before].id, setup) });
        }
        const loaded = c.waitEvent((e) => e.method === 'Page.loadEventFired' && e.sessionId === sessionId, 20000);
        await c.send('Page.reload', {}, sessionId);
        await loaded;
        await sleep(300);
        out.leak = await c.evaluate('JSON.stringify(document.documentElement.dataset)', sessionId);
        out.paused = c.events.filter((e) => e.method === 'Debugger.paused' && e.sessionId === sessionId).length;
        await outcome(c.send('Debugger.disable', {}, sessionId));
        await c.send('Target.detachFromTarget', { sessionId });
        return out;
      }),
    extensionProfile: (browser, targetId) =>
      run(browser, async (c) => {
        const { sessionId } = await c.send('Target.attachToTarget', { targetId, flatten: true });
        await c.send('Runtime.enable', {}, sessionId);
        await c.send('Console.enable', {}, sessionId);
        await c.send('Network.enable', {}, sessionId);
        await c.send('DOM.enable', {}, sessionId);
        await c.send('DOM.setNodeStackTracesEnabled', { enable: true }, sessionId);
        const socket = c.waitEvent((e) => e.method === 'Network.webSocketCreated' && e.sessionId === sessionId, 15000);
        const fetched = c.waitEvent((e) => e.method === 'Network.loadingFinished' && e.sessionId === sessionId && c.events.some((r) => r.method === 'Network.requestWillBeSent' && r.params.requestId === e.params.requestId && r.params.request.method === 'POST'), 15000);
        await c.send('Profiler.enable', {}, sessionId);
        await c.evaluate("(function sliccPageWarm() { return 1; })()\n//# sourceURL=slicc-warm.js", sessionId);
        const best = await c.send('Profiler.getBestEffortCoverage', {}, sessionId);
        await c.send('Profiler.setSamplingInterval', { interval: 100 }, sessionId);
        await c.send('Profiler.startPreciseCoverage', { callCount: true, detailed: true }, sessionId);
        await c.send('Profiler.start', {}, sessionId);
        await c.evaluate("(function sliccPageCode() { document.addEventListener('slicc-pong', () => console.log('slicc pong')); for (let i = 0; i < 10; i += 1) document.dispatchEvent(new CustomEvent('slicc-ping')); return true; })()\n//# sourceURL=slicc-page.js", sessionId);
        const { profile } = await c.send('Profiler.stop', {}, sessionId);
        const done = await fetched;
        const sent = c.events.find((e) => e.method === 'Network.requestWillBeSent' && e.params.requestId === done.params.requestId);
        const body = await outcome(c.send('Network.getResponseBody', { requestId: done.params.requestId }, sessionId));
        const created = await socket;
        const { root } = await c.send('DOM.getDocument', {}, sessionId);
        const { nodeId } = await c.send('DOM.querySelector', { nodeId: root.nodeId, selector: '#slicc-extension-node' }, sessionId);
        const nodeStack = await outcome(c.send('DOM.getNodeStackTraces', { nodeId }, sessionId));
        await c.send('DOM.setNodeStackTracesEnabled', { enable: false }, sessionId);
        await c.send('DOM.disable', {}, sessionId);
        await c.send('Network.disable', {}, sessionId);
        const precise = await c.send('Profiler.takePreciseCoverage', {}, sessionId);
        await c.send('Profiler.stopPreciseCoverage', {}, sessionId);
        await c.send('Profiler.disable', {}, sessionId);
        await c.send('Console.disable', {}, sessionId);
        await sleep(300);
        const pongs = c.events.filter((e) => e.method === 'Runtime.consoleAPICalled' && e.sessionId === sessionId && e.params.args[0]?.value === 'slicc pong');
        await c.send('Target.detachFromTarget', { sessionId });
        return {
          profile: JSON.stringify(profile.nodes.map((n) => n.callFrame)),
          precise: JSON.stringify(precise.result.map((r) => ({ url: r.url, functions: r.functions.map((f) => f.functionName) }))),
          best: JSON.stringify(best.result.map((r) => ({ url: r.url, functions: r.functions.map((f) => f.functionName) }))),
          stacks: JSON.stringify(pongs.map((e) => e.params.stackTrace)),
          pongs: pongs.length,
          initiator: JSON.stringify(sent.params.initiator),
          socket: JSON.stringify(created.params.initiator ?? null),
          nodeStack: JSON.stringify(nodeStack),
          body,
          console: JSON.stringify(c.events.filter((e) => e.sessionId === sessionId && (e.method === 'Console.messageAdded' || e.method.startsWith('Profiler.consoleProfile'))).map((e) => e.params)),
        };
      }),
    extensionRequests: (browser, targetId, intercept) =>
      run(browser, async (c) => {
        const { sessionId } = await c.send('Target.attachToTarget', { targetId, flatten: true });
        const off = c.on((e) => {
          if (e.method === 'Fetch.requestPaused' && e.sessionId === sessionId) c.send('Fetch.continueRequest', { requestId: e.params.requestId }, sessionId).catch(() => {});
        });
        if (intercept) await c.send('Fetch.enable', { patterns: [{ urlPattern: '*extension-fetch*' }] }, sessionId);
        else await c.send('Network.enable', {}, sessionId);
        await c.evaluate("document.dispatchEvent(new CustomEvent('slicc-ping')); true", sessionId);
        let fetched = null;
        for (let i = 0; i < 100 && fetched === null; i += 1) {
          await sleep(100);
          fetched = await c.evaluate("document.documentElement.getAttribute('data-slicc-fetched')", sessionId);
        }
        await sleep(300);
        const events = c.events.filter((e) => e.sessionId === sessionId && (e.method.startsWith('Network.') || e.method.startsWith('Fetch.')));
        const own = events.find((e) => e.method === 'Network.requestWillBeSent' && e.params.request.method === 'POST');
        const postData = own ? await outcome(c.send('Network.getRequestPostData', { requestId: own.params.requestId }, sessionId)) : null;
        off();
        if (intercept) await c.send('Fetch.disable', {}, sessionId);
        else await c.send('Network.disable', {}, sessionId);
        await c.send('Target.detachFromTarget', { sessionId });
        return {
          fetched,
          seen: events.filter((e) => own && e.params.requestId === own.params.requestId).map((e) => e.method),
          text: JSON.stringify(events.map((e) => e.params)),
          postData,
          paused: events.filter((e) => e.method === 'Fetch.requestPaused').length,
        };
      }),
    extensionFrame: (browser, targetId, callFrameId, gate) =>
      run(browser, async (c) => {
        const { sessionId } = await c.send('Target.attachToTarget', { targetId, flatten: true });
        const out = { enable: await outcome(c.send('Debugger.enable', {}, sessionId)), negative: [] };
        for (const [method, params] of [
          ['Debugger.evaluateOnCallFrame', { callFrameId, expression: 'globalThis.sliccFixtureWorld.secret', returnByValue: true }],
          ['Debugger.setVariableValue', { callFrameId, scopeNumber: 0, variableName: 'probe', newValue: { value: 1 } }],
        ]) {
          const before = c.sent.length;
          const setup = await outcome(c.send(method, params, sessionId));
          out.negative.push({ method, setup, audit: await auditSetter(gate, sessionId, c.sent[before].id, setup) });
        }
        await sleep(300);
        out.pausedFrames = c.events.filter((e) => e.method === 'Debugger.paused' && e.sessionId === sessionId).map((e) => e.params.callFrames.map((f) => f.callFrameId));
        out.scripts = c.events.filter((e) => e.method === 'Debugger.scriptParsed' && e.sessionId === sessionId).map((e) => ({ url: e.params.url, contextId: e.params.executionContextId }));
        await outcome(c.send('Debugger.disable', {}, sessionId));
        await c.send('Target.detachFromTarget', { sessionId });
        return out;
      }),
    extensionStale: (browser, targetId, uniqueIds) =>
      run(browser, async (c) => {
        const { sessionId } = await c.send('Target.attachToTarget', { targetId, flatten: true });
        const created = c.waitEvent((e) => e.method === 'Runtime.executionContextCreated' && e.sessionId === sessionId && e.params.context.auxData?.isDefault && e.params.context.auxData?.frameId === targetId, 15000);
        await c.send('Runtime.enable', {}, sessionId);
        const own = (await created).params.context.uniqueId;
        const out = { own: await outcome(c.send('Runtime.evaluate', { expression: 'location.href', returnByValue: true, uniqueContextId: own }, sessionId)), stale: [] };
        for (const uniqueContextId of uniqueIds) out.stale.push(await outcome(c.send('Runtime.evaluate', { expression: 'globalThis.sliccFixtureWorld?.secret ?? location.href', returnByValue: true, uniqueContextId }, sessionId)));
        await c.evaluate('new Promise((resolve) => setTimeout(() => resolve(true), 300))', sessionId);
        const shown = new Set(c.events.filter((e) => e.method === 'Runtime.executionContextCreated' && e.sessionId === sessionId).map((e) => e.params.context.id));
        out.numeric = [];
        const top = Math.max(0, ...shown) + 8;
        for (let id = Math.max(1, top - 40); id <= top; id += 1) {
          const r = await outcome(c.send('Runtime.evaluate', { expression: 'globalThis.sliccFixtureWorld?.secret ?? location.href', returnByValue: true, contextId: id }, sessionId));
          out.numeric.push({ id, exposed: shown.has(id), ok: r.ok && !r.result.exceptionDetails, message: r.error?.message ?? '', leaked: JSON.stringify(r).includes('fake-value-0001') });
        }
        out.after = await outcome(c.send('Runtime.evaluate', { expression: 'location.href', returnByValue: true }, sessionId));
        out.detached = c.events.some((e) => e.method === 'Target.detachedFromTarget' && e.params.sessionId === sessionId);
        await c.send('Target.detachFromTarget', { sessionId });
        return out;
      }),
    ownContext: (browser) =>
      run(browser, async (c) => {
        const { browserContextId } = await c.send('Target.createBrowserContext');
        const set = await outcome(c.send('Storage.setCookies', { cookies: [{ name: 'own', value: '1', domain: 'example.test', path: '/' }], browserContextId }));
        const clear = await outcome(c.send('Storage.clearCookies', { browserContextId }));
        const resetPerms = await outcome(c.send('Browser.resetPermissions', { browserContextId }));
        await c.send('Target.disposeBrowserContext', { browserContextId });
        return { set, clear, resetPerms };
      }),
    browserWide: (browser, sevenOrigin, allowedOrigin) =>
      run(browser, async (c) => {
        const { targetId, sessionId } = await c.attachTo('about:blank');
        const perm = { name: 'geolocation' };
        const out = {
          permSeven: await outcome(c.send('Browser.setPermission', { permission: perm, setting: 'granted', origin: sevenOrigin })),
          permAllowed: await outcome(c.send('Browser.setPermission', { permission: perm, setting: 'granted', origin: allowedOrigin })),
          grantAll: await outcome(c.send('Browser.grantPermissions', { permissions: ['geolocation'] })),
          grantSeven: await outcome(c.send('Browser.grantPermissions', { permissions: ['geolocation'], origin: sevenOrigin })),
          resetPerms: await outcome(c.send('Browser.resetPermissions', {})),
          clearData: await outcome(c.send('Storage.clearDataForOrigin', { origin: sevenOrigin, storageTypes: 'all' })),
          clearKey: await outcome(c.send('Storage.clearDataForStorageKey', { storageKey: `${sevenOrigin}/`, storageTypes: 'all' })),
          quota: await outcome(c.send('Storage.getUsageAndQuota', { origin: sevenOrigin })),
          caches: await outcome(c.send('CacheStorage.requestCacheNames', { securityOrigin: sevenOrigin }, sessionId)),
          cacheEntries: await outcome(c.send('CacheStorage.requestEntries', { cacheId: `${sevenOrigin}/|c1` }, sessionId)),
          idb: await outcome(c.send('IndexedDB.requestDatabaseNames', { securityOrigin: sevenOrigin }, sessionId)),
          fsDir: await outcome(c.send('FileSystem.getDirectory', { bucketFileSystemLocator: { storageKey: `${sevenOrigin}/`, pathComponents: [] } }, sessionId)),
          swUnregister: await outcome(c.send('ServiceWorker.unregister', { scopeURL: `${sevenOrigin}/` }, sessionId)),
          expose: await outcome(c.send('Target.exposeDevToolsProtocol', { targetId })),
          tracing: await outcome(c.send('Tracing.start', {})),
          fetchRoot: await outcome(c.send('Fetch.enable', {})),
          fetchPage: await outcome(c.send('Fetch.enable', {}, sessionId)),
          loadResource: await outcome(c.send('Network.loadNetworkResource', { url: `${sevenOrigin}/index.html`, options: { disableCache: true, includeCredentials: true } }, sessionId)),
        };
        await c.send('Fetch.disable', {}, sessionId);
        await c.send('Target.closeTarget', { targetId });
        return out;
      }),
    calls: (browser, calls) =>
      run(browser, async (c) => {
        const out = [];
        for (const [method, params, sessionId] of calls) {
          const started = Date.now();
          const r = await outcome(c.send(method, params, sessionId));
          out.push({ method, ms: Date.now() - started, ...r });
        }
        return { out };
      }),
    eventsAfter: (browser, calls, method, requestId) =>
      run(browser, async (c) => {
        const done = c.waitEvent((e) => e.method === method && e.params?.requestId === requestId, 15000);
        const out = [];
        for (const [m, params, sessionId] of calls) out.push({ method: m, ...(await outcome(c.send(m, params, sessionId))) });
        await done;
        await sleep(500);
        return { out, events: c.events.map((e) => ({ method: e.method, text: JSON.stringify(e.params ?? {}) })) };
      }),
    callsOnPage: (browser, calls, paused = []) =>
      run(browser, async (c) => {
        const { targetId } = await c.send('Target.createTarget', { url: 'about:blank' });
        const { sessionId } = await c.send('Target.attachToTarget', { targetId, flatten: true });
        const out = [];
        for (const [method, params, where] of calls) {
          const session = where === 'page' ? sessionId : undefined;
          if (paused.includes(params?.requestId)) {
            const seen = await outcome(c.waitEvent((e) => e.method === 'Fetch.requestPaused' && e.sessionId === session && e.params?.requestId === params.requestId, 10000));
            if (!seen.ok) {
              out.push({ method, ok: false, error: { message: `the page never saw Fetch.requestPaused ${params.requestId}` } });
              continue;
            }
          }
          out.push({ method, ...(await outcome(c.send(method, params, session))) });
        }
        return { out };
      }),
    drivePage: (browser, url) =>
      run(browser, async (c) => {
        const out = {};
        out.create = await outcome(c.send('Target.createTarget', { url }));
        const targetId = out.create.ok ? out.create.result.targetId : '';
        out.targets = await outcome(c.send('Target.getTargets'));
        out.attach = await outcome(c.send('Target.attachToTarget', { targetId, flatten: true }));
        const sessionId = out.attach.ok ? out.attach.result.sessionId : 'none';
        out.navigate = await outcome(c.send('Page.navigate', { url: `${url}?again=1` }, sessionId));
        out.evaluate = await outcome(c.send('Runtime.evaluate', { expression: '1 + 1' }, sessionId));
        out.document = await outcome(c.send('DOM.getDocument', {}, sessionId));
        out.click = await outcome(c.send('Input.dispatchMouseEvent', { type: 'mousePressed', x: 5, y: 5, button: 'left', clickCount: 1 }, sessionId));
        out.fill = await outcome(c.send('Input.insertText', { text: 'user@example.test' }, sessionId));
        return out;
      }),
    legacyInterception: (browser, all, last) =>
      run(browser, async (c) => {
        const done = c.waitEvent((e) => e.method === 'Network.requestIntercepted' && e.params.interceptionId === last, 15000);
        const setup = await outcome(c.send('Network.setRequestInterception', { patterns: [{ urlPattern: '*' }] }));
        await c.send('Network.enable', {});
        await done;
        await sleep(300);
        const seen = c.events.filter((e) => e.method === 'Network.requestIntercepted').map((e) => e.params.interceptionId);
        const attempts = {};
        for (const id of all) {
          attempts[id] = await outcome(c.send('Network.continueInterceptedRequest', { interceptionId: id }));
        }
        return { setup, seen, attempts };
      }),
    redirectHeaders: (browser, start, hops) =>
      run(browser, async (c) => {
        const results = [];
        const sessions = new Set();
        c.on((e) => {
          if (e.method !== 'Fetch.requestPaused' || !sessions.has(e.sessionId)) return;
          const { requestId, responseStatusCode } = e.params;
          const perRequest = responseStatusCode === undefined && e.params.request.url.startsWith(new URL(start).origin+'/redirect?')
            ? { headers: [...Object.entries(e.params.request.headers ?? {}).filter(([name]) => name.toLowerCase() !== 'authorization').map(([name,value]) => ({name,value:String(value)})), {name:'Authorization',value:'Basic fake-value-0042'}] } : {};
          const go = () => c.send('Fetch.continueRequest', { requestId, ...perRequest }, e.sessionId).catch(() => {});
          if (responseStatusCode >= 300 && responseStatusCode < 400) {
            outcome(c.send('Fetch.getResponseBody', { requestId }, e.sessionId)).then((r) => {
              results.push({ call: `Fetch.getResponseBody ${e.params.request.url}`, ...r });
              go();
            });
            return;
          }
          go();
        });
        const tab = async () => {
          const { targetId, sessionId } = await c.attachTo(start);
          sessions.add(sessionId);
          await c.send('Page.enable', {}, sessionId);
          await c.send('Network.enable', {}, sessionId);
          const headers = await outcome(c.send('Network.setExtraHTTPHeaders', { headers: { Authorization: 'Basic fake-value-0042' } }, sessionId));
          if (headers.ok || headers.error?.code !== -32000 || !headers.error.message?.startsWith('slicc: refused: settings for a whole session')) throw new Error('session headers were not explicitly refused');
          await outcome(c.send('Audits.enable', {}, sessionId));
          await outcome(c.send('Log.enable', {}, sessionId));
          await c.send('Fetch.enable', { patterns: [{ urlPattern: '*', requestStage: 'Request' }, { urlPattern: '*', requestStage: 'Response' }] }, sessionId);
          return { targetId, sessionId };
        };
        const bodies = async (sessionId) => {
          const ids = [...new Set(c.events.filter((e) => e.sessionId === sessionId && e.method.startsWith('Network.') && e.params.requestId).map((e) => e.params.requestId))];
          for (const requestId of ids) results.push({ call: 'Network.getResponseBody', ...(await outcome(c.send('Network.getResponseBody', { requestId }, sessionId))) });
        };
        for (const hop of hops) {
          const a = await tab();
          results.push({ call: 'fetch', ...(await outcome(c.evaluate(`fetch(${JSON.stringify(hop)}, { mode: 'no-cors', credentials: 'include' }).then((r) => r.type + ' ' + r.status + ' ' + r.url, (e) => String(e))`, a.sessionId))) });
          const stream = await outcome(c.send('Network.loadNetworkResource', { frameId: a.targetId, url: hop, options: { disableCache: true, includeCredentials: true } }, a.sessionId));
          results.push({ call: 'Network.loadNetworkResource', ...stream });
          if (stream.ok && stream.result.resource.stream) results.push({ call: 'IO.read', ...(await outcome(c.send('IO.read', { handle: stream.result.resource.stream }, a.sessionId))) });
          await sleep(500);
          await bodies(a.sessionId);
          await outcome(c.send('Target.closeTarget', { targetId: a.targetId }));
          const b = await tab();
          results.push({ call: 'Page.navigate', ...(await outcome(c.send('Page.navigate', { url: hop }, b.sessionId))) });
          await sleep(1500);
          await bodies(b.sessionId);
          await outcome(c.send('Target.closeTarget', { targetId: b.targetId }));
        }
        const events = c.events.filter((e) => sessions.has(e.sessionId)).map((e) => ({ method: e.method, text: JSON.stringify(e.params) }));
        return { events, results: results.map((r) => ({ call: r.call, text: JSON.stringify(r) })) };
      }),
    redirectReads: (browser, embed, flip, override, redirector) =>
      run(browser, async (c) => {
        const results = [];
        const { targetId, sessionId } = await c.attachTo('about:blank');
        const record = async (call, promise) => results.push({ call, ...(await outcome(promise)) });
        c.on((e) => {
          if (e.method !== 'Fetch.requestPaused' || e.sessionId !== sessionId) return;
          const { requestId, request } = e.params;
          if (request.url.includes('n=override2')) record('Fetch.continueRequest redirector', c.send('Fetch.continueRequest', { requestId, url: redirector }, sessionId));
          else if (request.url.includes('n=override')) record('Fetch.continueRequest', c.send('Fetch.continueRequest', { requestId, url: override }, sessionId));
          c.send('Fetch.continueRequest', { requestId }, sessionId).catch(() => {});
        });
        await c.send('Page.enable', {}, sessionId);
        await c.send('Network.enable', {}, sessionId);
        await c.send('DOM.enable', {}, sessionId);
        await c.send('CSS.enable', {}, sessionId);
        await c.send('Runtime.enable', {}, sessionId);
        await outcome(load(c, sessionId, embed));
        await sleep(1000);
        const tree = await outcome(c.send('Page.getResourceTree', {}, sessionId));
        results.push({ call: 'Page.getResourceTree', ...tree });
        const reads = new Map();
        const read = (frameId, url) => {
          if (!frameId || !url) return;
          if (!reads.has(frameId)) reads.set(frameId, new Set());
          reads.get(frameId).add(url);
        };
        const walk = (node) => {
          read(node.frame.id, node.frame.url);
          for (const r of node.resources ?? []) read(node.frame.id, r.url);
          for (const child of node.childFrames ?? []) walk(child);
        };
        if (tree.ok) walk(tree.result.frameTree);
        read(targetId, embed);
        for (const e of c.events) {
          if (e.sessionId !== sessionId) continue;
          if (e.method === 'Page.frameNavigated') read(e.params.frame.id, e.params.frame.url);
          if (e.method === 'Network.requestWillBeSent') read(e.params.frameId, e.params.request.url);
          if (e.method === 'Network.responseReceived') read(e.params.frameId, e.params.response.url);
        }
        for (const [frameId, urls] of reads) {
          for (const url of urls) {
            await record('Page.getResourceContent ' + url, c.send('Page.getResourceContent', { frameId, url }, sessionId));
            await record('Page.searchInResource ' + url, c.send('Page.searchInResource', { frameId, url, query: 'fake' }, sessionId));
          }
        }
        await record('Page.captureSnapshot', c.send('Page.captureSnapshot', { format: 'mhtml' }, sessionId));
        await record('DOM.getDocument', c.send('DOM.getDocument', { depth: -1, pierce: true }, sessionId));
        await record('Page.getFrameTree', c.send('Page.getFrameTree', {}, sessionId));
        await record('targets', c.send('Target.getTargets', {}));
        const contexts = c.events.filter((e) => e.method === 'Runtime.executionContextCreated' && e.sessionId === sessionId).map((e) => e.params.context.id);
        for (const contextId of contexts) await record('Runtime.evaluate', c.send('Runtime.evaluate', { contextId, expression: 'document.documentElement.outerHTML', returnByValue: true }, sessionId));
        for (const e of c.events.filter((x) => x.method === 'CSS.styleSheetAdded' && x.sessionId === sessionId)) {
          await record('CSS.getStyleSheetText', c.send('CSS.getStyleSheetText', { styleSheetId: e.params.header.styleSheetId }, sessionId));
        }
        await record('xhr', c.evaluate(`new Promise((resolve) => { const x = new XMLHttpRequest(); x.open('GET', ${JSON.stringify(flip)}); x.onloadend = () => resolve(x.status + ' ' + x.responseText); x.send(); })`, sessionId));
        await sleep(300);
        const xhr = c.events.find((e) => e.sessionId === sessionId && e.method === 'Network.requestWillBeSent' && e.params.request.url === flip);
        if (xhr) await record('Network.replayXHR', c.send('Network.replayXHR', { requestId: xhr.params.requestId }, sessionId));
        await sleep(1500);
        await c.send('Fetch.enable', { patterns: [{ urlPattern: '*n=override*', requestStage: 'Request' }] }, sessionId);
        await record('fetch override', c.evaluate(`fetch(${JSON.stringify(embed + '?n=override')}).then((r) => r.text(), (e) => String(e))`, sessionId));
        await record('fetch override2', c.evaluate(`fetch(${JSON.stringify(embed + '?n=override2')}).then((r) => r.text(), (e) => String(e))`, sessionId));
        await sleep(500);
        const ids = [...new Set(c.events.filter((e) => e.sessionId === sessionId && e.method.startsWith('Network.') && e.params.requestId).map((e) => e.params.requestId))];
        for (const requestId of ids) await record('Network.getResponseBody', c.send('Network.getResponseBody', { requestId }, sessionId));
        await record('Network.loadNetworkResource', c.send('Network.loadNetworkResource', { frameId: targetId, url: embed, options: { disableCache: true, includeCredentials: true } }, sessionId));
        await record('Network.loadNetworkResource browser', c.send('Network.loadNetworkResource', { url: embed, options: { disableCache: true, includeCredentials: false } }));
        await outcome(c.send('Target.closeTarget', { targetId }));
        const events = c.events.filter((e) => e.sessionId === sessionId).map((e) => ({ method: e.method, text: JSON.stringify(e.params) }));
        return { events, results: results.map((r) => ({ call: r.call, text: JSON.stringify(r) })) };
      }),
    redirectAssets: (browser, page) =>
      run(browser, async (c) => {
        const results = [];
        const record = async (call, promise) => results.push({ call, ...(await outcome(promise)) });
        const { targetId, sessionId } = await c.attachTo('about:blank');
        const sessions = new Set([sessionId]);
        const kinds = new Map([[sessionId, '']]);
        const targetSessions = new Map([[targetId, sessionId]]);
        const autoAttach = { autoAttach: true, waitForDebuggerOnStart: true, flatten: true };
        c.on((e) => {
          if (e.method !== 'Target.attachedToTarget') return;
          const { sessionId: child, targetInfo } = e.params;
          let kind = null;
          if (targetInfo.type === 'worker' && kinds.get(e.sessionId) === '') kind = 'worker ';
          else if (targetInfo.type === 'worker' && kinds.get(e.sessionId) === 'worker ') kind = 'nested ';
          if (kind === null) return;
          sessions.add(child);
          kinds.set(child, kind);
          targetSessions.set(targetInfo.targetId, child);
          (kind === 'worker ' ? c.send('Target.setAutoAttach', autoAttach, child) : Promise.resolve())
            .then(() => c.send('Runtime.runIfWaitingForDebugger', {}, child))
            .catch(() => {});
        });
        for (const domain of ['Page', 'Network', 'DOM', 'CSS', 'Runtime']) await c.send(`${domain}.enable`, {}, sessionId);
        await c.send('Target.setAutoAttach', autoAttach, sessionId);
        await outcome(load(c, sessionId, page));
        await sleep(2000);
        const tree = await c.send('Page.getResourceTree', {}, sessionId);
        const variants = (u) => {
          const out = [u, `${u}#x`];
          try {
            const p = new URL(u);
            out.push(u.replace(p.host, p.host.toUpperCase()));
          } catch {}
          return out;
        };
        for (const r of tree.frameTree.resources ?? []) {
          for (const url of variants(r.url)) {
            await record('Page.getResourceContent', c.send('Page.getResourceContent', { frameId: tree.frameTree.frame.id, url }, sessionId));
            await record('Page.searchInResource', c.send('Page.searchInResource', { frameId: tree.frameTree.frame.id, url, query: 'fake' }, sessionId));
          }
        }
        const sheets = c.events.filter((e) => e.method === 'CSS.styleSheetAdded' && e.sessionId === sessionId).map((e) => e.params.header.styleSheetId);
        for (const styleSheetId of sheets) {
          await record('CSS.getStyleSheetText', c.send('CSS.getStyleSheetText', { styleSheetId }, sessionId));
          await record('CSS.collectClassNames', c.send('CSS.collectClassNames', { styleSheetId }, sessionId));
        }
        const { root } = await c.send('DOM.getDocument', {}, sessionId);
        const body = await c.send('DOM.querySelector', { nodeId: root.nodeId, selector: 'body' }, sessionId);
        await record('CSS.getMatchedStylesForNode', c.send('CSS.getMatchedStylesForNode', { nodeId: body.nodeId }, sessionId));
        const { targetInfos } = await c.send('Target.getTargets', {});
        const shared = targetInfos.find((t) => t.type === 'shared_worker' && t.url.includes('kind=shared'));
        let sharedSession = null;
        if (shared) {
          sharedSession = (await c.send('Target.attachToTarget', { targetId: shared.targetId, flatten: true })).sessionId;
          sessions.add(sharedSession);
          targetSessions.set(shared.targetId, sharedSession);
        }
        const scripts = await observerScriptIDs([...targetSessions.keys()]);
        for (const script of scripts) {
          const guarded = targetSessions.get(script.targetId);
          const call = guarded === sharedSession ? 'shared ' : kinds.get(guarded);
          await record(`${call}Debugger.getScriptSource`, c.send('Debugger.getScriptSource', { scriptId: script.scriptId }, guarded));
          await record(`${call}Debugger.searchInContent`, c.send('Debugger.searchInContent', { scriptId: script.scriptId, query: 'fake' }, guarded));
        }
        await outcome(c.send('Target.closeTarget', { targetId }));
        const events = c.events.filter((e) => sessions.has(e.sessionId)).map((e) => ({ method: e.method, text: JSON.stringify(e.params) }));
        return { events, results: results.map((r) => ({ call: r.call, text: JSON.stringify(r) })) };
      }),
    serviceWorkerImports: (browser, page) =>
      run(browser, async (c) => {
        const results = [];
        const log = [];
        const started = Date.now();
        const step = (what) => log.push(`${Date.now() - started}ms ${what}`);
        const record = async (call, promise) => results.push({ call, ...(await outcome(promise)) });
        const { targetId, sessionId } = await c.attachTo(page);
        const workers = new Set();
        const kinds = new Map();
        const targetSessions = new Map();
        c.on((e) => {
          if (e.method !== 'Target.attachedToTarget' || e.sessionId) return;
          const { sessionId: child, targetInfo } = e.params;
          step(`attached ${targetInfo.type} waiting=${e.params.waitingForDebugger}`);
          if (targetInfo.type === 'service_worker' || targetInfo.type === 'shared_worker') {
            workers.add(child);
            kinds.set(child, targetInfo.type === 'shared_worker' ? 'shared' : 'sw');
            targetSessions.set(targetInfo.targetId, child);
          }
          c.send('Runtime.runIfWaitingForDebugger', {}, child)
            .then(() => step(`${targetInfo.type} runIfWaitingForDebugger answered`), (err) => step(`${targetInfo.type} run failed ${err.message}`));
        });
        await record('early shared', c.evaluate(`new Promise((resolve) => { new SharedWorker('/worker.js?kind=early'); setTimeout(() => resolve('started'), 1000); })`, sessionId));
        step('early shared started');
        await c.send('Target.setAutoAttach', { autoAttach: true, waitForDebuggerOnStart: true, flatten: true });
        step('auto-attach on');
        await record('sw ready', c.evaluate(`Promise.race([navigator.serviceWorker.register('/sw.js').then(() => navigator.serviceWorker.ready).then(() => 'ready'), new Promise((r) => setTimeout(() => r('timeout'), 15000))])`, sessionId));
        step('ready settled');
        await record('shared started', c.evaluate(`new Promise((resolve) => { const w = new SharedWorker('/worker.js?kind=shared2'); w.onerror = () => resolve('error'); setTimeout(() => resolve('started'), 1500); })`, sessionId));
        step('shared started');
        const { targetInfos } = await c.send('Target.getTargets', {});
        const early = targetInfos.find((t) => t.type === 'shared_worker' && t.url.includes('kind=early'));
        if (early) {
          const { sessionId: explicit } = await c.send('Target.attachToTarget', { targetId: early.targetId, flatten: true });
          step('early explicitly attached');
          targetSessions.set(early.targetId, explicit);
          workers.add(explicit);
          kinds.set(explicit, 'shared');
          await record('early Debugger.enable', Promise.race([c.send('Debugger.enable', {}, explicit), sleep(40000).then(() => { throw new Error('timeout'); })]));
          step('early Debugger.enable settled');
        }
        await record('sw redirect', c.evaluate(`navigator.serviceWorker.register('/r/sw.js', { scope: '/r/' }).then(() => 'registered')`, sessionId));
        await sleep(1000);
        const scripts = await observerScriptIDs([...targetSessions.keys()]);
        for (const script of scripts) {
          const guarded = targetSessions.get(script.targetId);
          await record(`${kinds.get(guarded)} Debugger.getScriptSource`, c.send('Debugger.getScriptSource', { scriptId: script.scriptId }, guarded));
        }
        step('sources read');
        await outcome(c.send('Target.setAutoAttach', { autoAttach: false, waitForDebuggerOnStart: false }));
        await outcome(c.evaluate(`navigator.serviceWorker.getRegistrations().then((rs) => Promise.all(rs.map((r) => r.unregister()))).then(() => 'gone')`, sessionId));
        await outcome(c.send('Target.closeTarget', { targetId }));
        const events = c.events.filter((e) => workers.has(e.sessionId)).map((e) => ({ method: e.method, text: JSON.stringify(e.params) }));
        return { events, results: results.map((r) => ({ call: r.call, text: JSON.stringify(r) })), log };
      }),
    ordinaryScrubHTML: (url, html) =>
      run('chrome', async (c) => {
        const { targetId, sessionId } = await c.attachTo('about:blank');
        await c.send('Page.enable', {}, sessionId);
        await load(c, sessionId, url);
        const control = await c.evaluate(`document.body.innerHTML = ${JSON.stringify(html)}; document.documentElement.outerHTML`, sessionId);
        const { root } = await c.send('DOM.getDocument', {}, sessionId);
        const nodeId = root.children.find((node) => node.nodeType === 1).nodeId;
        const { outerHTML } = await c.send('DOM.getOuterHTML', { nodeId }, sessionId);
        await c.send('Target.closeTarget', { targetId });
        return { control, guarded: outerHTML };
      }),
    scrubBoundedPage: (url, text, titleText) =>
      run('chrome', async (c) => {
        const { targetId, sessionId } = await c.attachTo('about:blank');
        await c.send('Page.enable', {}, sessionId);
        await load(c, sessionId, url);
        await c.send('Target.setDiscoverTargets', { discover: true });
        await c.send('Console.enable', {}, sessionId);
        const mark = c.events.length;
        const consoleText = c.waitEvent((e) => c.events.indexOf(e) >= mark && e.method === 'Console.messageAdded' && e.sessionId === sessionId, 5000);
        c.callTimeout = 5000;
        const start = performance.now();
        const title = c.evaluate(`new Promise((resolve) => { document.dispatchEvent(new CustomEvent('scrub-bound', { detail: ${JSON.stringify({ title: titleText, text })} })); requestAnimationFrame(() => requestAnimationFrame(() => resolve(document.title === ${JSON.stringify(titleText)}))); })`, sessionId).then(async (set) => {
          if (!set) throw new Error('the page did not set its adversarial title');
          return (await c.send('Target.getTargetInfo', { targetId })).targetInfo.title;
        });
        const [receivedTitle, logged] = await Promise.all([title, consoleText]);
        const elapsed = performance.now() - start;
        await c.send('Target.closeTarget', { targetId });
        return { title: receivedTitle, console: logged.params.message.text, elapsed };
      }),
    scrubBoundedDiscovery: (browser) =>
      run(browser, async (c) => {
        const done = c.waitEvent((e) => e.method === 'Browser.downloadProgress' && e.params.guid === 'scrub-bound-done', 5000);
        await Promise.all([done, c.send('Target.setDiscoverTargets', { discover: true })]);
        return {
          titles: c.events.filter((e) => e.method === 'Target.targetInfoChanged' && e.params.targetInfo.targetId.startsWith('BOUND')).map((e) => e.params.targetInfo.title),
          console: c.events.filter((e) => e.method === 'Browser.downloadProgress' && e.params.guid !== 'scrub-bound-done').map((e) => e.params.guid),
        };
      }),
    fragmentDiscovery: (browser) =>
      run(browser, async (c) => {
        const done = c.waitEvent((e) => e.method === 'Browser.downloadProgress' && e.params.guid === 'fragment-scrub-done', 5000);
        await Promise.all([done, c.send('Target.setDiscoverTargets', { discover: true })]);
        return {
          infos: c.events.filter((e) => e.method === 'Target.targetInfoChanged' && e.params.targetInfo.targetId.startsWith('FRAG')).map((e) => e.params.targetInfo),
          received: JSON.stringify(c.events),
        };
      }),
    framedWorker: (browser) =>
      run(browser, async (c) => {
        const done = c.waitEvent((e) => e.method === 'Browser.downloadProgress' && e.params.guid === 'framed-worker-done', 15000);
        await c.send('Target.setDiscoverTargets', { discover: true });
        await done;
        const attach = async (targetId) => outcome(c.send('Target.attachToTarget', { targetId, flatten: true }));
        const info = async (targetId) => outcome(c.send('Target.getTargetInfo', { targetId }));
        return {
          list: (await c.send('Target.getTargets')).targetInfos,
          framedAttach: await attach('W-framed'),
          sharedAttach: await attach('W-shared'),
          staleAttach: await attach('W-stale'),
          serviceAttach: await attach('W-service'),
          framedInfo: await info('W-framed'),
          ordinaryInfo: await info('W-ordinary'),
          events: c.events.map((e) => ({
            method: e.method,
            sessionId: e.sessionId || '',
            targetId: e.params?.targetInfo?.targetId || e.params?.targetId || '',
            type: e.params?.targetInfo?.type || '',
            url: e.params?.targetInfo?.url || e.params?.request?.url || e.params?.entry?.url || '',
            text: e.params?.message?.text || e.params?.entry?.text || e.params?.args?.[0]?.value || '',
          })),
        };
      }),
    closeProtectedKeptFake: (browser) =>
      run(browser, async (c) => {
        await c.send('Target.setDiscoverTargets', { discover: true });
        const touch = async (targetId) => {
          const attached = await outcome(c.send('Target.attachToTarget', { targetId, flatten: true }));
          if (!attached.ok) return attached;
          const sessionId = attached.result.sessionId;
          await outcome(c.send('Page.enable', {}, sessionId));
          await outcome(c.send('Target.detachFromTarget', { sessionId }));
          return attached;
        };
        await touch('P-ordinary');
        await touch('T-os');
        await touch('T-vault');
        await touch('T-error');
        const os = await outcome(c.send('Target.closeTarget', { targetId: 'T-os' }));
        const osGone = await waitGone(c, 'T-os', os);
        const vault = await outcome(c.send('Target.closeTarget', { targetId: 'T-vault' }));
        const vaultGone = await waitGone(c, 'T-vault', vault);
        const error = await outcome(c.send('Target.closeTarget', { targetId: 'T-error' }));
        const errorGone = await waitGone(c, 'T-error', error);
        return { os, osGone, vault, vaultGone, error, errorGone };
      }),
    workerListing: (browser) =>
      run(browser, async (c) => {
        const done = c.waitEvent((e) => e.method === 'Browser.downloadProgress' && e.params.guid === 'worker-listing-done', 15000);
        await c.send('Target.setDiscoverTargets', { discover: true });
        await done;
        const info = async (targetId) => outcome(c.send('Target.getTargetInfo', { targetId }));
        const attach = await outcome(c.send('Target.attachToTarget', { targetId: 'W-protected', flatten: true }));
        return {
          list: (await c.send('Target.getTargets')).targetInfos,
          protectedInfo: await info('W-protected'),
          ordinaryInfo: await info('W-ordinary'),
          pageInfo: await info('P-seven'),
          tabInfo: await info('T-seven'),
          attach,
          events: c.events
            .filter((e) => ['Target.targetCreated', 'Target.targetInfoChanged', 'Target.targetDestroyed'].includes(e.method))
            .map((e) => ({
              method: e.method,
              targetId: e.params.targetId || e.params.targetInfo?.targetId,
              type: e.params.targetInfo?.type,
              url: e.params.targetInfo?.url,
              title: e.params.targetInfo?.title,
            })),
        };
      }),
    discoveryScrub: (browser) =>
      run(browser, async (c) => {
        const done = c.waitEvent((e) => e.method === 'Target.targetInfoChanged' && e.params.targetInfo.targetId === 'T9', 15000);
        await c.send('Target.setDiscoverTargets', { discover: true });
        await done;
        const infos = [];
        for (let i = 0; i < 10; i++) infos.push((await c.send('Target.getTargetInfo', { targetId: `T${i}` })).targetInfo);
        return {
          infos,
          list: (await c.send('Target.getTargets')).targetInfos,
          events: c.events.filter((e) => ['Target.targetCreated', 'Target.targetInfoChanged'].includes(e.method)).map((e) => ({ method: e.method, info: e.params.targetInfo })),
          text: c.events.filter((e) => ['Page.frameNavigated', 'Browser.downloadProgress'].includes(e.method)).map((e) => e.method === 'Page.frameNavigated' ? e.params.frame.name : e.params.guid),
        };
      }),
    scale: async (browser, shown, hidden) => {
      const began = performance.now();
      let c;
      try {
        c = await CdpClient.open(getLink(), browser);
      } catch (error) {
        return { ...describe(error), cdpError: error.cdp ?? null };
      }
      const open = performance.now() - began;
      let at = performance.now();
      const list = (await c.send('Target.getTargets')).targetInfos;
      const listMs = performance.now() - at;
      at = performance.now();
      const infos = await Promise.all([...shown, ...hidden].map((targetId) => outcome(c.send('Target.getTargetInfo', { targetId }))));
      const infoMs = performance.now() - at;
      return {
        open,
        list: listMs,
        info: infoMs,
        listed: list.map((t) => t.targetId),
        shown: infos.slice(0, shown.length).filter((r) => r.ok && r.result.targetInfo?.targetId).map((r) => r.result.targetInfo.targetId),
        hidden: infos.slice(shown.length).map((r) => (r.ok ? { ok: true, targetId: r.result.targetInfo?.targetId ?? '' } : { ok: false, code: r.error.code ?? 0 })),
        closed: await c.close(),
      };
    },
    iframeListingScrub: (browser) =>
      run(browser, async (c) => {
        await c.send('Target.setDiscoverTargets', { discover: true });
        await new Promise((resolve) => setTimeout(resolve, 500));
        const listed = (await c.send('Target.getTargets')).targetInfos.find((t) => t.targetId === 'IFRAME') || null;
        const info = await outcome(c.send('Target.getTargetInfo', { targetId: 'IFRAME' }));
        const attach = await outcome(c.send('Target.attachToTarget', { targetId: 'IFRAME', flatten: true }));
        return {
          listed,
          info,
          attach,
          events: c.events
            .filter((e) => ['Target.targetCreated', 'Target.targetInfoChanged'].includes(e.method) && e.params.targetInfo?.targetId === 'IFRAME')
            .map((e) => ({ method: e.method, url: e.params.targetInfo.url, title: e.params.targetInfo.title })),
        };
      }),
    extraInfo: (browser, last) =>
      run(browser, async (c) => {
        const done = c.waitEvent((e) => e.method === 'Network.responseReceivedExtraInfo' && e.params.requestId === last, 15000);
        await c.send('Network.enable', {});
        await done;
        const events = c.events.filter((e) => e.method.startsWith('Network.')).map((e) => ({ method: e.method, requestId: e.params.requestId, text: JSON.stringify(e.params) }));
        return { events };
      }),
    foreignExtensionFrame: (browser, targetId, frameTargetId, origin) =>
      run(browser, async (c) => {
        const shownRefusal =
          "slicc: refused: a browser extension's frame (chrome-extension://) is showing or focused in this tab, such as a password manager's autofill list; close it or reload the tab";
        const presentRefusal =
          "slicc: refused: this tab holds a browser extension's frame (chrome-extension://), such as a password manager's autofill list, so it can't be captured whole or streamed; reload the tab to remove it; an active screencast is stopped or its frames are dropped until the frame is gone";
        const { sessionId } = await c.send('Target.attachToTarget', { targetId, flatten: true });
        await c.send('Runtime.enable', {}, sessionId);
        await c.send('DOM.enable', {}, sessionId);
        await c.send('Accessibility.enable', {}, sessionId);
        const read = await outcome(c.send('Runtime.evaluate', { expression: 'self.origin', returnByValue: true }, sessionId));
        const painted = async () => {
          await c.send(
            'Runtime.evaluate',
            {
              expression:
                'new Promise((resolve) => { requestAnimationFrame(() => requestAnimationFrame(resolve)); setTimeout(resolve, 250); })',
              awaitPromise: true,
              returnByValue: true,
            },
            sessionId
          );
        };
        const style = async (apply) => {
          await c.send(
            'Runtime.evaluate',
            {
              expression: `(() => { const f = document.getElementById('slicc-extension-frame'); if (!f) throw new Error('missing frame'); ${apply}; return true; })()`,
              returnByValue: true,
            },
            sessionId
          );
          await painted();
        };
        await style('f.hidden = true; f.style.cssText = ""');
        const hiddenShot = await outcome(c.send('Page.captureScreenshot', { format: 'png' }, sessionId));
        const hiddenKey = await outcome(c.send('Input.insertText', { text: 'k' }, sessionId));
        await style('f.hidden = false; f.style.cssText = "position:fixed;right:0;bottom:0;width:300px;height:200px;border:0;opacity:0"');
        const opacityShot = await outcome(c.send('Page.captureScreenshot', { format: 'png' }, sessionId));
        await style('f.hidden = false; f.style.cssText = "position:fixed;right:0;bottom:0;width:300px;height:200px;border:0"');
        const poison = await outcome(
          c.send(
            'Page.createIsolatedWorld',
            { frameId: targetId, worldName: 'slicc-extension-frames' },
            sessionId
          )
        );
        if (poison.ok && poison.result?.executionContextId) {
          await outcome(
            c.send(
              'Runtime.evaluate',
              {
                contextId: poison.result.executionContextId,
                expression:
                  'Element.prototype.checkVisibility = function(){ return false; }; Object.defineProperty(Document.prototype, "activeElement", { get(){ return null; } }); true',
                returnByValue: true,
              },
              sessionId
            )
          );
        }
        const poisonedShot = await outcome(c.send('Page.captureScreenshot', { format: 'png' }, sessionId));
        await style(
          'f.hidden = false; f.style.cssText = "position:fixed;right:0;bottom:0;width:300px;height:200px;border:0"; f.focus(); try { f.contentWindow && f.contentWindow.focus(); } catch (_) {}'
        );
        const focusedShot = await outcome(c.send('Page.captureScreenshot', { format: 'png' }, sessionId));
        const shownShot = await outcome(c.send('Page.captureScreenshot', { format: 'png' }, sessionId));
        const shownKey = await outcome(c.send('Input.insertText', { text: 'k' }, sessionId));
        const cast = await outcome(c.send('Page.startScreencast', { format: 'png' }, sessionId));
        const tabMirror = await outcome(c.send('Cast.startTabMirroring', { presentationUrl: 'https://example.test/' }, sessionId));
        const layer = await outcome(c.send('LayerTree.makeSnapshot', { layerId: 1 }, sessionId));
        const replay = await outcome(c.send('LayerTree.replaySnapshot', { snapshotId: '1' }, sessionId));
        const pdf = await outcome(c.send('Page.printToPDF', {}, sessionId));
        const snap = await outcome(c.send('Page.captureSnapshot', {}, sessionId));
        const src = await outcome(
          c.send(
            'Runtime.evaluate',
            {
              expression: "document.getElementById('slicc-extension-frame')?.src ?? ''",
              returnByValue: true,
            },
            sessionId
          )
        );
        const outer = await outcome(
          c.send(
            'Runtime.evaluate',
            {
              expression: 'document.body.outerHTML',
              returnByValue: true,
            },
            sessionId
          )
        );
        const jsonSrc = await outcome(
          c.send(
            'Runtime.evaluate',
            {
              expression:
                "JSON.stringify({ src: document.getElementById('slicc-extension-frame')?.src ?? '' })",
              returnByValue: true,
            },
            sessionId
          )
        );
        const ordinaryHTML =
          '<main><a href="https://vault.sliccy.ai/scrub-secret-fixture">x</a>' +
          'https://catalog.example.org/product/1 '.repeat(100) +
          '</main>';
        const ordinary = await outcome(
          c.send(
            'Runtime.evaluate',
            {
              expression: JSON.stringify(ordinaryHTML),
              returnByValue: true,
            },
            sessionId
          )
        );
        const keyEval = await outcome(
          c.send(
            'Runtime.evaluate',
            {
              expression: "({[document.getElementById('slicc-extension-frame').src]: 1})",
              returnByValue: true,
            },
            sessionId
          )
        );
        const doc = await outcome(
          c.send(
            'Runtime.evaluate',
            {
              expression: 'document',
              returnByValue: false,
            },
            sessionId
          )
        );
        let keyCall = { ok: false, result: null, error: null };
        if (doc.ok && doc.result?.result?.objectId) {
          keyCall = await outcome(
            c.send(
              'Runtime.callFunctionOn',
              {
                objectId: doc.result.result.objectId,
                functionDeclaration:
                  "function(){ return {[document.getElementById('slicc-extension-frame').src]: 1}; }",
                returnByValue: true,
              },
              sessionId
            )
          );
        }
        const ax = await outcome(c.send('Accessibility.getFullAXTree', {}, sessionId));
        const tree = await outcome(c.send('Page.getFrameTree', {}, sessionId));
        const list = await outcome(c.send('Target.getTargets'));
        const frameAttach = await outcome(c.send('Target.attachToTarget', { targetId: frameTargetId, flatten: true }));
        if (frameAttach.ok) await outcome(c.send('Target.detachFromTarget', { sessionId: frameAttach.result.sessionId }));
        const listed = list.ok && JSON.stringify(list.result).includes('chrome-extension://');
        const treeLeak = tree.ok && JSON.stringify(tree.result).includes('chrome-extension://');
        const srcLeak = src.ok && JSON.stringify(src.result).includes('chrome-extension://');
        const outerLeak = outer.ok && JSON.stringify(outer.result).includes('chrome-extension://');
        const jsonLeak = jsonSrc.ok && JSON.stringify(jsonSrc.result).includes('chrome-extension://');
        const keyEvalLeak = keyEval.ok && JSON.stringify(keyEval.result).includes('chrome-extension://');
        const keyCallLeak = keyCall.ok && JSON.stringify(keyCall.result).includes('chrome-extension://');
        const axLeak = ax.ok && JSON.stringify(ax.result).includes('chrome-extension://');
        const ordinaryIntact = ordinary.ok && ordinary.result?.result?.value === ordinaryHTML;
        await c.send('Target.detachFromTarget', { sessionId });
        return {
          attached: true,
          read: read.ok && read.result.result?.value === origin,
          hiddenShot: hiddenShot.ok,
          hiddenKey: hiddenKey.ok,
          opacityShot: opacityShot.ok,
          opacityShotRefusal: opacityShot.ok ? null : opacityShot.error?.message,
          poisonedShot: poisonedShot.ok,
          poisonedShotRefusal: poisonedShot.ok ? null : poisonedShot.error?.message,
          focusedShot: focusedShot.ok,
          focusedShotRefusal: focusedShot.ok ? null : focusedShot.error?.message,
          shownShot: shownShot.ok,
          shownShotRefusal: shownShot.ok ? null : shownShot.error?.message,
          shownKey: shownKey.ok,
          shownKeyRefusal: shownKey.ok ? null : shownKey.error?.message,
          cast: cast.ok,
          castRefusal: cast.ok ? null : cast.error?.message,
          tabMirror: tabMirror.ok,
          tabMirrorRefusal: tabMirror.ok ? null : tabMirror.error?.message,
          layer: layer.ok,
          layerRefusal: layer.ok ? null : layer.error?.message,
          replay: replay.ok,
          replayRefusal: replay.ok ? null : replay.error?.message,
          pdf: pdf.ok,
          pdfRefusal: pdf.ok ? null : pdf.error?.message,
          snap: snap.ok,
          snapRefusal: snap.ok ? null : snap.error?.message,
          listed,
          treeLeak,
          srcLeak,
          outerLeak,
          jsonLeak,
          keyEvalLeak,
          keyCallLeak,
          axLeak,
          ordinaryIntact,
          frameAttach: frameAttach.ok,
          shownRefusal,
          presentRefusal,
        };
      }),
    foreignExtensionFrameScreencast: (browser, origin, frameURL) =>
      run(browser, async (c) => {
        const { targetId, sessionId } = await c.attachTo(origin + '/?n=extension-cast');
        await c.send('Runtime.enable', {}, sessionId);
        await c.send('Page.enable', {}, sessionId);
        const cast = await outcome(c.send('Page.startScreencast', { format: 'png', everyNthFrame: 1 }, sessionId));
        await sleep(500);
        const before = c.events.filter((e) => e.method === 'Page.screencastFrame' && e.sessionId === sessionId).length;
        await c.send(
          'Runtime.evaluate',
          {
            expression: `(() => {
  const f = document.createElement('iframe');
  f.id = 'slicc-extension-frame';
  f.src = ${JSON.stringify(frameURL)};
  f.hidden = true;
  document.body.append(f);
  return f.src;
})()`,
            returnByValue: true,
            awaitPromise: true,
          },
          sessionId
        );
        await sleep(1500);
        const after = c.events.filter((e) => e.method === 'Page.screencastFrame' && e.sessionId === sessionId).length;
        await outcome(c.send('Page.stopScreencast', {}, sessionId));
        await outcome(c.send('Target.closeTarget', { targetId }));
        return { cast: cast.ok, before, after, grew: after > before };
      }),
    foreignExtensionFrameProbeWorlds: (browser, targetId, n) =>
      run(browser, async (c) => {
        const { sessionId } = await c.send('Target.attachToTarget', { targetId, flatten: true });
        await c.send('Runtime.enable', {}, sessionId);
        await c.send(
          'Runtime.evaluate',
          {
            expression: `(() => { const f = document.getElementById('slicc-extension-frame'); if (!f) throw new Error('missing frame'); f.hidden = true; f.style.cssText = ''; return true; })()`,
            returnByValue: true,
          },
          sessionId
        );
        for (let i = 0; i < n; i += 1) {
          const key = await outcome(c.send('Input.insertText', { text: 'x' }, sessionId));
          if (!key.ok) {
            await c.send('Target.detachFromTarget', { sessionId });
            return { ok: false, refusal: key.error?.message ?? '', inserts: i };
          }
        }
        await c.send('Target.detachFromTarget', { sessionId });
        return { ok: true, inserts: n };
      }),
    foreignExtensionFrameConcurrentShots: (browser) =>
      run(browser, async (c) => {
        const shownRefusal =
          "slicc: refused: a browser extension's frame (chrome-extension://) is showing or focused in this tab, such as a password manager's autofill list; close it or reload the tab";
        const open = async (url) => {
          const { targetId } = await c.send('Target.createTarget', { url });
          const { sessionId } = await c.send('Target.attachToTarget', { targetId, flatten: true });
          await c.send('Runtime.enable', {}, sessionId);
          await c.send('Page.enable', {}, sessionId);
          return { targetId, sessionId };
        };
        const left = await open('https://ordinary.test/?n=left');
        const right = await open('https://ordinary.test/?n=right');
        const aPending = outcome(c.send('Page.captureScreenshot', { format: 'png' }, left.sessionId));
        await c.send('Page.getLayoutMetrics', {}, left.sessionId);
        const b = await outcome(c.send('Page.captureScreenshot', { format: 'png' }, right.sessionId));
        await c.send('Page.getLayoutMetrics', {}, right.sessionId);
        const a = await aPending;
        await c.send('Target.detachFromTarget', { sessionId: left.sessionId });
        await c.send('Target.detachFromTarget', { sessionId: right.sessionId });
        return {
          left: a.ok,
          right: b.ok,
          leftRefusal: a.ok ? null : a.error?.message,
          rightRefusal: b.ok ? null : b.error?.message,
          shownRefusal,
        };
      }),
    foreignExtensionFrameSiblingDirtyShots: (browser) =>
      run(browser, async (c) => {
        const shownRefusal =
          "slicc: refused: a browser extension's frame (chrome-extension://) is showing or focused in this tab, such as a password manager's autofill list; close it or reload the tab";
        const { targetId } = await c.send('Target.createTarget', { url: 'https://ordinary.test/?n=sibling-dirty' });
        const { sessionId } = await c.send('Target.attachToTarget', { targetId, flatten: true });
        await c.send('Runtime.enable', {}, sessionId);
        await c.send('Page.enable', {}, sessionId);
        const first = outcome(c.send('Page.captureScreenshot', { format: 'png' }, sessionId));
        await sleep(50);
        const second = outcome(c.send('Page.captureScreenshot', { format: 'png' }, sessionId));
        const [a, b] = await Promise.all([first, second]);
        await c.send('Target.detachFromTarget', { sessionId });
        return {
          firstOk: a.ok,
          secondOk: b.ok,
          firstRefusal: a.ok ? null : a.error?.message,
          secondRefusal: b.ok ? null : b.error?.message,
          shownRefusal,
        };
      }),
    foreignExtensionFrameDetachMidProbe: (browser) =>
      run(browser, async (c) => {
        const shownRefusal =
          "slicc: refused: a browser extension's frame (chrome-extension://) is showing or focused in this tab, such as a password manager's autofill list; close it or reload the tab";
        const open = async (url) => {
          const { targetId } = await c.send('Target.createTarget', { url });
          const { sessionId } = await c.send('Target.attachToTarget', { targetId, flatten: true });
          await c.send('Runtime.enable', {}, sessionId);
          await c.send('Page.enable', {}, sessionId);
          return { targetId, sessionId };
        };
        const first = await open('https://ordinary.test/?n=first');
        const second = await open('https://ordinary.test/?n=second');
        const pending = outcome(c.send('Page.captureScreenshot', { format: 'png' }, first.sessionId));
        await c.send('Page.getLayoutMetrics', {}, first.sessionId);
        await c.send('Target.detachFromTarget', { sessionId: first.sessionId });
        const next = await outcome(c.send('Page.captureScreenshot', { format: 'png' }, second.sessionId));
        await c.send('Page.getLayoutMetrics', {}, second.sessionId);
        await pending;
        await c.send('Target.detachFromTarget', { sessionId: second.sessionId });
        return {
          ok: next.ok,
          refusal: next.ok ? null : next.error?.message,
          shownRefusal,
        };
      }),
    foreignExtensionFramePaintDeadline: (browser) =>
      run(browser, async (c) => {
        const shownRefusal =
          "slicc: refused: a browser extension's frame (chrome-extension://) is showing or focused in this tab, such as a password manager's autofill list; close it or reload the tab";
        const start = Date.now();
        const { targetId } = await c.send('Target.createTarget', { url: 'about:blank' });
        const { sessionId } = await c.send('Target.attachToTarget', { targetId, flatten: true });
        await c.send('Runtime.enable', {}, sessionId);
        await c.send('Page.enable', {}, sessionId);
        const shot = await outcome(c.send('Page.captureScreenshot', { format: 'png' }, sessionId));
        const ms = Date.now() - start;
        await outcome(c.send('Target.closeTarget', { targetId }));
        return {
          ok: shot.ok,
          refusal: shot.ok ? null : shot.error?.message,
          shownRefusal,
          ms,
        };
      }),
    extensionFramePlacementMarker: (browser) =>
      run(browser, async (c) => {
        const want = { version: 1, kind: 'extensionFrame' };
        const markerOf = (node) => node?.sliccExtensionFrame ?? null;
        const { targetId } = await c.send('Target.createTarget', { url: 'about:blank' });
        const { sessionId } = await c.send('Target.attachToTarget', { targetId, flatten: true });
        await c.send('DOM.enable', {}, sessionId);
        const setChild = c.waitEvent((e) => e.method === 'DOM.setChildNodes' && e.sessionId === sessionId, 10000);
        const inserted = c.waitEvent((e) => e.method === 'DOM.childNodeInserted' && e.sessionId === sessionId, 10000);
        const doc = await outcome(c.send('DOM.getDocument', { depth: -1, pierce: true }, sessionId));
        const described = await outcome(c.send('DOM.describeNode', { nodeId: 2, depth: 0 }, sessionId));
        const setNodes = await setChild;
        const insertedEvent = await inserted;
        const root = doc.result?.root;
        const kids = root?.children ?? [];
        const byId = Object.fromEntries(kids.filter((n) => n.frameId).map((n) => [n.frameId, n]));
        const srcOnly = kids.find((n) => !n.frameId && Array.isArray(n.attributes) && n.attributes.includes('src'));
        const payload = JSON.stringify({
          doc: doc.result,
          described: described.result,
          setChildNodes: setNodes?.params,
          childNodeInserted: insertedEvent?.params,
        });
        await c.send('Target.detachFromTarget', { sessionId });
        return {
          ok: doc.ok && described.ok,
          foreign: markerOf(byId.FRAME),
          frameEl: markerOf(byId.FRAMEEL),
          ordinary: markerOf(byId.ORDINARY),
          srcOnly: markerOf(srcOnly),
          own: markerOf(byId.OWN),
          described: markerOf(described.result?.node),
          setChild: markerOf(setNodes?.params?.nodes?.[0]),
          inserted: markerOf(insertedEvent?.params?.node),
          want,
          leaked: /chrome-extension:\/\//.test(payload) || /"hidden"\s*:/.test(payload) || /"focused"\s*:/.test(payload),
          inboundLeft: payload.includes('"poisoned"') || payload.includes('"attacker"'),
          payload,
        };
      }),
    extensionFrameEvaluateUnmarked: (browser) =>
      run(browser, async (c) => {
        const { targetId } = await c.send('Target.createTarget', { url: 'about:blank' });
        const { sessionId } = await c.send('Target.attachToTarget', { targetId, flatten: true });
        await c.send('Runtime.enable', {}, sessionId);
        const evaluated = await outcome(
          c.send('Runtime.evaluate', { expression: '({nodeName:"IFRAME",frameId:"FRAME"})', returnByValue: true }, sessionId)
        );
        await c.send('Target.detachFromTarget', { sessionId });
        const value = evaluated.result?.result?.value ?? null;
        return {
          ok: evaluated.ok,
          marked: value != null && Object.prototype.hasOwnProperty.call(value, 'sliccExtensionFrame'),
          value,
        };
      }),
    extensionFrameInnerMessageStrip: (browser) =>
      run(browser, async (c) => {
        const { targetId } = await c.send('Target.createTarget', { url: 'about:blank' });
        const { sessionId } = await c.send('Target.attachToTarget', { targetId, flatten: true });
        const inner = c.waitEvent((e) => e.method === 'Target.receivedMessageFromTarget', 10000);
        await c.send('Runtime.enable', {}, sessionId);
        const event = await inner;
        await c.send('Target.detachFromTarget', { sessionId });
        let parsed = null;
        try {
          parsed = JSON.parse(event?.params?.message ?? 'null');
        } catch {
          parsed = null;
        }
        const raw = event?.params?.message ?? '';
        return {
          ok: !!event,
          marked: raw.includes('sliccExtensionFrame') || raw.includes('"attacker"'),
          message: raw,
          parsed,
        };
      }),
    foreignExtensionFrameDetachReleasesHold: (browser) =>
      run(browser, async (c) => {
        const shownRefusal =
          "slicc: refused: a browser extension's frame (chrome-extension://) is showing or focused in this tab, such as a password manager's autofill list; close it or reload the tab";
        const { targetId } = await c.send('Target.createTarget', { url: 'about:blank' });
        const { sessionId } = await c.send('Target.attachToTarget', { targetId, flatten: true });
        await c.send('Runtime.enable', {}, sessionId);
        await c.send('Page.enable', {}, sessionId);
        const start = Date.now();
        const pending = outcome(c.send('Page.captureScreenshot', { format: 'png' }, sessionId));
        await c.send('Page.getLayoutMetrics', {}, sessionId);
        await c.send('Target.detachFromTarget', { sessionId });
        const shot = await pending;
        const ms = Date.now() - start;
        return {
          ok: !shot.ok && shot.error?.message === shownRefusal,
          refusal: shot.ok ? null : shot.error?.message,
          shownRefusal,
          ms,
        };
      }),
    extensionFrameOwnerAdmission: (browser) =>
      run(browser, async (c) => {
        const { targetId } = await c.send('Target.createTarget', { url: 'about:blank' });
        const other = await c.send('Target.createTarget', { url: 'about:blank' });
        const { sessionId } = await c.send('Target.attachToTarget', { targetId, flatten: true });
        const otherSession = await c.send('Target.attachToTarget', { targetId: other.targetId, flatten: true });
        await c.send('DOM.enable', {}, sessionId);
        await c.send('Runtime.enable', {}, sessionId);
        await c.send('Page.enable', {}, sessionId);
        const owner = await outcome(c.send('DOM.getFrameOwner', { frameId: 'FRAME' }, sessionId));
        const foreignPage = await outcome(c.send('DOM.getFrameOwner', { frameId: 'FRAME2' }, sessionId));
        const attach = await outcome(c.send('Target.attachToTarget', { targetId: 'FRAME', flatten: true }));
        const world = await outcome(c.send('Page.createIsolatedWorld', { frameId: 'FRAME', worldName: 'probe' }, sessionId));
        const evaluate = await outcome(c.send('Runtime.evaluate', { expression: '1', returnByValue: true }, sessionId));
        const worldOnParent = await outcome(
          c.send('Page.createIsolatedWorld', { frameId: targetId, worldName: 'bios-live' }, sessionId)
        );
        await c.send('Target.detachFromTarget', { sessionId });
        await c.send('Target.detachFromTarget', { sessionId: otherSession.sessionId });
        return {
          owner,
          foreignPage,
          attach,
          world,
          evaluate,
          worldOnParent,
          marker: owner.result?.sliccExtensionFrame ?? null,
          keys: owner.ok ? Object.keys(owner.result ?? {}).sort() : [],
        };
      }),
    versionRoute: (browser) =>
      run(browser, async (c) => {
        const plain = await outcome(c.send('Browser.getVersion'));
        const poisoned = await outcome(c.send('Browser.getVersion'));
        const failed = await outcome(c.send('Browser.getVersion'));
        return {
          plain,
          poisoned,
          failed,
          plainKeys: plain.ok ? Object.keys(plain.result ?? {}).sort() : [],
          poisonedKeys: poisoned.ok ? Object.keys(poisoned.result ?? {}).sort() : [],
          failedKeys: failed.ok ? Object.keys(failed.result ?? {}).sort() : failed.error ? Object.keys(failed.error).sort() : [],
        };
      }),
    extensionFrameBiosLiveCheck: (browser, targetId, frameId) =>
      run(browser, async (c) => {
        const { sessionId } = await c.send('Target.attachToTarget', { targetId, flatten: true });
        await c.send('Runtime.enable', {}, sessionId);
        await c.send('DOM.enable', {}, sessionId);
        await c.send('Page.enable', {}, sessionId);
        const world = await outcome(
          c.send('Page.createIsolatedWorld', { frameId: targetId, worldName: 'bios-extension-live' }, sessionId)
        );
        const owner = await outcome(c.send('DOM.getFrameOwner', { frameId }, sessionId));
        let resolved = { ok: false };
        let called = { ok: false };
        if (world.ok && owner.ok && owner.result?.backendNodeId) {
          resolved = await outcome(
            c.send(
              'DOM.resolveNode',
              {
                backendNodeId: owner.result.backendNodeId,
                executionContextId: world.result.executionContextId,
                objectGroup: 'bios-extension-live',
              },
              sessionId
            )
          );
          if (resolved.ok && resolved.result?.object?.objectId) {
            called = await outcome(
              c.send(
                'Runtime.callFunctionOn',
                {
                  objectId: resolved.result.object.objectId,
                  functionDeclaration:
                    'function(){if(!this.isConnected)return true;if(this.checkVisibility({checkOpacity:false,visibilityProperty:true})){const box=this.getBoundingClientRect();if(box.width>0&&box.height>0)return true;}let node=this;for(let depth=0;depth<64;depth++){const root=node.getRootNode();if(root.activeElement!==node)return false;if(!root.host)return true;node=root.host;}return true;}',
                  returnByValue: true,
                },
                sessionId
              )
            );
          }
        }
        await outcome(c.send('Runtime.releaseObjectGroup', { objectGroup: 'bios-extension-live' }, sessionId));
        await c.send('Target.detachFromTarget', { sessionId });
        return {
          world: world.ok,
          owner: owner.ok,
          marker: owner.result?.sliccExtensionFrame ?? null,
          resolved: resolved.ok,
          shown: called.ok ? called.result?.result?.value : null,
          callOk: called.ok,
          ownerKeys: owner.ok ? Object.keys(owner.result ?? {}).sort() : [],
        };
      }),
    localNestProtected: (browser) =>
      run(browser, async (c) => {
        c.callTimeout = 8000;
        const mark = c.events.length;
        await c.send('Target.setDiscoverTargets', { discover: true });
        await c.send('Target.setAutoAttach', { autoAttach: true, waitForDebuggerOnStart: false, flatten: true });
        await c.send('Fixture.step', { name: 'arm-local-nest' });
        await sleep(400);
        const pageAttach = await outcome(c.send('Target.attachToTarget', { targetId: 'P-top', flatten: true }));
        const pageSession = pageAttach.ok ? pageAttach.result.sessionId : '';
        if (pageSession) {
          await outcome(c.send('Page.enable', {}, pageSession));
          await outcome(c.send('Runtime.enable', {}, pageSession));
          await outcome(c.send('Target.setAutoAttach', { autoAttach: true, waitForDebuggerOnStart: false, flatten: true }, pageSession));
        }
        await sleep(400);
        const tree = await outcome(c.send('Page.getFrameTree', {}, pageSession));
        const treeText = tree.ok ? JSON.stringify(tree.result) : '';
        const srcdocInfo = await outcome(c.send('Target.getTargetInfo', { targetId: 'F-srcdoc' }));
        const srcdocAttach = await outcome(c.send('Target.attachToTarget', { targetId: 'F-srcdoc', flatten: true }));
        let childEnable = { ok: false, error: { code: 0, message: '' } };
        if (srcdocAttach.ok) {
          childEnable = await outcome(c.send('Page.enable', {}, srcdocAttach.result.sessionId));
        }
        const contextEval = await outcome(c.send('Runtime.evaluate', { expression: '1', returnByValue: true, contextId: 2 }, pageSession));
        const events = c.events.slice(mark);
        return {
          list: (await c.send('Target.getTargets')).targetInfos.map((t) => t.targetId),
          srcdocInfo,
          srcdocAttach,
          childEnable,
          contextSeen: events.some((e) => e.method === 'Runtime.executionContextCreated' && e.params?.context?.auxData?.frameId === 'FRAME-GC'),
          contextEval,
          frameTree: tree,
          frameTreeHit: treeText.includes('FRAME-GC') || treeText.includes('F-srcdoc') || treeText.includes('FRAME-MID'),
          childAttach: events.some((e) => e.method === 'Target.attachedToTarget' && e.params?.targetInfo?.targetId === 'F-srcdoc'),
          targetEvents: events.some((e) => e.params?.targetInfo?.targetId === 'F-srcdoc' || e.params?.targetId === 'F-srcdoc'),
          events: events.map((e) => e.method),
        };
      }),
    localNestOrdinary: (browser) =>
      run(browser, async (c) => {
        c.callTimeout = 8000;
        const mark = c.events.length;
        await c.send('Target.setDiscoverTargets', { discover: true });
        await c.send('Target.setAutoAttach', { autoAttach: true, waitForDebuggerOnStart: false, flatten: true });
        await c.send('Fixture.step', { name: 'arm-ordinary-nested' });
        await sleep(400);
        const midInfo = await outcome(c.send('Target.getTargetInfo', { targetId: 'F-mid' }));
        const midAttach = await outcome(c.send('Target.attachToTarget', { targetId: 'F-mid', flatten: true }));
        const gcInfo = await outcome(c.send('Target.getTargetInfo', { targetId: 'F-gc' }));
        const gcAttach = await outcome(c.send('Target.attachToTarget', { targetId: 'F-gc', flatten: true }));
        let gcEnable = { ok: false, error: { code: 0, message: '' } };
        if (gcAttach.ok) {
          gcEnable = await outcome(c.send('Page.enable', {}, gcAttach.result.sessionId));
        }
        const disputedInfo = await outcome(c.send('Target.getTargetInfo', { targetId: 'F-disputed' }));
        const disputedAttach = await outcome(c.send('Target.attachToTarget', { targetId: 'F-disputed', flatten: true }));
        const underSevenInfo = await outcome(c.send('Target.getTargetInfo', { targetId: 'F-under-seven' }));
        const underSevenAttach = await outcome(c.send('Target.attachToTarget', { targetId: 'F-under-seven', flatten: true }));
        const events = c.events.slice(mark);
        return {
          list: (await c.send('Target.getTargets')).targetInfos.map((t) => t.targetId),
          midInfo,
          midAttach,
          gcInfo,
          gcAttach,
          gcEnable,
          childAttach: events.some((e) => e.method === 'Target.attachedToTarget' && e.params?.targetInfo?.targetId === 'F-gc' && e.sessionId === 'S-mid'),
          disputedInfo,
          disputedAttach,
          underSevenInfo,
          underSevenAttach,
          events: events.map((e) => e.method),
        };
      }),
    localNestRefusedAnswer: (browser) =>
      run(browser, async (c) => {
        c.callTimeout = 8000;
        await c.send('Target.setDiscoverTargets', { discover: true });
        await c.send('Target.setAutoAttach', { autoAttach: true, waitForDebuggerOnStart: false, flatten: true });
        await c.send('Fixture.step', { name: 'arm-refused-answer' });
        await sleep(300);
        const attached = await outcome(c.send('Target.attachToTarget', { targetId: 'F-mid', flatten: true }));
        const sessionId = attached.ok ? attached.result.sessionId : 'S-mid-client';
        const start = Date.now();
        const evalPromise = outcome(c.send('Runtime.evaluate', { expression: '1', returnByValue: true }, sessionId));
        await sleep(100);
        await c.send('Fixture.step', { name: 'commit-mid-protected' });
        await sleep(200);
        await c.send('Fixture.step', { name: 'flush:mid-eval' });
        const enable = await outcome(c.send('Page.enable', {}, sessionId));
        const evalResult = await evalPromise;
        return { enable, eval: evalResult, ms: Date.now() - start };
      }),
    worldPark: (browser) =>
      run(browser, async (c) => {
        c.callTimeout = 60000;
        await c.send('Target.setDiscoverTargets', { discover: true });
        await c.send('Target.setAutoAttach', { autoAttach: true, waitForDebuggerOnStart: false, flatten: true });
        await c.send('Fixture.step', { name: 'arm-world-park' });
        await sleep(300);
        await c.send('Page.getFrameTree', {}, 'S-top');
        const start = Date.now();
        const order = [];
        const timed = (name, sent) =>
          outcome(sent).then((out) => {
            order.push(name);
            return { ...out, ms: Date.now() - start };
          });
        const world = (frameId) => c.send('Page.createIsolatedWorld', { frameId, worldName: 'park' }, 'S-top');
        const known = await timed('known', world('F-same'));
        const under = await timed('under', world('F-under'));
        const begin = Date.now() - start;
        const unknownA = timed('unknownA', world('F-unknown-a'));
        const unknownB = timed('unknownB', world('F-unknown-b'));
        const later = timed('later', c.send('Runtime.evaluate', { expression: '1', returnByValue: true }, 'S-top'));
        const other = timed('other', c.send('Emulation.setDeviceMetricsOverride', { width: 800, height: 600, deviceScaleFactor: 1, mobile: false }, 'S-two'));
        const [a, b, l, o] = await Promise.all([unknownA, unknownB, later, other]);
        return { known, under, begin, unknownA: a, unknownB: b, later: l, other: o, order };
      }),
  };
}
