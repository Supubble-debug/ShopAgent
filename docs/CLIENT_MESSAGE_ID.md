# 聊天消息的稳定 client_message_id

日期：2026-11-03。这里的 ID 是一条逻辑消息的编号，不是设备编号，也不是某次网络请求的编号。

## 检查结果

原终端每次 chat() 都 randomUUID，未保存消息/父会话，断网后重新输入会产生新编号。Android 每次 startStream 也生成新编号，ApiClient 缺失时还会补时间戳。服务端已有 (account_id,session_id,client_message_id) 和 (account_id,message_id) 唯一键，却允许缺失编号时生成 server_*，因此无法识别这类重试。

另有两个恢复缺口：重复消息 SSE 只返回 duplicate_message 错误而不重放正文/卡片；消息保存后但 Run 创建前失败时，重试新建的 Run 也被当成重复请求直接返回，可能从未真正执行。

## 终端已实施

- 第一条 POST 之前，先持久化服务端 session_id、一次生成的 client_message_id、原始内容、附件及后续 run_id。编号格式 terminal_UUID。账号/API 地址分别隔离，localhost/127.0.0.1 的同端口地址归为同一个队列。
- 默认状态目录 `.local/run/chat-user/`，目录0700，文件0600；不保存登录 token 或密码。临时文件 fsync 后原子 rename；同账号队列加进程锁，活跃进程不能并发占用，正常死进程锁可恢复。损坏状态/异常恢复锁失败关闭，不重新生成身份。
- 断网、响应不完整、超时、进程退出后保留原消息。输入 `/retry` 重发原 session、原 client_message_id、原内容与附件；重开程序也会显示待恢复提示。不会自动把相同文字的新输入推测成重试，也不会将尚未确认消息换新编号发送。
- 有待确认消息时阻止新聊天和 `/new`，先恢复原任务。已收到 completed/failed/canceled 的可信结束状态后，可以开始新逻辑消息；即便文字完全相同也分配新编号。`/retry` 仍可恢复最近一次已确认结果，沿用原编号。
- 重复请求返回 running 状态时仍保留待确认消息，稍后 `/retry` 查询同一 Run；不把“请求已提交”伪装成“业务已完成”。

**使用新版本需要退出并重新运行终端用户端**：

```sh
cd /Applications/Supubble/ShopAgent
.local/tools/node/bin/node scripts/chat-user.mjs
```

网络失败后输入 `/retry`；不要重新输入“再加一件”来代替恢复。真正想追加购买，先确认前一条消息结果，再发送新消息。保留 `.local/run/chat-user`，不能通过删除队列来处理网络错误。

## 服务端身份与恢复

- HTTP 及 Store 都要求合法 client_message_id，不再自动补新ID。1–128 Unicode字符（对应 VARCHAR(128)），不得含空白/控制字符；缺失/空/null拒绝。客户端须先持久化再发送。
- 相同账号、会话、编号，只接受同一原始正文和同一附件列表。附件JSON字段编码顺序不影响比较，缺失/空附件归为 []；正文空白不擅自改写。编号大小写或内容/附件不同的唯一键冲突返回 HTTP409 client_message_conflict。
- 必填/非法身份返回 HTTP400，包含 code、message 以及 error:{code,field,reason}；field=client_message_id。参数失败不新建消息或 Run。
- 唯一 Run 的创建者执行 Runtime，已有 Run 返回快照。消息存在但尚无 Run 时，重试可以竞争创建 Run，唯一成功创建者执行，避免“消息已保存”导致 Run 无人执行。
- duplicate_message 作为恢复事件，不再是执行错误；返回原 Run 正文、结构化 Blocks、Followups、生成状态与 Run 状态，数据来自持久化 Run，不读取当前购物车冒充原结果。
- 复用既有唯一键，无新增数据库迁移。九写工具操作身份、事务和版本化快照规则不变。同一消息/Run重试只提交一次；新的明确用户消息仍是新 Run。

## Android 源码

已改为账号/本地会话隔离的 SharedPreferences 待发记录，commit 成功后才允许网络发送，重试及进程重建复用原编号/正文/附件，已保存的服务器会话绑定继续复用。失败提供“恢复原消息”按钮，也可输入 `/retry`；不同新内容在旧消息未确认时阻断。ApiClient 不再补时间戳，且未收到 message_end 的 EOF 会报连接中断。

Android 没有发布或构建验收：本机缺 Android SDK，也没有 javac/JDK编译模块（只有Java运行环境），故本次不能做 Java 编译/类型检查或 APK/真机验收。源码修改不等于已安装旧 APK 自动生效。当前用户验收范围是本电脑终端。

## 测试与本机生效

先增加服务端回归并运行失败，再修复。实际隔离 MySQL 覆盖：丢失首次响应后恢复完整结果、消息与 Run 创建间隙、8路并发同编号、同编号改正文/附件冲突、缺失/超长编号不创建身份。实际购物车 quantity=1，message=1、Run=1、operation_result=1。

Node 子进程/模拟HTTP覆盖业务已成功后断开回复、同进程 /retry、退出重开后恢复父会话及编号、重复输入/换会话不能绕过去重、已确认后同文字新意图可再次执行、账号隔离、损坏状态失败关闭；不会调用真实模型或图片服务。

最终后端1279个测试节点通过（新消息身份6个节点），仅真实模型测试跳过；终端9项测试通过。项目go vet、go build、gofmt、Node语法和git diff --check通过。Android构建未运行，不能算通过。

新后端已更新到本机，健康与只读终端连接检查通过；旧二进制备份 `.local/run/client-message-id-fix-20261103-185626/`。此次没有数据库迁移或真实加购/领券/结算/支付，切换前后购物车总数量及订单/支付/持券行数相同。

## 边界

- 这是聊天消息层的身份闭环，普通 `/add`、`/claim` HTTP按钮不是聊天消息，没有新增操作级HTTP幂等协议，仍不自动重试POST。
- 无法通过文本可靠判断“重试”还是“再买一次”，因此不做文本去重；编号与父会话是客户端必须保存的协议。
- 升级前未保存的客户端消息编号不能自动猜测恢复；应查询原会话/Run确认结果，不给旧消息补新编号。删除本地状态、手工改内容、换到未知服务器地址不属于受支持的重试流程。
- 长期 running 的孤立 Run 不会由重复POST擅自再次执行；需检查原Run并按已有操作身份恢复。真实 MySQL COMMIT ACK 丢失和外部支付边界保持原结论。
