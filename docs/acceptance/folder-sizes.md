# 文件夹大小自动回填验收

基线 `71b6ca7`，功能提交 `38bff71`。Linux amd64、本地 ext4；Web 用 Chromium，桌面用 Ubuntu 24.04 构建的 AppImage 解包，在独立的图形会话运行真实 GTK/WebKit 窗口。两端各用一个临时服务、账号、资料库和工作目录；只有 Web 那个服务设置了 `--site-url`。

## 冷热路径复验

```bash
go test -count=1 -v ./internal/webconsole -run '^TestFileListSizesFollowSnapshotPaths$'
CGO_ENABLED=1 go test -race -count=1 -v ./internal/library -run '^TestDirectoryTotals'
# 将 FILECLOUD_TEST_POSTGRES_SOCKET 设为隔离 PostgreSQL 16 的 Unix socket 目录，重跑第一条。
```

SQLite 和 PostgreSQL 均得到以下结果。`docs/sub` 含两个指向相同 3 字节内容的文件，`docs/copy` 是它的副本。另有空目录 `empty` 和空文件 `zero`。

| 步骤 | `deferred` 列表或读取次数 |
|---|---|
| 冷读根目录，再模拟文件名搜索读取 `docs` | 根目录 0/2 个目录命中；`docs` 内 `copy`、`sub` 都是 `""`。空文件始终是 `"0"`。 |
| 只请求 `/size` 统计 `docs` | `docs` 为 12，而非按对象去重后的 3；再列 `docs` 两个目录都直接命中 6（2/2）。未请求的 `empty` 仍是未知。 |
| 改 `sub/a` 为 5 字节、删 `sub/b`、加 7 字节的 `sub/c` | 新列表中 `docs`、`sub` 为未知，`copy` 仍命中 6（1/2）。重新统计得到 `docs=18`、`sub=12`，旧提交的 `docs` 仍为 12。 |
| 两个请求同时统计同一个冷目录，再重复读一次 | 总计执行 **1 次**子树遍历；故意卡住遍历时，列表缓存查询仍立即返回未知。另测先发请求取消后，等候者能完成并缓存结果。 |

## 真实界面复验

按[本机快速体验](../../README.md#本机快速体验)发布 `A-data/{sub,copy}/{a,b}`（每个文件写入 `abc`）、`B-empty/`、`C-other/file`（8 字节）、`M-01.txt` 至 `M-52.txt`（各 1 字节）、`Z-last/f`（4 字节）。要观察占位状态，可用本机代理暂缓带 `Path` 的 `/size` 请求；为避免资料库总览预热整棵树，也可暂缓不带 `Path` 的总量请求。放行后仍由真实服务端读取产生结果。

| 界面 | 操作与结果 |
|---|---|
| Web | [冷页](folder-sizes/web-cold.webp)的三个可见目录显示「统计中…」，文件直接显示 1 B。等待期间滚到底，从 50 行追加到 56 行。放行后[自动回填](folder-sizes/web-warm.webp) 12 B、0 B、8 B；后续滚到 `Z-last` 得到 4 B。刷新首屏直接命中 3/3。文件名搜索遍历 8 个目录页、没有触发目录 `/size`。 |
| 桌面（Web 关闭） | [冷页](folder-sizes/desktop-cold.webp)无需打开检查器。父行的大小请求还未返回时进入 `A-data`，新目录两行先显示统计中，随后均为 6 B，未出现父行的 12 B。返回根目录得到[12 B、0 B、8 B](folder-sizes/desktop-warm.webp)，翻页后 `Z-last` 由统计中变为 4 B。 |
| 更新与失败 | Web 在新版上重复上述增改删后，根列表直接返回 `B-empty=0`、`C-other=8`，只为 `A-data` 补算出 18。另在临时库中暂移一个未缓存目录的文件元数据，目录列表仍返回 200；该目录的 `/size` 返回 500，行显示「大小暂不可用」。归还元数据、刷新即得 10 B。 |

## 回归与打包

```bash
go test -count=1 ./...
(cd desktop/frontend && npm ci --ignore-scripts && npm run build)
node --test internal/webconsole/*.test.mjs desktop/frontend/file-search.test.mjs
# 在项目的 Ubuntu 24.04 amd64 桌面构建环境，传入本次编译的前端：
FRONTEND_PREBUILT=1 bash desktop/build/package.sh
(cd desktop && CGO_ENABLED=1 go test -count=1 ./...)
```

上述回归通过（Node 共 10 项）。Linux 服务端以 `CGO_ENABLED=0 go build -trimpath` 构建，随包 CLI 和服务端通过 `tools/release-smoke`。AppImage 与 deb 内的 CLI 逐字节一致、GUI Go build ID 一致。使用方式见[文件夹大小](../operations/deployment-and-client.md#启用网页入口)。
