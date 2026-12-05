import assert from 'node:assert/strict';
import test from 'node:test';
import {TrashSelection} from './assets/trash-selection.js';

test('ranges use visible order and keep their anchor, additive clicks toggle individual items', () => {
  const s = new TrashSelection();
  s.show(['9', '7', '12', '1', '6']);
  s.pick('1', false, false, false);
  s.pick('7', true, false, false);
  assert.deepEqual(s.ids, new Set(['7', '12', '1']));
  s.pick('6', true, false, false);
  assert.deepEqual(s.ids, new Set(['1', '6']));
  s.pick('9', false, true, false);
  s.pick('7', true, true, false);
  assert.deepEqual(s.ids, new Set(['1', '6', '9', '7']));
  s.pick('1', false, true, false);
  assert.deepEqual(s.ids, new Set(['6', '9', '7']));
});

test('filtering removes hidden selections and anchors; select all is scoped to the visible rows', () => {
  const s = new TrashSelection();
  s.show(['a', 'b', 'c']);
  s.pick('a', false, false, true);
  s.pick('c', false, false, true);
  s.show(['a', 'b']);
  assert.deepEqual(s.ids, new Set(['a']));
  s.pick('b', true, false, true);
  assert.deepEqual(s.ids, new Set(['b']));
  s.all(true);
  s.show(['a', 'b', 'c']);
  assert.deepEqual(s.ids, new Set(['a', 'b']));
  s.all(false);
  assert.equal(s.ids.size, 0);
});
