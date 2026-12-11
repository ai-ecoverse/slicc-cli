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
