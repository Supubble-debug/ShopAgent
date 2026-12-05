# Memory & context 第一阶段（2026-11-03）

已完成只读历史审计、统一文本生成请求预算及追踪。默认仅观测。未修改运行中的配置、业务数据库或部署；保留工作区原有改动。未增加摘要调用、摘要读取、向量记忆、上下文压缩或超限自动重试。

## 实现及入口盘点

所有生产文本生成都通过 `agent.LLMClient.Complete/Stream`，最终发送前共用 `prepareModelRequest` 和 `src/modelbudget`。运行时调用携带角色和配置来源，不以模型名称推断窗口。当前请求只有文本 `ChatMessage`，工具 schema/自定义协议已拼入 system，工具结果已拼入 user observation，因此计入最终 messages；以后若扩展消息结构，必须增加相应模板/多模态计数适配，不能将图片/视频当作当前纯文本估算。

下表的模型来自本地 Nacos 只读快照，而非源码默认值。完整来源记录见 `validation/memory-context-phase1/config-inventory.json`。实际端点为 `https://dashscope.aliyuncs.com/compatible-mode/v1/chat/completions`，`enable_thinking=false`。

| 角色 | 调用位置 | 当前模型 | 方法 |
| --- | --- | --- | --- |
| planner_route | runtime.go 一级路由 | qwen3.8-flash | Complete |
| planner_guide_intent | runtime.go 导购意图 | qwen3.8-flash | Complete |
| planner_non_guide_intent | runtime.go 非导购意图 | qwen3.8-flash | Complete |
| need_summary | runtime.go 需求理解 | qwen3.5-flash | Complete |
| memory_retrieval | memory.go 历史筛选 | qwen3.5-flash | Complete |
| memory_summary | memory.go 已有会话摘要更新 | qwen3.5-flash | Complete |
| followups | runtime.go 追问 | qwen3.5-flash | Complete |
| product_filter | tools.go 可选商品相关性过滤 | qwen3.5-flash | Complete（现有默认开关关闭） |
| guide_suggestions | guide_suggestions.go 浮窗建议 | qwen3.5-flash | Complete |
| react_guide | react.go 导购循环/最终流式 | qwen3.7-plus | Stream |
| react_non_guide | react.go 非导购循环/最终流式 | qwen3.7-plus | Stream |
| react_tool_intent | react.go 固定动作模型兜底 | qwen3.7-plus | Stream |

ReAct 决策和保留的 `streamReactFinal` 入口均经过共享组件。每次调用都对当时的完整 messages 重新计数，包含新增 observation；不复用上一轮预算。`react_tool_intent` 沿用 `isToolIntent` 的 cart_add/cart_update_quantity/cart_remove/checkout_confirm 定义，`cart_service` 属于 react_non_guide。专用 rerank、文本/图片 embedding 不生成对话文本，不套用生成预算；本阶段没有改动它们。

## 审计复跑

```bash
cd /Applications/Supubble/ShopAgent
scripts/audit-memory-history.sh \
  -eval-root outputs \
  -config-url 'http://127.0.0.1:8848/nacos/v1/cs/configs?dataId=xzxg-shop-app-config.json&group=XZXG_SHOP' \
  -as-of '2026-11-03T11:34:02.792963Z' \
  -out /tmp/shopagent-history-audit.json
```

脚本加载项目已有 `scripts/local-env.sh`（包括 MYSQL_DSN），仅编译并执行 `cmd/history-audit`。CLI 不使用会迁移/初始化的 `store.OpenMySQL`，只在 `REPEATABLE READ + READ ONLY` 事务内 SELECT，结束 rollback；不登录业务 API、不调用模型、不更新配置。需要数据库连接权限；使用只读数据库账号也可。错误不打印 DSN、密钥或记录正文。

- `-config-url` 只读 GET Nacos `{"configs":[{"config_key":...,"config_value":...}]}`；失败直接报错，不悄悄采用默认值。可替换为 `-config-json` 同格式快照文件；两者互斥。不提供时明确标注源码默认配置，不能当作运行配置核实。
- 输出配置来源、选定 memory 配置哈希、阈值 400/1200、窗口 24h/5 轮、文本处理方式、分位数方法、数据集指纹、来源证据路径及证据内容哈希。配置 `window_turns>20` 时与 Store 一样实际回退 5。
- 基础条件与实际读取共享 `store.ConversationHistoryEligibilitySQL`。`base_eligible` 是所有符合 completed、非空正文、同账号消息及未删除会话 JOIN 条件的记录；不是一次模型读取量。`window_snapshot` 是固定 as-of 的各账号/会话最近 24h/5 轮候选并集，不代表每条记录历史时刻都曾被读取。
- 实际文本口径共用 `memorytext.Truncate`：`strings.TrimSpace`，Unicode rune 长度，分别保留 max/3 和 max，超长追加 `...`。长度统计排除追加标记；商品信息继续独立追加，历史筛选、排序均保持原样。
- P50/P90/P95 使用 nearest-rank `ceil(p*N)`；空组 `samples=0`，长度字段 0 是空集占位，不能解释为真实长度观测。
- 默认仅输出聚合指标和超长字段前/后各 120 字符及最多 240 字符的丢弃尾部，保留字段不会完整导出。按已有 trace secret 前缀规则先脱敏再切片，防止片段边界泄漏 secret。数据集指纹覆盖原始正文与标识，报告不输出原始全量对话/账号名。
- 评测分类仅接受 `run_*/attempts/*/result.json` 的精确 run_id，加同一次评测的 summary 中 metric_method/attempt_count 作为证据。设置历史轮若没有自己的可核验 receipt，仍属 unknown。不得根据账号名、问题语气或目录中的任意 trace 推断来源。
- 人工来源可以用 `-provenance manifest.json` 显式提供本地来源证明。manifest 结构为 `[{"run_id":"run_x","origin":"human","path":"path/to/proof.json"}]`；proof 需要 `{"run_id":"run_x","origin":"human","reason":"可核验的人工来源说明"}`。这属于显式来源声明，报告保留路径和内容哈希；与已知评测证据冲突时拒绝。当前未提供此类证明，所以人工可核验数为 0。
- `-fixture ... -sample-type synthetic` 才能使用离线 `[]Record` JSON（RunID/AccountID/SessionID/Query/Answer/CreatedAt），强制标记合成数据；不能混作真实数据库分布。

本次固定 as-of 连跑两次，除 generated_at 外 JSON 完全一致；见 `validation/memory-context-phase1/audit-repeat.json`。配置或数据库变化会改变指纹，as-of 不会恢复被编辑/删除的历史数据库快照。未来要逐字复现旧数据库版本，需保留受控的只读快照，而非向默认报告导出全量对话。

## 真实长度报告

| 范围 | 样本量 | 问题超 400 | 问题 P50/P90/P95/max | 回答超 1200 | 回答 P50/P90/P95/max |
| --- | ---: | ---: | --- | ---: | --- |
| 基础合格记录 | 326 | 0（0%） | 33 / 57 / 60 / 74 | 1（0.3067%） | 178 / 312 / 396 / 1211 |
| 可核验评测来源 | 178 | 0 | 37 / 54 / 58 / 60 | 0 | 183 / 256 / 312 / 386 |
| 可核验人工来源 | 0 | 无样本 | 无样本 | 无样本 | 无样本 |
| 未知来源 | 148 | 0 | 19 / 58 / 74 / 74 | 1（0.6757%） | 165 / 424 / 556 / 1211 |
| 24h/5轮快照并集 | 25 | 0 | 9 / 29 / 34 / 58 | 1（4%） | 178 / 538 / 556 / 1211 |

完整机器报告在 `validation/memory-context-phase1/history-audit.json`，其中有每条已分类记录的 receipt 路径/哈希。未知组包含尚无法可靠归因的聊天及可能的评测准备轮，不能等同于人工分布。

唯一超长真实记录 `run_1793700929434261000` 保留 1200 字符、丢弃 11 字符“或有特定的品牌偏好吗？”。只读核对完整原文后，五款商品描述、选购结论均在保留段；尾部结束助手对品牌偏好的追问，没有新给定预算、排除条件、商品标识、顺序或执行状态。下一轮 `run_1793700976547064000` 明确指定 ThinkPad 商品及 9 件，完成回复也报告同名商品和数量。本样本未发现尾部独有硬约束或后续回复失败，但没有做付费反事实生成，不能证明所有后续任务均不受影响。品牌偏好追问被缩短的其他影响仍待验证。

脚本不会自动推断语义，输出 `pending_verification`。本次人工复核独立保存在 `validation/memory-context-phase1/real-tail-review.json`，通过 run_id + exact candidate hash 关联。合成测试中的尾部预算、否定、结论、商品顺序及未完成动作均明确标为 synthetic，不是已发现的真实坏例。

## 预算策略与能力证据

`ai.budget.policy` 是配置中心的 JSON 字符串；程序直接使用 `ModelConfig.BudgetPolicy` 时也支持同一结构。运行时优先配置中心值，其次 ModelConfig，其次源码默认。新默认为 observe、预留 4096、安全余量 1024、空能力表、不主动请求 streaming usage。角色不存在时使用 default；角色存在时完整覆盖预留/安全余量。正的输出预留及非负安全余量才有效。

可直接审阅的示例在 `docs/model-budget-policy.dashscope.observe.json`，只作为本地文件交付，没有发布到 Nacos。它只列当前确切端点、三种模型、`thinking=false`，并给每个角色独立输出预留。能力的窗口、独立输入及输出上限分别要求 tokens 与 source，另需 verified_at 和已确认的输出参数及来源。`input.tokens=0` 仅表示有来源确认“不存在独立输入限制”；缺少来源表示未知，绝不能用 0 表示已验证无限制。

2026-11-03 核对的供应商公开资料如下，数值是文档证据，未通过真实服务调用或当前账号控制台核验：

| 模型 | 文档窗口 | 非 thinking 独立输入 | 最大输出 | 来源 |
| --- | ---: | ---: | ---: | --- |
| qwen3.5-flash | 1,000,000 | 991,808 | 65,536 | [模型详情](https://help.aliyun.com/en/model-studio/qwen3-5-flash) |
| qwen3.7-plus | 1,000,000 | 991,808 | 131,072 | [模型详情](https://help.aliyun.com/en/model-studio/qwen3-7-plus) |
| qwen3.8-flash | 1,000,000 | 991,808 | 131,072 | [模型详情](https://help.aliyun.com/en/model-studio/qwen3-8-flash) |

[供应商兼容接口文档](https://help.aliyun.com/en/model-studio/compatibility-of-openai-with-dashscope) 确认旧 dashscope 端点仍可用、`max_tokens` 参数及 `stream_options.include_usage`。示例 source 同时保留文档 URL；后续别名、区域、代理或账号约束变化时必须重新核验，不能迁移同名模型的能力。

计算公式：`available_input = max(0, min(window - output_reserve, independent_input_if_any) - safety_margin)`。输出预留超过已配置输出上限也算 over_budget。

- `observe` 不添加输出上限参数、不删改 messages，不阻止超标调用。默认空能力表意味着 `unvalidated / capability_unknown`，available_input/utilization 为 null，不会记预算通过。有证据策略时标记 `within_budget_estimate` 或 `over_budget`；“估计内”不代表服务端精确认证。
- 显式设置 `mode=enforce` 后，只有能力完整、精确匹配且估计输入符合预算才发请求，同时添加能力声明对应的 `max_tokens` 或 `max_completion_tokens`，值等于本次角色的输出预留。当前 DashScope 示例使用已核对的 max_tokens。未知/证据缺失/配置无效/超标都不发送；返回安全的 `model_budget_unvalidated` 或 `model_budget_over_budget`，沿用已有生成失败/兜底处理。不会删掉问题、规则、执行状态，也不会重跑写工具或新增模型重试。
- `request_stream_usage=true` 仅在精确匹配且有 `stream_usage_source` 的完整能力记录下加入 `stream_options.include_usage=true`，可与 observe 共用。默认 false；读取 usage 帧不向正文 SSE 输出任何新内容，也不改变完成判断。
- 当前没有为实际闭源别名和端点安装并验证过的 tokenizer/chat template。默认估计 `serialized_UTF8_bytes + ceil(bytes/4) + 32*message_count + 64`，包含 JSON 封装、角色、转义及最终输出参数等完整 payload（保守地把非输入字段也计入）。25% 与 framing 是额外工程余量，并非供应商保证；另加策略 safety_margin。不能把该估计称为真实 token 数或已校准上界。
- `ModelConfig.TokenCounter(endpoint, model, thinking)` 可注册已核验的完整输入适配器，必须提供 method/version/source 并包含 chat template/工具封装。内容 tokenizer 单独返回值不能标成完整精确计数。无适配器或适配器计数失败时回退保守估算，失败原因记录在 count.fallback_reason。不在 JSON 配置中凭字符串宣称已安装某 tokenizer。

## Trace 与验证

每个模型调用新增 `stage=model.budget / event_type=llm_budget`，独立于现有 llm_call，不让现有调用次数统计翻倍。可通过 run_id、prompt_hash、model、stream 和事件时序与既有 llm_call 关联，每个预算事件另有唯一 call_id/request_hash；相同 prompts 的重试也有各自 call_id。包含请求实际 model、服务端返回的 response_model（若有）、角色、模型/端点/策略来源、策略哈希、端点哈希、thinking、prompt_chars、最终 request_bytes、计数方法/版本/来源/估算标记/余量、输出预留、安全余量、窗口与输入输出能力及来源、可用预算、使用率、是否发起 HTTP 调用。

usage.prompt_tokens/completion_tokens/total_tokens 均用可空字段保留服务端实际值；没有 usage 时 `usage=null, usage_status=unavailable`，不填 0。已有 prompt_tokens 时记录 estimate - actual 及相对误差，真实 0 与缺失可区分。预算事件不含正文/响应内容/API key/原始端点，来源字符串经过已有 trace 脱敏。无 AgentRun 的浮窗建议/单独分类记录结构化 `model budget trace` 日志，不伪造业务 run 写入数据库。已有 llm_call 的 prompt_chars 和正文脱敏机制继续保留。

复跑全部后端离线测试：

```bash
cd /Applications/Supubble/ShopAgent
scripts/test-memory-context-phase1.sh > /tmp/shopagent-phase1-tests.jsonl
```

测试显式取消 SHOPAGENT_RAG_TEST_DSN、SHOPAGENT_RAG_LIVE 等开关；只启动本地 httptest HTTP/SSE 模拟服务，不调用付费模型、不改业务数据库。逐项结果及跳过原因见 `validation/memory-context-phase1/go-test.jsonl` 和 `test-summary.json`。

覆盖中文、英文、编码、长 JSON/系统提示词、边界及独立输入限制、证据缺失/模型端点和 thinking 变化、角色预留、usage 缺失/部分/实际 0/异常元数据与协议隔离、Complete/Stream 最终 payload 一致性、并发策略隔离及同名别名下的配置来源区分、ReAct observation 增长、写操作结果重放、写成功后下一调用被预算阻止。另以 Runtime.Stream + 内存 Store 验证正文正常完成、仅 finish_reason 完成、提前 EOF、未闭合 final 和空输出的 message_end / generation_status，超标的 observe 不改变这些状态。既有记忆商品顺序、知识证据预算、写参数验证与幂等 mock 测试继续回归。

MySQL 事务/并发集成测试依赖显式隔离测试库，本次按“不修改数据库”要求跳过；不把内存 spy 的一次写入断言扩大为数据库事务保证。真实供应商 usage、tokenizer 误差分布及线上效果本次均未测试。

## 第二阶段需要的证据

1. 获取可核验的人工来源标识，补足真实长问题/回答及尾部约束与后续失败的源消息/工具 trace，避免只靠评测或一个未知来源样本决策。
2. 核对实际账号、地区、端点/代理对这些别名的有效窗口、独立输入及输出参数限制；其它模型（含源码默认的 deepseek-v4-flash）、thinking 开启、其它端点及多模态输入仍无本项目可用的确认配置。
3. 经授权运行一段观测期，取得服务端 usage，按模型/角色校准 tokenizer 或估算误差、安全余量和真实超限率；本次本地模拟 usage 不是服务端测量证据。
4. 再决定旧 observation/候选字段确定性筛选的触发阈值。超限恢复需明确供应商错误类型、有限重试与部分流式输出边界，并在隔离数据库验证“写成功后仅重试生成”不会重复业务写入。

现有知识证据去重/字符额度、写工具幂等/结果重放继续复用；本阶段未引入另一套业务状态压缩或执行机制。
