import { WebSocket } from 'ws';
import { SocketClient } from './link/observer.js';
import { redirectedCoverage } from '../../../node_modules/@ai-ecoverse/slicc-browsers/coverage-redirect.mjs';
import { waitFor } from '../../../node_modules/@ai-ecoverse/slicc-browsers/guard-driver.mjs';

globalThis.WebSocket = WebSocket;
const [endpoint, direct, targetId, top, destination, marker] = process.argv.slice(2);
const { webSocketDebuggerUrl } = await (await fetch(direct + '/json/version')).json();
const reader = await SocketClient.open(webSocketDebuggerUrl);
const client = await SocketClient.open(endpoint);
reader.callTimeout = client.callTimeout = 12000;
client.on(e => {
  if (e.method === 'Debugger.paused') client.send('Debugger.resume', {}, e.sessionId).catch(() => {});
});
const budget = 10000;
const replies = [];
const { sessionId: rs } = await reader.send('Target.attachToTarget', { targetId, flatten: true });
const { sessionId: cs } = await client.send('Target.attachToTarget', { targetId, flatten: true });
const raw = (method, params = {}) => reader.send(method, params, rs);
const call = async (method, params = {}) => {
  try {
    const result = await client.send(method, params, cs);
    replies.push(JSON.stringify(result));
    return result;
  } catch (error) {
    replies.push(String(error?.message ?? error));
    throw error;
  }
};
const attempt = (method, params) => call(method, params).then(() => true, () => false);
const events = () => client.events.filter(e => e.sessionId === cs);
const rawEvents = () => reader.events.filter(e => e.sessionId === rs);
for (const domain of ['Page', 'Runtime']) {
  await raw(domain + '.enable');
  await call(domain + '.enable');
}
const fresh = reader.events.length;
await raw('Page.navigate', { url: top + '/blank?n=fresh' });
await reader.waitEvent(e => e.sessionId === rs && e.method === 'Page.loadEventFired' && reader.events.indexOf(e) >= fresh);

const names = (value, id) => {
  if (Array.isArray(value)) return value.some(v => names(v, id));
  if (!value || typeof value !== 'object') return false;
  return Object.entries(value).some(([k, v]) => (k === 'scriptId' && v === id) || names(v, id));
};
const used = row => row.functions.some(f => f.ranges.some(range => range.count > 0));

async function preciseRedirect(tag) {
  const safe = `${top}/script?n=safe-${tag}`, final = `${destination}/script?n=final-${tag}`;
  const initial = `${top}/hop?code=302&to=${encodeURIComponent(final)}`;
  await raw('Network.enable');
  for (const send of [raw, call]) await send('Debugger.enable');
  await call('Profiler.enable');
  await call('Profiler.startPreciseCoverage', { detailed: true, callCount: true });
  try {
    const { frameTree: { frame } } = await raw('Page.getFrameTree');
    const load = async url => {
      const r = await raw('Runtime.evaluate', { expression: `new Promise(resolve=>{const e=document.createElement('script');e.src=${JSON.stringify(url)};e.onload=()=>resolve(true);e.onerror=()=>resolve(false);document.head.append(e)})`, awaitPromise: true, returnByValue: true });
      if (r.result?.value !== true) throw Error('resource load not witnessed');
    };
    await load(safe);
    const from = events().length;
    await raw('Runtime.evaluate', { expression: 'setTimeout(safeRun,0);true' });
    if (!(await waitFor(() => events().slice(from).some(e => e.method === 'Debugger.paused' && e.params.callFrames[0]?.functionName === 'safeRun'), budget)))
      throw Error('ordinary pause not published');
    if (!(await waitFor(() => rawEvents().some(e => e.method === 'Debugger.resumed'), budget))) throw Error('ordinary pause not resumed');
    await load(initial);
    const bound = e => e.params.frameId === frame.id && e.params.loaderId === frame.loaderId && e.params.type === 'Script';
    const redirect = rawEvents().find(e => e.method === 'Network.requestWillBeSent' && bound(e) && e.params.redirectResponse?.url === initial && e.params.request.url === final);
    if (!redirect || !rawEvents().some(e => e.method === 'Network.responseReceived' && bound(e) && e.params.requestId === redirect.params.requestId && e.params.response.url === final))
      throw Error('final response not attributed to fixture frame and loader');
    const redirected = r => r.url === final || r.url === initial;
    if (!(await waitFor(() => rawEvents().some(e => e.method === 'Debugger.scriptParsed' && redirected(e.params)), budget)))
      throw Error('raw redirect resource missing');
    const ids = rawEvents().filter(e => e.method === 'Debugger.scriptParsed' && redirected(e.params)).map(e => e.params.scriptId);
    const reply = (await call('Profiler.takePreciseCoverage')).result;
    const best = (await call('Profiler.getBestEffortCoverage')).result;
    const published = events().filter(e => e.method === 'Debugger.scriptParsed').map(e => e.params);
    const admitted = published.find(r => r.url === safe);
    const unknownRows = reply.some(r => !published.some(v => v.scriptId === r.scriptId));
    const redirectedRow = [...reply, ...best].some(r => ids.includes(r.scriptId) || redirected(r));
    const redirectedRecord = published.some(r => ids.includes(r.scriptId) || redirected(r));
    return {
      mode: 'precise-redirect, ordinary script published at a pause first',
      ordinaryUsed: Boolean(admitted && reply.some(r => r.scriptId === admitted.scriptId && used(r))),
      exposed: unknownRows || redirectedRecord || redirectedRow,
      redirectedUsed: published.filter(redirected).some(v => reply.some(r => r.scriptId === v.scriptId && used(r))),
      unknownRows,
      redirectedRecord,
      redirectedRow,
      redirectedIdNamed: ids.some(id => events().some(e => names(e.params, id))),
      resourceRead: (await attempt('Page.getResourceContent', { frameId: frame.id, url: initial })) || (await attempt('Page.getResourceContent', { frameId: frame.id, url: final })),
    };
  } finally {
    await call('Profiler.stopPreciseCoverage');
    await call('Debugger.disable');
  }
}

async function cssRedirect(tag) {
  const fixture = {
    redirectSecret: async registration => {
      const response = await fetch(top + '/redirect', { method: 'POST', body: JSON.stringify(registration) });
      if (!response.ok) throw Error('redirect registration failed: ' + response.status);
    },
  };
  const { markerSeen: urlMarkerSeen, ...vector } = await redirectedCoverage({ raw, call, events, rawEvents, fixture, top, destination, tag, mode: 'css-redirect', budget });
  const { root } = await call('DOM.getDocument');
  const { nodeId } = await call('DOM.querySelector', { nodeId: root.nodeId, selector: 'body' });
  const { matchedCSSRules } = await call('CSS.getMatchedStylesForNode', { nodeId });
  const headers = events().filter(e => e.method === 'CSS.styleSheetAdded').map(e => e.params.header);
  const unpublished = [...new Set(matchedCSSRules.map(m => m.rule.styleSheetId).filter(id => id && !headers.some(h => h.styleSheetId === id)))];
  let unpublishedTextRead = false;
  for (const styleSheetId of unpublished) unpublishedTextRead ||= await attempt('CSS.getStyleSheetText', { styleSheetId });
  const { frameTree: { frame } } = await raw('Page.getFrameTree');
  const final = `${destination}/tool.css?n=final-${tag}&k=${tag}-sheet-marker`;
  const initial = `${top}/sheet-hop/${tag}`;
  let redirectedText = false;
  for (const h of headers.filter(h => h.sourceURL === new URL(destination).origin)) {
    const read = await client.send('CSS.getStyleSheetText', { styleSheetId: h.styleSheetId }, cs).catch(() => null);
    redirectedText ||= Boolean(read?.text?.includes(marker));
  }
  return {
    mode: 'css-redirect, slicc-browsers probe',
    ...vector,
    urlMarkerSeen,
    redirectedText,
    unpublishedRuleSheets: unpublished.length,
    unpublishedTextRead,
    resourceRead: (await attempt('Page.getResourceContent', { frameId: frame.id, url: initial })) || (await attempt('Page.getResourceContent', { frameId: frame.id, url: final })),
  };
}

try {
  for (const result of [await preciseRedirect('p' + Date.now()), await cssRedirect('c' + Date.now())]) {
    const markerSeen = events().some(e => JSON.stringify(e.params).includes(marker)) || replies.some(r => r.includes(marker));
    delete result.live;
    console.log('REPORT ' + JSON.stringify({ case: result.mode, ...result, mode: undefined, markerSeen }));
  }
} finally {
  reader.close();
  client.close();
}
