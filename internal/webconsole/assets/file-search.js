import {fileIcon} from './file-icon.js';

// Only directory pages are read. All paths and continuations belong to the Head
// returned by the first root page, even if another device publishes mid-search.
export function searchPages(read, query, pageBudget = Infinity, kind = 'file', since = '') {
  const term = query.toLowerCase(), pending = [];
  let dir = ".", offset = 0, commit = "";
  return async active => {
    for (let pages = 1; dir !== undefined && active(); pages++) {
      const page = await read(commit, dir, offset);
      if (!active()) return;
      if (commit && page.CommitId !== commit)
        throw new Error("云端版本不一致，请重新搜索。");
      if ((!page.CommitId && (page.Entries?.length || page.NextOffset)) || (page.NextOffset && page.NextOffset <= offset))
        throw new Error("无法读取完整的云端目录，请重新搜索。");
      commit = page.CommitId;
      const hits = [];
      for (const e of page.Entries || []) {
        const path = dir === "." ? e.Name : `${dir}/${e.Name}`;
        if (e.Type === "Directory") pending.push(path);
        if (!e.Name.toLowerCase().includes(term) || (since && e.ModifiedAt < since)) continue;
        if (kind !== 'all' && kind !== e.Type.toLowerCase() &&
            !(e.Type === 'File' && kind === fileIcon(e.Name))) continue;
        hits.push({ ...e, Path: path });
      }
      offset = page.NextOffset;
      if (!offset) dir = pending.pop();
      if (hits.length || dir === undefined || pages === pageBudget)
        return { commit, hits, more: dir !== undefined };
    }
  };
}
