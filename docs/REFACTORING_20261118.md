# 2026-11-18 第一轮维护

## 重构前备份

- 私有仓库：<https://github.com/Supubble-debug/ShopAgent-refactor>
- 完整快照：[10aba447ddb54314b182d43b657573845fec09b4](https://github.com/Supubble-debug/ShopAgent-refactor/commit/10aba447ddb54314b182d43b657573845fec09b4)
- 备份分支：`codex/pre-refactor-20261118`。
- 5,086 个文件的 Git tree 为 `8c461b903ded83424446addc944e4fa536e2f58f`，与本地重构前快照完全一致。
- 备份遵循原有 `.gitignore`，另排除 `.DS_Store`。原始 Git 历史另保存在本机 `.local/backups/20261118-pre-refactor/ShopAgent-pre-refactor.bundle`。

## 本轮改动

1. 商品名称作为数据处理。删除购物车多动作解析中的单字黑名单，修复“苹果手机”“不锈钢锅”“先科音箱”等名称被误拒绝的问题。完整句式校验与购物车唯一目标绑定继续共同约束写操作；条件句无法绑定到其他商品。
2. 将流式事件缓冲提取为小型组件，两种文本编码共同按 250 ms 或累计 1 KiB 合批。卡片、思考等结构事件立即刷新，事件顺序保持不变。
3. 每批事件用一次多行 INSERT 写入，并与快照、游标保持同一个事务。修复旧版 `content_delta` 文本逐 token 强制刷库的问题。
4. 同进程订阅在持久化成功后通过通知唤醒；先订阅再读取，避免历史重放切换实时等待时漏唤醒。其他进程和维护任务仍由每秒一次的数据库读取兜底。订阅结束后清理通知状态。
5. 删除 132 行没有调用者的旧二次生成链路及其专用辅助函数。
6. 默认忽略系统杂项和新生成的验收产物；已有验收文件仍保留在备份和版本历史中。

## 验证

- `go test ./... -count=1` 通过，设置了指向临时 Unix socket 的 `SHOPAGENT_RAG_TEST_DSN`，实际执行隔离 MySQL 集成测试。
- `go vet ./...` 通过。
- `go test -race ./src/httpapi -run 'TestRunOutputBatch|TestRunOutputNotification|TestRunOutputSubscription' -count=1` 通过。
- 真实 MySQL 会话计数确认：四个不同事件合批后只执行一次 INSERT；两种文本编码、卡片顺序、游标续传、空批次及终态快照验证通过。
- 商品名解析、真实购物车写入、条件目标拒绝、订阅通知合并、并发注销和重放切换期间的唤醒均有回归覆盖。
- 测试实例已关闭。未调用付费模型，未重启或部署业务服务。

## 仍需后续处理

商品需求解析的多套投影与隐式状态、约束回答先生成再替换、`toolSearchProducts` 长函数、宽泛的 Store 接口，以及 Android `ChatActivity` 的职责拆分仍需单独收敛。本轮处理了可明确验证的故障、数据库开销和死代码，未把这些结构问题宣称为已解决。
