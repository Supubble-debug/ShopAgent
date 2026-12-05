# Tool Calling 第三阶段：九个 Agent 写工具全部接入持久化幂等

实施日期：2026-11-03。本阶段将 `update_cart_item`、`delete_cart_item`、`cancel_order`、`confirm_receipt`、`claim_coupon`、`create_product_review` 接入第二阶段操作框架。加上原三个工具，**九个 Agent 写工具全部接入**。保留第一阶段参数契约、第二阶段身份规则与已有未提交修改；没有修改 Obsidian 笔记，没有执行业务库迁移、部署或真实支付。

## 参数、规范化与身份

第一阶段参数解码器 `write_tool_arguments.go` 未修改。仍区分缺失、null、类型错误和非法值；拒绝未知/重复字段、非法 JSON、非对象和空更新，且在绑定操作身份前完成校验。

ID 均为去除首尾空白后的非空字符串，最多 64 个 Unicode 字符。数量是 JSON 整数 `1..2147483647`，不接受小数、指数或数字字符串。以下槽位均加上 `(account_id, run_id, tool)`，采用 JSON 编码的目标数组，不使用请求指纹代替操作身份。

| 新接入工具 | 业务参数契约 | 目标槽位/规范化请求 |
| --- | --- | --- |
| `update_cart_item` | 必填 cart_item_id；quantity/selected 至少一个；quantity 为正整数，selected 为 boolean，false 有效。两字段均无默认值 | `[cart_item_id]`；请求只包含实际提供的 quantity/selected，指针保留存在性。省略 quantity 与显式 quantity=当前值不同，同槽位补字段也冲突 |
| `delete_cart_item` | 必填 cart_item_id | `[cart_item_id]`；只编码该字段 |
| `cancel_order` | 必填 order_id；reason 可选，去空白后 1–256 字符，仅缺失时默认“用户取消” | `[order_id]`；请求始终编码规范化 reason，省略与显式“用户取消”相同 |
| `confirm_receipt` | 必填 order_id | `[order_id]`；只编码该字段 |
| `claim_coupon` | 必填 coupon_id | `[coupon_id]`；新 Run 为新操作，实际能否再次领取由库存、有效期及 per_user_limit 决定 |
| `create_product_review` | order_id、order_item_id、rating、content 必填；rating 为整数 1–5；content 去空白后非空且不超过 65,535 UTF-8 字节；tags 可选，缺失默认 []，最多 20 项，每项去空白后 1–64 字符 | `[order_id, order_item_id]`；始终编码 rating、content、tags；缺失 tags 与显式 [] 相同，标签顺序保留 |

同 Run、同工具、同槽位只绑定首次合法规范化请求：相同请求复用原 operation_id 和首次成功快照；请求不同返回 `operation_conflict`，不自动换 ID，不引入隐式修订。非法参数尚未绑定身份，可以修正后重提；业务失败则保留原身份/请求绑定，仅允许原请求重试。修改同轮已绑定的合法更新内容需要新的用户消息/Run。

继续由服务端生成并提前持久化 operation_id；自动重试和重复提议沿用原 Run/目标。新用户消息/Run 表示新操作，不跨 Run 按参数永久去重。消息网络重试需要稳定的 client_message_id/Run；本阶段不推断不同 Run 是否为同一语义请求。

operation_id 仍是执行元数据，未加入业务 arguments 或模型协议。九个工具的直接方法和 executeTool 都进入同一持久化边界；无内部账号/Run 上下文返回 `operation_identity_invalid`。Agent 没有调用旧非幂等 Store 写入口的回退路径。

## 框架与事务边界

复用 `agent_tool_operations`、`agent_tool_operation_results` 两张表，**没有新增或修改数据库迁移**。保留唯一键竞争、身份校验、事务内结果保存和结果重放的原框架，只扩展规范化请求、业务分派及快照字段。

共同流程：参数校验/规范化 → 服务端账号/Run 检查 → 持久化/恢复身份及请求绑定 → BeginTx → INSERT 执行记录竞争唯一键 → 新执行者完成事务业务并保存版本化完整快照 → 同事务 Commit。duplicate INSERT 的共享锁读恢复首次结果，发生在依赖当前业务状态的检查之前。

身份表在业务前单独提交，失败保留绑定；业务事务回滚全部业务变更及执行/结果记录，不把残留身份当作成功。下表业务步骤全部使用接受同一个 `*sql.Tx` 的实现，无嵌套事务或通过 s.db 的事务外业务写入。

| 工具 | 事务内实现与保护 | 成功快照 |
| --- | --- | --- |
| 修改购物车 | `updateCartItemTx` 先按账号锁定购物车行，确认存在及归属；比较提供字段与当前值，仅真实变化时 UPDATE。合法无变化成功，且不改 updated_at；不再把 RowsAffected=0 当作不存在 | 完整 Cart；修改与事务内购物车读取、快照保存同事务 |
| 删除购物车 | `deleteCartItemTx` 按账号锁行、DELETE、读取剩余购物车 | 完整 Cart；原行删除后重试也重放原成功结果 |
| 取消订单 | `cancelOrderTx` 锁订单并验证归属、pending_payment 与截止时间；更新订单为 canceled、更新唯一 pending 支付记录为 failed，检查 SQL 错误及更新数，再读取完整订单 | 完整 Order，包含订单项/金额/时间/取消原因；支付更新失败会回滚订单变化 |
| 确认收货 | `confirmReceiptTx` 锁订单，校验账号及 shipped，设置 completed 和完成时间，事务内读取订单 | 完整 Order |
| 领券 | `claimCouponTx` 锁券行后检查当前有效期、状态、总库存；**当前锁定读**统计用户所有领取记录，插入 user_coupons、增加 claimed_count，事务内 JOIN 读取完整 UserCoupon | 完整 UserCoupon 及 Coupon 定义/计数；首次状态 unused，不依赖之后是否核销 |
| 评价 | `createProductReviewTx` 锁定订单项/订单，校验归属及 completed；INSERT 评价并受订单项唯一键约束，事务内读取完整 Review | 完整 Review，包含标签、状态、昵称、回复及时间；不同操作遇到已有评价是业务失败，不能冒充本次成功 |

领券限领不能使用事务早期建立的普通 REPEATABLE READ 快照：操作身份读取发生在券锁之前，等锁期间可能已有其他操作提交领取。本实现使用 `SELECT user_coupon_id ... FOR UPDATE` 的当前读，避免旧快照导致超领；同一券行锁同时串行化库存和每人限领决策。

支付和取消的截止时间都在取得订单行锁之后判断，避免排队等待跨过 deadline 后仍按等待前时间执行。支付请求编码、槽位和历史指纹不变。Agent 取消/确认收货不在幂等重放前运行过期清理；新取消执行在锁内拒绝过期订单，过期状态继续由已有清理路径收敛。

六个旧 HTTP Store 方法保留签名，改为各自开事务后调用相同业务实现；HTTP 的取消/确认入口保留既有过期清理，取消原因继续沿用默认/截断兼容行为。HTTP 更新的空/非正数量兼容行为仅留在旧 HTTP wrapper，Agent 始终按第一阶段严格契约校验。HTTP 普通写请求没有 operation_id 协议，因此不获得 Agent 的操作级结果重放保证。

## 历史兼容与快照

`ToolWriteRequest` 新增字段不会整体序列化进旧工具请求。原三个工具继续使用第二阶段原来的独立结构及字段顺序：

| 旧工具 | 保持不变的规范化 JSON | 槽位 |
| --- | --- | --- |
| add_cart_item | `{"product_id":"...","sku_id":"","quantity":1}` | `[product_id, sku_id]` |
| checkout | `{}` | `"selected_cart"` |
| pay_order | `{"order_id":"...","method":"mock_balance"}` | `[order_id]` |

在修改实现前，用**当时未修改的第二阶段代码**在隔离 MySQL 中实际执行三个工具，捕获请求原文、SHA-256、目标槽位、operation_id 和数据库版本 1 成功快照，保存为：

`backend/src/store/testdata/tool_operation_phase2_v1.json`

捕获用临时测试已删除，固定样本不从当前编码器自动再生。`TestPhase3Phase2HistoricalRequestsAndSnapshotsMySQL` 校验三个请求编码/槽位/指纹逐字节不变，并将原记录装入没有对应购物车/订单/支付业务行的新隔离库；新 Store 仍能重放原始 v1 快照，没有创建新的业务行。

`ToolOperationSnapshot` 继续使用版本 1，新增可选 `user_coupon`、`review` 字段；旧 Cart/Orders/Payment 字段与读取方式不变。新工具按工具名解释扩展字段，所有旧 v1 样本继续可读。持久化的是独立领域快照，不是丢失 Cart/Orders 的 `toolObservation` JSON。

首次执行和重放都从保存的领域快照恢复模型 Result 与 Cart/Orders 展示，不重新查询当前状态冒充原结果。新工具的必要快照结构及关键业务字段在保存前和读取时校验；未知版本、空快照、缺少关键字段或错误字段类型返回 `operation_result_unavailable`，失败关闭，不重新执行业务。旧三个工具保留其版本 1 读取契约。

已验证：修改后的购物车行删除、删除后又添加新购物车行、取消/确认后的订单状态变化、优惠券使用、评价由管理端改内容/隐藏/回复之后，原操作仍返回首次完整快照。

## 可观测性、等待、保留期

九个工具统一保留 observation.operation 和实际 trace 中的 operation_id、state、claim_duration_ms；trace output、完整 observation 与 observation_json 也携带同样元数据。state 沿用 executed/replayed/conflict/waiting/uncertain/expired/failed。结构化错误仍包含 code、field、reason，身份错误 field 为 operation_id。

六工具的真实 ReAct 测试覆盖非法参数反馈到下一轮模型、执行后重提返回首次结果、提交后响应丢失时 uncertain 反馈及原 ID 恢复。另用真实 MySQL 未提交的执行记录制造唯一键等待，验证调用方超时后 waiting trace 仍写入数据库，释放锁后可以使用同一身份执行。

等待/超时及不确定提交沿用第二阶段：业务事务最多 5 秒，调用方更短 deadline 优先；唯一键等待超时返回 operation_waiting；Commit 错误保守返回 operation_commit_unknown，必须原 ID 恢复。业务阶段失败回滚业务和执行记录。没有通过换参数/ID来自动重试失败操作。

身份、请求及成功结果无限期保留，没有自动 TTL 或清理任务。未来若清理结果，须先退役并永久保留身份/槽位墓碑；旧 ID/槽位返回 operation_expired，不得静默重新执行。沿用第二阶段墓碑与未知显式 ID 拒绝逻辑。

## 验证方式与证据

先增加 `TestPhase3SixToolsRequirePersistentReplayMySQL`，再修改实现。初次回归六工具全部失败：成功结果没有 operation 元数据；删除/取消/收货/评价的重试失败；领券重复提议再次领取；无变化购物车更新因 RowsAffected=0 被误判失败。

所有事务、唯一键竞争、并发、回滚及历史数据重放验收都使用真实隔离 MySQL，未用 mock 替代。使用已有 internal/ragtest：显式测试 DSN、数据库名前缀 rag_phase1_test、每个 fixture 新建带时间戳库并在结束时清理。本次测试只在隔离库写入，未对业务库运行迁移或业务写操作。

| 验收点 | 测试证据 |
| --- | --- |
| 六工具串行及各自 8 路并发，业务实现只运行一次、只提交一条执行结果 | `TestPhase3SixToolSerialAndEightWayConcurrencyMySQL`；真实 SQL 状态、执行记录及 after_business 计数共同验证 |
| 业务后/结果前故障整体回滚，提交后响应丢失，新 Store 恢复 | `TestPhase3SixToolRollbackLostResponseAndChangedStateMySQL`；比较购物车、商品/SKU 库存、订单/订单项/支付、券/用户券、评价全部业务列，含生成 ID 和时间 |
| 新 Runtime/Store 恢复首次模型结果和 Cart/Orders | `TestPhase3SixToolsRequirePersistentReplayMySQL` |
| 无上下文直接调用拒绝、非法参数不绑定身份、同 ID 不同工具/请求冲突、默认值等价 | `TestPhase3SixToolDirectContextInvalidInputAndExplicitConflictMySQL` |
| false、合法无变化、字段存在性冲突及归属失败 | `TestPhase3PresenceConflictsNoOpOwnershipAndDefaultsMySQL`、Agent 参数与真实 conflict trace 测试 |
| 不同合法操作 ID 并发领券不超总库存/每人限领，评价唯一约束不被突破 | `TestPhase3DifferentOperationCouponLimitsAndReviewUniquenessMySQL`；8 个不同 Run/ID 竞争，总库存案例提交 3 次、限领案例提交 2 次、评价提交 1 次 |
| 新 Run 领券可再次成功，评价另一操作失败而不冒充首次评价 | `TestPhase3PresenceConflictsNoOpOwnershipAndDefaultsMySQL` |
| 同订单支付/取消竞争，订单与支付状态一致 | `TestPhase3PaymentCancellationRaceMySQL`，6 轮竞争 |
| 修改/删除与结算竞争，库存、购物车、订单及成功快照一致 | `TestPhase3CartMutationCheckoutRaceMySQL`，每类 6 轮竞争 |
| 取消的支付 SQL 错误不得忽略 | `TestPhase3CancellationPaymentFailureRollsBackMySQL`；隔离库触发器注入真实 SQL 异常，Agent 事务和 HTTP wrapper 均完整回滚 |
| 等待锁期间越过截止时间，支付/取消均拒绝 | `TestPhase3PaymentCancellationDeadlineAfterLockMySQL`；按 DATETIME(0) 实际存储精度等待 |
| 六工具 ReAct 模型错误回填/重放/uncertain 与真实 trace | `TestPhase3SixToolReactModelErrorsReplayAndUncertainTraceMySQL`；模型 transport 仅为本地内存协议响应，业务使用真实 Store/MySQL |
| 六工具 waiting trace、原身份恢复 | `TestPhase3SixToolWaitingTraceAndRecoveryMySQL`；用真实未提交的唯一键记录阻塞，未伪造锁等待错误 |
| 旧工具历史请求/指纹/槽位/v1 快照，未知版本及损坏快照失败关闭 | 固定历史样本测试、六工具故障/状态变化测试及第二阶段原有测试 |
| 第一阶段全部参数契约 | 保留 TestWriteTools* 回归；仅扩充测试 Store wiring 边界以支持六工具 |

最终测试结果、测试名、代码校验和及未覆盖项写入 [tool-calling-phase3.json](validation/tool-calling-phase3.json)。

| 最终检查 | 结果 |
| --- | --- |
| 项目 Go 工具链 | `.local/tools/go/bin/go`，go1.27.3 darwin/arm64；使用项目 Go 缓存，GOTOOLCHAIN=local、CGO_ENABLED=0 |
| MySQL | 8.4.13，本机 Unix socket；全部数据库幂等验收使用隔离 fixture，未跳过这些验收 |
| 后端全量 `go test ./... -count=1 -json` | 7 个有测试的包通过，604 个测试节点通过（含子测试）；仅 1 个真实模型测试 TestKnowledgeLiveGeneration 跳过，12 个包无测试文件 |
| 第三阶段 MySQL 测试 | 14 组、68 个测试节点全部通过 |
| 第一阶段参数回归 | 352 个节点全部通过 |
| 第二阶段原测试回归 | 18 个节点全部通过 |
| 关键竞争子集 | 六工具 8 路并发、不同 ID 限领/评价竞争、锁后截止时间测试连续 3 轮通过 |
| `go vet ./...`、`go build ./...` | 全部通过 |
| 相关 Go 文件 gofmt、`git diff --check` | 全部通过 |

重跑方式（在仓库根目录，测试凭据由操作者提供，不加载业务 `.env.local`）：

```sh
export GOCACHE="$PWD/.local/cache/go-build"
export GOMODCACHE="$PWD/.local/cache/go-mod"
export GOTOOLCHAIN=local CGO_ENABLED=0 SHOPAGENT_RAG_LIVE=0
export SHOPAGENT_RAG_TEST_DSN='user:password@unix(/path/to/mysql.sock)/rag_phase1_test?parseTime=true&charset=utf8mb4'
.local/tools/go/bin/go -C backend test ./... -count=1
.local/tools/go/bin/go -C backend vet ./...
.local/tools/go/bin/go -C backend build ./...
```

## 代码改动与边界

修改领域请求/快照、Store 执行分派与快照校验、六个旧 HTTP 事务 wrapper、Agent 六个写方法与统一快照重建、工具说明及测试 wiring。新增事务业务实现 `tool_operation_extended_business.go`、历史样本及历史兼容测试、Store 六工具/跨操作竞争测试、Agent 六工具入口/模型/trace 测试、本说明和验证 JSON。原两张操作表、第一阶段参数解码器及第二阶段身份分配规则未改变。

九个写工具已全部接入；以下边界尚未覆盖：

- **读工具参数校验**：尚未将第一阶段的严格校验扩展到全部读工具，部分旧读工具仍沿用原有解码/默认/截断逻辑。
- **普通 HTTP 幂等**：HTTP wrapper 的本地业务事务已共用，但普通 HTTP 写请求还没有服务端 operation_id/重放协议。
- **真实 COMMIT ACK 丢失**：已验证真实事务提交后响应被丢弃的恢复、Commit 错误保守处理和持久化重放；没有实际断开 MySQL 网络制造 COMMIT ACK 丢失，不声称该网络场景已验收。
- **外部支付**：仍为本地 mock_balance，不涉及真实支付网关请求幂等、回调、对账或跨系统事务。
- **部署/迁移**：本阶段无新增迁移，也没有对业务库执行迁移、部署或重启服务。进程重建通过新 Runtime/Store 实例验证，没有执行线上进程故障演练。
