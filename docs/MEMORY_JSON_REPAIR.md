# 会话记忆 JSON 纠正与验收（2026-11-05）

修复范围仅为记忆选择输出的解析、一次格式纠正、结果校验和失败回退。未调整 24 小时时间窗口、最近 5 轮限制、检索方式或业务动作。工作区原有的来源标注、完整用户原文、历史 assistant 不可信标记及工具证据注入逻辑保持原样。

## 行为

- 合法且来源有效的 JSON 保持一次记忆模型调用，不触发纠正。
- 解析失败时，以原始模型输出作为待修复数据，最多进行一次格式纠正调用。系统提示只允许修复 JSON 语法，禁止改写事实、增加信息、改变记录/商品 ID 或重新选择历史。
- 纠正结果必须整体重新解析；`null`、非法 JSON、未知记录 ID、未知商品 ID、相关记忆却没有记录 ID 都不能进入回答上下文。没有使用全局替换引号、删除引号或正则提取字段来补救非法 JSON。
- 缺少有效来源不再默认为最近一轮。模型调用失败、纠正失败或校验失败时保留候选用于现有来源机制，但不设置相关记忆、不注入选择摘要或最近一轮。
- `memory_summary` 继续不作为用户约束或工具事实。回答上下文来自选中记录的原始 user、单独标记的 assistant 及工具证据。

## 接口兼容性

运行配置已核对：供应商 qwen，端点 `https://dashscope.aliyuncs.com/compatible-mode/v1`，记忆角色 `qwen3.5-flash`，`enable_thinking=false`。

[百炼官方结构化输出文档](https://help.aliyun.com/en/model-studio/qwen-structured-output)明确列出 Qwen3.5-Flash 非思考模式支持 Chat Completions 的 JSON Object，并要求提示包含 JSON。该模型未列入严格 JSON Schema 支持范围，因此不添加 `json_schema` 或 `strict`。

仅纠正调用、且上述端点/精确模型/非思考模式同时匹配时设置 `response_format={"type":"json_object"}`。正常记忆选择调用不变。其他端点、其他模型、思考模式不发送新参数；模型 JSON 纠正仍有一次机会，失败则安全回退。没有按“兼容 OpenAI”字样推断所有端点支持结构化输出。

命令行直接访问云端的独立探测曾发生传输超时，未将其作为成功证据。服务内最终复测已实际触发一次结构化纠正，并成功完成解析、候选 ID 校验和回答原文注入，确认为当前服务可用；证据见 `validation/memory-json-repair/structured-output-probe.json`。

## 时间、取消、预算与 trace

记忆选择和纠正共用一次 `budgetContext` 的模型、配置与策略快照。共用期限取父 context、现有 HTTP/模型超时、`max_call_ms` 和运行租约剩余期限中的最早者，纠正不重新获得完整超时。

调用前后使用现有执行 guard 检查运行是否已停止；HTTP 请求继续沿用现有 context 取消。纠正走原 `LLMClient.Complete`、请求预算检查与 `model.budget` trace，包括最终序列化的 `response_format` 参数；没有旁路 HTTP 客户端、重置运行租约或另建预算。当前运行预算策略仍为 observe，未改变为 enforce；回归另验证 enforce 模式下纠正被预算拦截。

新增 trace：`memory.selection_invalid_json`、`memory.retrieval.json_repair`、`memory.selection_validated`、`memory.selection_fallback`（以 stage/event_type 组合记录）。解析失败、纠正失败、校验拒绝、候选数量、是否纠正及选中来源均可核对；失败状态在取消后仍使用已有 trace 清理 context 写入。

## 回归

新增 `backend/src/agent/memory_repair_test.go`：

- 本次中英文引号混用样例触发一次纠正并选中原始记录。
- 合法 JSON 不触发纠正。
- 再次非法、未知记录/商品、缺失来源、null、已取消、纠正中取消、剩余租约超时、已过期和预算拒绝不注入记忆，且没有第三次纠正。
- 捕获实际发出的模型请求，校验纠正沿用原期限、预算记录包含最终请求内容。
- 端点、模型、思考模式兼容矩阵：仅精确确认组合的纠正请求含新参数，正常请求均不含。
- 完整 `Runtime.Stream` 回归抓取回答模型实际 HTTP 请求，确认完整原文尾部约束、source_message_id、source_run_id、user/assistant 来源边界和历史工具证据进入回答；无关最近一轮及选择器生成摘要不进入回答。

最终完整后端回归：1278 个测试项（含子测试）通过，184 个需额外环境/显式开关的测试项跳过，0 失败；9 个有测试包通过。记忆修复专项 race：24 个测试项（含子测试）通过。命令、逐项日志与统计位于 [验收目录](validation/memory-json-repair/test-summary.json)。本轮未执行所有需隔离 MySQL 测试库等前置条件的集成项，真实服务会话另外验证实际数据库持久化与回答链路。

复现命令：

```bash
source scripts/local-env.sh
# 回归测试不使用业务数据库或付费模型
unset MYSQL_DSN DASHSCOPE_API_KEY OPENAI_API_KEY SHOPAGENT_RAG_TEST_DSN SHOPAGENT_RAG_LIVE
go -C backend test -count=1 -timeout=240s ./...
go -C backend test -race -count=1 ./src/agent -run TestMemoryJSONRepair
# 以下单独显式执行；使用服务中已配置模型，会产生调用费用
.local/tools/node/bin/node scripts/test-memory-json-repair-live.mjs
```

真实验收脚本只创建独立合成账号和会话，发送首条“清单代号松果4729，帐篷预算1370元”、四轮无关问答和最后的首条回忆请求，保存每轮 SSE/trace 并断言候选数、来源记录、回答模型输入及答案。不修改 Prompt、模型配置、商品、订单或记忆窗口。测试会话保留供复查，令牌不写入报告，结束后退出登录。

首次纯提示词纠正版本真实触发原始非法引号，纠正仍非法，安全回退。其证据保留在 `validation/memory-json-repair/live-before-structured-output/`；不计作通过。最终版本两次独立真实验收均通过：

| 场景 | 会话 | 最后 run_id | 结果 |
| --- | --- | --- | --- |
| 合法 JSON，0 次纠正 | `sess_1793872701487053000` | `run_1793872727365778000` | 正确回答松果4729、1370元 |
| 非法引号，1 次结构化纠正 | `sess_1793872767506632000` | `run_1793872793663368000` | 正确回答松果4729、1370元 |

两次最后追问的候选数均为 5，选中首条记录，回答模型的 `react.step.1` messages 中实际包含该记录原始用户内容与 source_run_id。第二次出现 `selection_invalid_json`，`json_repair` 状态 ok 且 `structured_output=true`，随后 `selection_validated.json_repaired=true`，仅出现一次纠正。完整报告、每轮 SSE/trace 与简明 trace 在 `validation/memory-json-repair/live/` 和 `live-repeat/`。

## 运行版本与限制

已按项目原有 `scripts/dev.sh` 停止旧版本、安装已测试二进制并启动服务，保留旧二进制于 `.local/run/memory-json-repair/shopagent-api-before`。当前进程、启动时间、运行文件与构建产物 SHA-256、相关源码摘要记录在 [运行版本证据](validation/memory-json-repair/runtime-version.json)。

格式纠正仍是模型行为，候选校验不能证明模型对相关性的语义判断始终正确；摘要始终不作事实依据。未知接口或不支持模式的纯提示词纠正可能失败，失败后宁可不注入历史。超出 24 小时/最近 5 轮的记录不在本次召回范围内；没有新增长期记忆或向量检索。有效来源 ID 缺失的旧选择器响应现在被拒绝，避免默认选中无关最近一轮。
