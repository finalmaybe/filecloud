# Web 资料库文件名搜索验收

基线 `d95ef0f`，实现 `858783d`。Linux amd64 / 本地 ext4；Go 1.27.4、Node 26、Chromium 158。浏览器通过回环 HTTP 访问从该提交构建的服务端，使用临时数据目录、普通测试账号和 CLI 绑定。未使用已有账号或服务。

## 测试数据与复验步骤

1. 按[本机快速体验](../../../README.md#本机快速体验)在独立目录初始化服务、创建账号；以 `--listen 127.0.0.1:PORT --site-url http://127.0.0.1:PORT` 启用网页。为该账号创建并绑定「签约资料」「独立资料」两个空库。
2. 在「签约资料」建立 `A-北区/项目/一期/合同.txt` 和 `Z-南区/项目/二期/合同.txt`，先写不同的旧版内容。在根目录另放 `M-01.txt` 到 `M-55.txt`，在南区的 `二期` 目录放 `a-01.txt` 到 `a-55.txt`。再建空目录 `A-北区/空目录`、`合同归档/说明.txt` 和 `撤回的合同.txt`，同步一次。用 `M-01.txt` 作正文对照：正文写入「合同」，其名称和库内路径都不含该词。
3. 将两份 `合同.txt` 正文分别改为「北区 · 一期签约」「南区 · 二期签约」，删除 `撤回的合同.txt`，再同步。在「独立资料」同步 `跨库合同.txt`。
4. 在网页打开「签约资料」。不滚动，输入 `合同`，点「继续搜索」直到完成。再从 `A-北区/空目录` 重复；分别打开两行的预览和版本历史，清空搜索回到目录。

| 核对项 | 实测结果 |
|---|---|
| 根目录、分页与范围 | 浏览列表最初只有 50 行，没有 `Z-南区`。搜索请求先读取库根，再带同一 `CommitId` 读取根目录和 `Z-南区/项目/二期` 的 `Offset=50`。首先显示南区一项及[继续搜索](library-search/partial.webp)，[完成时恰好两项](library-search/root-results.webp)。目录名、仅正文命中、回收站和另一库的文件均未出现。 |
| 固定快照 | 第一项显示后由 CLI 新增并发布 `临时合同.txt`。当前查询仍以原提交 `e82fc7ea` 完成，结果仍为两项。重新输入 `临时合同` 找到新文件；即使从固定在 `e82fc7ea` 的旧子目录出发，新查询也读当时的 Head `0a6e922c`。删除测试文件并再次同步后，新查询不再包含它。 |
| 预览与历史 | 分别点击两个同名文件，正文与各自路径一致；查看器用方向键在两行之间切换，Esc 返回搜索结果。[北区预览](library-search/preview-north.webp)。逐行打开「… → 版本历史」，均显示对应完整路径和两次变更；下载链接也指向同一路径。[南区历史](library-search/history-south.webp)。 |
| 重试与查询切换 | 有结果后将测试浏览器切到离线，点继续，显示[读取失败与重试](library-search/retry.webp)并保留原有结果。恢复网络后按 Enter 重试，可以查到末尾。另在浏览器中延迟 `M-` 查询的真实根页响应，改搜 `合同.TxT`，等新结果出现才放行旧响应；最终仍仅有两份合同。 |
| 空目录、无匹配与恢复 | 在 `A-北区/空目录` 搜 `合同` 也找到两项。不匹配的词先提示还有未查目录，继续后才显示[无匹配](library-search/empty.webp)。点「返回文件列表」回到[原空目录](library-search/sub-restored.webp)且键盘焦点回到输入框；在根目录按输入框 Esc 则恢复原有 50 行。普通目录滚动后仍追加到 58 项并提示目录末尾。 |
| 英文、键盘与其他页 | 将界面语言设为 English，以 `合同.TxT` 查到同样两项，[375 px 窄屏](library-search/en-mobile.webp)无横向滚动。搜 `M-` 后滚到列表末尾，从 49 项自动续到 55 项；不匹配的词可用键盘继续，最终显示 “No matching files”。回收站的原路径筛选仍然只筛已加载项。 |

## 回归与构建命令

```bash
go test -count=1 ./internal/webconsole ./internal/library
go test ./...
(cd desktop/frontend && npm ci --ignore-scripts && npm run build)
node --test internal/webconsole/*.test.mjs desktop/frontend/file-search.test.mjs
# 在项目的 Ubuntu 24.04 amd64 桌面构建环境，使用该提交编译的前端：
FRONTEND_PREBUILT=1 bash desktop/build/package.sh
(cd desktop && CGO_ENABLED=1 go test ./...)
```

上述回归均通过（Node 共 9 项）。桌面包仅在隔离构建目录重打包，桌面与网页复用同一份目录遍历代码，不要求桌面开启 Web 服务。网页资源随服务端编译，无需部署独立静态站点。从交付提交在仓库根目录构建和冒烟：

```bash
out=$(mktemp -d)
flags="-s -w -X main._version=dev -X main._commit=$(git rev-parse HEAD) -X main._buildDate=$(git show -s --format=%cI HEAD)"
for app in server client; do
  GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "$flags" \
    -o "$out/filecloud-$app" "./cmd/filecloud-$app"
done
"$out/filecloud-server" version
go run ./tools/release-smoke --server-binary "$out/filecloud-server" --client-binary "$out/filecloud-client" --version dev
sha256sum "$out/filecloud-server"
```
