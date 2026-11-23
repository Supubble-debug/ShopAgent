# 加购目标解析修复与验证（2026-11-07）

本次只修改 Agent 确定性加购入口并新增目标解析模块与测试；保留工作区其他修改。不部署、不重启服务、不发布 Prompt，不调用真实模型、不重放真实加购请求。真实记录只读；写入验证仅使用替身或自动删除的 `rag_phase1_test_*` 数据库。

## 核对结果与根因

修复前源码在本轮没有 `p_...` ID 时，会对带历史的整个 effective query 提取 ID，再以该集合的长度判断是否有多个操作目标。历史候选尚未经过用户选择，就被当成操作集合。于是单目标“两台14寸 pro”被当成多目标的数量歧义；没有明确数量时，旧逻辑还可能把所有历史候选各加一件。

只读核对了 A 的两个 run、B 的 run、C 的推荐及两个加购 run。五个加购回答都包含“数量无法可靠对应多个商品”。C 的持久化 `product_card`/`segments` 顺序为：

1. `p_digital_020` Air 13 英寸
2. `p_digital_006` Pro 14 英寸 M5
3. `p_dummyjson_078` Pro 14 英寸深空灰
4. `p_digital_012` Pro 16 英寸 M5 Pro

该轮搜索工具的返回顺序却是 `p_dummyjson_078, p_digital_020, p_digital_006, p_digital_012`，因此不能用检索顺序解释序号。

证据：

- [原始记录与工具 trace](validation/cart-target-resolution/original-records.jsonl)
- [当时只读商品/SKU核对](validation/cart-target-resolution/original-catalog.jsonl)
- [修复前失败断言](validation/cart-target-resolution/before-tests.txt)：包含错误拦截以及无明确数量时误写四个候选的替身证据。
- [修复前后对照](validation/cart-target-resolution/comparison.json)

## 入口与修改范围

| 入口 | 原有行为与本次处理 |
| --- | --- |
| 终端 `/add` → `POST /cart/items` | 显式商品、可选 SKU、数量；HTTP 与 Store 实现不改，隔离 HTTP/SQL 验证保留。 |
| 商品卡片 → `POST /cart/items` | 卡片传商品/SKU和数量；实现不改，同一隔离回归检查实际写入。 |
| `Runtime.Stream` → `runNonGuideAction` → `runFastCartAdd` | 本次修复处；明确正向加购及有效待澄清选择进入目标解析，防止路由到自由回答后猜目标。 |
| ReAct `add_cart_item` → `executeTool` → `executeCoreWrite` | 工具参数、业务及幂等实现不改；保留严格参数与 ExpectedAddQuantity 相关测试。正常 Stream 中明确自然语言加购先由确定性入口处理。 |

生产文件：

- `backend/src/agent/cart_add_target.go`：来源、展示顺序、选择、数量映射、pending、商品/SKU预检和 trace。
- `backend/src/agent/non_guide_actions.go`：接入解析结果；只遍历选中目标；写前检查取消；沿用原工具执行、幂等、购物车卡片、优惠提示和成功结果文案。

测试文件：`cart_add_target_test.go`、`cart_add_target_runtime_test.go`、`cart_add_target_mysql_test.go`、`httpapi/cart_add_compatibility_test.go`；现有 `fast_cart_quantity_test.go` 和 `write_tool_entrypoints_test.go` 补充可靠目录替身。原来只靠拼接的“历史商品 ID”授权的测试改为显式当前 ID，新的历史测试使用真实类型的来源与持久化展示。

`runNonGuideAction` 的唯一生产调用方是 `Runtime.Stream`；`runFastCartAdd` 的生产调用来自该函数的加购分支。对这些入口的直接单测、Runtime与SQL衔接均已回归。

没有修改共享数量解析、工具契约、Store接口、数据库迁移、HTTP业务入口、推荐检索、记忆、商品排除、事件正文保护、订单、结算或支付实现。`cart_add_quantity.go` 与修改前副本 SHA256 一致。其生产调用方现在为 ReAct 和新的 `cartTargetQuantity` 包装；包装只遮蔽明确的金额句式（如“售价1370块钱”），继续用原解析器检查数量，不放宽整数、范围、多数量或上限规则。

## 最终处理顺序与职责

1. 先检查当前原话中的正向加购授权。否定、疑问、条件、举例、转述及历史叙述不能仅凭出现 ID 触发写入。澄清续接还须验证后台 pending trace 和窗口内的原始加购消息。
2. 从现有会话来源取候选，重新核对持久化 run 的账号、会话、消息、完成状态及时间范围。保持原 24 小时/最近 5 轮配置；不能拿生成摘要、工具内部 ID 列表或助手文字充当操作授权。
3. 读取已保存的展示 `segments` 中 `product_card` 顺序；没有 segments 时才读结构化卡片 `blocks`。保存来源消息、run、列表和展示位置。检索结果、数据库 SKU 顺序和泛化 `ProductIDs` 不用于推荐序号。
4. 解析本轮选择：当前显式 ID、展示序号、名称及必要规格。做大小写、空白和“寸/英寸”等归一化；名称和规格需匹配可靠候选及当前商品/SKU数据。不会选第一条模糊匹配，也不把候选全集当作目标。
5. 独立提取已知数量用于澄清；只有目标确认后才建立数量映射。单目标默认 1；明确“两台”为新增 2。“各两台”和“总共两台”不同；多个显式选中目标没有可靠分配关系时阻塞。尺寸、型号、内存、存储、价格、序号不当作购买件数。
6. 对全部目标预检商品存在、可售、库存、SKU归属与规格。自然选择优先使用用户看到的 SKU；明确规格可以选择相符的唯一 SKU，不能凭数据库排序挑一个变体。缺失或多义规格要求澄清。显式 ID 的旧空 SKU 操作槽保留，同时预检旧逻辑实际会选择的 SKU，以免改变既有重试身份。
7. 全部预检通过后调用原 `executeTool` 和持久化操作机制。以原 `account/run + canonical request` 保证重放；同一 run 已解析的目标、SKU、数量变化会阻塞，不新建另一个 SKU 操作槽。不同用户请求仍有各自 run。最终“已加入”只来自工具成功观察。

目标歧义时 trace 保存候选与已知数量，回答给出具体名称/规格选项。后续只回复“第四款”、名称或已询问的规格（如“蓝色”），会沿来源回到推荐列表；无卡片的澄清回合不丢列表或数量。原始授权/候选不再处于窗口、来源不合法或缺失时不能执行。新的明确目标或数量优先。

本模块全部使用确定性规则，没有新增模型角色、模型调用或接口参数。已有模型负责原来的记忆选择、路由和进度摘要；后端负责目标、数量、来源、SKU、执行与成功事实。所有数据库读取和执行沿用原 context、取消、trace 和操作身份机制。

## 可核对的结果与 trace

| 请求 | 实际选中目标 | 新增数量/动作 |
| --- | --- | --- |
| A：两台14寸 pro（三款候选） | `p_digital_006`、展示 SKU `_1` | 2，一次工具调用 |
| A：一台14寸 pro（三款候选） | `p_digital_006`、展示 SKU `_1` | 1，一次工具调用 |
| B：两台macbook | 未选中 | 无工具写入；询问具体型号，保留 2 |
| C：一台第四款 | `p_digital_012`、展示 SKU `_1` | 1，一次工具调用，顺序取展示卡片 |
| C：两台完整16英寸M5 Pro名称 | `p_digital_012`、展示 SKU `_1` | 2，一次工具调用 |
| C：两台14寸Pro | 未选中 | 无工具写入；区分两款14英寸，保留 2 |

以上 `_1` 为隔离/替身目录中的具体 SKU 后缀，完整参数在对照文件及 Runtime trace 中。没有重放对应线上 run。

`cart.selection / resolve` trace 包含：

- `candidates[].product.productId`、`source_run_id`、`source_message_id`、`display_list`、`display_position`；
- `targets[].product_id`、`sku_id`、`validated_sku_id`；
- `selection_basis`（`explicit_id`、`display_ordinal`、`name_specification`）；
- `quantity`、`explicit_quantity`、`origin_run_id`、`origin_message_id`、`origin_query`、`pending`、`blocking_reason`。

随后 `tools / add_cart_item` 保留真实 `arguments.product_id/sku_id/quantity`、`ok`、`operation.operation_id/state/request_json`、观察及结果。阻塞原因可区分目标多义、列表多义、缺少可靠候选、非法数量、数量映射、SKU、库存、重试选择冲突、取消/截止时间等。

[Runtime.Stream证据目录](validation/cart-target-resolution/mysql-race/runtime/)分别保留事件、工具参数、选择 trace、调用次数与替身写入结果。自然语言加购的处理没有调用回答/选择模型。确定性加购沿用原来的 `text_delta` 输出协议；已有商品排除流式双通道由原保护代码处理并继续回归。

隔离 SQL 验证直接检查购物车中的 product_id、sku_id、quantity 和操作表：同一请求加 2 后重试仍为 2 且只有一个操作；新请求加 1 后为 3；持久化歧义请求再仅回复“第四款”，保留两件并变为 5。数据库随后自动删除。

## 验证与复跑

使用本地工具链：

```sh
source scripts/local-env.sh
python3 scripts/test-cart-target-resolution.py --full
python3 scripts/test-cart-target-resolution.py --mysql-option-file .local/mysql-client.cnf --race
```

脚本主动移除业务 `MYSQL_DSN` 和模型密钥，禁用 live provider；MySQL模式只接受本机连接，测试库名称受 `ragtest` 限制，并在清理时 DROP。race 包含 Agent、HTTP 和 Store 中与本次相关的矩阵。

最终结果：离线全量 **1422 通过、193 跳过、0 失败**；隔离数据库与相关 race **189 通过、0 跳过、0 失败**。

最终统计见 [离线全量统计](validation/cart-target-resolution/offline-full-summary.json) 与 [隔离数据库 race 统计](validation/cart-target-resolution/mysql-race-summary.json)，统计包含子测试。离线跳过项目中要求显式外部环境的测试，不能把跳过视为已验证。

覆盖 A/B/C、展示与召回顺序不同、同尺寸多义、默认/明确/多商品数量、型号/规格/金额、无授权或否定/示例、没有结构化展示、过期/跨会话/跨账号/超过轮数候选、待澄清续接及失效、当前选择覆盖、SKU多义与颜色续接、缺货、取消/截止时间/交付失败、执行失败、重试与并发操作幂等、/add和卡片HTTP入口。原商品排除语义、用户证据、Runtime双通道、持久化/重放保护及普通流式回答均在相关回归中执行。

## 覆盖边界与运行状态

- 确定性匹配不承诺理解所有省略、同义词、拼写错误和复杂多句授权；无法可靠解析会澄清。名称中需要的规格冲突、多个编号列表、明确指向旧列表等不会任选商品。没有结构化展示的旧记录不支持猜序号；应重新展示候选。
- 待澄清只在原窗口及原始授权仍存在时续接；不从旧版本的泛化“数量歧义”回答反推 pending 授权，不跨会话迁移选择。
- 当前多个明确商品仍采用原来逐操作提交机制。解析和预检失败不会部分写入；已完成一个业务操作后另一个操作发生并发业务失败或取消，沿用原有部分成功/恢复语义。本次没有引入多商品整批事务或改变库存事务实现。
- 商品/SKU预检是当前目录快照，不能替代所有并发库存保证。没有验证真实模型表现、真实客户端全流程或生产部署；离线与 race 全通过也不是绝对无风险。
- [运行版本证据](validation/cart-target-resolution/runtime-version.json)：PID `28704` 仍运行原二进制，构建文件时间为 11 月 6 日 10:07:50，SHA256 `47e9dda52c4ce2378ff647e36f0a1681698af7d5408c31c307c744d8185b0204`；构建关闭 VCS 元数据，不能给出精确运行源码提交。符号检查没有本次 `resolveCartSelection`/`cartContinuation`，也没有此前待审排除语义/双通道保护的新符号。当前服务未包含本次修复；没有部署、重启或发布 Prompt。
