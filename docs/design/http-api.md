# Sync HTTP API 契约

状态：`/v1` 实现基线。生产环境只能经 HTTPS 调用；服务端自身由反向代理提供 TLS。同步接口见本文，历史读取接口及其资源边界见[历史浏览与安全恢复](./history-and-safe-restore.md)。协议语义已由对象测试向量、状态机测试和目标文件系统门禁锁定；任何修订必须同时更新设计文档和验收用例。

本 API 是新协议，不兼容 Seafile。JSON 字段使用 PascalCase；所有控制面 JSON 成功或失败响应都包含 `RetCode` 和 `Message`。二进制成功响应及 `GetMetadataObject` 返回的规范对象字节除外；这些接口失败时仍返回 JSON 错误对象。

## 通用规则

### 鉴权

除创建会话和健康检查外，CLI 使用：

```http
Authorization: Bearer <opaque-token>
```

通过 `--site-url` 启用 Web 时，ListLibraries、GetLibrary、CreateLibrary、ListFiles、GetLibrarySize、GetFileHistory、DeleteFileVersion 和下述文件管理、打包下载及上传接口也接受同源 Web 登录的 HttpOnly Cookie。Cookie 请求校验 Host（不匹配为 `421/1002`），所有写请求和上传预检还校验 Origin（缺失、不匹配为 `403/1002`）。显式 Authorization 头始终走 Bearer 认证，失败不回退。浏览器 Cookie 不授予会话 API、Head、资料库提交历史或原始对象接口权限。未启用 Web 时所有受保护接口维持 Bearer 专用。

服务端先鉴权，再查找用户请求的资料库。第一阶段只有资料库所有者可访问。

### JSON 响应

```json
{
  "RetCode": 0,
  "Message": "success",
  "Library": {}
}
```

错误不得包含 SQL、堆栈、内部文件路径或 token。HTTP 状态表达协议类别，`RetCode` 表达稳定的程序错误。

| HTTP | RetCode | 名称 | 说明 |
|---:|---:|---|---|
| 200/201/204 | 0 | Success | 成功 |
| 400 | 1000 | InvalidArgument | 字段、路径、对象格式或分页参数非法 |
| 401 | 1001 | Unauthenticated | token 缺失、无效、过期或撤销 |
| 403 | 1002 | PermissionDenied | 已认证但无权限 |
| 401 | 1003 | AuthenticatorCodeRequired | 登录密码正确，但账号要求有效、未使用的认证器验证码 |
| 401 | 1004 | PendingLoginInvalid | 待验证登录凭据缺失、无效、过期、已用，或账号凭据已变更 |
| 404 | 2000 | NotFound | 资源不存在 |
| 409 | 3000 | AlreadyExists | 唯一资源已存在 |
| 409 | 3001 | ObjectConflict | 同一 ObjectId 已存在不同内容 |
| 412 | 3002 | HeadConflict | `If-Match` 与当前 Head 不一致 |
| 422 | 3003 | MissingObject | 新 Head 的可达图缺对象 |
| 422 | 3004 | HashMismatch | 正文摘要与 URL ObjectId 不一致 |
| 413 | 3005 | PayloadTooLarge | 正文、对象数量或单批次超限 |
| 428 | 3006 | PreconditionRequired | Head 更新缺少 `If-Match` |
| 409 | 3007 | CurrentFileVersion | 不能删除该文件的当前版本 |
| 409 | 3008 | RestoreOccupied | 回收站恢复位置已有内容，需改名或取消 |
| 429 | 4000 | RateLimited | 超限；响应携带 `Retry-After` |
| 429 | 4002 | AuthenticatorRateLimited | 账号的认证器验证码尝试超限；响应携带 `Retry-After` |
| 500 | 5000 | Internal | 未公开的服务端错误 |
| 503 | 5001 | Unavailable | 存储暂不可用，可重试 |

错误示例：

```json
{
  "RetCode": 3002,
  "Message": "library head changed",
  "Head": {
    "CommitId": "<current>",
    "ETag": "\"head-version-8\""
  }
}
```

### 时间、ID 与分页

- 时间是 RFC3339 UTC。
- UserId、LibraryId、DeviceId 只接受 RFC 9562 规范小写连字符形式（例如 `01234567-89ab-4def-8123-456789abcdef`）；其他等价文本表示一律拒绝。
- ObjectId 是 64 位小写 SHA-256 十六进制。
- List 使用 `PageSize` 和 `PageToken`；默认 100，最大 500；响应返回 `NextPageToken`。
- page token 是不透明值，客户端不得解析。

### 幂等与重试

- 所有对象 `PUT` 由 ObjectId 天然幂等。
- 资料库 ID 由客户端生成，创建使用资源 `PUT`，重复请求天然幂等。
- Head 更新以 `If-Match` 实现并发控制；网络结果未知时先读取 Head，不盲目重放。
- 客户端只自动重试明确幂等请求的网络错误、429 和 503；`CreateSession` 禁止自动重试。其他 4xx 必须重新计算或提示用户。

## 桌面文件检查器与恢复

以下路径相对于 `/v1/libraries/{LibraryId}`，仅接受资料库所有者的 Bearer 会话。桌面主进程发起请求，窗口不接收凭据。网页控制台继续使用原有登录、表单和 Origin 校验。

| 请求 | 输入与结果 |
|---|---|
| `GET /content` | `CommitId`、`Path` 固定已发布快照中的文件。返回验证过的文件字节作为附件，支持范围读取。 |
| `POST /file-history/{CommitId}/restore` | `Path`、`AnchorCommitId` 固定文件与已核对的当前版本。返回 `Head`；内容与修改时间相同则不生成新版本。 |
| `GET /restore-location` | `Path` 是拟恢复的资料库相对路径。只读检查返回 `Available`，与实际恢复使用相同的大小写折叠及沿途目录规则。结果只对应检查时的 Head，恢复时再次核对。 |
| `GET /trash` | 可选 `Before`（上一页的 `Next`）。返回最多 100 条 `Entries`（`ID`、`Path`、`Kind`、`DeletedAt`、`ExpiresAt`）与 `Next`，0 表示末页。 |
| `POST /trash/{id}/restore` | `Destination` 为可选的资料库相对路径；占用返回 `409/3008`，成功返回 `204`。`Version` 记录只放回版本列表。 |
| `POST /trash/restore` | JSON `{"IDs":[123,124]}`，接受 1–100 个互不重复的正整数 ID。文件和目录恢复到原位置，历史版本放回版本列表。整批成功返回 `204`；非法选择 `400/1000`，缺失或过期 `404/2000`，目标已占用 `409/3008`。包含文件或目录时只发布一个新版本，纯历史记录不移动 Head。 |
| `POST /trash/delete` | JSON `{"IDs":[123,124]}`，发送 1–100 个互不重复的正整数回收站记录 `ID`，单项也用该接口。成功返回 `204`，无响应体；非法参数返回 `400/1000`；任一记录不存在、不属于当前所有者和资料库、已恢复或已到期，整批不删除并返回 `404/2000`。 |
| `POST /retention` | JSON：必须同时提供 `TrashDays`、`HistoryDays`（缺少或为 null 返回 400，保留原策略），0 跟随默认，历史另支持 -1 永久。`Apply:false` 预览 `Count`、`RestoredRecords`、`Bytes` 和 `Token`。保存时发送相同天数、`Apply:true`、`Confirm`；服务端重算影响，确认不匹配返回 `412`。 |

回收站永久删除支持 `File`、`Directory` 与 `Version`。它只移除回收站记录及随附归档关联，不更新 Head、不修改快照，已隐藏的单文件版本仍保持隐藏；内容对象由既有 GC 规则处理。响应丢失时先重新读取回收站核对，不自动重试。Web 控制台使用同源 `POST /libraries/{library}/trash/delete` 表单，通过重复的 `id` 字段提交所选记录，使用相同的整批语义。批量恢复对应同源 `POST /libraries/{library}/trash/restore-selected`，同样通过重复的 `id` 字段提交；恢复不会覆盖同名文件或合并同名目录。

## CreateSession

`POST /v1/sessions`

创建可撤销访问令牌。正文只允许经 HTTPS 发送；不得记录。请求正文最大 8 KiB，超过返回 `PayloadTooLarge`。

请求：

```json
{
  "Username": "alice",
  "Password": "...",
  "DeviceName": "alice-laptop"
}
```

约束：Username 1-128 字符；Password 1-1024 字节；DeviceName 1-128 字符。账号开启两步验证时，在 JSON 正文中另传 `TOTPCode`，值为 6 位 ASCII 数字的字符串（保留开头的零）；不能通过 URL 或请求头传递。未开启的账号使用原有三字段协议，客户端不使用验证码时应省略 `TOTPCode`，以兼容旧服务端。`CreateSession` 不可自动重试，响应必须带 `Cache-Control: no-store`。

响应 `200`：

```json
{
  "RetCode": 0,
  "Message": "success",
  "Session": {
    "AccessToken": "<shown-once>",
    "ExpiresAt": "2026-09-08T00:00:00Z",
    "UserId": "<UUID>"
  }
}
```

错误：`InvalidArgument`、`Unauthenticated`、`RateLimited`、`AuthenticatorCodeRequired`、`AuthenticatorRateLimited`。用户名不存在和密码错误必须执行等价 KDF 工作并返回相同消息与状态；只有密码正确才检查是否需要验证码。已开启两步验证时，未提供、错误、已过期或已使用的验证码均不签发会话，返回 `401/1003`。系统接受当前时间步及相邻时间步，仅可用比最近成功使用的时间步更新的验证码。Web 和 API 共用每账号的认证器验证码尝试限制：5 分钟内最多提交 5 次非空验证码，超限返回 `429/4002`，`Retry-After: 300`。所有 `401` 响应携带 `WWW-Authenticate: Bearer`。参见[账号安全和救援说明](../operations/account-security.md)。

登录 KDF 的默认并发上限为全局 2、每个直连来源 IP 1、每个规范用户名 1。任一上限用尽即返回 `429`。来源 IP 取自 TCP 连接的对端地址；经同一反向代理 IP 的登录共享该来源的并发槽。参见[部署性能基线](../operations/performance-baseline.md#冻结默认值)。

### 桌面分步登录

原有一次性提交协议不变。桌面客户端在 `POST /v1/sessions` 请求增加 `Filecloud-Login-Flow: two-step` 请求头，仅提交用户名、密码和设备名。未开启两步验证的账号仍收到原有 `200` 会话；只有密码验证通过且已开启两步验证的账号收到 `202` 和 `{"RetCode":0,"Message":"authenticator code required","PendingLogin":"<opaque>"}`，不包含 `Session`。旧服务端会忽略该请求头，仍支持未开启两步验证的账号；若它返回 `401/1003`，桌面客户端应提示升级服务端。

随后 `POST /v1/sessions/totp` 仅提交 JSON `{"PendingLogin":"<opaque>","TOTPCode":"<6 digits>"}`，不要再次提交密码。待验证凭据有效期 5 分钟，不能作为 Bearer token 使用；服务器重启后也会失效。验证码不正确可重试（`401/1003`），共用原有的尝试限制和单次时间步检查。成功消耗凭据并返回原有 `200` 会话；若返回 `401/1004`，必须重新提交用户名和密码。两步均不应自动重试，认证请求和响应的正文、凭据均不应记录，也不要把凭据放进 URL。

## DeleteCurrentSession

`DELETE /v1/sessions/current`

撤销当前 token。首次成功返回 `204`；之后该 token 已不能通过鉴权，重复请求返回 `401 Unauthenticated`。

## CreateLibrary

`PUT /v1/libraries/{LibraryId}`

LibraryId 由客户端生成 UUID，并只在当前认证用户的所有者作用域内唯一；不同用户使用相同 UUID 时创建彼此隔离的资料库。请求正文最大 8 KiB；Name 为 NFC UTF-8、1-128 字符且最多 512 bytes。请求：

```json
{
  "Name": "Documents"
}
```

可选整数字段 `TrashDays`、`HistoryDays` 各自取 1–36500；省略表示跟随全局默认（初始为 30、60）。创建请求重放不会覆盖后续修改的保留设置。返回的同名字段中 0 表示继承，`HistoryDays=-1` 表示永久历史。

首次创建响应 `201`；相同用户以同一 LibraryId 和 Name 重试返回 `200`；同一 ID 携带不同 Name 返回 `ObjectConflict`。响应：

```json
{
  "RetCode": 0,
  "Message": "success",
  "Library": {
    "LibraryId": "<UUID>",
    "OwnerUserId": "<UUID>",
    "Name": "Documents",
    "TrashDays": 0,
    "HistoryDays": 0,
    "HeadCommitId": null,
    "ETag": "\"head-version-0\"",
    "CreatedAt": "2026-08-09T00:00:00Z",
    "UpdatedAt": "2026-08-09T00:00:00Z"
  }
}
```

`OwnerUserId` 是 library bind 客户端所需的响应字段，服务端必须返回；旧客户端可以忽略该字段。新客户端用它把访问 token 与提交作者绑定，不接受用户手填身份；缺失或无效时客户端将服务端视为不兼容且不得上传对象或发布 Head。同一所有者下 Name 唯一。所有服务端查询、对象路径和锁都以 `(OwnerUserId, LibraryId)` 定位资料库，不能通过全局 UUID 冲突泄露其他用户资源。错误：`InvalidArgument`、`AlreadyExists`、`ObjectConflict`。

## ListLibraries

`GET /v1/libraries?PageSize=100&PageToken=...`

响应：

```json
{
  "RetCode": 0,
  "Message": "success",
  "Libraries": [
    {
      "LibraryId": "<UUID>",
      "Name": "Documents",
      "HeadCommitId": "<CommitId>",
      "ETag": "\"head-version-8\"",
      "CreatedAt": "2026-08-09T00:00:00Z",
      "UpdatedAt": "2026-08-09T01:00:00Z"
    }
  ],
  "NextPageToken": ""
}
```

默认按 `CreatedAt, LibraryId` 升序稳定分页。

## ListFiles

`GET /v1/libraries/{LibraryId}/files` 返回当前发布版本的根目录。可选查询参数：`CommitId` 固定已发布提交，`Path` 指定规范相对目录（默认 `.`），`Offset` 是从零开始的目录项偏移量（默认 0）。`FoldersOnly=1` 在排序、计数、分页前仅保留子目录。`Sort` 可取 `name`（默认）、`size`、`modified`，前缀 `-` 表示降序。先对整个目录排序，再分页；翻页时保持 `Sort` 不变。大小或修改时间相同时按同方向的名称顺序排列。

响应包含 `RetCode`、`Message` 和 `Directory`。`Directory` 含 `CommitId`、`Path`、`Parent`、`Entries`（每项含 `Name`、`Type`、`ModifiedAt`、`Size`）、`Total`（匹配的直接子项总数，含未加载页）和 `NextOffset`。`Size` 是十进制字节数字符串：文件为逻辑长度，目录为该快照下所有子文件长度之和（递归、按路径计数），空文件和空目录均为 `"0"`。每页最多 50 项；翻页沿用返回的 `CommitId` 和 `Path`，传入 `NextOffset`；零表示结束。尚未发布的资料库根目录返回 `CommitId: null` 和 `Entries: []`；已发布的空目录返回实际提交 ID 和空数组。未知库、他人资料库、未发布的提交和不存在的目录（包括该路径现为文件）返回 `404/2000`；非法参数或超出目录长度的偏移返回 `400/1000`。只读取元数据，不下载文件内容。网页与桌面浏览、搜索时发送 `Filecloud-Directory-Sizes: deferred`。按大小排序时会先统计当前目录所有条目的实际大小。其他排序下，列表直接返回已知目录的 `Size`，未知目录返回 `""`（不同于空目录的 `"0"`），不启动也不等待子树遍历。正常浏览时，两端只对进入视口的未知目录按该行 `CommitId`、`Path` 查询 `/size`；搜索不触发补算。未携带该请求头时仍返回完整大小。

## 文件管理与打包下载

路径相对 `/v1/libraries/{LibraryId}`。选择范围由已发布的 `CommitId` 和源目录 `Directory`（根为 `.`）固定。用 `Names` 指定不重复的直接子项名称，或者用 `All: true` 选择该目录所有分页的条目，配合可选 `Except` 排除个别名称。两种方式互斥，选中和排除的名称均须实际存在；选择不能为空。

`POST /file-actions` 接受最多 2 MiB 的 JSON。例如 `{"Action":"move","CommitId":"<当前提交>","Directory":"工作","Names":["报告.pdf","附件"],"Destination":"归档"}`。成功返回 `200` 和新 `CommitId`。

| `Action` | 参数与结果 |
| --- | --- |
| `mkdir` | 只指定父目录、`CommitId` 和新 `Name`，无选择。空库首次在根目录创建时 `CommitId` 为空字符串。 |
| `rename` | `Names` 只含一个原名，`Name` 是新名，允许仅改变大小写。 |
| `move` / `copy` | `Destination` 是该库已有目录，不能是选中的目录或其子目录。移动须更换目录。可选 `KeepBoth: true` 给重名项加编号，文件扩展名保留；同目录复制也适用。 |
| `delete` | 整批移入回收站，每个直接选中的条目各一条记录，包含对应子树和文件历史。 |

修改要求 `CommitId` 仍为当前 Head。整批作为一次向前提交发布，校验所有路径和锁。重名（含大小写折叠冲突）返回 `409/3000`，过期选择或并发发布返回 `412/3002`，网络盘锁冲突返回 `503/5001` 和 `Reason: DAVLocked`。出错不部分发布，不覆盖已有条目。移动和改名不额外生成删除记录。

`POST /archive` 使用 `application/x-www-form-urlencoded`（最多 4 MiB），同样传入 `CommitId`、`Directory`，重复 `Names`，或传 `All=1` 和可重复的 `Except`。支持仍可读取的历史快照。示例：`Directory=.&CommitId=…&Names=docs&Names=notes.txt`。成功为 `200 application/zip` 附件，相对于所选目录保留层级、空目录和文件修改时间。单选以条目名命名，多选为 `Filecloud.zip`。最多包含 100,000 个路径，路径名累计最多 32 MiB；超限返回 `413/3005`。先核对选择和目录范围，再逐块校验、流式输出 ZIP（Store，不二次压缩）。开始传输后读取或校验失败会中断连接，需重新下载。

## 收藏、最近访问与文件夹外观

`GET /v1/libraries/{LibraryId}/marks` 返回当前账号的 `Marks` 列表。每项含 `Library`、`Name`（库名）、`Path`、`Favorite`、`Appearance` 和 `Visited`（Unix 毫秒，0 表示没有访问记录）。`POST` 同一路径提交 `{"Path":"docs/a.txt","Favorite":true}` 收藏，`false` 取消；同时省略 `Favorite` 和 `Appearance` 记录最近访问。记录访问和添加收藏只接受当前已发布路径。支持 Bearer 和同源浏览器会话。

- `POST .../marks` 提交 `{"Path":"docs","CommitId":"…","Appearance":"purple:work"}` 设置文件夹外观，传空字符串恢复默认。颜色可选 `blue/green/orange/red/purple/gray`，图标可选 `folder/star/image/music/work`。只允许当前 Head 的目录，提交已变更时返回 412；与 `Favorite` 互斥。外观不写入文件内容或发布新版本。
- `GET .../marks?Path=docs` 返回 `ActiveLinks`，仅统计当前账号对该路径直接创建、尚在有效期且仍有额度的链接。

## 跨目录移入回收站

`POST /v1/libraries/{LibraryId}/trash-files` 接受 `{"CommitId":"<当前提交>","Paths":["视频/a.mov","归档/b.zip"]}`。每次仅操作一个资料库，接受 1–1,000 个不重复的规范文件路径，不接受根目录或文件夹。单次请求在同一版本上核对全部路径，归档后一次发布，成功返回 `200` 和新 `CommitId`。沿用 `file-actions` 的所有者、同源、WebDAV 锁、分享与标记清理规则。版本冲突返回 `412/3002`。跨资料库分别确认结果，响应丢失时先检查云端列表和回收站，避免重放。

## 全局搜索、大文件、相册与空间统计

以下只读接口均使用当前所有者的资料库范围，接受 Bearer 或同源浏览器会话。

`GET /v1/discover` 使用服务端文件索引，返回 `RetCode`、`Indexing`、`Items` 和 `NextPageToken`。每项含 `LibraryId`、`LibraryName`、`CommitId`、`Path`、`ModifiedAt`、`Type`（`File` 或 `Directory`）及 `Size`（逻辑字节数的十进制字符串，目录为空字符串）。支持 `LibraryId` 限定一个活动资料库，`PageSize` 默认 100、最大 500。排序值相同时，按资料库 ID、路径依次降序。

- `Mode=search&Query=报告`：按修改时间倒序。`Query` 必填，只匹配文件名或目录名，按 NFC 规范化并转小写后做字面子串匹配。可选 `Since` 是含边界的修改时间下限（RFC 3339，整秒）。`Kind` 默认 `all`，可选 `file`、`directory` 或具体文件类型。
- `Mode=largest&PageSize=20`：按文件大小倒序，不含目录，不接受非空的 `Query` 或 `Since`。`Kind` 默认为 `file`。未限定资料库和具体类型的首页另含 `Categories`：`video`、`image`、`document`、`audio`、`other` 五类当前文件逻辑字节总数（十进制字符串）。分类图的文档含 PDF、表格、演示和文本；代码和压缩包计入其他。不同路径引用相同内容时逐路径计量。
- 具体文件类型按扩展名划分，可选 `image`、`pdf`、`document`、`spreadsheet`、`presentation`、`text`、`video`、`audio`、`archive`、`code` 或 `other`。

`GET /v1/photos` 沿用 `Photos` 数组而非 `Items`，按修改时间从新到旧列出支持缩略图的 JPEG、PNG、GIF、WebP 文件。`Query` 为可选照片名筛选。列表的预览和缩略图使用各项的固定提交。三个视图共用以下分页约定。

- 首次请求时，如果范围内有资料库尚未整理完，返回 `202`、`Indexing: true` 和 `Retry-After: 1`。稍后重新请求首页。成功时 `Items` 或 `Photos` 为数组，`NextPageToken` 为空表示已结束。
- 续页保持筛选条件，传入 `PageToken`。游标绑定账号和首页索引版本，自首页起有效 15 分钟。期间新发布的内容在下一次刷新显示；已删除资料库或已过期快照不再返回。游标过期返回 `410/2001`，无效或不匹配返回 `400/1000`，应从首页重新加载。指定资料库不可见返回 `404/2000`。

- `GET /v1/libraries/{LibraryId}/thumbnail?CommitId=…&Path=…` 从指定已发布快照读取图片，返回长边不超过 384 像素的 JPEG。输入限 32 MiB、2400 万像素，超出字节限制返回 413，尺寸超限或格式不支持返回 415。响应禁止缓存。
- `GET /v1/libraries/{LibraryId}/space` 返回 `CommitId`（未发布时为 null）、`ContentBytes`（当前文件、有效历史和回收站仍引用的内容块按库去重后的字节数）、`Versions`（当前版本以外的有效历史快照数）、`Reclaimable`（历史保留 1 天可释放的独占块字节数）。不计元数据、未发布对象和文件系统开销。这里只预览，不返回修改保留策略所需的确认凭据。

## 文件上传

以下路径均相对 `/v1/libraries/{LibraryId}`，成功返回 `200` 及通用 JSON 字段。目录为规范相对路径，根目录填 `.`。只接受已有目录；尚无 Head 的资料库可直接上传到根目录。单个文件独立发布。

1. `POST /uploads/check`：JSON `{"Directory":"docs","Names":["report.txt","photo.jpg"]}`，最大 1 MiB，1–1000 个文件名。`Targets` 按输入顺序返回 `Name`、`Type`、`ModifiedAt` 和 `Version`。`Type` 为空表示可新建，`Invalid` 表示该名称或完整路径非法，`File`、`Directory` 表示有重名条目。按协议大小写折叠查重，只有名称完全相同的文件返回非空 `Version`，供用户确认替换时回传。预检不预留名称。响应另含 `Challenge`，供本批文件和文件夹核对已有块。
2. `POST /uploads/reuse`（可选）：JSON `{"Challenge":"<预检值>","Blocks":[{"BlockId":"<块 SHA-256>","Size":4194304,"Proof":"<内容证明>"}]}`，最大 16 KiB，每次 1–32 个块。`Size` 为实际块长（1–4194304 字节）；`Proof` 为 `SHA-256(UTF-8(Challenge) || 原始块字节)` 的小写十六进制，用原字符串作前缀，不解码 Base64。服务端在当前所有者和资料库内核对长度、块 ID 和证明。响应 `Receipts` 与输入顺序一一对应：非空回执可直接用于发布；块不存在、长度不符、摘要或证明不匹配都返回空字符串，需上传该块。无效或跨库的挑战返回 `400/1000`，超量返回 `413/3005`。核对使用上传并发限额，通过后更新块的 GC 宽限期，不计为新上传的正文。
3. `POST /uploads/blocks`：`application/octet-stream`，`Content-Length` 为 1–4194304，`Filecloud-Block-Id` 为正文 SHA-256 的小写十六进制。沿用 PutBlock 的摘要、并发、磁盘空间和流量预算检查。成功返回不透明的 `Receipt`，仅可用于当前所有者、资料库及对应块长度。块写入不改变 Head；同一块可复用回执。续传不依赖旧回执：重新预检并按当前文件内容核对，跳过已获新回执的块。
4. `POST /uploads`：JSON `{"Directory":"docs","Name":"empty.txt","Mode":"create","Version":"","Size":0,"Blocks":[]}`，最大 24 MiB。`Size` 是字节数（整数，最大 1 TiB）；`Blocks` 是按内容顺序排列的回执，除末块外每块恰好 4 MiB，空文件使用空数组。`create` 只新建；`keep` 选择未占用的 `名称 (n).扩展名`；`replace` 必须附带预检返回的原文件 `Version`，其他模式的 `Version` 为空。返回实际 `Name` 和 `CommitId`。
5. `POST /uploads/folders`：JSON `{"Directory":".","Name":"报告","Mode":"create","Items":[{"Path":"附件/空目录","Folder":true},{"Path":"说明.txt","Size":0,"Blocks":[]}]}`。每个 `Path` 相对于新文件夹，自动补齐中间目录，`Items: []` 创建空文件夹。文件的 `Size`、`Blocks` 与单文件一致。清单最多 24 MiB，文件和目录合计最多 10,000 项（含补齐的目录，不含最外层文件夹）。只允许 `create` 或 `keep`，不合并或替换已有目录；清单全部通过后一次发布，返回实际 `Name` 和 `CommitId`。

发布前重读最新目录，核对替换目标的路径、内容和修改时间，保留同目录其他文件的更新。新建撞名、替换目标变化或最终 Head 条件冲突返回 `412/3002`，必须重新核对，原批量替换决定不自动沿用。沿用 Web 的前向提交、完整快照校验及锁检查；锁冲突返回 `503/5001`、`Reason: DAVLocked`。相同内容替换不产生重复版本。发布结果未知时先刷新目录，禁止盲目重放，尤其是 `keep`。未发布的块按现有 GC 规则回收。

## GetLibrarySize

`GET /v1/libraries/{LibraryId}/size?CommitId=…` 返回 `RetCode`、`Message`、`Size` 与 `Items`。`Items` 是快照内文件和子目录的路径总数（十进制字符串，不含根目录）。`Size` 为该已发布快照根目录的逻辑字节总数（十进制字符串），包含全部子目录，每个文件路径分别计数，不叠加其他版本或回收站。可附加 `Path` 指定该快照内的目录，仅统计其子树。网页先显示资料库列表，再按各行的 `HeadCommitId` 读取大小；没有 Head 的库直接显示 `0 B`。

服务进程按所有者、资料库和不可变目录对象 ID 复用最近完成的 4096 个子树总量。同一子树的并发请求合并，失败不入缓存。发布改动后，变化的目录及其祖先产生新 ID；未变子树仍可直接取值。缓存淘汰或进程重启后按需重算；SQLite 和 PostgreSQL 共用这一行为，无需迁移或重新索引。

## GetFileHistory

`GET /v1/libraries/{LibraryId}/file-history?CommitId=…&Path=…[&PageToken=…]`

`CommitId` 必须是固定的已发布主线提交，`Path` 是该提交内文件的规范相对路径，按 URL 查询参数编码。首次请求返回该文件在该提交的状态。更早的记录按主线从新到旧读取，每页从最多 50 个主线提交中筛选变更；还有更早的提交时，额外读取下一页的首个提交作边界比较。即使本页没有这个文件的变更也可能有下一页。续页沿用原 `CommitId` 和 `Path`，仅追加 `PageToken`，不跟随新 Head。

响应包含 `RetCode`、`Message` 和 `FileHistory`。后者包含 `LibraryId`、`AnchorCommitId`、`Path`、`Current`（`CommitId`、`FileId`、`ModifiedAt`；续页为 `null`）、`Versions` 数组和 `NextPageToken`（结束时为空字符串）。已在 Web 删除的单文件记录不再列出，不改变发布提交及其快照。`IsCurrent` 标记截至锚定提交该路径最近一次变更，翻页时延续同一判断。每条变更另含 `CreatedAt`、`Message`、`Change`（`added`、`content` 或 `modified-time`）。非法参数/游标返回 `400/1000`，无权访问的库、未发布的提交或首次读取时不存在的文件统一返回 `404/2000`；历史读取繁忙返回 `429/4000` 并携带 `Retry-After`。

## DeleteFileVersion

`DELETE /v1/libraries/{LibraryId}/file-history/{CommitId}?Path=…&AnchorCommitId=…`

`CommitId` 是所选变更记录的提交，`Path` 是该文件的规范相对路径，`AnchorCommitId` 是打开列表时的主线提交。仅所有者可删除。成功返回 `204`，无响应体；该路径的这条记录移入回收站，不改变 Head 和快照。在回收站中放回记录也不发布 Head。参数非法返回 `400/1000`，记录不存在或已删除返回 `404/2000`，锚点过期返回 `412/3002`，选中当前版本返回 `409/3007`。

## GetLibrary

`GET /v1/libraries/{LibraryId}`

返回与 `CreateLibrary` 相同的 Library 对象，并在 HTTP `ETag` header 返回当前 Head 版本。不存在返回 `NotFound`。

## GetLibraryHead

`GET /v1/libraries/{LibraryId}/head`

响应：

```json
{
  "RetCode": 0,
  "Message": "success",
  "Head": {
    "CommitId": "<CommitId-or-null>",
    "ETag": "\"head-version-8\""
  }
}
```

HTTP 同时返回 `ETag`。客户端可发送 `If-None-Match`；未变化返回 `304`，无 JSON body。

## WaitForHeadChange

`GET /v1/libraries/{LibraryId}/head/changes?after={CommitId}` 使用与读取 Head 相同的 Bearer 会话和所有者范围。`after` 为空表示尚无已知提交。若当前 Head 已不同，立即返回 `200` 和 `{"CommitId":"<当前提交>"}`（空库的值为 `""`）；否则等待发布，约 20 秒内无变化返回 `204`，客户端可用相同游标继续等待。发布成功才唤醒等待者，单纯上传块或未成功的提交不会触发。连接中断后用最后看到的提交重连即可，无需重放每次通知。

此接口只提示客户端运行普通双向同步；它不传文件，也不推进客户端的同步基线。

## CheckObjects

`POST /v1/libraries/{LibraryId}/object-checks`

检查服务端缺失对象，只是传输优化，不是发布验证。每次最多 1000 个 ID，整个 JSON 最大 1 MiB。

请求：

```json
{
  "Objects": [
    {"ObjectId": "<sha256>", "ObjectType": "Block"},
    {"ObjectId": "<sha256>", "ObjectType": "Directory"}
  ]
}
```

`ObjectType` 取 `Block`、`File`、`Directory`、`Commit`。

响应：

```json
{
  "RetCode": 0,
  "Message": "success",
  "MissingObjects": [
    {"ObjectId": "<sha256>", "ObjectType": "Block"}
  ]
}
```

对象存在不代表其可被新 Head 引用；`UpdateLibraryHead` 仍执行完整图验证。

## 资源预算

- Commit JSON 最大 64 KiB；File JSON 最大 20 MiB；Directory JSON 最大 32 MiB；元数据 JSON 最多嵌套 256 层（顶层容器计为第一层）。
- 一个 File 最多 262144 个 blocks，最大逻辑大小 1 TiB。
- 一个 Directory 最多 100000 个 entries；快照树深最多 256。
- 一次 Head 验证的共享总预算为 2000000 个去重对象，包含当前 Root 和第二 parent 首次引入的全部对象；首次引入的 Commit 最多 1024 个，parent 遍历深度最多 1024。
- 普通提交验证当前 Root。合并提交还必须验证第二 parent 首次带入已发布历史的 Commit 和快照，直到遇到已发布可达对象；作者、类型、摘要和引用均需验证。
- JSON 解析、数组分配和图遍历必须先检查预算；任一预算超限返回 `PayloadTooLarge`，不得部分接受 Head。Head 验证受全局工作池、每资料库单并发和请求 deadline 约束，相同 ETag 的重复昂贵验证可短期缓存结果。
- block 始终流式处理，不按 `Content-Length` 一次性分配内存。
- 每个对象 PUT 在读取正文前取得全局和用户并发槽并设置读取 deadline；无槽返回 `RateLimited`。PutBlock 还按 Content-Length 原子预留临时字节，失败时释放。
- 磁盘剩余空间低于总容量 5% 或 1 GiB（取较大值）时拒绝新的对象 PUT，返回 `Unavailable`。用户滚动时间窗内首次接收的对象字节达到安全预算时返回 `RateLimited`；重传已存在对象不重复计费。这些限制用于保护共享服务，不是用户可配置容量配额。

## PutMetadataObject

`PUT /v1/libraries/{LibraryId}/objects/{ObjectType}/{ObjectId}`

`ObjectType` 只能是 `files`、`directories`、`commits`。Header：`Content-Type: application/json`。正文可为普通 JSON，服务端解析、校验、按 RFC 8785 重新规范化并计算 SHA-256；摘要必须等于 URL ObjectId。

成功首次写入返回 `201`，同内容已存在返回 `200`：

```json
{
  "RetCode": 0,
  "Message": "success",
  "Object": {
    "ObjectId": "<sha256>",
    "ObjectType": "File",
    "Created": true
  }
}
```

未知字段、重复 JSON key、错误 Type/Version 或非法路径名返回 `InvalidArgument`。正文、数组、深度或对象数量超过硬限制返回 `PayloadTooLarge`。同 ID 不同内容返回 `ObjectConflict`；摘要不同返回 `HashMismatch`。

## GetMetadataObject

`GET /v1/libraries/{LibraryId}/objects/{ObjectType}/{ObjectId}`

成功返回 `application/json` 的 RFC 8785 规范字节，并带强 ETag：`ETag: "<ObjectId>"`、`Cache-Control: private, immutable`。不存在返回 `NotFound`。

## PutBlock

`PUT /v1/libraries/{LibraryId}/blocks/{ObjectId}`

Header：`Content-Type: application/octet-stream`、`Content-Length` 必填。缺失或非法 Content-Length 返回 `InvalidArgument`；正文超过 4 MiB 返回 `PayloadTooLarge`；零长度返回 `InvalidArgument`。空文件由空 Blocks 数组表示。File 校验时，除最后一个 block 外都必须恰好为 4 MiB，最后一个 block 为 1 byte 至 4 MiB。服务端流式写临时文件并计算 SHA-256，匹配后原子发布。

成功首次写入 `201`，已存在相同 block `200`：

```json
{
  "RetCode": 0,
  "Message": "success",
  "Block": {
    "ObjectId": "<sha256>",
    "Size": "4194304",
    "Created": true
  }
}
```

连接中断不得留下最终对象；临时文件由宽限期清理。

## GetBlock

`GET /v1/libraries/{LibraryId}/blocks/{ObjectId}`

成功返回 `application/octet-stream`，带 `Content-Length`、`ETag: "<ObjectId>"`、`Cache-Control: private, immutable`。第一阶段按 block 恢复，不要求单 block Range；客户端重新请求未完成 block。

## UpdateLibraryHead

`PUT /v1/libraries/{LibraryId}/head`

必须带从 `GetLibraryHead` 获得的单个强 `If-Match`；初始空 Head 使用 `"head-version-0"`。请求正文最大 4 KiB。缺失 `If-Match` 返回 `PreconditionRequired`；弱 ETag、ETag 列表、`*` 或语法错误返回 `InvalidArgument`。请求：

```json
{
  "CommitId": "<CommitId>"
}
```

服务端在一个事务语义内：

1. 鉴权并读取当前 Head/ETag。
2. 比较 `If-Match`。
3. 登记该库的发布活动后读取 Commit，验证 `AuthorUserId` 等于认证用户，并验证其第一个 Parent 与当前 Head 一致；初始提交 Parents 为空。
4. 遍历并校验当前 Root 的完整可达图、对象类型、摘要、block 总大小和路径规则。若存在第二 parent，只沿尚未发布的分支验证它首次引入发布历史的子图，遇到已发布 Commit 边界即停止。
5. 用短数据库事务再次比较 Head/ETag，并原子更新 Head、head version 和发布 reachability 索引。第 4、5 步都在同一次发布活动内，在线 GC 不会在两步之间删除对象。

响应 `200`：

```json
{
  "RetCode": 0,
  "Message": "success",
  "Head": {
    "CommitId": "<CommitId>",
    "ETag": "\"head-version-9\""
  }
}
```

`If-Match` 不匹配始终返回 `HeadConflict` 和当前 Head；不得修改 Head。缺对象返回 `MissingObject`，响应最多列出前 100 个缺失 ObjectId 并给出 `Truncated`，不得接受部分发布。

CAS 请求结果因断网而未知时，客户端必须调用 `GetLibraryHead`：当前 CommitId 等于待发布 CommitId 表示已成功，否则按 pending publication 状态重试或合并。服务端不得仅因 CommitId 相同绕过旧 ETag 返回成功。

## Health

`GET /healthz` 仅表示进程存活，不访问数据库。

`GET /readyz` 检查服务持有的数据目录锁、元数据库可读和对象目录可写；成功返回 `200`，失败返回 `503`。响应不得泄露内部路径或数据库 DSN。

`204` 与 `304` 没有响应正文，不受 JSON envelope 规则约束。已认证用户访问不属于自己的 Library 与资源不存在统一返回 `404 NotFound`，避免泄露资源身份。

## 协议版本演进

- URL 主版本 `/v1` 内只允许向响应增加可忽略的可选字段。
- 客户端发送未知请求字段默认拒绝，防止拼写被静默忽略。
- `/v1` 只接受对象 `Version: 1`。对象编码一旦发布不可原地改变。
- 本次 Unicode 17.0 更新在 `/v1` 内采用新的 NFC 与同名判定表，保留对象编码、哈希算法和 URL，不增加客户端版本检查。其余涉及新对象 Version、字段删除、类型变化、哈希输入或路径语义的变更仍须发布新的 HTTP 主版本。
- [WebDAV](./webdav-office.md) 使用独立 `/dav/` 路径和应用密码，不复用这些对象路由。原生发布涉及 DAV 写锁时返回 `503/5001`、`Retry-After` 及可选的 `Reason: DAVLocked`；候选整体保留，解锁后再发布。
