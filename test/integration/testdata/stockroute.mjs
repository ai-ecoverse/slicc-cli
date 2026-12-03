import assert from 'node:assert/strict';
import {bindStockRoutes, burstWitness, stockLeg, stockPool} from './link/guard-recovery.js';

for (const size of [4, 8, 10]) {
  const pool = stockPool(size, true);
  const used = Array.from({length: pool.parallel}, (_, i) => pool.index('ordinary', i));
  const slots = ['C8.history-lock.stock', 'C8.sealed-attach.puppeteer'].map(id => pool.index(id, 0));
  assert.equal(new Set([...used, ...slots]).size, size);
  for (const i of used) assert.deepEqual(['C8.history-lock.stock', 'C8.sealed-attach.puppeteer'].map(id => pool.index(id, i)), slots);
}
assert.equal(stockPool(1, false).parallel, 1);
assert.equal(stockPool(1, false).index('C8.sealed-attach.puppeteer', 0), 0);

const guarded = {}, control = {};
const tracked = (client) => new Proxy(client, { get: (base, key) => Reflect.get(base, key) });
const sent = [], closed = [];
const isolated = {close: async () => closed.push('isolated')};
bindStockRoutes(guarded, control, async () => isolated);
const connect = async ({client, targetId}) => { assert.equal(targetId, 'T'); sent.push(client); return {close: async () => closed.push('stock')}; };
const args = (client, leg) => ({client, leg, targetId: 'T'});
const c = tracked(control), g = tracked(guarded);
await (await stockLeg(args(c, 'control'), connect)).close();
await (await stockLeg(args(g, 'guarded'), connect)).close();
assert.deepEqual(sent, [isolated, g]);
assert.deepEqual(closed, ['stock', 'isolated', 'stock']);
await assert.rejects(stockLeg(args(g, 'control'), connect), /no stock transport/);
await assert.rejects(stockLeg(args(c, 'guarded'), connect), /no stock transport/);
await assert.rejects(stockLeg(args(c, 'control'), async () => {throw Error('connect failed');}), /connect failed/);
assert.deepEqual(closed, ['stock', 'isolated', 'stock', 'isolated']);
const b = burstWitness('https://ordinary.test');
b.command('Page.navigate', {url: 'https://ordinary.test/blank?burst=token'}, 'S');
b.event({sessionId:'wrong', method:'Page.frameNavigated'});
b.event({sessionId:'S', method:'Log.entryAdded', params:{entry:{text:'old'}}});
b.event({sessionId:'S', method:'DOM.documentUpdated'});
assert.equal(b.report().navigated, true);
assert.ok(b.report().missing.includes('Page.frameNavigated') && b.report().missing.includes('Log.entryAdded') && !b.report().missing.includes('DOM.documentUpdated'));
assert.ok(!JSON.stringify(b.report()).includes('token'));
