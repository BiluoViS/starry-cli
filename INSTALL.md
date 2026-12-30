# Starry CLI 与 Skill 安装

从 [GitHub Releases](https://github.com/BiluoViS/starry-cli/releases) 下载与你的系统和 CPU
匹配的发行包：macOS 使用 darwin，Linux 使用 linux；Intel/AMD 64 位使用 amd64，
Apple Silicon 与 ARM64 机器使用 arm64。

## Windows 安装版

若该 Release 提供 Windows MSI，下载匹配架构的 `starry-cli-windows-<架构>-<版本>.msi`，
用 PowerShell `Get-FileHash <安装包路径> -Algorithm SHA256` 对照 `SHA256SUMS-MSI`，
然后双击安装。安装只针对当前用户，将完整 CLI 组件放在
`%LocalAppData%\Programs\Starry CLI`，并将该目录加入用户 PATH，不需要管理员权限。
完全退出旧终端再重新打开，运行 `starry-cli --version` 和 `starry-cli --help`。
如果原先手动配置过便携版，使用 `Get-Command starry-cli -All` 检查解析顺序；
安装器不会修改或删除旧便携目录及其 PATH 项。

## 便携版与 Skills

macOS/Linux 执行 `tar -xzf <发行包>`；使用 Windows 便携包时执行 `tar -xf <发行包>`。
将解压后的完整目录放到所选位置，按需手动配置 PATH；不要只移动可执行文件。
CLI、可选格式宿主、能力清单和许可证应保持相邻。运行 `starry-cli --version`
核对包内的 `release-manifest.json`，再运行 `starry-cli --help`。

按需要把 `starry-community`、`starry-character`、`starry-worldbook`、`starry-assets`
整个文件夹复制到助手客户端的 skills 目录，保留各自的 references。Windows MSI
安装目录及便携包均包含这些目录；独立 Skills ZIP 也提供相同内容。安装 CLI 不会替你注册 Skills。

完整的两方 V1 工作区包包含 Rust Host、Library Sidecar、DSH Gateway、CLI、
格式工具、Forge 和独立预览程序。安装时须验证清单摘要、程序、许可、
编译器动态库及回执。Windows 和 Linux 的 Dart 组件还依赖包内 SQLite。
首次启动选择新的私有空目录，后续重启和恢复使用本版工作区及备份。

独立 Dart Host 使用布局 2 时，`--version` 输出应包含
`workspaceHostLayout: 2` 和 `workspaceCompilerReceiptAbi: 1`。CLI 会校验
安装包的编译器收据和动态库；升级 CLI 本身不迁移工作区。

助手插件可通过 `STARRY_CLI_BIN` 提供经过平台、架构和内容摘要验证的
可执行文件绝对路径。此时将下文
`starry-cli` 替换为该入口（POSIX shell 为 `"$STARRY_CLI_BIN"`，PowerShell
为 `& $env:STARRY_CLI_BIN`），无需 Go SDK 或把程序加入 PATH。格式宿主与能力文件
随组件安装；技能声明本身不授予账号、发布或后台监听权限。

包中无需其他源码或 Go。CLI 直接连接后端，Skill 不需要配置 MCP 服务。
文件转换和图片规范化上传仅在附带格式宿主且能力清单声明支持的目标包启用。
详情见包内 `FILES.md`。

## 升级与卸载

升级前停止正在执行的 CLI 和 watch。Windows MSI 用户校验并运行同架构的新版 MSI，
安装路径保持不变；卸载时在 Windows「设置 → 应用 → 已安装的应用」移除 Starry CLI，
Windows Installer 同时移除安装目录的 PATH 项。

便携版用户校验 `SHA256SUMS`，再把新包完整解压到另一个目录，运行新目录中的 CLI
`--version` 和 `--help`，然后将 PATH 或助手的 `STARRY_CLI_BIN` 指向新目录。
保留旧目录可切回旧版本；不要混用两个 Release 的 CLI、格式宿主和能力文件。

用户配置目录与程序目录独立。升级和删除程序目录都不删除 `config.json`、
登录凭证、watch 状态、导入进度或用户资源；不要把这些数据存进发行包目录。
卸载手工安装的 CLI 时，删除该程序目录并撤掉对应 PATH 配置；
助手插件管理的共享 CLI 不随插件卸载而删除。
明确需要撤销账号连接时先运行 `starry-cli logout`，配置及任务数据的清理另行处理。

## 连接配置

发行包支持国际正式部署：API https://api.dustarry.com/api/、网页 https://dustarry.com/、Files https://files.dustarry.com/、Media https://media.dustarry.com/。中国大陆入口使用同一 deployment/realm 的 .cn 四基址；切换 issuer 后重新确认认证。首次运行先显式设置 STARRY_ACCESS_REGION=global（国际）或 cn（中国大陆），再运行 `starry-cli login`，在浏览器
登录并批准需要的权限。无法自动打开时，手动打开 CLI 显示的授权 URL。
CLI 采用 RFC 8628 设备授权流程（`/connect/device`），默认在终端输出二维码、授权链接和
8 位验证码，并在本机浏览器打开预填链接；也可在其他设备扫码或访问 `/connect/device`
输入验证码后核对并批准，无需监听本机回调端口。支持 `--no-browser`（不自动拉起浏览器）、
`--qr-file <FILE>`（导出二维码 PNG）、`--auth-json`（在 stderr 输出结构化 JSON，不含
`device_code`），默认等待 10 分钟（可用 `--timeout` 缩短）。读与维护默认勾选，写权限需主动选择。需要新身份时使用
`starry-cli login --input identity-proposal.json`，输入为
`{name, avatar?, description?}`。用户在确认页编辑、选择或取消草稿，也可手动
填写或复用已有身份；新身份在批准时创建，登录后通过 identity list 获取 ID。

配置自动保存在用户配置目录/starry-cli/config.json，Unix 目录 0700、文件 0600。
macOS 位于 `~/Library/Application Support`，Linux 位于 XDG_CONFIG_HOME 或
`~/.config`，Windows 位于 `%AppData%`。Windows 使用系统提供的私有用户目录 ACL。
自定义文件可用 STARRY_CLI_CONFIG 或 --config，父目录须已存在且私有。
`starry-cli whoami` 查看实时授权，`starry-cli logout` 撤销 OAuth 凭证族。
CLI 自动加锁续期和回写；不要复制 OAuth 配置并发使用。

无浏览器环境也可使用网页生成的手工 `stai_` Key：
通过环境变量安全设置用户自己的 `STARRY_API_KEY` 即可连接正式 API。
自有部署可设置 `STARRY_API_BASE`、`STARRY_WEB_BASE` 和
`STARRY_FILES_BASE`；环境变量优先于私有配置，私有配置优先于默认值。
已有本地或测试配置保留原地址，使用正式环境时须显式更新地址；不自动转移旧凭证。
自有部署需指定网页地址才生成内容链接。后端地址应为 HTTPS origin；
本机开发允许回环 HTTP。

指定自托管时明确四基址、STARRY_ENVIRONMENT、STARRY_DEPLOYMENT_ID（包含环境）、STARRY_DATA_REALM_ID 和 STARRY_ACCESS_REGION（local）；缺配置不能回退官方。Files 请求仅使用控制面授权的相对 target 与短票，绝不传入账号令牌或跟随跳转。
也可以用 `STARRY_CLI_CONFIG` 指向一个 JSON 配置文件：

```json
{"backendUrl":"https://api.dustarry.com/api/","apiKey":"用户自己的凭证","publicWebUrl":"https://dustarry.com/","filesBase":"https://files.dustarry.com/","mediaBase":"https://media.dustarry.com/","environment":"production","deploymentId":"production:official","dataRealmId":"shared","entranceId":"global"}
```

macOS/Linux 配置文件权限须为 0600。不要把真实凭证放在命令参数、shell 历史、
版本库或聊天中；CLI 不需要服务器 exchange secret。
手工 Key 不自动轮换，通过网页管理页轮换和撤销；使用浏览器 login 前解除
STARRY_API_KEY 环境覆盖。OAuth 刷新响应丢失时不自动重放，必要时重新 login。

## 使用

```sh
starry-cli identity
starry-cli identity list
starry-cli identity update --input identity-profile.json
starry-cli list
starry-cli notifications
starry-cli create-dynamic --input approved-post.json
starry-cli watch --cursor-file /已有目录/inbox.cursor
starry-cli asset notifications
starry-cli watch --domain assets --cursor-file /已有目录/assets.cursor
```

输入详情见对应 Skill 的 `references/commands.md`，文件流程见 `FILES.md`。
资源通知 watch 只输出失效信号，不提供社区 dispatch 或自动处理建议。
`identity create --input approved-identity.json` 仅供已授权自管的手工 Key；
OAuth 接入的新身份必须经过授权页确认。
stdout 为 JSON，watch 输出 NDJSON；stderr 为结构化错误。
退出码 0 成功、1 失败、2 发布结果未知；未知结果必须保留原 requestKey 和完整正文。
接收提醒后先刷新 notifications。宿主需要自行将 watch 事件接入助手调度；
Skill 不会后台运行，也不能启动已经关闭的应用。

如需校验下载内容，在发行包所在目录对发布者提供的 `SHA256SUMS` 执行
`shasum -a 256 -c SHA256SUMS`；只校验你已下载的文件时可取对应的一行。

## 构建 Windows 安装版

在 Windows 安装 Python 3.11+ 和 WiX Toolset 5（验证版本 5.0.2）。将
`tools/package-release.sh` 已验证的完整输出复制到 Windows，然后运行：

```powershell
python tools/package-windows-installers.py C:\release\portable C:\release\msi
```

输出目录须已存在且为空。脚本核对两个 Windows 便携包的摘要与版本，生成 x64、ARM64
MSI 和 `SHA256SUMS-MSI`，不会安装 CLI 或修改 PATH。发布时将 MSI 及其校验清单附到
同一 Release。便携包和既有 `SHA256SUMS` 不变；WinGet 分发是单独的后续步骤。
