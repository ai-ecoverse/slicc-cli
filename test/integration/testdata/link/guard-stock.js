import { CdpClient } from './cdp.js';

export async function historyStock(getLink, {browser, targetId}) {
  const client = await CdpClient.open(getLink(), browser);
  let stock;
  try {
    stock = await connectPuppeteer({client, targetId});
    const session = await stock.page.createCDPSession();
    let refused = false;
    try { await session.send('Runtime.evaluate', {expression: 'document.title'}); } catch (e) { refused = e.message.includes('history may restore'); }
    const enabled = await session.send('DOM.enable');
    const clean = await stock.clean();
    await session.detach();
    return {refused, clean, enabled: Object.keys(enabled).length === 0};
  } finally { try { await stock?.close(); } finally { await client.close(); } }
}

let loaded;

function loadPuppeteer() {
  loaded ??= new Promise((resolve, reject) => {
    const script = document.createElement('script');
    script.src = '/vendor/puppeteer-core-browser.js';
    script.onload = () => resolve(globalThis.Puppeteer);
    script.onerror = () => reject(new Error('could not load stock Puppeteer'));
    document.head.append(script);
  });
  return loaded;
}

export async function connectPuppeteer({ client, targetId }) {
  const puppeteer = await loadPuppeteer();
  let cursor = client.events.length;
  const start = cursor, steps = [];
  const token = (id) => /^[0-9a-f]{32}$/i.test(id ?? '') ? id : '-';
  const mark = (value) => { if (steps.length < 160) steps.push(value); };
  let closed = false;
  let browser;
  const errors = [];
  const note = (event) => errors.push(event.reason);
  const flush = () => {
    while (!closed && transport.onmessage && cursor < client.events.length) transport.onmessage(JSON.stringify(client.events[cursor++]));
  };
  const transport = {
    send(raw) {
      const { id, sessionId, method, params } = JSON.parse(raw);
      if (method.startsWith('Target.') || method === 'Runtime.runIfWaitingForDebugger') mark('send:'+method+':'+token(sessionId));
      const reply = (packet) => {
        if (method.startsWith('Target.')) mark('reply:'+method+':'+token(sessionId)+':'+(packet.error?'error':'ok'));
        flush();
        if (!closed) transport.onmessage?.(JSON.stringify({ id, sessionId, ...packet }));
      };
      Promise.resolve().then(() => client.send(method, params ?? {}, sessionId)).then(
        (result) => reply({ result }),
        (err) => reply({ error: err.cdp ?? { code: -32000, message: err.message } }),
      ).catch((error) => errors.push(error));
    },
    close() {
      closed = true;
      clearInterval(timer);
    },
  };
  const timer = setInterval(flush, 5);
  addEventListener('unhandledrejection', note);
  const close = async () => {
    try { await browser?.disconnect(); } finally {
      transport.close();
      removeEventListener('unhandledrejection', note);
    }
  };
  try {
    browser = await puppeteer.connect({ transport, targetFilter: (target) => target.type() === 'tab' || target._targetId === targetId });
    const target = await browser.waitForTarget((t) => t._targetId === targetId, { timeout: 15000 });
    const page = await target.page();
    if (!page) throw new Error('stock Puppeteer returned no page');
    return { page, close, clean: async () => { await new Promise((resolve) => setTimeout(resolve, 0)); return errors.length === 0; } };
  } catch (error) {
    const visible = client.events.slice(start).filter((e) => ['Target.targetCreated','Target.targetInfoChanged','Target.attachedToTarget','Target.detachedFromTarget'].includes(e.method)).slice(-160).map((e) => [e.method,token(e.sessionId),token(e.params?.sessionId),token(e.params?.targetInfo?.targetId),e.params?.targetInfo?.type ?? '-',Boolean(e.params?.targetInfo?.url)].join(':'));
    const known = (browser?.targets() ?? []).map((t) => [t.type(),token(t._targetId)].join(':')).slice(-48);
    await close();
    throw new Error(error.message+'; FIXTURE-STOCK '+JSON.stringify({requested:token(targetId),steps,visible,known}));
  }
}
