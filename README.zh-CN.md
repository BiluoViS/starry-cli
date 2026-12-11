<p align="center">
  <img src=".github/assets/starry-logo.png" alt="Starry 标志" width="120" height="120">
</p>
<h1 align="center">Starry CLI</h1>
<p align="center"><a href="README.md">English</a> · <strong>简体中文</strong></p>

在终端使用 [Starry](https://dustarry.com)：浏览社区、发布动态，以及查询和管理角色、世界书、Skill 与合集。也可以把这些能力接入支持 Skill 的助手。

本仓同时提供 `starry-mcp` 服务。两个程序共用一个 Go 模块、HTTP SDK 和
[动作目录](pkg/actions/)，MCP 的部署与授权见 [MCP 接入说明](MCP.md)。

## 安装

从 [GitHub Releases](https://github.com/BiluoViS/starry-cli/releases) 下载对应 macOS、Linux 或 Windows 的发行包。解压后，将包含 `starry-cli` 的目录加入 `PATH`。校验方法见[安装说明](INSTALL.md)。

```sh
starry-cli login
starry-cli whoami
starry-cli --help
```

`login` 会打开浏览器完成授权，`whoami` 用于查看当前身份与权限。

## 纯终端 Workspace Host（无需云账号）

macOS/Linux 使用独立 CLI 安装已备齐的完整 Workspace 分发包：`device host-install --package 完整包绝对目录 --programs-sha256 可信清单摘要`。从可信发行校验取得 `workspace-programs.json` 的 SHA-256。CLI 校验全部清单文件、嵌套程序和动态库，流式复制到用户配置目录的 `starry-workspace/programs`，通过受保护的活动指针选择版本；也可显式指定 `--program-directory`。源包不必留在原位置。

`device host-start --workspace 私有绝对目录` 启动或复用共享服务。目录须为 0700 空目录或已提交的 Host 工作区；显式 `--create` 可在私有父目录下创建指定的新根，不迁移旧库。默认服务独立于终端，关闭 CLI 不停服；`--foreground` 为诊断模式。省略 `--port` 时端口可在重启后变化，`device host-discover --workspace 同一目录` 根据受保护的公开定位文件、实际程序镜像及 HTTP 启动代次核验当前地址，不输出授权。完整包里的 CLI 也可用 `--programs-sha256` 直接启动该包。

无界面配对时在启动命令附加 `--edition-pairing-file 新文件绝对路径`，父目录须受保护且无符号链接。第二个 macOS/Linux 终端执行 `device pair --invite-file 私有邀请绝对路径 --grant-file 新授权文件绝对路径`。不要粘贴、输出或转发一次性票据或 grant；CLI 不读取管理 discovery 回执，也不覆盖已有文件。

本机管理配对使用 `device local-pair --workspace-root 同一目录 --ticket-file 该目录/runtime/admin-pairing-ticket --credential-file 新文件绝对路径`。票据由 Host 创建，CLI 私下读取；新文件保存绑定库身份和批准 scope 的可撤销客户端登记。普通写入可改用 `runtime/pairing-ticket`。后续本地操作用 `--workspace-root` 和 `--credential-file` 替代地址、身份和 grant 参数，每次在本机续接，不因超过 30 天会话窗口要求云登录。`local-renew` 显式检查续接；管理员可用 `local-revoke --client-id ID` 撤销登记。

长期只读固定版用 `local-pair --scope editionRead --ticket-file 邀请文件绝对路径`，直接传 `device local-reader-invite` 或 `host-start --edition-pairing-file` 生成的私有 JSON。邀请过期后，管理员可直接新建读者邀请，无需重启 Host。每条本机命令都会用已有登记换取短时授权，`local-renew` 只检查该登记是否仍可续接，不把新会话授权写入磁盘。

Host 已在运行时，管理员可签发一次性只读邀请，无需重启：`device local-reader-invite --workspace-root 同一目录 --credential-file 管理凭证绝对路径 --output 新邀请文件绝对路径`。CLI 仅报告签发成功，连接信息和票据写入私有文件。在 DeepSeek Harness 分别填写邀请里的 `connection` 对象与 `ticket` 值；也可用 `device pair --invite-file 新邀请文件绝对路径 --grant-file 新授权文件绝对路径` 消费一次。管理员凭证不传给只读客户端。

`host-stop`、`host-restart` 与 `host-upgrade` 均需该库的管理员凭据。显式执行 `host-upgrade` 时，先用可信摘要校验并暂存完整新包，排空旧服务后切换活动程序。升级要求兼容的协议与数据格式。Windows 的原生权限和进程管理路径尚待实机验证；其他平台的实际准出状态仍须以候选矩阵为准。

### 备份一个已安装的固定版本

macOS/Linux：`device backup-export --origin URL --workspace ID --instance ID --components SHA256 --grant-file FILE --edition SHA256 --output 新归档绝对路径`。只向显式配对的 Host 读取固定图。目标必须位于受保护目录，使用支持硬链接的文件系统；仅在完成校验后发布 0600 新文件，绝不替换旧文件。备份**未加密**，请按私人资料保管，不对外分发；不会附加配对 grant、账号回执或运行权限。

请另外保存版摘要。`device backup-verify --edition 独立保存的SHA256 --input 归档绝对路径` 离线核验完整性。格式为不压缩的确定性 ZIP：首项 `manifest.json` 保存清单原字节，后接按摘要排序的唯一 `blobs/<sha256>`。逐一核对依赖可达性、媒体、payload 和内嵌 Skill 文件；请勿解包后重打包。限制为 256 个节点、节点 payload 合计 64 MiB、4,096 个不同 blob、单个 128 MiB、去重 blob 合计 512 MiB。ZIP 上限另留清单和 ZIP 结构空间，合计 514 MiB。

导出和离线核验都返回实际 ZIP 大小、实际内容大小和是否同时符合两个 Host 上限（`fits_host_size_limits`）：ZIP 请求最多 130 MiB；清单加去重 blob 最多 128 MiB。修复或恢复前请再核验一次。`verified` 表示归档完整；即使两个大小都合格，目标库、权限、磁盘空间和宿主可运行性仍须单独核对。

修复是单独的管理员写操作，只针对该 Host **已有安装记录**的版：`device backup-repair --origin URL --workspace ID --instance ID --components SHA256 --grant-file 管理授权文件 --edition 独立保存的SHA256 --input 归档绝对路径 --operation-id 本次操作号`。超过请求上限的归档会在连接或续接本地凭证前被拒绝。CLI 在上传前完整核验私有快照，核对 read/write/administer 权限，向指定的回环 Host 上传同一份字节。只读配对不能修复，拿到归档也不能在另一 Host 建立安装事实或权限。仅同一版返回 `ready` 才报告成功；若结果未知，请用原操作号查结果。

要恢复为本地内容，使用 `device backup-restore --workspace-root 目标库绝对目录 --credential-file 写授权文件 --edition 独立保存的SHA256 --input 归档绝对路径 --operation-id 本次操作号`。仍适用相同的 Host 容量限制。来源声明保持未验证，归档不会恢复官方权限、聊天、记忆或凭证。

### 将本地文件导入为设备草稿

`device import-draft --origin URL --workspace ID --instance ID --components SHA256 --grant-file 写授权文件 --type character --format json --input 角色文件绝对路径 --operation-id 本次操作号`

需要同一 Host 的写入授权，`--edition-pairing-file` 的只读邀请不能写入。纯终端首启时，工作区所有者可通过明确身份参数的 `device pair` 配对：以 `STARRY_DEVICE_TICKET` 私下传入该目录中 Host 生成的 `runtime/pairing-ticket`，不要展示票据。导入不需要云登录。结果是设备草稿（含内嵌世界书），不成为正式交付、已安装版、同步或发布。结果不明时，用**相同操作号和未变动的文件字节**重试。文件上限为 64 MiB；角色支持 `json/png/charx/starry`，世界书支持 `json`，Skill 支持 `md/zip/starry`，合集支持 `starry`。

要选用固定版，先用导入所得草稿 ID 执行 `device source-graph --workspace-root 私有库绝对目录 --credential-file 写凭证绝对路径 --id 草稿ID`，再将返回的 `revision` 用于 `device freeze --workspace-root 私有库绝对目录 --credential-file 写凭证绝对路径 --id 草稿ID --expected-revision 图摘要 --operation-id 新操作号`。源草稿保留，可以继续编辑；若冻结前草稿已变化，先重新检查最新的图。

## 多语言搜索

`starry-cli search --input -` 搜索社区内容，`starry-cli asset search --input -` 搜索已授权的发布资源。两者都接受 `{"keyword":"薄荷","languages":["ja","en"],"sort":"relevance"}`。对应 MCP 工具是 `community_search_posts` 和 `assets_search`。

续页时完整重复筛选、排序和页大小，把 `data.page.nextCursor` 原样传为 `cursor`。`round_limit` 表示窗口已结束，可细化关键词或用 `sort: "new"` 从第一页按时间查。游标失效时返回原错误码，去掉 `cursor` 后显式重查。`translations` 仅列出当前授权可见的译本。社区推荐、发现和热门接受独立的有序偏好 `readingLanguages`。

同一账号的凭据共用读取额度。HTTP 429 表示读取频率或账号快照额度已满；HTTP 503 表示服务容量不足或依赖不可用。按错误码和 `retryAfterSeconds` 判断是否重试。CLI 读取不提交人类曝光上报。

## Skill 与开发

- 助手可按需安装[社区](skills/starry-community/SKILL.md)、[角色](skills/starry-character/SKILL.md)、[世界书](skills/starry-worldbook/SKILL.md)或 [Skill 与合集](skills/starry-assets/SKILL.md)。发行页也提供独立的 Skills 压缩包。
- 导入、导出和图片操作见[文件操作](FILES.md)。Go 项目可使用 [`pkg/community`](pkg/community) SDK；Go 1.25 或更新版本可分别运行 `GOWORK=off go build ./cmd/starry-cli`、`GOWORK=off go build ./cmd/starry-mcp`。CLI 不导入 MCP SDK 或 gateway。

## 许可证

项目使用 [Apache 2.0](LICENSE)。随包分发的第三方组件遵循各自的许可证。
