# 商品知识覆盖与资料不足收尾修复（2026-11-05）

本次保留全部既有未提交工作。没有付费模型调用、业务库写入/回填/迁移、Nacos 写入、Obsidian 修改、部署或重启。真实原请求没有重新执行。实现和测试均在当前工作区；运行进程尚未获得这些修改。

## 原始真实证据与失败基线

只读核对消息 `terminal_1fad86a7-6ada-41a0-a4f5-d73828ae8fa6`、run `run_1793864657055300000`，原问题实际带 Markdown：`**M5** 与 **M5 Pro** 芯片的具体性能差异`。脱敏证据在 `docs/validation/knowledge-coverage/original-trace/evidence.json`。审计仅执行 READ ONLY 事务中的 SELECT，然后 ROLLBACK；不导出完整对话、模型原始提示或凭据。

原六次工具：前三次全库知识搜索返回跑鞋、iPhone 等片段；第四次商品搜索取得 `p_digital_012`、`p_digital_006`；第五、六次商品知识搜索因 `no_associated_documents` 提前返回。generation 为 fallback、reason=step_limit、protocol_complete=false，原 run 业务状态为 completed；不是供应商技术故障。11 条模型预算记录均为 attempt=1、retry_count=0，没有上下文恢复。

两款商品共有 **19 条**旧片段（10/9），明确绑定文档均为 0；此外存在 **9 份**按导入规则命名、未绑定的 FAQ/商品说明文档。9 条片段与其配对文档的完整文本 SHA256、确定性 ID、商品/商家归属吻合，列为**待历史关系审阅**候选；另外 10 条评价缺少配对文档，不从 source 值或评价格式猜造可靠关联。业务库尚无 product_link_state，不能证明旧记录从未被解绑，业务修复量为 **0**。

先新增失败测试，再改实现：`TestKnowledgeCoverageLegacyWithPartialBindingMySQL`（无绑定、部分绑定）、`TestKnowledgeCoverageIdentityBeforeCandidateLimitMySQL`、`TestKnowledgeCoverageFinalOpportunity` 在原实现下全部失败，共 5 个失败项（含子测试）。`red/mysql-tests.jsonl`、`red/mysql-summary.json` 保留原红灯证据，不是模型预设正确文案的验收。

## 分层读取与适用范围

`SearchKnowledgeByPlan` 对 product_id 且未指定文档的请求，进入同一只读可重复读快照：

1. 读取此商品明确关联、indexed 的资料，结合已知商品标识，而非只读关键词正好命中的片段。
2. 补查可信导入旧片段：确定性 product/chunk/document ID 关系、source 的该导入语义、完整正文相等及 SHA256、同商家、当前商品有效；文档和 chunk 不得已有冲突关系。**即使第一层已有内容仍继续**。
3. 有界发现未绑定资料。标题、品牌、商家、Pro 等泛词不产生商品适用性；需要明确声明的适用商品/型号/芯片/系列，并校验当前已知型号和代际。相关来源仍不等于所问事实充分。

优先使用现有 `KnowledgeDocumentInput.metadata`，不增加模型或工具参数权限。例如：

```json
{"applicability":{"models":["Studio"],"chips":["Z9 Pro"],"product_ids":["p_example"]}}
```

各非空轴均须与当前对象匹配；多个值是可选适用对象，合法比较可覆盖多个商品。单独品牌/系列而没有精确商品或代际不能当作商品适用证据。也支持正文前 512 字中的有限声明行：`适用商品：`、`适用型号：`、`适用芯片：`、`适用系列：`。这不是任意自然语言理解。来源只声明 `general_only=true` 或“适用范围：通用原理/通用说明”时，只能作为通用解释，不能提供特定型号参数。

新上传独立资料写入 independent 状态，明确关联写入 bound，显式解除写入 detached。detached、失效/删除、其他商品绑定、其他明确 document_id、归属和代际冲突不由兼容路径恢复。新导入器同样拒绝复活 detached 资料。已有 source 可能指文档、商品或其他来源，因此绝不单凭 `source=product_id` 自动挂回。

**历史关系未标记的默认保护**：新列的历史默认值为空，不代表从未解绑。未经审阅的旧兼容读取默认关闭；关联标记未知的独立资料也不自动扩大到商品。仅在审阅导入/解绑证据后，才可显式启用 `retrieval.coverage.legacy_compat_enabled=true`。已修复为明确关联的资料不需要该开关。即使启用，已知 detached、冲突、无完整配对来源仍被拒绝。本次只在历史完全已知的隔离 fixture 中启用，没有修改运行配置。

明确 document_title/document_id 的请求继续走原严格来源定位，歧义、冲突、未找到分别返回；不会进入三层补查或扩到其他文档。关键词漏查时原有同一已解析文档的有界补读仍保留。

## 预算、召回与证据边界

| 配置 | 默认 | 硬边界 |
| --- | ---: | --- |
| retrieval.coverage.max_queries | 6 | 最多 6 个 SELECT（事务控制另计） |
| retrieval.coverage.max_candidates | 40 | 最多 60；三路径分配候选份额，额外一行仅检测截断 |
| retrieval.coverage.max_body_chars | 24000 | 最多 48000 Unicode 字符，包含发现路径的声明预读及选中正文 |
| retrieval.coverage.timeout_ms | 2500 | 最多 5000ms，并服从外层取消/截止时间 |
| retrieval.coverage.legacy_compat_enabled | false | 必须先审阅历史关系；不覆盖显式解绑 |

先读取有界元信息、长度/哈希和声明，再一次回表读取符合总正文额度的选中 chunk；快照内不会把并发改绑或正文变化混入已验证来源。查询/候选/正文/TopK 额度耗尽均保留 真实读取 partial、paths、decisions、gaps、实际查询数及使用量。未证明语义充分时 `sufficiency=unverified`，不会因“找到资料”升级为事实充分。

全库召回在 **SQL LIMIT 前**保护带数字的明确型号/代际（例如 Z9、Z9 Pro、RTX 5090），再对排序及向量候选做同样身份校验。单独 Pro/Max 等泛修饰词不是代际身份，不能靠它覆盖明确型号。未扩大 TopK、未开启付费重排，也没有硬编码 M5 或 MacBook。比较可匹配任一明确目标；商品适用性仍由分层范围单独核验。测试中 8 条低 sort_order 的 Pro 跑鞋/手机干扰不能挤掉后面的 Z9 Pro 片段。

每项保留 evidence_path、applicability、evidence_kind、authority、原 chunk/document ID。宣称的适用范围也标 unverified；营销、评价、FAQ 名称、用户上传的“manual”类型均不自动变成已验证官方来源。observation 的 claim_boundary 明确禁止用这些材料或模型常识拼精确官方核心数、带宽和同条件跑分。泛化资料只能说明通用内容，事实缺口由最终回答如实表达。

查询状态与业务结果分离：健康空为 no_match；相关来源/部分绑定记录覆盖状态与未验证充分性；只有实际裁剪/额度不足才标 partial；部分查询失败保留 degraded 和可用证据；数据库/回表全部失败保留真实 error。范围内未取得信息不代表“知识库完全没有”或“全文未记载”。

## 收敛和正常最终成文

原最多 6 个决策机会保留，并明确预留 **最多 1 次**仅成文调用，总计最多 7 次主模型逻辑调用（不含原有 planner/辅助角色，供应商有限恢复另按现有策略）。六步用完、搜索预算到达、同目标没有新增证据或完全重复查询时，最后一次 observation 仍进入该请求。不得执行此调用提出的新工具/skill，不重启 Runtime/ReAct、不重新执行业务写入。

重复按规范参数和实际商品/文档/代际目标区分；两款商品、两份文档各查一次不是重复。完全相同的只读查询复用原结果，不再次查库；同目标连续两次没有新增相关来源/正文时收敛，改写泛词不能无限刷新预算。只对商品/知识读取启用，不缓存或重定义业务写动作身份。

预留调用复用 `streamReactStep`、modelbudget、上下文缩减/恢复、Run 时限、取消及正文协议。它必须产出完整 final；真实 HTTP 错误、超时、取消、不闭合协议仍为实际失败/partial/canceled，不会伪装健康无匹配。若模型无视最终成文要求继续输出工具 JSON，记录 final_protocol_error，不能执行该工具或无限重试。

`generation_status=success` 和 protocol_complete 只代表完整成文；answer_quality 独立记录 insufficient_evidence/evidence_unverified/evidence_query_failed/unknown，不宣称事实正确。健康的资料不足说明可 completed/success；预留收尾的 termination_reason 保留 step_limit_finalized、repeated_query_finalized 等触发来源。step_limit 不再统一映射“回答服务暂时异常”；历史旧记录不被改写。终端、Android 对 generation_status 和缺失历史 generation 的处理保留，新质量值不会被当成服务故障。

## 只读审计与受控回填

首选新入口，默认 dry-run、只读事务、不执行模拟 UPDATE；每批最多 100 个 chunk、按 last_chunk 续跑：

```sh
# 以下 MYSQL_DSN 必须由操作者明确选定；不要 source 含业务配置的 local-env。
# 本次实际应用仅在 ragtest 自动创建的隔离库中测试。
MYSQL_DSN='<explicit-reviewed-target-dsn>' .local/tools/go/bin/go -C backend run ./cmd/rag-maintenance \
  -coverage-links -limit 100 -timeout 30s

# 先审阅 full text hash、ID、归属、冲突和历史关系记录，再显式应用。
# 未标记关系状态若未经 review-unmarked-legacy 确认，返回 state_review_required，不写入。
MYSQL_DSN='<explicit-reviewed-target-dsn>' .local/tools/go/bin/go -C backend run ./cmd/rag-maintenance \
  -coverage-links -dry-run=false -review-unmarked-legacy -limit 100 -after-chunk '<last_chunk>' -timeout 30s
```

报告区分 recoverable、already_correct、conflict、unknown_source、missing_material、skipped、state_review_required 和 restored，含具体原因、哈希和关系历史审阅要求。确认参数只能表明操作者已经核对历史，不能创造历史证据；若无法确认是否解绑，保留待审，不启用兼容或应用。

实际修复逐条事务重检，遵守商家/商品/文档/chunk 锁和归属规则；不抢占其他 document_id 或商品，不改变 source、chunk ID 和引用。原 `-product-links` 同样增加未标记历史状态的审阅门槛；不与自动迁移混用。重复、并发执行不会产生新 chunk 或重复更新已正确关系。评价缺少原始导入文档的情况留待找到完整导入来源后单独审核，本次不从格式自动造文档。

新增幂等增量迁移 `009_knowledge_coverage.sql`，常规 MigrateProductDocuments 也会补此列。它只加列，不回填历史关系、正文或向量。业务库**未执行迁移**；后续部署前须由明确授权的操作执行迁移、审阅上述报告，再决定小批量回填/是否启用旧兼容。不要把本机当前无标记的 9 个候选直接当作已安全修复。

## 可复跑验收与结果

```sh
# 原真实 trace 的只读核对；不会触发模型或重新发送原请求。
python3 scripts/audit-knowledge-coverage.py --mysql-option-file .local/mysql-client.cnf --database xzxg_shop
python3 scripts/audit-knowledge-prompts.py --mysql-option-file .local/mysql-client.cnf --database xzxg_shop

# 完整实际隔离 MySQL + 本地 HTTP 模型 + race；清除业务 DSN/模型 key。
python3 scripts/test-knowledge-coverage.py --mysql-option-file .local/mysql-client.cnf --race \
 --out docs/validation/knowledge-coverage/final
# 快速新故障矩阵：加 --matrix-only 并另选 --out；默认不加 --mysql 时 SQL 用例明确 skip。
.local/tools/node/bin/node --test --test-reporter=tap scripts/*.test.mjs > docs/validation/knowledge-coverage/client-tests.tap
bash scripts/test-agent-recovery-android.sh > docs/validation/knowledge-coverage/android-tests.txt
python3 scripts/report-knowledge-coverage.py
```

另一测试机也可显式提供 `SHOPAGENT_RAG_TEST_DSN` 后使用 --mysql；库名前缀必须 rag_phase1_test，fixture 自动创建、迁移、清理，绝不使用业务库 DSN。

最终逐项矩阵、实际参数/范围、工具结果、模型输入和终态索引在 `results.json`，完整 Go JSONL、案例 JSON、TAP 与 Android 日志在同目录。覆盖旧片段+部分绑定、独立发现、同品牌/型号/代际/Pro 干扰、指定来源不扩散、显式解绑/失效/删除/冲突、营销来源限制、健康空/部分证据/故障、重复及多目标收敛、最终模型失败/取消/总时限、回填 dry-run/无审阅拦截/幂等/并发/引用稳定。已有文档关系、严格工具、知识字符预算、全模型预算、上下文恢复、写入幂等、SSE 重订阅一并回归。

| 隔离合成场景 | 主流式模型次数 | 实际工具次数 | 结果 |
| --- | ---: | ---: | --- |
| 两代际商品事实链（全库→商品→逐个商品知识） | 5 | 4 | 两个旧来源进入最终模型输入；completed/success，事实未认证 |
| 六个独立文档目标 | 7 | 6 | 第六份证据进入唯一预留成文，completed/success |
| 完全重复查询 | 3 | 1 | 复用原结果后成文，不再次查询 |
| 健康空、不同措辞同一代际 | 3 | 2 | completed/success，质量不足；不显示服务异常 |
| 最终 HTTP 失败 / 最终超时 / 总时限到达 | 各 3 | 各 1 | failed，保留实际生成错误 |
| 取消 | 1 | 1（在进入读取时取消） | canceled，无后续成文 |
| 两个并发关联修复，再重复一次 | 无模型 | 实际 MySQL 事务 | 物理 UPDATE 合计 2：document/chunk 各 1 次；chunk ID/source 不变 |

终端 **19/19**、Android 生产控制器 **4 组**恢复场景通过。完整 Go race **1450 项通过、0 失败**（含子测试），新故障矩阵 **28 项通过**，逐项见 results.json；唯一跳过为需要真实供应商的 TestKnowledgeLiveGeneration。

全量过程中曾有一次既有 TestMessageIdentityLostResponseAndRunCreationGapMySQL/concurrent 超时：只留下 running 行、0 事件和 0 trace，原因未确定。它发生在任何新检索/ReAct 活动之前；没有修改原订阅逻辑来隐藏它。定向 race 重跑 5 次全部通过（20 项含子测试），之后全量重跑通过。失败原件保留在 full-timeout，精确隔离库已清理，诊断在 subscription-timeout-cleanup.json。这个间歇性现象仍应跟踪，不能宣称原因已修复。

新商品事实链的业务 operation 数为 0；回填幂等结论来自隔离 MySQL 触发器计数，不是内存 spy。模型最终文案刻意使用协议占位文本，**不作为事实正确性的证明**。原始真实 trace、本地模拟供应商、真实隔离 SQL 和未进行的真实模型语义验收均分开标记。实际模型是否正确表达“已知搭载芯片，但缺核心数/带宽/同条件比较依据”仍待单独授权验收。

## Prompt 生效边界

只读核对的数据库 active：main_template v1、final_output_rules v2、tool_call_protocol v1；源码默认不是运行配置的覆盖来源。`Runtime.stringConfig` 真实 Store 存在时先读取数据库 active，找不到才使用源码默认，不再读 Nacos prompt map。Nacos app/rag/infra GET 成功但没有这三键，prompt 文档 GET 404。

本次新增知识边界由 `reactSystemPromptForPlan` 在已加载模板后追加 `knowledgeFinalRules`，预留调用另加 final-only 指令，不依赖发布新的默认 prompt。审阅文件为 `prompt-audit/runtime-knowledge-rules.txt` 与 `active-template-plus-runtime-rules.diff`，包含当前 active 版本/hash 和代码后缀 hash。它们只描述**新代码将如何组装输入**，不表示运行中的进程已更新。

后续生效：先审阅代码、迁移和来源审计，按授权部署新后端；检查实际 trace 的模板版本、后缀 hash 和查询路径。若运营选择调整数据库 prompt，使用现有草稿/发布流程，只发布审核后的必要差异并保留版本记录；不要把本次带出的前序工具协议差异自动一起发布。本次没有发布配置或重启。预算 observe/enforce、缩减和恢复仍遵循第一、二阶段配置，未改变实际账号能力或 usage 校准状态。

## 增量交付

`incremental.patch` 相对于本任务开始时的脏工作区基线，不能相对 HEAD 盲目覆盖。`incremental-manifest.json` 记录 before/after hash；两项额外文件的基线由精确反转本次已知编辑恢复，说明在 manifest 中。原有未提交修改保留。补丁只含本次实现、测试、说明和小型证据；完整 JSONL/模型输入证据另附当前验证目录。不要在已含本次修改的工作区重复应用。
