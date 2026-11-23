# 商品详细参数保存修复

验证日期：2026-11-12。

已检查适用父目录和项目目录，未发现适用的 `AGENTS.md`。

## 根因与修改范围

核实当前代码后确认：`ProductDetail` 已支持详细参数、适用和不适用信息，但 `ProductUpsertInput` 缺少对应输入；`insertProductWith` 和 `UpdateMerchantProduct` 均将三个 JSON 列固定写成 `[]`，分别造成新增数据无法保存、编辑丢失已有内容。商家表单也缺少维护与回显入口。

本次修改：

- `backend/src/domain/types.go`、`product_input.go`：复用 `ProductAttribute`，增加可选数组输入，区分省略与空数组，校验显式 `null`、数组类型和必需的参数名称、值；单位可选。只校验本次提交的字段。
- `backend/src/httpapi/server.go`：沿用原商品接口、鉴权和错误格式，非法参数在写入前返回 HTTP 400。
- `backend/src/store/mysql.go`：新增时按提交内容写入，未提交则使用 `[]`；编辑时通过 `COALESCE(?, 原列)` 独立保留未提交列。继续使用原商家锁、商品行锁、归属校验及商品/默认 SKU/资料关联事务，没有事务外读取旧参数再覆盖。
- `frontend/src/api/merchant.ts`、`frontend/src/pages/MerchantPage.tsx`：增加输入类型与现有表单维护入口，支持参数新增、修改、删除和可选单位；适用信息使用现有逗号分隔风格。编辑时回显，按字段记录修改，未操作的字段省略，全部删除后提交 `[]`。取消、切换编辑及保存完成时重置修改标记。
- 新增 `backend/src/domain/product_input_test.go`、`backend/src/httpapi/product_details_test.go`、`backend/src/store/product_details_integration_test.go`。

管理员现有页面及 API 仅管理商品状态，没有完整商品编辑表单。本次保留这一权限与功能边界，并验证管理员状态更新保留这三类详情。未增加平行保存接口、依赖、数据库迁移或历史数据修正。

## 保存约定

输入字段沿用写接口的 snake_case：`attributes`、`suitable_for`、`not_suitable_for`。读接口继续返回 `attributes`、`suitableFor`、`notSuitableFor`。

| 输入 | 新增 | 编辑 |
| --- | --- | --- |
| 省略某字段 | 对应列存 `[]` | 保留对应列 |
| 有效非空数组 | 保存提交内容 | 替换对应列 |
| `[]` | 存空数组 | 只清空对应列 |
| 显式 `null` | HTTP 400，不保存 | HTTP 400，不保存 |

三个字段分别处理。参数名称和值不能仅包含空白；单位不必填写。适用/不适用数组的元素必须是非空字符串。非法数组、类型错误和无效内容均在保存前拒绝；直接调用 store 也会校验内容。旧客户端省略新字段不受新校验限制，其余字段沿用已有默认、更新和 SKU 同步语义。

## 回归验证

全部数据库验证通过已有 `.local/run/generation-demo` 隔离 MySQL 实例进行，禁用网络，仅使用 `internal/ragtest.Open` 自动创建并清理的 `rag_phase1_test_*` 数据库。测试进程移除业务 `MYSQL_DSN` 和模型密钥，没有访问业务商品或未知环境。

新增测试覆盖：

1. 新增非空详细参数、可选单位和适用信息，响应与数据库读取完全一致；省略全部或部分新字段时保留空数组默认值。
2. 旧客户端只改名称、价格、库存时保留已有三类信息，并同步默认 SKU。
3. 分别更新、清空每一个字段，其他两个字段保持原值；随后旧客户端保存也不会恢复或丢失已清空状态。
4. 显式 `null`、错误 JSON 类型、`null` 元素、空白名称/值/人群内容以及“一个字段清空、另一个字段非法”的组合返回 400，原商品和 SKU 不变，不新增非法商品。
5. 跨商家编辑被拒绝；管理员状态管理保留详情。
6. 资料绑定中途失败时回滚商品、默认 SKU 和先前绑定；SKU 写入失败时回滚商品详情、名称、价格，保留原 SKU 和资料关联。
7. store 直接调用也拒绝非法内容；商品编辑仍要求使用显式资料绑定操作；成功保存只同步默认 SKU，额外 SKU 和已有资料关联保持不变。
8. 并发独立更新三个字段，同时执行旧客户端保存，最终全部内容保留。

检查结果：

- 通过 Go overlay 加载修改前的 store，新增 API 测试如预期因收到空参数而失败；工作区没有回退。
- 商品参数、默认 SKU、资料关联及既有生命周期/迁移/回滚测试通过。
- 项目现有脚本 `python3 scripts/test-knowledge-coverage.py` 执行后端全套离线检查：1530 项通过，206 项按环境条件跳过，无失败。初次沙盒内执行被本机端口绑定限制中断，开放本机测试端口后重跑通过。
- 后端全套隔离 MySQL：`go test -p=1 -json -count=1 -timeout=240s ./...`，1769 项通过，1 项真实模型在线测试 `TestKnowledgeLiveGeneration` 按项目约定跳过，无失败。首次默认包并发运行超出该隔离实例 20 连接上限；串行按包重跑全部测试通过，没有跳过失败项或修改业务校验。
- 相关 domain/store/httpapi 测试执行 `go test -race -p=1 -count=3`，87 项（含子测试和重复轮次）全部通过；包含并发独立字段更新和已有商品资料测试。
- `go vet ./...`、前端 `npm run lint` 和 `npm run build` 通过。
- 在浏览器中加载真实 `MerchantPage` 组件和现有 API 封装，使用本机内存 API 夹具验证：原参数回显、只改价格时省略三个新字段、修改单一参数、删除全部参数及清空适用信息、其他信息保留、新增商品及再次编辑回显、单位为空、多条人群逐字输入、空白参数行阻止请求。检查实际请求载荷及页面布局均符合预期。浏览器夹具不连接业务 API；真实持久化由上述隔离 MySQL/API 测试验证。

未执行真实模型在线测试、生产环境验收或真实商品修改。临时详细日志与 UI 夹具位于 `/private/tmp/shopagent-product-details-validation/`。

完成后已确认隔离实例内没有遗留 `rag_phase1_test_*` 数据库，关闭临时表单服务，并将本次启动的隔离 MySQL 恢复为测试前的停止状态。

本次修改文件的 diff 空白检查通过。全工作区 `git diff --check` 另提示已有的 `backend/cmd/import-products/main.go`、`backend/src/rag/ranker.go`、`backend/src/retrievalconfig/config.go` 存在尾随空白；这些文件未作修改。
