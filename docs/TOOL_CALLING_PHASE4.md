# Tool Calling 第四阶段：11 个读工具严格参数契约

日期：2026-11-03。覆盖全部 11 个 Agent 读工具。保留九个写工具契约、幂等身份及历史快照读取；不修改 Obsidian 笔记，不执行业务库迁移或部署。

## 通用规则与限制依据

复用第一阶段严格解码能力：完整 UTF-8 JSON 对象，拒绝尾随数据、重复/未知字段（大小写敏感）、显式 null、错误类型及非法值。嵌套对象也检查重复/未知字段；错误路径为 `constraints.brands[0]` 等。所有字符串先去首尾空白再按 Unicode 字符数校验；默认值只用于允许缺失的字段。

limit 只接受 JSON 正整数字面量，不接受字符串、小数、指数、布尔；0、负值、超限与整数溢出直接报错。保留原默认值/上限，不再静默默认或截断。ID 最多 64 字符，来自各 ID 列 VARCHAR(64)；知识标题最多 256 字符，来自知识文档 title VARCHAR(256)；对象 key 最多 512 字符，来自 stored_files.object_key VARCHAR(512)。

新增的工具层体积限制：检索 query 最多 1024 字符；外部 image_url 最多 2048 字符；结构化数组每类最多 20 项，品牌最多 64 字符，词和类目名最多 128 字符（对应 products.brand/name 与 categories.name 的长度并控制检索/模型输入体积）。URL 限长是工具策略，不宣称为 HTTP 协议上限。数组空数组合法；非空元素须为去空白后非空的字符串。业务继续按原规则规范化/去重，不改变排序或相关性门槛。

## 11 工具完整契约

| 工具 | 参数、默认、范围及跨字段规则 |
| --- | --- |
| search_products | arguments 必须提供对象；query 必填字符串 1–1024；limit 可选 1–10，缺失 5；constraints、negative 可选对象，缺失为空对象。内部只能含 brands/terms/categories 可选字符串数组，缺失或 [] 为空，每类最多 20 项，元素分别 1–64/128/128 字符。rerank_model_enabled、llm_filter_enabled 为可选 boolean 指针，缺失沿用配置、false 为显式关闭 |
| search_image_products | 可省略 arguments 或用 {}；file_id、object_key、image_url 可选字符串，缺失或空字符串表示未指定，分别最多 64/512/2048；limit 可选 1–10，缺失 5。image_url 非空须为带 host 的 http(s) URL，或合法 /api/v1/files/file_... API 路径。所有显式字段先验证；归一化后至少有一个来源，或存在可用图片附件 |
| search_knowledge | arguments 必须提供对象；query 可选字符串 0–1024，缺失 ""；document_title 可选 0–256；document_id、product_id 可选 0–64，缺失 ""。limit 可选 1–8，缺失 3。query 和三个范围字段至少一个去空白后非空；空 query＋可靠范围继续合法。多个范围保持原有交集/歧义处理，不放宽资料来源 |
| get_cart | 无参数，只允许省略 arguments 或 {} |
| list_orders | 可省略 arguments 或 {}；status 可选字符串，缺失或空/空白字符串为不筛选；limit 可选 1–10，缺失 5。status 枚举见下文 |
| get_order | arguments 对象；order_id 必填字符串 1–64，无默认值 |
| preview_discount | 无参数，只允许省略 arguments 或 {} |
| list_coupons | 可省略 arguments 或 {}；limit 可选 1–20，缺失 5 |
| list_user_coupons | 可省略 arguments 或 {}；status 可选字符串，缺失或空/空白字符串为不筛选；limit 可选 1–20，缺失 5。status 枚举见下文 |
| list_promotions | 可省略 arguments 或 {}；merchant_id 可选字符串 0–64，缺失/空字符串表示平台与所有商家；limit 可选 1–20，缺失 5 |
| list_product_reviews | arguments 对象；product_id 必填字符串 1–64；limit 可选 1–20，缺失 5 |

订单查询枚举：`""`、`pending_payment`、`pending_ship`、`shipped`、`completed`、`canceled`、`closed_timeout`、`refund_requested`、`refunded`。依据是现有订单创建/过期路径、完整订单读模型及精确状态过滤；不复用 HTTP 状态变更白名单。

用户券查询枚举：`""`、`unused`、`used`、`expired`。保持对持久化状态的精确过滤：unused 来自领券，used 表示使用，expired 兼容已有/导入的过期标记。该读工具不根据 Coupon.EndAt 将仍标为 unused 的记录自动归类为 expired，也不接受属于券定义的 active/inactive 或支付状态。非空枚举大小写敏感。

## 图片来源与文档范围

图片先校验全部显式字段，即使该字段将被更高优先级来源遮蔽也不能非法。合法 API URL 在未提供 file_id 时归一化为 file_id；之后优先级为 file_id → object_key → 外部 image_url。只有所有显式来源都为空时才回退到首个含来源的 image 附件；附件 FileID 优先，缺失时兼容 AttachmentID 别名，以及 URL 中 API 文件路径。选中的附件来源也需满足类型/长度/URL 契约。参数通过前不创建图片向量依赖、不读取对象、不调用图片检索。

文档预处理顺序：原始 JSON 对象及字段类型/取值校验（暂缓至少一个查询/范围的跨字段要求）→ 应用可信用户文档标题、移除模型猜测的 document_id、保留 product_id 交集、标题同名 query 转为空 → 完整业务契约校验 → 检索。原始重复字段、类型错误、null、未知字段和非法值不能通过 map 重编码洗掉。缺少 arguments 或非法对象也不自动改造成合法文档查询。

## 入口、错误与内部调用兼容

- 11 个直接工具方法自身校验，executeTool 分派不提供跳过路径。get_cart、preview_discount 方法现在接收原始 arguments；所有现有调用方同步传递。
- 把原写工具的对象/标量解析移入公共 `tool_arguments.go`，读写共享同一个 JSON 合法性、重复/未知字段、null、类型及整数校验实现。写工具的业务契约、默认值和 root 错误 code/field/reason 语义不变；写工具标签校验保持原实现。嵌套对象通过同一解析器带路径前缀处理。
- 原始文档参数在 executeTool 内接受校验，再应用来自 ReAct 用户问题的可信标题。ReAct 不再提前用 map 重编码 arguments；工具 trace 保留 `arguments_raw`，避免数据库 JSON 规范化后无法排查原重复字段。
- 参数失败返回 `ok=false,error:{code,field,reason}`，不设置“健康 no_match”来掩盖失败。下一轮模型 observation、完整工具 observation、trace 顶层 error 与 output.error 都保留结构化错误。
- 图片向量/对象读取增加内部依赖注入 seam，仅供可控测试；生产仍使用原 Embedder/MinIO 实现。无外部图片服务测试请求。API 文件归一化仅检查 URL 的 path，不把普通图片 URL 的 query 参数中出现的 `/api/v1/files/...` 错当文件来源。
- 商品排序、否定约束过滤、相关性/挂品白名单、知识交集范围、原范围关键词零命中后的有限补读、证据预算与重复证据处理保持既有逻辑。

内部 `EvaluateProductSearch` 的 typed 请求现在用 `limit,omitempty`，Go 请求零值代表“未配置”，编码为缺失字段，由工具合法默认到 5。空 constraints/negative 对象、空数组、false 指针开关均可合法编码。负值或超限的非零 typed limit 仍拒绝。

新增保留原始 JSON 的 `EvaluateProductSearchArguments` 供 raw 调用方使用。HTTP 商品检索评测入口改用该方法，避免先解码到 int 后把模型/HTTP 显式 0、null、重复字段或错类型丢失再默认化；它们现在返回 HTTP 400，业务检索调用为 0。评测结果新增 ok、error、message，错误不再冒充正常空结果。HTTP 评测的原“非法 limit 改成 10 / 超过工具上限再截断”行为改为契约默认 5、上限 10、非法拒绝。其他普通 HTTP API 的参数契约不在本阶段范围。

## 回归与测试证据

先新增 TestReadTools 回归再改实现。首次回归失败，复现：非法 JSON/非对象仍调用查询、非法 limit 被默认化、嵌套 unknown/duplicate/null 未拒绝、未知状态仍查询，以及文档预处理把重复字段/类型错误/null/非对象洗成合法查询。

spy/mock 覆盖每个业务边界，并在非法输入后断言调用次数为 0：SearchProductsLimit、SearchKnowledgeByPlan、图片检索、GetStoredFile、图片 EmbedReader/EmbedSource、对象读取、购物车/订单/优惠/券/促销/评价查询及配置读取。订单 Store 查询内部可能清理过期数据，因此另外用隔离 MySQL 验证非法 list_orders/get_order 参数不会使到期订单/支付状态改变；合法修正后的查询才触发原清理逻辑。

| 验证 | 测试 |
| --- | --- |
| 11 工具非法 JSON、非对象、尾随数据、重复/未知字段、null；直接调用及分派均阻断业务 | TestReadToolsRejectMalformedArgumentsBeforeDependencies |
| 全部 limit 的 0/负值/溢出/null/错类型/小数/指数、超限及 1/最大值 | TestReadToolsRejectIllegalLimitsBeforeDependencies、TestReadToolsFieldPresenceTypesLengthsAndLimits |
| 字段缺失/null/类型/长度、嵌套对象/数组错误路径及数量/长度边界 | TestReadToolsFieldPresenceTypesLengthsAndLimits、TestReadToolsNestedObjectsAndArrayBounds |
| 合法空数组、false、标量字符串边界、无参数/默认分页、固定业务枚举 | TestReadToolsDefaultsMissingAndQueryEnums、TestReadToolsAcceptScalarStringBoundariesAndListDefaults、TestReadToolsEvaluationDefaultsFalseSwitchesAndRawRejection |
| 图片来源优先级、API URL、附件 FileID/AttachmentID 别名及非法字段不可回退 | TestReadToolsImageSourcesAndNoDependencyFallback |
| 可信文档覆盖前保留原始错误；空 query 范围查询、标题优先、产品交集 | TestReadToolsKnowledgeScopeValidationBeforeTrustedOverride、TestReadToolsTrustedDocumentOriginalErrorsReachModelAndTrace，及已有 scoped recovery/知识预算 MySQL 回归 |
| 11 工具 ReAct 错误回填→模型修正→合法查询仅执行一次，实际 RecordAgentTrace 边界保留错误 | TestReadToolsReactCorrectionObservationAndActualTrace |
| 订单非法参数不触发过期清理；错误实际持久化到 MySQL trace | TestReadToolsInvalidOrderArgumentsCannotExpireOrdersMySQL |
| HTTP 内部评测 raw 参数不洗错 | TestProductSearchEvaluationRetainsRawParameterErrors |
| 九写工具契约、幂等与旧三工具固定 v1 样本/历史指纹兼容 | 第一至三阶段全部既有测试 |

测试使用 `.local/tools/go/bin/go`（go1.27.3 darwin/arm64）、项目 Go 缓存、GOTOOLCHAIN=local、CGO_ENABLED=0。真实模型显式设置 SHOPAGENT_RAG_LIVE=0。数据库测试使用原 internal/ragtest 隔离 fixture：仅显式测试 DSN、rag_phase1_test_* 独立数据库，创建/清理由 fixture 管理；未选择或写入业务库，没有执行部署或业务库迁移。

| 最终检查 | 结果 |
| --- | --- |
| `go test ./... -count=1 -json`，包含隔离 MySQL 回归 | 7 个有测试的包通过，1198 个测试节点通过（含子测试）；仅 1 个真实模型测试 TestKnowledgeLiveGeneration 跳过，12 个包无测试文件 |
| 本阶段新增 | 15 组、594 个测试节点全部通过 |
| 第一阶段契约回归 | 352 个节点通过 |
| 第二阶段原有测试 | 18 个节点通过 |
| 第三阶段测试及固定历史兼容 | 68 个节点通过 |
| `go vet ./...`、`go build ./...` | 全部通过 |
| 相关 Go 文件 gofmt、`git diff --check` | 全部通过 |

可机器读取的契约、分组统计、业务依赖阻断证据、原幂等源码/固定样本未变校验和记录在 [tool-calling-phase4.json](validation/tool-calling-phase4.json)。

重跑方式（仓库根目录；由操作者提供测试凭据，不加载业务 .env.local）：

```sh
export GOCACHE="$PWD/.local/cache/go-build"
export GOMODCACHE="$PWD/.local/cache/go-mod"
export GOTOOLCHAIN=local CGO_ENABLED=0 SHOPAGENT_RAG_LIVE=0
export SHOPAGENT_RAG_TEST_DSN='user:password@unix(/path/to/mysql.sock)/rag_phase1_test?parseTime=true&charset=utf8mb4'
.local/tools/go/bin/go -C backend test ./... -count=1
.local/tools/go/bin/go -C backend vet ./...
.local/tools/go/bin/go -C backend build ./...
```

## 修改文件及原笔记结论

新增：公共解析器 tool_arguments.go、read_tool_arguments.go、image_tool_dependencies.go；四个 Agent 读工具测试文件、HTTP 评测参数测试、本说明与验证 JSON。

修改：write_tool_arguments.go 的公共解析提取（不改写契约）；tools.go 的 11 工具与内部评测入口；runtime.go 的图片测试依赖 seam；document_source.go 与其测试；react.go 的可信标题元数据/原始参数 trace；tool_policy.go 的读工具说明；httpapi/server.go 的原始评测参数入口。持久化操作请求、业务事务实现、两张操作表迁移及固定 v1 样本字节不变。

**原笔记的两项改进在 Agent 实现范围已齐备**：20 个工具（11 读＋9 写）都有严格参数校验；九个写工具均通过持久化操作身份、唯一键竞争、业务与结果同事务及完整成功结果重放接入幂等，前三阶段隔离 MySQL 验收保持通过。这一结论限于当前已定义的身份边界：同 Run/目标重试复用，新用户消息/Run 为新业务意图，同槽位改变首次合法请求返回冲突。

继续单列的边界：

- **普通 HTTP 幂等**：旧 HTTP 业务方法可共用本地事务，但没有普遍的 operation_id/重放协议，本阶段评测参数修复不等于普通 HTTP 写入幂等已完成。
- **真实 COMMIT ACK 丢失**：已验证真实事务提交后响应丢失、原 ID 恢复和不确定提交的保守处理；没有实际断开 MySQL 网络制造 COMMIT ACK 丢失，不声称该网络故障场景已验收。
- **外部支付**：当前为本地 mock_balance；真实网关请求幂等、回调、对账和跨系统一致性未覆盖。
- **真实外部服务/部署**：本阶段没有调用真实模型或外部图片服务，也没有运行线上进程故障演练、业务库迁移或部署。参数后的检索服务质量/可用性仍由现有检索逻辑与独立评测负责。
