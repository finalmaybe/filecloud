# Filecloud

Filecloud 是一个以资料库（Library）为同步单位的多设备文件同步系统。它由单节点 Go 服务端和跨平台 Go CLI 组成；服务端默认使用 SQLite 保存可变元数据，新部署也可[选择 PostgreSQL 16](./docs/operations/deployment-and-client.md#可选用-postgresql-16-初始化新服务端)，已有 SQLite 实例可[停服迁移到 PostgreSQL 16](./docs/operations/deployment-and-client.md#停服迁移已有-sqlite-实例到-postgresql)。两种模式都在本地文件系统中保存按 SHA-256 寻址的不可变内容对象；客户端继续使用本地 SQLite。

第一阶段已完成 Linux/ext4、macOS/APFS、Windows/固定 NTFS 三个平台的同步闭环和运维验收。后续版本增加了 CLI 历史浏览与安全恢复；当前源码版还提供可选的 Web 控制台。

> Filecloud 当前是同步产品，不是独立备份方案。服务端故障仍可能同时影响当前数据和历史版本；部署时应单独备份完整服务端数据目录；使用 PostgreSQL 时还须同时备份对应数据库。

## 已实现能力

- 管理员在服务端本地创建用户和重置密码；用户可以登录、注销并管理自己的资料库，也可在 Web 的[账号安全](./docs/operations/account-security.md)页设置适用于 Web、CLI 和桌面的认证器两步验证。
- 多台设备通过扫描、对象传输和 Head CAS 双向同步普通文件和目录。
- 同一路径发生并发修改时执行递归三方合并；无法无损合并的本地内容保留为冲突副本。
- 内容按固定上限分块并以 SHA-256 寻址，服务端保存完整的不可变提交历史。
- 客户端使用持久化发布状态和文件系统 journal，从上传、发布或 checkout 中断后继续收敛。
- CLI 可以浏览主线历史、检查合并来源，并通过“预览 + 精确确认”发布前向恢复提交。
- [桌面客户端](./desktop/README.md)监听本地文件夹和云端资料库的新版本，自动触发双向同步；定时检查兜底。CLI 的 `library watch` 仍按指定间隔轮询。
- 提供删除保护、健康检查、优雅停止、服务进程内定时在线 GC，以及离线维护命令。
- Web 与桌面端支持跨资料库搜索、空格快速预览、检查文件详情、拖拽移动和自定义文件夹外观。全局搜索、相册和大文件列表共用服务端文件索引，支持滚动加载。可查看分类用量、去重存储占用和预计可清理量，或批量将大文件移入回收站。界面跟随系统深浅色偏好。
- 可在 Web 管理登录设备、重命名资料库，或将整个资料库移入回收站并在 30 天内恢复。可生成限时、可设密码的只读文件或文件夹链接，以及仅允许上传的收件链接。详见[资料库管理与分享](./docs/operations/deployment-and-client.md#资料库管理与分享)。
- 网页和桌面共用收藏、最近访问记录，支持按文件夹、文件类型和修改日期筛选搜索结果。桌面可直接管理云端文件并查看同步阶段和传输进度。
- 源码版服务端可[启用内嵌 Web 入口](./docs/operations/deployment-and-client.md#启用网页入口)，默认关闭。登录后可新建文件夹，上传文件或整个文件夹，重命名、批量移动、复制、移入回收站或打包下载 ZIP。网页上传支持断点续传和同一资料库内的秒传，重新选择文件时只补传缺少的内容块。支持预览文本、图片、PDF、Word（`.docx`）和 Excel（`.xlsx`），下载或恢复单个文件的历史版本，以及从回收站恢复文件、目录或历史版本。新资料库默认回收站保留 30 天、历史快照保留 60 天，可分别修改；旧资料库升级后继续永久保留历史，直到所有者主动开启清理。本机显式授权的管理员还可开户、重置密码和检查服务就绪状态。

## 支持范围

正式发布包支持以下原生平台和本地文件系统：

| 平台 | 架构 | 客户端状态目录和工作目录 |
|---|---|---|
| Linux | amd64 | 本地 ext4 |
| macOS | arm64 | 本地 APFS |
| Windows | amd64 | 本地固定 NTFS 卷 |

各平台支持声明以目标主机最近一次显式门禁记录为准。绑定时会检查文件系统能力；NFS、SMB、FAT/exFAT、Windows 网络映射盘、可移动 NTFS 卷，以及无法确认所需原子性和路径安全能力的文件系统会被拒绝。

正式发布包提供两个命令入口：`filecloud-server` 用于服务端初始化、运行和本地维护，`filecloud-client` 用于登录、资料库管理和同步。从旧版升级时，把脚本里的 `filecloud` 改为 `filecloud-client`，已有资料库绑定可继续使用。新部署和服务端自动化使用 `filecloud-server`。以下能力暂不提供：

- Docker 镜像和移动客户端。
- 虚拟盘、S3 或其他对象存储后端
- 多节点部署、MySQL 后端、从 PostgreSQL 反向转库
- 共享资料库、成员权限、协作锁和公开注册
- 用户可配置容量配额
- 端到端加密；服务端可以读取文件名、目录结构和内容

## 获取与构建

正式版本可从 [GitHub Releases](https://github.com/mingming-cn/filecloud/releases) 下载。每个 CLI 归档都包含 `filecloud-client` 和 `filecloud-server`、项目许可证、部署说明和对应目标平台的第三方依赖许可材料。同一版本的[桌面客户端](./desktop/README.md)以独立安装包放在同一个 Release 中。

从源码构建和测试使用 Go 1.27，推荐 Go 1.27.4。客户端和服务端按 Unicode 17.0 处理文件名的 NFC 规范化和大小写折叠。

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

源码构建的版本号为 `dev`。正式发布包会显示 tag、commit 和构建日期。

使用 PostgreSQL 元数据时，TCP 默认要求 `sslmode=verify-full` 和可信 CA，不会降级到明文。仅在确认数据库位于本机或受信任的隔离网络、且确需明文 TCP 时，为相关命令显式指定 `--postgres-no-tls`，或在配置文件中将 `postgres-no-tls` 设为 `true`。无需改 DSN，详见[运维指南](./docs/operations/deployment-and-client.md#可选用-postgresql-16-初始化新服务端)。

## 从配置文件读取命令选项

`filecloud-server`、`filecloud-client` 和客户端兼容的服务端命令均支持 `--config FILE`。只接受以下最后一个后缀，不区分大小写：`.yaml` / `.yml` 为 YAML、`.toml` 为 TOML、`.json` 为 JSON。无后缀或后缀不受支持时直接报错，不读取文件；解析失败也不会尝试其他格式。

例如将以下内容保存为 `server.yaml`，再运行 `filecloud-server init --config server.yaml` 和 `filecloud-server serve --config server.yaml`：

```yaml
defaults:
  data-dir: /var/lib/filecloud
commands:
  serve:
    listen: "127.0.0.1:8080"
```

命令行显式参数覆盖配置文件，`commands` 中当前子命令的值覆盖 `defaults`，未指定的值沿用环境变量或原默认。账号密码、会话令牌和验证码仍通过标准输入提供；PostgreSQL 只配置私有 DSN 文件的路径。完整规则及 JSON、TOML 示例见[运维指南](./docs/operations/deployment-and-client.md#用配置文件设置-cli-选项)。

## 本机快速体验

下面的流程适用于 Bash 或 zsh，需要 `curl`、`jq` 和 `uuidgen`。它会在回环地址启动服务，创建一个空资料库，绑定本地工作目录并完成第一次同步。已有账号的 Windows 用户可按 [PowerShell 客户端快速体验](./docs/operations/deployment-and-client.md#windows-客户端快速体验)完成首次同步。生产服务端见 [Linux 部署](./docs/operations/deployment-and-client.md#4-linux-生产部署)。

先构建二进制。在第一个终端初始化服务端、创建用户并启动服务。新设的账号密码须为 6–18 个字符（含两端，按 Unicode 码点计数）：

```bash
DATA_DIR="$HOME/.local/share/filecloud-server"

./filecloud-server init --data-dir "$DATA_DIR"

IFS= read -r -s PASSWORD
printf '\n'
printf '%s\n' "$PASSWORD" |
  ./filecloud-server user add \
    --data-dir "$DATA_DIR" \
    --username alice \
    --password-stdin
unset PASSWORD

./filecloud-server serve \
  --data-dir "$DATA_DIR" \
  --listen 127.0.0.1:8080
```

在第二个终端检查服务状态，然后登录并创建资料库：

```bash
SERVER="http://127.0.0.1:8080"
curl -fsS "$SERVER/healthz"
curl -fsS "$SERVER/readyz"

CLIENT_DIR="$HOME/.local/share/filecloud-client"
WORKTREE="$HOME/Filecloud/Documents"
LIBRARY_ID=$(uuidgen | tr '[:upper:]' '[:lower:]')
DEVICE_ID=$(uuidgen | tr '[:upper:]' '[:lower:]')

mkdir -p "$CLIENT_DIR" "$WORKTREE"

IFS= read -r -s PASSWORD
printf '\n'
LOGIN_JSON=$(
  printf '%s\n' "$PASSWORD" |
    ./filecloud-client login \
      --server "$SERVER" \
      --username alice \
      --device-name laptop \
      --password-stdin
)
unset PASSWORD
TOKEN=$(printf '%s' "$LOGIN_JSON" | jq -er '.Session.AccessToken')
unset LOGIN_JSON

printf '%s\n' "$TOKEN" |
  ./filecloud-client library create \
    --server "$SERVER" \
    --library-id "$LIBRARY_ID" \
    --name Documents \
    --token-stdin

printf '%s\n' "$TOKEN" |
  ./filecloud-client library bind \
    --client-dir "$CLIENT_DIR" \
    --server "$SERVER" \
    --library-id "$LIBRARY_ID" \
    --worktree "$WORKTREE" \
    --device-id "$DEVICE_ID" \
    --token-stdin
unset TOKEN
```

向工作目录写入文件并同步：

```bash
printf 'hello, filecloud\n' > "$WORKTREE/hello.txt"

./filecloud-client library sync \
  --client-dir "$CLIENT_DIR" \
  --worktree "$WORKTREE"
```

后续可以执行单次同步或持续轮询：

```bash
./filecloud-client library sync --client-dir "$CLIENT_DIR" --worktree "$WORKTREE"
./filecloud-client library watch --client-dir "$CLIENT_DIR" --worktree "$WORKTREE" --interval 30s
```

非回环服务地址必须使用 HTTPS。生产部署应让服务端只监听回环地址，再通过可信反向代理提供 TLS；不要把 Bearer token 写入命令行、Git 仓库或普通日志。

源码版还可[启用 WebDAV 网络盘](./docs/operations/deployment-and-client.md#启用-webdav-网络盘)。WebDAV 默认关闭。管理员在「头像 → 管理设置 → 文件访问」开启后，用户可在 Web 资料库详情的「应用密码」页签发凭据，复制地址即可挂载该库。可写客户端需支持写锁或版本条件；已验证范围见[验收记录](./docs/acceptance/webdav-office.md)。

## 常用命令

| 用途 | 命令 |
|---|---|
| 初始化和启动服务 | `filecloud-server init`、`filecloud-server serve` |
| 管理用户 | `filecloud-server user add`、`filecloud-server user reset-password` |
| 管理会话 | `filecloud-client login`、`filecloud-client logout` |
| 管理资料库 | `filecloud-client library create/list/inspect/bind/unbind` |
| 查看本地绑定、同步基线和待处理操作（离线） | `filecloud-client library status`（源码版） |
| 同步 | `filecloud-client library sync/watch` |
| 浏览与恢复历史 | `filecloud-client library history list/inspect`、`filecloud-client library restore` |
| 服务端维护 | `filecloud-server integrity check`、`filecloud-server gc` |
| 查看构建信息 | `filecloud-client version`、`filecloud-server version` |

`serve` 默认每天按服务器本地时间 03:00 在线清理，无需配置 cron；用 `--gc-at=HH:MM` 调整或 `--gc-at=off` 关闭。手动 `integrity check` 和 `gc` 会取得数据目录独占锁，必须停止 `serve` 后离线运行。完整参数、首次导入、多设备绑定、冲突处理、删除确认、历史恢复和生产部署示例见[部署与客户端使用](./docs/operations/deployment-and-client.md)。

## 验证

在仓库根目录运行普通回归测试，后面的门禁沿用同一工具链：

```bash
export GOTOOLCHAIN=go1.27.4
go version
go test ./...
```

1B 跨平台门禁必须在对应平台的本地 ext4、APFS 或固定 NTFS checkout 中显式运行。交叉编译不能代替实机门禁：

```bash
FILECLOUD_RUN_1B=1 go test ./internal/clientapp \
  -run '^TestCrossPlatformAcceptanceMatrix$' \
  -count=1 -timeout=30m -v
```

PowerShell 使用同一入口：

```powershell
$env:GOTOOLCHAIN = 'go1.27.4'
$env:FILECLOUD_RUN_1B=1
go test ./internal/clientapp -run '^TestCrossPlatformAcceptanceMatrix$' -count=1 -timeout=30m -v
```

完整 1C 运维正确性门禁与部署性能基线：

```bash
./scripts/acceptance-1c.sh
```

1C 性能测试会创建 10000 个小文件，并完整读取一个 10 GiB 稀疏文件；普通回归测试不会运行这些场景。门禁覆盖定义范围内的进程崩溃恢复，不承诺物理断电、存储控制器缓存或硬件故障下的绝对持久性。测试分层和证明要求见[验收规范](./docs/design/acceptance-tests.md)。

## 文档

| 文档 | 内容 |
|---|---|
| [部署与客户端使用](./docs/operations/deployment-and-client.md) | 安装、生产部署、HTTPS、绑定、同步、恢复、维护和故障排查 |
| [领域词汇](./CONTEXT.md) | Library、Worktree、Snapshot、Commit、Head 等统一术语 |
| [同步架构](./docs/design/architecture.md) | 内容对象、存储布局、同步状态机、合并、崩溃恢复和安全边界 |
| [服务端 PostgreSQL 技术方案](./docs/design/postgresql-metadata.md) | 双后端的事务语义、离线搬迁、对象目录配对、备份、实库验收与性能测量 |
| [HTTP API 契约](./docs/design/http-api.md) | 认证、资料库、对象、Head 和历史接口 |
| [历史浏览与安全恢复](./docs/design/history-and-safe-restore.md) | 主线历史、合并来源、恢复预览和确认语义 |
| [Web 控制台契约](./docs/design/web-console.md) | 源码版的浏览器会话、文件预览与版本操作，以及和 CLI 的分工 |
| [桌面设计稿（PDF）](./docs/design/desktop-mockups/filecloud-desktop-design.pdf) · [技术方案](./docs/design/desktop-client-architecture.md) | Linux、Windows、macOS 桌面设计、与 CLI 的分工及发布门槛；[开发预览](./desktop/README.md) |
| [第一阶段实施计划](./docs/design/phase-1-plan.md) | 1A、1B、1C 的原始交付范围和完成标准 |
| [1C 部署性能基线](./docs/operations/performance-baseline.md) | 性能测量、资源上限和安全默认值 |
| [分发说明](./docs/distribution.md) | 平台归档、发布门禁和许可材料 |
| [架构决策](./docs/adr/) | 已接受的协议、对象模型、合并和恢复决策 |

背景调研见 [Seafile 同步调研](./docs/research/2026-08-09-seafile-sync.md)、[macOS/APFS 文件系统原语](./docs/research/2026-08-13-macos-apfs-primitives.md)和 [Windows/NTFS 文件系统原语](./docs/research/2026-08-14-windows-ntfs-primitives.md)。

## 版本与许可

正式 `vMAJOR.MINOR.PATCH` tag 通过 1B/1C 门禁后，会构建三端 CLI 归档和桌面安装包。CLI 冒烟、桌面构建与测试全部通过后，一次发布到该 tag 的 GitHub Release，并附上覆盖全部安装包和归档的 `SHA256SUMS`。

Filecloud 整体采用 [GNU 通用公共许可证第 3 版](./LICENSE)（仅第 3 版，`GPL-3.0-only`）。`v0.4.0` 及更早版本仍按 MIT 许可使用，原声明保留在 `LICENSE` 末尾。第三方组件保留各自的许可证。下载与二进制匹配的项目源码及构建脚本，见[分发说明](./docs/distribution.md)。
