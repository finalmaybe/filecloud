# Filecloud 服务端部署与客户端使用

本文对应当前实现。正式发布包提供 `filecloud-server` 服务端命令和 `filecloud-client` 客户端命令。本版本的 `filecloud-client` 仍接受旧的服务端子命令以便迁移，但新部署、systemd 配置和自动化必须使用 `filecloud-server`。源码版还包含可选的同源 Web 控制台，与 CLI 共用账号。同一 tag 的[桌面客户端安装包](../../desktop/README.md)与 CLI 归档并列发布。源码版可按库启用 WebDAV。项目暂不提供 Docker 镜像或移动客户端。

## 1. 支持范围

正式发布包支持：

- Linux amd64，本地 ext4。
- macOS arm64，本地 APFS。
- Windows amd64，本地固定 NTFS 卷。

客户端状态目录和同步工作目录必须位于受支持的本地文件系统。NFS、SMB、FAT/exFAT、Windows 网络映射盘、可移动 NTFS 卷不受支持。程序会在绑定阶段检查文件系统，不会降级运行。

生产环境还应满足以下条件：

- 服务端数据目录有足够空间；Filecloud 会在剩余空间低于总容量 5% 或 1 GiB 时停止接收新对象，两者取较大值。
- 公网流量通过可信反向代理使用 HTTPS。服务端自身只提供 HTTP。
- 服务端数据目录、客户端状态目录和工作目录不要相互嵌套。同一系统用户的 CLI 与桌面端通过用户配置目录下的 `filecloud/bindings/claims.db` 共同登记工作目录；改用另一个 `--client-dir` 前，先用原状态目录解绑。升级前的绑定会在首次绑定检查或同步时补登记。
- 客户端同步成功后至多每小时清理一次不再引用的本机内容块和元数据缓存；解除绑定时也会尝试清理。保留其他资料库仍在使用的对象。存在未完成的绑定、发布或落盘操作时推迟清理。工作目录中的文件保留。
- 同步期间避免让其他程序持续写入工作目录。

## 2. 获取 `filecloud-client`

正式版本可从项目的 [GitHub Releases](https://github.com/mingming-cn/filecloud/releases) 下载。归档中包含二进制、项目许可证、第三方模块清单和许可证文本。

从源码构建时使用 Go 1.27（推荐 1.27.4），客户端和服务端均采用 Unicode 17.0 名称规则：

```bash
git clone https://github.com/mingming-cn/filecloud.git
cd filecloud
export GOTOOLCHAIN=go1.27.4
go version
CGO_ENABLED=0 go build -trimpath -o filecloud-client ./cmd/filecloud-client
CGO_ENABLED=0 go build -trimpath -o filecloud-server ./cmd/filecloud-server
./filecloud-client version
./filecloud-server version
```

安装到系统路径：

```bash
sudo install -m 0755 ./filecloud-client /usr/local/bin/filecloud-client
sudo install -m 0755 ./filecloud-server /usr/local/bin/filecloud-server
```

开发构建的版本信息会显示为 `dev`。正式发布包会显示 tag、commit 和构建日期。

### 用配置文件设置 CLI 选项

两个程序的公开命令及 `filecloud-client` 兼容的服务端命令都支持 `--config FILE`（也可写 `--config=FILE`）。将它放在完整子命令后，例如 `filecloud-server integrity check --config server.yaml`，或整个命令前，例如 `filecloud-client --config client.toml library watch`。不传 `--config` 就不读取配置文件。文件路径和值中的相对路径均以进程当前工作目录为基准，不会展开 `~` 或 `$HOME`。

只按最后一个后缀判断格式，不区分大小写：`.yaml` / `.yml` 为 YAML、`.toml` 为 TOML、`.json` 为 JSON。无后缀或后缀不受支持时，直接报错并提示支持的后缀，不读取文件。解析失败会报错，不会尝试其他格式。配置必须是一个不超过 1 MiB 的常规文件，顶层只能有 `defaults` 和 `commands`。

`defaults` 和 `commands` 都可以省略。`defaults` 用于共享选项：当前命令不认识的键会被忽略。`commands` 按完整子命令名设置选项（不含可执行文件名，子命令间用一个空格）；只应用当前命令的配置，其中不支持的键会报错。优先级从高到低是：**显式命令行选项 → `commands` 中当前命令的值 → `defaults` 中的值 → 对应环境变量 → 原默认值**。配置键与选项同名但去掉 `--`；布尔值写 `true`/`false`、整数写数字、时长写字符串（如 `"30s"` 或 `"48h"`）。`web-admin-user` 可以写为字符串数组，`[]` 清除共享列表；显式传任何 `--web-admin-user` 都会用命令行上该选项的整组值替换配置文件中的列表。不要用 `null` 清除选项。

例如把下面的 YAML 保存为 `server.yaml`，再运行 `filecloud-server integrity check --config server.yaml`：

```yaml
defaults:
  data-dir: /var/lib/filecloud
commands:
  "integrity check":
    data-dir: /var/lib/filecloud/archive
```

客户端也可以用 TOML。比如将下面的内容保存为 `client.toml`，在工作目录绑定完成后运行 `filecloud-client --config client.toml library watch`。包含空格的完整子命令名在 TOML 表名中要加引号：

```toml
[defaults]
worktree = "/home/alice/Documents/Work"

[commands."library watch"]
interval = "30s"
```

以下是一个 PostgreSQL 服务端的 `server.json` 示例（SQLite 实例去掉 `FILECLOUD_POSTGRES_DSN_FILE` 和 `init` 的 `metadata-backend` 设置即可）：

```json
{
  "defaults": {
    "data-dir": "/var/lib/filecloud",
    "FILECLOUD_POSTGRES_DSN_FILE": "/run/secrets/filecloud-postgres-dsn"
  },
  "commands": {
    "init": {"metadata-backend": "postgres"},
    "serve": {
      "listen": "127.0.0.1:8080",
      "site-url": "https://cloud.example.com",
      "web-admin-user": ["alice", "bob"]
    },
    "gc": {"dry-run": true, "grace-period": "48h"}
  }
}
```

可用 `filecloud-server init --config server.json` 初始化，创建 `alice` 和 `bob` 后用 `filecloud-server serve --config server.json` 启动。systemd 可在 `ExecStart` 中使用 `serve --config /etc/filecloud/server.json`，离线维护命令也可使用同一个文件。

工作目录绑定完成后，可用下面的 `client.json` 执行 `filecloud-client library sync --config client.json` 或 `filecloud-client library watch --config client.json`：

```json
{
  "defaults": {
    "client-dir": "/home/alice/.local/share/filecloud-client",
    "worktree": "/home/alice/Documents/Work",
    "FILECLOUD_SYNC_IGNORE_FILE": "/home/alice/.config/filecloud/ignore.json"
  },
  "commands": {
    "library sync": {"FILECLOUD_SYNC_SELECTION_FILE": "/home/alice/.config/filecloud/work-selection.json"},
    "library watch": {"interval": "30s", "FILECLOUD_SYNC_SELECTION_FILE": "/home/alice/.config/filecloud/work-selection.json"}
  }
}
```

如果 `sync` 和 `watch` 始终使用同一份选择文件，也可把该路径放到 `defaults`。配置只支持下面三个已有的 Filecloud 运行时环境变量名作为路径键，不会设置进程环境，也不能用它传入其他环境变量：

| 路径键 | 适用命令 |
| --- | --- |
| `FILECLOUD_POSTGRES_DSN_FILE` | `init`、`serve`、`user add/reset-password/reset-totp`、`gc`、`integrity check`、`metadata migrate` 使用 PostgreSQL 时 |
| `FILECLOUD_SYNC_IGNORE_FILE`、`FILECLOUD_SYNC_SELECTION_FILE` | `library bind/check-directory/sync/watch/restore` |

路径键缺省时读同名环境变量，设为 `""` 时不使用该环境变量。忽略规则和选择文件仍用各自已有的格式，`watch` 每轮重新读取这两个文件，而非重新读取 CLI 配置。不要在 CLI 配置文件里写密码、令牌、验证码或 DSN 内容；`password-stdin`、`token-stdin`、`totp-stdin` 只控制读取标准输入，DSN 内容仍放在独立的私有文件中。使用受信任的配置文件，尤其不要从不可信来源加载包含服务端选项或确认参数的文件。

## 3. 本机快速启动

下面的命令适合在当前用户下试用。数据目录必须先初始化，不能创建一个空目录后直接运行 `serve`。

```bash
DATA_DIR="$HOME/Documents/filecloud/data"

./filecloud-server init --data-dir "$DATA_DIR"
```

未指定后端时使用 SQLite，初始化会创建：

```text
<data-dir>/
  .filecloud.lock
  metadata.db
  objects/
  tmp/
```

### 可选：用 PostgreSQL 16 初始化新服务端

预先创建一个专用 UTF-8 数据库；服务账号需有 `CONNECT`、在库中创建和维护 `filecloud` schema 的权限，无需超级用户。将连接配置置于只有该账号可读的文件（Unix 权限 `0600` 或 `0400`）。文件可使用 PostgreSQL URL 或 pgx 键值 DSN（可多行）。例如，本机 peer 认证可用 `host=/var/run/postgresql dbname=filecloud user=filecloud sslmode=disable`；TCP 默认要求 `sslmode=verify-full`、与证书匹配的数据库主机名和可信 CA（可通过 `sslrootcert` 配置），不会自动降级。不要将包含密码的 DSN 放进命令行或日志。直接连接启用 `fsync=on` 的主库；服务端连接强制 `synchronous_commit=on`，确保清理对象前元数据已持久化。不要使用事务池代理。

```bash
export FILECLOUD_POSTGRES_DSN_FILE=/run/secrets/filecloud-postgres-dsn
./filecloud-server init --metadata-backend postgres --data-dir "$DATA_DIR"
```

`--metadata-backend` 只在 `init` 选择一次。`serve`、`user`、`gc` 和 `integrity check` 根据数据目录自动识别后端。通过 systemd 启动和运行维护命令时，使用同一份包含 `FILECLOUD_POSTGRES_DSN_FILE` 路径的 CLI 配置文件，或设置同名环境变量（systemd 在 `[Service]` 中设置 `Environment=FILECLOUD_POSTGRES_DSN_FILE=...`）。PostgreSQL 模式的 `metadata-backend.json` 与数据库中的实例标识配对，内容对象仍保存在 `objects/`。数据库不可用或配对错误时不会创建 SQLite 替代库。初始化意外中断时，用同一目录、同一数据库重跑 `init`。已有 SQLite 实例不会自动转库。每个数据库仅供一个 Filecloud 服务端使用；数据库所有权连接丢失后检查连接、确认旧进程已退出，再重启服务。客户端无需任何数据库配置。

**未启用 TLS 的 PostgreSQL TCP：** 只建议在本机或受信任的隔离网络使用。保留原 DSN 的 TCP 主机、端口和凭据，不用改成 Unix socket；即使 DSN 写有 `sslmode=verify-full`，指定 `--postgres-no-tls` 或设置 JSON 的 `"postgres-no-tls": true` 后，本次命令对所有 TCP 主选及备选连接（含所有权、业务和维护连接）均使用明文，不读取 TLS 证书。这不是跳过证书验证，不会取消 `channel_binding=require` 等认证要求；要求 TLS 的认证或服务器规则与明文连接不兼容。示例（使用上面的 `FILECLOUD_POSTGRES_DSN_FILE`）：

```bash
./filecloud-server init --metadata-backend postgres --data-dir "$DATA_DIR" --postgres-no-tls
./filecloud-server serve --data-dir "$DATA_DIR" --postgres-no-tls
# 停服后执行维护命令
./filecloud-server integrity check --data-dir "$DATA_DIR" --postgres-no-tls
```

该选项不改写 DSN 或后端标记；需要明文 TCP 的每次 `init`、`serve`、`user add`、`user reset-password`、`user reset-totp`、`gc`、`integrity check` 及 `metadata migrate`（包括 `--dry-run`）都须通过命令行或 JSON 启用。若 JSON 已启用明文，可用 `--postgres-no-tls=false` 为本次命令恢复默认 TLS 策略。

### 停服迁移已有 SQLite 实例到 PostgreSQL

`filecloud-server metadata migrate` 仅支持从 Filecloud 的 SQLite 元数据表结构版本 v18（不是 SQLite 引擎版本）迁移到 PostgreSQL 16，保持原数据目录、`objects/`、客户端绑定和访问协议不变。不执行 PostgreSQL → SQLite 反向转库。迁移期间需停服并关闭自动重启，禁止 `serve`、维护命令及其他程序同时写源 SQLite、目标数据库或数据目录。

1. 停服后，先将整个数据目录（包括 `metadata.db`、任何 SQLite 旁文件和 `objects/`）一起备份。用当前版本的 `filecloud-server init --data-dir "$DATA_DIR"` 将已知旧版本的 SQLite 实例升级到元数据表结构 v18。迁移只接受没有 `metadata.db-wal`、`metadata.db-shm` 或 `metadata.db-journal` 的自包含 `metadata.db`。如果发现这些文件，**不要手动删除或只复制主文件**。在确认没有连接后，用一个有写权限的 SQLite 工具连接原库完成正常恢复；例如 `sqlite3 "$DATA_DIR/metadata.db" 'PRAGMA wal_checkpoint(TRUNCATE); PRAGMA journal_mode=DELETE;'`。确认 checkpoint 未遇到占用、journal 模式返回 `delete`，工具正常关闭且旁文件消失。如果无法恢复，请停止迁移并检查源备份。完成升级或恢复后保持停服，再备份整个数据目录，然后继续。
2. 准备独立、空的 PostgreSQL UTF-8 主库（与新库部署相同的连接策略、`fsync=on` 和应用角色配置）。不要先在目标执行 `filecloud-server init`。目标应只含系统对象，允许空的 `public` 和 `filecloud` schema；不得有逻辑复制 publication，也不得用已有或此前导入过的 Filecloud 数据库。迁移角色的默认权限不得向 `PUBLIC` 开放 Filecloud 的表、视图或序列，也不能允许 `PUBLIC` 在 `filecloud` schema 创建对象。用 [CLI 配置文件](#用配置文件设置-cli-选项)或环境变量 `FILECLOUD_POSTGRES_DSN_FILE` 指向私有 DSN 文件。
3. 在原数据目录运行下列命令，先检查后正式迁移。若目标库在受信任的隔离网络上且未启用 TLS，须为两个命令都加 `--postgres-no-tls`，或在 CLI 配置文件中将 `postgres-no-tls` 设为 `true`。两者都持有源数据目录锁与目标 PostgreSQL 所有权锁。`--dry-run` 实际检查源版本、编码、旁文件、业务表结构和行数，以及目标可用性、是否空库和权限，不写源、目标 schema、文件或后端标记；逐行验证只在正式导入时执行。成功时以 JSON 输出 `dry_run`、`from`、`to`、当前 `backend` 和逐表行数 `tables`，不含业务值。

   ```bash
   export FILECLOUD_POSTGRES_DSN_FILE=/run/secrets/filecloud-postgres-dsn
   filecloud-server metadata migrate --data-dir "$DATA_DIR" --to postgres --dry-run
   filecloud-server metadata migrate --data-dir "$DATA_DIR" --to postgres
   ```

4. 正式导入和数据验证成功后，命令切换后端并保留字节不变的 `metadata.sqlite-backup.db`。保持停服，使用同一个 DSN 文件运行 `integrity check --data-dir "$DATA_DIR"` 和 `gc --data-dir "$DATA_DIR" --dry-run`，核对预期资料库和 Head；通过后让服务使用同一 DSN 文件和原数据目录重新上线。保护 SQLite 归档（包含登录和认证数据），按 PostgreSQL 流程制作新的成组备份。

**失败和恢复（先确认所有 Filecloud 进程已停）：**

- 只有 `metadata.db`、没有 `metadata-backend.json`：SQLite 仍是后端，可直接用原目录启动。不确定目标 COMMIT 是否成功时，不要用该导入结果切换后端；保留目标供检查，重试时配置新的专用空库。即使旧目标数据看起来正确，SQLite 也可能已经接受了新写入。命令不会覆盖或接管那份导入。
- `metadata.db` 与 `metadata-backend.json` 同时存在、且没有 `metadata.sqlite-backup.db`：切换中断，正常命令会拒绝启动。确认标记来自本次迁移，再将它移出数据目录保存，不移动 SQLite 主文件或对象；确认目录变更已落盘后可重新启动 SQLite。不要用 `init` 或自行移走 SQLite 主文件来继续使用旧导入；要迁移请从当前 SQLite 对新的空目标重跑。
- 只有就绪的 `metadata-backend.json` 和 `metadata.sqlite-backup.db`：归档步骤已经可见，即使进程没有返回成功，也不要立即回到 SQLite。确认配置的目标是本次迁移的数据库（`filecloud.store_identity` 匹配标记的 `store_id`），并运行上述停服完整性和 GC 预检；配对或验证失败时保持停服。若**能确认 PostgreSQL 从未接受业务写入或 GC**，可退回切换前状态：先将 SQLite 归档恢复为 `metadata.db`，同步目录，再将后端标记移出保存并同步目录。只要 PostgreSQL 已接受写入或清理对象，SQLite 归档就不是安全的反向迁移方式，应按数据库与对象目录成组备份恢复。遇到其他文件组合请保持停服，先核对完整备份，不猜测后端。

### 创建本地账号

然后创建用户。新设的账号密码须为有效 UTF-8，长度为 6–18 个 Unicode 码点（含两端），不做归一化或去除首尾空白。该要求仅适用于 Web 修改密码、管理员开户和重置密码，以及服务端 CLI 开户和重置密码。已有密码仍可登录并用作修改密码时的当前密码；WebDAV 应用密码不受此长度规则影响。zsh 和 Bash 的 `read` 参数不同，请按当前 shell 选择命令。

zsh：

```zsh
IFS= read -rs 'PASSWORD?Password: '
printf '\n'
printf '%s\n' "$PASSWORD" |
  ./filecloud-server user add \
    --data-dir "$DATA_DIR" \
    --username ming \
    --password-stdin
unset PASSWORD
```

Bash：

```bash
IFS= read -rsp "Password: " PASSWORD
printf '\n'
printf '%s\n' "$PASSWORD" |
  ./filecloud-server user add \
    --data-dir "$DATA_DIR" \
    --username ming \
    --password-stdin
unset PASSWORD
```

启动服务：

```bash
./filecloud-server serve \
  --data-dir "$DATA_DIR" \
  --listen 127.0.0.1:8080
```

成功后会输出：

```text
listening on 127.0.0.1:8080
```

在另一个终端检查服务：

```bash
curl -fsS http://127.0.0.1:8080/healthz
curl -fsS http://127.0.0.1:8080/readyz
```

正常响应为：

```json
{"RetCode":0,"Message":"success"}
```

`healthz` 只检查 HTTP 进程是否存活。`readyz` 还会检查数据库、对象目录写入能力和数据目录锁。

### 启用网页入口

Web 控制台和 WebDAV 网络盘共用一个公开地址。要在本机启用网页入口（WebDAV 仍默认关闭），请用以下命令**替换**上面的 `serve` 命令，然后打开 `http://127.0.0.1:8080/`：

```bash
./filecloud-server serve --data-dir "$DATA_DIR" --site-url http://127.0.0.1:8080
```

`--site-url` 填浏览器和网络盘客户端使用的访问地址（协议、主机及可选端口，不含路径、尾斜杠、账号信息或查询参数）。启用 Web 时监听回环地址；只有回环来源可使用 HTTP。页面、样式与图像都在二进制内，不用部署静态目录。浏览器登录使用独立的 HttpOnly、SameSite 会话 cookie；HTTPS 配置还会设置 Secure。资料库和文件列表需要 JavaScript：`/v1/libraries` 用于列库，`PUT /v1/libraries/{id}` 用于建库，`GET /v1/libraries/{id}/files` 用于读取目录；反向代理需将整个公开 origin 转发到同一服务。会话最长 30 天，退出只撤销本次登录。移除 `--site-url` 和 Web 管理员参数后重启，即可同时关闭网页和网络盘。

**管理员授权**：先在停服的主机上用 `user add` 创建第一个账号。用 `--site-url` 启用网页后，按需为每个管理员重复指定 `--web-admin-user ACCOUNT_NAME`。服务端按规范用户名解析已有账号，配置不存在的账号将拒绝启动；默认没有 Web 管理员。已配置的管理员不能在网页中修改登录用户名。移除某个账号参数并重启后，该账号旧的浏览器会话随即失去管理权限，自己的资料库仍可访问。保留本机停服管理命令作为救援入口。

**用户设置**：普通账号可修改登录用户名（不是昵称），已有会话和资料库不受影响。用户上传的头像只对自己可见。

### 资料库管理与分享

升级前停服并备份数据目录和对应的 PostgreSQL 数据库。新版启动时迁移到 SQLite v18 或 PostgreSQL P5，在后台为现有文件和目录建立统一索引。升级期间请为新增索引预留元数据空间；首次整理耗时取决于文件和目录数量。先更新服务端，再更新桌面客户端；回退旧版时请使用升级前备份。

- **登录设备**：在「用户设置 → 登录设备」查看登录时间、最近活动和当前会话。注销单个会话或其他所有会话前，会先提示核对；当前会话会保留。最近活动按约五分钟间隔更新，旧会话可能缺少客户端类型。WebDAV 应用密码单独管理。
- **管理资料库**：在「资料库 → … → 管理资料库」打开弹窗，直接重命名，或点击「删除资料库」后输入原名确认删除。删除保留原 ID 和名称 30 天，不发布空目录，设备保留本地文件并停止同步。到期前可在侧栏「最近删除」中恢复。恢复后回到设备点击「立即重试」继续同步。原分享、收集链接与 WebDAV 应用密码不会恢复。到期后无法再恢复，在线 GC 在空闲轮次清理到期资料库；关闭在线 GC 会推迟清理。
- **分享**：在文件或文件夹的「… → 只读分享」弹窗中创建 1–365 天有效的链接，可设置密码。关闭弹窗回到原文件列表。建议将密码与链接分开发送。访客无需登录即可下载固定版本，目录下载为 ZIP。移除分享路径、快照过期或撤销后停止下载。
- **我的分享**：点名称查看地址，或点列表右侧的复制图标直接复制链接。点「… → 设置到期时间」，按本地时间选择未来 365 天内的日期与时分，已过期的链接也可重新设置。修改到期时间后原地址继续适用，不延长历史快照保留期，不重置收集额度。点「… → 撤销链接」后，核对目标并确认，所有已发出的地址会立即失效。旧版只保存地址摘要，升级后显示的是同一份分享的另一条地址，两条地址共用密码、到期时间和撤销状态。反向代理请避免记录 `/s/` 后的访问码。
- **收集文件**：进入目标目录，点工具栏右侧「… → 收集文件」。访客只能提交，不能浏览或覆盖文件。每个链接限成功提交 100 份，每份最多 32 MiB；同名自动编号。上传仍受服务端的账号上传预算、并发和空间限制。多人同时提交时，若提示「服务繁忙」，请稍后重新选择文件提交；被限流的请求不占用收集份数。链接可以提前撤销。
- **收藏与最近访问**：用行菜单收藏文件或目录；打开文件或目录后可从「最近访问」找回。按账号、资料库和路径记录，移除路径时清除相应收藏和访问记录。

**账号安全**：普通用户和管理员均可打开「头像 → 用户设置 → 账号安全」修改密码或设置认证器两步验证。修改密码后，所有设备上的 Web、CLI 和桌面会话以及 WebDAV 应用密码都会失效；两步验证开关仅撤销会话，不影响 WebDAV 应用密码。丢失认证器时，另一位 Web 管理员核实用户身份后可在「管理设置 → 账号管理」在线清除目标账号的 TOTP；没有可用的 Web 管理员时仍可停服救援。参见[操作和救援说明（中文 / English）](account-security.md)。

网页上的日期和时间按浏览器当前时区显示；将鼠标停在时间上可查看时区名称。

**日常操作**：未登录时，打开 `/` 会直接进入登录页；登录后进入「我的资料库」。「大小」列统计各库当前发布版本中的全部文件，不含历史版本和回收站；尚未发布的库显示 `0 B`。点击标题旁的「创建资料库」，在弹窗输入名称并确认。点击资料库所在行的「… → 详情」，可在弹窗中查看资料库信息，点击复制图标即可复制资料库 ID；已发布的资料库还可复制当前 Head。按 Esc 或点「关闭」回到当前列表。点击资料库名称则直接打开当前发布版本的文件列表。普通目录链接打开或刷新时显示最新发布版本；如果链接带有 `commit`，则会停留在指定版本。接近列表底部时会继续加载同一版本的目录项。点击文件名会在当前列表上打开查看器。用底部按钮或键盘 ← / → 翻看打开时列表中已显示的文件；点右上角「关闭预览」、按 Esc 或用浏览器返回键，回到原来的列表和滚动位置。要单独打开或分享固定版本的链接，可用浏览器的新标签页功能；访问仍需登录资料库所有者账号。

**管理文件**：点路径左侧的箭头返回上一级，点路径中的目录名可直接跳转。空间不足时，点当前目录名旁的下拉箭头选择上级目录。在工具栏右侧点带加号的文件夹图标新建文件夹。点文件或文件夹右侧的「…」可重命名、移动、复制或删除。移动和复制限同一资料库；在弹窗中点文件夹进入，点上方路径返回，最后点「移动到此处」或「复制到此处」。重名时可换位置或选择保留两个，系统会给新条目加编号。同目录复制默认保留两个。固定版本页可下载；要整理文件，请回到当前版本。

**批量操作**：勾选名称旁的方框，或用 Ctrl/⌘ 点击逐个选择、Shift 点击连选。**表头全选和 Ctrl/⌘+A 会选中当前目录的所有条目，包括尚未滚动到的页面。** 可取消勾选个别条目，按 Esc 取消选择。批量移动、复制或删除一次生效。遇到名称冲突、网络盘写锁或其他设备已更新资料库，整批不执行。核对提示和最新列表后重新操作。

**下载**：单个文件可从「… → 下载」保存原文件。文件夹可选「打包下载」；多选后也可点工具栏的「打包下载」。ZIP 保留相对路径和空文件夹，按原始大小打包，请预留足够磁盘空间。一次最多打包 100,000 个文件和目录，路径名合计最多 32 MiB，超出时请分批下载。

**上传文件**：进入资料库或子目录，点工具栏右侧的上传图标可多选文件，也可以直接拖入文件。新建的空资料库无需先绑定设备或启用 WebDAV。搜索结果和固定版本页面请先返回当前文件列表。右下角显示总进度和单项速度、大小；收起列表仍能查看进度和结果。可取消排队或传输中的文件，失败后可单独重试或点击「重试失败项」。「正在保存」表示内容已传完，正在等待服务端确认。成功后目录自动刷新，已绑定设备下次同步时接收新版本。

**断点续传与秒传**：传输时浏览器离线，保持页面打开，联网后会自动继续。短暂网络错误会自动重试，仍失败可点「重试」。刷新、关闭网页或重启服务后，回到原资料库的目标目录，重新选择原文件或文件夹即可。浏览器会重新读取本地内容，跳过同一资料库里已核对的完整块。未发布的块默认有 24 小时的 GC 宽限期，已清理的部分会重新上传。

任务显示「秒传完成」时，本次无需发送文件正文，仍需读取并校验文件。只改动部分内容时，面板分别显示上传量和复用量。文件按固定 4 MiB 分块，少量原位修改只传变动块；在文件开头插入内容可能使后续块全部变化。

上传单个文件遇到同名时可选「跳过」「保留两个」（自动编号）或「替换」（原内容保留在版本历史中），也可应用到本批其余同名文件。若其他设备期间又改了目标，网页会再次询问。遇到网络盘写锁，先让编辑者保存并关闭文档；若提示未能确认上传结果，先检查文件列表和版本历史，再决定是否重试。

**上传文件夹**：点工具栏右侧「… → 上传文件夹」或直接拖入文件夹，保留内部目录结构。浏览器选择框通常只返回文件，**需要保留空目录时，请用支持目录拖放的浏览器（如 Chromium）直接拖入**。每个顶层文件夹单独显示进度、取消和重试；遇到重名可跳过或保留两个，不会合并或覆盖云端目录。单个文件夹最多 10,000 个文件和子目录，发布清单最多 24 MiB。整个文件夹成功后才会出现在云端；名称不合法或传输中取消时不会留下半个目录。

**预览文件**：文本、Markdown、日志、CSV、配置和常见源码按 UTF-8 原文显示（最多前 256 KiB）；HTML 和 SVG 只显示源码。JPEG、PNG、WebP 和 GIF 默认整张适应窗口。可用滚轮或「＋ / −」逐级缩放，也可点「原始尺寸」按原始大小查看。放大后可拖动图片查看各处，点「适应窗口」回到全图；触屏在全图状态下左右滑动可切换文件。切换文件或重新打开预览时会恢复全图。PDF 使用浏览器内置阅读器。Word（`.docx`）按正文段落显示；Excel（`.xlsx`）显示前 8 张可见工作表，每张最多 100 行、26 列，公式显示文件中保存的结果。多张工作表时，点击预览底部的表名或左侧箭头切换，标签栏可横向滚动。焦点在表名上时，也可以用 ← / → 切换，Home / End 跳到首张或末张表。两种 Office 预览均为只读，文件不发送给第三方。单个文件最多 12 MiB，预览文字最多 256 KiB。要查看完整排版、图表或旧版 `.doc`、`.xls`，点「下载原文件」在本地打开。

**查找与预览**：侧栏「全局搜索」按文件名或文件夹名跨资料库查找，可限定资料库、类型和修改日期。全局搜索与相册共用服务端索引，滚动自动加载。相册按文件修改时间从新到旧排列 JPEG、PNG、GIF、WebP 图片，以本地月份分组。可按照片名或资料库筛选。首次升级或刚同步后显示「正在整理照片…」时，页面会自动重试。刷新相册可查看浏览期间加入的照片。选中文件名后可用空格快速预览，用左右键切换已列出的文件，点全屏图标铺满窗口，Esc 返回原位置。

**整理文件**：行菜单「显示简介」可查看路径、大小、修改时间、版本和当前有效链接数。文件夹菜单可选颜色和图标，外观按账号和路径保存。把目录内的一个或多个条目拖到文件夹或上级路径，在移动弹窗确认；触屏或键盘也可直接使用「移动」。

**存储空间**：分类图按视频、图片、文档、音频、其他展示当前文件逻辑大小。已用内容空间按资料库去重，含历史与回收站。展开各资料库用量可查看历史版本和预计可清理量，进入「保留设置」才可修改策略。

「大文件」默认列出所有活动资料库中最大的 20 个文件。可按资料库或文件类型筛选，点「查看全部」再向下滚动。点击文件名预览，点击位置打开所在目录。多选后确认移入回收站，删除会同步到其他设备，历史版本、回收站或其他文件仍引用的内容块会继续占用空间。跨库操作依次执行，每库最多 1,000 项；若中途失败，先核对各库文件列表和回收站再继续。

**分享统计**：「我的分享 → 查看链接」显示从升级起统计的打开次数、只读下载请求次数和最近访问时间。访问按有效链接页面的 GET 请求计数，包含密码输入页；密码验证失败不会增加下载数。

**查看历史**：点击文件旁的「… → 历史版本」可查看这个文件的版本记录。桌面在列表右侧打开版本栏，窄屏切换为单栏；点「关闭」或在栏内按 Esc 回到原列表。顶部显示打开列表时的文件版本，下方按从新到旧的顺序列出该路径的变更。点击版本名称或时间，可就地展开修改时间、内容标识和版本标识。点「加载更早的记录」继续查看。

**文件夹大小**：网页和桌面的「资料库 → 浏览文件」按当前快照显示逻辑字节数。同一份内容出现在两个路径会计两次；历史和回收站不计入。首次看到的文件夹可能先显示「统计中…」，可以继续打开目录或翻页；结果会自动填入。空文件夹显示 `0 B`，读取失败显示「大小暂不可用」，重新进入目录可重试。

**在资料库内搜索文件名**：从根目录或任意子目录，在顶部「在此资料库搜索文件名」输入文件名的一部分，如 `合同`。搜索从这个库当前已发布版本的根目录开始，不区分英文大小写。每行都显示库内完整路径；点文件名可预览，点「… → 版本历史」可查看该路径的历史。结果分批读取：长列表滚动到底部会继续查找，也可点「继续搜索」，直到提示搜索完成或没有匹配；遇到读取错误可原地重试。搜索期间即使其他设备发布了新版本，也会查完开始时的同一快照。清空输入框、在输入框按 Esc 或点「返回文件列表」，可回到之前浏览的目录。默认仅搜索文件名；可在搜索结果中选择「文件夹」「文件和文件夹」或指定文件类型，并按本地日期筛选该日及以后修改的条目。「清除筛选」保留搜索词，退出搜索会重置筛选条件。不查正文、其他资料库、回收站或旧快照。其他页面的筛选保持原范围。

**操作文件版本**：点版本行右侧的「…」打开操作菜单。文件的当前版本只提供下载；只有更早的版本才能恢复或删除。选「下载版本」直接按原文件名保存；选「恢复版本」并核对弹窗中的路径和时间后确认，会把所选文件的内容和修改时间发布为新版本，其他文件保持不变；绑定设备在下次同步时收到变更。如果内容和修改时间都已相同，页面提示「文件已与所选版本相同」，不创建新提交。选「删除版本」并确认，该记录进入资料库回收站，当前文件不变。侧栏会在原位置提示「版本已删除」，无需重新打开文件列表。打开列表后如果有设备发布了新版本，请重新打开资料库，核对后再操作。

**回收站**：文件或目录旁选「… → 删除」，在弹窗核对路径或条目数量后点「确认删除」，条目会移入回收站；设备同步发布的删除也会出现在同一回收站。回收站按行显示名称、原位置、删除时间和到期时间，可按名称或原路径筛选本页。点击名称或从行内「…」选择恢复，在弹窗中核对后确认。整个目录只显示一条记录，包括子目录和空目录。「恢复整个目录」或「恢复文件」会向前发布，其他设备下次同步收到。恢复路径留空表示原路径，已占用时须改名或取消，不会覆盖或合并。随条目保留删除时可见的文件版本，先前已单独移入回收站的版本维持自己的到期日。「放回版本列表」不会替换当前文件。同步协议按路径识别删除；移动或改名后，原路径也可能出现在回收站。

回收站会在滚动到接近底部时自动追加条目。点「全选已显示项」或在列表内按 Ctrl+A（macOS：⌘A），可选中已加载且符合筛选的条目。Shift 点击连续选择两项之间的范围；Ctrl 点击（macOS：⌘ 点击）逐项加选或取消。筛选隐藏的条目会取消勾选。点「恢复所选」并确认，文件和目录回到原位置，历史版本只放回版本列表。若目标已占用或有记录已失效，整批不恢复；同名项目可以单独指定新路径恢复。批量恢复和永久删除每次最多 100 项。点「永久删除所选」后仍须核对数量并确认。只删除一条时，选该行「… → 永久删除」，核对原路径后确认，不影响其他勾选项。文件、目录和版本记录都可删除，确认前可取消。删除后不再能从回收站恢复，但当前文件和历史快照不变；实际空间由日常 GC 按保留和引用情况回收。

**保留设置**：创建资料库时，两项留空分别跟随服务端 `serve --trash-days`（初始默认 30）和 `--history-days`（初始默认 60）。全局设置保存在服务端，重启时省略参数会沿用上次设置。管理员缩短全局历史期时，若有跟随默认的资料库，首次启动会输出预计影响；核对后按提示添加 `--confirm-history-preview` 再启动。CLI 创建可用 `--trash-days`、`--history-days` 分别覆盖。进入资料库侧栏「保留设置」可以修改或恢复跟随默认；缩短历史保留期时先核对预计过期的快照和可释放的内容块字节，再确认。回收站倒计时从服务端确认删除开始，修改设置不追溯已有条目。历史快照从服务端发布时算，当前快照不受期限限制。升级前的资料库保持永久历史，须所有者主动取消「永久保留历史」；旧提交没有服务端发布时间，从升级时起计时。升级前已隐藏的版本记录不会凭空获得新的删除日期。

**管理与维护**：管理员从「头像 → 管理设置」进入「服务管理」。「账号管理」先按用户名列出账号、角色和创建日期，可按用户名筛选。点击「创建账号」在线开户，或点击目标账号的「… → 重置密码」，在弹窗中核对账号、输入 6–18 个字符的新密码并确认；完成后仍停留在原列表。确认重置会撤销目标用户所有 Web、CLI 和桌面会话以及 WebDAV 应用密码，但不会关闭已开启的两步验证，也不赋予管理员直接读取其他资料库的权限。删除普通账号时，从该行的「… → 删除账号」核对账号名和资料库数量后确认。账号、全部资料库（含服务端文件、历史和回收站）、登录会话及应用密码一并删除，设备上已有的本地副本保留。管理员账号不能通过网页删除。如磁盘清理中断，可按下文的离线 GC 流程清理超过宽限期的未引用对象。「服务概览 → 状态」展示运行环境、服务器所在机器的物理内存用量（已用、总量及使用率，不计交换空间）和数据盘可用空间的当前快照。无法读取物理内存时显示「未知」；「重新检查」单独刷新进程存活和存储就绪状态。「数据库」可查看当前元数据引擎、版本与连接池用量，「构建信息」可查看版本、提交和构建时间。日常 GC 在服务进程内自动执行。手动运行 `gc`、完整性检查，以及备份或恢复整个数据目录时，仍须停服。

**共享读取并发**：管理员在「头像 → 管理设置 → 文件访问」可调整服务器全局并发上限和每账号并发上限，初始值分别为 50 和 20。两项各接受 1–1000 的整数；每个账号同时受全局上限约束。CLI 历史查询、文件版本查询、目录浏览、文件预览和 WebDAV 目录列举等操作共享这些读取名额。无名额时拒绝新请求（HTTP 429），不排队。保存后立即以新上限接纳请求，不中断已开始的请求；设置在重启后保留，不改变同步对象传输或 Head 校验的并发限制。

主机也可显式传入 `serve --history-global-capacity N`、`--history-user-capacity N`（仍接受任意正整数）。每个参数只覆盖本次启动的对应值，不会写入数据库；未传的值使用已保存设置。网页保存会立即替换两项生效值并将它们持久化；下次启动若再次传入参数，该字段仍由参数覆盖。

### 启用 WebDAV 网络盘

```bash
./filecloud-server serve --data-dir "$DATA_DIR" --site-url https://cloud.example.com --web-admin-user ACCOUNT_NAME
```

将 `ACCOUNT_NAME` 换为已有管理员账号。用该账号登录，进入右上角「头像 → 管理设置 → 文件访问」，开启「WebDAV 网络盘」。新安装和从旧版升级时均默认关闭；更改对所有资料库的新请求立即生效，重启后保留。关闭不会删除已有应用密码，重新开启后仍可使用尚未过期或撤销的凭据。

从 `v0.4.0` 升级时，将原 `--web-origin` 和 `--dav-origin` 统一改为 `--site-url`，网页入口从 `/web/` 改为 `/`，同步 API 和 `/dav/` 路径不变。升级后若 `/dav/` 返回 `404`，先检查上述开关。

`--site-url` 是 Web 和 WebDAV 共用的访问地址。`--listen` 仍独立控制本机监听地址，默认为 `127.0.0.1:8080`。只在本机使用时，可将示例中的公开地址换成 `http://127.0.0.1:8080`。

在 Web 打开资料库，选择侧栏「应用密码」，点击标题右侧的「创建应用密码」，在弹窗中填写凭据名称并确认。复制挂载地址，在网络盘登录框填写页面给出的**挂载用户名和应用密码**，不要填账号主密码。密码只显示一次，有效期一年。每个凭据只访问一个库，可以多台设备共用；若要分别撤销，请分别签发。从列表的「… → 查看」可查看挂载信息；选择「删除」并确认会撤销该凭据、释放写锁并将它从列表移除。退出网页不会中断网络盘，修改或重置账号密码会撤销所有应用密码。

生产环境用 HTTPS 代理保留 Host、Authorization、Destination、If、Lock-Token、Depth、Range 及全部 DAV 方法，不记录含凭据的请求头。下方 nginx 示例的 `40m` 足够处理同步对象和网页分块上传（每个内容块最多 4 MiB，最终发布请求最多 24 MiB）。通过 WebDAV 上传更大的单文件时，为 `/dav/` 配置相应的 `client_max_body_size`，保留流式转发并按传输时长设置超时。

发现 `423` 时先让持锁的编辑器保存并关闭；`412` 表示版本已变，先另存草稿再重新打开；`428` 表示客户端没有提供覆盖所需的 ETag 或写锁。锁冲突时原生客户端保留待发布修改，解锁后重跑 `library sync`。误删到本库「回收站」恢复；覆盖错了去文件「历史版本」。具体客户端和测试环境见[WebDAV 验收记录](../acceptance/webdav-office.md)。

用 `rclone mount` 挂载 WebDAV 时，建议只读访问。实测 `--vfs-cache-mode writes` 会先让编辑器显示保存成功，再在后台收到 `428`，远端仍是旧版。遇到这种情况，请先把本地修改另存到挂载目录之外，再核对云端版本。

## 4. Linux 生产部署

以下示例使用：

```text
服务端程序：/usr/local/bin/filecloud-server
客户端程序：/usr/local/bin/filecloud-client
数据：/var/lib/filecloud
监听：127.0.0.1:8080
用户：filecloud
```

创建系统用户和数据目录：

```bash
sudo useradd \
  --system \
  --home-dir /var/lib/filecloud \
  --shell /usr/sbin/nologin \
  filecloud

sudo install -d -o filecloud -g filecloud -m 0700 /var/lib/filecloud
sudo -u filecloud /usr/local/bin/filecloud-server init --data-dir /var/lib/filecloud
```

创建第一个用户。`user add` 和 `user reset-password` 会取得数据目录管理锁，应在服务停止时执行。两者都要求新密码为 6–18 个 Unicode 码点。

zsh：

```zsh
IFS= read -rs 'PASSWORD?Password: '
printf '\n'
printf '%s\n' "$PASSWORD" |
  sudo -u filecloud /usr/local/bin/filecloud-server user add \
    --data-dir /var/lib/filecloud \
    --username alice \
    --password-stdin
unset PASSWORD
```

Bash：

```bash
IFS= read -rsp "Password: " PASSWORD
printf '\n'
printf '%s\n' "$PASSWORD" |
  sudo -u filecloud /usr/local/bin/filecloud-server user add \
    --data-dir /var/lib/filecloud \
    --username alice \
    --password-stdin
unset PASSWORD
```

创建 `/etc/systemd/system/filecloud.service`：

```ini
[Unit]
Description=Filecloud server
After=network.target

[Service]
Type=simple
User=filecloud
Group=filecloud
UMask=0077
ExecStart=/usr/local/bin/filecloud-server serve --data-dir /var/lib/filecloud --listen 127.0.0.1:8080
Restart=on-failure
RestartSec=3s
TimeoutStopSec=10s
NoNewPrivileges=true
PrivateTmp=true
ProtectSystem=strict
ProtectHome=true
ReadWritePaths=/var/lib/filecloud

[Install]
WantedBy=multi-user.target
```

启动并查看日志：

```bash
sudo systemctl daemon-reload
sudo systemctl enable --now filecloud
sudo systemctl status filecloud
sudo journalctl -u filecloud -f
```

服务收到 `SIGTERM` 后会停止接收新请求，并在最多 5 秒内等待正在处理的请求结束。

### 新增用户或重置密码

先停止服务：

```bash
sudo systemctl stop filecloud
```

新增用户使用前面的 `user add`。重置密码前，zsh 运行 `IFS= read -rs 'PASSWORD?Password: '`，Bash 运行 `IFS= read -rsp "Password: " PASSWORD`，然后执行：

```bash
printf '\n'
printf '%s\n' "$PASSWORD" |
  sudo -u filecloud /usr/local/bin/filecloud-server user reset-password \
    --data-dir /var/lib/filecloud \
    --username alice \
    --password-stdin
unset PASSWORD
```

操作完成后重新启动：

```bash
sudo systemctl start filecloud
```

## 5. 配置 HTTPS 反向代理

客户端仅允许两类服务地址：

- 回环地址可以使用 HTTP，例如 `http://127.0.0.1:8080`。
- 非回环地址必须使用 HTTPS，例如 `https://cloud.example.com`。

因此不要把 `filecloud-server serve --listen 0.0.0.0:8080` 直接暴露到公网。若启用 Web 和 WebDAV，请为回环监听的 `serve` 加上 `--site-url https://cloud.example.com`，让代理保留浏览器的 Host（含非默认端口）。服务端不从 `X-Forwarded-Host` 推断公开地址。登录并发限制也按直连 IP 计算：使用下面的配置时，所有经过该代理的登录共享回环 IP 的并发槽（默认 1），添加 `X-Forwarded-For` 不会改变此行为。

```nginx
server {
    listen 443 ssl;
    server_name cloud.example.com;

    ssl_certificate     /etc/letsencrypt/live/cloud.example.com/fullchain.pem;
    ssl_certificate_key /etc/letsencrypt/live/cloud.example.com/privkey.pem;

    # Directory 元数据对象最大为 32 MiB，给协议头和代理留出余量。
    client_max_body_size 40m;

    # 客户端请求预算为 3 分钟，Head 校验的服务端预算为 2 分钟。
    proxy_connect_timeout 10s;
    proxy_read_timeout 300s;
    proxy_send_timeout 300s;
    proxy_request_buffering off;

    location / {
        proxy_pass http://127.0.0.1:8080;
        proxy_http_version 1.1;
        proxy_set_header Host $http_host;
    }
}
```

配置完成后检查公网地址：

```bash
curl -fsS https://cloud.example.com/healthz
curl -fsS https://cloud.example.com/readyz
```

客户端使用系统证书池验证 TLS。自签名证书必须先加入客户端操作系统的信任存储。

## 6. 客户端登录

以下示例使用 `jq` 从登录响应中读取 token。已开启两步验证的账号，请按[命令行登录说明](account-security.md#命令行登录--cli-sign-in)在标准输入的第二行提交验证码。

```bash
SERVER="https://cloud.example.com"
```

zsh：

```zsh
IFS= read -rs 'PASSWORD?Password: '
printf '\n'
LOGIN_JSON=$(
  printf '%s\n' "$PASSWORD" |
    filecloud-client login \
      --server "$SERVER" \
      --username alice \
      --device-name laptop \
      --password-stdin
)
unset PASSWORD

TOKEN=$(printf '%s' "$LOGIN_JSON" | jq -er '.Session.AccessToken')
unset LOGIN_JSON
```

Bash 只需将第一行换成：

```bash
IFS= read -rsp "Password: " PASSWORD
```

登录 token 的有效期是 30 天。服务端数据库只保存 token 的 SHA-256 摘要，但客户端绑定后会把原始 token 保存在权限受限的客户端数据库中。不要把 token 写入命令行参数、Git 仓库或普通日志。

本机试用时，服务地址可以改为：

```bash
SERVER="http://127.0.0.1:8080"
```

## 7. 创建和查看资料库

每个资料库和每台设备都需要一个规范的小写 UUID。

Linux/macOS：

```bash
LIBRARY_ID=$(uuidgen | tr '[:upper:]' '[:lower:]')
DEVICE_ID=$(uuidgen | tr '[:upper:]' '[:lower:]')
```

Windows 用户可直接按 [PowerShell 客户端快速体验](#windows-客户端快速体验)操作。

创建资料库：

```bash
printf '%s\n' "$TOKEN" |
  filecloud-client library create \
    --server "$SERVER" \
    --library-id "$LIBRARY_ID" \
    --name "Documents" \
    --token-stdin
```

列出当前用户的资料库：

```bash
printf '%s\n' "$TOKEN" |
  filecloud-client library list \
    --server "$SERVER" \
    --token-stdin
```

查看指定资料库：

```bash
printf '%s\n' "$TOKEN" |
  filecloud-client library inspect \
    --server "$SERVER" \
    --library-id "$LIBRARY_ID" \
    --token-stdin
```

当前 CLI 没有删除资料库的子命令。

## 8. 绑定工作目录

`client-dir` 保存 `client.db`、绑定关系、同步基线和崩溃恢复日志。`worktree` 是用户实际编辑文件的目录。两者必须分开，`client-dir` 不能位于 `worktree` 内。

```bash
CLIENT_DIR="$HOME/.local/share/filecloud"
WORKTREE="$HOME/Filecloud/Documents"

mkdir -p "$CLIENT_DIR" "$WORKTREE"
```

### 空工作目录

远端为空时，首次绑定会创建初始空提交。远端已有内容时，首次绑定会下载远端内容。

```bash
printf '%s\n' "$TOKEN" |
  filecloud-client library bind \
    --client-dir "$CLIENT_DIR" \
    --server "$SERVER" \
    --library-id "$LIBRARY_ID" \
    --worktree "$WORKTREE" \
    --device-id "$DEVICE_ID" \
    --token-stdin
```

### 导入已有本地文件

只有远端资料库从未发布过提交（Head 为空）时才能首次导入非空工作目录，必须显式使用 `--import-local`：

```bash
printf '%s\n' "$TOKEN" |
  filecloud-client library bind \
    --client-dir "$CLIENT_DIR" \
    --server "$SERVER" \
    --library-id "$LIBRARY_ID" \
    --worktree "$WORKTREE" \
    --device-id "$DEVICE_ID" \
    --token-stdin \
    --import-local
```

### 和已有文件夹同步

解除同步后，要使用原文件夹，或要将另一个非空目录和已有资料库合并：先在上述 `library bind` 命令中用 `--preview-merge` 替换 `--import-local`，核对返回的上传（`Upload`）、下载（`Download`）、冲突文件（`Conflict`）清单。每类最多展示 50 个路径，`Count` 是完整数量。这一步不建立绑定，也不改动文件或发布版本。

确认后用 `--merge-existing CANDIDATE` 替换 `--preview-merge`（`CANDIDATE` 取自本次预览的 `Candidate`），再运行 `library sync`；桌面端会自动开始这轮同步。确认前本地文件或远端版本变化时要重新预览。两端快照完全一致时不重新传输文件，也不发布新版本。文件只在一边存在时保留；同路径内容不同时，服务端文件保留原名，本地内容保留为冲突文件。仅大小写不同的路径需先改名。首次合并以确认时的 Head 为父版本，把两边独有的项目都视为新增；资料库即使从 WebDAV 的非空提交开始，也可以合并。后续轮次按正常同步基线处理修改和删除。

绑定成功后，后续 `sync` 和 `watch` 从 `client.db` 读取服务地址、设备 ID 和 token，不再要求输入 token。

### 刷新绑定凭据

旧 token 过期或撤销后，即使本机还有未同步的修改、其他设备已经发布了新版本，也可以在原工作目录继续。桌面使用同一账号重新登录时会自动刷新已有绑定；个别资料库失败时，检查目录和网络连接，再到「资料库设置 → 刷新绑定凭据」重试。

CLI 请先停止 `watch`，按[客户端登录](#6-客户端登录)获取同一账号的新 `TOKEN`。保持原服务地址、资料库、设备 ID、客户端状态目录和工作目录不变：

```bash
printf '%s\n' "$TOKEN" | filecloud-client library bind --refresh-only \
  --server "$SERVER" --library-id "$LIBRARY_ID" --device-id "$DEVICE_ID" \
  --client-dir "$CLIENT_DIR" --worktree "$WORKTREE" --token-stdin
```

`--refresh-only` 只更新已有绑定的凭据，找不到绑定时停止。刷新不会改变同步基线、工作目录或待办。成功后运行 `library sync` 或恢复 `watch`；两端修改同一文件时按正常合并规则保留冲突副本。待确认的删除或历史恢复仍须先核对。若提示目录被替换或同步基线校验失败，请保留原工作目录和客户端状态目录，检查目录身份和服务端数据。

### Windows 客户端快速体验

前提：服务已启动、管理员已为你开户，`filecloud-client.exe` 已加入 `PATH`。在 PowerShell 7.4 或更高版本中运行下面的代码，将服务地址和用户名换成自己的。两个目录应位于本地固定 NTFS 卷；示例使用新的工作目录，避免覆盖现有文件。

```powershell
$ErrorActionPreference = 'Stop'
$PSNativeCommandUseErrorActionPreference = $true
$Server = 'https://cloud.example.com'
$Username = 'alice'
$LibraryId = [guid]::NewGuid().ToString()
$DeviceId = [guid]::NewGuid().ToString()
$ClientDir = Join-Path $env:LOCALAPPDATA 'Filecloud\client'
$Worktree = Join-Path $HOME "Filecloud\$LibraryId"
New-Item -ItemType Directory -Force -Path $ClientDir | Out-Null
New-Item -ItemType Directory -Path $Worktree | Out-Null

try {
    $Login = (Read-Host '密码' -MaskInput) | filecloud-client.exe login --server $Server --username $Username --device-name windows-pc --password-stdin | ConvertFrom-Json
    $Token = $Login.Session.AccessToken
    $Token | filecloud-client.exe library create --server $Server --library-id $LibraryId --name "Documents-$($LibraryId.Substring(0,8))" --token-stdin
    $Token | filecloud-client.exe library bind --client-dir $ClientDir --server $Server --library-id $LibraryId --worktree $Worktree --device-id $DeviceId --token-stdin
} finally {
    Remove-Variable Login, Token -ErrorAction SilentlyContinue
}

Set-Content -LiteralPath (Join-Path $Worktree 'hello.txt') -Value 'hello, filecloud' -Encoding utf8
filecloud-client.exe library sync --client-dir $ClientDir --worktree $Worktree
```

## 9. 同步

首次用新版同步前，先退出旧客户端，备份工作目录和客户端状态目录。新版自动将本机 `client.db` 升级到 v31；使用同一状态目录的 CLI 和桌面端请一同升级，旧客户端会拒绝打开新版数据库。回退前另存升级后的修改；恢复同一时间点的状态和文件时保留原工作目录本身，替换根目录会触发身份检查。

普通同步仍逐项检查工作目录。包括小文件在内，非空文件可以复用最近 10 分钟内核验过的内容块清单。桌面监听到变动会让相应路径的旧记录失效。Linux/ext4 首次核验前会先写回文件脏页；其他平台复用时仍读取文件核对内容块。远端更改将替换本机内容时，会先核验受影响文件的实际字节。发现旧记录与内容不符时，客户端会在落盘前重新扫描并按正常合并规则处理。

本地没有待合并修改时，接收远端批量修改、新建目录、删除、改名或移动通常只处理受影响的路径。改名和移动会在新位置安装目标，优先复用本地可校验的内容；移动整个目录的耗时仍与目录内的文件数量有关。同步中断后，重新运行同步会继续已登记的操作。请勿手动删除 `.filecloud-internal-` 开头的临时文件或恢复文件。

接收单个大文件的局部修改时，客户端可从原文件直接读取同位置且摘要匹配的内容块，省去把这些块再存一份到客户端缓存。为保留本地修改和中断回退能力，新版本仍在同目录的临时文件中完整组装。即使网络只传了一个块，也请在工作目录所在磁盘为新版完整文件留出空间，并在客户端状态目录所在磁盘为有变化的块留出空间。

查看这个工作目录最近确认到哪个版本、是否有待处理操作（源码版）：

```bash
filecloud-client library status --client-dir "$CLIENT_DIR" --worktree "$WORKTREE"
```

命令离线读取本地绑定，输出 JSON。`LibraryId` 是资料库 ID，`SyncBase` 是上次确认的本地同步基线。它不扫描工作目录，也不查询服务端 Head。`Pending` 取值如下：

| `Pending` | 含义和下一步 |
|---|---|
| `none` | 没有记录在案的待处理操作。本地文件或远端仍可能有新变化。 |
| `sync` / `restore` / `checkout` | 分别有同步发布、已确认的恢复或文件落盘尚待完成。运行普通 `sync` 继续。 |
| `delete-confirmation` | 删除保护等待确认。先核对 `Deletion.Deleted`（待删除数）和 `Deletion.Tracked`（跟踪总数），确定后再按提示运行 `sync --confirm-delete`。 |
| `restore-confirmation` | 历史恢复预览等待确认。确定要应用预览时，按提示运行 `restore --confirm`。 |

有待处理操作时，`NextCommand` 给出完整命令的参数数组，带空格的目录也是一个参数。查询本身不会执行该命令、更新基线或迁移数据库。SQLite 使用只读连接；读取 WAL 模式的数据库时，SQLite 仍可能在客户端状态目录中创建或更新 `client.db-wal` / `client.db-shm` 辅助文件。

执行一轮同步：

```bash
filecloud-client library sync \
  --client-dir "$CLIENT_DIR" \
  --worktree "$WORKTREE"
```

没有变化时输出：

```text
library already synchronized
```

持续轮询，例如每 30 秒同步一次：

```bash
filecloud-client library watch \
  --client-dir "$CLIENT_DIR" \
  --worktree "$WORKTREE" \
  --interval 30s
```

`watch` 使用定时轮询，不依赖文件系统事件。编辑器保存正好遇到扫描、上传、下载复查或发布前复查时，`watch` 会提示 `unstable worktree`，等到下一个周期重新扫描。下载时云端又有更新，会先完成固定版本的落盘，再同步后续版本。

网络暂时中断、服务端限流或临时不可用、Windows 本地文件被占用时，`watch` 会自动重试。连续失败按 1、2、4、8、16、30 秒退避，之后保持 30 秒；同时遵守原轮询间隔，成功后重置。已登记的发布先按原恢复流程处理；过期候选的确认不会转给新版本。需要确认删除、确认恢复、重新登录或核对服务器备份时仍会停止。不要同时对同一工作目录运行多个 `sync` 或 `watch`，绑定锁会拒绝并发操作。

### 多设备

第二台设备使用同一个 `SERVER` 和 `LIBRARY_ID`，但必须生成新的 `DEVICE_ID`，并使用独立的 `CLIENT_DIR` 和 `WORKTREE`。先登录，再绑定一个空工作目录即可下载现有资料库。

双方同时修改同一路径时，远端版本保留原文件名，本地版本会生成带 `Filecloud conflict` 标记的冲突副本。冲突副本也会进入资料库并同步到其他设备。

### 大量删除保护

候选提交删除超过 100 个已跟踪路径，或者删除比例达到 10% 时，同步会停止并输出一个 12 位候选前缀。桌面可在「需要处理 → 检查删除」分页核对具体路径；CLI 用同一前缀离线查看：

```bash
filecloud-client library status --client-dir "$CLIENT_DIR" --worktree "$WORKTREE" \
  --deletion-paths 0123456789ab
```

`DeletionPage.Paths` 按资料库相对路径排序，每页最多 50 项。`NextOffset` 非零时，将它作为 `--offset` 传回，并沿用同一候选前缀；零表示已到末页。清单是生成候选时的记录，浏览不会扫描或发布。若候选已变化，请重新查看状态；若升级前的候选返回 `Paths: null`，运行一次不带 `--confirm-delete` 的普通同步重新核对。确认清单无误后，按错误消息给出的前缀执行：

```bash
filecloud-client library sync \
  --client-dir "$CLIENT_DIR" \
  --worktree "$WORKTREE" \
  --confirm-delete 0123456789ab
```

不能使用更短前缀、完整 commit ID 或其他候选的前缀。

**如果是本地误删，不要确认删除。** 在桌面「检查删除」点「恢复到本机」。CLI 的等价命令是：

```bash
filecloud-client library undo-deletion --client-dir "$CLIENT_DIR" --worktree "$WORKTREE" \
  --candidate 0123456789ab
```

这会读取开始恢复时的云端快照，只补回清单里的缺失文件和目录，以及到达它们所需的父目录。已有的本机文件保留；若文件与目录同名，请先移开冲突项再试。若项目在云端当前版本也已删除，请查看云端回收站或历史。旧客户端生成的候选须先生成影响清单。

恢复不提交云端版本，不推进同步基线。安装中断时，原待办保留，普通同步和确认删除都会被阻止。用同一命令重试，或在桌面「检查删除」点「继续恢复」。恢复完成后清除待办；其他本地修改仍参与后续正常同步。

## 10. 历史浏览与安全恢复

历史命令从绑定读取服务地址、资料库和凭据，只读取已发布历史，不扫描或修改工作目录，也不推进同步基线。列出主线历史：

```bash
filecloud-client library history list \
  --client-dir "$CLIENT_DIR" \
  --worktree "$WORKTREE" \
  --page-size 100
```

输出包含完整 Commit ID。存在下一页时，末行会给出 `next_page_token`；将该值原样传回：

```bash
filecloud-client library history list \
  --client-dir "$CLIENT_DIR" \
  --worktree "$WORKTREE" \
  --page-size 100 \
  --page-token "$PAGE_TOKEN"
```

默认只列出曾经成为 Head 的主线提交。高级排查可以增加 `--include-merged`，在所属主线提交下展开已发布且由服务端证明角色的 `merge-source`：

```bash
filecloud-client library history list \
  --client-dir "$CLIENT_DIR" \
  --worktree "$WORKTREE" \
  --include-merged
```

检查提交元数据时必须使用完整的 64 位小写 Commit ID：

```bash
filecloud-client library history inspect \
  --client-dir "$CLIENT_DIR" \
  --worktree "$WORKTREE" \
  --commit "$COMMIT_ID"
```

增加 `--path` 可以检查历史文件或目录。文件只显示 File ID、大小、mtime 和 block 数，不下载内容；目录按规范名称排序并支持分页。`.` 表示历史根目录：

```bash
filecloud-client library history inspect \
  --client-dir "$CLIENT_DIR" \
  --worktree "$WORKTREE" \
  --commit "$COMMIT_ID" \
  --path . \
  --page-size 100
```

恢复前先运行一次 `sync`，确保工作目录、同步基线和服务端 Head 已收敛。恢复预览选择一个历史提交和其中存在的原路径，目标固定为相同路径：

```bash
filecloud-client library restore \
  --client-dir "$CLIENT_DIR" \
  --worktree "$WORKTREE" \
  --commit "$COMMIT_ID" \
  --path docs/report.txt
```

目录恢复执行 overlay：历史同名项覆盖当前项，当前独有项保留；`.` 对整个历史根执行相同规则。预览会持久化固定候选，显示创建、更新、类型替换、移除后代和保留当前独有路径的统计，并最多列出 100 条变化路径。预览阶段不会上传对象、改变 Head 或修改工作目录；no-op 不创建候选。

核对预览后，使用输出中的 12 位小写候选前缀精确确认：

```bash
filecloud-client library restore \
  --client-dir "$CLIENT_DIR" \
  --worktree "$WORKTREE" \
  --confirm 0123456789ab
```

恢复通过一个新的前向 Commit 发布，不会把 Head 指回旧版本。预览后若工作目录或 Head 已变化，确认会失效，必须先同步并重新预览；客户端不会自动把旧确认意图应用到新 Head。历史中不存在的源路径会返回 NotFound，不表示删除当前路径。

中断后按待处理状态继续，不必重新生成候选：尚待确认时，使用预览中的 12 位前缀执行 `library restore --confirm`；已确认但上传、发布结果核对或 checkout 尚未完成时，运行普通 `filecloud-client library sync --client-dir "$CLIENT_DIR" --worktree "$WORKTREE"`。已有待处理 checkout 时，再执行 `restore --confirm` 会提示先同步。源码版可用[离线状态命令](#9-同步)查看 `Pending` 和 `NextCommand`。

### 桌面客户端使用的本机接口（源码版）

- `filecloud-client library bindings --client-dir PATH --server URL --user-id UUID`：离线列出该服务、该账号在指定状态目录中的绑定；返回 `LibraryId`、`DeviceId`、`Worktree` 和 `Phase`（`bound` / `binding`）。未创建数据库时返回 `[]`。不会返回 token。
- `library status` 在等待确认时额外给出 `Confirmation.Kind`、`Confirmation.CandidatePrefix`。核对时应保存当时所见候选及计数，不能用刚刷新的前缀代替用户确认。
- `library sync --output=jsonl --progress` 可额外输出 `type: progress`。`Stage` 表示扫描、比对、上传、发布、接收、写入、校验或清理。`Path` 是本机工作中的库内相对路径；`Completed/Total` 和 `Bytes/TotalBytes` 是当前阶段的文件和逻辑字节数，未知总量为零。`Transferred` 和 `Rate` 表示本阶段实际传输的内容块字节及平均字节/秒。不要把含路径的进度流转发到外部日志。
- `library sync --output=jsonl` 保留既有目录及确认参数，每行一条 JSON。实际完成初始扫描时发 `scan_completed`；终态 `result` 携带 `outcome`（`ok`、`no_change`、`needs_confirmation`、`failed`）和可选 `code`。进程中断且没有终态时，应重新读 `status`。若本轮目标已写入本地，最终复查时云端又有新版本，返回 `failed` / `head_advanced`。桌面端在下一个调度周期继续同步，不等待 30 秒轮询。桌面端额外传入 `--file-changes`，成功轮次及 `head_advanced` 轮次会在 `result` 之前输出最多 200 条 `file_changed` 事件：`path` 是库内相对路径，`direction` 是 `upload` / `download`，`change` 是 `added` / `updated` / `deleted`。这些文件名用于本机活动界面，不应写入诊断日志。
- `library history list --output=json` 返回主线响应（含 `Commits`、`NextPageToken`），不与 `--include-merged` 同用。`library unbind --if-idle` 只在取得锁且没有待处理状态时解绑。
- `filecloud-client --machine` 前缀用于桌面的一次性查询/操作（`check-server`、`login`、`logout`、`version`，以及 `library` 的 `list/create/inspect/check-directory/bindings/bind/unbind/status/undo-deletion/restore/history list`）。`check-server --server URL` 匿名检查 `/healthz`，不提交账号；`library check-directory --worktree PATH` 只读检查文件系统、目录读写权限和本层项目数，不建立绑定。成功时保持子命令原响应，失败时 stdout 返回脱敏 `result` 错误对象并以非零状态退出；不能套用到 `watch`。登录成功的响应仍含敏感凭据，不应写进诊断日志。

## 11. 解除绑定和注销

解除绑定会删除客户端绑定状态，不会删除工作目录中的普通文件，也不会删除服务端资料库：

```bash
filecloud-client library unbind \
  --client-dir "$CLIENT_DIR" \
  --worktree "$WORKTREE"
```

如果 checkout 曾中断，解绑会检查登记的临时文件。遇到 `checkout temporary file content` 错误时，客户端会保留文件和待处理状态。请先备份工作目录及客户端状态；若是本地缓存损坏，先从可靠备份恢复缓存。若临时文件含有需要保留的编辑，把它移到工作目录外妥善保存，再重试解绑。不要手工清空 `client.db`。

注销会撤销当前 token：

```bash
printf '%s\n' "$TOKEN" |
  filecloud-client logout \
    --server "$SERVER" \
    --token-stdin
unset TOKEN
```

已经保存在绑定数据库中的同一 token 也会失效。之后需要重新登录并刷新绑定凭据。

## 12. 服务端维护

### 在线自动 GC（默认）

`filecloud-server serve` 默认在**服务器本地时间每天 03:00** 运行一次垃圾回收，不停服，也不需要 cron 或 systemd timer。要改到 04:30，在现有 `serve` 启动参数后加 `--gc-at=04:30`；`--gc-at=off` 关闭自动任务。修改启动参数后重启服务生效。服务在计划时间未运行时，重启后等下一个计划时间。

GC 逐库工作。遇到正在传输对象的设备、发布版本、恢复回收站条目等操作时，让前台先完成；当前轮继续处理其他库，每 5 分钟重试尚忙的库。传输结束后给同库预留 5 分钟，让一次同步的多次请求有时间接续。繁忙的资料库可能较晚释放空间。删除按小批执行；进程重启后，下一轮会根据当前引用重新扫描，不沿用旧删除清单。资料库找回期限结束后，若清理中断或仍有对象处于安全宽限期，后续轮次会继续检查磁盘上遗留的资料库目录。

查看服务日志中 `command=online_gc` 的结构化记录：`gc` 字段给出完成、延后和失败的资料库数，以及本次实际删除的对象数和字节数。`deferred_libraries` 表示正常让路。若持续出现 `failed_libraries`，可停服执行下方完整性检查。

### 手动离线维护

命令行 `gc`（包括 `--dry-run`）和 `integrity check` 需要独占数据目录。先停止服务：

```bash
sudo systemctl stop filecloud
```

完整性检查：

```bash
sudo -u filecloud /usr/local/bin/filecloud-server integrity check \
  --data-dir /var/lib/filecloud
```

预览垃圾回收：

```bash
sudo -u filecloud /usr/local/bin/filecloud-server gc \
  --data-dir /var/lib/filecloud \
  --dry-run
```

执行垃圾回收：

```bash
sudo -u filecloud /usr/local/bin/filecloud-server gc \
  --data-dir /var/lib/filecloud
```

GC 处理未发布对象和过期历史独占的内容块，默认对象宽限期为 24 小时。为合并重复查重带来的时间戳写入，内容块会额外保留最多 5 分钟。当前快照、仍可恢复的历史快照和回收站引用的内容块都会保留；共享块只存一份。回收站到期并不保证立刻腾出同等大小的空间，实际字节数以停服后的 `--dry-run` 为准。GC 保留已发布提交、目录树和文件描述信息作为三方同步基线，因此离线超过 60 天的设备仍可用共同基线合并。若本地缓存和服务端都缺少所需基线元数据，保留原工作目录，在新空目录重新绑定后核对并迁入本地修改。不要在原工作目录强行覆盖。

维护完成后启动服务：

```bash
sudo systemctl start filecloud
curl -fsS http://127.0.0.1:8080/readyz
```

### 备份与恢复

恢复前先暂停所有设备的自动同步，保留各设备的工作目录和客户端状态。恢复后先在隔离环境核对已知资料库的最新版本和样本文件。完整性检查只核对备份里的数据；一份较旧的完整备份也能通过检查。

如果客户端提示 `sync_base_unavailable`，说明服务端已发布历史中找不到此前同步的版本或待处理的目标。先保留本地文件、`client.db` 和待办，不要解绑、清空工作目录或批准删除。核对服务地址与备份组，优先恢复包含该版本的完整备份，然后在原绑定手动同步。若只剩旧备份，先把各设备的文件分别复制到同步目录之外，再在全新的空目录和独立客户端状态目录检出备份，逐项比对并补回缺失的版本。

**SQLite：** 备份必须同时包含 SQLite 元数据和对象目录。推荐流程：

```bash
sudo install -d -m 0700 /srv/backup
sudo systemctl stop filecloud
sudo tar -C /var/lib -czf "/srv/backup/filecloud-$(date +%Y%m%d-%H%M%S).tar.gz" filecloud
sudo systemctl start filecloud
```

恢复时先停止服务，把整个数据目录恢复到同一路径，确认所有者和权限，然后运行完整性检查：

```bash
sudo chown -R filecloud:filecloud /var/lib/filecloud
sudo chmod 0700 /var/lib/filecloud
sudo -u filecloud /usr/local/bin/filecloud-server integrity check --data-dir /var/lib/filecloud
sudo systemctl start filecloud
```

**分享链接密钥（两个后端通用）：** 启用 Web 时，服务端在数据目录生成 `share-signing.key`。请限制读取权限并随数据目录一起备份、恢复。丢失或替换密钥会使此前发出的签名链接失效。

**PostgreSQL：** 停止 Filecloud，包括在线 GC 和所有维护命令。在同一次停服期间，备份整个数据目录（含 `metadata-backend.json` 和 `objects/`），并用 `pg_dump` 备份应用数据库，将两份文件放在同一备份组。例如在私有备份目录中执行 `pg_dump --format=custom --file=metadata.dump --dbname=service=filecloud`（libpq 的 service 与凭据由运维单独配置；`pg_dump` 不读取 Filecloud 的 DSN 文件）。同时记录应用版本。认证数据和对象备份都只交给受信任的运维人员。

恢复时使用隔离的空数据库，由具备相应权限的角色执行 `pg_restore --exit-on-error --single-transaction --dbname=service=filecloud_restore metadata.dump`；恢复同组数据目录，将 Filecloud DSN 文件指向恢复库。先执行 `integrity check` 和 `gc --dry-run`，再核对已知资料库的 Head 和文件。只用一个副本对外提供写入。不要混用不同时间的数据库和对象目录，也不要用只支持 SQLite 的旧二进制打开 PostgreSQL 目录。

## 13. 常见错误

### `open data-directory lock ... no such file or directory`

原因：数据目录存在，但没有执行过 `filecloud-server init`，所以缺少 `.filecloud.lock`。

处理：

```bash
filecloud-server init --data-dir /path/to/data
```

初始化成功后再创建用户并启动服务。已有正式数据的目录不要删除后重新初始化。

### zsh: `read: -p: no coprocess`

原因：`read -p` 在 zsh 中表示从 coprocess 读取；它不是 Bash 的提示参数。读取失败后密码变量可能为空，导致设密或登录失败。

zsh 使用：

```zsh
IFS= read -rs 'PASSWORD?Password: '
```

Bash 使用：

```bash
IFS= read -rsp "Password: " PASSWORD
```

### `new password must be 6–18 characters in valid UTF-8`

服务端 CLI 开户或重置密码时，请输入一行有效 UTF-8 的新密码，长度为 6–18 个 Unicode 码点（含两端）。

### `password must be 1-1024 bytes`

客户端登录时传入的密码为空或超过 1024 字节。先确认 `read` 命令适用于当前 shell，并确认管道左侧确实输出了一行密码。

### `server must use https unless it is a loopback url`

客户端正在访问非回环 HTTP 地址。为服务配置 HTTPS，并把 `--server` 改成 `https://...`。本机测试可以使用 `http://127.0.0.1:8080` 或 `http://localhost:8080`。

### `data directory is locked by another process`

`serve`、用户管理、GC 或完整性检查正在争用数据目录锁。停止正在运行的服务后再执行离线管理命令。

### `worktree is not bound`

传给 `sync` 的工作目录没有在指定 `client-dir` 中完成绑定，或者使用了另一套客户端状态目录。检查 `--client-dir` 和 `--worktree` 是否与绑定时完全一致。

### 文件系统被拒绝

确认客户端状态目录和工作目录位于本地 ext4、APFS 或固定 NTFS。网络共享、软链接绕转、挂载边界和不受支持的卷会被拒绝。

## 14. 命令速查

下列选项也可通过 `--config FILE` 提供，见[用配置文件设置 CLI 选项](#用配置文件设置-cli-选项)。

```text
filecloud-server version
filecloud-server init --data-dir PATH [--metadata-backend sqlite|postgres]
filecloud-server serve --data-dir PATH [--listen ADDRESS]
filecloud-server user add --data-dir PATH --username NAME --password-stdin
filecloud-server user reset-password --data-dir PATH --username NAME --password-stdin
filecloud-client version
filecloud-client login --server URL --username NAME --device-name NAME --password-stdin
filecloud-client logout --server URL --token-stdin
filecloud-client library create --server URL --library-id UUID --name NAME --token-stdin
filecloud-client library list --server URL --token-stdin
filecloud-client library inspect --server URL --library-id UUID --token-stdin
filecloud-client library bind --client-dir PATH --server URL --library-id UUID --worktree PATH --device-id UUID --token-stdin [--import-local | --preview-merge | --merge-existing CANDIDATE]
filecloud-client library sync --client-dir PATH --worktree PATH [--confirm-delete 12_HEX]
filecloud-client library watch --client-dir PATH --worktree PATH --interval DURATION
filecloud-client library history list --client-dir PATH --worktree PATH [--page-size N] [--page-token TOKEN] [--include-merged]
filecloud-client library history inspect --client-dir PATH --worktree PATH --commit 64_HEX [--path PATH_OR_DOT] [--page-size N] [--page-token TOKEN]
filecloud-client library restore --client-dir PATH --worktree PATH --commit 64_HEX --path PATH_OR_DOT
filecloud-client library restore --client-dir PATH --worktree PATH --confirm 12_HEX
filecloud-client library unbind --client-dir PATH --worktree PATH
filecloud-server integrity check --data-dir PATH
filecloud-server gc --data-dir PATH [--dry-run] [--grace-period DURATION]
```

以下两项在 `v0.3.0` 标签之后加入，使用当前源码构建的二进制：

```text
filecloud-server serve --data-dir PATH [--listen ADDRESS] [--site-url URL] [--web-admin-user USERNAME ...]
filecloud-client library status --client-dir PATH --worktree PATH
```

协议、冲突处理和崩溃恢复边界见 [同步架构](../design/architecture.md)，接口细节见 [HTTP API 契约](../design/http-api.md)。
