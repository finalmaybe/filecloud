import assert from 'node:assert/strict';
import test from 'node:test';
import {searchPages} from './assets/file-search.js';

test('sparse searches yield to the caller and resume at the same snapshot and offset', async () => {
  const calls = [];
  const next = searchPages(async (commit, dir, offset) => {
    calls.push([commit, dir, offset]);
    const Name = offset === 4 ? '合同.TxT' : `资料-${offset}`;
    return {CommitId: 'first', Entries: [{Name, Type: 'File'}], NextOffset: offset === 4 ? 0 : offset + 1};
  }, '同.txt', 2);
  const active = () => true;
  for (const count of [2, 4]) {
    assert.deepEqual(await next(active), {commit: 'first', hits: [], more: true});
    assert.equal(calls.length, count);
  }
  const last = await next(active);
  assert.deepEqual(last.hits.map(e => e.Path), ['合同.TxT']);
  assert.equal(last.more, false);
  assert.deepEqual(calls, [0, 1, 2, 3, 4].map(i => [i ? 'first' : '', '.', i]));
});

test('folder and date filters still search inside non-matching directories', async () => {
  const read = async (_, dir) => ({CommitId: 'published', Entries: dir === '.'
    ? [{Name: 'old', Type: 'Directory', ModifiedAt: '2024-01-01T00:00:00Z'}]
    : [{Name: 'report', Type: 'Directory', ModifiedAt: '2025-06-01T00:00:00Z'},
       {Name: 'report.pdf', Type: 'File', ModifiedAt: '2024-01-01T00:00:00Z'},
       {Name: 'report2.pdf', Type: 'File', ModifiedAt: '2025-06-02T00:00:00Z'}], NextOffset: 0});
  for (const [kind, path] of [['directory', 'old/report'], ['pdf', 'old/report2.pdf']]) {
    const next = searchPages(read, 'report', 2, kind, '2025-06-01T00:00:00Z');
    assert.deepEqual((await next(() => true)).hits.map(e => e.Path), [path]);
  }
});

test('an unpublished library has no matches or continuation', async () => {
  const next = searchPages(async () => ({CommitId: null, Entries: [], NextOffset: 0}), '合同', 8);
  assert.deepEqual(await next(() => true), {commit: null, hits: [], more: false});
});
