import { Events, Clipboard, Window } from "/wails/runtime.js";
import {
  api,
  prefs,
  n,
  box,
  btn,
  icon,
  fileType,
  heading,
  line,
  section,
  empty,
  sub,
  tabs,
  toggle,
  search,
  filterRows,
  noMatch,
  nextPage,
  tell,
  errorText,
  errorCode,
  bytes,
  describe,
  attention,
  lostWorktree,
  status,
  state,
  copy,
  dialog,
  date,
  pickRow,
  menu,
  type LibraryStats,
  type LibraryView,
  type View,
  type Icon,
} from "./ui.js";
import {
  login,
  wizard,
  createLibrary,
  bindLibrary,
  unbind,
  reviewDelete,
  reviewRestore,
  compare,
} from "./flows.js";
import { libraryDetail } from "./details.js";
import { discover } from './discover.js';
import { showPreview } from './preview.js';
const sidebar = document.getElementById("sidebar")!,
  main = document.getElementById("main")!;
let view: View,
  page = "libraries",
  selected = "",
  libTab = "全部",
  term = "",
  activityTab = "进行中",
  prefTab = "通用",
  detailTab = "文件",
  detailLocation: {path: string; commit: string} | undefined,
  conflictTarget = "";
const libraries = () => view.Libraries || [];
function nameOf(l: LibraryView) {
  return libraries().some((x) => x.ID !== l.ID && x.Name === l.Name)
    ? `${l.Name} · ${l.ID.slice(0, 8)}`
    : l.Name;
}
function go(p: string) {
  page = p;
  tell("");
  render();
}
function openDetail(l: LibraryView, t: string, path = '.', commit = '') {
  detailLocation = {path, commit};
  selected = l.ID;
  detailTab = t;
  go("detail");
}
async function mutate(fn: () => Promise<unknown>) {
  try {
    await fn();
  } finally {
    await update(true);
  }
}
function folderAction(l: LibraryView) {
  return btn("打开文件夹", () => api.OpenWorktree(l.ID), "", "folder");
}
function syncRequiredAction(l: LibraryView) {
  if (lostWorktree(l) && l.Pending === "none") {
    if (!view.CatalogSession) return btn("登录后重新连接", () => go("login"), "", "lock");
    return btn("重新连接文件夹", () => mutate(async () => {
      if (await unbind(l, true)) await bindLibrary(l);
    }), "", "folder");
  }
  if (l.Pending === "delete-confirmation")
    return btn("检查删除", () => mutate(() => reviewDelete(l)), "", "shield");
  if (l.Pending === "restore-confirmation")
    return btn("核对恢复", () => mutate(() => reviewRestore(l)), "", "history");
  if (l.Problem === "auth_required")
    return btn("重新登录", () => go("login"), "", "lock");
}
function requestSyncAction(l: LibraryView, label: string, cls = "") {
  const b = btn(label, () => mutate(() => api.RequestSync(l.ID)), cls, "sync");
  b.disabled = l.Running;
  return b;
}
function syncAction(l: LibraryView) {
  return (
    syncRequiredAction(l) ||
    requestSyncAction(l, l.Problem ? "立即重试" : "同步")
  );
}
function openBind(l: LibraryView) {
  return mutate(() => bindLibrary(l));
}
function drawSidebar() {
  sidebar.hidden = false;
  const nav = n("nav");
  nav.setAttribute("aria-label", "工作空间");
  const p =
    page === "detail" ? "libraries" : page === "conflicts" ? "attention" : page;
  const navBtn = (t: string, label: string, ic: Icon) => {
    const b = btn(label, () => go(t), "nav-button", ic);
    b.dataset.page = t;
    if (p === t) b.setAttribute("aria-current", "page");
    return b;
  };
  const count = libraries().filter(attention).length,
    issues = navBtn("attention", "需要处理", "issue");
  if (count) issues.append(n("span", "badge", String(count)));
  nav.append(
    navBtn("libraries", "资料库", "folder"),
    navBtn('search', '全局搜索', 'search'),
    navBtn('photos', '相册', 'image'),
    navBtn('storage', '存储空间', 'storage'),
    navBtn("activity", "同步活动", "sync"),
    issues,
  );
  let host = view.Server;
  if (host) host = new URL(host).host;
  const account = btn(
    "账号设置",
    () => {
      prefTab = "账号";
      go("settings");
    },
    "account",
  );
  account.replaceChildren(
    n("span", "avatar", (view.Username || "F").slice(0, 1).toUpperCase()),
    box(
      "account-info",
      n("strong", "", view.Username || "当前账号"),
      sub(host),
    ),
    n("span", view.CatalogSession ? "dot online" : "dot"),
  );
  sidebar.replaceChildren(
    box("brand", icon("folder", "blue"), n("strong", "", "Filecloud")),
    n("p", "nav-caption", "工作空间"),
    nav,
    n("footer", "", navBtn("settings", "设置", "settings"), account),
  );
}
function updateSessionWarning() {
  document.querySelector(".session-warning")?.remove();
  if (
    view.CatalogSession &&
    !libraries().some((l) => l.Problem === "auth_required")
  )
    return;
  sidebar.after(
    box(
      "session-warning",
      icon("lock", "orange"),
      box(
        "grow",
        n("strong", "", "需要重新登录，本地文件已保留。"),
        sub("登录后将再次检查原目录能否安全恢复同步。"),
      ),
      btn("重新登录", () => go("login"), "primary"),
    ),
  );
}
const fileActivityLabels: Record<string, string> = {
  "upload:added": "已上传新文件",
  "upload:updated": "已上传文件修改",
  "upload:deleted": "已将文件删除同步到云端",
  "download:added": "已从云端下载新文件",
  "download:updated": "已应用云端文件修改",
  "download:deleted": "已按云端变更删除本机文件",
};
function recent(limit: number, includeFiles = false) {
  const list = box("recent-list");
  const entries = (view.Activity || []).filter(
    (a) => a.Kind !== "file_changed" || (includeFiles && a.Path),
  );
  for (const a of entries.reverse().slice(0, limit)) {
    const l = libraries().find((l) => l.ID === a.LibraryID),
      file = a.Kind === "file_changed",
      success = file || ["completed", "no_change"].includes(a.Kind),
      scan = a.Kind === "scan_completed";
    const description = file
      ? fileActivityLabels[`${a.Direction}:${a.Change}`] || "已同步文件"
      : describe(a.Kind);
    const label = (l ? nameOf(l) : a.LibraryID.slice(0, 8)) + " · " + description;
    const t = n(
      "time",
      "",
      new Date(a.Time).toLocaleTimeString("zh-CN", {
        hour: "2-digit",
        minute: "2-digit",
      }),
    );
    t.title = date(a.Time);
    list.append(
      box(
        "event",
        icon(
          success ? "check" : scan ? "sync" : "issue",
          success ? "green" : scan ? "blue" : "orange",
        ),
        file && a.Path
          ? box("event-details", n("span", "", label), n("bdi", "event-path", a.Path))
          : n("span", "", label),
        t,
      ),
    );
  }
  if (!list.childElementCount) list.append(sub("还没有本机同步活动。"));
  return list;
}
const sizes = new Map<
  string,
  { stamp: string; value: Promise<LibraryStats> }
>();
function lastChange(v: View, id: string) {
  return [...(v.Activity || [])].reverse().find((a) => a.LibraryID === id && a.Kind === "completed")?.Time || "";
}
function stats(l: LibraryView) {
  const stamp = lastChange(view, l.ID);
  let cached = sizes.get(l.ID);
  if (!cached || cached.stamp !== stamp) {
    cached = { stamp, value: api.LibraryStats(l.ID) };
    sizes.set(l.ID, cached);
    void cached.value.catch(() => {
      if (sizes.get(l.ID) === cached) sizes.delete(l.ID);
    });
  }
  return cached.value;
}
async function fillSummaries(pane: HTMLElement, choose = false) {
  for (const el of pane.querySelectorAll<HTMLElement>("[data-summary]")) {
    if (!pane.isConnected) return;
    const l = libraries().find((x) => x.ID === el.dataset.summary);
    if (!l) continue;
    delete el.dataset.summary;
    try {
      const s = await stats(l);
      el.textContent = choose
        ? s.Published
          ? `${bytes(s.Size)} · 已发布版本`
          : "尚未发布版本"
        : [
            bytes(s.Size),
            s.Items ? `${Number(s.Items).toLocaleString()} 个项目` : "",
          ]
            .filter(Boolean)
            .join(" · ");
    } catch {
      el.textContent = "资料库信息暂不可用";
    }
  }
}
function summary(l: LibraryView) {
  const el = sub("正在读取…");
  el.dataset.summary = l.ID;
  return el;
}
function showIssue(l: LibraryView) {
  selected = l.ID;
  if (l.Pending.endsWith("-confirmation"))
    return l.Pending === "delete-confirmation"
      ? mutate(() => reviewDelete(l))
      : mutate(() => reviewRestore(l));
  if (l.Conflicts?.length) {
    conflictTarget = l.Conflicts[0].Target;
    go("conflicts");
  } else go("attention");
}
function inspectorSyncStatus(l: LibraryView) {
  if (
    l.Running ||
    l.Problem ||
    (l.Pending && l.Pending !== "none") ||
    l.Conflicts?.length
  )
    return status({ ...l, Paused: false });
  return box(
    "status",
    l.Paused ? icon("pause") : icon("check", "green"),
    n("span", "", l.Paused ? "已暂停" : "自动同步已开启"),
  );
}
function inspectorSyncToggle(l: LibraryView) {
  const label = l.Paused ? "恢复自动同步" : "暂停自动同步";
  const toggle = btn(
    label,
    () => mutate(() => api.SetPaused(l.ID, !l.Paused)),
    "outline square sync-toggle",
    l.Paused ? "play" : "pause",
    true,
  );
  toggle.removeAttribute("title");
  const hint = n("span", "sync-toggle-hint", label);
  hint.setAttribute("aria-hidden", "true");
  toggle.append(hint);
  return toggle;
}
function inspector(l: LibraryView) {
  const side = n("aside", "inspector");
  const bound = l.Phase === "bound";
  const required = bound && !l.Running ? syncRequiredAction(l) : undefined;
  side.append(
    box(
      "inspector-head",
      icon("folder", "blue"),
      box(
        "",
        n("h2", "", nameOf(l)),
        sub(bound ? "已连接到此设备" : "尚未连接到本机"),
      ),
    ),
  );
  if (bound) {
    const syncOnce = requestSyncAction(l, "立即同步一次", "menu-link");
    if (required) syncOnce.disabled = true;
    side.append(
      box("actions", folderAction(l), libraryMenu(l, "更多 ⌄", syncOnce)),
    );
  } else {
    side.append(
      box(
        "actions",
        l.Phase === "binding"
          ? btn(
              "继续同步",
              () => mutate(() => api.RetryBinding(l.ID)),
              "primary",
              "folder",
            )
          : btn("同步该资料库", () => openBind(l), "primary", "folder"),
      ),
    );
  }
  if (l.Worktree)
    side.append(
      section(
        "本机位置",
        box("path", n("span", "", l.Worktree), copy(l.Worktree)),
      ),
    );
  if (bound) {
    const sync = section(
      "同步",
      box("sync-controls", inspectorSyncStatus(l), inspectorSyncToggle(l)),
    );
    if (lostWorktree(l)) {
      sync.append(sub(l.Pending === "none"
        ? "可将原文件夹放回原位置后重试，或重新连接一个空文件夹，从云端下载。"
        : "原绑定有未完成的操作。请先将原文件夹放回原位置，再继续处理。"));
    }
    if (required) sync.append(box("actions", required,
      ...(lostWorktree(l) && l.Pending === "none" ? [requestSyncAction(l, "原文件夹已还原，重试")] : [])));
    else if (!l.Running && l.Problem)
      sync.append(box("actions", requestSyncAction(l, "立即重试")));
    else if (l.Running && !l.Paused)
      sync.append(sub("暂停在当前轮次结束后生效。"));
    side.append(sync);
  }
  const size = n("span", "", "正在读取…");
  void stats(l)
    .then((value) => {
      size.textContent = bytes(value.Size);
    })
    .catch(() => {
      size.textContent = "暂不可用";
    });
  side.append(
    section(
      "资料库",
      line("当前文件", size),
      line("最近成功同步", date(l.LastSuccess)),
    ),
    box(
      "inspector-links",
      ...(
        [
          ["浏览文件", "文件", "file"],
          ["版本历史", "版本历史", "history"],
          ["资料库设置", "设置", "settings"],
        ] as const
      ).map(([name, t, ic]) => {
        const b = btn(name, () => openDetail(l, t), "menu-link", ic);
        b.append(icon("chevron"));
        return b;
      }),
    ),
  );
  return side;
}
function libraryMenu(
  l: LibraryView,
  caption = "···",
  ...extraItems: HTMLElement[]
) {
  return menu(
    nameOf(l) + "的更多操作",
    [
      ...extraItems,
      btn("浏览文件", () => openDetail(l, "文件"), "menu-link", "file"),
      btn("版本历史", () => openDetail(l, "版本历史"), "menu-link", "history"),
      btn("资料库设置", () => openDetail(l, "设置"), "menu-link", "settings"),
    ],
    caption,
  );
}
let catalogRequest: Promise<View | null> | undefined;
function observeCatalog(container: HTMLElement, append: (items: LibraryView[]) => void) {
  if (!view.More) return;
  const known = new Set(libraries().map(l => l.ID));
  const loadPage = async () => {
    catalogRequest ??= api.Refresh(true).then(() => api.Snapshot()).finally(() => {
      catalogRequest = undefined;
    });
    let snapshot: View | null;
    try {
      snapshot = await catalogRequest;
    } catch (err) {
      if (errorCode(err) !== "library_page_expired") throw err;
      await api.Refresh(false);
      await update(true);
      return;
    }
    if (!snapshot || !container.isConnected) return;
    view = snapshot;
    const added = libraries().filter(l => !known.has(l.ID));
    for (const l of added) known.add(l.ID);
    append(added);
    if (view.More) container.append(nextPage(loadPage));
  };
  // A failed refresh also publishes a snapshot. Redrawing it must not retry in a loop.
  if (view.CatalogFresh) container.append(nextPage(loadPage));
  else {
    const retry = btn("重试读取资料库", async () => { await loadPage(); retry.remove(); });
    container.append(retry);
  }
}
function libraryPage() {
  const libs = libraries();
  const count = () => `${libraries().length} 个资料库 · ${libraries().filter(l => l.Phase === "bound").length} 个已连接到本机${view.More ? " · 已加载部分" : ""}`;
  const pane = n("section", "pane library-pane"),
    root = box("workspace", pane);
  const table = box("lib-table"),
    matchesTab = (l: LibraryView) => libTab === "全部" || (libTab === "已连接") === (l.Phase === "bound"),
    visible = libs.filter(matchesTab);
  const select = (l: LibraryView) => {
    selected = l.ID;
    root.querySelector("aside")?.remove();
    root.append(inspector(l));
    for (const r of table.querySelectorAll<HTMLElement>("[data-library]"))
      r.classList.toggle("selected", r.dataset.library === selected);
  };
  const apply = () => {
    filterRows(table, term);
    const rows = Array.from(
      table.querySelectorAll<HTMLElement>("[data-library]"),
    ).filter((r) => !r.hidden);
    const l =
      visible.find(
        (l) =>
          rows.some((r) => r.dataset.library === l.ID) && l.ID === selected,
      ) || visible.find((l) => l.ID === rows[0]?.dataset.library);
    if (l) {
      if (selected !== l.ID || !root.querySelector("aside")) select(l);
    } else root.querySelector("aside")?.remove();
  };
  const input = search("筛选资料库", term, (t) => {
    term = t;
    end.hidden = !!term.trim() || libTab === "已连接";
    apply();
  });
  pane.append(
    heading(
      "资料库",
      count(),
      input,
      btn(
        "新建资料库",
        () => mutate(() => createLibrary(view)),
        "primary",
        "plus",
      ),
    ),
    tabs(["全部", "已连接", "未连接"], libTab, (t) => {
      libTab = t;
      render();
    }),
  );
  const tools = box(
    "lib-cols table-head",
    n("span", "", "名称"),
    n("span", "", "本机文件夹"),
    n("span", "", "同步状态"),
    btn(
      "刷新资料库",
      () => {
        sizes.clear();
        return mutate(() => api.Refresh(false));
      },
      "bare",
      "sync",
      true,
    ),
  );
  pane.append(tools, table);
  function appendRow(l: LibraryView) {
    const row = box(
      "lib-cols library-row",
      box(
        "identity",
        icon("folder", "blue"),
        box(
          "",
          n("strong", "", nameOf(l)),
          l.Deleted
            ? sub(`${l.Deleted} 项删除待确认`)
            : l.Conflicts?.length
              ? sub(`${l.Conflicts.length} 个冲突文件待整理`)
              : summary(l),
        ),
      ),
      n(
        "span",
        "local-path",
        l.Worktree ? n("span", "selectable", l.Worktree) : "尚未连接到本机",
      ),
      box(
        "row-state",
        status(l),
        ...(l.Running
          ? [syncProgress(l)]
          : l.LastSuccess && !attention(l)
            ? [sub(date(l.LastSuccess))]
            : []),
        ...(l.Phase === ""
          ? [btn("同步该资料库", () => openBind(l))]
          : attention(l)
            ? [btn("查看", () => showIssue(l), "link")]
            : []),
      ),
      libraryMenu(l),
    );
    row.dataset.library = l.ID;
    row.dataset.match = l.Name + " " + l.Worktree;
    pickRow(row, () => select(l), nameOf(l));
    row.ondblclick = (e) => {
      if (!(e.target as Element).closest("button,details"))
        openDetail(l, "文件");
    };
    table.append(row);
  }
  visible.forEach(appendRow);
  if (visible.length) {
    table.append(noMatch());
    apply();
  } else
    table.append(
      empty(
        libs.length ? "此分组暂无资料库" : "还没有资料库",
        "新建资料库，或刷新以查看服务器上的资料库。",
      ),
    );
  const end = box("");
  end.hidden = !!term.trim() || libTab === "已连接";
  pane.append(end);
  observeCatalog(end, items => {
    const added = items.filter(matchesTab);
    if (added.length) {
      table.querySelector(".no-match, .empty")?.remove();
      visible.push(...added);
      added.forEach(appendRow);
      table.append(noMatch());
      apply();
      void fillSummaries(table);
    }
    pane.querySelector(".pagehead .sub")!.textContent = count();
  });
  if (!view.CatalogFresh)
    pane.append(sub("显示本机记录，远端资料库尚未刷新。"));
  main.replaceChildren(root);
  void fillSummaries(root);
}
function syncProgress(l: LibraryView) {
  const p = l.Progress;
  const bar = n("progress");
  const stage = state(l)[1];
  bar.setAttribute("aria-label", `${nameOf(l)} · ${stage}`);
  if (p.TotalBytes || p.Total) {
    bar.max = p.TotalBytes || p.Total;
    bar.value = p.TotalBytes ? p.Bytes : p.Completed;
    const percent = Math.floor(bar.position * 100);
    bar.title = `${stage} ${percent}%`;
    bar.setAttribute('aria-valuetext', `${percent}%`);
  }
  return bar;
}
function syncDetail(l: LibraryView) {
  if (!l.Running) {
    const detail = box("");
    if (l.Problem && l.ProblemPath) detail.append(n("bdi", "selectable", "最后处理：" + l.ProblemPath));
    if (l.RetryAt) detail.append(sub("下次自动重试：" + new Date(l.RetryAt).toLocaleTimeString()));
    return detail;
  }
  const p = l.Progress;
  const parts = [];
  if (p.Total) parts.push(`${p.Completed} / ${p.Total} 个文件`);
  else if (p.Completed) parts.push(`已检查 ${p.Completed} 个文件`);
  if (p.TotalBytes) parts.push(`${bytes(p.Bytes)} / ${bytes(p.TotalBytes)}`);
  if (p.Transferred) parts.push(`已传输 ${bytes(p.Transferred)}`);
  if (p.Rate) parts.push(`${bytes(p.Rate)}/s`);
  const bar = syncProgress(l);
  const detail = box('sync-progress');
  if (p.Path) detail.append(n('bdi', 'selectable', p.Path));
  detail.append(bar);
  if (bar.position >= 0) parts.unshift(`${Math.floor(bar.position * 100)}%`);
  if (parts.length) detail.append(sub(parts.join(' · ')));
  return detail;
}
function activities() {
  const issues = page === "attention",
    libs = libraries(),
    bound = libs.filter((l) => l.Phase === "bound"),
    allPaused = bound.length > 0 && bound.every((l) => l.Paused);
  const pane = n("section", "pane");
  pane.append(
    heading(
      issues ? "需要处理" : "同步活动",
      issues
        ? "核对需要判断的变更，以及下一步操作。"
        : "当前任务与最近发生的变化",
      ...(!issues && bound.length
        ? [
            btn(
              allPaused ? "继续自动检查" : "暂停自动检查",
              () => mutate(() => api.PauseAll(!allPaused)),
              "",
              "pause",
            ),
          ]
        : []),
    ),
  );
  if (!issues)
    pane.append(
      tabs(
        ["进行中", "最近活动"],
        activityTab,
        (t) => {
          activityTab = t;
          render();
        },
        "segments",
      ),
    );
  if (issues || activityTab === "进行中") {
    const items = issues
      ? libs
          .filter(attention)
          .sort((a, b) => Number(b.ID === selected) - Number(a.ID === selected))
      : bound;
    if (!items.length)
      pane.append(
        empty(
          issues ? "没有需要处理的事项" : "暂无本机任务",
          issues
            ? "需要核对的删除、恢复与冲突文件会显示在这里。"
            : "同步该资料库后，可在这里查看同步状态。",
          issues ? "check" : "sync",
        ),
      );
    for (const l of items) {
      const [ic, text, cls] = state(l),
        actions = box("actions");
      if (l.Phase === "binding")
        actions.append(
          btn("继续同步", () => mutate(() => api.RetryBinding(l.ID))),
          ...(l.CanReselect
            ? [btn("选择其他文件夹", () => openBind(l))]
            : [sub("请先完成当前同步。")]),
        );
      else if (l.Problem === "auth_required")
        actions.append(btn("重新登录", () => go("login"), "primary"));
      else if (l.Phase === "bound")
        actions.append(
          syncAction(l),
          btn(
            l.Paused ? "继续" : "暂停后续同步",
            () => mutate(() => api.SetPaused(l.ID, !l.Paused)),
            "outline",
          ),
        );
      actions.append(libraryMenu(l));
      pane.append(
        box(
          "task" + (l.Running ? " selected" : ""),
          icon(ic, cls),
          box(
            "grow",
            n("strong", "", nameOf(l)),
            sub(
              l.Deleted
                ? `${l.Deleted} 个路径待核对`
                : l.Running
                  ? ""
                  : l.Problem === "offline" ||
                      l.Problem === "dav_locked" ||
                      l.Problem === "retry_later"
                    ? "本地修改已保留"
                    : l.Paused
                      ? "后续自动检查已暂停"
                      : "最近成功同步 · " + date(l.LastSuccess),
            ),
            syncDetail(l),
          ),
          n("span", "", text),
          actions,
        ),
      );
      if (issues)
        for (const p of l.Conflicts || [])
          pane.append(
            box(
              "task",
              icon("shield", "blue"),
              box(
                "grow",
                n("strong", "", "已保留两个版本"),
                n("p", "sub selectable", p.Target),
              ),
              btn("对照内容", () => {
                selected = l.ID;
                conflictTarget = p.Target;
                go("conflicts");
              }),
            ),
          );
    }
  } else {
    pane.append(section("最近活动", recent(200, true)));
  }
  main.replaceChildren(pane);
}
async function editIgnoreRules() {
  const rules = await api.IgnoreRules();
  const hidden = toggle("同步隐藏文件（名称以 . 开头）", !rules.SkipHidden);
  const patterns = n("textarea");
  patterns.rows = 6;
  patterns.spellcheck = false;
  patterns.value = (rules.Patterns || []).join("\n");
  patterns.placeholder = "*.tmp\nnode_modules";
  const saved = await dialog(
    "同步忽略规则",
    [
      sub("适用于本机所有资料库。从下一轮同步起，匹配项将跳过上传和下载，已有副本会保留。"),
      hidden.label,
      n("label", "field", n("span", "", "忽略的名称（每行一条）"), patterns),
      sub("只填名称，不填路径。*.tmp 匹配任意目录下的临时文件；匹配文件夹时会跳过整个文件夹。删除一行即可恢复该项同步。"),
    ],
    "保存",
    {
      onAccept: () =>
        api.SetIgnoreRules({
          SkipHidden: !hidden.input.checked,
          Patterns: patterns.value.split("\n").map((s) => s.trim()).filter(Boolean),
        }),
    },
  );
  if (saved) tell("已保存同步忽略规则。");
}
function settings() {
  const p = n("section", "pane settings");
  p.append(
    heading("设置"),
    tabs(["通用", "账号", "通知", "诊断"], prefTab, (t) => {
      prefTab = t;
      render();
    }),
  );
  const row = (ic: Icon, t: string, ...controls: (Node | string)[]) =>
    box("setting-row", icon(ic), n("span", "grow", t), ...controls);
  const sw = (
    label: string,
    on: boolean,
    apply: (on: boolean) => Promise<unknown>,
  ) => {
    const b = btn(
      label,
      async () => {
        await apply(!on);
        render();
      },
      "switch",
    );
    b.textContent = "";
    b.setAttribute("role", "switch");
    b.setAttribute("aria-checked", String(on));
    return b;
  };
  if (prefTab === "通用") {
    const auto = row("power", "登录时启动 Filecloud", sub("正在读取…"));
    p.append(
      section(
        "通用",
        auto,
        row(
          "device",
          "关闭窗口后继续在后台运行",
          btn(
            "已开启",
            () =>
              dialog(
                "后台运行",
                [
                  sub(
                    "关闭主窗口后，Filecloud 继续同步。要停止后台运行，请在快捷菜单选择「退出 Filecloud」。",
                  ),
                ],
                "",
                { cancel: "关闭" },
              ),
            "bare",
            "chevron",
          ),
        ),
        row(
          "sync",
          "自动检查",
          btn(
            "变更时同步，空闲时定期核对",
            () => {
              activityTab = "进行中";
              go("activity");
            },
            "bare",
            "chevron",
          ),
        ),
        row("folder", "同步忽略规则", btn("编辑规则…", editIgnoreRules)),
      ),
    );
    void prefs
      .AutoStart()
      .then((on) =>
        auto.lastChild?.replaceWith(
          sw("登录时启动 Filecloud", on, prefs.SetAutoStart),
        ),
      )
      .catch((e) => auto.lastChild?.replaceWith(sub(errorText(e))));
  }
  if (prefTab === "账号")
    p.append(
      section(
        "账号",
        box(
          "setting-row",
          n("span", "avatar", (view.Username || "F").slice(0, 1).toUpperCase()),
          n("strong", "grow", view.Username || "当前账号"),
          btn("管理登录", () => go("login")),
        ),
        row(
          "folder",
          "服务器",
          n("span", "setting-value", view.Server),
          btn(
            "退出账号",
            async () => {
              if (
                await dialog(
                  "退出当前账号？",
                  [sub("停止此账号的自动同步并撤销当前会话，保留本地文件。")],
                  "退出账号",
                )
              )
                await mutate(() => api.Logout());
            },
            "link",
          ),
        ),
        row(
          "device",
          "设备",
          n("span", "setting-value", view.DeviceName || "此设备"),
        ),
      ),
    );
  if (prefTab === "通知") {
    const notification = section("通知");
    p.append(notification);
    void prefs
      .NotificationsAllowed()
      .then((ok) => {
        for (const [label, on, isIssues] of [
          ["需要处理时通知我", !view.MuteIssues, true],
          ["同步完成通知", view.NotifyDone, false],
        ] as const)
          notification.append(
            row(
              "bell",
              label,
              sw(label, on && ok, async (enable) => {
                if (enable && !ok && !(await prefs.EnableNotifications())) {
                  tell("系统未允许通知，仍可在「需要处理」查看。");
                  return;
                }
                await api.NotificationPolicy(
                  isIssues ? enable : !view.MuteIssues,
                  isIssues ? view.NotifyDone : enable,
                );
                await update();
              }),
            ),
          );
      })
      .catch((e) => notification.append(sub(errorText(e))));
  }
  if (prefTab === "诊断") {
    const l = libsSelected();
    p.append(
      section(
        "高级",
        row(
          "lock",
          "WebDAV 应用密码",
          btn(
            "在网页中管理",
            async () => {
              const libs = libraries();
              if (!libs.length) {
                tell("请先选择或创建一个资料库。");
                return;
              }
              const sel = n("select");
              sel.setAttribute("aria-label", "资料库");
              for (const x of libs) {
                const o = n("option", "", nameOf(x));
                o.value = x.ID;
                sel.append(o);
              }
              sel.value = l?.ID || libs[0].ID;
              if (
                await dialog(
                  "按资料库管理应用密码",
                  [sel, sub("将在系统浏览器中打开服务器网页，需要独立登录。")],
                  "打开网页",
                )
              )
                await api.AppPasswords(sel.value);
            },
            "",
            "external",
          ),
        ),
        row(
          "info",
          "诊断信息",
          btn("复制诊断信息", async () => {
            await Clipboard.SetText(
              `Filecloud Desktop ${view.Version}\n已加载资料库：${libraries().length}\n需要处理：${libraries().filter(attention).length}`,
            );
            tell("已复制诊断摘要（不含账号、路径或凭据）。");
          }),
        ),
        row(
          "info",
          "关于 Filecloud",
          btn(
            "版本信息",
            () =>
              dialog(
                "关于 Filecloud",
                [
                  line("桌面客户端版本", view.Version),
                  sub("本机同步使用随包的同版本 filecloud-client。"),
                ],
                "",
                { cancel: "关闭" },
              ),
            "bare",
            "chevron",
          ),
        ),
        row(
          "power",
          "结束后台运行",
          btn("退出应用", async () => {
            if (
              await dialog(
                "退出 Filecloud？",
                [sub("等待当前轮次完成后退出。仅关闭窗口可继续后台同步。")],
                "退出应用",
              )
            )
              await prefs.Quit();
          }),
        ),
      ),
    );
  }
  main.replaceChildren(p);
}
function libsSelected() {
  return libraries().find((l) => l.ID === selected) || libraries()[0];
}
function choose() {
  const libs = libraries().filter((l) => l.Phase !== "bound"), list = box("choices");
  let chosen = libs.find((l) => l.ID === selected) || libs[0];
  function appendChoice(l: LibraryView) {
    const b = btn(
      nameOf(l),
      () => {
        list.querySelector(".selected")?.classList.remove("selected");
        list.querySelector('[aria-pressed="true"]')?.setAttribute("aria-pressed", "false");
        chosen = l;
        selected = l.ID;
        b.classList.add("selected");
        b.setAttribute("aria-pressed", "true");
      },
      chosen === l ? "choice selected" : "choice",
    );
    b.setAttribute("aria-pressed", String(l === chosen));
    b.replaceChildren(
      icon("folder", "blue"),
      box("grow", n("strong", "", nameOf(l)), summary(l)),
    );
    list.append(b);
  }
  libs.forEach(appendChoice);
  if (!libs.length) list.append(sub("还没有可连接的资料库。"));
  observeCatalog(list, items => {
    const added = items.filter(l => l.Phase !== "bound");
    if (!added.length) return;
    list.querySelector(":scope > .sub")?.remove();
    chosen ??= added[0];
    next.disabled = false;
    added.forEach(appendChoice);
    void fillSummaries(list, true);
  });
  const next = btn(
    "继续",
    async () => {
      if (chosen && (await bindLibrary(chosen))) {
        selected = chosen.ID;
        page = "libraries";
        await update(true);
      }
    },
    "primary",
  );
  next.disabled = !chosen;
  main.replaceChildren(
    box(
      "wizard-host",
      wizard(
        "选择要同步的资料库",
        "选择要同步到本地的资料库。你也可以新建一个资料库用于分类存放文件。",
        ["选择资料库", "本机文件夹", "确认"],
        0,
        [
          list,
          btn(
            "新建资料库",
            () => mutate(() => createLibrary(view)),
            "link",
            "plus",
          ),
        ],
        [btn("取消", () => go("libraries")), next],
      ),
    ),
  );
  void fillSummaries(list, true);
}
let compactWindow: boolean | undefined;
function discoveryPage() {
  const pane = n('section', 'pane');
  main.replaceChildren(pane);
  function show(id: string, tab: string, path = '.', commit = '') {
    const library = libraries().find(l => l.ID === id);
    if (library) openDetail(library, tab, path, commit);
    else tell('资料库已更新，请刷新后重试。');
  }
  discover(pane, page, {
    async libraries() {
      let more = false;
      do {
        await api.Refresh(more);
        const snapshot = await api.Snapshot();
        if (!snapshot || !pane.isConnected) return [];
        view = snapshot;
        more = view.More;
      } while (more);
      return libraries().filter(l => l.Problem !== 'library_unavailable').map(l => ({id: l.ID, name: nameOf(l)}));
    },
    read: (id, commit, dir, offset) => api.Files(id, commit, dir, offset, 'name'),
    icon: file => icon(fileType(file.Name, file.Type).icon, 'blue'),
    thumbnail: file => api.Thumbnail(file.library.id, file.commit, file.Path),
    folder: file => {
      if (file.Path !== '.') void api.MarkFile(file.library.id, file.Path, 'visit').catch(() => {});
      show(file.library.id, '文件', file.Path, file.commit);
    },
    preview(file, items) {
      void showPreview(items.map(item => ({
        name: item.library.name + ' / ' + item.Path,
        size: item.Size,
        load() {
          void api.MarkFile(item.library.id, item.Path, 'visit').catch(() => {});
          return api.PreviewFile(item.library.id, item.commit, item.Path);
        },
      })), items.indexOf(file));
    },
    size: (id, commit) => api.DirectorySize(id, commit, '.'),
    space: api.Space,
    manage: lib => show(lib.id, '设置'),
  });
}

function render() {
  if (!view) return;
  document.querySelector(".session-warning")?.remove();
  const onboarding = !view.SignedIn || ["choose", "login"].includes(page);
  if (compactWindow !== undefined && compactWindow !== onboarding) {
    const width = onboarding ? 830 : 1440,
      height = onboarding ? 450 : 900;
    void Window.SetSize(
      Math.min(screen.availWidth, width),
      Math.min(screen.availHeight, height),
    )
      .then(() => Window.Center())
      .catch(() => {});
  }
  compactWindow = onboarding;
  sidebar.hidden = onboarding;
  main.classList.toggle("first-run", onboarding);
  if (view.LogoutPending) {
    main.replaceChildren(
      box(
        "wizard-host",
        wizard(
          "退出尚未完成",
          "本机已停止同步，远端注销尚未完成。",
          [],
          0,
          [],
          [
            btn("仅忘记本机会话", async () => {
              if (
                await dialog(
                  "仅清除本机会话？",
                  [sub("远端会话可能仍有效，本机将不再重试撤销。")],
                  "清除",
                )
              )
                await mutate(() => api.ForgetUnavailableSession());
            }),
            btn("重试注销", () => mutate(() => api.Logout()), "primary"),
          ],
        ),
      ),
    );
    return;
  }
  if (!view.SignedIn || page === "login") {
    const wasSignedIn = view.SignedIn,
      refreshBindings = libraries().filter(
        (l) => l.Phase === "bound" && l.Problem === "auth_required",
      );
    main.replaceChildren(
      login(
        view,
        async () => {
          let issue = "";
          for (const l of refreshBindings) {
            try {
              await api.RetryBinding(l.ID);
            } catch (e) {
              selected = l.ID;
              detailTab = "设置";
              page = "detail";
              issue =
                errorText(e) +
                " 原目录已保留。请先保存本地修改，再解除同步，选择「和已有文件夹同步」或选择新的空文件夹。";
              break;
            }
          }
          await update(true, (next) => {
            if (issue) return;
            page =
              !wasSignedIn &&
              !next.Libraries?.some((l) => l.Phase === "bound")
                ? "choose"
                : "libraries";
          });
          if (issue) tell(issue);
        },
        wasSignedIn ? () => go("settings") : undefined,
      ),
    );
    return;
  }
  if (page === "choose") {
    choose();
    return;
  }
  drawSidebar();
  updateSessionWarning();
  if (page === "conflicts") {
    const l = libsSelected(),
      pair = l?.Conflicts?.find((p) => p.Target === conflictTarget);
    if (l && pair)
      main.replaceChildren(
        compare(l, pair, async () => {
          page = "attention";
          await update(true);
        }),
      );
    else go("attention");
  } else if (['search','photos','storage'].includes(page)) discoveryPage();
  else if (page === "libraries") libraryPage();
  else if (page === "settings") settings();
  else if (page === "detail") {
    const l = libsSelected();
    if (l)
      main.replaceChildren(
        libraryDetail(
          l,
          detailTab,
          view,
          (t) => {
            detailTab = t;
          },
          () => go("libraries"),
          async () => {
            page = "libraries";
            await update(true);
          },
          detailLocation,
        ),
      );
    else go("libraries");
    detailLocation = undefined;
  } else activities();
}
async function update(force = false, onSnapshot?: (next: View) => void) {
  const next = await api.Snapshot();
  if (!next || (!force && (catalogRequest || view?.Revision === next.Revision))) return;
  const sessionChanged =
    !view ||
    view.SignedIn !== next.SignedIn ||
    view.LogoutPending !== next.LogoutPending;
  const notice = next.Notice !== view?.Notice ? next.Notice : "";
  const detail = main.querySelector(".detail-host");
  if (detail && !sessionChanged && !force) {
    const library = next.Libraries?.find((l) => l.ID === selected);
    if (library) detail.dispatchEvent(new CustomEvent("library-state", { detail: library }));
  }
  if (
    !force &&
    !sessionChanged &&
    (document.querySelector("dialog[open],details.row-menu[open]") ||
      document.activeElement?.matches("input,select"))
  )
    return;
  const filesChanged = page === "detail" && view && lastChange(next, selected) !== lastChange(view, selected);
  view = next;
  onSnapshot?.(next);
  if (!next.SignedIn) {
    selected = "";
    term = "";
    libTab = "全部";
    page = "libraries";
    sizes.clear();
  }
  if (
    force ||
    sessionChanged ||
    !["detail", "conflicts", "settings", "login", "choose", "search", "photos", "storage"].includes(page)
  ) {
    const focus = document.activeElement;
    const label = focus?.getAttribute("aria-label"),
      lib = focus?.closest<HTMLElement>("[data-library]")?.dataset.library;
    const syncToggleLibrary =
      page === "libraries" && focus?.matches(".sync-toggle:focus-visible")
        ? selected
        : null;
    const libraryScroll = !sessionChanged && !force && page === "libraries" ? main.querySelector(".library-pane")?.scrollTop : undefined;
    render();
    if (libraryScroll) main.querySelector(".library-pane")!.scrollTop = libraryScroll;
    if (!sessionChanged && syncToggleLibrary !== null) {
      if (page === "libraries" && selected === syncToggleLibrary)
        main
          .querySelector<HTMLButtonElement>(".sync-toggle")
          ?.focus({ preventScroll: true });
    } else if (!force && !sessionChanged && label) {
      const match = Array.from(
        document.querySelectorAll<HTMLElement>("[aria-label]"),
      ).find(
        (x) =>
          x.getAttribute("aria-label") === label &&
          x.closest<HTMLElement>("[data-library]")?.dataset.library === lib,
      );
      match?.focus({ preventScroll: true });
    }
  } else if (!sidebar.hidden) {
    if (filesChanged) detail?.dispatchEvent(new Event("library-synced"));
    drawSidebar();
    updateSessionWarning();
  }
  if (notice) tell(notice);
}
Events.On("attention", (e: { data: unknown }) => {
  if (!document.querySelector("dialog[open]")) {
    selected = String(e.data);
    go("attention");
  }
});
Events.On("navigate", (e: { data: unknown }) => {
  if (
    !document.querySelector("dialog[open]") &&
    ["attention", "activity", "settings"].includes(String(e.data))
  )
    go(String(e.data));
});
void update().catch(() => tell("无法连接桌面主进程。"));
setInterval(() => {
  if (document.visibilityState === "visible")
    void update().catch(() => tell("无法连接桌面主进程。"));
}, 1500);
