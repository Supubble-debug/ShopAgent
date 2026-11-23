# Tool Calling：持久化逻辑动作身份

日期：2026-11-03。本文先于实现和回归编写；最终验证证据在文末补充。保留第一至四阶段契约、规范化 JSON、指纹与 v1 领域快照。不修改 Obsidian、不迁移业务库、不部署。

## 身份及分配规则

- Run 处理一条持久化用户消息；消息唯一键和 Run 去重不变。
- 逻辑动作是该消息授权的一次业务步骤，具有服务端持久化 action_ref 与 operation_id。业务目标可以相同；尝试次数、ReAct step、参数格式和请求哈希都不是新动作授权。
- 默认旧九工具仍保留单目标一次动作的稳定槽位。新增不可变动作计划可以在同目标预先分配多个动作。模型只引用已分配身份，不能自造 ID、修改计划或追加动作。
- 请求绑定前非法业务参数可修正；计划或旧身份一旦提交，规范化请求不可修改。同动作改参 operation_conflict。参数哈希只用于一致性检查。

本次确定性交付的多动作授权范围是购物车单目标更新：从 **数据库中 Run 对应的原始用户消息**完整匹配有限语法，而非使用模型提供的“用户原文”或文本相似度：

1. `把鼠标数量改成 3 件，并选中它。`（亦支持取消选中）。目标必须是购物车行 ID、商品 ID、完整商品名，或在当前账号购物车中唯一命中的商品名原文片段/精确类目名；多个命中拒绝。
2. `把鼠标数量改成3，再改成4。`（逗号可为中文或英文，可带“件”；此处只接受明确的“再改成”连接）。顺序由原始语句确定，不能靠工具调用顺序生成。

语法完整锚定，条件句、否定数量、额外动作、多目标、含混顺序及不支持的说法不被解释成新动作。新多动作分配不支持任意自然语言；返回 action_clarification_required，请用户用明确目标和顺序重述。单目标普通写入仍沿用现有受保护入口；同目标不同请求不能靠换参数、step 或引用新 ID 创建动作。

分配入口 plan_cart_updates({cart_item_id, mode?})，mode 为 merged 或 sequential；新计划省略时默认 merged，已有计划省略时原样恢复。可合并的 quantity/selected 优先 merged；sequential 明确分配两个依赖动作。连续数量修改只能 sequential。首次合法 update 也可从上述可信语法预分配完整计划：同时提供两字段选择 merged，只提供单字段选择 sequential；这只是选择已被原文授权的有限分解方式，不是按参数变化追加授权。不存在语法匹配时不自动分配新动作。

计划在任何业务执行前一次事务提交。唯一键 (account, Run) 以及 Run 行锁竞争分配权；重复分配恢复相同计划/引用，不重新抽签。另一目标/分解方式冲突；先前已有该目标的旧绑定时拒绝新计划，不把旧操作包装成新动作。只支持一个 Run 的一个多动作购物车计划；更多目标和其他工具的同目标多次写入要求澄清/新消息，不能假称已支持通用意图识别。

## 引用、依赖与恢复

action_ref 是 tool_call 顶层执行元数据，不进入业务 arguments。显式引用必须属于当前账号/Run，且工具和规范化请求完全一致。未带引用时，只能在已有有限计划中匹配唯一的规范化请求；匹配多个动作要求明确引用，不选择“下一个”动作。未匹配返回冲突，不分配新 ID。

B 依赖 A 的 action_ref；数据库执行事务在取得 B 的唯一执行权后、业务写入前检查 A 的完整成功结果和服务端已确认标记。失败、执行中、回滚或未恢复的 uncertain 都返回 action_dependency_pending。业务提交但响应故障时不确认 A；必须以 A 原身份恢复快照，再确认依赖可用。已成功动作总是先重放快照，不重新检查当前业务状态或依赖；重放 A 不再修改业务，不能撤销 B。

继续复用原执行记录唯一键和业务/完整成功结果同事务提交。新增动作确认仅是依赖屏障，不代替幂等成功记录。5 秒执行预算、waiting/uncertain/回滚、版本错误失败关闭语义不变。确认写入失败需原身份恢复，不换动作。

## 增量迁移与历史兼容

007_tool_action_plans.sql 只增加计划及动作元数据表，不删除/重写旧绑定、不改变旧目标唯一键。新动作使用 `action/<action_ref>` 命名空间 intent_slot，业务请求 JSON/指纹计算和版本 1 快照不变。旧操作按原目标或原 ID 重放；新计划不能覆盖已有旧槽位。新旧分配都锁同一 Run 行，避免并发竞争穿透。

未迁移时失败关闭，不回退业务写入。测试 fixture 在隔离 MySQL 执行增量迁移；部署需运维先审阅迁移，本次不执行。计划、动作、操作及结果无限期保留；retired_at 墓碑永久保留且先于任何结果清理。禁止单独删除计划或动作来重新分配已执行步骤，备份恢复需要四张表一致。

## 职责与可观测性

模型负责查明目标、优先合并更新、选择已授权计划的分解、引用服务端动作、收到冲突/依赖错误后恢复或澄清。后端只负责可证明的身份、原文语法与目标唯一性、不可变绑定、依赖、事务和重放，不宣称能可靠理解任意文本意图。

observation 与实际工具 trace 关联 Run、action_ref、operation_id、depends_on、请求原文/哈希及 executed/replayed/conflict/waiting/uncertain 状态。旧操作 action_ref 为空表示兼容旧槽位。伪造或错误引用可回填模型纠正；参数错误依旧保留第一至四阶段 error: {code, field, reason}。


## 已实施入口及错误处理

- `PrepareToolOperation` 兼容旧调用；受支持的首次更新在业务前预分配完整计划，再从计划内按规范化请求唯一匹配动作。匹配不到不追加动作，匹配多个返回 `action_reference_required`，应先显式调用计划工具取得引用。参数匹配只用于从有限的已授权步骤中选择动作，不作为动作身份或新授权依据。
- `PrepareActionOperation` 仅解析当前账号/Run 已持久化引用；不同工具/参数为 operation_conflict。operation_id 仍仅由内部执行上下文传入，未知 ID 拒绝；不能从模型 action_ref 制造 operation_id。
- `plan_cart_updates` 的 cart_item_id 必填字符串 1–64 字符；mode 可选，仅 merged/sequential（显式空字符串拒绝）。共享严格解析器，拒绝 null、重复/未知字段、类型错误、尾随数据。直接方法同样要求内部账号/Run 上下文。新工具只分配元数据，不修改购物车。
- 模型协议新增 tool_call 顶层 `action_ref`，已有不携带该字段的调用保持兼容。ReAct 在可修改购物车的策略中明确展示计划入口、合并优先、依赖执行、错误恢复与澄清要求。快捷加购/结算继续走相同操作准备/执行框架，原九个直接写方法不提供非幂等回退。
- 单目标更新之外的新工具多动作、一个 Run 多目标计划、复杂条件/循环、未经授权的计划修订不在本次授权语法范围。新计划请求返回 action_clarification_required 或 action_plan_conflict；已有旧槽位改参继续 operation_conflict，需要新消息明确意图。普通单步骤目标沿用既有槽位规则。对未被有限语法覆盖的条件/复合购物车指令增加保守标记阻断，不宣称其能识别所有自然语言歧义。
- 身份/计划分配与业务执行均受最长 5 秒预算保护（上游更短 deadline 优先）。分配锁等待返回 operation_waiting；身份提交不确定返回 operation_identity_uncertain，按原 Run/目标/mode 恢复。
- action_dependency_pending 的状态为 waiting，包含已分配 action_ref、operation_id 和 depends_on；前置故障不产生后置成功结果。成功快照损坏/版本未知和计划/关联损坏均失败关闭。重放在当前购物车状态和依赖检查之前完成；确认标记写失败要求原动作恢复。

没有为八个其他写工具开放可由模型自由追加的动作计划。它们保留现有稳定单目标动作和严格校验/幂等。后端动作引用、事务、依赖框架没有另建业务执行器；新增其他分配策略必须先定义可审计的用户授权规则，而不能直接开放自由文本理由/随机 action ID。

## 回归与实际验证

先写 `TestActionIdentitySameRunQuantityThenSelectedMySQL`。使用当时未修改的实现在隔离 MySQL 运行失败：quantity=3 成功，随后 selected=true 返回 operation_conflict，确认缺陷后才改实现。实现后相同测试两动作各执行一次，重复调用和重建实例返回原快照。

测试设施沿用 internal/ragtest：仅接受显式测试 DSN，临时数据库前缀 rag_phase1_test_*，每 fixture 创建/销毁独立库。007 仅在这些库执行；既有测试还反复调用嵌入迁移验证可重复执行。无业务库写入、无迁移/部署、无真实模型或外部图片服务调用。

| 验证要求 | 本次证据 |
| --- | --- |
| 同行数量→选中、各自重提、B 后重放 A 不覆盖 B | TestActionIdentitySameRunQuantityThenSelectedMySQL、TestActionPlanAllocationAndExecutionConcurrentMySQL |
| 明确 3→4 两次提交；未授权改参、跨工具/跨 Run 引用、伪造 ID 拒绝 | TestActionPlanBindingsReferencesAndAmbiguityMySQL、TestActionIdentityReactReferenceCorrectionAndTraceMySQL |
| 8 路重复分配同一计划，8 路各动作并发只执行一次；与自动准备竞争无额外旧槽位 | TestActionPlanAllocationAndExecutionConcurrentMySQL、TestActionPlanAllocationLegacyRaceAndUniqueTargetsMySQL；实际 after_business 计数恰为 2 |
| 整体回滚、业务失败、A 执行中/响应丢失时 B 阻断；新 Store 恢复 A 后 B 执行 | TestActionPlanDependencyRollbackAndUncertainRecoveryMySQL、TestActionPlanBusinessFailureAndDamagedMetadataMySQL、TestActionPlanWaitingPredecessorMySQL |
| 新 Runtime 恢复完整计划动作/历史快照；不读取当前状态冒充历史结果 | TestActionIdentityReactReferenceCorrectionAndTraceMySQL；删除行后的计划恢复测试 |
| 可合并更新、false、参数非法不污染计划、规范化字段顺序/空白重放 | TestActionIdentityMergedAutoAndInvalidDoesNotBindMySQL、TestActionPlanMergeFalseAndHistoricalFenceMySQL |
| 相同参数的两个明确步骤必须使用服务端引用，不按调用次数挑选 | TestActionPlanBindingsReferencesAndAmbiguityMySQL/same_requests_require_ref |
| 旧槽位不被包装为新动作；墓碑、损坏计划/关联/结果版本失败关闭 | TestActionPlanMergeFalseAndHistoricalFenceMySQL、TestActionPlanBusinessFailureAndDamagedMetadataMySQL |
| 模型纠正伪造引用/绑定冲突；waiting/executed/replayed/conflict 实际入库 trace | TestActionIdentityReactReferenceCorrectionAndTraceMySQL、TestActionIdentityDependentModelObservationAndTraceMySQL |
| 旧三工具固定请求/指纹/v1 快照、全部九写工具、11 读工具参数/入口回归 | 原第一至四阶段测试全部通过；固定样本未重新生成 |

最终使用项目 `.local/tools/go/bin/go`（go1.27.3 darwin/arm64）、项目 GOCACHE/GOMODCACHE、GOTOOLCHAIN=local、CGO_ENABLED=0、SHOPAGENT_RAG_LIVE=0：

- `go test ./... -count=1 -json`：当前工作区 7 个有测试的包通过，1249 个测试节点通过（含子测试），无失败。本次 TestAction* 新增 13 组 / 38 个节点全部通过。
- 第一阶段 TestWriteTools* 352 个节点、第二阶段 18 个、第三阶段 68 个、第四阶段 594 个均通过。当前工作区还包含既有优惠购物车回归，保留并一并运行。
- 仅真实模型 TestKnowledgeLiveGeneration 跳过；12 个包无测试文件。没有跳过数据库验收。
- `go vet ./...`、`go build ./...`、本次相关 Go 文件 gofmt、`git diff --check` 全部通过。

可复跑（仓库根目录，测试凭据由操作者提供，不加载业务环境文件）：

```sh
export GOCACHE="$PWD/.local/cache/go-build" GOMODCACHE="$PWD/.local/cache/go-mod"
export GOTOOLCHAIN=local CGO_ENABLED=0 SHOPAGENT_RAG_LIVE=0
export SHOPAGENT_RAG_TEST_DSN='test_user:test_password@unix(/path/to/test/mysql.sock)/rag_phase1_test?parseTime=true&charset=utf8mb4'
.local/tools/go/bin/go -C backend test ./... -count=1 -json
.local/tools/go/bin/go -C backend vet ./...
.local/tools/go/bin/go -C backend build ./...
```

## 修改范围与适用边界

新增：007_tool_action_plans.sql、domain/tool_action.go、store/tool_action_compiler.go、store/tool_action_plans.go、Store/Agent 动作回归测试及本文/验证 JSON。

修改：迁移 embed；Store 接口及原工具操作准备/执行器（依赖校验、确认恢复）；ToolOperation 仅增加执行元数据字段；Agent tool_operations、tools 的元数据与计划入口、tool_policy 的说明、react 的原始动作引用 trace；隔离 Agent fixture 增加 007。

未改写：业务请求 Canonical 编码逻辑、第一/四阶段公共严格解码器和参数契约、九工具事务业务实现、005 原表约束、固定 phase2_v1 样本、第四阶段文档及验证记录。执行器新增元数据不进入历史业务请求/指纹/快照。原 v1 样本可在无对应业务行的库直接重放。

已支持：上述单目标数量＋选中/取消选中一次合并，或两步执行；明确的数量 3→4 顺序动作；同目标相同请求的两个明确步骤可通过各自引用执行；所有步骤的并发重试与历史重放。

仍需澄清/新消息：原计划外改参、同 Run 追加步骤、已有旧槽位的同目标新动作、多个匹配目标、复杂条件和任意语言描述、其他八个工具同目标多次业务执行。没有把意图识别宣称为后端确定性能力。模型提出计划及目标，后端只签发经过当前有限授权规则核验的身份。

普通 HTTP 幂等、真实 MySQL 网络 COMMIT ACK 丢失、外部支付网关幂等/对账仍单列边界。已在隔离 MySQL 验证提交后响应故障和原身份恢复，但未注入实际 COMMIT ACK 断网。外部支付仍为本地 mock_balance；未进行进程强杀/生产升级演练。
