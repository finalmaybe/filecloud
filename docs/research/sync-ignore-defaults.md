# 桌面同步的默认忽略规则调研

核对日期：2026-11-29。比较的是 Nextcloud Desktop 的全局 `sync-exclude.lst` 和 `haiwen/seafile` 同步守护进程的内置 `ignore_table`，不把图形界面、服务端或用户自定义规则混进对照。下文列出的 14 条规则已用于 Filecloud Desktop；上游规则只作对照。

## 官方原始证据

- **Nextcloud Desktop**，固定提交 `7a947964ba35d7096195777ac2b834565fe57c91`：[完整 `sync-exclude.lst`（raw）](https://raw.githubusercontent.com/nextcloud/desktop/7a947964ba35d7096195777ac2b834565fe57c91/sync-exclude.lst)、[规则解析器 `csync_exclude.cpp`](https://github.com/nextcloud/desktop/blob/7a947964ba35d7096195777ac2b834565fe57c91/src/csync/csync_exclude.cpp#L733-L824)。另抽查发布版 [`v33.0.0`（raw）](https://raw.githubusercontent.com/nextcloud/desktop/v33.0.0/sync-exclude.lst)，前缀结论相同。
- **Seafile daemon**，固定提交 `5826a1330038420204ddde57973f575cff9184ea`：[完整 `daemon/repo-mgr.c`（raw）](https://raw.githubusercontent.com/haiwen/seafile/5826a1330038420204ddde57973f575cff9184ea/daemon/repo-mgr.c)、[`ignore_table` 原表](https://github.com/haiwen/seafile/blob/5826a1330038420204ddde57973f575cff9184ea/daemon/repo-mgr.c#L68-L81)、[Office 表初始化](https://github.com/haiwen/seafile/blob/5826a1330038420204ddde57973f575cff9184ea/daemon/repo-mgr.c#L7020-L7032)和 [`should_ignore()`](https://github.com/haiwen/seafile/blob/5826a1330038420204ddde57973f575cff9184ea/daemon/repo-mgr.c#L1469-L1514)。

## 实际交集与差异

| 范围 | 核对结果 |
| --- | --- |
| 两张主表都匹配的名称模式 | `*~`、`._*`、`.DS_Store`、`Thumbs.db`。后两项在 Nextcloud 原文分别写作 `].DS_Store`、`]Thumbs.db`，行为不完全相同。 |
| 只在 Seafile 主表中列出的模式 | `*.sbak`（Seafile 自己的备份）、`#*#`（Emacs 临时文件）。这是原表剩余两项；Nextcloud 的 `*.sb-*` 不是 `*.sbak`。 |
| 只在 Nextcloud 清单中列出的模式（举例） | `].ds_store`、`]photothumb.db`、`].Trashes`、`].Trash-*`、`System Volume Information`、`.Spotlight-V100`、`*.part`、`*.filepart`、`*.crdownload`、`.stfolder`。原文是 `.Trashes` 和 `.Trash-*` 两个名称模式，不是 `.Trash*`。 |
| Office 临时文件交集（单独计） | Nextcloud 清单的 `~$*` 与 Seafile Office 表的 `~$*` 相同；Nextcloud 的 `~*.tmp` 只是 Seafile `*.tmp` 的子集；Nextcloud 的 `.~lock.*` 与 Seafile 的 `.~lock*#`、`.~*` 有交集，不能当成等价规则。Seafile 仅在 `!sync_extra_temp_file` 时应用 Office 表；[读取该开关](https://github.com/haiwen/seafile/blob/5826a1330038420204ddde57973f575cff9184ea/daemon/seafile-session.c#L394-L395)时，[未设值为 `false`](https://github.com/haiwen/seafile/blob/5826a1330038420204ddde57973f575cff9184ea/daemon/seafile-config.c#L69-L82)。 |

## 不能原样搬用的语义

- **前缀是 `]`，不是 `%`。** 核对的 Nextcloud 清单没有 `%` 前缀行，解析器把行首 `]` 识别为 `EXCLUDE_AND_REMOVE`（排除且允许清理）。Filecloud 没有这一标记，两种字符照抄都会成为名称模式的一部分。`]Icon\r*` 中的 `\r` 在 Nextcloud 会[展开为回车](https://github.com/nextcloud/desktop/blob/7a947964ba35d7096195777ac2b834565fe57c91/src/csync/csync_exclude.cpp#L34-L69)，也不是可移植的名称规则。
- **目录与层级。** Nextcloud 用末尾 `/` 指定只匹配目录，也能表达相对路径；上述卷元数据条目在原清单里并未限定卷根。Seafile 内置表用 GLib 模式匹配[每段名称](https://github.com/haiwen/seafile/blob/5826a1330038420204ddde57973f575cff9184ea/daemon/repo-mgr.c#L2487-L2508)，不同于用户的 `seafile-ignore.txt`。Filecloud 的[名称规则](../../internal/syncignore/rules.go#L54-L80)使用 Go `path.Match`，不能区分文件和目录，也不能限定工作目录根或卷根。匹配任意层级的目录会跳过整棵子树，不能把卷元数据目录名直接当成安全默认值。
- **大小写。** Nextcloud 将[模式设为不区分大小写](https://github.com/nextcloud/desktop/blob/7a947964ba35d7096195777ac2b834565fe57c91/src/csync/csync_exclude.cpp#L906-L909)的条件默认在 [Windows/macOS](https://github.com/nextcloud/desktop/blob/7a947964ba35d7096195777ac2b834565fe57c91/src/common/utility.cpp#L235-L247)成立。Seafile 内置表按原样编译为 `GPatternSpec`，不折叠大小写；Filecloud 的 `path.Match` 同样区分大小写，不跟随磁盘行为。`.DS_Store` 不匹配 `.ds_store`；`Thumbs.db` 不匹配 `thumbs.db`，后者也不是这两张原表中的单独条目。

## Filecloud Desktop 默认规则

未保存过配置时，本机所有资料库使用以下规则，其他隐藏文件照常同步。用户可以在[桌面「同步忽略规则」](../../desktop/frontend/app.ts#L646-L663)中增删、替换或清空列表；保存后以用户配置为准。

```text
.DS_Store
.ds_store
[Tt]humbs.db
[Dd]esktop.ini
~$*
.~lock.*#
.~*.doc
.~*.docx
.~*.xls
.~*.xlsx
~*.tmp
*.crdownload
.fuse_hidden*
.filecloud-download-*
```

`[Tt]humbs.db` 和 `[Dd]esktop.ini` 覆盖 Windows 缩略图缓存、目录显示配置的常见大小写；Nextcloud 还在[清单之外单独匹配 `desktop.ini`](https://github.com/nextcloud/desktop/blob/v35.0.4/src/csync/csync_exclude.cpp#L200-L204)。`~$*` 和 `.~lock.*#` 针对 Office / LibreOffice 锁文件。[Seafile v9.0.22 的锁文件识别代码](https://github.com/haiwen/seafile/blob/v9.0.22/daemon/repo-mgr.c#L4011-L4026)用 `.~abc.docx` 举例说明 WPS 锁文件命名；为覆盖 WPS 文字和表格的锁文件，Filecloud 新增的四条 `.~` 规则仅匹配 `.doc`、`.docx`、`.xls`、`.xlsx` 扩展名，不采用宽泛的 `.~*`。`~*.tmp` 覆盖 `~WRL0001.tmp` 这类临时文件，而不跳过全部 `.tmp`。`.fuse_hidden*` 沿用 Nextcloud 清单中的 FUSE 临时名称。Chromium [源码](https://chromium.googlesource.com/chromium/src/+/3499b4fc48f4bcf2dba489cf72b177bbd64c0953/chrome/browser/download/download_target_determiner.cc#1152)确认 `.crdownload` 用于下载中间文件。Filecloud 桌面端[把下载暂存到目标目录](../../desktop/catalog.go#L315-L334)，完成后才改为最终名称；`.filecloud-download-*` 可避免在保存到工作目录时同步暂存文件。不要加入 `.filecloud-internal-*`：那是[同步引擎操作日志管理的保留名称](../../internal/clientapp/library_ignore.go#L19-L22)，不由用户规则处置。

**仅按需选用，不作默认：** `*~` 也会匹配用户保留的备份，`*.part` 也可能是完整的分卷或零件文件。若确认任意层级的同名目录都能跳过，可单独选 `.Trashes` 或 `.Trash-*`；不要扩大为会吞掉 `.TrashNotes` 等名称的 `.Trash*`。如只想忽略卷根的 `System Volume Information`、`.Spotlight-V100` 等，本项目现有规则无法准确表达，宁可不加。也不要默认忽略 `._*`：[Apple 的 Finder 文档](https://developer.apple.com/library/archive/documentation/MacOSX/Conceptual/BPFileSystem/Articles/FilesAndFinder.html)说明点下划线伴随文件可保存资源叉和 Finder 属性；跳过同步可能使其他设备无法还原这些元数据。
