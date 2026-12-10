import assert from 'node:assert/strict';
import { WebSocket } from 'ws';
import { SocketClient } from './link/observer.js';

globalThis.WebSocket = WebSocket;
const [endpoint, direct, worker, plain] = process.argv.slice(2);
const { webSocketDebuggerUrl } = await (await fetch(direct + '/json/version')).json();
const raw = await SocketClient.open(webSocketDebuggerUrl);
const client = await SocketClient.open(endpoint);
raw.callTimeout = client.callTimeout = 12000;
client.on(e => {
  if (e.method === 'Debugger.paused') client.send('Debugger.resume', {}, e.sessionId).catch(() => {});
});

async function attach(connection, targetId) {
  const { sessionId } = await connection.send('Target.attachToTarget', { targetId, flatten: true });
  return {
    send: (method, params) => connection.send(method, params, sessionId),
    events: from => connection.events.slice(from).filter(e => e.sessionId === sessionId),
    wait: async (from, method, predicate = () => true) => {
      try {
        return await connection.waitEvent(e => e.sessionId === sessionId && e.method === method && connection.events.indexOf(e) >= from && predicate(e.params));
      } catch {
        throw new Error('missing native ' + method);
      }
    },
  };
}

async function matched(session) {
  const { root } = await session.send('DOM.getDocument');
  const { nodeId } = await session.send('DOM.querySelector', { nodeId: root.nodeId, selector: 'p' });
  const { matchedCSSRules } = await session.send('CSS.getMatchedStylesForNode', { nodeId });
  return matchedCSSRules.map(entry => entry.rule).filter(rule => rule.origin === 'regular');
}

async function sample(r, c, source, visible) {
  const evalValue = async expression => {
    const { result, exceptionDetails } = await r.send('Runtime.evaluate', { expression, awaitPromise: true, returnByValue: true });
    assert.ok(!exceptionDetails, 'fixture evaluation failed');
    return result.value;
  };
  await evalValue('assets.then(()=>true)');
  const rawStart = raw.events.length, start = client.events.length;
  for (const s of [r, c]) {
    await s.send('CSS.enable');
    await s.send('Debugger.enable');
  }
  await c.send('CSS.startRuleUsageTracking');
  await c.send('Profiler.enable');
  await c.send('Profiler.startPreciseCoverage', { callCount: true, detailed: true });
  try {
    const style = await evalValue(`(()=>{const el=document.querySelector('p');el.className='';getComputedStyle(el).color;el.className='fixture';return getComputedStyle(el).getPropertyValue('--sample')})()`);
    assert.ok(style === source && await evalValue('sample') === source, 'fixture assets did not apply');
    const nativeID = (await matched(r)).find(rule => rule.selectorList.text === '.fixture')?.styleSheetId;
    assert.ok(nativeID, 'native rule missing');
    const expected = '.fixture{--sample:' + source + '}';
    assert.ok((await r.send('CSS.getStyleSheetText', { styleSheetId: nativeID })).text === expected, 'native stylesheet missing');
    await evalValue('globalThis.ran=false;setTimeout(runSample,0);true');
    const pause = await r.wait(rawStart, 'Debugger.paused');
    const native = await r.wait(rawStart, 'Debugger.scriptParsed', p => p.scriptId === pause.params.callFrames[0].location.scriptId);
    assert.equal(pause.params.callFrames[0].functionName, 'runSample');
    await r.wait(rawStart, 'Debugger.resumed');
    assert.equal(await evalValue('ran'), true, 'fixture script did not finish');
    const scriptId = native.params.scriptId;
    const rows = (await c.send('Profiler.takePreciseCoverage')).result;
    const rules = (await c.send('CSS.stopRuleUsageTracking')).ruleUsage;
    const projected = await matched(c);
    const events = c.events(start);
    const ids = events.filter(e => e.method === 'CSS.styleSheetAdded' && e.params.header.origin === 'regular').map(e => e.params.header.styleSheetId);
    assert.ok(ids.length === Number(visible), 'stylesheet header availability');
    if (visible) {
      assert.ok((await c.send('CSS.getStyleSheetText', { styleSheetId: ids[0] })).text === expected, 'stylesheet text availability');
      assert.ok(projected.some(rule => rule.styleSheetId === ids[0] && rule.selectorList.text === '.fixture'), 'matched rule availability');
      assert.ok(rules.some(rule => rule.styleSheetId === ids[0] && rule.used), 'rule usage availability');
    } else {
      assert.ok(projected.every(rule => Object.keys(rule).every(k => k === 'origin')), 'matched rule availability');
      assert.equal(rules.length, 0, 'rule usage availability');
    }
    assert.ok(events.some(e => e.method === 'Debugger.paused' && e.params.callFrames[0].location.scriptId === scriptId) === visible, 'pause availability');
    assert.ok(events.some(e => e.method === 'Debugger.scriptParsed' && e.params.scriptId === scriptId) === visible, 'script record availability');
    assert.ok(rows.some(row => row.url === native.params.url && row.scriptId === scriptId && row.functions.some(f => f.ranges.some(range => range.count > 0))) === visible, 'precise coverage availability');
  } finally {
    await c.send('Profiler.stopPreciseCoverage');
    for (const s of [c, r]) {
      await s.send('Debugger.disable');
      await s.send('CSS.disable');
    }
  }
}

try {
  for (const targetId of [worker, plain]) {
    const r = await attach(raw, targetId), c = await attach(client, targetId);
    for (const s of [r, c]) {
      for (const domain of ['Page', 'Runtime', 'DOM']) await s.send(domain + '.enable');
    }
    const site = targetId === worker ? 'worker' : 'plain';
    console.log(site, 'preloaded');
    await sample(r, c, targetId === worker ? 'worker' : 'network', false);
    const from = raw.events.length;
    await r.send('Page.reload');
    await r.wait(from, 'Page.loadEventFired');
    console.log(site, 'reload');
    await sample(r, c, 'network', true);
    if (targetId === plain) {
      const history = await r.send('Page.getNavigationHistory');
      const entry = history.entries[history.currentIndex];
      const away = raw.events.length;
      await r.send('Page.navigate', { url: new URL('/away', entry.url).href });
      await r.wait(away, 'Page.loadEventFired');
      console.log(site, 'restore');
      const back = raw.events.length;
      await r.send('Page.navigateToHistoryEntry', { entryId: entry.id });
      await r.wait(back, 'Page.frameNavigated', p => p.type === 'BackForwardCacheRestore' && p.frame.url === entry.url);
      await sample(r, c, 'network', false);
    }
  }
} finally {
  raw.close();
  client.close();
}
