# Quality Evals

本目录按 `.ai/prd/质量体系需求_v1.md` 落地三类测评。测评数据统一放在 `quality/data/eval`，脚本输出 JSON 到 `quality/reports`。

## 1. Agent 端到端测评

输入：用户 query。

输出：`query -> answer` 集合，暂时不自动打分，人工检查答案是否合理。

```bash
node quality/evals/run_agent_e2e.mjs quality/data/eval/agent_e2e_queries.jsonl
```

补充场景集：

```bash
node quality/evals/run_agent_e2e.mjs quality/data/eval/agent_e2e_20_scenarios.jsonl
```

`agent_e2e_20_scenarios.jsonl` 覆盖导购、非导购、购物车动作、库存不足、图片降级、售后/优惠/订单等 20 类常见入口，用于快速冒烟当前 Agent 主链路。

## 2. Agent 意图分类单项测评

输入：用户 query + 预期一级路由 + 预期意图。

后端接口：`POST /api/v1/eval/intent`，该接口调用线上同一套意图分类函数，避免测评和线上链路漂移。

输出：`query -> route -> expected_route -> intent -> expected_intent -> correct`。

意图体系使用参考 prompt 的两阶段分类：
- 一级路由：`guide`、`non_guide`、`fast_product`
- 导购细分：`product_deep`、`compare_decide`、`outfit_styling`、`category_shop_brand`、`category_shop_no_brand`、`category_shop_complex`、`scene_solution`、`open_explore`

```bash
node quality/evals/run_intent_eval.mjs quality/data/eval/intent_cases.jsonl
```

非导购服务域二级分类测评：

```bash
node quality/evals/run_intent_eval.mjs quality/data/eval/non_guide_intent_cases.jsonl
```

## 3. RAG 召回测评

输入：搜索关键词 + 预期可召回数据。

后端接口：`POST /api/v1/eval/rag`。

输出：`keyword -> recalled -> expected_recall -> hit`。

```bash
node quality/evals/run_rag_recall_eval.mjs quality/data/eval/rag_recall_cases.jsonl
```

## 环境变量

```bash
API_BASE_URL=http://127.0.0.1:8080/api/v1
EVAL_USERNAME=user
EVAL_PASSWORD=user123456
EVAL_ADMIN_USERNAME=admin
EVAL_ADMIN_PASSWORD=admin123456
EVAL_REPORT_DIR=quality/reports
```

## 4. 小规模 RAG 质量基线（固定资料、人工审阅）

使用 `rag_quality_v1` 的 4 份合成资料 / 20 题，独立保存检索与真实 Agent/SSE 结果。不会调整模型、Prompt、检索权重或启用向量。

```bash
# 项目私有工具链
source scripts/local-env.sh
# 原文、切分和标准核验，无模型调用
go -C backend run ./cmd/rag-quality-verify
node quality/evals/run_rag_quality.mjs validate
# 默认仅预览；显式 apply 才通过现有上传接口安装资料
node quality/evals/run_rag_quality.mjs prepare
node quality/evals/run_rag_quality.mjs prepare --apply
# 默认只做检索，不调用生成模型
node quality/evals/run_rag_quality.mjs run
# 真实模型须显式启用；先冒烟，支持 case/数量限制
node quality/evals/run_rag_quality.mjs run --e2e --case SQ02,CQ04,NQ01
node quality/evals/run_rag_quality.mjs run --e2e --limit 3
node quality/evals/run_rag_quality.mjs run --e2e
# 修改某次 reviews.json 后，只重算统计，不重新调用模型
node quality/evals/run_rag_quality.mjs report --run outputs/RAG小规模质量评测/具体run目录
# 定向清理默认 dry-run，显式 apply 前会备份；不删除对话和评测记录
node quality/evals/cleanup_rag_quality.mjs
node quality/evals/cleanup_rag_quality.mjs --apply
# 评测器回归（无真实模型调用）
node --test quality/evals/rag_quality_core.test.mjs
```

每次运行建立唯一目录，保存 `run.json`、`attempts.jsonl`、逐题 JSON/Markdown、每次尝试 SSE/trace、`reviews.json`、`summary.json` 和 `report.md`。默认重试 0；显式 `--retries 1` 或 `2` 会记录所有尝试，统计使用最后一次尝试，旧记录不删。

检索保留 Hit@3 / MRR，并另外按目标文档全文做“全部预期原文句段覆盖检查”。无答案题不作事实覆盖的空集通过。生成必须走普通用户 API；未调知识工具/未取得目标证据记未覆盖，模型失败/规则兜底不冒充真实生成。答案关键词命中不自动算对；人审前保持 pending_review。

运行前会检查向量关闭、第一阶段接口契约、当前二进制/源码构建指纹。若源码变化，先记录非敏感设置，再按已有脚本构建重启、记录证明：

```bash
node quality/evals/rag_quality_environment.mjs before
bash scripts/dev.sh build
bash scripts/dev.sh stop
bash scripts/dev.sh start
node quality/evals/rag_quality_environment.mjs record-build
```

环境检查对比已有配置值和 Prompt 内容哈希，不写配置。完整操作及填写人审结论见 `outputs/RAG小规模质量评测-人工指南.md`。当前固定基线详见 `outputs/RAG小规模质量评测/基线总览.md`；每轮 report 是可重算的人审状态，首次基线快照保留不改写。
# 商品资料关联条件复测

本地可选关联说明见 `docs/PRODUCT_DOCUMENTS.md`，人工操作见 `outputs/商品资料可选关联-人工验收.md`，实际结果见 `outputs/商品资料关联复测/复测总览.md`。

`product_document_experiment.mjs prepare` 默认只预演；`prepare --apply` 才通过原商家 API 创建零库存评测商品并绑定登记资料。`verify --manifest FILE` 直接检查商品限定检索；`cleanup --manifest FILE` 默认 dry-run，只解除本轮关系并软删除登记商品，保留原资料和评测记录，显式 `--apply` 才执行。

`run_rag_quality.mjs run --condition FILE` 在新 run.json 中保存实验条件，仍默认只检索；真实 Agent 需 `--e2e`，支持原 `--case` / `--limit`。condition 只作为记录，不改原问题、事实或评分。新增商品目录与绑定属于新实验条件，不作同环境因果归因。`query_product_knowledge.mjs --product-id ID --query QUESTION` 是本地只读诊断，未指定 product-id 时沿用独立检索，不调用模型。
