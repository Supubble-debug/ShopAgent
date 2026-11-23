# 写工具参数契约（第一阶段）

本阶段覆盖九个 Agent 写工具，按当前工作区的业务和 `backend/migrations/001_mysql_schema.sql` 定义参数边界。校验失败不得调用对应 Store 业务方法；原有商品白名单、账号归属、库存、订单状态和评价唯一性仍由原有流程/Store 约束。未实施操作级持久化幂等。

## 通用规则

- `arguments` 必须是一个完整 JSON 对象，拒绝非法 JSON、尾随数据、非对象、重复字段、未知字段（大小写敏感）。只有 `checkout` 允许省略整个 `arguments`；空白文本不算省略。
- 所有已声明字段均不接受显式 `null`。缺失、null、类型错误、非法值分别报错。只在字段缺失且契约允许时应用默认值，不将非法输入纠正为默认值。
- 字符串去除首尾空白后校验；字符长度按 Unicode 字符数计算，另有字节限制的内容除外。ID 为非空字符串，最多 64 字符（对应各表的 `VARCHAR(64)`），不增加现有业务没有要求的 ID 前缀规则。
- 整数必须使用 JSON 整数写法，不接受字符串、布尔、小数或指数形式。数量为 `1..2147483647`，对应购物车 `quantity INT` 的正值范围；不另设任意购买上限。累加加购可能超过已有行/库存限制，仍需 Store 执行业务约束。
- 错误格式为 observation 顶层 `error: {code, field, reason}`，`ok=false`。根参数或跨字段错误的 `field` 为 `$`，数组元素为 `tags[0]` 等；返回第一个错误。结构错误优先，其次按下表字段顺序校验。
- `code`：`invalid_json`、`expected_object`、`missing_field`、`null_not_allowed`、`invalid_type`、`invalid_value`、`unknown_field`、`duplicate_field`。错误同时进入模型 observation 和工具 trace，`reason` 提供可修正的要求。

## 各工具字段（未列出的字段一律拒绝）

| 工具 | 参数（按校验顺序） |
| --- | --- |
| `add_cart_item` | `product_id` 必填 ID；`sku_id` 可选字符串，0–64 字符，缺失默认 `""`（保留 Store 选择默认 SKU 的行为）；`quantity` 可选正整数，缺失默认 `1` |
| `update_cart_item` | `cart_item_id` 必填 ID；`quantity` 可选正整数，无默认值；`selected` 可选 boolean，无默认值。后两者至少提供一个；`false` 是有效更新。即使另一个更新字段合法，非法字段仍导致整个调用失败 |
| `delete_cart_item` | `cart_item_id` 必填 ID |
| `checkout` | 无字段，仅接受省略 `arguments` 或 `{}`；显式 `null`、其他值和任何字段均拒绝。兼容 `non_guide_actions` 快捷结算省略参数的现状 |
| `pay_order` | `order_id` 必填 ID；`method` 可选字符串，缺失默认规范值 `mock_balance`；仅接受 `mock_balance` 和历史提示词值 `mock`，后者在进入 Store 前归一化为 `mock_balance`。空字符串、其他值拒绝；大小写敏感 |
| `cancel_order` | `order_id` 必填 ID；`reason` 可选字符串，1–256 字符，缺失默认 `用户取消`，对应 Store 现有默认语义和 `orders.cancel_reason VARCHAR(256)`；显式空白或超长输入拒绝，不再静默默认或截断 |
| `confirm_receipt` | `order_id` 必填 ID |
| `claim_coupon` | `coupon_id` 必填 ID |
| `create_product_review` | `order_id`、`order_item_id` 必填 ID；`rating` 必填整数 `1..5`（Store 现有评分要求）；`content` 必填非空字符串，去空白后最多 65,535 UTF-8 字节（MySQL `TEXT` 容量）；`tags` 可选字符串数组，缺失默认 `[]`，最多 20 项，每项去空白后 1–64 字符 |

标签数量/长度是本阶段新增的工具层输入限制：数据库 JSON 列没有适合用户评价的条目边界，采用最多 20 个短标签、每个 64 字符以限制模型生成的数组和标签体积。这是工具层的短标签策略，不是数据库硬约束。内容不另加任意字符上限，按 TEXT 实际字节容量约束；超长输入直接报错，不截断。

## 入口与阶段边界

ReAct 和快捷动作均通过 `executeTool` 分派；每个可直接调用的写工具方法内部执行同一契约解码，确保无法通过直接调用绕过校验。`checkout` 方法也接收原始参数并在任何购物车查询/业务调用前校验。

操作级幂等留待下一阶段：稳定 `operation_id`、唯一键抢占、请求指纹冲突检测、业务变更与成功结果同事务提交、并发等待/复用、响应丢失后的重试和保留期语义。本阶段的校验不解决合法加购重试累加、结算/支付成功后重试无法复用原结果等问题。

## 实施与验证记录（2026-11-03）

本次修改文件：

| 文件 | 本次改动 |
| --- | --- |
| `backend/src/agent/write_tool_arguments.go`（新增） | 九个写工具共用的严格解码、字段校验、默认值和支付方式归一化、结构化参数错误 |
| `backend/src/agent/tools.go` | 九个写方法内部前置校验；checkout 接收原始参数；observation 和模型压缩 JSON 保留 error |
| `backend/src/agent/tool_policy.go` | 同步九个写工具的说明，声明未知字段/null/默认值/范围规则和错误纠正方式 |
| `backend/src/agent/react.go` | ReAct 工具 trace 顶层携带结构化 error |
| `backend/src/agent/non_guide_actions.go` | 快捷动作 trace 顶层携带结构化 error，继续通过 executeTool 执行 |
| `backend/src/agent/trace_schema.go` | trace 的 output 区保留结构化 error |
| `backend/src/agent/write_tool_validation_test.go`（新增） | spy Store 参数矩阵、直接调用/分派、缺失与默认值、selected=false、正反边界 |
| `backend/src/agent/write_tool_entrypoints_test.go`（新增） | 九工具真实 ReAct 循环的错误回填/trace/修正重试；现代及旧版意图的快捷动作回归 |
| `docs/TOOL_CALLING_PHASE1.md`（新增） | 参数契约、约束依据、兼容性、验证和下一阶段范围 |

先增加回归测试，再修改实现。首次运行 `TestWriteTools` 失败，复现未知字段仍调用业务方法、非法 checkout 参数仍创建订单、非法加购数量/类型/null 未被严格拒绝，以及 observation 缺少结构化错误。测试全部使用 spy Store，没有真实加购、支付等业务写入。

最终使用项目 `.local/tools/go/bin/go`（`go1.27.3 darwin/arm64`）、`.local/cache/go-build` 和 `.local/cache/go-mod`，设置 `GOTOOLCHAIN=local`、`CGO_ENABLED=0`。全量测试显式设置 `SHOPAGENT_RAG_LIVE=0 SHOPAGENT_RAG_TEST_DSN=`，不加载 `.env.local`，不连接真实模型或业务数据库。

| 检查 | 结果 |
| --- | --- |
| `go test -C backend ./... -count=1 -json` | 7 个有测试的包通过；481 个测试节点通过，38 个跳过（统计包含子测试），11 个包无测试文件 |
| 新增 `TestWriteTools*` | 9 组测试，共 352 个测试节点通过（含子测试）；非法输入对应 Store 业务调用为 0；九工具错误进入下一轮模型请求及实际记录的 trace；修正后仅执行一次 |
| `go vet -C backend ./...` | 通过 |
| `go build -C backend ./...` | 通过 |
| `git diff --check`、相关文件 gofmt 检查 | 通过 |

38 个跳过节点属于需要显式 DSN 的 MySQL 集成测试或真实模型测试；本次未运行。首次全量测试受到沙箱本机临时端口限制，随后在获准的沙箱外运行通过；未改动现有 httptest 测试来回避限制。ReAct 新测试使用内存 HTTP transport，无真实模型网络请求。

兼容性变化：此前会忽略/部分解码的输入现在整体拒绝；未知或重复字段、显式 null、错类型、非对象和尾随数据不再容忍；空更新拒绝；数量不再将非法值改为 1；取消原因不再对显式空白默认或对超长内容截断；评价前置校验评分、内容和标签。合法缺失默认值、空 sku_id、selected=false、快捷加购、快捷结算的省略参数均保留。旧支付值 mock 继续接受，但 Store 统一收到 mock_balance；不会改写历史支付记录。

保留已有未提交修改；本次没有修改 Store 实现、迁移或 Obsidian 笔记，没有增加持久化幂等机制。
