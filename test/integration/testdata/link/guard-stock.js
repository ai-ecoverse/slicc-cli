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
  let closed = false;
  let browser;
  let stage = 'connect', discovered = false, attached = false;
  const errors = [];
  const note = (event) => errors.push(event.reason);
  const flush = () => {
    while (!closed && transport.onmessage && cursor < client.events.length) {
      const event = client.events[cursor++];
      if (event.params?.targetInfo?.targetId === targetId) {
        discovered ||= event.method === 'Target.targetCreated';
        attached ||= event.method === 'Target.attachedToTarget';
      }
      transport.onmessage(JSON.stringify(event));
    }
  };
  const transport = {
    send(raw) {
      const { id, sessionId, method, params } = JSON.parse(raw);
      const reply = (packet) => {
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
    stage = 'target';
    const target = await browser.waitForTarget((t) => t._targetId === targetId, { timeout: 15000 });
    stage = 'page';
    const page = await target.page();
    if (!page) throw new Error('stock Puppeteer returned no page');
    return { page, close, clean: async () => { await new Promise((resolve) => setTimeout(resolve, 0)); return errors.length === 0; } };
  } catch (error) {
    await close();
    throw new Error(`stock ${stage} (discovered=${discovered}, attached=${attached}): ${error.message}`, {cause: error});
  }
}
