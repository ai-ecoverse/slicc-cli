import { CdpClient } from './cdp.js';

const ARM = [{ urlPattern: '*', resourceType: 'Document', requestStage: 'Request' }];

async function outcome(promise) {
  try {
    return { ok: true, result: await promise };
  } catch (error) {
    return { ok: false, error: error.cdp?.message ?? String(error?.message ?? error) };
  }
}

let open = null;

export async function closeScopedRootBinding() {
  const c = open;
  open = null;
  await c?.close();
  return { closed: Boolean(c) };
}

export async function scopedRootBinding(getLink, opts) {
  await closeScopedRootBinding();
  const c = await CdpClient.open(getLink(), opts.browser);
  open = c;
  c.callTimeout = 15000;
  const steps = {};
  const step = async (name, promise) => (steps[name] = await outcome(promise));
  const called = [];
  c.on((e) => {
    if (e.method === 'Runtime.bindingCalled') called.push({ sessionId: e.sessionId ?? '', name: e.params?.name, payload: e.params?.payload, executionContextId: e.params?.executionContextId });
    if (e.method === 'Fetch.requestPaused' && e.sessionId) void outcome(c.send('Fetch.continueRequest', { requestId: e.params.requestId }, e.sessionId));
  });
  try {
    if (opts.guardian) {
      const guardian = await step('guardianAttach', c.send('Target.attachToTarget', { targetId: opts.target, flatten: true }));
      const g = guardian.result?.sessionId;
      await Promise.all([
        step('guardianFetch', c.send('Fetch.enable', { patterns: ARM }, g)),
        step('guardianPage', c.send('Page.enable', {}, g)),
        step('guardianTree', c.send('Page.getFrameTree', {}, g)),
        step('guardianRuntime', c.send('Runtime.enable', {}, g)),
      ]);
      await step('guardianNetwork', c.send('Network.enable', {}, g));
    }
    const attached = await step('attach', c.send('Target.attachToTarget', { targetId: opts.target, flatten: true }));
    const sid = attached.result?.sessionId;
    if (!sid) return { steps, refusal: attached.error };
    await step('page', c.send('Page.enable', {}, sid));
    await step('runtime', c.send('Runtime.enable', {}, sid));
    const created = await outcome(c.waitEvent((e) => e.method === 'Runtime.executionContextCreated' && e.sessionId === sid && e.params.context.auxData?.isDefault === true && e.params.context.auxData.frameId === opts.target));
    if (!created.ok) return { steps, refusal: created.error };
    const ctx = created.result.params.context;
    const name = JSON.stringify(opts.name);
    const probe = (expression) => c.send('Runtime.evaluate', { uniqueContextId: ctx.uniqueId, expression, returnByValue: true, throwOnSideEffect: true, disableBreaks: true, silent: true }, sid);
    await step('absent', probe(`!(${name} in this)`));
    const bound = await step('bind', c.send('Runtime.addBinding', { name: opts.name, executionContextId: ctx.id }, sid));
    await step('present', probe(`typeof this[${name}]`));
    if (bound.ok) {
      await step('call', c.send('Runtime.evaluate', { uniqueContextId: ctx.uniqueId, expression: `this[${name}]("root")`, returnByValue: true }, sid));
      await step('called', c.waitEvent((e) => e.method === 'Runtime.bindingCalled' && e.sessionId === sid && e.params.name === opts.name, 5000).then(() => true));
    }
    return { sessionId: sid, context: { id: ctx.id, origin: ctx.origin, frameId: ctx.auxData.frameId }, bound: bound.ok ? bound.result : null, refusal: bound.ok ? '' : bound.error, steps, called };
  } catch (error) {
    await closeScopedRootBinding();
    throw error;
  }
}
