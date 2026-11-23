# Tool Calling 第二阶段：三个核心写工具的持久化操作幂等

实施日期：2026-11-03。范围为 Agent 的 `add_cart_item`、`checkout`、`pay_order`。保留第一阶段业务 arguments 契约及已有未提交修改；未修改 Obsidian 笔记。其余六个写工具尚未接入操作幂等，见文末计划。

## 操作身份与新意图规则

服务端为操作生成 128 位随机 `op_...` ID，在业务执行前提交到 `agent_tool_operations`。进程内没有身份缓存；重启后从唯一业务槽位恢复原 ID。分配候选 ID 的插入若遇到唯一键冲突，只读取既有身份，不将候选 ID 用于业务执行。

唯一槽位为 `(account_id, run_id, tool, intent_slot)`，slot 由规范化后的业务目标生成，不含 ReAct step 或请求指纹：

| 工具 | 同一 Run 内的目标槽位 | 重复提议行为 |
| --- | --- | --- |
| `add_cart_item` | `[product_id, sku_id]`，sku 缺失规范化为 `""` | 相同数量复用原 ID；改变数量返回 `operation_conflict` |
| `checkout` | 固定 `selected_cart` | 同一 Run 的结算提议复用原 ID，即使购物车已经清空/改变 |
| `pay_order` | `[order_id]` | 规范化支付方式相同则复用原 ID，不依赖支付后的当前订单状态 |

每个 ID 绑定账号、工具、规范化请求原文及 SHA-256 指纹。指纹仅用于一致性校验，不用于跨 Run 永久去重。槽位中保留目标原文（VARBINARY），不靠目标哈希作为操作身份；800 字节覆盖两个 64 字符 ID 的 JSON 最坏转义长度。

- **自动重试**：沿用原 Run/目标，或使用服务端已经持久化的 operation_id。未知显式 ID 拒绝，不允许把调用方任意 ID 当作新操作。身份插入的响应不确定时，使用相同 Run/目标恢复；业务提交不确定时同样恢复原操作。
- **重复工具提议**：同一 Run 同一槽位只能绑定一个规范化请求；ReAct 无论换到第几步、快捷动作与 ReAct 如何切换、Runtime/Store 如何重建，都使用该身份。
- **新的业务意图**：新的用户消息创建新 Run，因此新的“再加一件”可以用相同工具和参数再次执行。HTTP 消息网络重试必须沿用既有 `client_message_id`/Run；没有稳定消息身份而创建了新 Run 的请求无法被判断为旧操作。本阶段不通过文本相似性跨 Run 合并用户请求。
- **同轮边界**：同一 Run 对同一商品/SKU 的多件需求应在首次调用中表达为 quantity；不允许模型用第二个 step 表示“再执行一次”。已绑定合法数量后再改数量会冲突，需要用户新消息明确新操作。非法参数在绑定前被拒绝，可以在同一 Run 修正。不同商品/SKU 或订单是不同目标槽位。
- `sku_id=""` 和某个具体默认 SKU ID 仍是不同目标/请求；本阶段只按第一阶段契约默认值规范化，不读取当前商品状态反推它们等价。

`operation_id` 是 `toolExecutionContext`/内部 context 的服务端执行元数据，没有加入 `reactAction` 模型协议或业务 arguments。模型自造 ID 不能分配操作；在业务 arguments 中传该字段继续按第一阶段返回 `unknown_field`。直接调用三个 Agent 工具方法也必须带正确的内部 Run/账号上下文，否则返回 `operation_identity_invalid`，没有回退到旧 Store 写方法的分支。

## 持久化与事务边界

新增增量迁移 `backend/migrations/005_tool_operations.sql`，两张表均使用 InnoDB：

1. `agent_tool_operations`：账号/操作 ID 联合主键，Run/工具/目标槽位唯一键，规范化请求、指纹、创建时间和退役墓碑。身份先独立提交，且对 Run 的账号归属进行检查。
2. `agent_tool_operation_results`：账号/操作 ID 联合主键及对身份表的外键；保存结果版本、完整 JSON 快照和完成时间。执行占位行只存在于未提交的业务事务中。

执行顺序：

1. Agent 完整校验并规范化第一阶段参数；加购仍检查商品白名单；检查当前账号/Run 的执行上下文。
2. Store 持久化/恢复身份，检查账号归属、工具和规范化请求绑定。非法参数、错误账号和未知显式 ID 不创建身份。
3. `BeginTx`，复核持久化身份。**始终先尝试 INSERT 执行记录，通过唯一键竞争执行权**，不采用“查询不存在后直接执行业务”。
4. 插入成功者调用接受同一个 `*sql.Tx` 的业务实现；购物车变更、库存预留、订单/订单项/支付创建、购物车清理或支付状态更新全部使用该事务。
5. 在同一事务中编码完整成功快照、更新执行记录为版本 1，最后提交。
6. 重复 INSERT 等待竞争者提交后返回 duplicate key；共享锁读取已提交快照并重放。若竞争者回滚，INSERT 可取得执行权继续执行。当前购物车/订单状态检查只在取得新执行权后发生。

身份记录与业务执行记录刻意分离：业务失败时回滚的是**全部业务变更和执行/结果记录**；提前提交的身份及请求绑定继续保留，以便原 ID 重试。身份残留不代表业务成功。测试对这两个表分别计数，避免将身份绑定误当作成功执行记录。

抽取了 `addCartItemTx`、`createOrderFromCartTx`、`payOrderTx`，以及事务内购物车/订单/支付快照读取。Agent 不调用旧的 `AddCartItem`、`CreateOrderFromCart`、`PayOrder` 方法；这些方法继续作为现有 HTTP 的兼容入口，各自开事务并调用相同业务实现。HTTP 入口尚未接收操作幂等元数据，其普通调用不因此获得 Agent 的操作级重放保证。

保留购物车原子 upsert、结算购物车行锁/库存条件更新、支付订单行锁/状态条件、账号归属及工具商品白名单。Agent 支付不会在幂等结果查询前调用全库超时清理或 `GetOrder`；新支付执行在行锁内检查 deadline，失败回滚，超时状态仍由现有过期任务/HTTP 读取流程收敛。HTTP 支付入口继续执行原有过期清理。

## 并发、超时与不确定提交

- 业务执行事务最长 5 秒（调用方更短的 deadline 优先）。唯一键竞争等待计入 `claim_duration_ms`；不是进程内锁或租约。
- 竞争 INSERT 等待超时返回结构化 `operation_waiting`；事务回滚，同一 ID 可重试。等待成功则重放首次快照。共享结果读避免多个 duplicate INSERT 等待者从共享锁升级排他锁造成死锁。
- 死锁/数据库暂时不可用等提交前故障返回 `operation_retryable`；业务失败返回 `operation_business_failed`；都不留下成功结果。
- `Commit` 出错一律按 `operation_commit_unknown` 处理，禁止换 ID 试执行。下一次原 ID 的唯一键竞争会等待旧事务结束：已提交则重放，已回滚才允许执行。
- 提交后响应丢失亦按原 ID 恢复。快照和业务变更已经一起提交，不通过重新读取现在的业务状态“补造”成功。
- 保存结果前异常注入点和提交后响应丢失注入点是 Store 内部未导出的测试 seam，无生产环境变量或外部注入入口。

## 成功结果快照与可观测性

版本 1 的 `domain.ToolOperationSnapshot` 独立保存工具名、完整 `domain.Cart`、`[]domain.Order`、`domain.Payment` 中的对应部分。订单包含订单项、金额、时间和状态；支付包含首次交易号和支付方式。不能直接序列化 `toolObservation`，因为其 Cart/Orders 使用 `json:"-"`。

首次执行和重放都只从这份领域快照重建模型 Result、文案及前端 Cart/Orders 结构化 block。快照版本未知、快照损坏或必需结构缺失返回 `operation_result_unavailable`，不会重新执行业务。历史结果是首次状态，例如付款后订单再变为 completed，支付重放仍返回首次 pending_ship 快照。

observation 与 trace 均携带：

```json
{"operation":{"operation_id":"op_...","state":"replayed","claim_duration_ms":12}}
```

`state` 为 `executed`、`replayed`、`conflict`、`waiting`、`uncertain`、`expired` 或 `failed`。耗时为竞争执行权的实际用时，非精确的锁等待诊断；不足 1ms 时可省略。错误保留第一阶段的 `error: {code,field,reason}`，操作身份错误的 field 为 `operation_id`，属于执行元数据而非业务字段。

ReAct 与 non_guide_actions 的真实工具 trace 保存顶层 operation、完整 observation 和模型 observation_json；trace output 同样保留 operation。等待请求超时后的失败 trace 使用现有脱离取消的短清理上下文写入。

## 迁移、部署与保留期

- 迁移只新增表，不回填历史业务操作，不为历史购物车/订单伪造成功记录。可重复执行；MySQL 测试会重复执行 SQL，再调用 `MigrateToolOperations` 验证兼容。
- 新增 SQL通过 Go embed 打包；现有 `MySQLStore.Migrate` 在既有迁移后调用 `MigrateToolOperations`。也可先在目标库由运维执行 `005_tool_operations.sql` 再部署。**本次只在隔离测试库执行迁移，没有对业务库运行迁移或重启服务。**
- 表不存在时失败关闭；三个 Agent 写工具不会自动退回非幂等业务入口。
- 当前身份、请求和成功快照**无限期保留，无自动 TTL/清理任务**。Run 清理不得连带删除操作身份/结果，没有 ON DELETE CASCADE。
- 若后续因存储策略需删除成功快照，必须先将身份行置 `retired_at` 并永久保留身份和槽位墓碑，再清理结果。所有旧 ID/槽位请求返回 `operation_expired`，不能静默变为新执行。未知显式旧 ID 同样拒绝。手工删除身份行并重建槽位不属于受支持操作；数据库备份/恢复必须一起恢复两张表。

## 测试证据

先新增 `TestCoreOperationRepeatedProposalMySQL` 再改实现。首次在隔离 MySQL 上失败：重建 Runtime/Store 后同 Run 重复提议使购物车数量为 2，应为 1。实现后继续加入并发、回滚、故障恢复和入口回归。

测试设施为项目 `internal/ragtest.Open`：仅接受显式 `SHOPAGENT_RAG_TEST_DSN`，数据库名前缀必须是 `rag_phase1_test`；每个 fixture 创建独立带时间戳数据库并于结束时 DROP，只在其中执行业务写入。本次使用本机 MySQL 8.4.13 的 Unix socket，未选择或写入业务数据库。真实模型调用设置 `SHOPAGENT_RAG_LIVE=0`；ReAct 使用内存模型 transport。

| 验证 | 测试 |
| --- | --- |
| 三工具同 ID 串行及 8 路并发，唯一业务执行/完整结果一致 | `TestToolOperationIdentityAndConcurrentMySQL`、`TestToolOperationCheckoutPaymentConcurrencyMySQL` |
| 身份先提交，业务/库存/订单/支付/执行记录故障回滚，提交后响应丢失恢复 | `TestToolOperationRollbackAndLostResponseMySQL` |
| 新 Runtime/Store 恢复原 ID 和完整快照 | `TestCoreOperationRepeatedProposalMySQL`、Store 并发及恢复测试 |
| 同 ID 不同工具/数量冲突，直接伪造 Store 请求亦拒绝；同参数新 Run 可再执行 | `TestToolOperationIdentityAndConcurrentMySQL` |
| 省略默认值与显式规范值、mock/mock_balance 的规范化一致性；非法参数不污染身份 | `TestCoreOperationValidationNormalizationAndIdentityMySQL` |
| 结算后购物车清空、付款后状态变化仍重放首次结果，未知版本失败关闭 | Core 重复提议/规范化测试、`TestToolOperationBusinessFailureAndSnapshotVersionMySQL` |
| 唯一键等待/超时恢复、墓碑过期语义 | `TestToolOperationWaitTimeoutAndRetirementMySQL` |
| ReAct 重复提议/冲突进入下一轮模型 observation 及真实 trace | `TestCoreOperationReactTraceAndModelMySQL` |
| 快捷加购/结算重放、超时等待 trace 实际落库 | `TestCoreOperationFastReplayAndWaitingTraceMySQL` |
| 第一阶段参数矩阵、直接调用及合法默认值/selected=false | 保留 `TestWriteTools*`，仅为合法调用补充服务端 Run 上下文与新 Store 边界测试替身 |

提交后响应丢失通过已真实提交的事务后注入返回故障验证；尚未用断开 MySQL 网络来重现真实 COMMIT ACK 丢失。恢复逻辑对任何 Commit 错误保守返回 uncertain，并通过相同的唯一键/持久化结果机制收敛。没有执行真实支付渠道调用。

最终检查使用项目 `.local/tools/go/bin/go`（go1.27.3 darwin/arm64）、项目 Go 缓存和 `GOTOOLCHAIN=local CGO_ENABLED=0`，不加载 `.env.local`。可机器读取的结果、测试名和代码校验和保存在 [验证记录](validation/tool-calling-phase2.json)。

| 检查 | 结果 |
| --- | --- |
| 全量后端 `go test ./... -count=1 -json`，开启隔离 MySQL fixture | 7 个有测试的包通过；536 个测试节点通过（含子测试），仅 1 个真实模型测试跳过；12 个包无测试文件 |
| 本阶段 MySQL 用例 | 9 组，18 个测试节点全部通过；三个工具各自 8 路并发。早期并发/回滚/恢复子集连续运行 3 轮通过 |
| 快照清理后的墓碑补充验证 | `TestToolOperationWaitTimeoutAndRetirementMySQL` 单独复核通过；已删除结果时旧槽位/旧 ID 仍拒绝执行 |
| 第一阶段回归 | `TestWriteTools*` 352 个节点全部通过 |
| `go vet ./...`、`go build ./...` | 全部通过 |
| 相关 Go 文件 gofmt、`git diff --check` | 全部通过 |

重跑示例（在仓库根目录，DSN 必须由操作者提供测试凭据；测试会自行创建/删除独立数据库）：

```sh
export GOCACHE="$PWD/.local/cache/go-build"
export GOMODCACHE="$PWD/.local/cache/go-mod"
export GOTOOLCHAIN=local CGO_ENABLED=0 SHOPAGENT_RAG_LIVE=0
export SHOPAGENT_RAG_TEST_DSN='user:password@unix(/path/to/mysql.sock)/rag_phase1_test?parseTime=true&charset=utf8mb4'
.local/tools/go/bin/go -C backend test ./... -count=1
.local/tools/go/bin/go -C backend vet ./...
.local/tools/go/bin/go -C backend build ./...
```

本阶段数据库事务、唯一约束竞争、并发、回滚和快照恢复已经在隔离 MySQL 上验证，没有用 mock 替代这些验收项。实际 MySQL 网络断连造成的 COMMIT ACK 丢失、真实外部支付、业务库部署未验证/未执行，不能从上述测试推断它们已完成。

## 修改文件与后续六工具计划

主要新增：`backend/migrations/005_tool_operations.sql`、`backend/migrations/tool_operations.go`、`backend/src/domain/tool_operation.go`、`backend/src/store/tool_operations.go`、`backend/src/store/tool_operation_business.go`、`backend/src/store/tool_operations_mysql_test.go`、`backend/src/agent/tool_operations.go`、`backend/src/agent/tool_operation_mysql_test.go`、`backend/src/agent/tool_operation_mock_test.go`、本文件及 `docs/validation/tool-calling-phase2.json`。

修改：Store interface、MySQL 迁移/三个业务兼容入口/购物车快照读取；Agent tools、ReAct/快捷动作 trace、trace schema、工具说明；第一阶段合法调用测试的 Run 元数据。未修改第一阶段业务参数解码契约。

| 后续工具（本阶段未覆盖幂等） | 接入计划 |
| --- | --- |
| `update_cart_item` | 购物车项目标槽位；明确同轮连续修改与重试的修订语义；事务更新并保存完整 Cart |
| `delete_cart_item` | 购物车项目标；删除后仍重放原 Cart，不能因行已不存在失败 |
| `cancel_order` | 订单目标；取消、支付记录更新与完整 Order 快照同事务，复用首次取消结果 |
| `confirm_receipt` | 订单目标；状态更新与完整 Order 快照同事务，完成后重放成功 |
| `claim_coupon` | 优惠券目标；领取配额/库存扣减与 UserCoupon 快照同事务，处理限领唯一约束 |
| `create_product_review` | 订单项目标；评价插入与完整 Review 快照同事务，区分重试和新增/修改评价意图 |

跨 Run 自动意图推断、HTTP 普通购物车/支付接口的幂等协议、外部支付网关幂等/回调一致性、自动化结果归档清理均不在本阶段范围。
