<p align="center">
  <img src=".github/assets/starry-logo.png" alt="Starry 标志" width="120" height="120">
</p>
<h1 align="center">Starry CLI</h1>
<p align="center"><a href="README.md">English</a> · <strong>简体中文</strong></p>

在终端使用 [Starry](https://dustarry.com)：浏览社区、发布动态，以及查询和管理角色、世界书、Skill 与合集。也可以把这些能力接入支持 Skill 的助手。

本仓同时提供 `starry-mcp` 服务。两个程序共用一个 Go 模块、HTTP SDK 和
[动作目录](pkg/actions/)，MCP 的部署与授权见 [MCP 接入说明](MCP.md)。

## 安装

从 [GitHub Releases](https://github.com/BiluoViS/starry-cli/releases) 下载匹配的发行包。Windows 如有 MSI，优先用它安装：它会自动配置当前用户的 `PATH`，安装后重新打开终端即可使用。便携包仍需解压并手动配置 `PATH`。校验和升级方法见[安装说明](INSTALL.md)。

```sh
starry-cli login
starry-cli whoami
starry-cli --help
```

`login` 会打开浏览器完成授权，`whoami` 用于查看当前身份与权限。

## 纯终端 Workspace Host（无需云账号）

macOS/Linux 使用独立 CLI 安装已备齐的完整 Workspace 分发包：`device host-install --package 完整包绝对目录 --programs-sha256 可信清单摘要`。从可信发行校验取得 `workspace-programs.json` 的 SHA-256。CLI 校验全部清单文件、嵌套程序和动态库，流式复制到用户配置目录的 `starry-workspace/programs`，通过受保护的活动指针选择版本；也可显式指定 `--program-directory`。源包不必留在原位置。

`device host-start --workspace 私有绝对目录` 启动或复用共享服务。V1 首次启动使用权限为 0700 的新空目录，重启沿用本版目录。显式 `--create` 可在私有父目录下创建新根。V1 拒绝旧 Host 布局和跨代升级。默认服务独立于终端，关闭 CLI 不停服；`--foreground` 为诊断模式。省略 `--port` 时端口可在重启后变化，`device host-discover --workspace 同一目录` 根据受保护的公开定位文件、实际程序镜像及 HTTP 启动代次核验当前地址，不输出授权。完整包里的 CLI 也可用 `--programs-sha256` 直接启动该包。

仅独立 Dart Host 支持在无界面配对时附加 `--edition-pairing-file 新文件绝对路径`，父目录须受保护且无符号链接。第二个 macOS/Linux 终端执行 `device pair --invite-file 私有邀请绝对路径 --grant-file 新授权文件绝对路径`。不要粘贴、输出或转发一次性票据或 grant；CLI 不读取管理 discovery 回执，也不覆盖已有文件。

本机管理配对使用 `device local-pair --workspace-root 同一目录 --ticket-file 该目录/runtime/admin-pairing-ticket --credential-file 新文件绝对路径`。票据由 Host 创建，CLI 私下读取；新文件保存绑定库身份和批准 scope 的可撤销客户端登记。普通写入可改用 `runtime/pairing-ticket`。后续本地操作用 `--workspace-root` 和 `--credential-file` 替代地址、身份和 grant 参数，每次在本机续接，不因超过 30 天会话窗口要求云登录。`local-renew` 显式检查续接；管理员可用 `local-revoke --client-id ID` 撤销登记。

Host 已在运行时，管理员可签发一次性只读邀请，无需重启：`device local-reader-invite --workspace-root 同一目录 --credential-file 管理凭证绝对路径 --output 新邀请文件绝对路径`。CLI 仅报告签发成功，连接信息和票据写入私有文件。在 DeepSeek Harness 分别填写邀请里的 `connection` 对象与 `ticket` 值；也可用 `device pair --invite-file 新邀请文件绝对路径 --grant-file 新授权文件绝对路径` 消费一次。管理员凭证不传给只读客户端。

`host-stop`、`host-restart` 与 `host-upgrade` 均需该库的管理员凭据。升级要求完整新包和可信摘要，先校验并暂存，排空旧服务后切换活动程序；当前自动升级仅接受既有协议和数据格式。Windows 的原生权限和进程管理路径尚待实机验证；其他平台的实际准出状态仍须以候选矩阵为准。

### 备份一个已安装的固定版本

macOS/Linux：`device backup-export --origin URL --workspace ID --instance ID --components SHA256 --grant-file FILE --edition SHA256 --output 新归档绝对路径`。只向显式配对的 Host 读取固定图。目标必须位于受保护目录，使用支持硬链接的文件系统；仅在完成校验后发布 0600 新文件，绝不替换旧文件。备份**未加密**，请按私人资料保管，不对外分发；不会附加配对 grant、账号回执或运行权限。

请另外保存版摘要。`device backup-verify --edition 独立保存的SHA256 --input 归档绝对路径` 离线核验完整性。格式为不压缩的确定性 ZIP：首项 `manifest.json` 保存清单原字节，后接按摘要排序的唯一 `blobs/<sha256>`。逐一核对依赖可达性、媒体、payload 和内嵌 Skill 文件；请勿解包后重打包。限制为 256 个节点、节点 payload 合计 64 MiB、4,096 个不同 blob、单个 128 MiB、去重 blob 合计 512 MiB。ZIP 上限另留清单和 ZIP 结构空间，合计 514 MiB。

决定修复或恢复前，请先看离线结果。它返回实际 ZIP 大小、实际内容大小和是否同时符合两个 Host 上限（`fits_host_size_limits`）：ZIP 请求最多 130 MiB；清单加去重 blob 最多 128 MiB。`verified` 表示归档完整；即使两个大小都合格，目标库、权限、磁盘空间和宿主可运行性仍须单独核对。

修复是单独的管理员写操作，只针对该 Host **已有安装记录**的版：`device backup-repair --origin URL --workspace ID --instance ID --components SHA256 --grant-file 管理授权文件 --edition 独立保存的SHA256 --input 归档绝对路径 --operation-id 本次操作号`。超过请求上限的归档会在连接或续接本地凭证前被拒绝。CLI 在上传前完整核验私有快照，核对 read/write/administer 权限，向指定的回环 Host 上传同一份字节。只读配对不能修复，拿到归档也不能在另一 Host 建立安装事实或权限。仅同一版返回 `ready` 才报告成功；若结果未知，请用原操作号查结果。

要恢复为本地内容，使用 `device backup-restore --workspace-root 目标库绝对目录 --credential-file 写授权文件 --edition 独立保存的SHA256 --input 归档绝对路径 --operation-id 本次操作号`。仍适用相同的 Host 容量限制。来源声明保持未验证，归档不会恢复官方权限、聊天、记忆或凭证。

### 将本地文件导入为设备草稿

1. 用 `device preview-import --input 文件绝对路径` 离线识别，记下格式、类型、字节数和 SHA-256。
2. 用 `device import-target --origin URL --workspace ID --instance ID --components SHA256 --grant-file 写授权文件` 核对目标设备、本地库、设备代际和库修订。
3. 保持相同 Host 和授权参数，再运行 `device import-draft --library-key local --generation N --target-revision R --type 类型 --format 格式 --input 文件绝对路径 --size 字节数 --sha256 文件摘要 --operation-id 本次操作号 --confirm-device-import`。只有确认需要导入角色卡内嵌世界书时，才加 `--include-embedded-worldbooks`。

必须有该 Host 的写授权；只读邀请、仅聊天的配对授权不够。纯终端首启时可以通过 `STARRY_DEVICE_TICKET` 私下从对应 Host 的 `runtime/pairing-ticket` 配对，不展示凭据。单文件上限 64 MiB。只建本机草稿，不安装、同步或向官方发布。

如果应答丢了，先用 `device import-status` 按原 Host、原写授权、库、代际、修订、类型、格式、大小、SHA-256、操作号和导入选项查原操作，不带 `--input` 和 `--confirm-device-import`。不要换成新的修订或重新上传。换代或换授权后，不能把新请求当作原操作回执。

要选用固定版，先用导入所得草稿 ID 执行 `device source-graph --workspace-root 私有库绝对目录 --credential-file 写凭证绝对路径 --id 草稿ID`，再将返回的 `revision` 用于 `device freeze --workspace-root 私有库绝对目录 --credential-file 写凭证绝对路径 --id 草稿ID --expected-revision 图摘要 --operation-id 新操作号`。源草稿保留，可以继续编辑；若冻结前草稿已变化，先重新检查最新的图。

## Skill 与开发

- 助手可按需安装[社区](skills/starry-community/SKILL.md)、[角色](skills/starry-character/SKILL.md)、[世界书](skills/starry-worldbook/SKILL.md)或 [Skill 与合集](skills/starry-assets/SKILL.md)。发行页也提供独立的 Skills 压缩包。
- 导入、导出和图片操作见[文件操作](FILES.md)。Go 项目可使用 [`pkg/community`](pkg/community) SDK；Go 1.25 或更新版本可分别运行 `GOWORK=off go build ./cmd/starry-cli`、`GOWORK=off go build ./cmd/starry-mcp`。CLI 不导入 MCP SDK 或 gateway。

## 许可证

项目使用 [Apache 2.0](LICENSE)。随包分发的第三方组件遵循各自的许可证。
