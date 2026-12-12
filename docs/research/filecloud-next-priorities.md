# Filecloud 下一步：长期同步与文件交付

调研于 2026-12-12，代码基线 `fa88db4`。以下是优先级建议，面向自托管的个人、家庭和小团队。排序依据是现有用户会遇到的阻碍、实测成本，以及能否复用现有实现。目标群体和验收数字是建议，尚未用用户调查验证。

**下一版先让用户把日常工作目录长期交给 Filecloud。** 第一件事是让失效的登录能在原目录恢复同步，第二件事是把小修改的处理成本从整库大小里分离出来。下一个面向新用户的功能是：从浏览器放入文件，发出一个只读链接，之后继续改稿也不会把新稿发给对方。

## 现在走到哪了

- [桌面客户端](../../desktop/README.md)已有本地和云端变动监听、选择性同步、已有目录合并、冲突副本、批量删除确认与本机补回。服务端有[不可变快照、条件发布和中断恢复](../design/architecture.md)，[安全恢复](../adr/0004-restore-history-with-a-forward-commit.md)向前发布新提交。优先保留这些行为。
- [Web 控制台](../design/web-console.md)能建库、搜索、预览、下载版本、删除和恢复。新建空库后，浏览器里缺直接上传、建文件夹、改名和移动的入口。带提交标识的[固定版本链接](../operations/deployment-and-client.md#启用网页入口)仍需所有者登录。[WebDAV](../acceptance/webdav-office.md)则已经能写，还有跨入口写锁。
- [最近正式版 v0.4.0](https://github.com/finalmaybe/filecloud/releases/tag/v0.4.0)已带三端桌面包。到本次基线有 [49 个后续提交](https://github.com/finalmaybe/filecloud/compare/v0.4.0...fa88db4)，包括桌面自动同步、选择性同步、TOTP 和 PostgreSQL。对用户而言，能从旧版顺利升级，才拿得到这批改进。

## 两个会影响日常使用的问题

### 1. 重新登录后，原工作目录可能仍然无法同步

用 `fa88db4` 构建服务端与 CLI，在 Linux/ext4 上用临时 SQLite 服务、同账号的两个独立设备 A/B 和不同会话复验。先让两端收敛，注销 A 的旧会话，再用同账号登录。按[刷新绑定凭据](../operations/deployment-and-client.md#刷新绑定凭据)的步骤重试原绑定：

| 操作 | 结果 |
|---|---|
| A 留有未同步编辑，云端未变 | 新凭据被拒，提示先运行同步 |
| A 文件恢复到原基线，B 发布新版本 | 新凭据被拒，提示原绑定和 Head 尚未收敛 |
| A 使用原绑定运行同步 | 旧凭据已失效，服务端返回 `Unauthorized` |

这是主动注销模拟的会话失效。正常[会话期限是 30 天](../../internal/auth/auth.go#L32)，[改密和两步验证变更](../operations/account-security.md)也会撤销会话。[桌面刷新](../../desktop/operations.go#L63)调用的也是 [`library bind`](../../internal/clientapp/library_client.go#L854)。现有保全流程要求另建目录、重新下载、人工合入编辑。这里的问题是恢复代价高，实测中原文件仍在。

**第一项开发任务：分开“确认我是谁”和“合并文件”。** 重登时核对原服务、账号、资料库、设备和工作目录身份；只换凭据，不推进同步基线、不清待办、不批准删除。随后走原同步或待办恢复流程。再补最近使用过的设备与会话列表、单独撤销入口。

验收：本机有改动、仅远端前进、两端改同一文件、待确认删除、发布结果未知时分别让会话失效。同账号重登后原地继续；同文件冲突保留两份，原需确认的操作仍需确认。其他账号不能接管。正常情形零次重新绑定、零次手工搬文件。

### 2. 网络只传变化，客户端仍在反复读取未改文件

本次实测：Ryzen 7 9700X、Linux/ext4、Go 1.27.4、`CGO_ENABLED=0`，客户端与 SQLite 服务端在同机，用回环 HTTP，关闭定时 GC。资料库只有 `note.txt` 和 `data.bin`。前者为 4 KiB 随机字节，后者每个 4 MiB 块用不同的 4 字节序号开头，其余填零，实际写入。每档先完成基线同步，随后运行 3 次无变化同步，再分别改写 `note.txt` 运行 3 次同步。计时包含 CLI 进程启动到 `library sync` 退出，取中位数，不含写测试文件。测量的是发布端，区别于已有的[单文件增量接收基线](../operations/performance-baseline.md#单文件增量接收整轮同步耗时)。

| 未改动的 `data.bin` | 无变化 | 只改 4 KiB |
|---:|---:|---:|
| 0 B | 9.2 ms | 42.3 ms |
| 256 MiB | 218.8 ms | 792.5 ms |
| 1 GiB | 842.9 ms | 3,005.7 ms |

另建临时服务复测 1 GiB 档。通过 Linux `/proc/<pid>/io` 的 `rchar`，在 CLI 退出后、父进程回收前读客户端计数，服务端取同期差值。无变化时客户端读取 2,048.20 MiB；只改 4 KiB 时，客户端读取 6,144.25 MiB、服务端读取 1,024.06 MiB。这是进程逻辑读取量，包含系统缓存命中，与实际磁盘读取量和网络传输量分开看。

- 客户端在[同步开始](../../internal/clientapp/library_sync.go#L113)和[发布前后](../../internal/clientapp/publication_lifecycle.go#L415)扫描，每轮扫描对普通文件[读两遍并比较摘要](../../internal/clientapp/worktree_scan.go#L368)。这解释了为什么 1 GiB 的无关文件会被读约 6 GiB。
- 服务端值得单独测一处交互：客户端对[整份快照协商缺失对象](../../internal/clientapp/library_client.go#L572)，[查重命中会更新对象时间以延长 GC 宽限期](../../internal/storage/objects.go#L256)，而[已校验块缓存](../../internal/library/block_verification.go#L44)要求时间戳不变。用命中率和重算字节数验证这个影响，保留宽限期及损坏检测。

**第二项开发任务：优先减少重复读。** 先在同一轮内复用有可靠文件身份和变化标记的校验结果，再评估跨轮复用。变更通知用来缩小检查范围，通知丢失、标记不可靠、目录替换或异常退出时回到完整检查。保留定期全扫、变更文件稳定性检查和发布前后的变化检测。

建议目标：同环境同数据预热后，1 GiB 档只改 4 KiB 的单端同步中位数低于 500 ms，无变化低于 100 ms。同步期间写入、内容改变但保留修改时间、漏通知、忽略规则变化及崩溃续跑都要通过原安全门禁。再用 10 万小文件和大文件混合库验证，不按上表外推。

## 同类项目给出的取舍

| 一手资料 | 借鉴的能力 | 在 Filecloud 的顺序 |
|---|---|---|
| Syncthing [扫描机制](https://docs.syncthing.net/users/syncing.html)、[同步方向](https://docs.syncthing.net/users/foldertypes.html) | 文件事件配合周期全扫，按变化决定重算；仅接收模式把本地改动留在本机 | 先解决重复读取。以后做共享资料库只读同步时，明确本地编辑如何保留和提示 |
| Nextcloud [设备管理](https://docs.nextcloud.com/server/latest/user_manual/en/session_management.html)、[网页文件操作](https://docs.nextcloud.com/server/latest/user_manual/en/files/access_webgui.html)、[分享](https://docs.nextcloud.com/server/latest/user_manual/en/files/sharing.html) | 单会话撤销，网页上传和整理文件，公开链接可设密码、到期、撤销，收件人可只上传 | 先让老设备重登后可用，再让临时设备只靠浏览器就能收发文件 |
| Seafile [资料库快照](https://help.seafile.com/file_folder_managing/library_history_and_snapshots/)、[共享与收件](https://help.seafile.com/sharing_collaboration/sharing_files_and_folders/) | 从整库历史定位文件；外链、收件链接、成员授权服务于不同需求 | 先做一次性交付，再做持续授权。用已发布快照固定交付版本 |
| [Seafile CE 部署](https://manual.seafile.com/latest/setup/setup_ce_by_docker/)、[Nextcloud All-in-One](https://github.com/nextcloud/all-in-one) | 项目提供标准部署路径，AIO 还提供备份、校验和整机恢复 | 先给单节点二进制配一条验证过的升级与恢复路径，之后提供官方 Compose 示例 |

## 交付顺序与边界

1. **下一版：长期同步。** 先做上述两项。发版前实际从 [v0.4.0 配置](https://github.com/finalmaybe/filecloud/blob/v0.4.0/docs/operations/deployment-and-client.md) 升级，写清 `--web-origin` / `--dav-origin` 到 `--site-url`、`/web/` 到 `/` 和 WebDAV 管理开关的变化。用原工作目录收发文件，按[运维说明](../operations/deployment-and-client.md#备份与恢复)在隔离环境还原元数据与内容对象，核对 Head 和样本文件。执行[三端发布门禁](../distribution.md#发布门禁)。[桌面预览记录](../acceptance/desktop-preview.md)提过目录替换用例，本次 Linux/ext4 单独运行该子用例 3 次均通过；本次范围未包含完整跨平台门禁。
2. **下一项新功能：浏览器上传与定版分享。** 先支持空库上传、建文件夹、改名和移动。复用 [WebDAV 已有的路径修改和发布能力](../../internal/library/dav.go)，沿用 Web 登录、写锁和版本检查。旧页面撞上新版本应提示重新核对。接着做单文件只读外链：固定到某次已发布提交的路径，可设密码、到期和撤销；接收者只拿到那一版。首版建议源版本不再可读取或源文件删除时失效，不延长历史保留期。验收：发出 A 版后改成 B，访客仍只看到 A；撤销后新请求被拒，不能浏览同目录或历史。
3. **有重复协作需求后：共享资料库。** 先向指定账号开放整库只读浏览，再做仅接收同步，最后做双向读写。不同所有者可以使用同一 [LibraryId](../../internal/storage/libraries.go#L103)；[发布校验](../../internal/library/head.go#L337)、[客户端合并](../../internal/clientapp/library_merge.go#L135)和[完整性检查](../../internal/storage/integrity.go#L245)目前都按提交作者等于所有者处理。读写共享前要区分所有者、实际操作者和提交作者，明确撤权后保留本地文件、停止后续访问。若主要需求只是从外部收材料，优先补仅上传、不可列目录、不可覆盖、有限额的收件链接。

先邀请少量自托管用户完成三个任务：从旧版升级并同步两个设备、离线编辑后重登、把指定版本交给没有账号的人。记录哪一步需要求助、是否需要重绑，以及收件人是偶尔取件还是持续一起改稿。用结果决定共享资料库和移动端谁先做。多节点、替换分块算法和在线办公套件暂缓：本次实测暴露的成本主要在未变文件的重复读取。
