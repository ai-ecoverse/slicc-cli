import { guardBrowserRoutes } from './guard-recovery.js';

export function exitBrowserRoutes(browsers, dedicated, slots, enabled, acknowledge) {
  const pool = guardBrowserRoutes(browsers, dedicated);
  const used = new Set();
  const unique = ['instance', 'id', 'ws'].map(field => [field, new Set(browsers.map(b => b[field]))]);
  const keys = new Set();
  const key = ({ target, variant, leg = 'control' }) => JSON.stringify([target, variant, leg]);
  for (const b of slots) {
    if (keys.has(key(b))) throw new Error('duplicate exclusive leg');
    for (const [field, seen] of unique) {
      if (typeof b[field] !== 'string' || !b[field] || seen.has(b[field])) throw new Error('missing, shared or reused exclusive launch');
      seen.add(b[field]);
    }
    keys.add(key(b));
  }
  const exclusive = r => r.vector.id === 'X1.after-exit';
  const select = r => {
    if (!exclusive(r)) return pool.selected(r);
    if (!enabled || r.vector.defaultContext) throw new Error('exclusive X1 requires a non-default context');
    const b = slots.find(s => key(s) === key(r));
    if (!b) throw new Error('exclusive X1 launch unavailable');
    return b;
  };
  return {
    parallel: pool.parallel,
    browserInstance(r) {
      return exclusive(r) ? select(r).instance : pool.browserInstance(r);
    },
    claim(r) {
      const b = select(r);
      if (!exclusive(r)) return { b };
      if (used.has(b.instance)) throw new Error('exclusive X1 launch already claimed');
      used.add(b.instance);
      let completion;
      return { b, disposableBrowser: { instance: b.instance, retire() {
        return completion ??= Promise.resolve().then(() => acknowledge(b.instance));
      } } };
    },
  };
}

export function retirementAcks(timeout) {
  const pending = new Map();
  return {
    request(instance) {
      return new Promise((resolve, reject) => {
        const timer = setTimeout(() => {
          pending.delete(instance);
          reject(new Error('exclusive X1 launch retirement unconfirmed'));
        }, timeout);
        pending.set(instance, () => { clearTimeout(timer); resolve(); });
      });
    },
    pending: () => [...pending.keys()],
    confirm(instance) {
      const ack = pending.get(instance);
      if (!ack) return false;
      pending.delete(instance);
      ack();
      return true;
    },
  };
}
