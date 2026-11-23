package agent

import (
	"context"
	"errors"
	"fmt"
	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

type generationKey struct{}
type DeliveryError struct{ Err error }

func (e *DeliveryError) Error() string { return "client delivery failed" }
func (e *DeliveryError) Unwrap() error { return e.Err }
func generationFor(ctx context.Context) *domain.GenerationSummary {
	if g, ok := ctx.Value(generationKey{}).(*domain.GenerationSummary); ok {
		return g
	}
	return &domain.GenerationSummary{GenerationStatus: "not_attempted", AnswerQuality: "unknown", DeliveryStatus: "ok"}
}
func generationIssue(g *domain.GenerationSummary, stage, code string) {
	g.Issues = append(g.Issues, domain.GenerationIssue{Stage: stage, Code: code})
	g.TerminationReason = code
}
func generationCode(err error) string {
	var d *DeliveryError
	if errors.As(err, &d) {
		return "client_write_failed"
	}
	if errors.Is(err, context.Canceled) {
		return "request_canceled"
	}
	var l *LLMError
	if errors.As(err, &l) {
		return l.Code
	}
	return "generation_error"
}
func stageName(step int) string { return fmt.Sprintf("react.step.%d", step) }

const safeGenerationFallback = "回答服务暂时异常，本次未能完整生成回答，请稍后重试。"

func generationFallbackFor(code string) string {
	switch code {
	case "step_limit", "final_protocol_error":
		return "本次已达到执行次数上限，但未形成有效回答。已有操作和查询结果已保留，可缩小问题范围后继续。"
	case "model_context_required_input_exceeds_budget", "model_budget_over_budget":
		return "当前问题和必要执行记录的估算大小超过已配置的输入预算，无法安全继续生成。已有操作结果已保留。"
	case "upstream_context_length_exceeded":
		return "模型服务明确拒绝了过长的输入，本次未能恢复回答。已有操作结果已保留。"
	case "model_budget_unvalidated":
		return "当前模型的输入容量尚未核验，本次已停止模型调用。已有操作结果已保留。"
	default:
		return safeGenerationFallback
	}
}
