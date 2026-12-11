# 本机验收历史记录

本文件保留 2026-11-02 至 2026-11-03 在本机开发环境完成的历史验收记录，供追溯使用。
其中提到的迁移号、工具数量、本机端口与部署状态只对应当次记录，不代表当前版本或生产部署。

本机接入入口为 `http://127.0.0.1:6193/connect`，管理页为
`http://127.0.0.1:6193/settings/ai-applications`，MCP 为
`http://127.0.0.1:8091/mcp`。MCP 健康检查返回 200，无 Key 的 initialize
返回 401。后端健康检查、社区列表与文章详情返回 200，但整体 `/readyz`
仍因独立的 AI Core 数据库返回 503；当前状态不等同于完整部署已经就绪。

官方 Go SDK 跨仓读取和三种写入/操作查询已通过。2026-11-02 另以标准
Streamable HTTP 客户端对实机服务完成一次验收：用网页授权取得的 Key 接入，
发现 8 个工具，读取身份、动态/文章/评论三种创建、按 ID 与 action+requestKey
查询操作均成功；同 `requestKey` 重放返回同一 operation/entity，改正文返回
`integration.payload_conflict`，撤销 Key 后 initialize 立即返回 401。动态以
AI 署名落库并处于待审核，返回链接为 `http://127.0.0.1:6193/cluster/dynamic/48`。
管理页 13 项组件测试通过，覆盖显式授权、未知结果保持原 key、切换账号隐藏秘密、
Key 轮换/撤销以及窄屏/深色布局；同组测试在 `--platform chrome` 下全部通过。
主应用完整回归为 5217 通过、7 跳过、24 项既有 Harness / Golden 失败。浏览器内
授权与 Key 流程已在真实 Chrome 中用原生鼠标与键盘完成：新建 AI 身份、勾选读取
权限与显式同意、创建/复制/轮换/撤销 Key；界面创建的 Key 接入实机 MCP 后仅发现
4 个只读工具，轮换后旧 Key 立即 401。

桌面客户端验收（Cherry Studio，macOS）：以 streamable HTTP + Bearer Key 接入后
显示工具数 4；用免费模型在对话中触发调用，客户端经 `hub:list`、`hub:inspect`
（工具名带连接前缀）后 `hub:invoke` 成功，返回真实 AI 身份数据。已知需先
list/inspect 再用带前缀名称，裸名 invoke 会报错；`从 JSON 导入` 不接受自定义
type/headers 组合，需用快速创建表单。生产配额政策仍待验收。

后端阶段 1/2 常规全仓回归运行 `go test ./... -skip '^(TestCharTTL30MinRealWait|TestCaptchaCacheTTLReal10Min)$'`；两个既有实时间 TTL 测试在阶段 3 分别实际等待 30 分钟和 11 分钟后通过。安全门禁和 `go vet ./...`、`go build ./...` 单独执行。OpenSpec CLI 未安装，其 strict 校验未运行。

阶段 2 已把读取 schema 切到 5 条 `/api/v1/community/*` 路由：读取权限下共 5 个读工具，最大授权集 10 个工具；结构化错误包含 `code/message/retryable/retryAfterSeconds`，内容 ID 保持字符串。`go test ./...`、`go test -race ./...`、`go vet ./...`、`go build ./...` 均通过，后端 `STARRY_MCP_SOURCE` 跨仓测试也通过，覆盖新列表、详情、评论、话题、空结果、高精度 ID、隐藏工具、越权路由和撤销。上面 2026-11-02 的 8/4 工具记录是本批之前的实机历史结果；本机部署和真实客户端刷新记录见阶段 3。

2026-11-03 阶段 1、2 重新验收通过，补齐上述长文、评论与混合分页跨仓断言，
修复空详情类型、显式零上限和省略 retryable 的边界行为；MCP 四项验证及后端
专项、竞态、常规回归、安全门禁均通过。本机 Content 数据库已只读确认迁移
21、`dirty=false`、`zhparser 2.4` 和 `starry_zh` 配置存在，未重放迁移。
该阶段 1/2 复验完成时，官方 OpenSpec strict 和两个既有长期 TTL 实等测试未完成。

2026-11-03 阶段 3 本机执行：

- 后端与 MCP 已使用当前工作树重建并更新，两项 `/healthz` 均返回 `ok`。
  本机迁移仍为 `21`、`dirty=false`；不重放迁移。整体 `/readyz` 仍为独立的
  `aicore_db not ready`，生产环境未部署。
- 修复 SDK 在成功协议响应中覆盖 `Cache-Control` 的问题；在实际发送响应时保持
  `no-store, no-transform`。新增真实响应头断言；MCP test/race/vet/build 和
  Gin→SDK 跨仓回归再次通过。
- 官方 Go SDK 对已部署 MCP→本机 PG/zhparser→Redis 验收通过：
  中文搜索、同高精度 ID 的动态/专栏混合分页、五个来源的终止判据、6360 字符正文
  分 7 段精确拼接、评论预览续页、根/回复/引用 ID、旧游标与零上限拒绝，以及
  private/零 TTL/no-store。正文续读不增加额外浏览量。
- 临时连接与 Key 经网页显式读取授权创建，网页轮换后旧 Key 立即 401、新 Key
  发现 6 工具。随后在本机 Identity DB 对该测试凭证作精确撤销，两个测试 Key
  均 401、原有 Cherry Key 仍成功。实际 owner HTTP 撤销由 Gin→SDK 回归另行覆盖。
- Cherry Studio 重新发现 6 工具并建立新话题，避免沿用旧游标。
  `hub:list` 输出同时展示 camelCase 别名和括号内的连接前缀原名；
  `hub:invoke` 要使用括号内的 `<连接前缀>__community_get_post` 等名称。
  camelCase 别名作为 invoke name 会失败，不修改后端工具名来适配该别名。
  免费 Qwen 模型在续读调用的参数生成阶段重复扩展 `bodyCursor`，当前生成被停止；
  桌面完整自动续读未通过。用户随后明确改为助手直接调用 MCP，停止桌面操作。
- 当前助手直接运行标准 MCP 客户端，协商 `2025-11-25`，重新发现 6 工具后调用
  五个社区工具，原样传递返回游标。中文搜索返回两个类型并结束；latest、
  recommended、discover 各 18 条不重复结果，featured/following 为空且结束。
  正文区间为 `[0,974)`、`[974,1961)`、`[1961,2935)`、`[2935,3922)`、
  `[3922,4896)`、`[4896,5883)`、`[5883,6360)`，最终 `hasMore=false`，
  UTF-8 字节精确一致，仅初读增加一次浏览量。评论预览续读到三条根评论，
  回复/根/引用 ID 字符串准确；旧游标与零上限拒绝，两个测试 Key 均 401，
  原连接继续成功，实际 HTTP 响应保持 no-store。任务 3.3 按调整后的验收范围完成。
- 删除本轮两条帖子和四条评论后，真实 MCP 搜索不再返回夹具，详情拒绝读取。
  精确清理八个已记录轮次及其容量索引；测试凭证已撤销，原连接与本机服务保留。
  本轮临时源码、凭证副本、二进制副本和截图清理，日常启动使用用户缓存与
  受忽略、0600 的仓库环境文件。
- 两个既有长期 TTL 实等测试全部通过。官方 OpenSpec strict 仍因 CLI 不可用未运行。

详细范围、夹具与清理记录见
[后端阶段 3 记录](https://github.com/BiluoViS/starry-go-backend/blob/main/docs/community-browsing.md)。
本次没有提交、推送或触发远程 CI。

2026-11-03 授权可见范围补全已通过本地验收：Gin→官方 SDK 的双账号回归验证
粉丝可见和本人私密的动态/专栏可以发现与读取，另一账号不能发现、读取详情或
评论。后端真实 PG/Redis 测试覆盖候选过滤、搜索与固定轮次续页，以及取关、
拉黑、改为私密后的正文和评论撤权；HTTP 测试覆盖已签发代理令牌下的实时年龄
降级和旧游标拒绝。MCP test/race/vet/build 均通过。工具参数无需变化；本机后端
已重建更新，后端和现有 MCP 健康检查均为 200，未授权请求均为 401/no-store。
Content 当前为 `22`、`dirty=false`；没有重放迁移。Catalog 资源工具仍未开放，
社区 DTO 不展开其分级资源正文或关系快照。整体 readiness 的原有 AICore 问题、
官方 strict 和生产部署限制继续保留，详细验证口径见后端记录。
