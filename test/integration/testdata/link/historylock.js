const settled = new Set(['pass', 'skip', 'not-run']);
const word = (v) => (typeof v === 'string' && /^[A-Za-z0-9.:_-]{1,96}$/.test(v) ? v : undefined);
const ids = (v) => (typeof v === 'string' && /^[A-Za-z0-9._-]{1,64}$/.test(v) ? v : undefined);

function copy(f) {
  if (!f || typeof f !== 'object') return { cause: 'unreadable' };
  const out = {};
  for (const k of ['cause', 'kind', 'method', 'when', 'outcome']) if (word(f[k])) out[k] = f[k];
  for (const k of ['sessionId', 'frameId', 'loaderId', 'attachedSessionId']) if (ids(f[k])) out[k] = f[k];
  for (const k of ['index', 'code']) if (Number.isInteger(f[k])) out[k] = f[k];
  if (f.order === 'observer' || f.order === 'client') out.order = f.order;
  if (typeof f.returnedRestoredUrl === 'boolean') out.returnedRestoredUrl = f.returnedRestoredUrl;
  if (Array.isArray(f.nonNeutralFields)) out.nonNeutralFields = f.nonNeutralFields.filter((k) => k === 'url' || k === 'title');
  if (f.observedRoot && typeof f.observedRoot === 'object') {
    const root = {};
    for (const k of ['frameId', 'loaderId']) if (ids(f.observedRoot[k])) root[k] = f.observedRoot[k];
    out.observedRoot = root;
  }
  return out;
}

export function attachHistoryFailures(row) {
  if (!String(row.id).startsWith('C8.history-lock.') || ['control', 'guarded', 'live'].every((leg) => settled.has(row[leg]))) return row;
  const legs = {};
  for (const leg of ['control', 'guarded']) {
    const failures = row.evidence?.[leg]?.history?.failures;
    if (Array.isArray(failures)) legs[leg] = failures.slice(0, 32).map(copy);
  }
  if (!Object.keys(legs).length) return row;
  row.diagnostics = { ...(row.diagnostics && typeof row.diagnostics === 'object' ? row.diagnostics : {}), historyFailures: legs };
  return row;
}
