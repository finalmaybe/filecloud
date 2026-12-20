import type { Directory, FileEntry } from "./bindings/github.com/mingming-cn/filecloud/desktop/models.js";

type ReadDirectory = (commit: string, dir: string, offset: number) => Promise<Directory>;
export function searchPages(read: ReadDirectory, query: string, pageBudget?: number, kind?: string, since?: string): (active: () => boolean) => Promise<{
  commit: string;
  hits: (FileEntry & { Path: string })[];
  more: boolean;
} | undefined>;
