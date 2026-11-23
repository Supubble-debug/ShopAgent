# 终端重复输出与商品存在性误判修复（2026-11-05）

本次只在现有脏工作区增加必要代码；没有提交、部署、重启、付费模型调用、业务库写入、Nacos 写入或 Obsidian 修改。原始事件和业务聊天历史完整保留。预算仍沿用第一、二阶段配置，本次未改运行配置。

## 真实问题与复现

原消息 `terminal_847c631a-6f4e-448f-b7df-5870416d36b6`，run `run_1793846057996251000`，前轮 `run_1793845998130583000`。原始依据位于 `outputs/终端重复输出与MacBook误判-20261105/`，不是本次合成用例。

先增加 `scripts/terminal-replay-render.test.mjs`，以该目录原 `replay-events.json` 驱动真正的 `scripts/chat-user.mjs` 子进程、本地 HTTP/SSE 服务；修改实现前执行失败。红灯日志保留在 `docs/validation/terminal-product-inquiry/terminal-red-test.txt`，当时完整输出为 `terminal-before.txt`，修复后为 `terminal-after.txt`。

86 个原事件中有 37 个正文 `content_delta` 和 37 个 `text_delta`，两路各 266 字符，终态正文 264 字符（仅外部换行差异）。修复前流式正文 532 字符，之后又追加完整快照一次；修复后流式正文 266 字符，快照整段重印 0 次。对比只修显示：旧事件中“平台不销售苹果”等错误事实仍原样保留，不能把渲染重放当作事实已修复的真实模型验收。

## 终端行为

- 唯一正文来源为 `text_delta`；`content_delta.part.type=text`、文本块不再重复显示。非文本卡片、追问、错误、生成状态照原协议处理；思考/状态等无需打印的事件也持久化。每个游标接受的合法事件都执行 checkpoint，不能通过“未显示”跳过 seq。
- 不按字符串或句子去重，不 trim 片段。整段快照仅在比较时规范化首尾空白；正文输出保留段落、列表、代码块和合法重复措辞。
- 真正变更或日志压缩快照恢复权威内容及卡片。TTY 清屏并明确标注“当前回答已重绘”，随后重绘当前回答/卡片；重定向输出为追加日志，明确标注“此前内容仍保留”，不声称可以撤回旧日志或原位替换。仅卡片变化时，重定向模式不重印正文。
- 原 outbox、单次消息身份、seq 缺口补齐、重连、取消及唯一终态不变；跨进程先重建已保存事件，已保存终态无需重新订阅或发送模型请求。

## 用户排除条件与存在性查证

`product_user_evidence.go` 从 Runtime 绑定的原始 UserMessage 与同账号同会话历史 user 原文核验排除项；其他调用边界可通过 Store 回读持久化原消息。自由摘要、助手回答、工具示例均不能产生用户排除依据。模型参数仍先经过原严格类型、未知字段、重复键、长度及范围契约，再做来源校验。

这是有限语法，不是任意自然语言理解：

| 用法 | 明确支持的例子 | 处理 |
| --- | --- | --- |
| 排除 | `不要苹果，推荐电脑`、`我不买苹果`、`排除苹果`、`别推荐苹果` | 记录原 quote、speaker=user、message/run；匹配当前有效原文对象 |
| 存在性质疑 | `也没有macbook pro`、`MacBook Pro没有吗`、`macbook pro和air都没有吗` | 不生成 negative；多个对象分别查证 |
| 偏好和查证并存 | `我不买苹果，但想知道有没有 MacBook` | 推荐偏好有效，但不筛除存在性查证结果 |
| 修正旧偏好 | `这次推荐苹果`、`现在可以考虑 Apple`、`取消对苹果的排除` | 按用户时间顺序撤销对应旧排除 |
| 明确取消全部 | `取消之前的排除条件`、`不限制品牌` | 根据原用户明确请求撤销 |
| 不确定 | 引用、疑问式否定、条件句、不支持的同义表达/复合语义 | 不从中猜测排除；模型提交无依据项时返回可定位错误，须修正或澄清 |

品牌别名只利用商品目录 `brand` 同字段共现的完整成分，例如真实目录中的 `Apple 苹果`；不是品牌白名单，也不推断任意品牌和产品家族关系。来源记录包含 `catalog_brand_alias_labels`。没有目录别名证据时只接受原文字面对象，不猜翻译。对象最多 128 字；类目 ID、任意“非…”和复杂转折不自动映射，需要澄清明确对象。业务命令如“不要下单”不变成商品过滤词。

每个非空 `negative` 元素都必须能匹配当前有效 user 原文；不符合返回 `unverified_negative`，具体到 `negative.brands[0]` 等路径；原消息不可读取则返回 `user_source_unavailable`。这些失败不会执行错误商品筛选，不会静默清空参数。已核验的用户排除也会补入实际推荐筛选，避免模型漏填导致合法偏好失效。

`search_products` 保持参数契约，通过服务器保存的当前原问题区分 purpose：

- **recommendation**：复用原召回、rerank、相关性和硬排除。返回 `recall_count`、`excluded_count`、被排除 ID、相关性剔除数量、返回数量、negative 原参数/实际参数及原文来源。`result_kind` 区分 `recall_empty`、`user_excluded_all`、`insufficient_relevance`、`recommendations`、`query_error`；向量通道失败且尚有词面证据则标记 degraded。未扩大向量 TopK、未关闭相关性过滤。
- **existence**：独立读取当前 SQL 商品目录，忽略购买筛选；不是把错误排除项悄悄清空再走推荐。报告 `negative_applied=false` 与原因，并保留请求参数。每对象按字面 name/brand/product_id 的全部词 AND 匹配，最多 4 对象、每对象最多 20 条（第 21 条只检测截断）、整体 3 秒；LIKE 通配符转义，不把 `%` 当全目录搜索。包括下架商品和商家状态，结合商品及 SKU 库存，区分 `in_stock`、`out_of_stock`、`inactive`；未匹配只叫 `no_match_in_lexical_scope`。故障为 error，不是空结果。`checked_at`、原对象顺序、商品/SKU ID 和证据范围保留。

所有报告 `platform_absence_proven=false`：有限字面查证也不证明全库不存在，更不证明平台品牌经营政策。Pro/Air 等多对象先按原文分解；明确的家族 + 通用变体省略写法可展开，例如 `macbook pro和air` → `macbook pro`、`macbook air`。每个对象单独查询，不受推荐 `limit=1` 影响。无法可靠分解的表达需澄清，不能拿单个对象代答整个问题。

导购 ReAct 边界对明确支持的存在性询问先做一次只读查证，将当前结果作为结构化 observation 放进**第一次模型请求**。它使用同一原问题、允许工具策略和现有预算链路；不会调用额外语义模型、生成写动作身份或重启 Runtime。明确指定文档时仍遵守文档唯一来源约束。模型之后提交虚构 negative 仍会收到来源错误，不能执行错误筛选。系统还追加不可被数据库旧 prompt 示例覆盖的来源/事实契约；实际服务端门禁独立于模型是否遵守提示。

## 记忆来源边界

记忆检索模型继续只选择相关轮次和商品引用，保留原轮次/商品顺序。它生成的 `memory_summary` 不再注入为事实或用户偏好；旧 prompt 漏返 used_record_ids 时回退选择有来源的最近原记录，而非接受自由摘要。

注入区分 `speaker=user` 原始完整问题、`speaker=assistant` 未核验历史说法，以及 `speaker=tool` 的历史结构化证据。保留 message/run，工具另保留 trace event ID、查询状态、候选/排除/结果 ID；工具证据由有界 trace SELECT 读取，不正则推断助手文本。历史工具证据显式 `historical=true`、`valid_for_current_inventory=false`。完整原用户记录不会再次按候选展示的 400 字上限截断，因此尾部原始要求仍可核验；候选检索展示仍沿用第一阶段处理口径。

历史价格、库存和助手“用户不要某品牌”的说法不能反向证明当前事实或用户要求。当前询问、质疑、修正优先；新的存在性问题强制有本轮查询。没有改写业务聊天历史或摘要，没有关闭全部 memory，也没有接入第三阶段滚动摘要、向量记忆或新增摘要模型调用。

## 验证与证据

最终机器结果为 `docs/validation/terminal-product-inquiry/results.json`，逐项 TAP / Go JSON 和案例请求、工具参数、SQL结果、最终模型输入均可追踪。

| 验收 | 类型 | 实际结果/证据 |
| --- | --- | --- |
| 原成对正文、首尾换行、正常重复句、Markdown、卡片、思考游标、重连/重复/缺口 | 原真实事件离线重放 + 本地合成 | 真正 chat-user 子进程；终端共 19 通过，0 失败 |
| 跨进程 outbox、真实快照更新/压缩跳号、failed/canceled、TTY/重定向区别 | 本地合成事件/显示单元 | `terminal-tests.tap`；已有 outbox/游标测试一起运行 |
| 首轮 `也没有macbook pro`、错误助手历史后 Pro/Air 追问 | 真实隔离 MySQL + 本地 HTTP 模拟模型 | 两个 `TestProductInquiryRawHistoryMockModelFactChainMySQL-*.json`；每次 3 个主流式调用，第一次即有新证据，第二次收到无依据参数错误，第三次有正确存在性结果 |
| 故意 negative、合法“不要苹果”、最新修正、购买偏好与存在性独立 | 真实隔离 SQL | `TestProductNegativePreferencesAndLatestCorrectionMySQL.json` 和 CatalogEvidenceMatrix；非法项被拒，合法项保留排除及来源 |
| 有货/商品缺货/SKU 缺货/下架/字面空/查询故障、Pro/Air limit=1 | 真实隔离 SQL，合成目录 | `TestProductInquiryCatalogEvidenceMatrixMySQL.json`；故障通过仅在隔离库临时重命名表触发，之后恢复 |
| 召回空/条件筛空/相关性不足 | 真实隔离 SQL + 合成阈值 | 不把筛选空解释为不存在；相关性用例明确设置更严格词面阈值，非真实坏例 |
| 严格读参数、原始明确否定过滤、商品引用顺序、预算/缩减/有限恢复/usage/trace、流式终态 | 完整 Go race 回归 | **1423 项通过（含子测试），0 失败**；唯一跳过为需要真实模型的 `TestKnowledgeLiveGeneration` |
| 加购提交→模型超限→缩减恢复→重复订阅 | 真实隔离 MySQL 事务 + 合成供应商错误 | 本次重跑既有 `TestContextRecoveryAfterCommittedAddAndReplayMySQL`；MySQL 8.4.13，物理加购变更 1、operation 1、恢复重试 1、数量 1→3；重订阅前后模型调用均 8，新 action_ref 为 0 |

商品只读链路 `agent_tool_operations` 新增为 **0**；写入幂等结论来自上述实际 MySQL 事务/trigger 计数，不是内存 spy。隔离库均由 `internal/ragtest` 自动创建、迁移、销毁，DSN 前缀只允许 `rag_phase1_test`，测试进程清除业务 MYSQL_DSN 和真实模型 key。未用运行中业务库做迁移或写验收。

模拟模型最终输出故意只是协议完成占位文本；断言依据是实际发送的模型输入、来源错误路径、工具参数、目录证据和事务计数，不能视为真实模型最终语义已通过。真实模型对复杂自然语言和新 prompt 的服从度**尚未验收**，本次没有付费请求或最终文本关键词替换。

## 可复跑命令

在仓库根目录执行（测试会监听本地回环；受沙箱限制的执行器需允许本地端口）：

```sh
# 真正终端 + 原真实 replay + 全部终端既有回归；不访问真实后端。
SHOP_TERMINAL_REPLAY_OUTPUT="$PWD/docs/validation/terminal-product-inquiry/terminal-after.txt" \
.local/tools/node/bin/node --test --test-reporter=tap \
 scripts/terminal-replay-render.test.mjs scripts/chat-answer-display.test.mjs \
 scripts/chat-user.test.mjs scripts/chat-user-retry.test.mjs \
 scripts/run-output-cursor.test.mjs scripts/run-output-stream.test.mjs \
 > docs/validation/terminal-product-inquiry/terminal-tests.tap

# 无数据库模式；MySQL 用例明确 skip，绝不能宣称为事务验证。
python3 scripts/test-terminal-product-inquiry.py --race --out docs/validation/terminal-product-inquiry/offline

# 完整回归、专用隔离 MySQL。凭据文件不导出到结果；业务 DSN 被清除。
python3 scripts/test-terminal-product-inquiry.py --mysql-option-file .local/mysql-client.cnf --race \
 --out docs/validation/terminal-product-inquiry/backend-final

# 较快的本次问题和上下文恢复矩阵。
python3 scripts/test-terminal-product-inquiry.py --matrix-only --mysql-option-file .local/mysql-client.cnf --race \
 --out docs/validation/terminal-product-inquiry/matrix

# 只读核对 active / 发布记录 / Nacos 四类文档；仅 SELECT 与 GET，绝不启动会 Seed 的服务。
python3 scripts/audit-product-inquiry-prompts.py --mysql-option-file .local/mysql-client.cnf --database xzxg_shop
python3 scripts/report-terminal-product-inquiry.py
```

另一台测试机可使用 `--mysql` 和显式 `SHOPAGENT_RAG_TEST_DSN`（同样必须测试库前缀），不得传业务库 DSN。无测试环境时脚本不能把跳过视为事务通过。本次有隔离环境且已实际运行。

## Prompt 实际来源与后续生效

只读审计保存在 `docs/validation/terminal-product-inquiry/prompt-audit/report.json`：2026-11-05 数据库两项 `tool_call_protocol` / `memory_retrieval` 均为 active **v1**，published_at 为 2026-10-28；独立发布记录表未找到这两项的记录，不能据此编造发布操作历史。两项内容均与本次建议不同，已保存当前内容、建议内容及 `*.published-to-proposed.diff`。

`Runtime.stringConfig` 对 `agent.prompt.*` 在真实 Store 存在时读取数据库最高 active 版本；没有则使用源码 fallback，**此分支不会再取 Nacos 覆盖值**。Nacos app/rag/infra 文档 GET 成功且未含本次两键，prompt 文档 GET 404。没有调用 Nacos Seed/Upsert/发布接口。启动 SeedAgentPrompts 只补不存在的 key，不覆盖已有 active，因此只改源码默认或仅重启都不能宣称旧 v1 已更新。

后续由操作者审阅两份差异，经现有 prompt 管理草稿/发布流程生成新 active 版本，并记录发布前后 hash/version；如现有发布流程会同步 Nacos，也需在那次明确授权的发布中完成，不在本任务执行。不要直接改写已有历史记录。程序代码的来源校验、记忆注入和在售查证需要正常构建/部署新后端才会进入运行进程；终端需要使用更新后的脚本。本次均未部署或重启。

发布后先以无付费的管理/trace 检查确认实际加载 hash、门禁及来源字段，再在单独授权下进行真实模型语义验收（首轮、带坏历史、多对象、真实排除、修正与复杂语义澄清）。实际账号能力、usage 校准及预算 enforce/reduce/recover 启用仍按 MEMORY_CONTEXT_PHASE1/PHASE2 的证据要求办理，本次保持现有 observe 和缩减/恢复开关不变。

## 增量补丁

`docs/validation/terminal-product-inquiry/incremental.patch` 相对于**本任务开始时工作区内容**生成，而非相对于 Git HEAD；manifest 记录每个文件的 before/after SHA256。它仅覆盖本次新增/修改代码、测试、说明及小型证据索引，完整验证原件在当前目录交付。不要在当前已含改动的工作区重复应用补丁；没有覆盖/回滚其他未提交工作。
