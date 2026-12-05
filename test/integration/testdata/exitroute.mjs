import assert from 'node:assert/strict';
import {exitBrowserRoutes, retirementAcks} from './link/guard-exit.js';

const x1 = {id: 'X1.after-exit'};
const browser = instance => ({instance, id: 'route-' + instance, ws: 'gate-' + instance});
const pool = [browser('pool')];
const instances = new Set();
for (const variant of ['prompt', 'lagging']) {
  const ack = retirementAcks(3000);
  const slots = ['seven', 'vault'].flatMap(target => ['control', 'guarded'].map(leg => ({
    ...browser([target, variant, leg].join('-')), target, variant, leg,
  })));
  const routes = exitBrowserRoutes(pool, false, slots, true, ack.request);
  for (const {target, leg} of slots) {
    const route = {slot: 0, target, variant, vector: x1, ...(leg === 'guarded' ? {leg} : {})};
    const id = routes.browserInstance(route);
    const {b, disposableBrowser: handle} = routes.claim(route);
    assert.equal(id, b.instance);
    assert.equal(id, handle.instance);
    assert.ok(!instances.has(id));
    instances.add(id);
    assert.throws(() => routes.claim(route), /already claimed/);
    assert.deepEqual(ack.pending(), []);
    let confirmed = false;
    const retirement = handle.retire();
    retirement.then(() => { confirmed = true; });
    assert.equal(retirement, handle.retire());
    await Promise.resolve();
    assert.deepEqual(ack.pending(), [id]);
    assert.equal(confirmed, false);
    assert.equal(ack.confirm('pool'), false);
    assert.equal(ack.confirm(id), true);
    await retirement;
    assert.equal(confirmed, true);
    assert.equal(ack.confirm(id), false);
  }
  assert.deepEqual(routes.claim({slot: 0, vector: {id: 'C6.clear-cookies'}}), {b: pool[0]});
  for (const field of ['instance', 'id', 'ws']) {
    assert.throws(() => exitBrowserRoutes(pool, false, [{...slots[0], [field]: pool[0][field]}], true, ack.request), /shared/);
  }
  const missing = {slot: 0, vector: x1, target: 'seven', variant};
  assert.throws(() => exitBrowserRoutes(pool, false, [], true, ack.request).claim(missing), /unavailable/);
  assert.throws(() => exitBrowserRoutes(pool, false, [], false, ack.request).claim(missing), /non-default context/);
}
assert.equal(instances.size, 8);
const timed = retirementAcks(1);
await assert.rejects(timed.request('unacknowledged'), /unconfirmed/);
assert.equal(timed.confirm('unacknowledged'), false);
