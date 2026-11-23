# 商品排除回答保护：双文本事件通道（2026-11-07）

本次仅修复已经启用商品排除回答保护的回合中，原始模型文字通过其他正文事件泄漏的问题。不修改排除语义、条件合并、回答内容模板、业务工具参数或写操作。

## 根因及修复前证据

核对当前源码后确认：`runReactAgent` 原来只暂存 `text_delta` 和 `block_delta`。`emitCleanFinalText`、JSON final 格式化及另一个既有正文生成分支都会发送 `content_delta(part.type=text)` 和 `text_delta`。于是原始 `content_delta` 直接通过外层 Runtime 发出，HTTP worker 会把该事件持久化到重放日志，即使正文 content 是按 text_delta 聚合的，重连仍可能重放错误文案。

`guardPreferenceAnswer` 原来还只用 `emitText` 发送替代答案，导致只消费 content_delta 的客户端收到错误文案却没有替代正文。

原验收文件 `docs/validation/product-exclusion-20261107/offline/full-runtime-stream.json` 保持不变。本次复制并记录其 SHA-256 与用户事件到 [before.json](validation/preference-event-guard/before.json)。修复前分别拼接实际事件，得到：

| 通道 | 修复前 |
| --- | --- |
| text_delta | 已在本次选购候选范围内排除：Apple MacBook Air 13…… |
| content_delta，part.type=text | 已永久排除所有Air商品 |
| message_end.text | 已在本次选购候选范围内排除：Apple MacBook Air 13…… |

补充双通道断言后，旧代码的完整 Runtime.Stream 测试确实失败，错误为 `answer channels diverged`。之后修改了生产代码，不是只改断言或验收文件。

## 生产代码修改

- `backend/src/agent/react.go`：保护启用时，将 content_delta 与原有 text_delta、block_delta 一起暂存，使正文与交错的非文本结构事件共同经过已有保护边界。状态和 thinking_delta 继续即时发送，无关回合继续原有流式路径。
- `backend/src/agent/product_preference.go`：统一识别 text_delta、content_delta 的 text part、block_delta 的 text block。释放缓冲时仅保留非正文结构事件，按原相对顺序发送；所有暂存的原始正文都被替换。
- 保护后的原有核验答案由专用 `emitPreferenceAnswer` 发送：每份文本同时生成 content_delta(text) 和 text_delta。每个格式各有一份完整答案，不混入缓冲的旧正文，不重复发送同一格式。普通回合的全局 emitText、emitCleanFinalText、协议字段均保持不变。
- 核验答案发送前和分片间沿用 context / 运行取消检查。若已暂存的原始生成失败、取消或正文提交失败，清空未提交的 LastText、FinalBlocks 和引用，并将协议完成标志置为 false。Runtime 仅按既有机制保留已经实际发出的核验正文前缀，终态标记失败/取消或 partial，不声称完整成功。

没有修改排除判断、商品候选过滤、回答内容策略；[channel-comparison.json](validation/preference-event-guard/channel-comparison.json) 还逐字验证了修复前已核验的 text_delta 正文与修复后正文保持一致。

## 完整链路验证

新增 `backend/src/agent/product_preference_events_test.go`，并修正既有 `TestProductPreferenceFullRuntimeStream`，分别累计两种文本协议。使用离线模型输出指定错误声明，覆盖：

- 经过实际过滤后的 final，以及未查询就提前 final。
- JSON final 的正文格式化路径。
- 半截输出、流中生成错误、用户取消。
- 正文发送前失败，以及只发送一部分核验正文后客户端写入失败。
- 商品卡片、navigation_action 结构块交错，检查数量、内容及相对顺序。
- 不相关普通回答在模型尚未完成时已通过两通道发送正文，证明没有全局关闭流式输出。
- text 类型 block 的防御性检查，避免它被作为“非文本块”重新释放。

测试采用可控读取屏障：确认第一帧已进入模型回调、模型尚未完成时，受保护回合的两个正文通道都为空，进度事件已经发送；普通回合则已有正确正文。正常结束时严格断言 `concat(text_delta) == concat(content_delta.text) == message_end.text`。异常时仅检查面向用户的正文和终态字段，未对全部 trace 做笼统禁词断言；管理员 `react.*` 原始输出仍保留错误模型文案。

新增 `backend/src/httpapi/preference_events_test.go`，在 ragtest 自动创建/清理的 `rag_phase1_test_*` 库内执行真正的 `executeTextRun -> Runtime.Stream -> CommitRunOutput`。所有模型响应来自本地模拟 HTTP 服务，不调用真实模型。覆盖成功、提前 final、JSON final、半截输出、生成错误和取消，检查：

1. 原始文字未进入实时持久化日志或中间运行快照。
2. 两通道各自拼接、agent_runs.content、text segments、终态 message_end.snapshot 一致。
3. 从中间 seq 重连后，拼接已应用前缀和重放尾部，两种格式均不丢字、不重复；商品卡片及结构块顺序保持。
4. 触发测试库事件压缩后，真实 subscribeRunOutput 返回的替换 snapshot 仍是同一份核验答案。
5. 失败/取消时不持久化未核验正文、不标记成功；管理员 trace 可独立保留原始输出。

持久化正文仍只累计 text_delta，content_delta 作为兼容事件持久化和重放，因此没有把同一答案累计两次。HTTP worker、数据库存储实现和重连协议均未修改。

最终回归统计（含子测试）：完整离线后端 **1339 项通过、191 项按环境条件跳过，0 失败**；专项 race **66 项通过、1 项跳过**；另行隔离 MySQL + race **14 项通过**。专项首次受沙箱本地端口监听限制，随后在允许本地测试监听的环境重跑通过；初次环境错误日志单独保留，未计为功能通过。

## 可核对证据

- [修复前后逐通道对照](validation/preference-event-guard/channel-comparison.json)
- [完整 Runtime.Stream，含卡片及结构块](validation/preference-event-guard/after/verified_with_cards.json)
- [普通流式回答](validation/preference-event-guard/after/ordinary_stream.json)
- [已核验正文部分发送后失败](validation/preference-event-guard/after/delivery_partial.json)
- [隔离数据库正文、事件日志、续传和压缩快照](validation/preference-event-guard/after/mysql-verified_with_cards.json)
- [隔离数据库取消](validation/preference-event-guard/after/mysql-canceled.json)
- [测试统计](validation/preference-event-guard/test-summary.json)，逐项日志在同目录

各场景 JSON 将 `events` / `message_end` / `snapshot` 等用户数据与 `admin_trace` 调试数据分开。重放压缩后的 snapshot 是替换消息，不应与已经拼接的正文再次相加。

## 限制与运行状态

本次没有部署、重启服务、发布线上 Prompt，也没有执行真实业务写操作。数据库写入仅为自动清理的隔离测试记录；没有创建真实购物车、订单或支付。

保护回合保持原有“核验完成后发送正文”的时机；无关回合维持实时流式。网络中断可能只送达核验正文的前缀，失败状态会反映不完整结果，不保证断线时两个协议都能收到完整答案。本次不迁移或清除修复前已经持久化的历史污染事件，也不能撤回已经发给客户端的文字；验证对象是修复后新运行的实时输出、持久化和重放。运行中的服务尚未使用本次修改。
