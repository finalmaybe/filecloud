# 第一阶段验收规范

状态：第一阶段验收基线。所有使用活动绑定并宣称稳定、收敛或恢复完成的端到端同步场景，必须记录平台、文件系统、服务端 Head、客户端 Sync Base、工作树快照和对象存储可达性。预期拒绝的场景记录 Head、Sync Base、工作树和内部路径未被错误推进；服务端故障场景记录旧 Head 的完整可读性；HTTP、对象向量和资源限制测试执行各自的专项 Oracle，不伪造不适用的客户端状态。只检查命令退出码不足以通过验收。

## 通用 Oracle

每个已收敛场景结束后执行：

1. 重算工作树规范快照，确认稳定客户端的快照等于其 Sync Base Root。
2. 读取服务端 Head，确认稳定客户端 Sync Base 等于 Head。
3. 从 Head 遍历当前 Root 和首次引入历史的 parent 子图，确认对象存在、类型正确且摘要匹配。
4. 确认所有场景输入内容至少存在于 Head 可达历史、可见冲突副本或 journal 恢复路径之一。
5. 确认不存在未登记的 `.filecloud-internal-` 路径。

## 对象测试向量

所有平台必须生成完全相同的规范字节和 ObjectId：

| 向量 | 输入 |
|---|---|
| 空文件 | Blocks 为空、Size 为 `"0"` |
| 最小文件 | 1 byte |
| 尾块边界 | `4 MiB - 1` |
| 完整块 | `4 MiB` |
| 两个块 | `4 MiB + 1` |
| Unicode | Unicode 17.0 NFC/NFD 输入、大小写折叠碰撞（含 Beria Erfe 大小写字母） |
| UUID | 规范小写通过，大写/无连字符拒绝 |
| JSON | key 顺序变化得到同一规范字节；对象/请求中的重复 key、浮点和未知字段拒绝 |

## HTTP wire contract

使用原始 HTTP 请求逐项断言状态、header 和 body：

- CreateSession、CreateLibrary、CheckObjects、PutMetadataObject、PutBlock 和 UpdateLibraryHead 超过各自正文/对象上限时返回 `413/3005`，不进入 JSON 大对象分配、KDF 或最终对象写入。
- PutBlock 缺少/非法 Content-Length、零长度返回 InvalidArgument；大于 4 MiB 返回 PayloadTooLarge。File 引用非尾部短 block 时拒绝 Head，旧 Head 不变。
- 所有 `401` 携带 `WWW-Authenticate: Bearer`；会话成功响应携带 `Cache-Control: no-store`。
- CreateLibrary 首次返回 201；相同 ID/Name 重放返回 200；同 ID 不同 Name 返回 409/ObjectConflict。
- Head 缺少 `If-Match` 返回 428；弱 ETag、列表、`*` 和非法语法返回 400；旧强 ETag 返回 412 和当前 Head。
- `If-None-Match` 命中返回 304 空正文；注销返回 204 空正文。
- Object GET 返回规范对象字节而非 envelope，并携带强 ObjectId ETag；错误仍返回 JSON envelope。
- PageToken 不透明且分页稳定；非法和过期 token 返回 InvalidArgument。
- 服务端响应增加未知可选字段时，`/v1` 客户端必须忽略；客户端请求及对象中的未知字段仍拒绝。
- RetCode、Message 与文档列出的 HTTP 状态组合逐项锁定，错误响应不包含内部路径、SQL 或凭据。

## 首次绑定

| 场景 | 操作 | Oracle |
|---|---|---|
| 双空 | 空目录绑定空 Head | 发布引用规范空 Directory 的初始 Commit；两端 Base 等于 Head |
| 本地导入 | 非空目录绑定空 Head并确认 | 所有本地内容可达，parent 为初始空 Commit |
| 远端 checkout | 空目录绑定非空 Head | 本地完整等于远端，不产生新提交 |
| 双非空 | 非空目录绑定非空 Head且无 Base | 拒绝，双方均不变化 |
| 重复绑定 | 同一路径或同资料库再次绑定 | 幂等或明确冲突，不创建第二个活动绑定 |
| 换目录 | 未解除旧绑定就绑定新目录 | 拒绝 |

## 同步与合并

| 场景 | 操作 | Oracle |
|---|---|---|
| 不同文件 | 两端离线修改同目录不同文件 | 递归合并后同时保留两项，不产生整目录冲突；新 DirectoryId 和 max(Local,Remote) mtime 在所有客户端一致 |
| 同一文件 | 两端离线写入不同内容 | 远端保留原路径，本地成为确定命名冲突副本 |
| 删除/修改 | 一端删除，另一端修改 | 修改内容存在于原路径或冲突副本 |
| 目录删除/修改 | 一端删除目录，另一端修改子项 | 修改侧完整子树保存到冲突目录 |
| 类型互换 | 文件和目录并发占用同一路径 | 远端类型留原路径，本地完整对象/子树进入冲突路径 |
| mtime-only | 单侧及双侧只修改 mtime | 按确定规则收敛，不反复生成提交 |
| 连续竞争 | CAS 前两次被其他客户端推进 Head | 每次使用上次 Expected Head 重新设 Base，不制造虚假冲突 |
| pending 祖先 | CAS 响应丢失后其他客户端再发布 | 识别 pending Commit 为当前 Head 祖先，不重复发布本地变化 |

删除/修改与类型冲突按上表处理：Remote 类型或删除占原路径，Local 完整对象或子树进入确定冲突路径；目录副本必须包含嵌套文件、空目录和规范 mtime。冲突 leaf 在 UTF-8 边界截短并覆盖 239/240/241 bytes、exact 1024-byte path、ordinal `9→10`/`99→100`、reserved/trailing name 与 case-fold 占用。原父路径无法容纳或运行时 normal ordinal 耗尽时，公开同步矩阵覆盖根冲突目录 absent、exact Directory 复用、exact File 碰撞、case-fold alias 与并发 alias、root ordinal 9999 耗尽、多个同 basename 请求，以及 File/Directory lineage 与 inode 保留；leaf ordinal 9999 由确定性合并器边界测试覆盖。运行时跨父转换还覆盖 root create、Intent、rename、两侧父同步和 Completed 后重启。初次 merge、连续 HeadConflict 和 pending/CAS replay 必须生成相同名称、DirectoryId 与 CommitId；重复同步不新增 Commit。

mtime 固定向量覆盖同 FileId 取规范 UTC 最大值、DirectoryId 仅复用 Local/Remote 时取该侧值、两侧相同或新合成时取最大值；同一整秒内不同实际纳秒且内容不变不生成新对象或 Commit，保留 mtime 的字节变化仍发布新 FileId。结构目录冲突复用逐文件 promotion；统一 1B 矩阵在 Linux/ext4、macOS/APFS 和 Windows/NTFS 上对 Intent、action、父目录同步和 Completed 等可执行持久阶段执行进程崩溃重启测试。需要物理共存大小写别名的 relocation 场景只在大小写敏感文件系统执行；大小写不敏感 APFS/NTFS 的精确跳过必须由同次门禁的文件系统原语证明补位。该结论不覆盖物理断电、控制器缓存或硬件故障。

## 扫描竞态

- 文件读取中改写、truncate、替换 inode、保留 mtime 的同大小改写：可观察变化必须导致重试或整轮失败。
- Linux/ext4 保持同一份可写 `mmap`，连续改写同一页，每次写完即同步：另一台设备每轮都要读到新字节。
- 模拟本地文件与旧缓存时间戳一致但内容已变，另一端同时发布同文件修改：单文件替换和整树落盘都要保留两个版本，原路径为远端版本，本地改动进入冲突副本。
- 本机缓存清理遇到待办时推迟；另一连接在清理计划生成后登记了新落盘任务时停止删除。之后清理只移除失去引用的对象。
- 同一目录在枚举期间创建、删除和 rename：两次规范枚举不一致时整轮失败。
- 第一个文件完成读取后、全树扫描结束前再修改它：最终验证遍历必须发现变化并丢弃整轮。
- 已跟踪文件变为 symlink/reparse point，或目录变得不可读：不得发布为删除。
- 持续写入超过重试预算：命令明确失败，Head 和 Sync Base 不变。
- 持有旧 fd 并在 checkout 后继续写：记录 ext4/APFS/NTFS 的实际行为；超出第一阶段强保证时必须保留文档化警告，不能声称绝对无损。
- checkout 每一步前把父目录替换为 symlink/reparse point 或不同 inode：必须失败，且不得在工作目录根句柄之外创建、改名或删除路径。

## 故障注入

对每个 checkout 文件系统动作，在以下位置强制终止客户端并重启：

1. journal Intent 已 INSERT、事务 COMMIT 前（非持久边界）。
2. Intent COMMIT 返回后、文件系统动作前（持久边界）。
3. create 的 `mkdir/open(O_EXCL)` 成功后、identity UPDATE 前（`between_create_identity`）；重启必须把未知 inode 自动移到可见 recovery leaf，禁止收养或删除。预建 file/directory 可见名碰撞并在每次 successor Intent 提交后 `SIGKILL`，恢复必须递增有界后缀且保持所有碰撞内容不变。
4. 动作后、父目录同步前。
5. 父目录同步后、Completed 提交前。
6. Completed 提交后。
7. 全部文件完成后、Sync Base 事务提交前后。
8. 内部恢复路径完成后、cleanup metadata 事务提交前后。

SQLite WAL 与 `synchronous=FULL` 的同步发生在 COMMIT 内部；SQLite 不提供受支持的 intra-COMMIT 故障 hook，因此测试只在 COMMIT 调用前和成功返回后夹住非持久/持久边界，不宣称覆盖“WAL 同步中途”。重启必须仅依据 journal 和路径存在组合幂等完成或回滚；不得误删用户路径、提前推进 Sync Base 或遗留未登记内部文件。子进程故障注入统一使用 `SIGKILL`，只证明进程崩溃恢复；断电持久性仍需外部电源切断与 ext4 硬件测试，不能由进程测试宣称已经证明。

服务端对象写入在临时文件写入、文件同步、no-replace、父目录同步和 Head 条件 UPDATE 前后执行同类故障注入。旧 Head 必须始终可读；新 Head 一旦可见，其当前快照必须完整。

## 传输恢复

| 场景 | Oracle |
|---|---|
| 100 MiB 上传中止 | 重启后只上传服务端缺失 blocks |
| block PUT 响应丢失 | 重试返回已存在，不生成不同对象 |
| 下载中止 | 已完成 blocks 不重复下载；目标 Commit 不漂移 |
| CAS 响应丢失 | 读取 Head 判定，不盲目重放 |
| 错误摘要/截断正文 | 最终对象路径不存在，Head 不变 |

## 权限与资源保护

- 用户 A 对用户 B 的 LibraryId、ObjectId 和 Head 请求全部返回相同 NotFound，不泄露存在性。
- 两名用户以相同 LibraryId 分别创建资料库时都成功，名称、Head、对象目录和后续读写完全隔离；任何对象路径和查询都不得只以 LibraryId 定位。
- 不存在用户名和错误密码执行等价认证工作；KDF 并发超过上限返回 RateLimited。
- 单资料库只能有一个 Head 验证；请求超时后不继续占用工作池。构造 1025 个首次引入 commits 或总计超过 2000000 个对象的第二-parent 子图必须在预算边界拒绝，旧 Head 不变。
- 以测试配置设置很小的滚动上传预算：并发上传首次创建对象时原子计费，达到阈值后返回 RateLimited；重传已存在对象不计费；窗口跨界按服务器时钟切换，重启后计数不丢失。
- 启动超过全局/用户并发槽数量的慢速对象 PUT：超额请求在读取正文和创建临时文件前返回 RateLimited；中止请求释放槽和预留字节。
- 磁盘低水位命中时拒绝新对象，但已有 Head 仍可读取。
- 大批删除未确认时 Head 不变；确认 token 不能用于不同 Candidate Commit。

## 平台矩阵

| 里程碑 | OS/文件系统 | 必须验证 |
|---|---|---|
| 1A | Linux/ext4 | 全部场景 |
| 1B | macOS/APFS | 全部 1A 场景；特别记录 no-follow、文件身份、no-replace、锁、rename、目录持久化和全部崩溃点 |
| 1B | Windows/NTFS | 全部 1A 场景；特别记录 reparse point、文件身份、no-replace、锁、占用文件、目录持久化和全部崩溃点 |

NFS、SMB、FAT/exFAT 和网络映射盘必须拒绝绑定，除非后续 ADR 和相同级别测试明确支持。

## 跨平台可执行门禁

1B 必须分别在 Linux/ext4、macOS/APFS 和 Windows/NTFS 的本地 checkout 中显式运行。三平台使用同一测试名、场景清单和证明 schema；普通 `go test ./...` 中跳过重型矩阵或交叉编译不构成通过。

1B 在各平台用 SQLite 运行文件系统与同步测试，不需要 PostgreSQL。`TestPostgres` 前缀保留给独立的 [PostgreSQL 16 门禁](../../.github/workflows/postgres.yml)；1B 在选择用例时排除该组，原有具名跳过检查仍然生效。`scripts/acceptance-postgres.sh` 在隔离实例上运行整个 `TestPostgres` 组，再复验跨后端通用场景。正式发布仍要求 1B、1C、PostgreSQL 三项都通过。

```bash
export GOTOOLCHAIN=go1.27.4
FILECLOUD_RUN_1B=1 go test ./internal/clientapp \
  -run '^TestCrossPlatformAcceptanceMatrix$' \
  -count=1 -timeout=30m -v
```

```powershell
$env:GOTOOLCHAIN = 'go1.27.4'
$env:FILECLOUD_RUN_1B=1
go test ./internal/clientapp -run '^TestCrossPlatformAcceptanceMatrix$' -count=1 -timeout=30m -v
```

三平台都在仓库所在卷创建专用测试根。Linux 通过 held worktree fd、`statfs` 和 `/proc/self/mountinfo` 的设备号及最深挂载点共同确认 fstype 精确为 `ext4`；无法确认、ext2、ext3 或其他文件系统直接失败。随后在该根下执行 `go test -json ./... -skip=^TestPostgres`，Linux/ext4 与 macOS/APFS 的内层 suite 超时为 20 分钟，Windows/NTFS 为 28 分钟；Windows 预算按完整矩阵约 26 分钟的实测时长单独设置，并在外层 30 分钟门禁内保留约 2 分钟用于启动、事件校验和清理。任何测试失败或白名单之外的具名 skip 都使门禁失败。允许跳过的测试按包名和测试名精确匹配，包括子进程 helper、内层矩阵入口、由 1C 单独运行的性能测试，以及大小写不敏感 APFS/NTFS 上由同次文件系统原语证明补位的指定场景。无测试文件包的 package-level skip 没有测试名，不属于场景 skip。关键场景清单还必须逐项产生 pass，因此测试被删除、重命名或环境不满足时不能空匹配通过。工作目录和崩溃测试数据目录都位于本次门禁已验证的文件系统上。

2026-08-15 的验收记录：Linux 7.1.8-zen1-3-zen（x86_64）、Go 1.26.5、本地 ext4；完整统一门禁、required-pass 与 112 条结构化证明全部通过，固定收敛 Root 为 `746abb68bf9a6fb9cc2251b96be467622a28dd8a7d6686c73a5f0db97a703599`，Head 为 `6b604c48ae82f9a829370976c3f08ce34dee7ea01a1791a336b3363175fcee53`。

2026-08-16 在提交 `ff9afc3` 上完成三平台复验：Linux 7.1.8-zen1-3-zen（x86_64）、Go 1.26.5、本地 ext4；macOS 26.5.1（Darwin 25.5.0，arm64）、Go 1.26.5、本地大小写不敏感 APFS；Windows 11（Microsoft Windows NT 10.0.26200.0，amd64，KVM/QEMU）、Go 1.26.6、本地固定 NTFS。三平台的完整统一门禁、required-pass 与各 112 条结构化证明全部通过，固定收敛 Root 和 Head 与 2026-08-15 冻结值一致。Windows 首次复验发现即时错误测量可能合法返回 `0s`，提交 `ff9afc3` 移除了测试对正计时器增量的不具可移植性要求；修复后 Linux、APFS 与 NTFS 均重新通过同一门禁。

2026-08-16 在提交 `4449976bc427ecbe7149a2ada7bef8f8e5b6852f` 上完成当前 113 条证明合同的三平台复验。Linux/ext4、macOS/APFS 和 Windows/固定 NTFS 的完整统一门禁、required-pass 与各 113 条结构化证明全部通过；新增的真实构建二进制、真实服务进程和双 CLI 客户端生命周期证明在三平台均存在。macOS 门禁耗时 412 秒；Windows 源码重新传输到本地固定 NTFS 路径 `C:\Users\ming\golang\filecloud` 后运行，门禁耗时约 898 秒。三平台固定收敛 Root 和 Head 继续与冻结值一致。

首次 `v0.1.0` 托管 workflow 暴露 30 秒 CLI HTTP 超时早于 2 分钟服务端 Head 校验预算，以及 Windows 纳秒 deadline 测试依赖调度时序。提交 `b59d60e6a0dd03a983054894a902035e40fac23e` 修复后，Linux/ext4、macOS/APFS 和 Windows/固定 NTFS 再次完成完整统一门禁、required-pass 与各 113 条结构化证明；macOS 耗时 406 秒，Windows 在上述固定 NTFS 路径耗时约 883 秒。Windows 结果明确包含修复后的 `TestHeadValidationDeadlineReleasesWorkPool` pass 和真实 CLI 生命周期证明。

2026-08-23 针对 #45 在 Windows amd64、Go 1.26.6、本地固定 NTFS 上重新测量当前 114 条证明合同。25 分钟诊断预算在 1501.15 秒触发内层超时；从超时点到 suite 末尾的 51 个顶层测试单独运行全部通过，耗时 55.66 秒，证明是累计时长而非点名测试卡死。已完成 package 中 `internal/library` 耗时 272.24 秒、`internal/storage` 95.45 秒；最慢测试为 `TestBuiltBinaryDirectoryRestoreAcceptance` 266.15 秒、`TestUpdateHeadStopsAtPersistentPublishedBoundaryAfterRestart` 161.97 秒、`TestLibrarySyncStructuralDirectoryConflictCrashMatrix` 88.29 秒、`TestPublicBindSubprocessCrashMatrix` 72.80 秒和 `TestLibrarySyncRestorePromotionCrashMatrix` 68.42 秒。Windows 内层预算调整为 28 分钟后，完整统一门禁连续两次通过，外层耗时分别为 1228.277 秒和 1194.860 秒；每轮均校验 114 条结构化证明，固定 Root `746abb68bf9a6fb9cc2251b96be467622a28dd8a7d6686c73a5f0db97a703599` 与 Head `6b604c48ae82f9a829370976c3f08ce34dee7ea01a1791a336b3363175fcee53` 保持不变。

2026-08-23 针对 #41，使用同一份 tracked Go source 归档（SHA-256 `1e501b44643aa30c28d64853508d9bd73f64199642b9688af0ccbdef0d43c5de`）完成 Linux/ext4、macOS/APFS 和 Windows/固定 NTFS 实机交付验收。三平台完整统一门禁、扩展后的 required-pass 清单和各 115 条结构化证明全部通过，外层耗时分别为 276 秒、514 秒和 1218 秒。每个平台分别为成功的目录恢复与根恢复输出独立证明，记录并验证五类变化统计、零 pending/journal、Source 与 PreviousHead 可达，以及恢复前输入摘要在最终历史中全部保留；根恢复还由真实构建 CLI 经一次性响应截断代理完成结果未知恢复，服务端 Head CAS 已成功，客户端读取 Head 后收敛，Head PUT 总数只增加一次。三平台固定恢复 Candidate `f6439d57b0b22e7f068143b9e5c9d8a4bbee9efe97e6d995b48a7fab7a1916d1` 和 ResultRoot `cbdaed3bd32f21da9876622b002c75d8bd986be6e0bfd13c5f8e924146331059` 逐字一致。Windows 首次隔离目录过长，导致 junction 测试夹具在进入产品行为前被 Win32 路径长度拒绝；改用短的本地固定 NTFS 根后，失败具名测试和完整矩阵均通过。

稳定绑定、同步、传输恢复和 checkout 崩溃恢复场景输出以 `FILECLOUD_ATTESTATION` 开头的严格 JSON 记录。门禁按精确白名单拒绝缺失、重复、未知、无法完整解码或带未知字段的记录，并分别验证 `Head == Sync Base`、`Head Root == Sync Base Root ==` 独立重扫的工作树快照、完整 Head parent 历史对象可达、确认输入摘要集合完整保留、journal 清空且无未登记内部路径。真实恢复证明还要求 SourceCommit/Root/Path、PreviousHead/ExpectedHead、CandidateCommit、ResultRoot、五类变化统计、pending 清理、Source/PreviousHead 可达性和非空的恢复前输入摘要集合；期望摘要与从最终历史实际观测到的保留摘要必须完全一致。双空场景允许确认输入集合为空；100 MiB 场景以流式 SHA-256 验证内容，不在 Oracle 中重复缓存整文件。完整 bind/sync checkout 文件系统动作矩阵的每个动作和崩溃边界各自产生证明，顶层矩阵测试名也在 required-pass 清单中。对象发布和 Head 更新矩阵在每个真实子进程 `SIGKILL` 点重开存储，输出旧 Head 与当前 Head，并逐对象验证旧 Head 的 Commit、Directory、File 和 Block 仍可读。当前三平台门禁精确要求 115 条结构化证明：既有收敛、可读性和 bind/sync `between_create_identity` 恢复证明，加上一条由真实构建二进制、真实 `serve` 进程和两个 CLI 客户端完成创建、读取、双向同步、冲突收敛、服务重启及 token 撤销的生命周期证明、两条分别对应成功目录恢复和根恢复的真实二进制证明、一条固定向量证明、两条固定双设备收敛证明和一条平台文件系统原语证明。固定向量由生产规范化、冲突命名、合并和 restore planner 实际计算，并与冻结 ObjectId map 及规范 restore Commit 字节比较；固定收敛使用相同设备 ID、整秒 mtime 和提交时钟，要求两端及三平台均得到 Root `746abb68bf9a6fb9cc2251b96be467622a28dd8a7d6686c73a5f0db97a703599` 与 Head `6b604c48ae82f9a829370976c3f08ce34dee7ea01a1791a336b3363175fcee53`。这些进程测试只证明进程崩溃恢复，不证明物理断电、控制器缓存或硬件故障下的持久性。

### 2026-12-16：大文件局部修改接收

基线 `94f182f` 加本次客户端优化。Linux/ext4、SQLite、Go 1.27.4。使用 Linux `.deb` 内 CLI 和隔离临时服务端，核对 AppImage 内 CLI 字节相同。

- `TestLargeReplacementReusesLocalBlocks`：接收方先发布原文件，另一端只改一块。确认只有变动块写入本机缓存；部分写入后重启、安装后重启均正确收敛。解绑时对未缓存块的半截前缀做完整块验证，内容不匹配时保留临时文件；正确前缀可离线回退。
- `TestLargeReplacementDetectsSameSizeSave`：分别在组装时、提交同步基线前和清理删除前修改相同长度的内容并恢复 mtime。均检测到变化并保留本地字节，基线提交前被阻断的两例不推进基线。
- 在已有 503 个背景文件的资料库里，用服务端上传接口对 1 GiB 文件原位修改 6 字节。分别在临时文件部分写入、已安装尚未提交基线、已提交基线尚未清理时对 CLI 发送 SIGKILL。三次重启均续跑成功，核对 SHA-256、背景文件 inode、同步基线、待办、SQLite `quick_check`、再次同步无变化和服务端 `integrity check`。
- 10 GiB 非稀疏文件的前后对比见[性能基线](../operations/performance-baseline.md#大文件局部修改接收)。

### 2026-12-14：增量落盘与旧版中断续跑

Linux/ext4，基线 `3385eb7`，客户端 SQLite v30 → v31。

- `TestMixedCheckoutKeepsSiblingsAndRestarts`：同一提交同时修改多个文件、新建多级目录、跨目录移动子树。在移走旧目录、安装新文件和清理旧目录时分别强制结束子进程；重启后完整文件树与固定目标一致，未变的兄弟文件身份和修改时间不变，再同步不产生多余发布。
- `TestMixedCheckoutRollback`、`TestDeleteOnlyCheckoutResumesWithoutInstallIntents`：移走或安装到一半解绑，原文件树正确恢复；保存新版期间出现的本地草稿在回退后仍可见。仅删除文件时，即使没有安装路径，重启后也只完成原删除计划。
- `TestColdCheckoutMoveReusesLocalBlocks`：接收端先绑定已有文件夹，对象缓存为空；远端改名并移入新目录，接收端不重新请求对应 File 对象或内容块。
- 隔离打包验证：用 v30 客户端分别执行纯新增和整树 checkout，用 v31 客户端执行混合增量 checkout，均在安装 3 个文件后强制结束进程。用新包继续同步，核对两端文件 SHA-256、同步基线、待办、SQLite `quick_check` 和下一轮无变化结果；旧版客户端拒绝直接复用升级后的数据库。

### 2026-12-13：旧版升级、备份恢复和跨系统同步

代码基线 `4ecccb3` 加本轮修复，Go 1.27.4。使用独立服务、临时账号和本地磁盘。Linux 客户端取自重新打包的 `.deb`，与 AppImage 内的 CLI 逐字节比对。Linux/ext4 完整 1B 用时 363.44 秒，115 条结构化证明全部通过；1C 和独立 PostgreSQL 16 门禁通过。Windows 11（10.0.26200.8037，amd64）在来宾固定 NTFS 上运行同一源码的客户端，执行跨系统联测及文件占用、历史回退、过期基线、固定 checkout 目标与 watch 专项。本轮未测 macOS。

- **升级**：从 `v0.4.0`（`d57b0e0`）同时升级服务端与客户端，客户端数据库由 v24 升到 v30。原绑定继续双向同步；覆盖空闲、双方各改不同文件、同文件冲突和待确认删除。核对原候选前缀、历史、回收站恢复，以及重新启用 WebDAV 后原应用密码仍可读回相同字节。另从升级前成组备份回退，保持原工作目录身份，旧版重新打开并同步通过。
- **中断续跑**：分别在服务端已读出下载块、已成功发布 Head 但客户端还未收到响应时，强制结束旧客户端。核对本地分别保留 checkout 和发布待办，再升级并续跑。两端文件摘要和 Sync Base 一致，SQLite `quick_check`、待办清零、服务端 `integrity check` 均通过。另强制结束服务端，两个 `watch` 各经历至少三次连接失败，服务重启后仍由原进程同步双方离线编辑。下载时本地保存、另一端再发布也分别通过。这里模拟的是进程退出。
- **灾难恢复**：SQLite 和 PostgreSQL 16.16 均停服备份数据目录；后者同时 `pg_dump -Fc`，再 `pg_restore` 到隔离空库。分别验证 SQLite 文件损坏、PostgreSQL 库丢失、内容块缺失和等长损坏能被发现。旧备份本身可以通过完整性检查。修复前，恢复它会使原客户端误报成功、覆盖新版并删除新增文件；修复后，有无本地草稿均返回 `sync_base_unavailable`，文件、Sync Base 和待办保持原状。恢复最新备份后，全新客户端检出的内容与最新样本一致，原绑定可继续同步。恢复步骤见[运维指南](../operations/deployment-and-client.md#备份与恢复)。
- **Linux/ext4 ↔ Windows/NTFS**：两端用独立客户端状态，经 SSH 回环转发连接同一服务。核对中文、日文、Emoji、空目录、多块文件、超过 260 字符的路径、同大小改写后恢复 mtime、仅改大小写、离线并发编辑、移动与编辑、删除与编辑、删除确认。保留名、冒号和大小写碰撞在发布前拒绝。文件被占用时报告 `file_in_use` 并保留原内容，释放后原 `watch` 进程自动完成同步。对比两端路径、文件 SHA-256 和 Sync Base，最后停服校验对象。
- **旧库分叉**：另在隔离副本中保留新版本的所有内容对象，仅回退服务端元数据，再从旧 Head 发布不同内容。Windows 客户端在无本地修改和新增本地文件两种情况下均停止；恢复正确的服务端副本后，原绑定重新收敛。
- **Office 同步文件夹**：Windows Word、Excel 各新建文档，保持打开并连续保存两版。每次保存后等 Linux 端同步，核对两端文件 SHA-256、文档内部版本及压缩包完整性，再继续编辑。关闭重开通过；使用桌面默认忽略规则，Office 临时文件未上传。这里使用本地同步文件夹，网络盘和认证范围见 [WebDAV 验收记录](../acceptance/webdav-office.md)。
- **打包版长稳复验**：15:17:54 至 20:20:45（UTC+8），Linux/ext4 两端运行 `watch --interval 2s`，每约 10 秒交替替换同一个 16 KiB 文件。共运行 5 小时 2 分 51 秒，1,817 次写入逐次核对通过。停止写入后，两端各完成 9,097 轮轮询并正常退出；再手动同步均无变化。两端文件逐字节相同，Sync Base 均等于 Head，待办为零，三份 SQLite 数据库的 `quick_check` 和服务端 `integrity check` 均通过。第 5 分钟起每 5 分钟采样，客户端 RSS 为 28.6–38.7 MiB，服务端为 22.8–30.2 MiB；每个客户端打开 8 个文件描述符，服务端 12 个。未调整缓存时间标记，客户端状态目录大小随清理周期回落。

### 2026-12-13：大目录与连续同步复验

基线 `fc81b54` 加本次修复，Go 1.27.4。Linux/ext4 与 Windows 11/固定 NTFS 的完整 1B 均通过，分别耗时 371.63 秒和 1,599.10 秒，各校验 115 条结构化证明。Windows 来宾执行前已逐项核对本轮 17 个改动 Go 文件的 SHA-256。macOS 本轮未测。双设备连续写入和缓存到期结果见[性能记录](../operations/performance-baseline.md#双设备持续同步与本机缓存)。

Windows 11（10.0.26200.8037，amd64，固定 NTFS）上，改名测试改用打开的文件句柄记录文件 ID，避免 `os.Stat` 在稍后调用 `os.SameFile` 时读到新路径的身份。大小写敏感子目录用例改用生产函数生成合法的恢复目录名，确保能运行到目录能力检查。两组用例在来宾上复测通过。

Windows 第二轮的外层门禁拒绝了超大文件测试的 Linux 专用跳过。改用 NTFS `FSCTL_SET_SPARSE` 建立稀疏文件，再设置为 1 TiB + 1 字节，验证扫描器在读取内容前拒绝。该用例在来宾单独运行两次，并在第三轮完整矩阵中通过。未放宽超时和跳过白名单。另已通过 [Windows 桌面双设备测试](../acceptance/desktop-preview.md)及 [Word、Excel 真实编辑验收](../acceptance/webdav-office.md)。

### #54：Publication 生命周期重构验收（2026-11-20）

验收基线为 #53 的收尾提交 `44f27791c4c74e8773bb18c3bbef4175c9422722`。核对了 Sync、watch 和 Safe Restore 的调用路径：发布统一经过 `_publicationLifecycle.Advance`；`pending_publications` 的运行时 SQL 由 `publication_persistence.go` 持有，unbind 在原事务内调用该模块清理候选。三端使用 Go 1.26.6。本地先以 `go test -count=1 ./...` 通过完整回归，再将同一份源码归档解到各自的本地卷运行上述 1B 命令。归档可用 `git archive --format=tar.gz 44f2779 -- cmd internal tools go.mod go.sum` 重建，SHA-256 为 `362550779f6854bf84c805d9c490dd348da7c76a55598491b6aa2deddf32135b`。

| 原生测试环境 | 矩阵耗时 | 必跑测试 | 结构化证明（每行一条 JSON） |
|---|---:|---:|---|
| Linux 7.3.4-zen2-2-zen / amd64 / ext4 | 285.21 秒 | 117/117 | [115 条证明](../acceptance/54-publication/linux-ext4.jsonl) |
| macOS 27.0.1 / arm64 / APFS | 488.88 秒 | 117/117 | [115 条证明](../acceptance/54-publication/macos-apfs.jsonl) |
| Windows 11 10.0.26200.8037 / amd64 / 固定 NTFS | 1263.51 秒 | 117/117 | [115 条证明](../acceptance/54-publication/windows-ntfs.jsonl) |

[逐测试通过记录](../acceptance/54-publication/required-pass.jsonl)来自三个矩阵的具名 pass 事件。Sync 覆盖受保护删除及确认后重试、连续 Head 竞争、发布后保留本地修改、向后继 Head 交接 checkout；Safe Restore 覆盖预览重放、精确确认、HeadConflict、CAS 响应丢失、候选已在 Head 历史中，以及交接 checkout 时基线和索引尚未推进。进程崩溃与恢复场景也通过。三端均无白名单之外的测试跳过；APFS 和 NTFS 的文件系统证据均记录了大小写不敏感查找。

三个证明文件中的 `deterministic convergence first client` 和 `deterministic convergence second client` 共六条记录，以下字段跨设备、跨平台逐字一致：`head = syncBase = 6b604c48ae82f9a829370976c3f08ce34dee7ea01a1791a336b3363175fcee53`，`headRoot = baseRoot = snapshot = 746abb68bf9a6fb9cc2251b96be467622a28dd8a7d6686c73a5f0db97a703599`。此次验收未修改产品代码、断言、跳过清单或超时预算。

### #70：checkout 临时文件内容核验

`TestLibraryCheckoutPendingUnbindCleansOnlyRegisteredTemp` 验证不同身份的替换文件会被保留。`TestRegisteredCheckoutTempContent` 固定文件身份，仅改变内容：空文件、正确前缀和完整目标能解绑或续跑；错误前缀、等长异内容和超长内容会保留原字节与待处理记录。`TestLibrarySyncRollbackVerifiesPartialCheckoutTemp` 覆盖写入跨过一个完整块后中断的回滚：内容不同、末块缓存缺失或损坏时停止，恢复可信缓存后可完成同步。

使用 Go 1.26.6 运行完整 `TestCrossPlatformAcceptanceMatrix`：Linux/ext4 396.096 秒、macOS/APFS 509.793 秒、Windows/固定 NTFS 1322.351 秒，全部通过。Linux 同期执行的 `scripts/acceptance-1c.sh` 也通过。

## macOS/APFS 平台边界

macOS 门禁在仓库所在挂载创建专用根，通过 held worktree fd 的 `fstatfs` 确认 `Fstypename=apfs` 与 `MNT_LOCAL`，再通过 `fgetattrlist(ATTR_VOL_CAPABILITIES)` 要求 `VOL_CAP_INT_RENAME_EXCL` 和 `VOL_CAP_INT_FLOCK` 同时 valid/supported。无法确认、网络卷或缺失能力时直接失败。随后复用完整公共 required-pass 清单、全仓 `go test -json ./...`、故障注入点和结构化 Oracle。

APFS 的公共 `filesystem-primitives` 证明实测 no-follow、文件身份、`RENAME_EXCL` 与 hard link 不覆盖、卷的大小写 lookup 模式、同目录 rename、目录 fd 同步、独立进程排他锁和旧 fd 行为。旧 fd 在 pathname 被 checkout 替换后仍写入旧 inode，活动路径不受影响；若旧 inode 已无目录项，最后一个 fd 关闭后该延迟写可能消失，因此该行为属于明确警告边界，不是第一阶段绝对无损保证。详细 spike 与来源见 [macOS/APFS 文件系统原语 spike](../research/2026-08-13-macos-apfs-primitives.md)。APFS 门禁证明进程崩溃恢复，不证明物理断电、控制器缓存或硬件故障下的持久性。

## Windows/NTFS 平台边界

绑定从已打开的目录句柄读取卷信息，只接受 `NTFS`、`DRIVE_FIXED` 和 reparse point、hard-link、persistent ACL、Unicode 能力齐全的卷；网络盘、映射盘及无法确认能力的卷直接拒绝。每个工作目录路径段必须由相对父句柄的 `NtCreateFile` 以 `OBJ_DONT_REPARSE` 和 `FILE_OPEN_REPARSE_POINT` 打开，禁止降级成全路径操作。门禁必须记录 no-follow、稳定文件 ID、no-replace rename、目录 flush、跨进程锁以及未共享 delete 的占用文件导致 rename 明确失败且源内容保留。详情和一手来源见 [Windows/NTFS 文件系统原语 spike](../research/2026-08-14-windows-ntfs-primitives.md)。

非 Windows 主机只能交叉编译该实现；实机 gate 的 skip 不能被解释为 NTFS 通过。Linux/ext4 与 macOS/APFS 同理。

## 1C 运维命令

### GC

1. `serve` 持有数据目录锁时，`gc --dry-run` 和 `gc` 必须在修改前失败；GC 持有独占锁时 `serve` 也必须拒绝启动。
2. 构造以下对象：当前 Head 快照、普通 parent 历史、合并 Commit 的第二 parent、其他资料库历史、宽限期内未发布对象、宽限期外未发布对象。
3. `gc --dry-run` 只报告最后一类对象，不修改文件、SQLite 或 Head；输出包含对象类型、数量和总字节，不暴露内容。
4. 随后 `gc` 的候选集合必须与同一数据状态下的 dry-run 一致。所有已发布历史及宽限期内对象保持逐字节不变，只有宽限期外不可达对象可删除。
5. 在逐个删除前后强制终止 GC；重启后所有 Head 仍完整可读，再次运行 GC 得到剩余候选并最终幂等收敛。
6. 多资料库和跨用户场景必须从全部 Head 标记，不能只从最近访问或单个所有者标记。

### 完整性检查

- `serve` 运行时 `integrity check` 必须在读取对象前失败；检查持有独占锁时 `serve`、`gc` 和第二个检查进程都必须拒绝启动。
- 分别损坏 Commit、Directory、File 和 Block，或删除其引用对象；`integrity check` 必须返回非零并报告所属资料库、对象类型和脱敏 ObjectId。
- 检查覆盖当前 Root、普通 parent 和第二 parent 历史；损坏不在当前快照但仍属永久历史时也必须报告。
- 命令严格只读，不重写对象、不移动 Head、不自动删除；对未损坏数据重复运行输出稳定。

### Watch 与服务生命周期

- watch 必须调用与显式 sync 相同的完整扫描器；重复“扫描竞态”全部场景，不稳定的一轮必须失败，不能仅依据 mtime 或事件列表发布。扫描、上传、下载复查和发布复查期间遇到本地变化时，验证下一轮执行原恢复流程，另一设备最终读到最后保存的内容。临时通信故障和 Windows 共享冲突应退避重试，成功后重置等待时间；删除确认、恢复确认、认证失效、本地磁盘错误和同步历史缺失必须停止。
- watch 持有绑定锁时显式 sync 必须拒绝，同一绑定第二个 watch 也必须拒绝；不同绑定可以并行。
- 当一次扫描耗时超过 interval 时不得并发启动下一轮；停止信号等待当前持久化步骤到达可恢复边界后退出。
- `healthz` 不依赖存储；元数据库不可读、对象目录不可写或数据目录锁异常时 `readyz` 返回 503，且不泄露内部路径。
- 服务退出和重启不能丢失 token 撤销、上传预算、Head 或客户端可恢复状态。

## 性能基线

性能不是第一阶段首要目标，但必须防止规格与实现明显失配。记录：

- 10000 个 4 KiB 文件的全量扫描时间和峰值内存。
- 10 GiB 单文件的扫描、增量修改传输量和 Head 验证时间。
- 100000 个 Directory Entries 的规范化和验证峰值内存。

`watch` 只在 1C 引入；如果一次扫描耗时大于 interval，不并发启动下一轮，只记录延迟并顺延。
