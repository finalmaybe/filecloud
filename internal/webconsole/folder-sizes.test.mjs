import assert from 'node:assert/strict';
import test from 'node:test';
import {setImmediate} from 'node:timers/promises';
import {visibleFolderSizes} from './assets/folder-sizes.js';

test('only visible folders run and a discarded row cannot fill the next page', async t => {
  let visibility;
  globalThis.IntersectionObserver = class {
    constructor(callback) { visibility = (...targets) => callback(targets.map(target => ({target, isIntersecting: true}))); }
    observe() {} unobserve() {} disconnect() {} takeRecords() {}
  };
  t.after(() => delete globalThis.IntersectionObserver);
  const sizes = visibleFolderSizes(), events = [];
  const pending = Promise.withResolvers();
  function watch(name, result) {
    const row = {isConnected: true};
    sizes.watch(row, () => { events.push(`read ${name}`); return result(); }, size => events.push([name, size]));
    return row;
  }
  const old = watch('old', () => pending.promise), queued = watch('queued', () => '1');
  watch('offscreen', () => '2');
  visibility(old, queued);
  assert.deepEqual(events, ['read old']);
  sizes.reset();
  old.isConnected = queued.isConnected = false;
  const empty = watch('new', () => '0'), broken = watch('broken', () => { throw Error('offline'); });
  visibility(empty, broken);
  pending.resolve('19');
  await setImmediate();
  assert.deepEqual(events, ['read old', 'read new', ['new', '0'], 'read broken', ['broken', undefined]]);
});
