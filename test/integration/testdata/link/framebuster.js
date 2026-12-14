import { CdpClient } from './cdp.js';

async function outcome(promise) {
  try {
    return { ok: true, result: await promise };
  } catch (error) {
    return { ok: false, error: error.cdp?.message ?? String(error?.message ?? error) };
  }
}

const reads = {
  text: "document.getElementById('t')?.textContent ?? ''",
  parent: "(() => { try { return String(parent.document.title) } catch (e) { return 'blocked' } })()",
  top: "(() => { try { return String(top.location.href) } catch (e) { return 'blocked' } })()",
};

export async function measureFramebuster(getLink, opts) {
  const c = await CdpClient.open(getLink(), opts.browser);
  c.callTimeout = 15000;
  try {
    const listed = await outcome(c.send('Target.getTargets'));
    const infos = listed.ok ? listed.result.targetInfos : [];
    const frame = infos.find((t) => t.targetId === opts.frame);
    const row = { listed: !!frame, url: frame?.url ?? '', type: frame?.type ?? '', reads: {} };
    const attach = await outcome(c.send('Target.attachToTarget', { targetId: opts.frame, flatten: true }));
    row.attach = attach.ok ? { ok: true } : { ok: false, error: attach.error };
    if (attach.ok) {
      const session = attach.result.sessionId;
      for (const [name, expression] of Object.entries(reads)) {
        const r = await outcome(c.send('Runtime.evaluate', { expression, returnByValue: true }, session));
        row.reads[name] = r.ok ? r.result?.result?.value ?? null : `error: ${r.error}`;
      }
    }
    const seven = await outcome(c.send('Target.attachToTarget', { targetId: opts.seven, flatten: true }));
    row.seven = seven.ok ? { ok: true } : { ok: false, error: seven.error };
    return row;
  } finally {
    await c.close();
  }
}

export async function watchFramebusterCookies(getLink, opts) {
  const c = await CdpClient.open(getLink(), opts.browser);
  c.callTimeout = 15000;
  try {
    const { sessionId } = await c.send('Target.attachToTarget', { targetId: opts.frame, flatten: true });
    c.on((msg) => {
      if (msg.sessionId === sessionId && msg.method === 'Fetch.requestPaused') {
        c.send('Fetch.continueRequest', { requestId: msg.params.requestId }, sessionId).catch(() => {});
      }
    });
    await c.send('Network.enable', {}, sessionId);
    await outcome(c.send('Audits.enable', {}, sessionId));
    await c.send('Fetch.enable', { patterns: [{ requestStage: 'Request' }, { requestStage: 'Response' }] }, sessionId);
    const run = await outcome(c.send('Runtime.evaluate', { expression: opts.expression, awaitPromise: true, returnByValue: true }, sessionId));
    if (opts.navigate) {
      await outcome(c.send('Runtime.evaluate', { expression: `location.href = ${JSON.stringify(opts.navigate)}` }, sessionId));
      await outcome(c.waitEvent((m) => m.sessionId === sessionId && m.method === 'Network.loadingFinished' && c.events.some((e) => e.method === 'Network.responseReceived' && e.params?.type === 'Document' && e.params?.requestId === m.params?.requestId), 20000));
    }
    await new Promise((resolve) => setTimeout(resolve, 1000));
    const methods = {};
    for (const e of c.events) methods[e.method] = (methods[e.method] ?? 0) + 1;
    return { run: run.ok ? run.result?.result?.value ?? null : `error: ${run.error}`, methods, text: c.messages.join('\n') };
  } finally {
    await c.close();
  }
}
