# 自然语言加购：当前授权、目录身份与 SKU 选择

验证日期：2026-11-07 至 2026-11-08。仅改加购解析与所需只读目录接口；不部署、不重启、不发布 Prompt、不调用真实模型，不写真实用户购物车。保留已有工作区修改。

## 核对到的事实

- 本轮开始时服务已更新为 PID `70299`，11 月 7 日 22:03:41 启动，二进制文件时间 21:59:53，SHA256 `2479be52c5a19c8d7fcdc3f42e5eb1723ed5fe41e72998c63a6d2e546bf3fbf0`。它包含上一轮目标解析及商品排除/事件保护，并非上一轮交付时的旧 PID。本轮没有执行部署或重启。
- `run_1794060620380339000` 原始输入是“往购物车加三台iPhoneX”，出现商品确认；随后 `run_1794060640333777000` 用户改为“iphone X”，原服务才用续接数量 3 成功加购。
- `run_1794060794291884000` 输入“往购物车里加一台iphoneX”，trace 的 `blocking_reason=missing_reliable_candidates`，因没有历史卡片而拒绝。查询没有发现用户写 `ihoneX` 的记录，不能将真实输入当作拼写错误处理。
- “把3台刚才第二款加入购物车”“把2台Apple iPhone 17 Pro Max 6.9英寸 A19 Pro 256GB加入购物车”的真实 run 是 `run_1794059747921280000`、`run_1794059788723628000`，记录为旧多商品数量错误；它们早于本轮所见运行二进制的启动。不能拿这些旧结果冒充当前源码的具体分支。当前源码的历史词拒绝、固定属性误判和 ID 规格绕过，另用补丁前离线回归核实。
- 真实目录中 iPhone 17 的型号、屏幕、芯片在商品名中，SKU主要保存存储、颜色和版本；`p_digital_012` 同时有 32GB、64GB 等 SKU，且 SKU 的芯片/颜色/存储也可能不同。商品标题中的默认规格不能替代实际 SKU 属性。

只读证据：[原始消息/回答](validation/cart-target-specification/original-records.jsonl)、[相关 trace](validation/cart-target-specification/original-traces.jsonl)、[商品/SKU目录](validation/cart-target-specification/original-catalog.jsonl)。没有重放任何真实加购请求。

## 根因和最小修改

1. `cartPositive` 用“刚才”“之前”等单词直接否决，混淆对象指代和过去操作。现在检查当前指令、过去操作句式/完成语气、否定/条件/疑问/示例/转述。允许“把3台刚才第二款加入购物车”“请把刚才推荐的第四款加入购物车”，拒绝“刚才已经把第二款加入购物车了”。仅含历史时间词、没有明确当前指令的歧义表达不自动写入。
2. `cartDescriptors` 原来保留历史修饰语，且 `iPhoneX` 不能匹配目录的 `iPhone X`。现在去掉动作、数量、ID和指代语法后分别处理目标与规格。连写仅能由**同一目录字段内相邻名称组件**证明，不跨名称、品牌或属性拼接，不做编辑距离纠错。X、XR、XS按完整组件区分；未知 `ihoneX` 不猜测。
3. 目标原来只在历史卡片中找。现在先用可靠历史缩小当前选择；当前明确名称不匹配历史时，可进入独立的只读目录核对。序号仍只来自实际展示顺序，目录返回顺序不能充当展示序号。
4. 原 SKU 匹配把所有数字都当成须在 SKU 重复出现的属性；显式 ID 则绕过 SKU 匹配。现在 ID、名称、序号和待澄清商品共用规格提取/校验。固定型号、尺寸、芯片可由商品名或结构化属性证明；有实际 SKU 差异的内存、存储、颜色等必须匹配 SKU，默认 SKU 不能覆盖用户要求。
5. 待澄清原来只保存目标/数量，后续颜色回复可能丢掉原容量。现在保存已核验约束，续接时保留未被修改的维度；明确新容量覆盖旧容量，明确新商品不继承旧商品的规格和数量。仍核对原始用户授权、账号/会话及原时间/轮数窗口。

生产变更：

- `backend/src/agent/cart_add_target.go`：接入目录身份确认和统一 SKU 校验；保留来源、展示顺序、数量映射、全部目标预检、重试冲突与 trace。
- `backend/src/agent/cart_add_specs.go`：动作/指代辅助、目录支持的连写归一化、固定属性/可选规格分析、字段歧义、约束续接和具体规格澄清。
- `backend/src/agent/non_guide_actions.go`：当前明确加购（含“给我加一台…”、“把…加两台”）在路由衔接处进入原确定性流程，避免落入自由回答。原工具执行、购物车卡片、优惠提示和操作幂等保留。
- `backend/src/store/cart_catalog.go`：两个仅供加购解析使用的可选只读能力；不更改 Store 公共接口或原商品推荐方法的契约。

## 目录核对和执行边界

`LookupCartProducts` 使用参数化 SQL，按归一化名称/品牌中的字面锚点读取，包含下架商品以区分不可售和未匹配。最多取 65 行：超过 64 行明确返回截断，**不允许**从剩余结果中的唯一匹配推断全库唯一。空结果仅是该字面范围未匹配，不宣称全平台不存在。SQL错误独立返回，不能解释成没有商品。查询和整个选择阶段受原 context 及最多 3 秒的解析时间约束，无新增模型调用或参数。

`GetCartProduct` 明确区分不存在、SQL故障、没有 SKU、商品/商家不可售。读取当前 SKU，使用结构化类目支持“鼠标”等通用类别词（例如目录名为英文 `Quiet Mouse S`）；不凭空翻译型号。目录没有唯一合法默认 SKU 时不任选默认。历史上用户实际看到的合法 SKU 仍可作为默认选择。

所有入口先确认商品，再校验规格和数量映射，全部目标预检通过后才调用原写工具。名称/ID冲突、无匹配规格、SKU多义、缺货、取消、超时、读取故障均不会执行。成功仍来自实际工具观察，不来自模型承诺。

- 目标及必要规格已唯一：直接执行。
- 商品唯一但 SKU 多义：仅列出实际有差异的规格（如容量、颜色），保留商品和新增数量。
- “64GB”同时可能指内存和存储，且导致不同 SKU：询问具体字段；明确字段后再执行。
- ID＋64GB：只筛选实际满足 64GB 的 SKU，不落回 32GB。若真实目录中有多个 64GB SKU，则只澄清其必要差异，并不重复问商品身份。隔离样例只有一个相符 SKU 时可以直接写入。
- 未指定规格：保留现有合法展示 SKU/默认规则。显式 ID 且无规格时保留旧空 SKU 的 canonical 操作槽，并预检相同旧默认 SKU，以保护旧重试身份。
- SKU约束不加入写操作身份：canonical 参数仍是原 product_id、sku_id、quantity；规格改变导致同一 run 的执行目标变化时继续阻塞。不同 run 不误去重。

没有模型辅助提取。模型与代码的边界不变：原记忆、路由、进度由原模型能力处理；后端负责来源、目标、数量、SKU及执行事实。没有发布或修改线上 Prompt。

## 共享调用方和兼容性

- `cartPositive`、`cartDescriptors`、`cartMatches` 的生产调用均在加购目标/规格模块及 `runNonGuideAction`；不供商品排除、推荐或知识查询使用。
- 新 `cartAddRequest` 只在加购入口、待澄清续接和原始授权复核中使用；没有修改共享 `looksCartAdd` 或 `cartAddQuantity`。
- 新目录方法分别由 `cartCatalogCandidates`、`cartFactsReader` 调用；旧 `GetProduct`、`ListProductSKUs`、推荐检索方法、HTTP及 Store业务执行契约未改。兼容旧测试替身的原读取路径保留。
- `runNonGuideAction` 的生产调用方为 `Runtime.Stream`；`runFastCartAdd` 仍从其加购分支执行。新增完整 Runtime 和隔离 SQL 回归。
- 终端 `/add` 和商品卡片继续走原 `/cart/items`，其实际 HTTP/SQL 回归通过。合法多商品、默认/明确数量、SKU、库存、取消、执行失败、优惠提示、幂等及恢复回归保留。
- 历史窗口/压缩、数量解析、推荐架构、商品排除、事件通道、持久化/重放保护、订单、结算和支付实现均未修改。原合法行为由完整离线回归及相关隔离 race 矩阵验证。

## 修复前后与验证证据

[修复前断言](validation/cart-target-specification/before-tests.txt)与[补丁前逻辑 overlay 回归](validation/cart-target-specification/before-overlay-tests.txt)保留预期失败。overlay 只把补丁前两个文件放回测试编译，并补齐新增结构字段以兼容测试；没有修改补丁前解析分支，没有真实模型/数据库调用。

补丁前 ID＋64GB 的工具参数为 `sku_id=""`，选择 trace 却为 `validated_sku_id="sku_32_default"`；这直接证明规格被忽略。修复后对应替身参数为 `sku_64_silver`，隔离 SQL实际写入为 `p_digital_012_64`，数量 2。它们属于不同合成目录，不能误认成线上 SKU。

- [修复前后对照](validation/cart-target-specification/comparison.json)
- [完整 Runtime：第二款手机](validation/cart-target-specification/mysql-race/specification/phones_second.json)：仅写实际第二款、新增 3、澄清 0 次。
- [完整 Runtime：完整名称](validation/cart-target-specification/mysql-race/specification/full_name.json)：无历史卡片，目录确认后新增 2、澄清 0 次。
- [完整 Runtime：连写型号](validation/cart-target-specification/mysql-race/specification/joined_model.json)：X不混 XR/XS、澄清 0 次。
- [完整 Runtime：SKU续接](validation/cart-target-specification/mysql-race/specification/sku_clarification.json)：仅澄清颜色 1 次，随后蓝色仍选择 256GB、新增 2。
- [隔离 SQL 写入和重放](validation/cart-target-specification/mysql-race/specification/isolated-sql-writes.json)：包含实际数据库行、工具参数、操作数及 replay 后数量；测试库自动删除。

`cart.selection/resolve` 保留候选ID、来源消息/run、展示列表/位置、选中ID、数量与依据，并新增：

- `selection_basis=catalog_name|pending_product`（原 `explicit_id|display_ordinal|name_specification` 保留）；
- `catalog_anchor`、`catalog_scope_complete`、`candidates[].current_catalog`；
- `targets[].sku_constraints[].value/keys`，展示生效的内存、容量、颜色等约束；
- `blocking_reason=catalog_query_failed|catalog_no_match|catalog_scope_incomplete|conflicting_selectors|spec_no_match|ambiguous_sku|ambiguous_sku_constraint` 等。

实际写入继续核对 `tools/add_cart_item.arguments.product_id/sku_id/quantity`、`ok`、`operation_id/state` 和持久化快照。断言包括调用次数、是否写入、澄清次数及内容，没有只检查最终“已加入”文案。

复跑：

```sh
source scripts/local-env.sh
python3 scripts/test-cart-target-resolution.py --out docs/validation/cart-target-specification --full
python3 scripts/test-cart-target-resolution.py --out docs/validation/cart-target-specification --mysql-option-file .local/mysql-client.cnf --race
```

脚本移除业务 DSN和模型密钥，禁用 live provider。隔离测试只接受本机 `rag_phase1_test_*`，自动建库并在清理时删除。最终结果：全量离线 **1474通过、196跳过、0失败**；隔离数据库与相关 race **244通过、0跳过、0失败**。

最终统计见 [全量离线](validation/cart-target-specification/offline-full-summary.json)、[隔离数据库/race](validation/cart-target-specification/mysql-race-summary.json)。统计含子测试；跳过的外部环境用例不视为已验证。

## 仍存在的边界

- 不做无证据拼写纠错、任意语义同义词扩展或型号猜测。超出明确指令语法、多个列表/型号、没有可靠序号映射、未匹配或超出有界目录读取时仍需具体澄清。字面目录读取不是对全平台语义唯一性的证明。
- 待确认状态仍受原 24 小时/最近 5 轮及原始授权有效性限制。不会从助手文字或旧版泛化错误回答反推授权。
- 商品标题可能包含默认规格；选择以当前实际 SKU数据和明确约束为准，不把标题默认值用来覆盖 SKU。目录元数据的一致性、并发库存与多商品逐项提交仍受原业务机制约束，本次没有引入整批事务或目录修复。
- 未做真实模型调用、真实客户端端到端联调或生产部署。离线和 race 全通过不等于绝对无风险。
- [运行版本证据](validation/cart-target-specification/runtime-version.json)与源码测试状态分开记录。服务 PID/哈希保持本轮开始时一致；没有本次新增的 `cartSpecAnalysis`、`LookupCartProducts` 符号。当前服务尚未包含本次修复。
