# Starry CLI 与 MCP

仓库名和 Go 模块路径保持 `starry-cli`。`cmd/starry-cli` 与 `cmd/starry-mcp`
是两个独立程序入口，使用同一模块内的 HTTP SDK。
`pkg/actions` 集中维护 HTTP 动作名称、输入类型、CLI 命令、说明和发现权限；
`pkg/community`、`pkg/assets`、`pkg/catalog` 与 `pkg/transport` 维护业务验证、
请求与返回值，均不依赖 MCP 协议。CLI 不导入 `internal/gateway` 或 MCP SDK。
MCP 的协议、逐请求认证、授权工具过滤和订阅仅在 `internal/gateway`。
两个入口只调用后端 HTTP API；不得导入后端包或访问数据库。
本机设备、文件和 Host 操作只留在 CLI，不对远端 MCP 暴露。
`pkg/workspacehost` 维护 CLI 与本机 Host 的 HTTP 契约，
`internal/editionbackup` 负责固定版本备份格式和离线校验。
CLI 不读取或要求 MCP exchange secret。MCP 不记录 API Key、服务密钥或代理 JWT。
后端仍是目标对象、实时授权、配额、审核和持久操作语义的权威。
构建使用 `GOWORK=off`，不添加同级模块 `replace`，不再依赖旧独立 MCP 仓库。
API Key 仅从环境变量或权限为 0600 的配置文件读取，不通过命令参数传递，不记录凭证。
运行 `go test ./...`、`go test -race ./...`、`go vet ./...`、`go build ./...`。
Go 文件使用 gofmt。二进制和临时产物放临时目录。不提交、不推送、不启用远程 CI。
