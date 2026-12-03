const slotId = value => typeof value === 'string' && /^[0-9a-f]{32}$/i.test(value) ? value : '';
const methods = new Set(['Target.createTarget', 'Target.attachToTarget', 'Target.detachFromTarget', 'Target.setAutoAttach', 'Target.setDiscoverTargets', 'Page.navigate', 'Page.getFrameTree', 'Runtime.runIfWaitingForDebugger']);
const events = new Set(['Target.targetCreated', 'Target.targetInfoChanged', 'Target.attachedToTarget', 'Target.detachedFromTarget', 'Page.frameStartedNavigating', 'Page.frameNavigated', 'Page.frameStoppedLoading']);

export function stockTrace() {
  const entries = [];
  let call = 0, target = '', dropped = 0;
  const add = (phase, method, sid, tid, child, extra = {}) => {
    if (entries.length >= 512) { dropped++; return; }
    entries.push({seq: entries.length + 1, at: Date.now(), phase, method, sid: slotId(sid), target: slotId(tid), child: slotId(child), ...extra});
  };
  return {
    begin(id) { target = slotId(id); add('stock', 'connect', '', target); },
    event({method, params: p = {}, sessionId}) {
      if (!events.has(method)) return;
      const f = p.frame, i = p.targetInfo;
      const kind = i?.type === 'tab' || i?.type === 'page' ? i.type : '';
      add('client-event', method, sessionId, i?.targetId ?? p.targetId ?? f?.id ?? p.frameId, p.sessionId, {kind, errorDocument: f?.url === 'chrome-error://chromewebdata/'});
    },
    wrap(client) {
      const send = client.send.bind(client);
      client.send = (method, params, sid) => {
        if (!methods.has(method)) return send(method, params, sid);
        const id = ++call;
        add('client-call', method, sid, params?.targetId, params?.sessionId, {id, ...(method === 'Target.setAutoAttach' ? {auto: params?.autoAttach === true} : {})});
        return send(method, params, sid).then(result => {
          add('client-reply', method, sid, result?.targetId ?? params?.targetId, result?.sessionId, {id, ok:true});
          return result;
        }, error => { add('client-reply', method, sid, params?.targetId, '', {id, ok:false}); throw error; });
      };
    },
    report: () => ({target, entries, dropped}),
  };
}
