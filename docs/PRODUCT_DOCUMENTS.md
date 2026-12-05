> 2026-11-05 更新：当前商品知识读取、旧关联审计和受控兼容行为见 [KNOWLEDGE_COVERAGE_FIX.md](KNOWLEDGE_COVERAGE_FIX.md)。下文保留原交付历史；新实现不再以“有/无绑定文档”判断知识是否完整。新增 009 关系状态迁移，显式解绑不会被兼容或回填绕过；未标记历史关系默认不兼容读取，应用旧关联还需 `-review-unmarked-legacy` 的审阅确认。本次没有在业务库迁移/回填或发布。

# 商品与知识资料的可选关联

## 关系与兼容

`knowledge_documents.product_id VARCHAR(64) NULL` 是明确业务关联，索引为 `idx_knowledge_documents_product`。一个商品可有多份文档，一份文档最多一个商品，故不需要多对多关系表。历史行默认 NULL，不按名称、标题或单独的 source 值自动绑定。`knowledge_chunks.document_id/chunk_index` 仍表示文档与切分顺序，source 仍沿用上传文档 ID / 导入商品 ID 的原语义。

没有级联删除：商品沿用软删除，文档与关系保留。绑定到非 active 或已不存在商品的文档，在未限定的可用知识检索中也会被排除，不会变成适用于其他商品的通用依据。商家仍能从文档详情看到保留的关系；显式解除后文档恢复独立查询。未绑定本身不代表对所有商品适用。

所有写操作在服务端验证商家、商品、文档及归属。创建商品 + 默认 SKU + 文档关联为一个事务；上传 + 去重 + 完整片段 + 关联为一个事务。商家行锁保护同商家并发写，绑定再锁定目标行。相同绑定幂等，已绑定其他商品拒绝抢占；解除需携带 expected_product_id 以发现界面过期。数据库提交结果不明确时不会笼统返回成功，客户端保留表单并提示刷新核对。

## 接口

以下 `/api/v1` 省略。商家身份从登录态取得，不信任请求中的 merchant_id。

| 接口 | 用途 |
|---|---|
| GET /merchant/products?keyword=名称 | 本商家商品搜索，排除 deleted；返回完整商品详情（保留库存/描述供编辑） |
| POST /merchant/products | 原商品输入兼容，新增可选 document_ids 数组，仅接受本商家未绑定或已绑定此商品的资料，SKU/关联一起事务提交 |
| PATCH /merchant/products/{id} | 原编辑能力，商品与默认 SKU 事务保存；绑定请使用显式关联接口 |
| GET /merchant/products/{id}/documents | 本商家商品已关联文档，软删除后仍可查询保留关系 |
| POST /merchant/documents | 原上传输入兼容，增加可选 product_id；重复内容复用原文档，不传商品不解除已有绑定，冲突不抢占 |
| GET /merchant/documents?page=1&page_size=100 | 返回关联商品 ID、名称、状态；支持 product_id、unbound=true 过滤 |
| GET /merchant/documents/{id} | 本商家完整正文、哈希及实际保存片段，不以预览代替全文 |
| PATCH /merchant/documents/{id}/product | `{ "product_id":"目标ID或空串", "expected_product_id":"当前ID或空串" }`；明确绑定/解除 |
| GET /admin/documents/{id} | 管理员完整正文与片段详情；普通用户无权限 |
| POST /eval/rag | 原输入增加可选 product_id；不传保持全库独立检索 |

绑定跨商家返回 403（product_not_owned/document_not_owned），资源缺失 404，抢占或过期冲突 409（document_already_bound/association_changed）。未提供解除前置条件为 400。底层异常 500，前端显示安全消息，技术错误不直接给终端用户。

`search_knowledge` 同样支持可选 product_id，只扩展参数与说明，没有新增工具或强制调用。限定时只接纳此商品明确关联的文档，包括关键词召回和向量回表兼容路径；未绑定文档也不混入。scope 通道区分 product_not_found、product_unavailable、no_associated_documents（健康空结果）与 scope_query_failed。正文证据、字符限制、引用卡片和原来的预算机制不变，状态与 product_id 进入 observation/trace 和评测响应。

## 迁移与历史回填

本机已通过项目 `build/stop/start` 在确认的本地 `xzxg_shop` 完成增量迁移。未运行业务历史批量回填。应用和批量导入器的 Migrate 都会执行同一幂等迁移；独立 SQL 在 `backend/migrations/003_product_documents.sql`。迁移不会更新历史绑定、全文或 Milvus。

手动选择本机数据库执行（不要将命令改向未知生产库）：

```sh
cd /Applications/Supubble/ShopAgent
.local/tools/mysql/bin/mysql --defaults-extra-file="$PWD/.local/mysql-client.cnf" \
  --protocol=SOCKET --socket="$PWD/.local/run/mysql.sock" \
  xzxg_shop < backend/migrations/003_product_documents.sql
```

维护命令沿用显式 MYSQL_DSN，需先核验连接为目标本地/隔离库，不要打印 DSN：

```sh
source scripts/local-env.sh
go -C backend run ./cmd/rag-maintenance -migrate-product-links
go -C backend run ./cmd/rag-maintenance -product-links -limit 100
# 上一条默认 dry-run；检查报告后显式应用：
go -C backend run ./cmd/rag-maintenance -product-links -limit 100 -dry-run=false
# 分批后续游标（从报告 last_document 复制）：
go -C backend run ./cmd/rag-maintenance -product-links -limit 100 -after-document '上一批ID'
```

历史回填只接受导入器确定性 document/chunk ID 对、chunk.source 明确等于产品 ID、完整保存文本完全匹配、文档与商品同商家；缺失、截断、归属不符、冲突均跳过并报告。会同时修复该可靠导入 chunk 的明确 document_id，不改变 source。已绑定跳过，重复执行不重复新增。已在隔离库验证 dry-run、应用、重复执行，未对现有业务批量套用。

新导入的营销、FAQ、评价文档在导入事务中直接写入已知 product_id；同 ID 归属/绑定冲突报错，不静默改绑。没有重建或清空向量集合，历史向量同步仍留待后续阶段。

## 回滚

优先保留可空列和历史数据，仅恢复上一版应用二进制/源码构建；旧代码忽略新增字段。不要 git reset --hard 或整库覆盖现有工作。若必须删除 schema，先导出所有非空 document_id/merchant_id/product_id 作为关联备份，再停止新服务、部署旧版后按目标数据库执行：

```sql
ALTER TABLE knowledge_documents DROP INDEX idx_knowledge_documents_product;
ALTER TABLE knowledge_documents DROP COLUMN product_id;
```

该 DDL 丢失关联信息，但保留文档和片段；新代码再次启动会重加空列，所以先恢复旧程序。迁移前私有备份 `.local/run/product-documents/pre-migration.sql` 包含相关表，不应直接恢复覆盖后来新增业务；需要恢复时按 ID 比对、定向处理。

仅清理本轮评测商品与关联，保留原四份资料、聊天、trace 和评测结果：

```sh
.local/tools/node/bin/node quality/evals/product_document_experiment.mjs cleanup \
  --manifest outputs/商品资料关联复测/condition_20261030T025526991Z_855559bb.json
# 默认 dry-run；确认定向列表后才加 --apply。
```

清理核验已登记 ID、归属、商品名称、文档正文哈希和额外关联；冲突即停止。先恢复原未绑定状态，再软删除本轮拥有的四个测试商品。不会自动删除旧验收资料。

## 验证

`backend/src/store/product_documents_integration_test.go` 覆盖新旧资料、跨商家、并发/幂等、解除、防抢占、严格商品范围、SKU、下架/删除、事务回滚、迁移与来源回填。HTTP 和实际工具 observation 测试分别在 `httpapi/product_documents_test.go` 与 `agent/product_documents_test.go`。模拟向量回表测试只证明范围过滤兼容，实际评测仍为向量 disabled。

```sh
# 隔离 MySQL 已准备且 DSN 库名必须以 rag_phase1_test 开头：
SHOPAGENT_RAG_TEST_DSN='root@unix(/private/tmp/shopagent-rag-phase1/mysql.sock)/rag_phase1_test?parseTime=true' \
  go -C backend test ./... -count=1
.local/tools/node/bin/node --test quality/evals/rag_quality_core.test.mjs quality/evals/rag_quality_report.test.mjs
```

测试自动创建独立数据库并清理；不对业务库执行异常注入。
