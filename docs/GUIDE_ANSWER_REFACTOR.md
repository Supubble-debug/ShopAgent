# 导购回答的生成、发送与重连

普通推荐的执行入口是 [`runReactAgent`](../backend/src/agent/react.go)，回答末尾的排除说明由 [`guardPreferenceAnswer`](../backend/src/agent/react_answer.go) 追加。库存查证也在 ReAct 循环内由模型调用只读工具完成。

## 普通推荐

1. `streamReactStep` 流式读取每轮模型输出。工具和技能调用的 JSON 在收齐后解析，执行结果作为 observation 回填给模型。识别到 `<final>` 后，过滤过的正文随模型输出实时发送，每个增量依次发出 `content_delta`（文本块）和 `text_delta`。兼容的 JSON `final` 在解析完成后由 `emitReactFinalText` 发送。
2. `runReactAgent` 根据工具结果更新允许挂品的 `ProductIDs`，移除本轮筛掉的商品 ID，并接纳相关性校验通过或无需标注相关性的结果。正文中的 `<item>` 由流式过滤器按允许挂品名单校验，合规商品可在生成过程中作为 `content_delta` 商品卡片发出。最终引用由 `blocksFromReact` 组装。
3. 导购路线的非工具意图在 `runReactAgent` 无错误退出时执行 `guardPreferenceAnswer`。它收集本轮 observations 中的 `excludedProducts`，跳过仍在最终 `ProductIDs` 中的商品，按商品 ID 去重并合并原因。已有排除说明段落或没有可列出的商品时直接返回。
4. 需要补充时，`guardPreferenceAnswer` 在已发送的模型正文末尾追加“以下商品因您的选购条件未列入主推”，最多列出五款及其标价、排除原因，并提示其余数量。`emitPreferenceAnswer` 通过同样的两种文本事件发送说明，成功后追加到 `LastText`。追加发送中途出错时，`Runtime.Stream` 用已捕获的正文增量生成终态文本。

## 多轮选购偏好

导购 ReAct 首轮收到本轮问题及同会话近期的原始用户消息。主模型根据对话理解明确排除、软偏好和取消。用户只调整偏好时，主模型可以直接流式确认，也可以按需要发起新的推荐搜索。每次调用 `search_products`，主模型都在 `negative` 中填写仍生效的排除项。用户改口后省略相应项，服务端按本次工具参数筛选。

服务端结合商品目录中登记的品牌别名核对 `brands`，按商品名或商品 ID 匹配 `terms`，按目录类目及其子类目匹配 `categories`，按商品名、标签和卖点中的词匹配 `features`。负向过滤先于正向类目范围和明确单品价格边界，命中的候选不会参与重排或获得挂卡资格。Observation 通过 `negative_applied`、`excluded_product_ids` 和 `dropped_product_ids` 记录执行结果；回答末尾只说明仍在相关类目及预算内的被排除候选。

## 多轮预算与价格

主 ReAct 模型根据本轮和近期原始用户消息判断当前选购对象的预算。明确的单品价格边界用可选的 `min_price`、`max_price` 传给 `search_products`，单位为元。例如“预算 3000 以内”传 `"max_price": 3000`，“1000 到 2000 元”传 `"min_price": 1000, "max_price": 2000`。每次调用填写仍生效的边界，预算修改后使用新值，取消预算或换购无预算限制的商品时省略对应参数。弹性目标价用于比较，有明确边界时才传价格参数。

服务端校验金额可以精确换算为非负整数分，且下限不高于上限。候选依次经过负向排除、类目范围和当前目录单价过滤，再进入重排、相关性校验和最终价格复核。当前搜索的候选若均未通过价格过滤，工具返回 `hard_constraints_no_match`。回答说明本次检索未找到符合预算的商品，不放宽预算或推荐超预算商品，也不据此推断全库无货。

## 库存查证工具

ReAct 根据用户意图选择只读工具。涉及场景、人群或选购条件的推荐使用 `search_products`，具体商品、型号或品牌的有货、在售或存在性核对使用 `check_product_stock`。模型为每个待核对对象提供一个 `targets` 条目，明确限定价格时可提供 `min_price_cents` 和 `max_price_cents`。

库存工具直接查询商品目录和 SKU，返回 `presence` 作为本轮 observation。模型据此区分有货、缺货、未在售、当前字面范围无匹配和查询故障，再流式生成正文。购买排除条件继续约束推荐，库存工具独立查询；库存结果不会进入推荐卡片或加购授权名单。历史库存结果只能帮助定位对象，当前状态需要重新核对。

## 加购与结算

主 ReAct 模型根据本轮用户意愿决定是否调用 `add_cart_item` 或 `checkout`。加购目标可引用用户明确给出的商品 ID、本轮相关的 `search_products` 结果，或同会话近期真实展示过的商品卡。历史卡片按原答复的显示顺序提供给模型，便于定位“第二款”或“刚才那台”。商品或规格有歧义时先查证或澄清，`quantity` 表示本次新增件数。结算前读取购物车并确认选中项。

服务端在写入前检查参数和商品 ID 白名单，底层仍执行 SKU、库存与事务校验。同轮同目标的重复写入由持久化动作记录去重。购物车、订单和加购后的优惠提示由工具结果生成，正文据实际执行结果回答。

## 保存与重连

[`Runtime.Stream`](../backend/src/agent/runtime.go) 在正常返回后发送最终的 `block_delta`，并在结束时发出带正文、运行状态和生成摘要的 `message_end`。[`executeTextRun`](../backend/src/httpapi/run_output.go) 分批持久化运行事件和按顺序组织的正文、卡片快照，最后提交终态。`subscribeRunOutput` 按事件序号回放，游标落在已压缩区间时发送 `snapshot`。Android 的 `ChatActivity` 用 `text_delta` 追加正文、用结构事件渲染卡片，并用快照恢复当前回答。

现有回归用例覆盖正文保留、两种文本增量的一致性、卡片白名单和排除说明去重，见 [`react_answer_guard_test.go`](../backend/src/agent/react_answer_guard_test.go)。库存证据及其和推荐筛选的关系由 [`product_inquiry_mysql_test.go`](../backend/src/agent/product_inquiry_mysql_test.go) 中的 MySQL 集成用例覆盖。

[偏好回归用例](../backend/src/agent/product_preference_test.go)覆盖目录品牌别名、取消排除后恢复推荐、单独变更偏好的 ReAct 流式回复，以及四类排除参数的匹配。
