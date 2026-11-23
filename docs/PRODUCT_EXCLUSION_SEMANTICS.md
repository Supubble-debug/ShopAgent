# 商品排除意图确认与实际过滤（2026-11-07）

## 真实问题与根因

只读核对 `run_1794021060438028000` 的原始用户消息、工具调用和回答，确认用户说的是“air就算了”。第一次 `search_products` 已提议 `negative.terms=["Air"]`；有限句式规则未匹配，返回 `unverified_negative`。第二次模型把 negative 清空，后端没有保留未确认条件，工具结果重新包含 `p_digital_020`（MacBook Air）、`p_digital_006` 和 `p_digital_012`（两款 Pro），`excluded_count=0`。最终模型省略 Air 并声称“已为您排除”。

问题有三层：规则未识别被当成不存在要求；重试的模型参数被当成全部有效条件；最终自然语言未与工具实际生效状态绑定。真实 trace 摘要在 [original-trace-summary.json](validation/product-exclusion-20261107/original-trace-summary.json)，完整只读导出为同目录 `original-run.jsonl`。没有重新执行该真实 run。

## 最终实现与职责边界

保留现有明确句式快速路径，“不要苹果”仍可通过目录品牌别名直接确认，不增加语义模型调用。规则未匹配只代表尚未确认。模型提出无法由规则证明的 negative 时，不论措辞是否出现在门控词表，都会进入语义确认；常见决策语言还可在模型省略 negative 时主动触发。门控只决定是否需要确认，不判定“明确排除”，也不是同义词匹配器。

语义路径分两步，复用当前 `ai.model.product_filter` 角色：

1. 从单条原始 user 消息提取 `action/object/scope/source_message_id/quote/condition`。动作枚举区分 exclude、allow、soft_preference、question、conditional、reported、none、ambiguous。输入不含 assistant 历史、生成摘要或工具协议示例。
2. 对可能执行的排除、撤销或软偏好，独立核验该原始消息对同一对象的语义。核验器不接收提取器的动作结论；分歧、错误、超时或非法结构均保留待确认，不依赖模型自报置信度。

后端独立检查当前账号、会话、消息 ID，引用是否逐字存在于原始消息，对象是否是引用中的字面片段；还对疑问、软偏好、条件和转述设置否决检查。**引用存在本身不等于语义已确认**，还必须通过独立核验和目录身份校验。SQL 来源查询额外要求 user_message 与 run 的会话相同；历史只读取当前账号/会话、既有时间/轮次范围中的原始 user 与结构化商品引用。

语义模型只收到目录 ID、名称、品牌、类目四类身份字段，不发送推荐理由或商品营销文案。对象归一化只读取上一选购范围里的真实商品 ID，再由 `GetProduct` 读取当前目录名称、品牌、类目。使用有词边界的对象匹配和目录名称前缀/品牌/类目区分产品线：MacBook Air 与 iPad Air 或 Nike Air 同时构成歧义时请求完整名称。不是通过 description、assistant 声称或模型猜测扩展同义词。生产代码没有 MacBook/Apple/Air 特例。

“Air就算了”最终编译为所指选购上下文中的具体商品 ID 集合，带 `context_run_id/context_product_ids/scope=current_selection`。真正过滤在候选重排和相关性判断之前发生；不会把缩写 air 传给宽泛子串过滤。既有明确文本过滤对 ASCII 使用词边界，避免 Air 误伤 chair/airpods。新话题中不属于原选购范围的历史对象不自动继承；当前条件与查询范围不一致时保留条件并澄清。

每轮有独立的确认缓存和阻塞状态。成功确认后的有效对象集合不由后续模型参数覆盖；失败后的待确认状态也不能由清空 negative 解除。这一点另用不在提示词门控词表中的“Air我已断念”验证。后续真实用户消息生成新一轮状态，明确 allow/clear_all 优先撤销旧约束；软偏好修改不会保留旧硬禁止。没有建立永久用户画像或跨会话屏蔽。

## 反馈与最终回答

- `negative_source_invalid`：来源、消息 ID 或原文引用无效。
- `negative_semantics_unconfirmed`：语义核验未完成、分歧、失败、超时或非法 JSON。
- `negative_object_ambiguous`：对象缺失、目录无法唯一归一化或多个未核验条件。
- `negative_condition_pending`：保留条件，明确询问阈值等缺失信息。
- `negative_scope_invalid`：当前查询超出已确认选购范围。
- `unverified_negative`：不能证明提议项是当前有效要求，例如把存在性质疑当成排除；真实条件仍不得通过删参绕过。

待澄清的推荐回合在工具返回后直接给出具体澄清，不继续让模型尝试清空条件。`Runtime.Stream` 的推荐回答对约束敏感回合暂存自由文案，最后使用后端确认/实际过滤状态及目录候选生成简洁的状态和商品列表，避免“已永久排除”等超范围声明。模型提前 final、未执行过滤或生成中断时，未核验文案也不会从正文、message_end 或快照泄漏。

这个保守选择的代价是：约束敏感推荐的最终答复使用服务端简洁文案，而不保留模型自由撰写的长篇对比。无关请求继续原有流式输出；该回答保护仅启用于 guide 推荐且不属于业务工具意图的路径，加购、数量解析、购物车、订单、支付实现均未修改。

软偏好只影响展示优先顺序，不从工具候选中硬删除对象；条件表达不在缺少阈值时自行执行。“算了”会澄清是结束选购还是排除哪款，不猜最近商品。

## 模型调用与 trace

没有增加或假定任何供应商的结构化输出参数。两步均使用完整 JSON 文本的严格解析，拒绝重复字段、未知字段、null、尾随内容等；失败不进入自动格式修复或无限重试。

复用既有 `budgetContext`、`LLMClient.Complete`、执行 guard、运行租约、模型预算和 trace。提取与独立核验共用剩余期限，包含父 context、HTTP/模型超时、上下文策略 max_call_ms、原运行租约中的最早期限。相同来源的本轮重试复用结果。规则明确和无关正常请求不增加语义调用；未覆盖表达通常为一次提取加一次独立核验，歧义/条件可在第一次后直接澄清。多个历史表达可能分别核验，但仍受原轮次范围、运行期限和既有预算策略约束。

可核对字段：

| stage / event_type | 关键字段 |
| --- | --- |
| `product.preference.extract / llm_call` | messages、parsed_claim、模型与输入摘要 |
| `product.preference.verify / llm_call` | 独立核验输入、verdict |
| `product.preference / decision`、`confirmation` | decision.claim、status/code、source_message_id/source_run_id、context_run_id、product_ids、selection_product_ids、validation |
| `product.preference / cache_reused` | requested_negative、effective_exclusions，证明删参不改生效条件 |
| `tools / search_products` | arguments_raw、requested_negative、negative_sources、effective_excluded_product_ids、negative_applied、constraint_status、excluded_product_ids、返回 items/product_ids |
| `product.preference / answer_guard` | negative_applied、filter_completed、clarification、rendered_text、model_prose_replaced |
| `model.budget / llm_budget` | role=product_filter、请求摘要、是否发送、预算/超时与取消结果 |

## 验证证据

`product_preference_test.go` 覆盖用户要求的全部表达，以及来源伪造、跨账号/会话、缺失原始 ID、错引用、范围扩大、对象歧义、assistant 虚构偏好、独立核验分歧、非法结构、重复字段、预算拒绝、超时/取消、清空 negative 重试、明确撤销、软化修改和新话题作用范围。

完整 ReAct 测试让第二次工具调用主动清空 negative，断言两次实际工具结果都不含被排除 ID、实际 `excluded_product_ids` 正确、缓存不重复调用语义模型；故意让最终模型声称“永久排除所有 Air”，断言用户收到的状态与真实执行相符。另用完整 `Runtime.Stream` 路径检查真实模型请求、工具轨迹、SSE 正文和终态消息一致。没有仅用“最终文案没写 Air”作为通过条件；合法的状态说明会明确写出所排除的 MacBook Air。

隔离 MySQL 测试使用 ragtest 自动创建并清理的 `rag_phase1_test_*` 库，验证真实 SQL 原始来源、结构化推荐引用、目录 ID 归一化、两次实际过滤及跨账号/会话拒绝，同时跑既有商品在售查证回归。测试只写合成用户消息/推荐记录和商品目录数据，不创建真实购物车操作，不执行购物车、订单或支付验收。

最终统计（包括子测试）：完整离线后端 **1327 项通过、185 项因额外环境前置条件跳过，0 失败**；专项 race **60 项通过、1 项隔离数据库测试跳过**；另行隔离 MySQL 验证 **14 项通过**。详细[测试统计](validation/product-exclusion-20261107/test-summary.json)及逐项 JSON 日志位于同一目录。[删参重试对照摘要](validation/product-exclusion-20261107/replay-summary.json)直接并列两次参数和实际过滤结果。完整链路证据：

- [成功过滤且删参不失约束](validation/product-exclusion-20261107/offline/full-react-failure-false.json)
- [语义失败直接澄清](validation/product-exclusion-20261107/offline/full-react-failure-true.json)
- [完整 Runtime.Stream](validation/product-exclusion-20261107/offline/full-runtime-stream.json)

## 文件与未完成的线上事项

- `backend/src/agent/product_user_evidence.go`：原规则、原始来源校验、有效条件派生。
- `backend/src/agent/product_preference.go`：语义提取与核验、目录对象归一化、作用范围、缓存及最终状态。
- `backend/src/agent/tools.go`：实际候选过滤和可核对的生效结果。
- `backend/src/agent/react.go`：推荐回答状态保护和待确认时停止放宽重试。
- `backend/src/agent/read_tool_arguments.go`、`tool_policy.go`、`backend/src/configcenter/center.go`：提议参数契约、反馈和本地默认提示。
- `backend/src/store/product_presence.go`：来源查询的会话关联和已有结构化商品引用读取。

本次未部署、未重启服务、未发布线上 Prompt、未调用真实模型、未执行真实业务写操作。运行中的 API 仍为本次修复之前的二进制，进程与文件摘要见 [runtime-status.json](validation/product-exclusion-20261107/runtime-status.json)。真实案例只读核对；新版本行为由离线响应、隔离目录及隔离 MySQL 验证。

仍需澄清：裸“算了”、同一缩写对应多条产品线、没有可靠目录对象的引用、缺阈值的条件句，以及多个未核验条件。当前安全归一化是已有选购对象 ID 的有限集合；不会自动推断未展示的新 SKU/新产品线都应被永久排除。语义模型仍可能判断错误，独立核验与确定性检查不能保证所有开放表达都正确；不能核验时维持待确认。保留原有 24 小时/最近 5 轮范围，未改压缩、向量检索、加购或支付等业务逻辑。
