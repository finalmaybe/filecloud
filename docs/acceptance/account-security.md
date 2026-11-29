# 账号安全与认证器两步验证验收

## 交付范围

- Web「用户设置」侧栏中，「账号安全」和「账号与偏好」同级。密码表单和校验反馈已迁移，新密码仍要求 6–18 个 Unicode 码点；登录用户名、语言和头像仍在「账号与偏好」管理。
- 账号级 TOTP 使用 RFC 6238（HMAC-SHA1、6 位、30 秒）。设置时先验证当前密码，仅在设置响应中显示手动密钥；再次验证密码并提交有效验证码后才开启。关闭需要当前密码和未用验证码，不显示已启用的密钥。没有外部二维码或第三方验证调用。
- Web 和桌面在验证密码后才按需显示独立的验证码表单；没有验证码时不会签发会话。Web 通过限时 HttpOnly Cookie 保存一次性待验证凭据，桌面通过随包 CLI 调用分步 API，第二步均不再提交密码。两者与原有 `POST /v1/sessions` 共用密码校验、TOTP 检查和尝试限制。通过事务同时消费时间步和签发会话；确认设置的时间步也会消费。每账号 5 分钟内最多尝试 5 次非空验证码。CLI 的 `--totp-stdin` 仍通过标准输入读第二行。未开启的账号可继续使用旧的三字段登录请求。
- 启用、关闭、由另一位 Web 管理员在线清除 TOTP，或停服本机 `user reset-totp`，都会撤销该账号现有 Web、CLI 和桌面会话，不改变 WebDAV 应用密码。在线清除需要操作者自己的密码及（若开启 TOTP）未用验证码；不撤销操作者会话。普通修改或重置主密码不会关闭 TOTP，且仍会撤销会话和 WebDAV 应用密码。中英文步骤和恢复指南见[账号安全](../operations/account-security.md)。

## 实测结果

| 验证 | 结果 |
| --- | --- |
| 根目录 `go test ./...`、认证相关包 `go vet` | 通过。覆盖 RFC 时间向量、相邻时间步与过期、共享限尝试、先验密码、开关确认、Web/API 签发和拒绝、WebDAV 独立性、停服恢复、旧协议及 CLI 机器模式。 |
| 认证相关用例 `CGO_ENABLED=1 go test -race`，原子消费用例重复 30 次 | 通过。并发同一步仅签发一次；签发失败不会消费时间步。 |
| Linux 本机 Chromium/ChromeDriver + 临时服务端 + 从本次 AppImage 提取的真实 CLI | 通过。浏览器原生表单实测英文设置、手动确认、无需码的旧登录、有 MFA 时缺码拒绝和正确码登录、已启用页面不显示密钥、简体中文标题及导航；CLI 正确码登录、跨端重放拒绝、运行中本机重置拒绝、停服重置后免码登录均通过。测试只在内存中交换和计算认证材料，不记录密钥、验证码或令牌。 |
| Wails v3.1.0 重新生成绑定、`npm run build`、桌面 `go test ./...` | 通过。绑定生成与桌面 Go 测试在仓库既有 Ubuntu 24.04 构建环境执行。 |
| `desktop/build/package.sh`（Linux amd64，Ubuntu 24.04，使用预构建前端和校验通过的固定 AppImage runtime），并从新 `.deb` 提取随包 CLI 执行 `TestDesktopTwoDevices`、`TestDesktopStagedLogin` | 通过。重新生成 `desktop/out/filecloud-desktop-linux-amd64.deb`、`desktop/out/filecloud-desktop-linux-amd64.AppImage`，并重建 `desktop/out/filecloud-server-linux-amd64`。 |
| 分步登录：Chromium/ChromeDriver、从 AppImage 提取的原生 Wails 窗口（Xvfb）和临时服务 | 通过。两端均实测密码错误停在账号页、仅在密码正确后显示独立验证码页、返回、错误码重试、正确码和无 MFA 登录。Web 还验证待验证 Cookie 不等于会话、服务重启后回到账号页；随包 CLI 验证原有登录方式和跨端验证码重放拒绝。测试不输出认证材料。 |

## 验收边界

- 桌面分步登录的原生窗口验收限于 Linux amd64；未在 macOS/APFS 或 Windows/NTFS 重新打包或验收。
- TOTP 不是抗钓鱼方案。需同步设备与服务器时钟；账户恢复需先线下核实用户身份，可由另一位可登录的 Web 管理员在线执行；无法在线救援时，由有数据目录权限的受信任管理员停服恢复。没有一次性备用码。运行中的 SQLite 及备份含服务端验证所需的可读密钥，应专门保护。
- 未创建提交，未暂存文件；桌面构建产物仍放在仓库忽略的 `desktop/out/`。
