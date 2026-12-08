import type { Directory, FileEntry } from "./bindings/github.com/mingming-cn/filecloud/desktop/models.js";

type SearchHit = FileEntry & { Path: string };
type ReadDirectory = (commit: string, dir: string, offset: number) => Promise<Directory>;

// Only directory pages are read. All paths and continuations belong to the Head
// returned by the first root page, even if another device publishes mid-search.
export function searchPages(read: ReadDirectory, query: string) {
  const term = query.toLowerCase(), pending: string[] = [];
  let dir: string | undefined = ".", offset = 0, commit = "";
  return async (active: () => boolean) => {
    while (dir !== undefined && active()) {
      const page = await read(commit, dir, offset);
      if (!active()) return;
      if (commit && page.CommitId !== commit)
        throw new Error("云端版本不一致，请重新搜索。");
      if ((!page.CommitId && (page.Entries?.length || page.NextOffset)) || (page.NextOffset && page.NextOffset <= offset))
        throw new Error("无法读取完整的云端目录，请重新搜索。");
      commit = page.CommitId;
      const hits: SearchHit[] = [];
      for (const e of page.Entries || []) {
        const path = dir === "." ? e.Name : `${dir}/${e.Name}`;
        if (e.Type === "Directory") pending.push(path);
        else if (e.Type === "File" && e.Name.toLowerCase().includes(term))
          hits.push({ ...e, Path: path });
      }
      offset = page.NextOffset;
      if (!offset) dir = pending.pop();
      if (hits.length || dir === undefined)
        return { commit, hits, more: dir !== undefined };
    }
  };
}
