# 资料库管理、链接与同步活动：Linux 验收

日期：2026-12-20。审查范围：`acf19d7..3eedeb2`，复测包含本次工作区修复。环境：Linux amd64、本机 ext4、Go 1.27.4、Node 26、SQLite、独立 PostgreSQL 16。使用临时账号、回环服务和一次性目录；产物为 `dev`，不发布版本。

## 代码与设计约束

依据：[Head 与发布](../../CONTEXT.md)、[架构](../design/architecture.md)、[Web 控制台](../design/web-console.md)、[HTTP 接口](../design/http-api.md)。

| 复现条件 | 修复与回归 |
|---|---|
| 校验收集目标后、链接落库前，原目录改名并重建同名目录，旧检查结果仍能用于签发 | 在写入语句中校验目标所属资料库的当前 Head 版本。对历史快照签发时，检查的是校验路径时读到的当前版本，而非要求历史版本等于当前版本。见 `TestWorkspaceLinksDoNotFollowRecreatedPaths`。 |
| 签发应用密码的请求在资料库删除前完成检查，删除后才写入凭据 | 插入时同时检查所有者和未删除状态。见 `TestWorkspaceLibraryRecoveryAndMarks`。 |
| 到期资料库的数据库记录已清理，磁盘对象因宽限期或中断仍在，下一轮不再枚举该库 | 在线 GC 补充磁盘上遗留的所有者和资料库目录，仍按实际执行时的活动、引用和宽限期重新制定计划。见 `TestOnlineGCResumesExpiredLibraryAfterRestart`。 |

## 功能与边界

依据：[操作说明](../operations/deployment-and-client.md#资料库管理与分享)、[桌面端验收标准](../design/desktop-client-prd.md#5-什么算交付成功)。

- 两个文件复用同一文件对象时，原下载进度可能缺少最后一项。修复后 `TestSyncProgressCompletesDuplicateDownloads` 收到 2/2，逻辑字节统计两份，网络字节只计一份。
- 收集请求原先把文件超限和并发繁忙都提示为提交失败。现分别返回 413 和 429，繁忙时附 `Retry-After`，需重新选择文件提交。实测 32 MiB 成功，多 1 字节被拒且 Head 和额度不变。5 个并发同名提交本轮有 1 个成功、4 个繁忙；仅余 1 份时 3 个并发请求只提交了 1 份。最终 100 份收集文件与原文件共 101 个不同名称，原文件内容不变；用尽后拒绝提交和续期。`TestWorkspaceCollectionOnlyAddsFiles` 还覆盖读取授权后、发布前撤销链接。
- `TestSyncRecoveryAfterLibraryDeletionDuringPublish` 在 A 已上传候选但尚未提交 Head 时删除资料库，B 离线并有本地修改。两端都报告 `library_unavailable`，恢复时 Head 与删除前一致，重试后两端原文件和新增文件一致。
- 浏览器实测上传预检首次 503 后重试成功，只发布一次；两项失败可批量重试。模拟服务端已成功发布、浏览器丢失最终响应，页面要求先检查列表，没有自动重放，搜索结果只有一份。

## 升级、恢复和原生运行

1. 用 `acf19d7` 服务端建立 SQLite v14、两个账号、两个设备绑定和已发布快照。停服备份后升级到 v15，旧登录会话与绑定继续可用。验证改名、分享固定版本、收集同名文件、收藏、跨账号隔离和已删除资料库。用旧程序打开升级前备份，核对原 Head。
2. 从整组 v15 备份恢复，原链接和密码仍可使用。执行 SQLite → PostgreSQL 16 预检和正式迁移，核对会话、分享、额度、收藏、资料库恢复和双设备同步。停服后将数据目录与 `pg_dump` 一起备份，恢复到另一空库并运行完整性检查及离线 GC 预检，2 个资料库、18 个对象、0 个问题。
3. 在 Ubuntu 24.04 容器安装、卸载 Deb，比较 Deb 与 AppImage 的 CLI 内容和 GUI Go build ID。AppImage 的 GUI 由打包脚本改写运行库搜索路径，按构建 ID 核对。
4. Linux 主机独立 KWin/Xwayland 虚拟显示运行 AppImage（解包运行模式）。第一轮用桌面工作空间和随包 CLI 预置测试绑定，目录选择器和密钥环使用测试替身。正常关窗后新写入文件，另一端收到相同字节；再次启动唤回同一 PID。
5. 第二轮使用全新配置，在 AppImage 窗口输入服务地址和测试账号，登录后从 GTK 系统目录选择器选中本地 ext4 空目录，确认同步。核对下载的 3 个文件，进入「浏览文件」，两次点击「大小」验证排序反转，搜索命中 1 项。隔离会话中系统凭据库不可用，客户端提示仅在内存中保留本次会话。
6. 让另一端离线并新增文件，通过 Web 删除资料库，再向桌面工作目录写入新文件。桌面端停止自动同步，原文件和两端未发布的文件均保留。Web 恢复后先核对原 Head，再让另一端上线，点击桌面端「立即重试」。同步活动显示成功，两端 5 个文件逐字节相同，随包 CLI 再次同步返回 `no_change`。最终联测实例完整性检查：3 个资料库、846 个对象、0 个问题。

## 自动检查

- `go test ./...`、`go vet ./...`、`scripts/acceptance-postgres.sh` 通过。PostgreSQL 验收使用隔离 Unix socket。
- `FILECLOUD_RUN_1B=1 go test ./internal/clientapp -run '^TestCrossPlatformAcceptanceMatrix$' -count=1 -timeout=30m -v` 修复前后均通过，复测输出 115 条验收记录。`scripts/acceptance-1c.sh` 通过，包括 1 万小文件、10 GiB 局部修改、默认 KDF 与 10 万项宽目录。之后调整了收集失败的 HTTP 状态和提示，另跑了全量 Go、PostgreSQL、Web 竞态及真实收集边界复测。
- `CGO_ENABLED=1 go test -race` 覆盖 auth、library、webconsole、storage、serverapp、客户端同步相关用例和桌面模块。桌面端另跑 `go vet`、TypeScript 构建和 `TestDesktopTwoDevices`。Web 7 项、桌面 4 项 Node 测试全部通过。

本轮只验收 Linux。未覆盖原生读屏、200% 缩放全流程，以及系统凭据库可用时的登录凭据持久化。
