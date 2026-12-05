# 主回答生成汇总

生命周期与生成状态分开：AgentRun.generation（旧记录null）和最终message_end.generation共享保存后的汇总。success只表示协议完整生成，answer_quality默认unknown，不是事实正确率。状态判定表、完整故障矩阵和体验指南见outputs/主回答生成状态-20261102。

新增字段generation_status、fallback_used/reason、issues（主生成错误stage/code按序保留）、termination_reason、protocol_complete、had_partial_output、answer_quality、delivery_status、canceled。partial保留后端已生成的不完整正文；传输结果不保证客户端实际收到全部字符。

LLM流接受[DONE]或正常finish_reason之一；EOF本身不算完成。ReAct另验证闭合final标签或完整JSON final动作。已有正文的中断不再追加完整兜底；无正文可用时只给真实服务异常提示。辅助调用不改变已确定的主生成状态。

文字 HTTP 已升级为独立后台执行与持久化事件重放：增量先入库，最终快照/状态/唯一终端事件在同一事务保存，delivery_status=persisted 表示已持久化，不表示客户端已经收到。连接断开不再影响主生成状态。取消保持canceled。GET /api/v1/agent/runs/{id}只允许所属普通用户读取。具体协议、迁移和恢复范围见 [AGENT_STREAM_RECOVERY.md](AGENT_STREAM_RECOVERY.md)。

增量迁移backend/migrations/004_generation_summary.sql可重复执行，仅新增nullable JSON列，不回填历史。正常本地启动沿用Migrate自动应用。独立演示scripts/generation-demo.sh使用18082/19082及专属MySQL，与正常API完全分开，故障场景不能由正常聊天参数控制。
