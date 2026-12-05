const routeKey = Symbol('stock route');

export function stockPool(size, dedicated) {
  const shared = dedicated && size >= 3 ? size - 2 : size;
  return {
    parallel: shared,
    index(id, slot) {
      if (shared !== size) {
        if (id === 'C8.history-lock.stock') return shared;
        if (id === 'C8.sealed-attach.puppeteer') return shared + 1;
      }
      return slot % shared;
    },
  };
}

export function guardBrowserRoutes(browsers, dedicated) {
  const pool = stockPool(browsers.length, dedicated);
  const selected = ({ slot, vector }) => browsers[pool.index(vector.id, slot)];
  return {
    parallel: pool.parallel,
    selected,
    browserInstance(route) {
      const token = selected(route)?.instance;
      if (typeof token !== 'string' || !token.length) throw new Error('missing fixture browser generation');
      return token;
    },
  };
}

export function bindStockRoutes(guarded, control, open, trace) {
  guarded[routeKey] = { leg: 'guarded', trace };
  control[routeKey] = { leg: 'control', open };
}

export async function stockLeg({ client, targetId, leg }, connect) {
  const route = client[routeKey];
  if (!route || route.leg !== leg) throw new Error('no stock transport for this leg');
  if (leg === 'guarded') { route.trace?.begin(targetId); return connect({ client, targetId }); }
  const isolated = await route.open();
  try {
    const stock = await connect({ client: isolated, targetId });
    return { ...stock, close: async () => { try { await stock.close(); } finally { await isolated.close(); } } };
  } catch (error) { await isolated.close(); throw error; }
}

const witnesses = ['Page.frameNavigated', 'Network.requestWillBeSent', 'Runtime.executionContextCreated', 'DOM.documentUpdated', 'CSS.styleSheetAdded', 'Log.entryAdded', 'Audits.issueAdded'];

export function burstWitness(ordinary) {
  let session, marker;
  const seen = new Set();
  return {
    command(method, params, sid) {
      if (method !== 'Page.navigate' || !sid || !params?.url?.startsWith(ordinary + '/blank?burst=')) return;
      session = sid;
      marker = 'recover-' + new URL(params.url).searchParams.get('burst');
      seen.clear();
    },
    event({ method, params, sessionId }) {
      if (!session || session !== sessionId || !witnesses.includes(method)) return;
      if (method === 'Log.entryAdded' && !params?.entry?.text?.includes(marker)) return;
      if (method === 'Audits.issueAdded' && !(params?.issue?.code === 'ContentSecurityPolicyIssue' && JSON.stringify(params.issue.details ?? {}).includes(marker))) return;
      seen.add(method);
    },
    report: () => ({ navigated: Boolean(session), missing: witnesses.filter((m) => !seen.has(m)) }),
  };
}
