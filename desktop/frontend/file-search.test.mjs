import assert from "node:assert/strict";
import test from "node:test";
import { searchPages } from "./dist/file-search.js";

const file = Name => ({ Name, Type: "File" });
const dir = Name => ({ Name, Type: "Directory" });
const active = () => true;

test("search walks every directory page at the initial Head and matches only basenames", async () => {
  const pages = new Map([
    [".:0", [[dir("合同.T归档"), dir("A")], 2]],
    [".:2", [[dir("B")], 0]],
    ["合同.T归档:0", [[file("readme.txt")], 0]],
    ["A:0", [[dir("客户")], 0]],
    ["A/客户:0", [[file("合同.Txt")], 0]],
    ["B:0", [[dir("客户")], 0]],
    ["B/客户:0", [[file("notes.txt")], 1]],
    ["B/客户:1", [[file("合同.Txt")], 0]],
  ]);
  let first = true;
  const next = searchPages(async (head, path, offset) => {
    assert.equal(head, first ? "" : "published");
    first = false;
    const key = `${path}:${offset}`, [Entries, NextOffset] = pages.get(key);
    pages.delete(key);
    return { CommitId: "published", Entries, NextOffset };
  }, "合同.t");
  const paths = [];
  let page;
  do {
    page = await next(active);
    assert.equal(page.commit, "published");
    assert.equal(page.more, pages.size > 0);
    paths.push(...page.hits.map(e => e.Path));
  } while (page.more);
  assert.equal(pages.size, 0);
  assert.deepEqual(paths.sort(), ["A/客户/合同.Txt", "B/客户/合同.Txt"]);
});

test("a failed continuation is retryable and never reports a complete list", async () => {
  let fail = true;
  const next = searchPages(async (_head, _dir, offset) => {
    if (!offset) return { CommitId: "head", Entries: [file("合同.txt")], NextOffset: 1 };
    if (fail) throw Error("offline");
    return { CommitId: "head", Entries: [file("合同2.txt")], NextOffset: 0 };
  }, "合同");
  assert.equal((await next(active)).more, true);
  await assert.rejects(next(active), /offline/);
  fail = false;
  const last = await next(active);
  assert.deepEqual(last.hits.map(e => e.Path), ["合同2.txt"]);
  assert.equal(last.more, false);
});

test("clearing a search while reading abandons the old result and its continuation", async () => {
  let current = true, calls = 0;
  const next = searchPages(async () => {
    calls++;
    current = false;
    return { CommitId: "head", Entries: [dir("child"), file("合同.txt")], NextOffset: 2 };
  }, "合同");
  assert.equal(await next(() => current), undefined);
  assert.equal(calls, 1);
});

test("search does not mix versions if a continuation changes Head", async () => {
  const next = searchPages(async (head) => ({
    CommitId: head ? "different" : "first", Entries: [file("x")], NextOffset: head ? 0 : 1,
  }), "合同");
  await assert.rejects(next(active), /版本不一致/);
});
