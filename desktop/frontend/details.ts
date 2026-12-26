import {
  api,
  n,
  box,
  btn,
  icon,
  tabs,
  sub,
  section,
  line,
  bytes,
  field,
  dialog,
  tell,
  errorText,
  load,
  type LibraryView,
  type View,
} from "./ui.js";
import { bindLibrary, unbind } from "./flows.js";
import { files } from "./files.js";
import { selectionField } from "./selection.js";
import { history } from "./history.js";
import { trash } from "./trash.js";
import {
  retentionDaysLabel,
  retentionDefaultLabel,
  showRetentionDefaults,
} from "./retention.js";
export const detailTabs = ["文件", "版本历史", "回收站", "设置"];
export function libraryDetail(
  l: LibraryView,
  initial: string,
  view: View,
  remember: (tab: string) => void,
  back: () => void,
  changed: () => Promise<void>,
  location?: {path:string; commit:string},
) {
  const root = box("detail-host");
  let filePage: HTMLElement | undefined;
  let refreshFiles: (() => Promise<void>) | undefined;
  let filesStale = false;
  let updateBinding: ((current: LibraryView) => void) | undefined;
  root.addEventListener("library-state", (event) => {
    const current = (event as CustomEvent<LibraryView>).detail;
    const phaseChanged = l.Phase !== current.Phase;
    l = current;
    if (phaseChanged && updateBinding) select("设置");
    else updateBinding?.(current);
  });
  const refresh = () => {
    filesStale = false;
    void refreshFiles?.().catch((err) => {
      filesStale = true;
      tell(errorText(err));
    });
  };
  root.addEventListener("library-synced", () => {
    if (filePage?.isConnected) refresh();
    else filesStale = true;
  });
  const select = (tab: string) => {
    remember(tab);
    updateBinding = undefined;
    if (tab === "文件" && filePage) {
      root.replaceChildren(filePage);
      if (filesStale) refresh();
      return;
    }
    const main = n("section", "pane"),
      inside = box("detail-body"),
      side = n("aside", "inspector"),
      page = box("workspace", main, side),
      bar = box("toolbar");
    side.hidden = true;
    if (tab === "文件") main.append(bar);
    else {
      main.append(
        box(
          "detail-heading",
          n("h1", "identity", icon("folder", "blue"), l.Name),
        ),
      );
      if (tab === "版本历史")
        main.append(
          box(
            "crumb history-crumb",
            btn("返回资料库", back, "bare", "home", true),
            icon("chevron"),
            tab,
          ),
        );
    }
    main.append(tabs(detailTabs, tab, select), inside);
    root.replaceChildren(page);
    if (tab === "文件") {
      filePage = page;
      filesStale = false;
      refreshFiles = files(l, inside, side, bar, back, location);
      location = undefined;
    } else if (tab === "版本历史")
      history(l, inside, view.DeviceName, () => {
        filePage = undefined;
      });
    else if (tab === "回收站")
      trash(l, inside, side, () => {
        filePage = undefined;
      });
    else updateBinding = retention(l, inside, view, changed);
  };
  select(initial);
  return root;
}

function period(label: string, days: number) {
  const select = n("select"),
    custom = field("自定义天数", "number"),
    wrap = box("period"),
    hint = sub("");
  custom.input.min = "1";
  custom.input.max = "36500";
  custom.input.required = true;
  for (const d of [
    0,
    ...new Set(
      [7, 30, 60, 90, 180, 365, ...(days > 0 ? [days] : [])].sort(
        (a, b) => a - b,
      ),
    ),
    -2,
  ]) {
    const o = n(
      "option",
      "",
      d === 0 ? "跟随服务器默认" : d === -2 ? "自定义…" : `${d} 天`,
    );
    o.value = String(d);
    select.append(o);
  }
  select.value = String(Math.max(0, days));
  select.setAttribute("aria-label", label);
  custom.label.hidden = true;
  select.onchange = () => {
    custom.label.hidden = select.value !== "-2";
    if (!custom.label.hidden) custom.input.focus();
  };
  wrap.append(line(label, select), custom.label, hint);
  return {
    wrap,
    select,
    hint,
    value: () =>
      Number(select.value === "-2" ? custom.input.value : select.value),
    valid: () => select.value !== "-2" || custom.input.reportValidity(),
  };
}
function retention(
  l: LibraryView,
  host: HTMLElement,
  v: View,
  changed: () => Promise<void>,
) {
  const policy = section("资料库保留设置");
  const bound = l.Phase === "bound";
  let updateBinding = (_current: LibraryView) => {};
  const binding = section(
    "资料库同步",
    line(
      "本机位置",
      l.Worktree ? n("span", "selectable", l.Worktree) : "尚未连接",
    ),
  );
  const actions = box("actions");
  if (bound) {
    actions.append(
      btn("打开本地文件夹", () => api.OpenWorktree(l.ID), "", "folder"),
      btn("刷新绑定凭据", async () => {
        await api.RetryBinding(l.ID);
        tell("绑定凭据已刷新。");
      }),
    );
    const remove = btn("解除同步", async () => {
      if (await unbind(l)) await changed();
    });
    const hint = sub("有未完成操作，请先完成当前任务，再解除同步。");
    updateBinding = (current) => {
      remove.disabled = current.Running || current.Pending !== "none";
      hint.hidden = !remove.disabled;
    };
    updateBinding(l);
    actions.append(remove);
    binding.append(selectionField(l), actions, hint);
  } else
    binding.append(
      btn(
        l.Phase === "binding" ? "继续同步" : "同步该资料库",
        async () => {
          if (l.Phase === "binding") {
            await api.RetryBinding(l.ID);
            await changed();
          } else if (await bindLibrary(l)) await changed();
        },
        "",
        "folder",
      ),
    );
  host.append(
    binding,
    policy,
    section(
      "高级",
      line(
        "WebDAV 应用密码",
        btn("在网页中管理", () => api.AppPasswords(l.ID), "", "external"),
      ),
    ),
  );
  const form = box("retention-settings");
  policy.append(form);
  const show = async () => {
    const p = await api.LibraryInfo(l.ID),
      trash = period("回收站保留时间", p.TrashDays),
      hist = period("历史版本保留时间", p.HistoryDays);
    let historyDefault = 0;
    showRetentionDefaults(v, (defaults) => {
      historyDefault = defaults.HistoryDays;
      trash.hint.textContent = retentionDefaultLabel(defaults.TrashDays);
      hist.hint.textContent = retentionDefaultLabel(historyDefault);
    });
    const permanent = btn(
      "永久保留历史",
      () => {
        const on = permanent.getAttribute("aria-checked") !== "true";
        permanent.setAttribute("aria-checked", String(on));
        hist.select.disabled = on;
        hist.wrap.querySelectorAll("input").forEach((i) => (i.disabled = on));
      },
      "switch",
    );
    permanent.textContent = "";
    permanent.setAttribute("role", "switch");
    permanent.setAttribute("aria-checked", String(p.HistoryDays === -1));
    hist.select.disabled = p.HistoryDays === -1;
    form.replaceChildren(
      trash.wrap,
      hist.wrap,
      line("永久保留历史", permanent),
      box(
        "actions end",
        btn(
          "保存更改",
          async () => {
            if (!trash.valid() || !hist.valid()) return;
            const next = {
                TrashDays: trash.value(),
                HistoryDays:
                  permanent.getAttribute("aria-checked") === "true"
                    ? -1
                    : hist.value(),
              },
              impact = await api.Retention(l.ID, next, false, "");
            const days = (d: number) =>
              retentionDaysLabel(d || historyDefault);
            if (
              impact.Token &&
              !(await dialog(
                "缩短历史保留时间",
                [
                  line("资料库", l.Name),
                  line(
                    "历史保留期",
                    days(p.HistoryDays) + " → " + days(next.HistoryDays),
                  ),
                  line("预计过期快照", String(impact.Count)),
                  line("相关独占内容", bytes(impact.Bytes)),
                  line("受影响的已恢复记录", String(impact.RestoredRecords)),
                  sub("到期历史内容将无法恢复，清理会在后台运行。"),
                ],
                "确认更改",
              ))
            )
              return;
            await api.Retention(l.ID, next, true, impact.Token);
            tell("保留设置已保存。");
            load(form, show);
          },
          "primary",
        ),
      ),
    );
  };
  load(form, show);
  return updateBinding;
}
