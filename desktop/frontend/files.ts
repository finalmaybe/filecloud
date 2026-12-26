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
import { fileFilters } from "./file-filters.js";
import { changeFiles, showMarks, type CloudAction } from "./cloud-actions.js";
import { bindFileSort } from "./file-sort.js";
import { visibleFolderSizes, visibleItems } from "./folder-sizes.js";
import { bindMoves, customizeFolder, paintFolder } from './file-tools.js';

type ListedEntry = FileEntry & { Path?: string };

const fileHistoryLabel = "历史版本";

export function files(
  l: LibraryView,
  host: HTMLElement,
  side: HTMLElement,
  bar: HTMLElement,
  back: () => void,
  initial?: {path:string; commit:string},
) {
  const listPane = host.closest<HTMLElement>(".pane")!,
    detail = listPane.closest(".detail-host")!;
  const folderSizes = visibleFolderSizes();
  const thumbnails = visibleItems();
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
      thumbnails.reset();
      lifetime.disconnect();
    });
    lifetime.observe(parent, { childList: true });
  });
  const filters = fileFilters(() => reloadSortedDirectory());
  bar.append(filters.controls);
  filter.addEventListener('keydown', event => {
    if (event.key === 'Escape' && !event.isComposing && !filters.controls.hidden) {
      event.preventDefault();
      changeQuery('');
    }
  });
  const favorites = new Set<string>();
  const styles = new Map<string,string>();
  const readMarks = api.FileMarks(l.ID).then(marks => {
    for (const mark of marks || []) {
      if (mark.Favorite) favorites.add(mark.Path);
      if (mark.Appearance) styles.set(mark.Path, mark.Appearance);
    }
  }).catch(() => {});
  const visit = (path: string) => void api.MarkFile(l.ID, path, "visit").catch(() => {});
  const nav = (dir: string, commit: string, term = "") => {
    pageObserver?.disconnect();
    folderSizes.reset();
    thumbnails.reset();
    window.clearTimeout(searchTimer);
    changeQuery = query => {
      if (query !== term) nav(dir, "", query);
    };
    filters.controls.hidden = !term;
    if (!term) {
      filter.querySelector("input")!.value = "";
      filters.reset();
    }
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
        const part = btn(name, () => nav(target, anchor), 'bare link');
        part.dataset.dropPath = target;
        breadcrumb.append(part);
      }
    });
    if (term) {
      location.replaceChildren(
        btn("返回文件列表", () => {
          nav(dir, "");
          filter.querySelector("input")!.focus();
        }, "", "back", true),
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
    reloadSortedDirectory = () => nav(dir, anchor, term);
    const marks = (starred: boolean) => showMarks(l.ID, starred, (path, folder, head, size) => {
      visit(path);
      if (folder) nav(path, head);
      else void showPreview([{name: path, size, load: () => api.PreviewFile(l.ID, head, path)}]).catch(e => tell(errorText(e)));
    }, path => {
      favorites.delete(path);
      for (const row of results.querySelectorAll<HTMLElement>(".file-row")) {
        if (row.dataset.match === (term ? path : path.split('/').at(-1)) && (term || dir === parentPath(path)))
          row.dispatchEvent(new Event("favorite-changed"));
      }
    });
    const selected = new Set<string>();
    const batch = box("tools selection-actions");
    if (dir !== '.' && !term) location.querySelector('button')!.dataset.dropPath = parentPath(dir);
    bindMoves(listPane, name => selected.has(name), (name, destination) => {
      void change('move', selected.has(name) ? [...selected] : [name], dir, false, destination).catch(e => tell(errorText(e)));
    });
    async function change(action: CloudAction, names: string[], directory = dir, file = false, destination?: string) {
      if (await changeFiles(l.ID, anchor, directory, action, names, file, destination) && isCurrentDirectory()) {
        if (action === 'rename' || action === 'move' || action === 'delete') {
          for (const name of names) {
            const removed = childPath(directory, name);
            favorites.delete(removed);
            for (const path of styles.keys()) if (path === removed || path.startsWith(removed + '/')) styles.delete(path);
          }
        }
        nav(dir, "", term);
        tell(action === 'delete' ? '已移入回收站' : '已更新云端文件', 'success');
      }
    }
    function updateBatch() {
      batch.replaceChildren();
      if (!selected.size) return;
      const count = n('strong', '', `已选 ${selected.size} 项`);
      count.setAttribute('role', 'status');
      batch.append(count,
        btn("移动", () => change("move", [...selected]), 'bare', 'move'),
        btn("复制", () => change("copy", [...selected]), 'bare', 'copy'),
        btn("移入回收站", () => change("delete", [...selected]), 'bare destructive', 'trash'),
        btn("取消选择", () => {
          selected.clear();
          results.querySelector<HTMLInputElement>('.cloud-select:checked')?.focus({preventScroll: true});
          for (const c of results.querySelectorAll<HTMLInputElement>(".cloud-select")) c.checked = false;
          updateBatch();
        }, "bare", "close", true));
    }
    const tools = [btn("收藏", () => marks(true), "menu-link", "star"), btn("最近访问", () => marks(false), "menu-link", "history"),
      btn("刷新目录", () => nav(dir, "", term), "menu-link menu-group", "sync")];
    function linkAction(path: string, collect: boolean) {
      const label = collect ? '收集文件' : '只读分享';
      const button = btn(label, () => api.OpenLinkForm(l.ID, anchor, path, collect), 'menu-link', collect ? 'upload' : 'share');
      button.title = `在浏览器中打开「${label}」`;
      button.setAttribute('aria-description', '在浏览器中打开');
      button.append(icon('external'));
      return button;
    }
    if (!term) tools.push(linkAction(dir, true));
    controls.replaceChildren(box("segments view-modes", list, tiles), info, menu("文件工具", tools));
    if (!term) controls.prepend(btn("新建文件夹", () => change("mkdir", []), "square", "plus", true));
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
    content.replaceChildren(batch, pane);
    side.hidden = true;
    side.replaceChildren();
    const quick = (e: ListedEntry) => {
      visit(pathOf(e));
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
        selected.clear();
        updateBatch();
        folderSizes.reset();
        thumbnails.reset();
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
          open = () => {
            if (!folder) return quick(e);
            visit(path);
            nav(path, anchor);
          },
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
            ? box("", n("strong", "", e.Name), n("div", "sub selectable", path.includes('/') ? path : '资料库根目录'))
            : n("strong", "", e.Name)),
          n("span", "", date(e.ModifiedAt)),
          sizeCell,
          n("span", "", kind.label),
        );
        const glyph = row.querySelector<SVGElement>('.identity > .icon')!;
        if (folder) {
          void readMarks.then(() => { if (styles.has(path)) paintFolder(glyph, styles.get(path)); });
        } else if (kind.icon === 'image' && /\.(png|jpe?g|gif|webp)$/i.test(e.Name)) {
          const photo = n('img', 'grid-photo');
          photo.alt = '';
          photo.draggable = false;
          photo.onerror = () => photo.remove();
          glyph.after(photo);
          const snapshot = anchor;
          thumbnails.watch(photo, () => api.Thumbnail(l.ID, snapshot, path), url => {
            if (url) photo.src = url;
            else photo.remove();
          });
        }
        if (!term) {
          row.draggable = true;
          row.dataset.dragName = e.Name;
          if (folder) row.dataset.dropPath = path;
          const check = n("input", "cloud-select");
          check.type = "checkbox";
          check.setAttribute("aria-label", `选择 ${e.Name}`);
          check.onchange = () => {
            if (check.checked) selected.add(e.Name); else selected.delete(e.Name);
            updateBatch();
          };
          row.querySelector(".identity")!.prepend(check);
        }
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
          const share = n('span', '', '正在读取分享状态…');
          details.append(box('metadata', icon('info'), '版本 ' + anchor.slice(0, 12)), box('metadata', icon('share'), share));
          void api.ActiveLinks(l.ID, path).then(count => {
            share.textContent = count ? `${count} 个当前有效链接` : '没有有效链接';
          }).catch(() => { share.textContent = '分享状态暂不可用'; });
          if (folder) {
            if (styles.has(path)) paintFolder(cover.querySelector('svg')!, styles.get(path));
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
        if (folder) options.push(btn('自定义文件夹', async () => {
          await readMarks;
          const snapshot = anchor;
          customizeFolder(e.Name, styles.get(path), async value => {
            await api.FolderAppearance(l.ID, snapshot, path, value);
            styles.set(path,value);
            paintFolder(glyph,value);
            if (chosen === row) inspect();
          });
        }, 'menu-link', 'folder'));
        const indicator = icon('star', 'favorite-indicator');
        const star = btn("收藏", async () => {
          await readMarks;
          const added = !favorites.has(path);
          await api.MarkFile(l.ID, path, added ? "favorite" : "remove");
          if (added) favorites.add(path); else favorites.delete(path);
          paintStar();
          tell(added ? "已收藏" : "已取消收藏", 'success');
        }, "menu-link menu-group", "star");
        function paintStar() {
          const saved = favorites.has(path);
          const label = saved ? "取消收藏" : "收藏";
          star.lastChild!.textContent = star.title = label;
          star.setAttribute("aria-label", label);
          star.setAttribute('aria-pressed', String(saved));
          if (saved) row.querySelector('.identity')!.append(indicator);
          else indicator.remove();
        }
        row.addEventListener("favorite-changed", paintStar);
        void readMarks.then(paintStar);
        const edit = (action: CloudAction) => change(action, [e.Name], parentPath(path), !folder);
        options.push(star, linkAction(path, false),
          btn("重命名", () => edit("rename"), "menu-link menu-group", "rename"),
          btn("移动", () => edit("move"), "menu-link", "move"),
          btn("复制", () => edit("copy"), "menu-link", "copy"),
          btn("移入回收站", () => edit("delete"), "menu-link menu-group destructive", "trash"));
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
          if (!(ev.target as Element).closest("details,button,input"))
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
          term ? empty("没有匹配的项目", "请更换关键词或调整筛选条件。", "search")
            : empty("此目录为空", "此处显示已发布的资料库文件，不是本地未同步的修改。"),
        );
    }
    if (term) {
      const next = searchPages((head, path, offset) => api.Files(l.ID, head, path, offset, "name"), term, Infinity, filters.type.value, filters.since());
      const searchPage = async () => {
        const page = await next(isCurrentDirectory);
        if (!page) return;
        anchor = page.commit;
        if (results.parentElement !== pane) pane.replaceChildren(pageStatus, header, results);
        appendEntries(page.hits, 0);
        pageStatus.replaceChildren(sub(page.more
          ? `已找到 ${entries.length} 个匹配项，滚动到底部继续搜索。`
          : `搜索完成，共 ${entries.length} 个匹配项。`));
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
  nav(initial?.path ?? '.', initial?.commit ?? '');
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
