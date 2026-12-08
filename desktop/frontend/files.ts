import {
  api,
  n,
  box,
  btn,
  icon,
  sub,
  section,
  empty,
  search,
  bytes,
  date,
  dialog,
  tell,
  errorText,
  errorCode,
  pickRow,
  fileType,
  menu,
  canOpenDocument,
  load,
  childPath,
  parentPath,
  type LibraryView,
  type FileEntry,
  nextPage,
} from "./ui.js";
import { previewBody, showPreview, type PreviewItem } from "./preview.js";
import { searchPages } from "./file-search.js";
import { bindFileSort } from "./file-sort.js";
import { visibleFolderSizes } from "./folder-sizes.js";

type ListedEntry = FileEntry & { Path?: string };

const fileHistoryLabel = "历史版本";

export function files(
  l: LibraryView,
  host: HTMLElement,
  side: HTMLElement,
  bar: HTMLElement,
  back: () => void,
) {
  const listPane = host.closest<HTMLElement>(".pane")!,
    detail = listPane.closest(".detail-host")!;
  const folderSizes = visibleFolderSizes();
  const directoryHeader = fileHeader(), content = box("");
  host.replaceChildren(directoryHeader, content);
  let order = "name", grid = false;
  let reloadSortedDirectory: () => void;
  bindFileSort(directoryHeader, order, next => {
    order = next;
    reloadSortedDirectory();
  });
  let pageObserver: IntersectionObserver | undefined;
  let refreshCurrent: () => Promise<void>;
  let changeQuery: (query: string) => void;
  let searchTimer: number | undefined;
  const location = box("tools"), controls = box("tools"),
    filter = search("在此资料库搜索文件名", "", v => changeQuery(v.trim()));
  bar.replaceChildren(location, filter, controls);
  // The file tab is cached; stop observing only when its detail page is discarded.
  queueMicrotask(() => {
    const parent = detail.parentElement;
    if (!parent) return;
    const lifetime = new MutationObserver(() => {
      if (detail.parentElement === parent) return;
      pageObserver?.disconnect();
      folderSizes.reset();
      lifetime.disconnect();
    });
    lifetime.observe(parent, { childList: true });
  });
  const nav = (dir: string, commit: string, term = "") => {
    pageObserver?.disconnect();
    folderSizes.reset();
    window.clearTimeout(searchTimer);
    changeQuery = query => {
      if (query !== term) nav(dir, "", query);
    };
    if (!term) filter.querySelector("input")!.value = "";
    const pane = box(""),
      results = box(""),
      pageEnd = box("file-page-end", box("file-page-trigger")),
      pageStatus = box(""),
      header = term ? fileHeader() : directoryHeader;
    const entries: ListedEntry[] = [];
    const pathOf = (e: ListedEntry) => e.Path ?? childPath(dir, e.Name);
    let anchor = commit,
      refreshing = false,
      nextOffset = 0,
      paging = false,
      pageFailed = false,
      pageRevision = 0,
      chosen: HTMLElement | undefined;
    const isCurrentDirectory = () => pane.parentElement === content && detail.isConnected;
    const trigger = pageEnd.firstElementChild!;
    const observer = new IntersectionObserver(([entry]) => {
      if (entry?.isIntersecting && trigger.isConnected) void loadNextPage();
    });
    pageObserver = observer;
    pageStatus.setAttribute("aria-live", "polite");
    function observeNextPage() {
      observer.takeRecords();
      observer.disconnect();
      if (isCurrentDirectory() && nextOffset && !refreshing && !paging && !pageFailed)
        observer.observe(trigger);
    }
    const info = btn(
      "显示或隐藏检查器",
      () => {
        side.hidden = !side.hidden;
        info.setAttribute("aria-pressed", String(!side.hidden));
      },
      "square",
      "info",
      true,
    );
    info.disabled = true;
    info.setAttribute("aria-pressed", "false");
    const clearSelection = () => {
      chosen?.classList.remove("selected");
      chosen = undefined;
      side.hidden = true;
      side.replaceChildren();
      info.disabled = true;
      info.setAttribute("aria-pressed", "false");
    };
    const list = btn("列表视图", () => layout(false), "square", "list", true),
      tiles = btn("网格视图", () => layout(true), "square", "grid", true);
    function layout(on: boolean) {
      grid = on;
      results.classList.toggle("file-grid", on);
      directoryHeader.hidden = !!term;
      directoryHeader.classList.toggle("grid-sort", on);
      if (term) header.hidden = on;
      for (const [b, active] of [
        [list, !on],
        [tiles, on],
      ] as const) {
        b.classList.toggle("active", active);
        b.setAttribute("aria-pressed", String(active));
      }
    }
    layout(grid);
    const parts = dir === "." ? [] : dir.split("/"),
      breadcrumb = n("nav", "crumb file-crumb");
    breadcrumb.setAttribute("aria-label", "资料库路径");
    [l.Name, ...parts].forEach((name, index) => {
      if (index) breadcrumb.append(icon("chevron"));
      if (index === parts.length) {
        const current = n("strong", "", name);
        current.setAttribute("aria-current", "location");
        breadcrumb.append(current);
      } else {
        const target = parts.slice(0, index).join("/") || ".";
        breadcrumb.append(btn(name, () => nav(target, anchor), "bare link"));
      }
    });
    if (term) {
      location.replaceChildren(
        btn("返回文件列表", () => nav(dir, ""), "", "back", true),
        box("crumb file-crumb", l.Name, icon("chevron"), n("strong", "", "搜索结果")),
      );
    } else {
      location.replaceChildren(
        dir === "."
          ? btn("返回资料库", back, "", "back", true)
          : btn("上一级", () => nav(parentPath(dir), anchor), "", "back", true),
        breadcrumb,
      );
    }
    reloadSortedDirectory = () => nav(dir, anchor);
    controls.replaceChildren(box("segments view-modes", list, tiles), info);
    if (l.Phase === "bound")
      controls.append(
        btn(
          "打开本地文件夹",
          () => api.OpenWorktree(l.ID),
          "primary square",
          "folder",
          true,
        ),
      );
    content.replaceChildren(pane);
    side.hidden = true;
    side.replaceChildren();
    const quick = (e: ListedEntry) => {
      const group =
        fileType(e.Name, e.Type).icon === "image"
          ? entries.filter(x => x.Type === "File" && fileType(x.Name).icon === "image")
          : [e];
      const items: PreviewItem[] = group.map((x) => ({
        name: x.Path ?? x.Name,
        size: x.Size,
        load: () => api.PreviewFile(l.ID, anchor, pathOf(x)),
      }));
      return showPreview(items, group.indexOf(e));
    };
    async function loadNextPage() {
      if (!isCurrentDirectory() || refreshing || paging || !nextOffset) return;
      const revision = pageRevision;
      paging = true;
      observeNextPage();
      try {
        const d = await api.Files(l.ID, anchor, dir, nextOffset, order);
        if (!isCurrentDirectory() || revision !== pageRevision) return;
        appendEntries(d.Entries || [], d.NextOffset);
        pageFailed = false;
        pageStatus.replaceChildren();
      } catch (e) {
        if (!isCurrentDirectory() || revision !== pageRevision) return;
        pageFailed = true;
        pageStatus.replaceChildren(
          box("actions", sub(errorText(e)), btn("重试", loadNextPage, "link")),
        );
      } finally {
        paging = false;
        observeNextPage();
      }
    }
    async function refreshDirectory() {
      if (refreshing || !isCurrentDirectory()) return;
      refreshing = true;
      pageRevision++;
      observeNextPage();
      try {
        const first = await api.Files(l.ID, "", dir, 0, order);
        if (!isCurrentDirectory() || first.CommitId === anchor) return;
        const updated = [...(first.Entries || [])];
        let next = first.NextOffset;
        // Keep the old list visible until its loaded range is ready at the new head.
        while (next && updated.length < entries.length) {
          const page = await api.Files(l.ID, first.CommitId, dir, next, order);
          if (!isCurrentDirectory()) return;
          updated.push(...(page.Entries || []));
          next = page.NextOffset;
        }

        // At narrow widths the workspace scrolls instead of the file pane.
        const scroll =
          listPane.scrollHeight > listPane.clientHeight
            ? listPane
            : listPane.closest("main") ?? listPane;
        const scrollTop = scroll.scrollTop;
        const viewportTop = scroll.getBoundingClientRect().top;
        const topRow = scrollTop
          ? Array.from(results.querySelectorAll<HTMLElement>(".file-row:not([hidden])"))
              .find((row) => row.getBoundingClientRect().bottom > viewportTop)
          : undefined;
        const topName = topRow?.dataset.match;
        const topOffset = topRow?.getBoundingClientRect().top;
        const selectedName = chosen?.dataset.match;
        const inspectorHidden = side.hidden;

        clearSelection();
        folderSizes.reset();
        anchor = first.CommitId;
        entries.length = 0;
        results.replaceChildren();
        appendEntries(updated, next, selectedName);
        pageFailed = false;
        pageStatus.replaceChildren();
        if (inspectorHidden) {
          side.hidden = true;
          info.setAttribute("aria-pressed", "false");
        }
        const newTopRow = topName
          ? results.querySelector<HTMLElement>(`.file-row[data-match="${CSS.escape(topName)}"]`)
          : null;
        scroll.scrollTop = newTopRow && topOffset !== undefined
          ? scroll.scrollTop + newTopRow.getBoundingClientRect().top - topOffset
          : scrollTop;
      } finally {
        refreshing = false;
        observeNextPage();
      }
    }
    function appendEntries(batch: ListedEntry[], next: number, selectedName?: string) {
      nextOffset = next;
      for (const e of batch) {
        entries.push(e);
        const folder = e.Type === "Directory",
          path = pathOf(e),
          kind = fileType(e.Name, e.Type);
        const download = () => api.DownloadFile(l.ID, anchor, path),
          open = () => (folder ? nav(path, anchor) : quick(e)),
          local = () =>
            showPreview([
              {
                name: e.Name + " · 本机文件",
                load: () => api.LocalPreview(l.ID, path),
              },
            ]);
        const sizeCell = n("span", "", e.Size ? bytes(e.Size) : "统计中…");
        if (e.Size) sizeCell.title = `${e.Size} 字节`;
        let summary: HTMLElement | undefined;
        const row = box(
          "file-cols file-row",
          box("identity", icon(kind.icon, kind.color), e.Path
            ? box("", n("strong", "", e.Name), n("div", "sub selectable", path))
            : n("strong", "", e.Name)),
          n("span", "", date(e.ModifiedAt)),
          sizeCell,
          n("span", "", kind.label),
        );
        row.dataset.match = e.Path ?? e.Name;
        const inspect = (showHistory = false) => {
          chosen?.classList.remove("selected");
          chosen = row;
          row.classList.add("selected");
          side.hidden = false;
          info.disabled = false;
          info.setAttribute("aria-pressed", "true");
          const cover = box(
              "document-cover",
              icon(kind.icon, kind.color),
              n("strong", "", kind.label),
            ),
            details = box("");
          side.replaceChildren(details);
          summary = sub(kind.label + " · " + sizeCell.textContent);
          details.append(
            cover,
            n("h2", "", e.Name),
            summary,
            box("metadata", icon("folder"), n("span", "selectable", path)),
            box("metadata", icon("history"), "修改于 " + date(e.ModifiedAt)),
          );
          if (folder) {
            details.append(btn("打开文件夹", open, "", "folder"));
            return;
          }
          const actions = box(
            "actions",
            btn("快速预览", open, "square", "eye", true),
            btn("下载文件", download, "square", "download", true),
          );
          details.append(actions);
          if (
            Number(e.Size) <= 12 * 1024 * 1024 &&
            ["pdf", "image"].includes(kind.icon)
          )
            void api
              .PreviewFile(l.ID, anchor, path)
              .then((v) => {
                if (v.Media && cover.isConnected)
                  cover.replaceChildren(previewBody(v, e.Name, true));
              })
              .catch(() => {});
          if (l.Phase === "bound")
            actions.append(
              btn(
                canOpenDocument(e.Name) ? "在本机打开" : "预览本机文件",
                canOpenDocument(e.Name)
                  ? () => api.OpenLocalDocument(l.ID, path)
                  : local,
                "square",
                "device",
                true,
              ),
            );
          const versions = section(fileHistoryLabel);
          details.append(versions);
          fileHistory(l, anchor, path, e.ModifiedAt, versions, refreshCurrent);
          if (showHistory) {
            versions.tabIndex = -1;
            versions.setAttribute("aria-label", fileHistoryLabel);
            versions.focus({ preventScroll: true });
            versions.scrollIntoView({ block: "start" });
          }
        };
        const options = [
          btn(
            folder ? "打开文件夹" : "快速预览",
            open,
            "menu-link",
            folder ? "folder" : "eye",
          ),
        ];
        if (!folder)
          options.push(
            btn("下载文件", download, "menu-link", "download"),
            btn(fileHistoryLabel, () => inspect(true), "menu-link", "history"),
          );
        if (l.Phase === "bound") {
          if (!folder)
            options.push(btn("查看本机文件", local, "menu-link", "device"));
          options.push(
            btn(
              "打开文件位置",
              () => api.RevealLocal(l.ID, path),
              "menu-link",
              "folder",
            ),
          );
        }
        const label = e.Path ?? e.Name;
        row.append(menu(label + "的更多操作", options));
        pickRow(row, inspect, label);
        row.title = folder ? "双击打开文件夹" : "空格键快速预览";
        row.addEventListener(
          "keydown",
          (ev) => {
            if (ev.target === row && ev.key === " " && !folder) {
              ev.preventDefault();
              void quick(e).catch((e) => tell(errorText(e)));
            }
          },
          true,
        );
        row.ondblclick = (ev) => {
          if (!(ev.target as Element).closest("details,button"))
            void Promise.resolve(open()).catch((e) => tell(errorText(e)));
        };
        results.append(row);
        if (folder && !e.Size) {
          const commit = anchor;
          folderSizes.watch(row, () => api.DirectorySize(l.ID, commit, path), size => {
            sizeCell.textContent = size === undefined ? "大小暂不可用" : bytes(size);
            if (size !== undefined) {
              e.Size = size;
              sizeCell.title = `${size} 字节`;
            }
            if (summary) summary.textContent = kind.label + " · " + sizeCell.textContent;
          });
        }
        if (e.Name === selectedName) inspect();
      }
      if (!entries.length)
        results.replaceChildren(
          term ? empty("没有匹配的文件", "试试文件名中的其他文字。", "search")
            : empty("此目录为空", "此处显示已发布的资料库文件，不是本地未同步的修改。"),
        );
    }
    if (term) {
      const next = searchPages((head, path, offset) => api.Files(l.ID, head, path, offset, "name"), term);
      const searchPage = async () => {
        const page = await next(isCurrentDirectory);
        if (!page) return;
        anchor = page.commit;
        if (results.parentElement !== pane) pane.replaceChildren(pageStatus, header, results);
        appendEntries(page.hits, 0);
        pageStatus.replaceChildren(sub(page.more
          ? `已找到 ${entries.length} 个匹配文件，滚动到底部继续搜索。`
          : `搜索完成，共 ${entries.length} 个匹配文件。`));
        if (page.more) pane.append(nextPage(searchPage));
      };
      pane.replaceChildren(sub("正在搜索此资料库…"));
      searchTimer = window.setTimeout(() => {
        if (isCurrentDirectory()) load(pane, searchPage);
      }, 250);
      refreshCurrent = async () => {
        const info = await api.LibraryInfo(l.ID);
        if (isCurrentDirectory() && info.HeadCommitId !== anchor) nav(dir, "", term);
      };
      return;
    }
    const firstPage = async () => {
      const d = await api.Files(l.ID, anchor, dir, 0, order);
      if (!isCurrentDirectory()) return;
      anchor = d.CommitId;
      pane.replaceChildren(results, pageEnd, pageStatus);
      appendEntries(d.Entries || [], d.NextOffset);
      observeNextPage();
    };
    let loading: Promise<void>;
    load(pane, () => (loading = firstPage()));
    refreshCurrent = async () => {
      await loading;
      try {
        await refreshDirectory();
      } catch (e) {
        if (dir === "." || errorCode(e) !== "directory_missing") throw e;
        if (isCurrentDirectory()) nav(".", "");
      }
    };
  };
  nav(".", "");
  return () => refreshCurrent();
}

function fileHeader() {
  const header = box("file-cols table-head");
  for (const [label, key] of [["名称", "name"], ["修改时间", "modified"], ["大小", "size"], ["类型", ""], ["", ""]]) {
    const cell = n("span", "", label);
    if (key) cell.dataset.sort = key;
    header.append(cell);
  }
  return header;
}

function fileHistory(
  l: LibraryView,
  anchor: string,
  path: string,
  modified: string,
  section: HTMLElement,
  reload: () => Promise<void>,
) {
  const rows = box("file-versions");
  section.append(rows);
  const page = async (cursor: string) => {
    const h = await api.FileVersions(l.ID, anchor, path, cursor);
    if (!cursor) rows.replaceChildren(
      box(
        "version-line selected",
        icon("history"),
        n("span", "grow", "当前版本 · " + date(modified)),
      ),
    );
    for (const v of h.Versions || []) {
      if (v.IsCurrent) continue;
      const label = date(v.CreatedAt);
      const row = box(
        "version-line",
        icon("history"),
        n("span", "grow", label),
      );
      row.append(
        menu("历史版本操作", [
          btn(
            "恢复此版本",
            async () => {
              if (
                !(await dialog(
                  "恢复此版本？",
                  [
                    sub(l.Name),
                    n("strong", "selectable", path),
                    sub("版本时间：" + label),
                    sub("仅恢复当前同路径文件；其他文件保持不变。"),
                  ],
                  "恢复此版本",
                ))
              )
                return;
              let head: string;
              try {
                head = await api.RestoreVersion(l.ID, v.CommitId, path, anchor);
              } catch (e) {
                if (errorCode(e) !== "stale_candidate") throw e;
                if (
                  await dialog(
                    "文件版本已变化",
                    [
                      n("p", "sub selectable", path),
                      sub("请重新读取当前版本，再选择要恢复的历史记录。"),
                    ],
                    "重新读取",
                  )
                )
                  await reload();
                return;
              }
              tell(
                head === anchor
                  ? "内容和修改时间相同，未创建新版本。"
                  : "已恢复所选文件版本。",
              );
              await reload();
            },
            "menu-link",
            "history",
          ),
        ]),
      );
      rows.append(row);
    }
    if (h.NextPageToken) rows.append(nextPage(() => page(h.NextPageToken)));
  };
  load(rows, () => page(""));
}
