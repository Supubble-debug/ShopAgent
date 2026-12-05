# 固定合成资料与 20 题标准 v1

这些原文和用例由实现助手离线固定撰写，待评 Qwen 模型没有参与原文、标准答案或裁判。它们不是用户已经人工审定的标准；用户可对照支持句段复核。所有对象均为虚构测试用品，不代表真实商品承诺。

顺序：先写 documents.json/txt 原文及逐句事实 → 用后端实际 rag.SplitDocument 和 SHA256 核验 → 再建立 cases.jsonl 的提问、对象/数值/单位/条件/例外、支持原文和人工标准。verified.json 保存真实切分的 8 个块及事实位置。每份首块 600 字，首条事实从第 400 字开始；第二块放条件、例外和维护规则，因此有跨块多事实题。

问题分布：single_fact 5；condition_exception 5；multiple_facts 4；no_answer 3；synonym_scene 3。无答案题只限定指定资料；不声称全知识库不存在答案。同义题用虚构产品名称定位，但不用规则原词；该小样本不证明通用语义召回能力。

验证：

```sh
cd /Applications/Supubble/ShopAgent
source scripts/local-env.sh
go -C backend run ./cmd/rag-quality-verify
node quality/evals/run_rag_quality.mjs validate
```

`prepare` 默认 dry-run，`prepare --apply` 才用现有商家上传接口写入。实际文档/chunk ID 在 `.local/run/rag-quality/registry.json`。不把环境 ID 固化为标准答案；每次通过来源哈希、文档 ID 和实际切分关联。

2026-10-29 元数据表述校正：初次运行快照中的“人工编写”意为离线预设，现明确改成“实现助手离线固定编写”。这不是用户人工审核。校正只改 notes/gold_authoring，已逐项断言所有问题、预期事实、支持句段和判定标准与已运行快照完全一致；原始 run.json 不改写，原文哈希不变。
