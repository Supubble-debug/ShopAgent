# 终端用户端优惠验收

日期：2026-11-03。入口是本机 `scripts/chat-user.mjs`；不需要 Android SDK、APK 或安卓部署。

## 本次发现与修复

原终端不展示 Agent coupon_list/discount_preview 卡片，没有普通商品卡片加购、领券和优惠试算入口，订单也只显示应付。已补齐：

- `/products [关键词]`：浏览商品并给出 `/add 商品ID`；不调用模型。
- `/add 商品ID [数量] [SKU_ID]`：调用普通加购 API（对应商品卡片按钮），加购成功后展示服务端 savings、可领券和额外收益。不自动领券，也不自动重试写请求。数量只接受 1..2147483647 正整数。
- Agent SSE 的领券卡片和优惠试算现在直接在终端显示，领券提示可复制为 `/claim 券ID`。
- `/coupons`、`/claim 券ID`、`/mycoupons`、`/discount`：查看可领券、明确领取、查看 unused/used 状态、重新试算。领券成功后试算失败不会把领券显示成失败。
- `/orders`：展示原价、优惠、应付和折扣明细。
- `/checkout`、`/pay 订单ID`、`/cancel 订单ID`：明确发送给原 Agent 执行，保留服务端操作幂等和历史重放。自然语言聊天仍可用。

普通 HTTP 加购/领券没有额外操作级重试协议，终端不自动重试 POST；Agent 的幂等保证保持不变。重新输入一条命令/消息是新用户意图。购物车试算不等于已领取；提交时仍按商家子单在事务内重算。

## 生效核对与本机升级结果

检查时服务运行的是 11 月 2 日构建的旧 `.local/tools/shopagent-api`，本机 xzxg_shop 库缺少以下五张表（本次已在授权后补齐）：

- 005_tool_operations.sql：agent_tool_operations、agent_tool_operation_results。
- 006_order_discounts.sql：order_discount_lines。
- 007_tool_action_plans.sql：agent_tool_action_plans、agent_tool_actions。

三个迁移均为增量 CREATE TABLE，不重写/删除旧绑定或用户购物车、券、订单。用户明确授权“允许，仅本机备份后升级并重启”后，已备份 xzxg_shop 和旧二进制、应用以上迁移，并把新构建切换到 `.local/tools/shopagent-api`。仅重启本机 API，MySQL、Nacos、MinIO、前端保持运行。新 API 启动关闭全量自动迁移和向量初始化，只应用上述已审阅增量结构。健康检查通过。

备份及激活记录：`.local/run/coupon-upgrade-20261103-175042/`（目录0700，数据库备份0600）。升级前后 cart_items=1、orders=4、payments=4、user_coupons=0，业务行数未变；没有自动加购、领券、下单、支付或订单清理。终端 --check 只访问健康、认证、购物车、可领券和优惠试算，避免订单读取触发过期清理。实测登录演示用户成功、购物车1项、可领券2种、优惠查询正常。

当前只读检查发现两张有效可领券定义：小猪数码满500减50（coupon_m_001_001）、平台新人满200减20（coupon_platform_001）。最终是否对具体账号可领、对选中商品适用，由门槛、商家、限领、库存等实时业务约束决定，不为演示修改这些约束或伪造优惠。

## 用户亲自验收

本机后端已更新，从项目根目录运行：

```sh
.local/tools/node/bin/node scripts/chat-user.mjs
```

1. 输入 `/products 鼠标` 或自然语言要求 Agent 推荐商品。
2. 按显示的真实 ID 输入 `/add 商品ID`（可指定数量），检查自动优惠提示及 `/claim` 命令。也可让 Agent 明确加购，检查同样的领券卡片。
3. 若未满足券门槛，可自行增加需要购买的数量/商品；没有适用券时不会伪造领券提醒。
4. 输入提示的 `/claim 券ID`，再 `/discount` 检查预计抵扣。多张候选券的额外节省不能相加。
5. 输入 `/checkout`，再 `/orders` 核对每个商家子单原价−优惠＝应付，折扣明细与总优惠一致。
6. 未支付的订单可用 `/cancel 订单ID` 取消，再 `/mycoupons` 查看已释放为 unused；如要支付则 `/pay 订单ID`，支付后的券应保持 used。
7. 超时释放由原订单过期逻辑执行；不必为验收修改真实截止时间，隔离 MySQL 测试已覆盖超时释放和历史快照重放。

这些命令会实际修改你登录的本机用户数据，由你亲自操作。本次自动检查不替你执行真实加购、领券、下单或支付。

## 验证

先运行终端回归复现两项失败：新命令不识别、Agent 领券卡片被忽略。实现后 `node --test scripts/chat-user.test.mjs` 四项全部通过；模拟 API 验证普通加购仅 POST 一次、领取仅 POST 一次、无外部模型、非法数量不提交写入，以及实际 SSE 卡片、优惠/订单金额展示；连接检查不查询订单、不提交业务写入。

项目 Go 工具链完整后端测试 1249 个节点通过，包括隔离 MySQL 下优惠分配、订单/支付实际抵扣、取消/超时释放、回滚、并发及幂等历史重放；仅真实模型测试跳过。go vet、go build、Node 语法及 git diff --check 通过。新后端已在本机生效，健康及终端连接检查通过；详见验证 JSON。
