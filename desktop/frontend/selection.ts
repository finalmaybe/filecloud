import {
  api,
  box,
  btn,
  childPath,
  dialog,
  errorText,
  fileType,
  icon,
  line,
  load,
  n,
  parentPath,
  sub,
  tell,
  type LibraryView,
} from "./ui.js";
import type { Selection } from "./bindings/github.com/mingming-cn/filecloud/internal/syncignore/models.js";

function scopeLabel(scope: Selection) {
  if (Object.keys(scope.Paths || {}).length) return "部分文件和文件夹";
  return scope.Default ? "全部内容" : "未选择任何内容";
}

export function selectionField(
  library: LibraryView,
  onSaved?: () => Promise<void>,
) {
  const host = box("");
  load(host, async () => {
    let scope = await api.SyncSelection(library.ID);
    const summary = n("span", "", scopeLabel(scope));
    host.replaceChildren(
      line(
        "本机同步范围",
        summary,
        btn("选择内容…", async () => {
          const saved = await selectContent(library, scope);
          if (!saved) return;
          scope = saved;
          summary.textContent = scopeLabel(saved);
          if (onSaved) await onSaved();
          else tell("同步范围已保存，下一轮同步生效。");
        }),
      ),
    );
  });
  return host;
}

async function selectContent(library: LibraryView, scope: Selection) {
  let byDefault = scope.Default;
  const paths = new Map(Object.entries(scope.Paths || {}));
  const body = box("scope-picker"),
    browser = box("scope-browser");
  let anchor = "";
  let pageObserver: IntersectionObserver | undefined;

  function includes(path: string): boolean {
    while (path !== ".") {
      const value = paths.get(path);
      if (value !== undefined) return value;
      path = parentPath(path);
    }
    return byDefault;
  }

  function set(path: string, checked: boolean) {
    if (path === ".") {
      byDefault = checked;
      paths.clear();
    } else {
      for (const key of paths.keys()) {
        if (key === path || key.startsWith(path + "/")) paths.delete(key);
      }
      if (checked !== includes(parentPath(path))) paths.set(path, checked);
    }
    refreshChecks();
    if (manual.open) showRules();
  }

  function refreshChecks() {
    const mixed = new Set<string>();
    for (let path of paths.keys()) {
      while (path !== ".") {
        path = parentPath(path);
        if (mixed.has(path)) break;
        mixed.add(path);
      }
    }
    for (const input of body.querySelectorAll<HTMLInputElement>(
      "[data-scope-path]",
    )) {
      const path = input.dataset.scopePath!;
      input.indeterminate = mixed.has(path);
      input.checked = !input.indeterminate && includes(path);
    }
  }

  function checkbox(path: string, name: string, type: string) {
    const input = n("input");
    input.type = "checkbox";
    input.dataset.scopePath = path;
    input.onchange = () => set(path, input.checked);
    const kind = fileType(name, type);
    return n(
      "label",
      "scope-item",
      input,
      icon(kind.icon, kind.color),
      n("span", "", name),
    );
  }

  function browse(dir: string) {
    pageObserver?.disconnect();
    const list = box("scope-list"),
      footer = box("scope-footer");
    const heading = box("scope-location");
    if (dir !== ".")
      heading.append(
        btn("返回上一级", () => browse(parentPath(dir)), "bare", "back", true),
      );
    heading.append(
      dir === "." ? n("strong", "", "资料库根目录") : n("strong", "selectable", dir),
    );
    browser.replaceChildren(heading, list, footer);
    list.setAttribute("aria-label", "可选择的文件和文件夹");
    footer.setAttribute("aria-live", "polite");
    let nextOffset = 0;
    const observer = new IntersectionObserver(([entry]) => {
      if (entry.isIntersecting && nextOffset && list.isConnected) void page(nextOffset);
    }, { root: list, rootMargin: "0px 0px 120px 0px" });
    pageObserver = observer;

    async function page(offset: number) {
      observer.disconnect();
      nextOffset = 0;
      footer.replaceChildren(sub("正在读取云端目录…"));
      try {
        const data = await api.Files(library.ID, anchor, dir, offset, "name");
        if (!list.isConnected) return;
        anchor = data.CommitId;
        for (const entry of data.Entries || []) {
          const path = childPath(dir, entry.Name);
          const row = box("scope-row", checkbox(path, entry.Name, entry.Type));
          if (entry.Type === "Directory")
            row.append(
              btn(
                `打开文件夹：${entry.Name}`,
                () => browse(path),
                "bare",
                "chevron",
                true,
              ),
            );
          list.append(row);
        }
        refreshChecks();
        footer.replaceChildren();
        if (!list.childElementCount)
          footer.append(sub("这个云端目录还没有内容。"));
        nextOffset = data.NextOffset;
        if (nextOffset && list.lastElementChild) observer.observe(list.lastElementChild);
      } catch (e) {
        footer.replaceChildren(
          n("p", "sub selectable", errorText(e)),
          btn("重试", () => page(offset)),
        );
      }
    }
    void page(0);
  }

  const path = n("input");
  path.placeholder = "例如：项目/草稿";
  const addPath = (include: boolean) => {
    if (!path.value) {
      path.focus();
      return;
    }
    set(path.value, include);
    path.value = "";
  };
  const rulesList = box("scope-rules");
  function showRules() {
    rulesList.replaceChildren(
      ...Array.from(paths, ([name, included]) =>
        line(included ? "同步" : "跳过", n("span", "selectable", name)),
      ),
    );
  }
  const manual = n(
    "details",
    "scope-manual",
    n("summary", "", "查看规则或指定尚未上传的路径"),
    sub("填写相对于资料库的文件或文件夹路径，文件夹内新增的内容会沿用该选择。"),
    n("label", "field", n("span", "", "相对路径"), path),
    box(
      "actions",
      btn("加入同步", () => addPath(true)),
      btn("排除路径", () => addPath(false)),
    ),
    rulesList,
  );
  manual.ontoggle = () => { if (manual.open) showRules(); };
  body.append(
    box(
      "scope-row",
      checkbox(".", "整个资料库", "Directory"),
      btn("全不选", () => set(".", false), "bare"),
    ),
    browser,
    manual,
  );
  refreshChecks();
  browse(".");
  const selection = () => ({
    Default: byDefault,
    Paths: Object.fromEntries(paths),
  });
  const ok = await dialog(
    "选择同步内容",
    [
      sub(
        `${library.Name} · 仅对此设备生效。勾选文件夹会包含以后的新内容；取消勾选只停止上传和下载，已有副本会保留。`,
      ),
      body,
    ],
    "保存范围",
    {
      onAccept: () => api.SetSyncSelection(library.ID, selection()),
    },
  );
  pageObserver?.disconnect();
  return ok ? selection() : undefined;
}
