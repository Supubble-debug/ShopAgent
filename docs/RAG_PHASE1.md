# RAG 第一阶段交付与操作

阶段结论（2026-10-29 16:27，北京时间）：用户在当前对话确认“我已验收完毕”，第一阶段关闭。下一阶段为向量索引可靠同步。此确认不扩大本阶段技术验证范围；向量同步、全局 token 预算和模型充分性判断仍未完成。下文各次验证与环境状态保留为历史记录。

2026-10-29。已对照 `rag改进项.md` 核验源码；仓库及上级目录未发现适用的 AGENTS.md。笔记的完整证据丢失、两次前缀截断及错误吞掉问题得到确认；笔记中的 outbox、摘要、模型充分性判断等仍是后续设计。

## 实现位置

| 文件 | 变更 |
| --- | --- |
| `backend/src/store/mysql.go` | 上传事务保存完整 content、document_id、0 起始 chunk_index；向量构建输入使用完整正文；商品约束读取失败也保留错误状态 |
| `backend/cmd/import-products/main.go` | 商品说明、FAQ、评价完整保存，预览限制为 160 字；为每条评价建立文档，保持原 chunk ID 与 source 商品 ID |
| `backend/migrations/002_knowledge_evidence.sql` | 可重复执行的已有库增量迁移；保留旧行的 NULL content，不伪造恢复全文 |
| `backend/src/store/knowledge.go` | 同样的幂等 Go 迁移入口；全文关键词 LIKE 召回、全文重排、关键词/向量/回表状态与 SQL 错误处理 |
| `backend/src/domain/types.go`、`backend/src/store/interface.go` | 结构化 RetrievalResult 与错误返回；Citation 旧字段保留，新字段为增量扩展 |
| `backend/src/rag/evidence.go`、`backend/src/agent/tools.go` | search_knowledge 返回完整 content，保留独立 snippet；按相关性选择、按 chunk ID 去重、显式裁剪 |
| `backend/src/agent/react.go`、`backend/src/agent/trace_schema.go` | 同轮多次知识工具调用共用字符预算；trace 保存实际 observation JSON、证据 ID/正文、限制与裁剪决策；降级 trace 状态为 degraded |
| `backend/src/rag/vector_milvus.go` | 区分配置关闭与尚未 ready；区分 embedding 与向量搜索失败，检查 HTTP 成功但服务 code 失败的情况 |
| `backend/src/httpapi/server.go`、`quality/evals/run_rag_recall_eval.mjs` | `/eval/rag` 返回实际选入证据、状态和预算；评测报告保留通道状态，可用 `expected_evidence_texts` 检查关键原文 |
| `backend/src/store/knowledge_backfill.go`、`backend/cmd/rag-maintenance/main.go` | 默认 dry-run、小批量、游标、幂等回填和统计 |

现有引用字段 `chunkId/title/snippet/source`、工具 `chunk_id` 及 `citation_refs` 协议保留。`source` 没有被重新解释：上传为 document_id，商品为 product_id。新 `document_id` 和 `chunk_index` 用于明确关联与顺序，并建立关联顺序索引。

## 兼容与状态

先执行增量迁移，再部署需要新列的代码。已有记录的 content 为空时，查询显式回退到原 snippet，`content_origin=legacy_snippet`，`document_id` 可为空、未知顺序为 -1；这不表示恢复了全文。回填后上传标记 `document_backfill`，商品说明/FAQ 标记 `product_document_backfill`；历史评价从旧导入器完整存放的 snippet 复制，标记 `product_import_snippet`，不宣称恢复了原先未保存的信息。

| 字段 | 语义 |
| --- | --- |
| execution_status=ok | 所有启用且执行的路径正常；主动关闭向量不会造成降级 |
| execution_status=degraded | 一条路径出错，另一条路径正常；保留它的证据。另一条健康但为空时也保持 degraded/unknown |
| execution_status=error | 所有实际可用证据路径失败，或没有任何可执行路径；工具 OK=false |
| evidence_status=no_match | 仅健康执行且没有匹配结果 |
| evidence_status=unknown | 有结果、降级或失败；未执行证据充分性判断 |

通道包括 keyword、vector、hydrate；必要时还有 facets。主动关闭为 disabled，未运行回表为 skipped；配置开启但未 ready 为 error/vector_not_ready。错误码包括 sql_query_failed、sql_scan_failed、sql_rows_failed、hydrate_missing_chunks、embedding_failed、embedding_empty、vector_search_failed、facet_read_failed。失败路径的部分读取结果会丢弃，避免把读取中断后的部分结果伪装成完整结果。向量命中但缺失正文 ID 也算回表失败。模型与评测可看到简短代码；用户提示使用通用中文，不透出 SQL、地址、凭据或上游响应正文。

`retrieval.evidence.max_chars` 默认 **12000 个 Unicode 字符**，可在现有配置中心调整。它限制单轮知识证据正文，多次 search_knowledge 共用；同一 ID 不会重复发送和计费。每次检索按相关性排序，优先保留高相关完整块，放不下的低相关块记录 dropped_char_limit；最高相关单块本身超过整轮上限时，明确记录 cropped_char_limit、truncated=true、original_chars 和实际发送字符数。已发的证据不会因后续调用而被改写或替换。trace 的 result/observation_json 是实际用于模型上下文的内容，evidence_budget 记录去重、裁剪、舍弃决策，limits 记录召回/Top K 参数。

这只是知识正文的字符预算，预览、标题、JSON、系统提示、历史及其他工具开销不在此上限内；不是 token 预算，也不保证模型总上下文容量。裁剪不做语义摘要，可能去掉事实；裁剪标志和 unknown 提醒消费者不要把它当完整充分证据。

## 迁移、dry-run 与回填

从 `backend` 目录执行，显式设置经过确认的目标 `MYSQL_DSN`（不要把实际凭据写入命令记录或报告）。维护程序没有默认数据库地址；不初始化基础业务表，不连接 Milvus。

```sh
cd /Applications/Supubble/ShopAgent/backend
# MYSQL_DSN 由当前安全环境提供
# 只迁移证据列和索引，不做历史文本回填
 go run ./cmd/rag-maintenance -migrate
# 默认 dry-run；每批最多 10 个上传文档 + 10 个商品片段
 go run ./cmd/rag-maintenance -backfill -dry-run -limit 10
# 确认 dry-run 结果后，执行相同小批次
 go run ./cmd/rag-maintenance -backfill -dry-run=false -limit 10
# 用上批输出游标继续；恢复时从最后成功完成的 ID 之后开始
 go run ./cmd/rag-maintenance -backfill -dry-run=false -limit 10 \
   -after-document '上批的last_document' -after-chunk '上批的last_chunk'
```

`-dry-run` 仅控制回填，显式 `-migrate` 会修改 schema。可用 `-timeout 5m` 设置维护超时。每个文档/商品片段独立事务，持锁校验后更新；出错停止并保留已提交部分的统计/游标。输出 recovered/product_recovered 在 dry-run 表示预计处理数，在实际回填表示已完成数；另有 unchanged、unmatched、notes 和最后完成游标。重复从头执行也不会新增重复 chunk。

也可由 DBA 在选定数据库中执行 `backend/migrations/002_knowledge_evidence.sql`。SQL 和 Go 两个增量入口均可重复执行；API 原有 Migrate 启动流程也会调用 Go 增量入口。迁移会增加列和索引，实际大表的 DDL 锁定时间需在目标环境评估。

上传历史资料从 knowledge_documents.content 重新 SplitDocument，只在片段数量、排序和旧预览均能逐项匹配时按原 ID 回填。无法可靠匹配时整篇跳过、保留旧 ID 和引用关系，在 notes 报告，后续按原始资料人工处理或重新上传；不会静默删旧块或新增一套引用。商品说明/FAQ 通过旧导入器的稳定 ID 找到对应文档并核对旧文本；评价按旧导入器完整 snippet 回填，并建立对应评价文档。未知商品布局、缺少商品原文、文本不一致会明确跳过。

## 已执行验证

使用项目私有 Go 工具链和 MySQL 8.4.13，在 `/private/tmp/shopagent-rag-phase1/` 初始化独立 datadir，仅监听 Unix socket。测试辅助库要求显式 SHOPAGENT_RAG_TEST_DSN 且数据库名前缀为 rag_phase1_test；每个集成测试另建并清理自己的数据库。不连接工作区当前业务库。

```sh
# 仅指向已经准备好的隔离实例，不要使用业务 DSN
export SHOPAGENT_RAG_TEST_DSN='root@unix(/private/tmp/shopagent-rag-phase1/mysql.sock)/rag_phase1_test?parseTime=true'
go test ./... -count=1 -v
go vet ./...
node --check ../quality/evals/run_rag_recall_eval.mjs
```

- 完整后端回归通过；未设置测试 DSN 时集成测试显式 skip，故障驱动、预算、重排、工具/端点评测单元测试仍可运行。
- 真实 MySQL：旧表增量升级，Go 和独立 SQL 各重复执行两次；上传事务、商品 upsert、旧行回退、回填 dry-run 不写数据、回填重复执行、游标小批次都通过。
- 查询失败、Scan 转换失败、rows.Err 读取中断、Close 中断；向量回表查询/Scan/读取失败、缺失 chunk；关键词失败后向量正文成功、反向降级、全部失败、主动 disabled、开启未 ready 均通过。
- embedding 失败、向量传输失败、HTTP 200 但 Milvus code 失败均通过；不调用真实模型或 Milvus。
- 同 chunk 两路命中及同轮重复工具调用不重复占预算；低相关块舍弃、超大单块裁剪及实际正文可追溯；评测端点保留兼容字段与三类执行状态。
- 回填集成样本：1 个上传块 + 3 个商品块恢复，1 个不匹配上传块跳过；重复执行 recovered=0、product_recovered=0、unchanged=4，chunk 数始终为 5。
- 实际维护 CLI：`-limit 1` dry-run 预计恢复上传 1 + 商品 1；实际恢复同样数量；重复执行恢复 0、unchanged=2。未重建或清空任何 Milvus 集合。

第 400 字验收：`TestKnowledgeFullEvidenceMySQLToModelObservation` 构造恰好 600 字资料，前 399 字只有“外”，第 400 字开始写“整鞋保修两年，鞋带仅保修三个月”。保存 content 为完整 600 字，snippet 为前 160 字且不含保修条款；MySQL 用“鞋带”命中。实际 observationForModel JSON 的 content 同时含两个条款和“仅”的限定，original_chars=600、truncated=false，evidence_budget.used_chars=600。该 JSON 与测试摘要保存在 `docs/validation/rag-phase1-validation.json`；完整执行日志在 `docs/validation/rag-phase1-tests.txt`。

## 环境边界与下一阶段

已核验本地启动脚本会写 vector.enabled=false，环境模板关闭 BOOTSTRAP_VECTOR_INDEX；未读取运行中业务库的配置，也未输出密钥。未对未知生产数据库执行迁移/回填。真实模型生成质量、真实 Milvus/embedding 联通与旧集合完整性、目标库规模下 LIKE/DDL 性能尚未验证。

未来向量构建会读完整 content，但既有 Milvus 向量不会自动变成全文向量，仍需后续有计划地重建/校验；本次没有重建、清空集合或实现 outbox/全量同步。既有文档 status=indexed 沿用历史语义，不能证明向量就绪。AI 摘要、模型充分性判断、全局 token 预算、跨调用证据替换、客户端重构均未实现。初次交付的证据到达通过确定性的存储、工具 observation 与端点测试证明；后续真实生成验证见下节。

工作区原有 .gitignore、README、mysql.go 商品分页修复及本地 scripts/outputs 等修改均保留，未覆盖无关变更。


## 配置 Key 后的真实生成补充验证（2026-10-29）

只读核验 Nacos：千问 Key 已配置、ai.enabled=true、active_provider=qwen，vector.enabled=false。未输出密钥、未修改配置。

新增 `backend/src/agent/knowledge_live_test.go`：必须显式设置 `SHOPAGENT_RAG_LIVE=1`，否则跳过，普通回归不会触发付费模型调用。同时需要隔离 MySQL 测试 DSN。测试使用新源码上传 600 字资料，保修条款仍从第 400 字开始，经 MySQL 和真实 search_knowledge observation 送入项目 LLMClient.Complete。读取当前配置中心的实际模型选择结果，不将“模型调用返回成功”自动视为答案质量通过。

执行的真实模型为 **qwen3.7-plus**（由当前角色模型配置选出），服务域名 dashscope.aliyuncs.com；本次模型调用耗时 **2910 ms**。回答包含：

> 整鞋：保修两年。鞋带：仅保修三个月。

两个事实与限定条件检查通过，引用了本次实际 chunk ID。完整回答、实际 messages、observation 和检查结果在 `docs/validation/rag-phase1-live-generation.json`，测试日志在同目录的 `rag-phase1-live-generation-tests.txt`。本次仅执行一次真实调用，并非生成质量评测集；回答还指出资料没有给出其他适用限制，未据此评估所有回答质量维度。

复现方式（在 backend 目录，Nacos 必须可读且目标模型已启用）：

```sh
# SHOPAGENT_RAG_TEST_DSN 必须指向隔离测试库
SHOPAGENT_RAG_LIVE=1 \
SHOPAGENT_RAG_LIVE_REPORT=/Applications/Supubble/ShopAgent/docs/validation/rag-phase1-live-generation.json \
go test ./src/agent -run '^TestKnowledgeLiveGeneration$' -count=1 -v
```

边界：这是“隔离 MySQL → 实际工具证据 → 真实模型”的验证，工具证据由测试直接提供，不验证模型自动选工具、完整 ReAct/SSE 流程或正在运行服务的部署状态。只读检查当前本机运行的 `/eval/rag` 返回 HTTP 200，但尚无 execution_status/evidence_status/channels 字段，仍暴露改造前的接口契约。当前运行服务需要重新构建和切换，才能在页面使用新 RAG 路径。本次没有重启业务服务、没有迁移/回填其数据库，也没有修改用户新配置或 frontend 已有变更。检查结果在 `docs/validation/rag-phase1-running-service-check.json`。隔离测试实例使用后已关闭。


## 可实际操作的人工验收交付更新（2026-10-29）

上节“运行服务尚未切换”是配置 Key 后首次检查时的历史结果。现已按项目 `scripts/dev.sh build/stop/start` 构建并切换本地服务，备份知识表后对已确认的本机 `xzxg_shop` 执行了本阶段增量迁移；未自动回填旧业务资料。所有本地依赖运行，API 与后台可访问。

已通过现有商家页面上传 A/B 唯一验收资料，并通过现有 `scripts/chat-user.mjs` 实际试走改造前、改造后和无答案对话。真实旧版漏答，对应 tools 只有 160 字；新版回答两个保修期与适用限制，对应 search_knowledge 完整正文 600 字，下一轮真实模型输入包含第 400 字条款。向量仍为 disabled，不将本次结果当作向量效果证明。调试页在关闭向量时的空值白屏已做小范围修复，现可实际查看 trace。

完整 5 分钟路线、用户专用尚未上传的 C729 资料、5 个场景、真实前后对照、内部诊断与定向清理方法保存在 `outputs/RAG第一阶段-人工验收.md`。所有试走记录和状态在 `outputs/RAG第一阶段-验收证据/`，其中 `人工验收状态.json` 明确区分 Agent 已验证和用户待验收。用户没有被代替宣布验收通过。清理只试过 dry-run，实际删除未执行以保留体验资料。
