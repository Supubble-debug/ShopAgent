package agent

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
	"github.com/LYP-leo/xzxg-shop/backend/src/modelbudget"
)

// This describes transmission, not interpretation or constraint satisfaction.
// Only the server's validated sources may populate OriginalUserMessage.
type productRerankInput struct {
	RecallQuery         string                        `json:"recall_query"`
	OriginalUserMessage string                        `json:"-"`
	SourceMessageID     string                        `json:"source_message_id,omitempty"`
	SourceStatus        string                        `json:"source_status"`
	HistoryStatus       string                        `json:"history_status"`
	Query               string                        `json:"requirements_text"`
	ActiveRequirements  *productRequirementResolution `json:"active_requirements,omitempty"`
	RemovedConstraints  []string                      `json:"removed_unverified_constraints,omitempty"`
}

func (input productRerankInput) traceValue() productRerankInput {
	input.OriginalUserMessage = ""
	input.Query = redactTraceText(input.Query)
	if input.ActiveRequirements != nil {
		copy := *input.ActiveRequirements
		copy.Facts = append([]productRequirementFact(nil), copy.Facts...)
		for i := range copy.Facts {
			copy.Facts[i].Quote = redactTraceText(copy.Facts[i].Quote)
		}
		if copy.Budget != nil {
			b := *copy.Budget
			b.Quote = redactTraceText(b.Quote)
			b.BasisQuote = redactTraceText(b.BasisQuote)
			copy.Budget = &b
		}
		if copy.Extraction != nil {
			e := *copy.Extraction
			e.Error = redactTraceText(e.Error)
			copy.Extraction = &e
		}
		input.ActiveRequirements = &copy
	}
	return input
}

func (input productRerankInput) withResolvedRequirements(resolved productRequirementResolution, removed []string, structured productSearchStructuredArguments) productRerankInput {
	input.ActiveRequirements = &resolved
	input.RemovedConstraints = removed
	if input.OriginalUserMessage == "" {
		return input
	}
	if resolved.Status == "resolved" {
		input.HistoryStatus = "resolved_task_requirements"
	}
	parts := []string{"本轮用户原文：" + input.OriginalUserMessage, "召回关键词：" + input.RecallQuery}
	if resolved.LongInput {
		parts = []string{"当前选购任务有效需求（来源片段经核验和语义复核，完整性并非数学证明）：", "召回关键词：" + input.RecallQuery}
		input.HistoryStatus = "available_sources_reviewed_window_completeness_unknown"
		if resolved.Status != "resolved" {
			parts = []string{"长需求尚未可靠确认，未提交不完整需求作为完整重排输入。", "召回关键词：" + input.RecallQuery}
			input.HistoryStatus = "long_input_unresolved"
		}
	}
	if resolved.Status == "resolved" {
		renderFacts := resolved.Facts
		if resolved.LongInput {
			renderFacts = compactLongRequirementFacts(renderFacts)
		}
		for _, f := range renderFacts {
			if resolved.LongInput {
				parts = append(parts, "有效需求（"+f.Field+"）："+f.Quote)
			} else if f.MessageID != input.SourceMessageID {
				parts = append(parts, "继承的有效需求（"+f.Field+"）："+f.Quote)
			}
		}
	}
	parts = append(parts, "以下结构化条件已经按有效用户来源核对；不得重新采用被更正或撤销的条件。")
	if resolved.Budget != nil {
		parts = append(parts, "候选必须通过的价格边界："+productPriceDescription(resolved.Budget))
	}
	if resolved.TargetCents != nil {
		cents := *resolved.TargetCents
		parts = append(parts, fmt.Sprintf("目标价约%d.%02d元，可比较略高的合适商品并标明实际标价。", cents/100, cents%100))
	} else if resolved.PriceStatus == "flexible" {
		parts = append(parts, "价格要求含弹性或允许超预算的例外，未执行固定价格边界；保留原文进行语义匹配。")
	}
	if notice := productUnverifiedNotice(unverifiedProductRequirements(domain.ProductUserSources{Current: domain.UserMessage{MessageID: input.SourceMessageID, Content: input.OriginalUserMessage}}, resolved)); notice != "" {
		if resolved.LongInput {
			parts = append(parts, "明确的非价格硬要求仅作语义匹配，尚未核验，不能宣称全部符合。")
		} else {
			parts = append(parts, notice)
		}
	}
	if !emptyProductSearchArguments(structured.Constraints) {
		raw, _ := json.Marshal(structured.Constraints)
		parts = append(parts, "正向约束："+string(raw))
	}
	if !emptyProductSearchArguments(structured.Negative) {
		raw, _ := json.Marshal(structured.Negative)
		parts = append(parts, "已核验负向约束："+string(raw))
	}
	input.Query = strings.Join(parts, "\n")
	return input
}

func newProductRerankInput(run domain.AgentRun, sources domain.ProductUserSources, query string, structured productSearchStructuredArguments) productRerankInput {
	input := productRerankInput{RecallQuery: query, SourceStatus: "unavailable", HistoryStatus: "not_provided"}
	if len(sources.History) > 0 {
		// ProductUserSources carries raw history, not a current-task projection.
		// Existing verified/corrected negatives are already in structured.Negative;
		// do not resurrect generic historical budgets or send unrelated chat.
		input.HistoryStatus = "insufficient_task_scope"
	}
	if validatePreferenceSources(run, sources) != nil {
		input.SourceStatus = "invalid"
	} else if strings.TrimSpace(sources.Current.Content) != "" {
		if sources.Current.MessageID == "" {
			input.SourceStatus = "missing_message_identity"
		} else {
			input.OriginalUserMessage = sources.Current.Content
			input.SourceMessageID = sources.Current.MessageID
			input.SourceStatus = "trusted_current_message"
		}
	}
	input.Query = rerankQuery(query, structured)
	if input.OriginalUserMessage != "" {
		// One copy of the full original; structured proposals supplement it and
		// must not override permissions, exceptions or current corrections.
		parts := []string{"本轮用户原文：" + input.OriginalUserMessage, "召回关键词：" + query}
		parts = append(parts, "结构化条件仅作补充；含义冲突时以本轮用户原文的更正、允许项、例外和优先级为准。")
		if !emptyProductSearchArguments(structured.Constraints) {
			raw, _ := json.Marshal(structured.Constraints)
			parts = append(parts, "正向约束："+string(raw))
		}
		if !emptyProductSearchArguments(structured.Negative) {
			raw, _ := json.Marshal(structured.Negative)
			parts = append(parts, "已核验负向约束："+string(raw))
		}
		input.Query = strings.Join(parts, "\n")
	}
	return input
}

type rerankInputLimitError struct{ reason string }

func (e *rerankInputLimitError) Error() string { return "rerank_input_limit: " + e.reason }

// Rerank does not use the Chat Completions budget policy. Reuse its conservative
// counter, with the rerank API's per-item and repeated-query request limits.
// This is an estimate, not an exact tokenizer or a guarantee of provider acceptance.
// https://help.aliyun.com/zh/model-studio/rerank
func productRerankBudget(model, query string, documents []RerankDocument) (string, error) {
	itemLimit, requestLimit, documentLimit := 0, 120000, 500
	switch strings.TrimSpace(model) {
	case "qwen3-vl-rerank":
		itemLimit, documentLimit = 8000, 100
	case "qwen3-rerank":
		itemLimit = 4000
	default:
		return "unknown_model_limits", nil
	}
	fail := func(reason string) (string, error) {
		return "estimated_limit_exceeded", &rerankInputLimitError{reason: reason}
	}
	if len(documents) > documentLimit {
		return fail(fmt.Sprintf("documents exceed %d", documentLimit))
	}
	count := func(text string) int {
		raw, _ := json.Marshal(text)
		c, _ := (modelbudget.ByteCounter{}).Count(raw)
		return c.Tokens
	}
	queryTokens := count(query)
	queryLimit := itemLimit
	if queryLimit > 4000 {
		queryLimit = 4000
	}
	if queryTokens > queryLimit {
		return fail(fmt.Sprintf("query estimate exceeds %d tokens; full original retained, no truncation", queryLimit))
	}
	total := (queryTokens+count(productRerankInstruction)+64)*len(documents) + 256
	for _, doc := range documents {
		n := count(doc.Text)
		if n > itemLimit {
			return fail(fmt.Sprintf("document estimate exceeds %d tokens", itemLimit))
		}
		total += n
	}
	if total > requestLimit {
		return fail(fmt.Sprintf("request estimate exceeds %d tokens (query repeated per document)", requestLimit))
	}
	return "estimated_within_limits", nil
}

func productRerankBudgetDiagnostics(model, query string, documents []RerankDocument) map[string]any {
	count := func(s string) int {
		raw, _ := json.Marshal(s)
		c, _ := (modelbudget.ByteCounter{}).Count(raw)
		return c.Tokens
	}
	q := count(query)
	total := (q+count(productRerankInstruction)+64)*len(documents) + 256
	bytes := len(query)
	maxDoc := 0
	for _, d := range documents {
		n := count(d.Text)
		total += n
		bytes += len(d.Text)
		if n > maxDoc {
			maxDoc = n
		}
	}
	status, _ := productRerankBudget(model, query, documents)
	return map[string]any{"status": status, "method": "serialized_utf8_bytes_plus_25pct_and_framing", "exact_tokenizer": false, "query_bytes": len(query), "source_text_bytes": bytes, "query_tokens_estimate": q, "max_document_tokens_estimate": maxDoc, "repeated_query_request_tokens_estimate": total, "documents": len(documents), "fixed_instruction_and_margin_included": true}
}

// Only an adapter explicitly verified for this rerank endpoint may replace the
// repeated-query request estimate. Per-item conservative checks remain separate.
func (r *Runtime) verifyRerankRequestBudget(config RerankConfig, query string, documents []RerankDocument, diagnostics map[string]any) error {
	cfg := r.llm.Config()
	if cfg.TokenCounter == nil {
		return nil
	}
	endpoint := strings.TrimRight(firstNonEmpty(config.BaseURL, "https://dashscope.aliyuncs.com"), "/") + "/api/v1/services/rerank/text-rerank/text-rerank"
	counter := cfg.TokenCounter(endpoint, config.Model, false)
	if counter == nil {
		return nil
	}
	raw, _ := json.Marshal(productRerankRequestBody(config, query, documents))
	count, err := counter.Count(raw)
	if err != nil || count.Tokens < 0 || count.Method == "" || count.Version == "" || count.Source == "" {
		diagnostics["request_counter_status"] = "verified_adapter_failed_using_conservative_estimate"
		return nil
	}
	diagnostics["request_counter_status"] = "verified_adapter"
	diagnostics["request_count"] = count
	if (config.Model == "qwen3-vl-rerank" || config.Model == "qwen3-rerank") && count.Tokens > 120000 {
		return &rerankInputLimitError{reason: "verified adapter request count exceeds 120000"}
	}
	return nil
}
