import { chromium } from 'playwright-core';
import puppeteer from 'puppeteer-core';
import { WebSocket, WebSocketServer } from 'ws';

const [upstream, direct] = process.argv.slice(2);
const STEP = 60000;
const LIMIT = 64 * 1024 * 1024;
const PROBE = 1 << 29;

function rpc(url) {
  const ws = new WebSocket(url, { maxPayload: LIMIT, perMessageDeflate: false });
  const waiting = new Map();
  const events = [];
  let next = 0;
  const opened = new Promise((resolve, reject) => {
    ws.once('open', resolve);
    ws.once('error', reject);
  });
  ws.on('message', (data) => {
    const message = JSON.parse(data.toString());
    if (message.id === undefined) {
      events.push(message);
      return;
    }
    const done = waiting.get(message.id);
    if (!done) return;
    waiting.delete(message.id);
    done(message);
  });
  const call = async (method, params, sessionId) => {
    await opened;
    return new Promise((resolve) => {
      const id = ++next;
      const timer = setTimeout(() => {
        waiting.delete(id);
        resolve({ error: { message: `${method} timed out` } });
      }, STEP);
      waiting.set(id, (message) => {
        clearTimeout(timer);
        resolve(message);
      });
      const message = { id, method };
      if (params) message.params = params;
      if (sessionId) message.sessionId = sessionId;
      ws.send(JSON.stringify(message));
    });
  };
  return { call, events, close: () => ws.close() };
}

function ok(answer, what) {
  if (answer.error || !answer.result) throw new Error(`${what} failed: ${JSON.stringify(answer)}`);
  return answer.result;
}

function refused(answer, what) {
  if (!String(answer.error?.message ?? '').startsWith('slicc: refused: ')) throw new Error(`${what} was not refused: ${JSON.stringify(answer)}`);
}

function selfOf(answer, what) {
  const info = ok(answer, what).targetInfo;
  if (info?.type !== 'browser' || !info.targetId) throw new Error(`${what} named no browser target: ${JSON.stringify(answer)}`);
  return info.targetId;
}

const transcripts = [];
const roots = [];

function linkProxy() {
  const wss = new WebSocketServer({ host: '127.0.0.1', port: 0, maxPayload: LIMIT, perMessageDeflate: false });
  wss.on('connection', (client) => {
    const ws = new WebSocket(upstream, { maxPayload: LIMIT, perMessageDeflate: false });
    const transcript = [];
    transcripts.push(transcript);
    let found;
    roots.push(new Promise((resolve) => { found = resolve; }));
    const queue = [JSON.stringify({ id: PROBE, method: 'Target.getTargetInfo' })];
    ws.on('open', () => {
      for (const text of queue.splice(0)) ws.send(text);
    });
    ws.on('message', (data) => {
      const text = data.toString();
      const message = JSON.parse(text);
      if (message.id === PROBE && !message.sessionId) {
        found(message);
        return;
      }
      transcript.push(text);
      if (client.readyState === WebSocket.OPEN) client.send(text);
    });
    ws.on('close', () => client.close(1011));
    ws.on('error', () => client.terminate());
    client.on('message', (data) => {
      if (ws.readyState === WebSocket.OPEN) ws.send(data.toString());
      else queue.push(data.toString());
    });
    client.on('close', () => ws.close());
  });
  return new Promise((resolve) => wss.on('listening', () => resolve({ wss, url: `ws://127.0.0.1:${wss.address().port}/devtools/browser/stock` })));
}

async function backendBrowsers() {
  const version = await (await fetch(`${direct}/json/version`)).json();
  const observer = rpc(version.webSocketDebuggerUrl);
  try {
    ok(await observer.call('Target.setDiscoverTargets', { discover: true, filter: [{}] }), 'unguarded discovery');
    return new Set(observer.events.filter((e) => e.method === 'Target.targetCreated' && e.params.targetInfo.type === 'browser').map((e) => e.params.targetInfo.targetId));
  } finally {
    observer.close();
  }
}

function browserRecords(text) {
  const message = JSON.parse(text);
  const infos = [message.params?.targetInfo, message.result?.targetInfo, ...(message.result?.targetInfos ?? [])];
  return infos.filter((info) => info?.type === 'browser').map((info) => info.targetId);
}

const peer = rpc(upstream);
const peerRoot = selfOf(await peer.call('Target.getTargetInfo'), 'the peer stream\'s own target');
const { wss, url } = await linkProxy();
const browser = await puppeteer.connect({ browserWSEndpoint: url, protocolTimeout: STEP });
let lines;
try {
  const root = selfOf(await roots[0], 'the Puppeteer stream\'s own target');
  const backend = await backendBrowsers();
  if (!backend.has(root) || !backend.has(peerRoot) || root === peerRoot || backend.size < 3) throw new Error(`backend browser targets ${JSON.stringify([...backend])} lack root ${root} or peer ${peerRoot}`);
  const shown = browser.targets().filter((t) => t.type() === 'browser');
  const target = browser.target();
  if (shown.length !== 1 || target !== shown[0] || target._targetId !== root) throw new Error(`browser.target() is ${target._targetId}, browser targets ${JSON.stringify(shown.map((t) => t._targetId))}, root ${root}`);
  const session = await target.createCDPSession();
  const version = await session.send('Browser.getVersion');
  if (!version.product) throw new Error(`Browser.getVersion on the browser target session gave ${JSON.stringify(version)}`);
  const own = await session.send('Target.getTargetInfo');
  if (own.targetInfo?.targetId !== root || own.targetInfo?.type !== 'browser') throw new Error(`the browser target session is on ${JSON.stringify(own.targetInfo)}, not ${root}`);
  await session.detach();
  if (!session.detached) throw new Error('the browser target session did not detach');
  const text = transcripts[0].join('\n');
  const leaked = [...backend].filter((id) => id !== root && text.includes(id));
  const records = transcripts[0].flatMap(browserRecords).filter((id) => id !== root);
  if (leaked.length || records.length) throw new Error(`other browser targets reached Puppeteer: ${JSON.stringify({ leaked, records })}`);
  refused(await peer.call('Target.attachToTarget', { targetId: root, flatten: true }), 'another stream\'s named attach to this root');
  refused(await peer.call('Target.getTargetInfo', { targetId: root }), 'another stream\'s lookup of this root');
  const peerSession = ok(await peer.call('Target.attachToTarget', { targetId: peerRoot, flatten: true }), 'the peer\'s named attach to its own root').sessionId;
  ok(await peer.call('Browser.getVersion', undefined, peerSession), 'Browser.getVersion on the peer\'s root session');
  ok(await peer.call('Target.detachFromTarget', { sessionId: peerSession }), 'the peer\'s detach');
  lines = `STOCKBROWSERTARGET puppeteer root=${root} backend=${backend.size} product=${version.product}`;
} finally {
  await browser.disconnect();
}
const pw = await chromium.connectOverCDP(url, { timeout: STEP });
try {
  const own = selfOf(await roots[1], 'the Playwright stream\'s own target');
  const cdp = await pw.newBrowserCDPSession();
  const version = await cdp.send('Browser.getVersion');
  if (!version.product) throw new Error(`Playwright browser session gave ${JSON.stringify(version)}`);
  const after = await backendBrowsers();
  await cdp.detach();
  const text = transcripts[1].join('\n');
  const leaked = [...after].filter((id) => id !== own && text.includes(id));
  const records = transcripts[1].flatMap(browserRecords).filter((id) => id !== own);
  if (leaked.length || records.length) throw new Error(`other browser targets reached Playwright: ${JSON.stringify({ leaked, records })}`);
} finally {
  await pw.close();
}
peer.close();
wss.close();
console.log(lines);
console.log('stock browser target ok');
process.exit(0);
