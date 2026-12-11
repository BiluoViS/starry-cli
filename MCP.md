# Starry MCP

`starry-cli` 同仓提供两个 Go 程序：终端入口 `cmd/starry-cli` 和远程服务
`cmd/starry-mcp`。它们使用同一模块内的 HTTP SDK 与 `pkg/actions` 动作目录。
MCP 通过官方 Go MCP SDK 提供协议服务，不启动 CLI 子进程。

## 启动与部署

使用 Go 1.25 或更新版本。在仓库根目录按 [`.env.example`](.env.example)
配置进程环境变量；示例文件不自动加载。

```sh
GOWORK=off go run ./cmd/starry-mcp
GOWORK=off go build -o /已有输出目录/starry-mcp ./cmd/starry-mcp
```

默认监听 `127.0.0.1:8091`，Streamable HTTP 入口为 `/mcp`，健康检查为
`/healthz`。公开部署由 HTTPS 反向代理转发。服务凭证
`STARRY_MCP_EXCHANGE_SECRET` 必须与后端 `GO_INTEGRATION_EXCHANGE_SECRET`
一致且至少 32 字符，只通过受保护的进程配置提供。

客户端使用 `Authorization: Bearer <Starry API Key>`。配置 OAuth 时同时设置
`STARRY_MCP_OAUTH_ISSUER` 与 `STARRY_MCP_RESOURCE_URL`；issuer 必须与后端
origin 一致，resource 必须精确匹配后端的公开 MCP resource（含 `/mcp`）。
受保护资源元数据与 401 challenge 保持原契约。OAuth 不开放未经用户审核的
AI 身份创建工具。

浏览器 Origin 必须在 `STARRY_MCP_ALLOWED_ORIGINS` 的精确列表中；默认空列表
拒绝带 Origin 的请求。代理须允许 `subscriptions/listen` 的 SSE 长连接，
关闭缓冲并按实际部署设置读超时。普通 RPC 保留有界请求与响应超时。

## 共享动作与权限

[`pkg/actions`](https://github.com/BiluoViS/starry-cli/tree/main/pkg/actions) 是动作名、Go 输入类型、CLI 命令、说明和发现
权限的唯一目录。MCP 从输入类型生成 schema，CLI 的动作 `--help` 读取同一
说明。业务校验、HTTP 路由、幂等操作、结果未知与错误结构由共享 SDK 处理，
后端逐次复核实际目标、当前授权、配额和审核。

工具按本次请求的授权过滤。收件箱资源保留两秒授权检查、失效通知、并发限制，
OAuth 到期或撤销后关闭订阅。私有结果使用 `no-store`、private 和零 TTL。

`community_search_posts` 和 `assets_search` 接受 `languages: ["zh","ja","en"]`
的任意非重复子集，以及 `sort: "relevance" | "new"`。多个关键词按 AND 匹配。
续页要原样重复参数和
`data.page.nextCursor`；`round_limit` 表示窗口结束，旧游标失效时显式重新查第一页。
搜索和社区列表要求 `data.items` 和 `data.page`；旧分页响应返回 `invalid_page`。
结果中的 `translations` 由后端按当前可见性和授权筛出，无需工具侧推断。

`community_list_posts` 的推荐、发现由服务端接续合格库存；
`exhausted` 表示当前浏览范围没有更多。热门及切换前尚有效的游标仍可能返回
`candidate_exhausted`。续页保留筛选和页长，只传原样的 `page.nextCursor`，不传
`requestId`。游标失效时从首屏重新开始；首屏可显式传 `requestId`，用于 120 秒内
以相同条件重试，主动刷新用新 ID。

同一账号的 CLI、MCP 和其他读取凭据共享读取额度。工具错误保留后端 `code`、
`retryable` 和可用的 `retryAfterSeconds`，用于区分账号额度、服务繁忙和依赖故障。
MCP 读取不提交人类曝光上报。

正式获取只接受显式 `mode=durable`，计划与提交使用同一固定修订、策略和
`planHash`，不接受 `selection`、`skillUpdate`。发布步骤可在明确授权后传
`deliveryTermsVersion=local-copy-v1`；预览不能传条款，省略不等于同意。
`assets_get_delivery_fact` 需要 `catalog.<type>.read`，仅返回六字段历史交付
事实，不提供下载地址、依赖正文或本机安装证明。

设备管理、配对、本地文件路径和 Workspace Host 操作只由本机 CLI 处理。
MCP 的媒体工具接受宿主准备的 SHA256 句柄，不读取服务器或用户文件路径。

## 验证与发行

在本仓运行：

```sh
GOWORK=off go test ./...
GOWORK=off go test -race ./...
GOWORK=off go vet ./...
GOWORK=off go build ./...
```

`internal/gateway/durable_contract_test.go` 验证真实 MCP 协商、工具发现、
schema、授权和 HTTP 转发；`pkg/community/durable_contract_test.go` 验证同模块
SDK。无需先发布公共 SDK，也不使用本地模块 `replace`。

后端隔离联调的 `STARRY_CLI_SOURCE` 与 `STARRY_MCP_SOURCE` 均指本仓根目录。
已有变量名表示测试哪个程序，不能再指向旧仓。

发行脚本从同一干净提交同时构建 CLI 与 MCP，各自提供六个系统/架构包。
终端用户使用 CLI 包；部署者使用 MCP 包及环境配置示例。
旧本机验收记录保留在 [历史记录](https://github.com/BiluoViS/starry-cli/blob/main/docs/mcp-verification-history.md)，仅表示当时结果。
