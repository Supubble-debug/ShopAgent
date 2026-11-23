# 商品重排需求传递修复（2026-11-14）

> 后续的跨轮有效需求、旧条件清理、价格边界及真实模型实测见 [第二阶段交付说明](PRODUCT_REQUIREMENTS_PHASE2.md)。下文保留第一阶段的实现及当时边界。

本次修复将服务端取得的本轮可信用户原文传给商品重排，并保留现有结构化条件。它修复需求传递，不证明模型理解正确，也不实现预算、重量等通用硬过滤。

## 核对结果与最小改动

- `runtime.go` 已将当前 `UserMessage` 和历史记录放入 `withProductUserSources`。`product_user_evidence.go` 的 `productUserSources` 同时支持运行上下文和按运行读取可信消息记录，并使用现有账号、会话、消息身份校验。复用这条来源，不从 ReAct 提示、助手回答、摘要或工具参数恢复原文。
- `react.go` 将同一上下文传入工具执行；`read_tool_arguments.go` 的工具契约无需增加参数。没有修改这些文件或已发布 Prompt。
- 修改前 `tools.go` 的模型重排调用只发送 `rerankQuery(query, structured)`。现在在否定来源核验和现有排除执行之后，用同次核验取得的 `sources` 构造内部 `productRerankInput`；召回及规则排序仍使用原来的工具关键词。重复调用和关键词调整均重新使用绑定于本轮的可信原文。
- 本轮原文只在重排 query 中出现一次，再附召回关键词、正向条件、已核验负向条件，以及本轮原文更正、允许、例外和优先级优先的说明。历史引用仍留在现有来源核验 trace，无需逐项重复引用。
- 候选 `ProductCard.Price` 已存在，补充序列化为 `price`。没有新增逐商品查询。
- 重排返回零个有效结果时进入现有错误/规则降级路径，避免将空响应标记为模型重排成功。
- 新增 `product_rerank_input.go`、请求记录测试和 HTTP 兼容测试；现有 `relevance_test.go` 仅调整内部函数入参类型。保留工作区原有修改，没有提交或部署。

## 实际请求对照

以下内容来自**真正经过 LLMClient.Rerank 序列化、由 HTTP RoundTripper 记录的请求**，供应方为可控模型替身，不是线上真实模型。修改前通过 Go overlay 加载任务开始前保存的 `tools.go`，没有回滚工作区；四个回归断言均如预期失败。完整 query/documents 保存在 [request-comparison.json](validation/product-rerank-input-20261114/request-comparison.json)。

多条件问题修改前：

```text
用户需求：运动鞋
正向约束：{"terms":["轻便","透气"]}
```

修改后：

```text
本轮用户原文：帮我推荐一双运动鞋，预算500元以内，夏天通勤穿，每天步行约一万步，希望轻便透气、外观简洁，品牌不限。
召回关键词：运动鞋
结构化条件仅作补充；含义冲突时以本轮用户原文的更正、允许项、例外和优先级为准。
正向约束：{"terms":["轻便","透气"]}
```

对应 documents 新增 `price: 699.00`，其他候选字段保持原有内容。测试故意使用高于预算的候选，并验证仍可能返回，以防把传递预算误报成价格硬过滤。

其他记录：

| 用户输入 | 修改前实际缺失 | 修改后实测 |
| --- | --- | --- |
| 帮我找一双适合夏天通勤的运动鞋，不要太厚重。 | 季节、通勤；旧代码已自动保留核验后的“太厚重”负向项 | 完整原文一次，原有负向项仍附加 |
| 厚底没关系，但不要太重。 | 允许厚底及否定重量的原文 | 完整原文一次，未添加“排除厚底”条件 |
| 优先防水；如果更轻可以接受普通鞋面，预算600以内。 | 优先级、条件例外、预算 | 完整原文一次 |

以上验证的是传输的内容及结构，不是替身对自然语言的真实理解能力。

## 多轮边界与信息不足

继续使用已有否定来源核验、有效条件计算、允许/撤销处理、商品身份及相关性门控，未放宽任何校验。请求记录测试覆盖历史 `不要Example` 后本轮允许 `Example`，确认撤销的排除不再附加到重排。

通用历史条件的完整性仍有明确限制：`ProductUserSources.History` 是窗口内原始记录，没有可供该工具直接使用的本轮任务范围与有效条件投影。另有可选结构化记忆选择/来源关系机制，但现有商品工具上下文只承载原始记录，并未绑定本轮任务 scope；不能仅凭历史存在或摘要判断同一选购任务。因此本次没有将整段历史或所有旧条件送入重排，也未新增记忆或需求提取调用。有历史时标记 `history_status=insufficient_task_scope`；无历史时 `not_provided` 也只表示本次来源未提供历史，不表示不存在更早需求。

实测“预算500以内”后本轮“预算改成800以内，厚底可以，只要轻”，随后两次工具关键词缩短：两次重排都收到完整当前更正，不包含历史500预算、其他任务的手机预算或助手编造的红色偏好。**这不证明更早未重述的场景、预算、偏好已经完整继承。** 现有结构化正向条件仍会附加；若模型填写过时条件，只能由本轮原文及优先说明表达冲突，服务端没有新增通用条件冲突解析器。

## 长输入与可观测性

核对 `llm.go`：Rerank 独立于 Chat Completions 请求预算流程，原先没有重排预算检查。此次复用 `modelbudget.ByteCounter` 的保守估算，对已知重排模型检查单项、文档数量及 `query估算 × 文档数 + documents估算总和`，超限进入现有错误/规则降级，不截断原文。根据[阿里云重排接口文档](https://help.aliyun.com/zh/model-studio/rerank)，`qwen3-vl-rerank` 文本单项上限8,000 tokens、100个文本候选、总请求120,000 tokens；`qwen3-rerank` 单项4,000、500个候选、总请求120,000。供应方超限返回错误，不截断。

估算不等于精确 tokenizer，可能过早降级；未知模型标记 `unknown_model_limits`，由供应方实际响应决定成功或失败。没有修改模型配置或运行配置。超长原文依然保留于诊断文本（按现有机制脱敏），没有伪装成已提交或成功。

现有 `tools.search_products.rerank` trace 和结果 `rerank` 新增：

| 字段 | 含义 |
| --- | --- |
| `requirements.recall_query` | 召回关键词 |
| `requirements.source_status`、`source_message_id` | 可信当前来源、缺失、身份不足或无效；不代表完整多轮需求 |
| `requirements.requirements_text` | 准备提交的完整需求文本，trace 使用现有密钥脱敏；结合调用标志判断是否实际提交 |
| `requirements.history_status` | 历史是否缺少可信任务范围 |
| trace 的 `constraints`、`negative` | 原有结构化条件及核验后负向条件 |
| `input_budget_status` | 未尝试、估算范围内、估算超限或未知模型限制 |
| `model_call_attempted`、`model_call_succeeded` | 是否进入模型调用、是否获得有效重排结果；不能用 `enabled` 替代 |
| `provider`、`fallback`、`error` | 保留原有供应方、规则降级与错误信息 |
| `requirements_satisfied=not_verified_by_transmission` | 传输不证明全部条件满足 |

模型成功时 trace 状态为 `ok`，失败/超限为 `degraded`；未调用模型为 `skipped`，是否执行规则排序另看 `provider=rule`。模型关闭时也记录来源和需求准备状态。

## 验证与兼容证据

1. 后端全量：通过项目脚本 `scripts/test-terminal-product-inquiry.py --mysql-option-file .local/mysql-client.cnf --out docs/validation/product-rerank-input-20261114` 执行 `go test -json -count=1 -timeout=240s ./...`。1,790项（含子测试）通过、0失败、1跳过。仅 `TestKnowledgeLiveGeneration` 因未开启付费真实供应方调用而跳过。证据见 [mysql-summary.json](validation/product-rerank-input-20261114/mysql-summary.json) 和完整 `mysql-tests.jsonl`。
2. 最终补充测试及相关回归的 `-race`：683项通过、0失败；3个 MySQL 专项因此轮未设置隔离 DSN 跳过，MySQL 非竞态回归已在上一步运行。覆盖新增本轮来源、存储来源、ReAct 重试、历史排除撤销、HTTP 评测、模型关闭/失败/空结果、来源及否定失败、长文本尾部和密钥脱敏。见 [race-summary.json](validation/product-rerank-input-20261114/race-summary.json)。
3. `go vet ./...` 通过，输出为空；相关文件格式和空白检查通过。
4. `/api/v1/eval/products` 的 HTTP handler 实测：原有参数得到200，候选与 query 实际送达本机替身，缺原文时 `source_status=unavailable`，query明确标记兼容关键词，没有伪造用户原文。带可信运行来源的内部评测则实际提交存储取得的原文。
5. 参数契约、路由、公开请求类型均未增加必填字段。相关读工具、商品相关性及否定校验现有回归通过；不改购物车、订单、优惠券、图片搜索或资料问答实现。

初次在受限沙箱运行新增 HTTP 测试时，本机监听端口被拒绝；随后以测试权限运行的全量和竞态检查均通过。不是产品代码失败。MySQL 始终使用项目 `internal/ragtest` 自动创建并清理的 `rag_phase1_test_*` 数据库，测试进程未取得业务 DSN。未修改业务数据或业务库表结构、历史数据、运行配置或已发布 Prompt。

上述离线阶段没有调用线上真实重排模型；其结论限定于实际 HTTP 输入、现有服务端校验/降级与兼容性。后续经授权的真实模型验证见下文，依然不证明商品满足预算、重量或所有语义要求。

## 本机运行环境更新

已按后续授权执行 `bash scripts/dev.sh build`，重新生成实际运行的 `.local/tools/shopagent-api`，配套前端构建也通过。随后通过现有 `dev.sh stop`、launchd 启动描述及 `dev.sh start` 重启服务；仅在此次启动环境中设置 `RUN_MIGRATIONS=false`，避免无关业务库迁移。已核对新进程实际执行路径、启动时间以及新二进制的需求传递标记。

- 运行地址：`http://127.0.0.1:8080/api/v1`；健康接口返回 `{"status":"ok"}`。
- 终端 `API_BASE_URL` 未设置，使用上述默认地址；已实际执行 `.local/tools/node/bin/node scripts/chat-user.mjs --check`，演示用户登录、购物车和优惠查询通过。
- 更新前再次执行本次相关 agent/httpapi 回归，两包均通过。重启前后118项运行配置、30项数据库 Prompt 的摘要一致，不需要发布或覆盖 Prompt/Nacos 配置。
- ADB 两次检查均无连接设备。现有生成的 debug BuildConfig 默认地址是本机8080，但无法读取未连接手机保存的 `api_base`，因此不宣称安卓地址或实际连接已经验证；没有重新构建或安装无须更新的客户端。
- 真实功能验证已完成：自动审批最初拦截了交互终端启动；用户随后明确授权将两条列明请求及必要上下文发送至现有 DashScope 模型。通过 `scripts/chat-user.mjs` 在两个独立新会话中发送这两条请求，均完成。第一条触发1次、第二条因 Agent 重复检索触发2次真实 `qwen3-vl-rerank`，共3次均 `model_call_succeeded=true`、`fallback=false`、`provider=dashscope`，未修改模型配置。每次 trace 均包含完整本轮原文一次。

部署产物摘要和上述状态见 [runtime-deployment.json](validation/product-rerank-input-20261114/runtime-deployment.json)。

## 真实模型验证明细

| 请求 | 运行记录 | 实际召回关键词 | 实际结果 |
| --- | --- | --- | --- |
| 夏天通勤运动鞋、不要太厚重 | `run_1794622051849784000` | `透气轻便运动鞋` | 1次真实重排成功；季节、通勤、否定原文完整保留，附加已核验负向“太厚重” |
| 预算500、夏天通勤、一万步、轻便透气、简洁、品牌不限 | `run_1794622103294182000` | 两次均为 `运动鞋` | 2次真实重排成功；两次都完整保留本轮原文，结构化 terms 调整为增加“休闲”也未影响原文 |

第一条曾出现一次 `unverified_negative` 工具参数失败；Agent 更正后成功，最终重排仍附加有效负向条件，没有绕过现有核验。记录见 [live-case-1.json](validation/product-rerank-input-20261114/live-case-1.json)、[live-case-2.json](validation/product-rerank-input-20261114/live-case-2.json) 和 [live-summary.json](validation/product-rerank-input-20261114/live-summary.json)。这些文件来自运行服务的 trace，不是供应方网络抓包；实际 HTTP query/documents 序列化另由前述可控替身测试覆盖。

第二条实际回答明确提示候选超预算，但仍列出647.93元的参考商品。这进一步说明完整传递预算不代表价格硬过滤已执行，更不代表全部条件已满足。没有额外发送其他真实购物请求；未加购、下单、支付或修改商品。
