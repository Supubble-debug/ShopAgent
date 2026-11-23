# Memory & context 第二阶段

交付日期：2026-11-04。实现确定性模型视图缩减和明确输入超限后的有限恢复。保留原工作区未提交修改；没有修改业务库、运行中的 Nacos、Obsidian 或部署，没有调用付费模型。新增开关默认关闭，预算仍默认 observe，实际账号能力和 usage 校准仍是启用前待办。

## 调用边界与默认行为

`LLMClient.Complete/Stream` 共用 `agent.modelCall`。它在单次逻辑调用开始时冻结模型、端点、密钥、thinking、temperature、HTTP client、tokenizer 适配器、预算策略和上下文策略。每次发送前对完整 JSON 请求重新序列化、计数；重试不会重新读取动态配置，也不会重启 Runtime、ReAct 或工具。

预算仍由第一阶段 `modelbudget` 计算，窗口、独立输入上限、输出预留、安全余量和 tokenizer/保守估算规则继续复用。新 `ai.context.policy` 与 `ai.budget.policy` 分开：

- 纯观测：budget.mode=observe 且 reduce_enabled/recover_enabled 均为 false。请求内容、输出参数和正文 SSE 协议保持原有行为。
- reduce_enabled=true：能力可核验时，达到阈值或已经超过输入预算，才构造更小的模型视图。实际缩减属于显式行为变更，即使 budget.mode 仍是 observe，也不再是纯观测。
- recover_enabled=true：只有明确的供应商输入上下文超限、尚无内容交付、能力已核验且能实际缩减时，才允许恢复。它不把普通模型故障或本地预算拒绝当成供应商超限。
- budget.mode=enforce 的未知能力拒绝继续生效，不能被缩减或恢复绕过。observe 下未知能力也不会计算使用率、触发缩减或恢复，仍记录 unvalidated。

本地 Nacos 只读 GET 结果见 `validation/memory-context-phase2/runtime-config-status.json`：没有发布这两个策略键，沿用 observe 和新功能关闭的源码默认值。本次没有把测试策略写入运行配置，也没有部署新二进制。

## 确定性缩减的安全边界

`ChatMessage` 新增不序列化的服务器内部 provenance。ReAct 从实际 `toolObservation` 构造 `observationMessage`，同时保存完整原始 JSON。只有角色、原始消息内容和 provenance 一致的消息才可进入缩减器；不会从用户/模型拼接的 `Observation:` 文本中用正则推断业务状态。

缩减遵循固定顺序，每个提案均重新构造合法 JSON，再序列化和计数，仅接受请求字节严格减少且估计 token 不增加的提案：

1. 对旧资料/候选条目，只有 `snippet` 是同一条 `content` 的精确非空前缀，才移除这份重复展示文本。完整 content、来源、限制、否定和尾部原样保留。未知展示字段和独有耗时数据也保留。
2. 完全相同的旧结构化 result，改为指向更早保留结果的显式引用。对应执行轮次、消息、工具、ok、提示、参数和状态仍在原位置。
3. 完全相同的候选条目采用同样的引用，保留每个出现位置、原数组顺序、原始 index、商品/SKU/订单/购物车/资料标识，以及 occurrence_index。不会按评分或数量猜测“无用”而删除不同候选。

引用格式含 `_context_ref.message_index`（从 0 开始）、json_pointer 和 content_sha256。哈希指向按引用递归展开后的规范 JSON 内容；来源始终在更早消息或同一数组的更早条目，形成无环依赖。来源结果之后可以继续做无损字段去重，展开后的内容哈希仍相同。单测用独立引用展开器核对全部事实、尾部约束和推荐顺序。原始结构中已有保留标记 `_context_ref` 时，缩减器保守保留，避免命名冲突。

所有系统消息、工具协议、当前完整问题、普通自然语言消息和模型原始 action JSON 都保留；最新 observation 保持全文。未知工具、skill、失败 observation、任何含 Operation 的 observation 均全文固定。因此 executed/replayed/waiting/uncertain、准确 request_json/request_hash、action_ref、operation_id、depends_on 和必要结果不被重写。最新修正、有效约束及未完成动作即使位于 JSON 字符串尾部，也不会被截断。

缩减只生成该模型调用的视图：不修改调用方 messages、不修改原始对话、完整工具 trace、结构化 UI 块、持久化动作/执行结果。没有按轮数删除整轮，没有截断 JSON，没有新增摘要调用，也没有读取滚动摘要或接入向量记忆。现有知识证据字符额度/去重、业务写入幂等和结果重放继续使用原实现。

如果自然语言或独有结果占据大部分输入，本阶段会保留它们并停止缩减，不声称具有语义筛选能力。目标占用率是软目标；无安全空间或显式缩减步数额度用尽时，若仍在硬输入预算内可以继续，否则返回可解释失败。可用预算为 0 时，使用率为 null，也会正确阻止必要内容超预算的请求，不伪造比例或预算通过。

## 上游错误适配

Complete 与 Stream 统一返回脱敏的 LLMError。日志和对外错误不含原始敏感响应、请求 URL 或密钥；只保留受白名单约束的必要 code/type、HTTP 状态、分类、适配器版本和来源。未知 code/type 记为 unrecognized。网络错误保留可取消/超时的 unwrap 关系，对外 Error 不展开私有 cause。

当前只实现 `dashscope-v1` 输入超限适配。依据 2026-11-04 查阅的[百炼错误码文档](https://help.aliyun.com/en/model-studio/error-code-start)，严格组合以下条件：

- HTTP 400，或明确的流内结构化 error；
- code 为 InvalidParameter 或 InternalError.Algo.InvalidParameter；
- message 严格符合文档中的 input length 范围错误或 total message token length 超限形式；
- 本次确有非空输入文本。

DashScope 旧公开域名有内置供应商适配映射；其它代理、区域域名或本地模拟服务必须在精确匹配的 capability 中显式声明 `error_adapter: "dashscope-v1"` 和 error_source，不根据模型名称套用。能力未知时即使识别出供应商错误，也不进入自动恢复。

普通 400、401/403、429、5xx、认证、限流、网络中断、超时、输出 finish_reason=length 和 max_tokens 参数范围错误不进入恢复。仅出现 context_length_exceeded 字样/未核实代码也不会被当作已确认的 DashScope 错误。适配故意保守，未确认格式继续失败，后续应按真实服务错误补充有来源的规则。

测试样本在 `backend/src/agent/testdata/context-error-fixtures.json`，有来源、核对日期和 synthetic 标记。这些是按公开错误契约构造的样本，不是供应商实测流量。

## 有限恢复、时限与流式契约

每次 LLM 调用拥有一个 logical_call_id，attempt 从 1 开始，retry_count=attempt-1。max_retries 只接受 1 或 2，不存在无限重试。

恢复条件全部满足后，进一步缩减当前模型视图。下一次请求必须字节更少、估计 token 更少、请求哈希不同，并满足已知硬输入预算及 enforce 校验。即使 budget.mode=observe，恢复也不能重发一个已知仍超预算的视图。没有安全缩减、达到次数、取消、终态、租约到期或原调用总时限耗尽时立即停止。

整个逻辑调用共用一次超时，取原 HTTP client timeout、配置 RequestTimeout、可选 max_call_ms、调用方 context 剩余时限和该 Run 剩余执行租约中的更短值；每次尝试不会重置计时。生产 MySQL 通过只读 `RunExecutionDeadline/CheckRunExecution` 在尝试边界核对原 Run 与原租约，不续租、不接管、不生成新 Run 或动作。已有完成后会话摘要的正常首次调用保持原行为，受它自身调用方时限约束；已结束 Run 的摘要也不能再进行恢复尝试。本阶段没有增加摘要调用。

Stream 每次尝试使用独立 scanner/解析状态。只有尚未向内容回调交付任何非空 delta（包括工具 JSON 或 final 标签）时才能透明恢复。空 role/usage 帧和心跳不算正文。任一非空 delta 已进入回调后遇到上下文错误，不重发，不拼接另一次尝试的半截 JSON/final。已交付正文继续沿用原 partial/error、generation 汇总和终态处理。

恢复发生于 LLM 客户端内部，之前已经完成的工具不再执行。原参数、逻辑动作引用、依赖及结果视图持续保留。没有调用 Runtime.Stream、重新进入整个 ReAct 或为恢复分配业务身份。HTTP 断线和重复订阅仍只读取已提交事件；事件 seq 与唯一 message_end 的存储/取消竞争契约未改动。

本地预算失败与供应商输入超限分别使用 model_budget/model_context 和 upstream_context_length_exceeded 代码。安全失败文案明确区分“估算超过已配置预算”和“供应商拒绝过长输入”，保留已有操作结果，不声称写入被撤销。其余失败继续使用原兜底/终态机制。

## Trace

每次尝试继续写 model.budget / llm_budget，包含第一阶段的完整输入计数、prompt_chars、方法/版本/来源/余量、能力依据、可用预算、实际 usage 与估计误差，并新增：

- logical_call_id、独立 call_id、attempt、retry_count；
- original_prompt_hash/original_prompt_chars 与本次实际 prompt_hash/request_hash/request_bytes、temperature；
- 上下文策略来源/哈希、触发原因、阈值、决策、缩减策略和 message_index/JSON pointer 范围；
- 各缩减步骤前后估计 token、请求字节、请求哈希；
- 错误分类、白名单 provider code/type、HTTP 状态、适配器及文档来源；
- content_delivered、单次耗时和整个逻辑调用累计耗时。

usage 为服务端实际返回值，和 estimated_input 分开。缺失保留 null/unavailable，不补实际 0。失败尝试和成功尝试分别保留各自 usage；取消后采用有时限的脱离取消 context 保存尝试审计，不触发模型或业务执行。

已有 llm_call 保留原始上下文及脱敏方式，用 original_prompt_hash 与新预算事件关联；新预算事件的实际 prompt/request 哈希对应真正发送的视图。预算报告不导出完整正文、工具结果、API key 或原始端点 URL。stage 的 observed 表示观测事件，预算是否已校验应以 budget.status 判断，未知能力不能解释为通过。

## 配置与启用条件

默认文件 `docs/model-context-policy.disabled.json` 与源码一致：

```json
{
  "reduce_enabled": false,
  "recover_enabled": false,
  "trigger_ratio": 0.8,
  "target_ratio": 0.7,
  "recovery_ratio": 0.75,
  "max_retries": 1,
  "max_reduction_steps": 128,
  "max_call_ms": 0
}
```

配置中心使用 ai.context.policy 的 JSON 字符串；直接程序配置可设置 ModelConfig.ContextPolicy。配置中心优先，其次 ModelConfig，最后默认关闭。trigger_ratio/target_ratio 在 (0,1]，target 不大于 trigger；recovery_ratio 在 (0,1)，表示针对供应商超限进一步降低本次输入目标；max_reduction_steps 在 1–256，限制每轮确定性处理工作量；max_call_ms=0 继承原时限，正值只能收紧。无效 JSON/设置明确拒绝，不静默启用。

只有完成以下核验后，才考虑在独立变更中打开一个或两个开关：

1. 为精确 endpoint/model/thinking 配置可核验窗口、独立输入上限、输出上限及输出参数来源；第一阶段示例不是当前账号的服务验收。
2. 核对错误适配格式和真实 usage/估算误差，确认 tokenizer 或当前保守估算、安全余量适合该端点。
3. 确认接受保守缩减可能因无安全空间而失败的行为。需要固定输出上限时，另外显式设置 budget.mode=enforce；observe 不会因打开恢复而自动新增输出上限参数。
4. 依据真实输入分布调整阈值和预留，先小范围观察后启用；本次没有修改运行配置。

其它供应商、未知代理格式、别名/地区/账号的实际有效限制、thinking 的组合限制、多模态 token 计数和真实 usage 校准均未完成供应商验收。未确认的配置继续 unvalidated，不把本地合成窗口或 mock usage 当作供应商事实。

## 可复跑验证

全部离线回归（没有业务 DSN、真实模型开关）：

```bash
cd /Applications/Supubble/ShopAgent
python3 scripts/test-memory-context-phase2.py
```

现有专用测试凭据文件可用于真实 MySQL 验收：

```bash
python3 scripts/test-memory-context-phase2.py \
  --mysql-option-file .local/mysql-client.cnf
python3 scripts/test-memory-context-phase2.py \
  --mysql-option-file .local/mysql-client.cnf --matrix-only --race
python3 scripts/summarize-memory-context-phase2.py
```

也可以只显式提供 SHOPAGENT_RAG_TEST_DSN 并使用 --mysql。脚本不读取业务 MYSQL_DSN 来拼测试连接，并从测试子进程环境删除业务 DSN 和模型凭据。option-file 便利模式只接受本地连接，并固定测试前缀名。internal/ragtest 校验测试库前缀后，每个 fixture 自动创建全新 rag_phase1_test_* 库，迁移、写入、检查并在 Cleanup 销毁。本次使用本地 MySQL 8.4.13 的专用临时隔离库，没有对 xzxg_shop 迁移或写入。

--matrix-only 运行新增调用边界/后台流式/事务矩阵；无此参数运行全部后端测试，包括已有记忆商品顺序、证据额度、写参数保护、持久化动作身份、结果重放与订阅恢复回归。--race 开启 Go race。测试器生成 go test JSONL、按运行模式分开的 cases 证据及 summary；汇总器只读这些结果并核对请求确实变小、未知预算及缺失 usage 未被伪造。

客户端原协议另行回归：

```bash
source scripts/local-env.sh
node --test scripts/chat-user.test.mjs scripts/chat-user-retry.test.mjs \
  scripts/run-output-cursor.test.mjs scripts/run-output-stream.test.mjs
bash scripts/test-agent-recovery-android.sh
```

## 故障矩阵及证据

机器结果：`docs/validation/memory-context-phase2/fault-matrix.json`。每个 case 标注 local_synthetic_provider、local_synthetic_budget、isolated_mysql_transactions_with_synthetic_provider 等验证类型，附 logical_call_id、attempt、计数、哈希和来源文件。

| 要求 | 验证 |
| --- | --- |
| 阈值以下/等于阈值、零预算、未知 observe/enforce | TestContextBudgetThresholdAndUnknown、TestContextRecoveryCannotBypassKnownHardBudgetInObserve |
| 长 JSON、重复结果、结构化条目、实际完整输入重计数 | TestContextBudgetActualReductionRecountsCompleteInput、TestContextViewLosslessReductionAndPinnedState |
| 商品/SKU/原轮次和原顺序、尾部否定/预算、最新修正、未完成动作 | 独立引用展开核对；系统/问题/action/最新写结果逐字相同 |
| 首次超限后成功、连续超限、1–2 次边界、没有安全空间 | TestContextRecoveryFaultMatrix、TestContextRecoveryNoSafeSpaceAndDisabled |
| 普通 400/401/429/503、输出参数范围、输出 length、超时 | 契约 fixture 及故障矩阵；不恢复 |
| 流内错误在内容前/后，半截协议不拼接、partial final | 流式矩阵、TestContextPartialFinalPreservesRuntimeTerminal |
| 恢复期间取消、原调用总时限/Run 剩余时限、配置变化、并发隔离 | TestContextRecoverySnapshotCancellationDeadlineAndConcurrency、TestContextRecoveryCancellationDuringRetryAndRunDeadline |
| 取消后仍保存尝试 trace；完成后已有摘要首次调用兼容 | TestContextCancellationAttemptTraceSurvives、TestContextExistingPostRunSummaryKeepsInitialCallOnly |
| 加购已提交→下一次模型超限→缩减成功；取消/租约阻止恢复；订阅不执行 | TestContextRecoveryAfterCommittedAddAndReplayMySQL，真实事务与触发器计数 |
| 第一阶段 Complete/Stream、usage 缺失/0/误差、默认 observe | 既有 TestModelBudget/TestBudget 全量回归 |

缩减前后实际数字和最终测试数量见下述机器结果，不能把不同验证类型混为线上效果：

- offline-summary.json：全后端离线回归；数据库及供应商用例按条件跳过。
- mysql-summary.json：开启真实隔离库的全后端回归；仅付费供应商测试跳过。
- mysql-race-summary.json：新故障矩阵 race，含关键真实数据库场景。
- cases/mysql/TestContextBudgetActualReductionRecountsCompleteInput.json：合成长 JSON 缩减前后 token 估计、字节与哈希。
- cases/mysql/TestContextRecoveryAfterCommittedAddAndReplayMySQL-recover.json：真实数据库写入计数、动作/结果一致性和模型恢复证据。
- database-cleanup.json：已记录 fixture 库在测试后不存在的只读核对。
- client-regression.txt、android-regression.txt：既有重订阅/游标/取消契约回归。


最终测试数量（含子测试，全部退出码 0）：

| 验证 | 通过 | 跳过 | 失败 |
| --- | ---: | ---: | ---: |
| 全后端离线 | 1236 | 157 | 0 |
| 全后端 + 真实隔离 MySQL | 1397 | 1 | 0 |
| 新增故障矩阵 + 关键 MySQL race | 66 | 0 | 0 |

真实 MySQL 全量回归唯一跳过项是显式禁用的付费供应商验证；终端 13 项和 Android 控制器 4 组恢复场景也通过。合成长 JSON 在保留所有独有正文和状态后，估计输入 **64,380→27,888**，请求 **51,248→22,054 字节**。关键真实数据库恢复请求估计 **15,388→15,152**，请求 **12,054→11,865 字节**，恢复 **1 次**；这只是本地模拟供应商响应下的请求变化，不代表该缩减比例已通过真实供应商验证。

关键数据库场景先提交购物车加购，再让后续模型调用返回合成的明确输入超限。数据库触发器证实实际购物车变更 1 次，数量 1→3；持久化 operation 1 条、完整成功结果 1 条，request_json 和结果哈希前后相同。5 次主模型流式请求中，前 3 次产生两次读取和一次加购，第四次失败，第五次是同一次逻辑模型调用的恢复；业务工具总计 3 次，没有重执行加购。重复 GET 及原消息重复 POST 前后，全部模型调用保持 8→8，工具调用 3→3，事件 seq 不增长且 message_end 只有 1 个。

加购继续使用既有稳定单目标槽位，action_ref 为空、operation_id 持久化；没有为本阶段制造新的加购动作计划或伪造引用。新 action_ref 数为 0；已有非空 action_ref/depends_on 的模型视图固定测试及持久化动作计划原有真实 MySQL 回归同时通过。取消和租约过期场景仍只写入一次，主模型到第 4 次停止，恢复次数为 0。

这些数据库保证来自实际隔离 MySQL 事务和物理写触发器，不来自内存 spy 或最终文案。模型超限响应、窗口配置、usage 数值和长尾约束 fixture 是本地合成验证，不是已发现的真实坏例或供应商服务验收。
