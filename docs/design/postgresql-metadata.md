# 服务端元数据后端：先支持 PostgreSQL

状态：源码已实现；首期使用 PostgreSQL 16 验收，SQLite 仍是默认后端。部署命令与凭据配置见[运维手册](../operations/deployment-and-client.md#可选用-postgresql-16-初始化新服务端)。

## 1. 范围与决定

**只替换服务端的 `metadata.db`，不替换 `objects/`，也不替换客户端的 `client.db`。** PostgreSQL 保存账号、会话、资料库 Head、发布索引、回收站、WebDAV 锁和设置等可变元数据。Commit → Directory → File → Block 的内容对象仍以相同 ID 和字节保存在本地磁盘。HTTP `/v1`、WebDAV、CLI 和桌面客户端使用同一套既有协议。

已有 SQLite 实例可以保持原后端，也可以用停服命令单向迁移到 PostgreSQL；新实例可直接选 PostgreSQL。反向转库、MySQL、多服务节点、只读副本和外部对象存储不在范围内。不提供通过改连接串切换已有资料库的功能。这个决定扩展了 [ADR-0002](../adr/0002-use-content-addressed-snapshots.md) 对 SQLite 的选择，保留其中的对象/元数据分工，沿用[同步架构](architecture.md#可变元数据)规定的事务和比较语义。

```mermaid
flowchart LR
    C[CLI / 桌面：本机 SQLite] -->|现有 HTTP 协议| S[单节点服务端]
    W[Web / WebDAV] --> S
    S --> T[storage.Store]
    T -->|元数据：二选一| L[(SQLite)]
    T -->|元数据：二选一| P[(PostgreSQL)]
    T -->|内容对象：不变| O[本地 objects/]
```

## 2. 部署接口：一次选择，所有命令使用同一后端

```sh
# 现有安装方式不变
filecloud-server init --data-dir /srv/filecloud

# 新的 PostgreSQL 实例：DBA 预先创建专用 UTF-8 数据库和应用角色
export FILECLOUD_POSTGRES_DSN_FILE=/run/secrets/filecloud-postgres-dsn
filecloud-server init --data-dir /srv/filecloud-pg --metadata-backend postgres
filecloud-server serve --data-dir /srv/filecloud-pg
```

- `--metadata-backend` 是 `init` 的选择，不是每次 `serve` 都可覆盖的开关。`serve`、`user`、`gc`、`integrity check` 从数据目录识别后端；`filecloud-client` 转发的既有兼容命令走同一个入口。`metadata migrate --data-dir PATH --to postgres [--dry-run] [--postgres-no-tls]` 仅由 `filecloud-server` 提供。客户端的 `login`、`library sync` 等命令不读取此配置。
- DSN 文件由运维提供，只允许服务账号及受信任管理员读；路径可通过同名环境变量或 [CLI 配置文件](../operations/deployment-and-client.md#用配置文件设置-cli-选项)的 `FILECLOUD_POSTGRES_DSN_FILE` 键提供。命令行、数据目录标记、日志、原始 CLI 错误、诊断页面都不包含 DSN 或凭据。TCP 默认要求 `sslmode=verify-full` 和可信 CA，不会自动降级；本机 Unix socket 可用本机认证。首期使用直连主库的会话，不支持事务池模式的代理。连接、取锁和启动探测使用有界超时；不可达时不回退到 SQLite。
- `init`、`serve`、`user add/reset-password/reset-totp`、`gc`、`integrity check` 和 `metadata migrate`（含 `--dry-run`）可显式指定 `--postgres-no-tls` 或在 CLI 配置文件中将 `postgres-no-tls` 设为 `true`。它只对本次命令生效、不写入后端标记或 DSN 文件。解析连接配置时覆盖 TCP 的 TLS 设置，所有主选和备选 TCP 连接（含所有权会话、业务连接和维护连接）均不协商 TLS，不加载 TLS 证书；它不是跳过证书验证。目标列表、连接顺序、Unix socket 选择和认证要求不变。仅建议在本机或受信任的隔离网络上使用。
- 每个实例独占一个数据库和本地数据目录。应用角色不需要超级用户或 `CREATEDB`；允许在该库中创建和维护固定的 `filecloud` schema。每条连接固定查询该 schema，不从调用方的默认 `search_path` 选表。`integrity check` 的业务查询连接强制只读（连接级 `default_transaction_read_only=on`），也可使用只有 `CONNECT`、schema `USAGE` 和查询权限的凭据。

### 防止配错库，以及初始化中断

今天 `metadata.db` 和 `objects/` 天然同目录。拆开后，**数据库连得上，不等于它属于这份 `objects/`**。尤其不能让 GC 在错误配对上运行。

1. 先取现有 `.filecloud.lock`。无新标记且有 `metadata.db` 的目录仍按旧 SQLite 布局使用；两种标识并存则拒绝。若两者均不存在，只有 `init` 可初始化空目录；`serve` 和维护命令不猜测后端、不新建空库。选择 PostgreSQL 时若存在 `metadata.db`、来历不明的对象或与配置冲突的标记，拒绝初始化，不删除或转换它们。
2. 对全新 PostgreSQL 实例，生成随机 `store_id`，将 `{backend, store_id, state: pending}` 原子写入 `metadata-backend.json` 并同步目录。取得数据库独占使用权后，在同一 PostgreSQL 事务中创建基线、写入唯一 `store_identity` 和迁移记录。仅初始化空的目标 schema，不接管未知表。事务提交后再原子改为 `ready`。
3. 中断后仅 `init` 可以续做 `pending`：空 schema 重试初始化；已提交且 ID 相同则只补写 `ready`；不同 ID 拒绝。对于 `ready`，包括重复 `init` 在内，每个命令都必须核对数据库中已存在的 ID；空库、错库、缺少连接配置都报错。除首次初始化/续做外不创建数据库身份。多次 `init` 不能覆盖后端选择；省略选项时沿用已有标记。
4. 目录锁仍持有到命令结束。PostgreSQL 模式还在一条专用 `*sql.Conn` 上持有固定键的数据库级会话 advisory lock（`pg_try_advisory_lock`）；同库的另一份目录副本也不能同时启动或维护。用独立连接池固定该会话，不占用请求池；正常退出时先停止服务和 GC，再显式解锁并关闭连接池。用带超时的周期性探测检查该会话，不依赖外部轮询 `/readyz`。探测失败后停止接收新操作、让 `/readyz` 失败，取消正在运行的请求和在线 GC 并退出，不在后台换连接重获所有权。故障恢复先确认旧服务已停，再启动新进程；不将此锁用作跨主机自动接管机制。

## 3. 模块与 SQL 边界

| 位置 | 实施内容 |
|---|---|
| `internal/serverapp`、`internal/storage/storage.go` | 在公共入口解析配置一次；分开“锁定对象目录”和“打开元数据后端”。`Init`、服务/管理打开路径、GC 和完整性检查共用后端识别和身份核对。 |
| `internal/storage` | 保留具体类型 `Store` 和业务方法；沿用 `database/sql`。SQLite 使用现有 `modernc.org/sqlite`；PostgreSQL 使用 `pgx/v5/stdlib`。在包内按后端放打开连接、迁移列表、错误映射和少数不同的 SQL，不复制整套 Store，不引入 ORM。 |
| `accounts.go`、`totp.go`、`libraries.go`、`dav.go`、`upload.go`、`*versions.go`、`retention*.go` 等 | 调整查询和事务。`gc.go`、`integrity.go`、`online_gc.go` 及接受裸 `*sql.Tx` / `*sql.DB` 的辅助函数也在范围内。文件读写、校验、上传宽限、按资料库登记前台活动继续共用。 |
| `internal/webconsole/overview.go`、`overview.html` | 由 Store 提供引擎名、版本和连接池统计，替换页面里的 `sqlite_version()` 和硬编码 `SQLite`。健康探针仍检查目录锁、元数据和对象目录写入；另检查 PostgreSQL 所有权连接。 |
| 测试、发布、运维 | 增加双库契约测试和 PostgreSQL 服务端门禁；更新部署/恢复文档、依赖许可清单，验证 `CGO_ENABLED=0` 的发布构建。产品支持列表在门禁通过后再更新。 |

**查询策略：** 新的共享运行时 SQL 用编号参数 `$1, $2, …`，两种驱动都能绑定；动态 `IN` 列表由一个小函数根据起始序号生成，仅插入占位符。迁移文件不做运行时替换，亦不在整段 SQL 上机械替换 `?`。`INSERT OR IGNORE` 逐处改为针对预期唯一冲突的 `ON CONFLICT … DO NOTHING`（创建资料库需识别 ID 和名称两种冲突）；其他约束错误正常返回。回收站和上传计费通过 `INSERT … RETURNING id` 取回新 ID。NULL 安全比较（例如空 Head、`totp_secret IS ?`）、布尔条件和多参数标量 `max` 逐项改写；在 PostgreSQL 不能推断类型的位置显式指定类型。SQLSTATE `23505` 要连同约束名判断，不能把任意唯一冲突都报为用户名冲突。

## 4. PostgreSQL 表结构与迁移

**新库建立 P1 基线（对应 SQLite v14）后，继续应用 P2（对应 SQLite v15）、P3（对应 SQLite v16）、P4（对应 SQLite v17）和 P5（对应 SQLite v18）**。P5 将相册索引扩展为文件与目录索引，保留账号计数器并将其改名为 `index_generation`，旧相册派生表由 `index_heads` 和 `index_items` 取代，启动后从已发布快照补建。P4 增加 `users.photo_generation`、`photo_heads` 和 `photo_items`，按账号、资料库隔离照片索引。P3 新增 `file_marks.appearance` 及 `public_links` 的访问、下载与最近访问统计，旧记录默认为空外观和零计数。P2 增加会话活动与客户端类型、资料库恢复期限、分享与收集链接、收藏与最近访问记录。SQLite v1–v14 的迁移、对象回填及历史校验保留原路径；PG 新库没有旧发布历史，不重放 SQLite v6 的对象图回填，也不伪造 v1–v14 的迁移记录。每种后端分别校验自己的连续版本序列；未来一个功能改动须同时提供两种后端的升级与测试。未知、未来、有缺口的历史在任何修复性 DDL 之前报错。基线、应用专用 schema、表/索引/视图/触发器、默认值和版本记录在同一事务内提交。`init`、`serve`、`user` 按现有职责检查并应用待执行迁移；GC、完整性检查仅接受已知且就绪的版本，不迁移。

| 现有契约 | PostgreSQL 表示与理由 |
|---|---|
| Owner/Library ID、Object ID、路径、历史角色 | 合法的规范文本使用 `text COLLATE "C"`；保持 `(owner_user_id, library_id)` 作用域、复合唯一键、外键级联和二进制比较。不用全局唯一的 Library ID，不由数据库重新做 Unicode 折叠。 |
| 用户名、资料库名、设备名、WebDAV 凭据显示名 | 保留入口今天允许的 UTF-8 字节。特别是 JSON `\u0000` 可通过现有名称/设备名校验，而 PG `text` 无法存储 NUL。这些自由文本及关联的 `username_key`、`name_key` 在 PG 使用 `bytea`，由存储层绑定/读回 UTF-8 字节；SQLite 继续按文本绑定。用户名仍由 Go 做 NFC + case fold，资料库名只做 NFC。 |
| 时间、计数、真假标志 | 账号/会话/资料库时间继续用 `formatTime` 的固定九位小数 UTC 文本，按 `C` 排序，保留分页游标。上传窗口 `accepted_at` 是 Unix **纳秒**，保留期限是 Unix **秒**，两者及字节数、Head 版本均用 `bigint`；天数换秒的乘法先提升为 `bigint`。0/1 标志用带 `CHECK` 的整数，查询显式 `<> 0`，Go 入参按列类型绑定。 |
| token hash、TOTP、头像和自增 ID | 二进制列用 `bytea` 并保留 NULL 和 `octet_length` 约束；token hash 仍唯一。原本自动生成的 `access_tokens.id`、`upload_charges.id`、`trash_entries.id` 用 `bigint GENERATED BY DEFAULT AS IDENTITY`；不要求序号连续。 |
| 保留策略与 WebDAV 联动 | 移植 `trash_lifetimes`、`trash_content` 两个视图，复核永久保留、恢复后期限、共享内容块；PG 使用 `GREATEST` 而非 SQLite 的二元 `MAX`。保留改密撤销 DAV 凭据、撤销凭据删除 DAV 锁的触发器，和原数据改动同事务执行。 |

### 统一文件索引

服务启动时对照活动资料库的 Head 和 `index_heads`，后台补建缺失或落后的索引。发布及恢复成功后唤醒同一任务。对比前后两棵目录树时跳过对象 ID 相同的子树；旧目录已被清理时用当前目录重建对应范围。读取提交、目录和文件元数据，按文件对象 ID 复用大小，不读取内容块。每个路径单独计量逻辑大小。即使修改时间未变，文件对象变化仍会更新大小。写入时在同一事务中重新核对 Head、推进账号的索引版本，记录资料库的提交和路径变更。

索引记录在 `[first_gen, last_gen)` 内有效，`last_gen=0` 表示仍有效。翻页按首页版本读取，查询同时核对资料库状态和快照保留期。超过游标有效期的旧索引记录由后台定期清理；索引不延长对象保留期。

### SQLite v18 → PostgreSQL P5 停服迁移

迁移同时持有源数据目录独占锁与目标 PostgreSQL 所有权锁。SQLite 输入必须是完整 v18 且无 WAL、SHM 或 rollback journal 旁文件的自包含数据库；拒绝直接跳过 SQLite 正常恢复。以 `mode=ro&immutable=1` 打开源快照，避免即便普通只读 WAL 连接也可能写入旁文件。预检读取源版本、编码、表和列（不接受无法迁移的额外表或列）及逐表行数，确认目标是可创建 P1–P5 的专用空主库，不创建 schema、文件或标记。目标拒绝已有逻辑复制 publication、不安全的 `PUBLIC` 默认 ACL 和 `PUBLIC` 对 `filecloud` 的 `CREATE` 权限。

正式导入把 P1–P5 DDL、身份、迁移历史和全部业务行放在同一 PostgreSQL 事务内；写入业务行前检查已建表、视图和序列没有授予 `PUBLIC` 权限，然后核对逐表行数、确定性行摘要及下一个序列值。提交必须由同步提交的连接确认，且随后在同一所有权下重新检查数据库身份和 P5 版本，才可激活。失败或不确定的提交不得改变本地所选后端；后续命令不采用此前已填充的目标，即使源可以直接重启并继续写入。

激活仅修改本地布局：关闭只读源连接，持锁将 `ready` 标记写入并同步目录，然后将 `metadata.db` 同目录重命名为 `metadata.sqlite-backup.db` 并再次同步目录。两标识并存时沿用既有拒绝规则，既不自动补完也不写源；只剩有效 `ready` 标记及归档时按 PostgreSQL 配对处理。数据目录、对象路径、对象 ID 和字节都不变。[运维手册的恢复流程](../operations/deployment-and-client.md#停服迁移已有-sqlite-实例到-postgresql)要求人工检查中断的布局；仅在 PostgreSQL 未接受业务写入或清理前，SQLite 归档才能作为切换前的本地回退点。

## 5. 并发与故障：首期保留一个元数据写入者

SQLite 即使有四条连接，同时也只有一个写事务。只改 SQL 会留下真实的行为差异：例如不使用 TOTP 的登录在 `CreateVerifiedSession` 中根据当前密码插入 token，同时改密要撤销该账号的所有会话。在 PG 默认隔离级别下，两条写不同表的事务可能各自看见旧状态。首期优先保持既有顺序，不追求提高并行写吞吐。

- PostgreSQL 用 `READ COMMITTED`。所有**业务元数据写入**走包内统一的写事务入口：开始事务后用单独语句取得数据库范围、事务级 advisory lock，再执行原操作，提交/回滚自动释放；单条写 SQL 也走该入口。锁键与生命周期锁不同，读请求不取写锁。后台 GC 的每批封存、设置、会话、上传计费及退款都要覆盖；迁移在独占启动阶段处理。对象遍历、上传、网络响应不持有写事务锁。将来如需提高并行写吞吐，先测量，再按账号/资料库拆锁。
- `PublishHead` 仍以所有者、资料库、预期版本和预期 Head 做条件 UPDATE，命中恰好一行才成功。提交角色、WebDAV 前置条件、回收站增删与 Head 同事务提交；成功后才通知进程内等待者。不引入 `LISTEN/NOTIFY`。`ApplyDAV` 单独变更锁时也要在写事务内复核资料库版本、凭据和已观察锁集合。
- 改密/TOTP 状态变化与会话撤销不可分；一个 TOTP 时间步只能消费一次。创建资料库的重放、同名冲突、不同所有者的相同 ID 继续返回原有结果。历史保留和 GC 仍先成功提交过期边界，再删除对象文件。
- **提交结果未知不盲重试。** 若服务器已 `COMMIT` 但连接在应答前断开，不回报成功，也不当成确定回滚。发布沿用现有客户端的 Head/已发布祖先核对；若 `PublishHead` 的提交结果未知，使该资料库的等待者重新查库（仅使缓存的观察失效，不宣布发布成功）。非幂等操作（如签发会话）不自动重放；GC 在无法确认封存成功时不 unlink，下一轮重新规划。数据库网络异常不能改变对象格式或绕过宽限期。

## 6. 备份、恢复和退出路径

SQLite 运维流程不变。PostgreSQL 模式先停 Filecloud（含在线 GC），保持停服，完成**同一备份组**：① 专用数据库的完整逻辑备份（含序列、视图、触发器和 `store_identity`）；② 整份数据目录（含后端标记、`objects/`）；③ 记录程序版本、schema 版本和 `store_id`。DSN 凭据另行安全配置。仅 `pg_dump` 不包含文件内容，仅打包数据目录不包含账号和 Head。

恢复到隔离的新数据库和目录，先恢复两部分、核对备份组和 ID，再运行 `integrity check`、`gc --dry-run` 并抽验已知资料库的 Head 和历史恢复；通过后才开放写入。ID 匹配只能识别实例，**同一实例不同时刻的备份也不能混用**。升级前保留整组备份；有不兼容 schema 时回退程序须一起恢复对应备份。已有 SQLite 部署采用新版本不会被自动转库；需要时按上文运行显式停服迁移。

## 7. 实施顺序与放行标准

| 阶段 | 交付物 | 放行条件 |
|---|---|---|
| 1. 整理现有存储入口 | 在 SQLite 上收拢打开路径、运行时查询与写事务入口；先冻结关键业务行为。 | 现有 `go test ./...`、旧 SQLite 迁移/回滚和默认 CLI 路径继续通过。 |
| 2. PostgreSQL 从空库启动 | 连接配置与脱敏、目录配对、P1、连接池、就绪检查和控制台显示。 | 真 PG 16 验证重复/中断 `init`、错库、同库双开、未来版本、迁移事务失败、只读检查；错误不含 DSN。 |
| 3. 同一套业务契约跑两种后端 | 用独立测试数据目录和独立测试数据库运行 `storage` 契约与关键 HTTP 链路，保留 SQLite `PRAGMA` 和旧版迁移专测。 | 同库双连接竞争发布只有一个新 Head；故障注入回滚 Head/历史/回收站；并发登录与改密、TOTP 重放、DAV 锁与发布、上传预算边界、跨所有者同 ID、Unicode/NUL、分页边界和 GC 不误删均有双库断言。 |
| 4. 运维及发布验收 | CI 提供真实 PG 服务，沿用 `go test`；必跑门禁缺少 PG 即失败，日常 SQLite 测试不依赖外部服务。补齐部署/恢复示例。 | 现有客户端完成绑定→竞争发布→同步→安全恢复；按[通用验收 Oracle](acceptance-tests.md#通用-oracle)核对 Head、Sync Base 和对象可达性。演练数据库断连、恢复备份组、完整性检查和 GC；记录同一负载下的发布延迟及写锁等待，再开启支持声明。 |

### 验收记录与复现

- 普通回归：`go test ./...`。双库契约与迁移门禁：在独立的本机 PostgreSQL 16 测试集群中，设置 `FILECLOUD_TEST_POSTGRES_SOCKET`（Unix socket 目录，测试角色 `postgres` 有建库权限）后执行 `./scripts/acceptance-postgres.sh`。每个用例使用独立新库，运行后删除。若同时设置 `FILECLOUD_TEST_POSTGRES_TCP`（同一测试集群未启用 TLS 的 TCP `host:port`），脚本还验证明文 TCP 必须显式加旗标，并覆盖服务端启动和维护命令；需要密码时使用测试集群的 `PGPASSWORD`。迁移用例覆盖预检不写入、源数据库及对象不变、配对与存量会话和历史可读、非空目标拒绝、导入故障回滚、COMMIT 回执丢失和本地切换中断。CI 的 `postgres.yml` 和正式发布门禁使用相同脚本。
- 本机 PostgreSQL 16.16 停服恢复演练：用发布二进制的构建方式创建账号、登录、绑定并发布两版文件；停服后 `pg_dump -Fc` 并复制对象目录，`pg_restore` 到新库。原 Head 相同，`integrity check` 检查 1 个资料库、10 个对象、0 个问题；`gc --dry-run` 的候选数为 0。另一套客户端状态目录从恢复实例绑定后读取到相同文件字节。
- 元数据专项测量：Linux/amd64、Ryzen 7 9700X、NVMe/ext4、本机 Unix socket，PG 16.16 开启 fsync 和同步提交；8 个并行工作流各自更新不同资料库的 Head，每轮共 1,200 次、运行 3 轮。PG 为 **1,149–1,219 次发布/秒**，每轮 P95 **7.36–7.66 ms**；对照 SQLite 为 349–360 次/秒、P95 31.89–32.56 ms。PG 开启 `log_lock_waits`、`deadlock_timeout=1ms` 时，三轮记录到 3,591 次超过阈值的业务写锁获取，这些样本的等待 P95 为 6.52 ms。此场景只测短元数据事务，不含上传、对象遍历、HTTP 或网络数据库往返。
- 复测吞吐：`go test ./internal/storage -run '^$' -bench '^BenchmarkMetadataPublication$' -benchtime=1200x -count=3`。设置上述 socket 环境变量测 PG，不设则测 SQLite；对比时选用本地磁盘而非 tmpfs 作为 SQLite 测试目录。生产容量应再用目标部署的延迟、对象数量和峰值负载验证。
