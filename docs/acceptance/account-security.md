# 账号安全与认证器两步验证验收

## 交付范围

- Web「用户设置」侧栏中，「账号安全」和「账号与偏好」同级。密码表单和校验反馈已迁移，新密码仍要求 6–18 个 Unicode 码点；登录用户名、语言和头像仍在「账号与偏好」管理。
- 账号级 TOTP 使用 RFC 6238（HMAC-SHA1、6 位、30 秒）。设置时先验证当前密码，仅在设置响应中显示手动密钥；再次验证密码并提交有效验证码后才开启。关闭需要当前密码和未用验证码，不显示已启用的密钥。没有外部二维码或第三方验证调用。
- Web 和 `POST /v1/sessions` 共用先验密码、再检查 TOTP 的路径。通过事务同时消费时间步和签发会话；确认设置的时间步也会消费。每账号 5 分钟内最多尝试 5 次非空验证码。CLI 的 `--totp-stdin` 通过标准输入读第二行，桌面通过随包 CLI 登录。未开启的账号可继续使用旧的三字段登录请求。
- 启用、关闭或停服本机 `user reset-totp` 会撤销该账号现有 Web、CLI 和桌面会话，保留现有 WebDAV 应用密码语义。普通修改或重置主密码不会关闭 TOTP，且仍会撤销会话和 WebDAV 应用密码。中英文步骤和恢复指南见[账号安全](../operations/account-security.md)。

## 实测结果

| 验证 | 结果 |
| --- | --- |
| 根目录 `go test ./...`、认证相关包 `go vet` | 通过。覆盖 RFC 时间向量、相邻时间步与过期、共享限尝试、先验密码、开关确认、Web/API 签发和拒绝、WebDAV 独立性、停服恢复、旧协议及 CLI 机器模式。 |
| 认证相关用例 `CGO_ENABLED=1 go test -race`，原子消费用例重复 30 次 | 通过。并发同一步仅签发一次；签发失败不会消费时间步。 |
| Linux 本机 Chromium/ChromeDriver + 临时服务端 + 从本次 AppImage 提取的真实 CLI | 通过。浏览器原生表单实测英文设置、手动确认、无需码的旧登录、有 MFA 时缺码拒绝和正确码登录、已启用页面不显示密钥、简体中文标题及导航；CLI 正确码登录、跨端重放拒绝、运行中本机重置拒绝、停服重置后免码登录均通过。测试只在内存中交换和计算认证材料，不记录密钥、验证码或令牌。 |
| Wails v3.1.0 重新生成绑定、`npm run build`、桌面 `go test ./...` | 通过。绑定生成与桌面 Go 测试在仓库既有 Ubuntu 24.04 构建环境执行。 |
| `desktop/build/package.sh`（Linux amd64，Ubuntu 24.04，使用预构建前端和校验通过的固定 AppImage runtime），并从新 `.deb` 提取随包 CLI 执行 `TestDesktopTwoDevices` | 通过。重新生成 `desktop/out/filecloud-desktop-linux-amd64.deb` 和 `desktop/out/filecloud-desktop-linux-amd64.AppImage`。 |

## 验收边界

- 未实测桌面原生窗口的 MFA 输入，也未在 macOS/APFS 或 Windows/NTFS 重新打包或验收；本次验证了 Linux 桌面构建、桌面到随包工具的双设备流程以及同一接口的 CLI MFA 实际登录。
- TOTP 不是抗钓鱼方案。需同步设备与服务器时钟；账户恢复依赖能停服和访问数据目录的受信任管理员，没有在线绕过或备用码。运行中的 SQLite 及备份含服务端验证所需的可读密钥，应专门保护。
- 未创建提交，未暂存文件；桌面构建产物仍放在仓库忽略的 `desktop/out/`。
