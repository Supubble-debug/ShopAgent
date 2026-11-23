# 导购回答的生成、发送与重连

普通推荐的执行入口是 [`runReactAgent`](../backend/src/agent/react.go)，回答末尾的排除说明由 [`guardPreferenceAnswer`](../backend/src/agent/react_answer.go) 追加。库存查证在进入 ReAct 循环前走独立的回答路径。

## 普通推荐

1. `streamReactStep` 流式读取每轮模型输出。工具和技能调用的 JSON 在收齐后解析，执行结果作为 observation 回填给模型。识别到 `<final>` 后，过滤过的正文随模型输出实时发送，每个增量依次发出 `content_delta`（文本块）和 `text_delta`。兼容的 JSON `final` 在解析完成后由 `emitReactFinalText` 发送。
2. `runReactAgent` 根据工具结果更新允许挂品的 `ProductIDs`，移除本轮筛掉的商品 ID，并接纳相关性校验通过或无需标注相关性的结果。正文中的 `<item>` 由流式过滤器按允许挂品名单校验，合规商品可在生成过程中作为 `content_delta` 商品卡片发出。最终引用由 `blocksFromReact` 组装。
3. 导购路线的非工具意图在 `runReactAgent` 无错误退出时执行 `guardPreferenceAnswer`。它收集本轮 observations 中的 `excludedProducts`，跳过仍在最终 `ProductIDs` 中的商品，按商品 ID 去重并合并原因。已有排除说明段落或没有可列出的商品时直接返回。
4. 需要补充时，`guardPreferenceAnswer` 在已发送的模型正文末尾追加“以下商品因您的选购条件未列入主推”，最多列出五款及其标价、排除原因，并提示其余数量。`emitPreferenceAnswer` 通过同样的两种文本事件发送说明，成功后追加到 `LastText`。追加发送中途出错时，`Runtime.Stream` 用已捕获的正文增量生成终态文本。

## 库存查证

[`currentProductInquiry`](../backend/src/agent/product_presence.go) 在 ReAct 循环前检查路由、允许的商品工具和当前原始用户消息。符合条件且识别到库存查证对象时，它直接调用商品搜索，`runReactAgent` 记录 observation、推荐卡片和查证 trace，再由 `inquiryAnswer` 按查询证据生成正文并发送，随后短路返回。该路径将终止原因记为 `product_inquiry_complete`，跳过 ReAct 模型决策和末尾排除说明。

“有没有 MacBook”“MacBook Pro 和 Air 都没有吗”这类针对具体对象的查证继续走库存路径。带使用场景、目标人群、商品属性或推荐诉求的“有没有”提问，例如“有没有适合送长辈的降噪耳机”，走正常 ReAct 搜索和流式回答。明确询问某个对象有货或在售时，仍按库存核对。

库存证据与推荐名单各自用于回答不同的问题。符合选购条件的推荐商品可以挂卡，单独查到的库存证据可在正文中展示，包括因偏好被排除的商品。正文区分有货、缺货、当前未在售、核对范围内未匹配和查询失败。

## 保存与重连

[`Runtime.Stream`](../backend/src/agent/runtime.go) 在正常返回后发送最终的 `block_delta`，并在结束时发出带正文、运行状态和生成摘要的 `message_end`。[`executeTextRun`](../backend/src/httpapi/run_output.go) 分批持久化运行事件和按顺序组织的正文、卡片快照，最后提交终态。`subscribeRunOutput` 按事件序号回放，游标落在已压缩区间时发送 `snapshot`。Android 的 `ChatActivity` 用 `text_delta` 追加正文、用结构事件渲染卡片，并用快照恢复当前回答。

现有回归用例覆盖正文保留、两种文本增量的一致性、卡片白名单和排除说明去重，见 [`react_answer_guard_test.go`](../backend/src/agent/react_answer_guard_test.go)。库存证据及其和推荐筛选的关系由 [`product_inquiry_mysql_test.go`](../backend/src/agent/product_inquiry_mysql_test.go) 中的 MySQL 集成用例覆盖。
