# 文字 Agent 流式回答恢复

适用于文字 SSE。实时语音 WebSocket、语音生成与工具 checkpoint 均未改动。

## 实现与生命周期

`POST /api/v1/agent/sessions/{session_id}/messages:stream` 保留原请求体。`client_message_id` 仍必须由客户端在首次请求前保存，同一账号、会话与编号只能对应原消息及唯一 run；内容或附件变化返回 409。

创建 run 与执行租约在同一 MySQL 事务内完成。只有唯一 run 的创建者启动后台执行，重复 POST 订阅原 run 的事件，GET 重连只读数据库，不调用模型或工具。HTTP 断开、写失败、离开 Android 页面只关闭订阅。任务最长执行 5 分钟，受独立 context 限制。

运行中输出同时更新 `agent_runs` 的回答快照。文字按约 100ms 或 1024 字节合并，相邻文字才允许合并；卡片、思考步骤、状态、追问、错误等保持顺序。客户端只会看到已经提交到 MySQL 的事件。正常结束、失败、取消与租约过期都把最终状态、快照和唯一 `message_end` 放在同一事务内保存。取消/完成通过 run 行锁竞争，先提交的终态生效，后续写入不能覆盖。

`POST /api/v1/agent/runs/{run_id}/cancel` 为幂等取消。它立即保存取消终态，后台执行器最多约 250ms 检查一次状态，并取消正在进行的模型请求。若首个 `message_start` 丢失，可向 `POST /api/v1/agent/sessions/{session_id}/messages:cancel` 发送原消息完整请求体；它用原编号取消，取消请求先创建 run 时不会启动执行。取消只能阻止后续工作，不能撤销已经提交的购物车/订单操作。

## 订阅协议

`GET /api/v1/agent/runs/{run_id}/events?after_seq=N`，使用现有 Bearer token，N 为最后连续成功处理的序号，首次为 0。查询、订阅、补发及取消均以当前账号匹配 run 所属账号；其他账号返回 404。

每个业务事件同时带 SSE `id` 和 JSON `seq`，每个 run 从 1 严格递增。示例：

```text
id: 12
event: text_delta
data: {"type":"text_delta","run_id":"run_x","seq":12,"delta":"文字"}
```

服务端在同一个可重复读事务中读取状态、快照、游标和最多 256 个后续事件，始终沿同一数据库日志顺序读取；历史读完后每 100ms 继续查询，不存在历史/实时切换窗口。终态全部补发后关闭连接。15 秒一次的 `: heartbeat` 是 SSE 注释，无 seq、无正文，也不表示任务成功。已收到终态的客户端不应再重连；仅有 EOF 或心跳不算完成。

`message_end` 包含 `run_status`、`generation` 和完整 `snapshot`。客户端必须以终态判断完成/失败/取消，不能把任意结束事件都标为成功。恢复完整快照时整体替换正文、卡片、追问和片段，不能追加。

## 迁移、清理与重启

新增可重复执行的 `backend/migrations/008_run_output.sql`；常规 API 启动的 `MySQLStore.Migrate` 自动应用，基础建库 SQL 也已包含新表。增量迁移仅增加两张表，不替换已有消息和执行结果：

- `agent_run_streams`：run 唯一租约、已提交最大 seq、重放下界、结束时间。
- `agent_run_output_events`：JSON 事件，主键 `(run_id, seq)` 同时提供唯一约束与顺序读取索引。

运行中事件不清理；结束满 7 天后清理事件，保留 run 快照和游标。清理事务同时推进 `replay_floor`，旧游标得到显式 `snapshot` 事件（`code=replay_compacted`、`seq=last_seq`），整体替换后可跳转游标。检测到日志序号缺口也采用快照恢复，不静默跳过内容。历史已结束且没有事件日志的 run 也返回快照；其 seq 可以为 0。

新进程不会继续工具中间步骤，也不会接管或重新执行原 run。启动及每分钟维护会将租约已过期的 running run 终结为 failed，原因 `execution_expired`，保存已提交的部分回答并追加终态。订阅时也会即时处理过期状态。新 run 的崩溃遗留状态最长等待剩余 5 分钟租约；无人订阅时再加最多一个维护周期。升级前的遗留 running run 没有可恢复事件，迁移为立即过期的租约后明确失败。

本次迁移只在自动创建、自动删除的隔离测试库中执行；没有对现有业务库执行升级或重启部署。发布时需一并更新 API 和 Android 客户端。

## Android 与终端

实际文字消费端为 `android-native` 和 `scripts/chat-user.mjs`；`frontend/src` 未发现文字 SSE 消费代码。

Android 将原 `client_message_id`、run、连续 seq 和成功应用的事件日志一起写入账号隔离的本地 outbox。恢复时先移除原草稿，重建保存的回答，再订阅原 run。正文/卡片按 seq 去重，缺口触发补取；每个连接拥有独立 generation，旧回调无法更新新连接或新消息。断网最多自动重连 8 次，退避从 500ms 增至上限 10 秒；超出上限保留原编号供“恢复原消息”或 `/retry` 使用。Activity/进程重建后可用 `/retry` 重建已保存回答，未增加 Android 后台保活服务。

主动取消先保存取消意图、停止订阅与重连，再独立调用取消接口；确认取消后清理 outbox，未确认时保留取消意图，后续恢复只确认取消，不恢复生成。整个设备离线时无法即时向服务端送达取消，任务最多继续到取消请求到达或执行超时。离开页面仅保存草稿和关闭连接，不视为主动取消。

终端使用相同游标规则与持久化 outbox，自动重订阅原 run；接收快照时明确显示为整体替换。仍兼容没有 seq 的历史服务响应，但旧服务不具备新的恢复保证。优惠券卡片渲染中原有未绑定 listener 的编译错误已通过显式参数传递修复。

## 验证

真实 MySQL 测试仅在设置 `SHOPAGENT_RAG_TEST_DSN` 后运行，现有 `ragtest.Open` 会创建并自动删除 `rag_phase1_test_*` 隔离库。测试 DSN 的库名必须以 `rag_phase1_test` 开头，禁止指向业务库。示例命令：

```bash
source scripts/local-env.sh
cd backend
go test ./...
# 单独设置隔离测试 DSN 后：
go test ./src/httpapi -run 'TestRunOutput|TestDetachedRuntime|TestCancelBeforeStart|TestTextRuntimePanic|TestMessageIdentity|TestGenerationRuntimeHTTPMySQL' -count=1
```

覆盖文字与卡片断线补发、历史转实时、落后游标去重、断线期间完成、并发同编号只执行一次（实际加购一次）、取消中止上游模型请求、取消先于首响应、账号隔离、生成故障与 panic、重启租约过期、清理后快照恢复、终态写入失败事务回滚。

```bash
bash scripts/test-agent-recovery-android.sh
node --test scripts/chat-user.test.mjs scripts/chat-user-retry.test.mjs scripts/run-output-cursor.test.mjs scripts/run-output-stream.test.mjs
```

Android 测试编译实际 `AgentStreamController` 与 `RunEventCursor`，以可控 main loop、网络和存储边界验证旧回调隔离、缺口补齐、重复补发、游标提交失败、Activity 重建、快照替换、失败/取消终态、取消后不重连和重试上限。测试脚本使用固定版本 ECJ/JSON jar，首次运行下载到 `.local/cache/recovery-tests`，也可用 `SHOP_RECOVERY_ECJ`/`SHOP_RECOVERY_JSON` 指定已有文件。本次还使用官方 Android 35 编译平台及项目原版本依赖完成全部原生 Java 源码编译（BuildConfig/R 使用等价生成常量）；未打 APK，也未进行真机断网测试。

2026-11-03 本地验证结果：后端 `go test ./...` 与 `go vet ./src/httpapi ./src/store` 通过；以上全部关键 MySQL 集成测试在真实 MySQL 8.4.13 上开启 `-race` 通过；Android 控制器 4 组场景与全部 Java 源码编译通过；终端 13 项测试通过；`git diff --check` 通过。验证没有调用付费模型或在业务库加购/下单。

不支持崩溃后的工具 checkpoint 续跑、未提交的内存片段恢复、数据库本身丢失/不可用时的可靠重放、离线时即时取消，以及已经提交的工具副作用回滚。已成功推送的片段均已入库，崩溃未提交的尾部从未推送给客户端。
