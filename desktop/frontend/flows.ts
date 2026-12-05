import {
  api,
  box,
  btn,
  n,
  field,
  sub,
  section,
  icon,
  line,
  toggle,
  tell,
  errorText,
  errorCode,
  canOpenDocument,
  fileType,
  revealLabel,
  copy,
  dialog,
  type LibraryView,
  type Review,
  type View,
  menu,
  onDisk,
  bytes,
  date,
  type BindingCheck,
  type Conflict,
} from "./ui.js";
import { previewBody, showPreview } from "./preview.js";
import { selectionField } from "./selection.js";
import { retentionDefaultLabel, showRetentionDefaults } from "./retention.js";
import { Clipboard } from "/wails/runtime.js";
export function wizard(
  title: string,
  desc: string,
  steps: string[],
  step: number,
  body: HTMLElement[],
  actions: HTMLElement[],
  warning = false,
) {
  return box(
    "wizard",
    box("window-title", "Filecloud"),
    box(
      "wizard-grid",
      box(
        "wizard-intro",
        icon("folder", warning ? "orange" : "blue"),
        n("h2", "", title),
        sub(desc),
      ),
      box(
        "wizard-body",
        box(
          "steps",
          ...steps.map((s, i) =>
            box(i === step ? "current" : "", n("b", "", String(i + 1)), s),
          ),
        ),
        box("wizard-fields", ...body),
        box("actions end", ...actions),
      ),
    ),
  );
}
export function login(
  view: View,
  done: () => Promise<void>,
  back?: () => void,
) {
  const host = field("服务器地址", "url", view.Server),
    user = field("用户名", "text", view.Username),
    pass = field("密码", "password"),
    totp = field("认证器验证码"),
    device = field("设备名称", "text", view.DeviceName || "桌面客户端");
  host.input.placeholder = "https://cloud.example.com";
  user.input.autocomplete = "username";
  pass.input.autocomplete = "current-password";
  totp.input.autocomplete = "one-time-code";
  totp.input.inputMode = "numeric";
  totp.input.pattern = "[0-9]{6}";
  totp.input.maxLength = 6;
  for (const f of [host, user, pass, device, totp]) f.input.required = true;
  const eye = btn(
    "显示或隐藏密码",
    () => {
      pass.input.type = pass.input.type === "password" ? "text" : "password";
    },
    "bare",
    "eye",
    true,
  );
  pass.label.append(eye);
  const msg = n("p", "sub");
  msg.setAttribute("role", "status");
  const submit = n("button", "primary", "登录");
  submit.type = "submit";
  const form = n("form", "wizard-host");
  const connection = box("connection-status");
  let verified = "";
  let awaitingCode = false;
  const serverBack = back ? btn("返回", back) : undefined;
  const accountBack = btn("返回", () => serverStep());
  const totpBack = btn("返回账号登录", async () => {
    setBusy(true);
    try {
      await api.CancelLogin();
      accountStep();
    } catch (e) {
      feedback(errorText(e), true);
    } finally {
      setBusy(false);
    }
  });
  const setBusy = (busy: boolean) => {
    for (const button of [submit, accountBack, totpBack, serverBack])
      if (button) button.disabled = busy;
  };
  const feedback = (message: string, failed = false) => {
    msg.className = failed ? "feedback" : "sub";
    msg.textContent = message;
    msg.hidden = !message;
  };
  const serverStep = () => {
    verified = "";
    connection.replaceChildren();
    host.input.readOnly = false;
    pass.input.value = "";
    submit.textContent = "继续";
    form.replaceChildren(
      wizard(
        "连接你的 Filecloud",
        "输入服务器地址，检查服务连接后登录账号。",
        ["服务器", "账号"],
        0,
        [host.label, connection],
        [...(serverBack ? [serverBack] : []), submit],
      ),
    );
    host.input.focus();
  };
  const accountStep = () => {
    awaitingCode = false;
    totp.input.value = "";
    pass.input.type = "password";
    feedback("");
    connection.replaceChildren(icon("check", "green"), "服务连接正常");
    submit.textContent = "登录";
    host.input.readOnly = true;
    form.replaceChildren(
      wizard(
        "连接你的 Filecloud",
        "登录你的 Filecloud 服务器，以连接资料库并在本机同步文件。",
        ["服务器", "账号"],
        1,
        [host.label, connection, user.label, pass.label, device.label, msg],
        [accountBack, submit],
      ),
    );
    user.input.focus();
  };
  const totpStep = () => {
    awaitingCode = true;
    feedback("");
    submit.textContent = "验证并登录";
    form.replaceChildren(
      wizard(
        "两步验证",
        "输入认证器当前显示的 6 位验证码。",
        ["服务器", "账号", "两步验证"],
        2,
        [totp.label, msg],
        [totpBack, submit],
      ),
    );
    totp.input.focus();
  };
  serverStep();
  form.onsubmit = async (e) => {
    e.preventDefault();
    if (submit.disabled) return;
    setBusy(true);
    try {
      if (!verified) {
        const server = host.input.value.trim();
        host.input.readOnly = true;
        connection.textContent = "正在检查服务连接…";
        try {
          await api.CheckServer(server);
          verified = server;
          accountStep();
        } catch {
          host.input.readOnly = false;
          connection.textContent = "无法连接 Filecloud，请检查服务器地址后重试。";
          host.input.focus();
        }
        return;
      }
      feedback(awaitingCode ? "正在验证…" : "正在连接服务器…");
      if (awaitingCode) {
        const result = api.CompleteLogin(totp.input.value);
        totp.input.value = "";
        await result;
      } else {
        const result = api.StartLogin(verified, user.input.value, pass.input.value, device.input.value);
        pass.input.value = "";
        if (await result) {
          totpStep();
          return;
        }
      }
      await done();
    } catch (e) {
      if (errorCode(e) === "login_expired") accountStep();
      feedback(errorText(e), true);
      (awaitingCode ? totp.input : pass.input).focus();
    } finally {
      setBusy(false);
    }
  };
  return form;
}
export async function createLibrary(view: View) {
  const name = field("资料库名称"),
    trash = field("回收站保留天数", "number"),
    history = field("历史版本保留天数", "number");
  const trashDefault = n("span", "sub"),
    historyDefault = n("span", "sub");
  for (const [f, hint] of [
    [trash, trashDefault],
    [history, historyDefault],
  ] as const) {
    f.input.min = "1";
    f.input.max = "36500";
    f.input.placeholder = "留空则跟随服务器默认";
    f.label.append(hint);
  }
  showRetentionDefaults(view, (defaults) => {
    trashDefault.textContent = retentionDefaultLabel(defaults.TrashDays);
    historyDefault.textContent = retentionDefaultLabel(defaults.HistoryDays);
  });
  if (
    await dialog(
      "新建资料库",
      [name.label, trash.label, history.label],
      "创建",
      {
        valid: () =>
          Boolean(
            name.input.value.trim() &&
              trash.input.checkValidity() &&
              history.input.checkValidity(),
          ),
      },
    )
  ) {
    await api.CreateLibrary(
      name.input.value.trim(),
      Number(trash.input.value),
      Number(history.input.value),
    );
    return true;
  }
  return false;
}
export async function bindLibrary(l: LibraryView) {
  const state: { check?: BindingCheck } = {},
    location = n("span", "", "尚未选择"),
    checks = box("bind-checks"),
    consent = toggle("导入现有本地文件", false),
    merge = toggle("和已有文件夹同步", false);
  const steps = ["选择资料库", "本机文件夹", "确认"];
  const valid = () =>
    !!state.check &&
    (state.check.Empty ||
      (state.check.Merge
        ? merge.input.checked
        : !state.check.Published && consent.input.checked));
  let pickedPath = "";
  const resetCheck = () => {
    state.check = undefined;
    consent.input.checked = merge.input.checked = false;
    checks.replaceChildren();
    refresh();
  };
  const pick = btn("选择本地文件夹", async () => {
    resetCheck();
    pickedPath = "";
    location.classList.remove("selectable");
    location.textContent = "尚未选择";
    pickedPath = await api.PickDirectory(l.ID);
    if (!pickedPath) return;
    location.classList.add("selectable");
    location.textContent = pickedPath;
    await checkFolder();
  });
  const checkFolder = async () => {
    resetCheck();
    if (!pickedPath) return;
    checks.replaceChildren(sub("正在检查目录与资料库…"));
    try {
      const c = await api.CheckDirectory(l.ID);
      state.check = c;
      checks.replaceChildren(
        box(
          "metadata",
          icon("check", "green"),
          "本机 " + c.Filesystem + " 文件系统",
        ),
        box(
          "metadata",
          icon("check", "green"),
          c.Empty ? "同步范围内没有本地项目" : `${c.LocalItems} 个本地同步项目`,
        ),
        box("metadata", icon("check", "green"), "具备读写权限"),
      );
      if (c.Merge) {
        const m = c.Merge;
        checks.append(
          sub(
            m.Identical
              ? "本地文件夹和资料库一致，无需重新下载。"
              : "本地文件夹和资料库中的文件将合并。两边内容不同时，远端文件保留原名，本地内容保留为冲突文件。",
          ),
        );
        if (
          !m.Identical &&
          !m.Upload.Count &&
          !m.Download.Count &&
          !m.Conflict.Count
        )
          checks.append(sub("文件内容相同，将同步修改时间。"));
        for (const [label, group] of [
          ["上传", m.Upload],
          ["下载", m.Download],
          ["冲突文件", m.Conflict],
        ] as const) {
          if (!group.Count) continue;
          const rows = n(
            "details",
            "",
            n("summary", "", `${label} · ${group.Count} 项`),
          );
          for (const name of group.Paths || [])
            rows.append(n("p", "sub selectable", name));
          if (group.Count > (group.Paths?.length || 0))
            rows.append(sub("仅显示前 50 项。"));
          checks.append(rows);
        }
        checks.append(merge.label);
        pick.textContent = "选择其他文件夹";
      } else {
        checks.append(
          section(
            "同步该资料库",
            sub(
              c.Published
                ? "同步范围内的文件将下载到此文件夹。"
                : c.Empty
                  ? "当前范围内没有内容，将创建初始空版本。"
                  : "此文件夹 → 全新资料库。首次同步仅导入范围内的本地内容。",
            ),
          ),
        );
        if (!c.Empty) checks.append(consent.label);
        pick.textContent = "重新选择…";
      }
      refresh();
    } catch (e) {
      checks.replaceChildren(n("p", "feedback", errorText(e)));
      pick.textContent = "选择其他文件夹";
      refresh();
    }
  };
  const refresh = () => {
    const d = checks.closest("dialog");
    if (!d) return;
    d.querySelectorAll(".steps>div").forEach((s, i) =>
      s.classList.toggle("current", i === (state.check ? 2 : 1)),
    );
    d.querySelector(".wizard-intro h2")!.textContent = state.check?.Merge
      ? "和已有文件夹同步"
      : "同步该资料库";
    pick.setAttribute("aria-label", pick.textContent || "选择本地文件夹");
    checks.dispatchEvent(new Event("input", { bubbles: true }));
  };
  const body = [
    line("选定的资料库", icon("folder", "blue"), l.Name),
    selectionField(l, checkFolder),
    line("本地文件夹", location, pick),
    checks,
  ];
  const ok = await dialog("同步该资料库", body, "同步", {
    cancel: "上一步",
    valid,
    frame: (actions) =>
      wizard(
        "同步该资料库",
        "选择用于同步该资料库的本地文件夹。",
        steps,
        1,
        body,
        actions,
      ),
  });
  if (!ok || !state.check) return false;
  await api.Bind(
    l.ID,
    state.check.Path,
    !state.check.Empty &&
      (state.check.Merge ? merge.input.checked : consent.input.checked),
  );
  return true;
}
export async function unbind(l: LibraryView, reconnect = false) {
  if (
    await dialog(
      reconnect ? "解除旧绑定并重新连接？" : "解除同步？",
      [
        box(
          "inspector-head",
          icon("folder", "blue"),
          box(
            "",
            n("strong", "", l.Name),
            n("p", "sub selectable", l.Worktree),
          ),
        ),
        n("p", "", "本地文件和服务器中的资料库都会保留。"),
        sub(reconnect
          ? "解除后会让你选择文件夹。选空文件夹可重新下载；如果取消选择，资料库会保持未连接。"
          : "有未完成操作时，需要先完成当前任务。"),
      ],
      reconnect ? "解除并选择文件夹" : "解除同步",
    )
  ) {
    await api.Unbind(l.ID);
    return true;
  }
  return false;
}
function deletionList(review: Review, checked: HTMLInputElement) {
  const list = n("ul", "deletion-paths selectable"), info = sub("");
  info.setAttribute("role", "status");
  let offset = 0, nextOffset = 0, pageSize = 0;
  const prev = btn("上一页", () => show(offset - pageSize)),
    next = btn("下一页", () => show(nextOffset)),
    retry = btn("重试读取", () => show(offset));
  async function show(start: number) {
    offset = start;
    prev.disabled = next.disabled = checked.disabled = true;
    retry.hidden = true;
    checked.checked = false;
    checked.dispatchEvent(new Event("input", { bubbles: true }));
    list.replaceChildren();
    info.textContent = "正在读取影响清单…";
    try {
      const page = await api.DeletionPaths(review, start);
      if (!page.Paths?.length) {
        info.textContent = "旧版候选尚未保存路径。请点下方「重新检查」生成清单。";
        return;
      }
      if (start === 0) pageSize = page.Paths.length;
      nextOffset = page.NextOffset;
      list.append(...page.Paths.map((path) => n("li", "", path)));
      list.scrollTop = 0;
      info.textContent = `第 ${start + 1}–${start + page.Paths.length} 项，共 ${review.Deleted} 项`;
      prev.disabled = start === 0;
      next.disabled = nextOffset === 0;
      checked.disabled = false;
    } catch (e) {
      info.textContent = errorCode(e) === "stale_candidate"
        ? "删除候选已变化，请取消并重新打开「检查删除」。"
        : errorText(e);
      retry.hidden = errorCode(e) === "stale_candidate";
    }
  }
  void show(0);
  return section("受影响的文件和目录", info, list, box("tools", prev, next, retry));
}

export async function reviewDelete(l: LibraryView) {
  for (;;) {
    const v = await api.ReviewDeletion(l.ID);
    if (!v) return;
    const code = field(`输入上方 ${v.Candidate.length} 位确认码`),
      checked = toggle("我已核对本次删除范围", false);
    let recheck = false, undo = false;
    const recover = btn(v.UndoStarted ? "继续恢复" : "恢复到本机", () => {
      undo = true;
      recover.closest("dialog")?.close();
    }, "", "folder");
    const checkAgain = btn("重新检查", () => {
      recheck = true;
      checkAgain.closest("dialog")?.close();
    });
    const ok = await dialog(
      v.UndoStarted ? "继续恢复本地文件" : "检测到大量删除",
      [
        box(
          "inspector-head",
          icon("folder", "blue"),
          box(
            "",
            n("strong", "", l.Name),
            n("p", "sub selectable", v.Worktree),
          ),
        ),
        box(
          "group",
          line(
            `${v.UndoStarted ? "本次恢复" : "本次待删除"} ${v.Deleted} 项`,
            `本次比较 ${v.Tracked} 项` + (v.Tracked ? ` · ${((v.Deleted * 100) / v.Tracked).toFixed(1)}%` : ""),
          ),
        ),
        sub(v.UndoStarted
          ? "以下是本次恢复的路径。已经恢复的文件会保留，其他设备不受影响。"
          : "只统计本次同步比较的已跟踪路径，文件和目录各算一项。确认后才会把删除发布到资料库。"),
        deletionList(v, checked.input),
        section("误删了文件？", recover,
          sub(v.UndoStarted ? "恢复尚未完成，可从上次中断处继续。" : "从云端补回清单里的缺失文件和目录，保留本机已有文件。无需输入删除确认码。")),
        section(
          "请先核对本地文件夹",
          box("tools",
            btn("打开本地文件夹", () => api.OpenWorktree(l.ID), "", "folder"),
            ...(v.UndoStarted ? [] : [checkAgain]),
          ),
          ...(v.UndoStarted ? [] : [sub("修改忽略规则后可重新检查，无需输入确认码。")]),
        ),
        ...(v.UndoStarted ? [] : [section(
          "确认本次候选",
          box("path", n("code", "", v.Candidate), copy(v.Candidate)),
          code.label,
          checked.label,
        )]),
      ],
      v.UndoStarted ? "" : "确认本次删除",
      {
        danger: true,
        layout: "deletion-review",
        symbol: "shield",
        valid: () => code.input.value === v.Candidate && checked.input.checked,
      },
    );
    if (undo) {
      tell("正在从云端恢复文件…");
      await api.UndoDeletion(v);
      tell("已撤销本次删除，缺失项目已恢复到本机。");
      return;
    }
    if (!ok) {
      await api.CancelReview();
      if (!recheck) return;
      try {
        await api.RequestSync(l.ID);
      } catch (e) {
        if (errorCode(e) === "delete_confirmation") continue;
        if (errorCode(e) !== "stale_candidate") throw e;
      }
      tell("旧删除候选已撤销，未确认删除。");
      return;
    }
    try {
      await api.ConfirmDeletion(v);
      return;
    } catch (e) {
      if (errorCode(e) !== "stale_candidate") throw e;
      if (
        !(await dialog(
          "确认已失效",
          [
            line("资料库", l.Name),
            sub(
              "文件或删除候选已变化。重新同步检查后，再核对新的范围和确认码。",
            ),
          ],
          "重新核对",
        ))
      )
        return;
      const latest = await api.Snapshot();
      if (
        latest?.Libraries?.find((x) => x.ID === l.ID)?.Pending !==
        "delete-confirmation"
      ) {
        if (
          !(await dialog(
            "重新同步并检查？",
            [
              line("资料库", l.Name),
              sub(
                "旧候选已丢弃。开始新一轮正常同步会发布无需保护的变更；若再次触发删除保护，将先显示新候选。",
              ),
            ],
            "开始新一轮同步",
          ))
        )
          return;
        try {
          await api.RequestSync(l.ID);
          tell("本轮同步已完成，没有需要确认的删除候选。");
          return;
        } catch (e) {
          if (errorCode(e) !== "delete_confirmation") throw e;
        }
      }
    }
  }
}
export async function reviewRestore(l: LibraryView, commit = "", path = "") {
  for (;;) {
    try {
      const v = await api.PreviewRestore(l.ID, commit, path);
      if (!v) {
        tell(
          commit
            ? "当前内容已与所选版本一致，无需创建新版本。"
            : "当前没有待核对的恢复预览。",
        );
        return false;
      }
      commit = v.SourceCommit;
      path = v.SourcePath;
      const code = field("输入确认码");
      const ok = await dialog(
        "预览恢复结果",
        [
          line(
            "恢复位置",
            n("span", "selectable", l.Name + " / " + v.SourcePath),
          ),
          line("历史版本", n("span", "selectable", v.SourceCommit.slice(0, 12))),
          line("本机文件夹", n("span", "selectable", v.Worktree)),
          box(
            "metadata",
            icon("check", "green"),
            "预览以已同步的基线为准，确认时将重新核对。",
          ),
          sub(
            "确认后将历史内容恢复到原位置，发布一个新版本。历史目录中没有的当前项目会保留。",
          ),
          box(
            "group",
            line("新建", String(v.Created)),
            line("更新", String(v.Updated)),
            line("类型替换", String(v.Replaced)),
            line("将移除的子项目", String(v.Removed)),
            line("保留当前独有项", String(v.Preserved)),
          ),
          box("path", v.Candidate, copy(v.Candidate)),
          code.label,
        ],
        "确认并恢复",
        {
          valid: () => code.input.value === v.Candidate,
          layout: "review-sheet",
          symbol: "history",
        },
      );
      await api.FinishRestore(v, ok);
      if (ok) tell("恢复完成，已发布新的资料库版本。");
      return ok;
    } catch (e) {
      const code = errorCode(e);
      if (code !== "sync_first" && code !== "stale_candidate") throw e;
      const stale = code === "stale_candidate";
      if (
        !(await dialog(
          stale ? "预览已失效" : "需要先同步",
          [
            line("资料库", l.Name),
            line("恢复位置", path ? n("span", "selectable", path) : "原位置"),
            sub(
              "先同步本地、基线与远端，然后重新预览。新的候选需要再次输入确认码。",
            ),
          ],
          "先同步并重新预览",
        ))
      )
        return false;
      await api.RequestSync(l.ID);
    }
  }
}
export function compare(l: LibraryView, initial: Conflict, back: () => void) {
  const list = box("conflict-list"),
    panels = box("compare"),
    actions = box("actions"),
    pane = n(
      "section",
      "pane",
      box(
        "inspector-head",
        icon("shield", "blue"),
        box(
          "",
          n("h1", "", "已保留两个版本"),
          sub("原文件与本地冲突文件都已保存，同步可继续。"),
        ),
      ),
      list,
      panels,
      box(
        "metadata compare-note",
        icon("info"),
        "你可以在本地文件夹中整理两个文件，保存后的更改会在下一轮同步。",
      ),
      actions,
    );
  function select(pair: Conflict) {
    list.replaceChildren(
      ...(l.Conflicts || []).map((p) => {
        const b = btn(
          p.Source,
          () => select(p),
          "conflict-choice" + (p.Target === pair.Target ? " selected" : ""),
        );
        const parts = p.Source.split("/"),
          name = parts.pop()!,
          kind = fileType(name);
        b.setAttribute("aria-pressed", String(p.Target === pair.Target));
        b.replaceChildren(
          n("span", "selection-mark"),
          icon(kind.icon, kind.color),
          box(
            "grow",
            n("strong", "", name),
            sub([l.Name, ...parts].join(" / ")),
          ),
          box("status", icon("info", "blue"), "待整理"),
        );
        return b;
      }),
    );
    const bodies = [false, true].map((side) => {
      const name = side ? pair.Target : pair.Source;
      const body = box("preview", sub("正在读取…"));
      return {
        body,
        name,
        panel: section(
          side ? "本地冲突文件" : "资料库中的文件",
          sub(side ? "保留的本地修改 · 本机内容" : "保留原文件名 · 本机内容"),
          box(
            "file-panel-head",
            n("strong", "filename", name),
            menu("文件操作", [
              btn(
                "快速预览",
                () =>
                  showPreview([
                    { name, load: () => api.ConflictPreview(l.ID, pair, side) },
                  ]),
                "menu-link",
                "eye",
              ),
              btn(
                revealLabel(),
                () => api.RevealLocal(l.ID, name),
                "menu-link",
                "folder",
              ),
              btn(
                "复制文件路径",
                () => Clipboard.SetText(onDisk(l, name)),
                "menu-link",
                "copy",
              ),
            ]),
          ),
          body,
        ),
      };
    });
    panels.replaceChildren(...bodies.map((b) => b.panel));
    actions.replaceChildren(
      ...[false, true].map((side) =>
        btn(
          (canOpenDocument(side ? pair.Target : pair.Source)
            ? "打开"
            : "预览") + (side ? "冲突文件" : "原文件"),
          async () => {
            const name = side ? pair.Target : pair.Source;
            if (canOpenDocument(name)) {
              await api.OpenLocalDocument(l.ID, name);
              return;
            }
            await showPreview([
              { name, load: () => api.ConflictPreview(l.ID, pair, side) },
            ]);
          },
          "",
          "file",
        ),
      ),
      btn(
        revealLabel(),
        () => api.RevealLocal(l.ID, pair.Target),
        "primary",
        "folder",
      ),
      btn("标记已整理", async () => {
        await api.DismissConflict(l.ID, pair);
        back();
      }),
      btn("稍后处理", back),
    );
    void Promise.all([
      api.ConflictPreview(l.ID, pair, false),
      api.ConflictPreview(l.ID, pair, true),
    ])
      .then((values) => {
        const text = values.every((v) => v.Media === "text/plain");
        const lines = text ? values.map((v) => v.Content.split("\n")) : [];
        let start = 0,
          end = 0;
        if (text) {
          while (
            start < Math.min(lines[0].length, lines[1].length) &&
            lines[0][start] === lines[1][start]
          )
            start++;
          while (
            end < Math.min(lines[0].length, lines[1].length) - start &&
            lines[0].at(-1 - end) === lines[1].at(-1 - end)
          )
            end++;
        }
        bodies.forEach(({ body, name }, i) => {
          if (values[i].ModifiedAt)
            body.before(
              sub(date(values[i].ModifiedAt) + " · " + bytes(values[i].Size)),
            );
          if (!text) {
            body.replaceChildren(previewBody(values[i], name, true));
            return;
          }
          const from = Math.max(0, Math.min(start - 4, lines[i].length - 80));
          const preview = n("ol", "diff");
          preview.start = from + 1;
          lines[i]
            .slice(from, from + 80)
            .forEach((s, j) =>
              preview.append(
                n(
                  "li",
                  j + from >= start &&
                    j + from < lines[i].length - end &&
                    s !== lines[1 - i][j + from]
                    ? "changed"
                    : "",
                  s || " ",
                ),
              ),
            );
          body.replaceChildren(
            preview,
            sub("文本节选 · 可在本地文件夹中查看全文。"),
          );
        });
      })
      .catch((e) =>
        bodies.forEach((b) => b.body.replaceChildren(sub(errorText(e)))),
      );
  }
  select(initial);
  return pane;
}
