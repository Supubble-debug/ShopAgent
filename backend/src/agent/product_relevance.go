package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
	"github.com/LYP-leo/xzxg-shop/backend/src/rag"
)

type ProductSearchEvalRequest struct {
	Query              string                 `json:"query"`
	Limit              int                    `json:"limit,omitempty"`
	Constraints        productSearchArguments `json:"constraints,omitempty"`
	Negative           productSearchArguments `json:"negative,omitempty"`
	MinPrice           json.Number            `json:"min_price,omitempty"`
	MaxPrice           json.Number            `json:"max_price,omitempty"`
	RerankModelEnabled *bool                  `json:"rerank_model_enabled,omitempty"`
	LLMFilterEnabled   *bool                  `json:"llm_filter_enabled,omitempty"`
}

type ProductSearchEvalResult struct {
	OK                  bool               `json:"ok"`
	Error               *toolArgumentError `json:"error,omitempty"`
	Message             string             `json:"message,omitempty"`
	Query               string             `json:"query"`
	ProductIDs          []string           `json:"product_ids"`
	CandidateProductIDs []string           `json:"candidate_product_ids"`
	DroppedProductIDs   []string           `json:"dropped_product_ids"`
	RelevanceStatus     string             `json:"relevance_status"`
	RelevanceReason     string             `json:"relevance_reason"`
	DurationMS          int64              `json:"duration_ms"`
	Items               []any              `json:"items"`
	Rerank              any                `json:"rerank,omitempty"`
}

func (r *Runtime) EvaluateProductSearch(ctx context.Context, run domain.AgentRun, request ProductSearchEvalRequest) ProductSearchEvalResult {
	payload, err := json.Marshal(request)
	if err != nil {
		return ProductSearchEvalResult{Error: &toolArgumentError{Code: "invalid_json", Field: "$", Reason: "内部评测参数无法编码"}}
	}
	return r.EvaluateProductSearchArguments(ctx, run, payload)
}

// Raw callers retain presence/type information; an explicit 0 cannot disappear
// via the typed internal request's omitempty default.
func (r *Runtime) EvaluateProductSearchArguments(ctx context.Context, run domain.AgentRun, raw json.RawMessage) ProductSearchEvalResult {
	startedAt := time.Now()
	args, argumentErr := decodeReadToolArguments(toolSearchProducts, raw)
	var observation toolObservation
	if argumentErr != nil {
		observation = argumentFailure(toolSearchProducts, argumentErr)
	} else {
		observation = r.toolSearchProducts(ctx, run, raw)
	}
	items := []any{}
	if rawItems, ok := observation.Result["items"].([]map[string]any); ok {
		for _, item := range rawItems {
			items = append(items, item)
		}
	}
	rerank := observation.Result["rerank"]
	duration := observation.DurationMS
	if duration <= 0 {
		duration = time.Since(startedAt).Milliseconds()
	}
	return ProductSearchEvalResult{
		OK: observation.OK, Error: observation.Error, Message: observation.Message,
		Query:               args.Query,
		ProductIDs:          observation.ProductIDs,
		CandidateProductIDs: observation.CandidateProductIDs,
		DroppedProductIDs:   observation.DroppedProductIDs,
		RelevanceStatus:     observation.RelevanceStatus,
		RelevanceReason:     observation.RelevanceReason,
		DurationMS:          duration,
		Items:               items,
		Rerank:              rerank,
	}
}

type productRelevanceResult struct {
	Status              string
	Reason              string
	AllowedProducts     []domain.ProductCard
	AllowedProductIDs   []string
	CandidateProductIDs []string
	DroppedProductIDs   []string
}

func (r *Runtime) classifyProductSearchRelevance(ctx context.Context, query string, products []domain.ProductCard) productRelevanceResult {
	return r.classifyProductSearchRelevanceWithRun(ctx, domain.AgentRun{}, query, products, productSearchStructuredArguments{}, nil)
}

func (r *Runtime) classifyProductSearchRelevanceWithRun(ctx context.Context, run domain.AgentRun, query string, products []domain.ProductCard, structured productSearchStructuredArguments, llmEnabledOverride *bool) productRelevanceResult {
	result := productRelevanceResult{
		Status:              relevanceNoMatch,
		Reason:              "没有召回到商品",
		CandidateProductIDs: productCardIDs(products),
	}
	if len(products) == 0 {
		return result
	}
	products, negativeDropped := filterProductsByStructuredNegative(products, structured.Negative)
	if len(products) == 0 {
		return productRelevanceResult{
			Status:              relevanceWeak,
			Reason:              "候选商品全部命中用户否定约束",
			CandidateProductIDs: result.CandidateProductIDs,
			DroppedProductIDs:   negativeDropped,
		}
	}

	values := r.configs.GetMap(ctx)
	llmFilterEnabled := boolFromMap(values, "retrieval.product.llm_filter.enabled", true)
	if llmEnabledOverride != nil {
		llmFilterEnabled = *llmEnabledOverride
	}
	if r.llm != nil && r.llm.Enabled() && llmFilterEnabled {
		if llmResult, ok := r.classifyProductSearchRelevanceByLLM(ctx, run, query, products, structured); ok {
			llmResult.CandidateProductIDs = result.CandidateProductIDs
			llmResult.DroppedProductIDs = appendUnique(llmResult.DroppedProductIDs, negativeDropped...)
			return llmResult
		}
	}
	guardEnabled := boolFromMap(values, "retrieval.product.lexical_guard.enabled", false)
	minEvidence := intFromMap(values, "retrieval.product.lexical_guard.min_evidence_count", 1)
	minRatio := floatFromMap(values, "retrieval.product.lexical_guard.min_match_ratio", 0.35)
	terms := productRelevanceTerms(query, values["retrieval.rerank.generic_terms"])
	if len(terms) == 0 || !guardEnabled {
		allowed := limitProductCards(products, intFromMap(values, "retrieval.product.ok.max_results", len(products)))
		return productRelevanceResult{
			Status:              relevanceOK,
			Reason:              "未启用词面保护或 query 缺少有效词面证据，保留原始检索结果",
			AllowedProducts:     allowed,
			AllowedProductIDs:   productCardIDs(allowed),
			CandidateProductIDs: result.CandidateProductIDs,
			DroppedProductIDs:   negativeDropped,
		}
	}

	type scoredProduct struct {
		product domain.ProductCard
		score   int
		ratio   float64
	}
	scored := make([]scoredProduct, 0, len(products))
	for _, product := range products {
		score := productEvidenceCount(productSearchText(product), terms)
		ratio := 0.0
		if len(terms) > 0 {
			ratio = float64(score) / float64(len(terms))
		}
		scored = append(scored, scoredProduct{product: product, score: score, ratio: ratio})
	}
	sort.SliceStable(scored, func(i, j int) bool {
		if scored[i].score == scored[j].score {
			if scored[i].ratio == scored[j].ratio {
				return scored[i].product.ProductID < scored[j].product.ProductID
			}
			return scored[i].ratio > scored[j].ratio
		}
		return scored[i].score > scored[j].score
	})

	allowed := make([]domain.ProductCard, 0, len(scored))
	dropped := make([]string, 0, len(scored))
	for _, item := range scored {
		allowedByEvidence := item.score >= minEvidence && (item.ratio >= minRatio || (len(terms) <= 3 && item.score >= 1) || item.score >= 2)
		if allowedByEvidence {
			allowed = append(allowed, item.product)
			continue
		}
		dropped = append(dropped, item.product.ProductID)
	}

	if len(allowed) == 0 {
		return productRelevanceResult{
			Status:              relevanceWeak,
			Reason:              fmt.Sprintf("召回到 %d 个候选，但没有商品达到词面证据要求；有效词：%s", len(products), strings.Join(terms, ",")),
			CandidateProductIDs: result.CandidateProductIDs,
			DroppedProductIDs:   appendUnique(dropped, negativeDropped...),
		}
	}
	allowed = limitProductCards(allowed, intFromMap(values, "retrieval.product.ok.max_results", len(allowed)))
	status := relevanceOK
	reason := fmt.Sprintf("有 %d 个商品达到词面证据要求", len(allowed))
	if len(dropped) > 0 {
		reason += fmt.Sprintf("，剔除 %d 个弱相关候选", len(dropped))
	}
	return productRelevanceResult{
		Status:              status,
		Reason:              reason,
		AllowedProducts:     allowed,
		AllowedProductIDs:   productCardIDs(allowed),
		CandidateProductIDs: result.CandidateProductIDs,
		DroppedProductIDs:   appendUnique(dropped, negativeDropped...),
	}
}

type productRelevanceLLMOutput struct {
	RelevantProductIDs []string `json:"relevant_product_ids"`
	Reason             string   `json:"reason"`
}

func (r *Runtime) classifyProductSearchRelevanceByLLM(ctx context.Context, run domain.AgentRun, query string, products []domain.ProductCard, structured productSearchStructuredArguments) (productRelevanceResult, bool) {
	limit := r.intConfig(ctx, "retrieval.product.llm_filter.max_candidates", 10)
	if limit <= 0 {
		limit = 10
	}
	candidates := products
	if len(candidates) > limit {
		candidates = candidates[:limit]
	}
	messages := []ChatMessage{
		{Role: "system", Content: productRelevanceLLMSystemPrompt()},
		{Role: "user", Content: productRelevanceLLMUserPrompt(query, candidates, structured)},
	}
	startedAt := time.Now()
	temperature := 0.0
	model := r.modelForRole(ctx, modelRoleProductFilter, r.llm.SmallModel())
	content, err := r.completeForRole(ctx, run, modelRoleProductFilter, model, messages, temperature)
	if strings.TrimSpace(run.RunID) != "" {
		extra := map[string]any{"candidate_count": len(candidates)}
		if err == nil {
			extra["raw_length"] = len([]rune(content))
			extra["raw_output"] = content
		}
		r.traceLLM(ctx, run, "tools.search_products.filter", model, startedAt, err, llmPromptMetadata(messages, temperature, extra))
	}
	if err != nil {
		r.logger.Warn("product relevance llm fallback", "run_id", run.RunID, "error", err)
		return productRelevanceResult{}, false
	}
	var parsed productRelevanceLLMOutput
	if err := json.Unmarshal([]byte(extractJSONObject(content)), &parsed); err != nil {
		r.logger.Warn("product relevance llm json fallback", "run_id", run.RunID, "error", err, "content", content)
		return productRelevanceResult{}, false
	}
	candidateByID := make(map[string]domain.ProductCard, len(candidates))
	for _, product := range candidates {
		candidateByID[product.ProductID] = product
	}
	seen := map[string]bool{}
	allowed := make([]domain.ProductCard, 0, len(candidates))
	for _, id := range parsed.RelevantProductIDs {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		product, ok := candidateByID[id]
		if !ok {
			continue
		}
		seen[id] = true
		allowed = append(allowed, product)
	}
	dropped := make([]string, 0, len(candidates)-len(allowed))
	for _, product := range candidates {
		if !seen[product.ProductID] {
			dropped = append(dropped, product.ProductID)
		}
	}
	reason := strings.TrimSpace(parsed.Reason)
	if reason == "" {
		reason = "小模型完成商品相关性过滤"
	}
	if len(allowed) == 0 {
		return productRelevanceResult{
			Status:              relevanceWeak,
			Reason:              reason,
			CandidateProductIDs: productCardIDs(candidates),
			DroppedProductIDs:   dropped,
		}, true
	}
	return productRelevanceResult{
		Status:              relevanceOK,
		Reason:              reason,
		AllowedProducts:     allowed,
		AllowedProductIDs:   productCardIDs(allowed),
		CandidateProductIDs: productCardIDs(candidates),
		DroppedProductIDs:   dropped,
	}, true
}

func productRelevanceLLMSystemPrompt() string {
	return `你是电商商品检索相关性过滤器。你会收到用户检索词和候选商品，只判断候选商品是否可以作为当前检索词的直接推荐结果。

判断规则：
1. 只保留与用户品类、品牌、型号、场景或属性直接相关的商品。
2. 宽泛品类词可以匹配其合理子类，例如“化妆品”可以保留护肤、彩妆、香水等；“手机数码”可以保留手机、耳机、充电配件等。
3. 如果用户同时给出硬约束，例如品牌、预算、材质、适用对象，候选商品必须不明显违背这些约束。
4. negative 是用户明确不要的品牌、词或类目，是硬约束；命中 negative 的商品必须剔除，不能出现在 relevant_product_ids。
5. 不要因为商品标题没有逐字出现所有检索词就剔除，只要类目/标签/卖点语义匹配即可保留。
6. 输出只能使用候选里的 product_id，不能编造。

只输出 JSON：
{"relevant_product_ids":["商品ID"],"reason":"中文，80字以内，说明保留/剔除依据"}`
}

func productRelevanceLLMUserPrompt(query string, products []domain.ProductCard, structured productSearchStructuredArguments) string {
	var b strings.Builder
	b.WriteString("用户检索词：")
	b.WriteString(strings.TrimSpace(query))
	if !emptyProductSearchArguments(structured.Constraints) || !emptyProductSearchArguments(structured.Negative) {
		raw, _ := json.Marshal(structured)
		b.WriteString("\n结构化约束：")
		b.Write(raw)
	}
	b.WriteString("\n\n候选商品：\n")
	for i, product := range products {
		b.WriteString(fmt.Sprintf("%d. product_id=%s\n", i+1, product.ProductID))
		b.WriteString("名称：")
		b.WriteString(product.Name)
		b.WriteString("\n品牌：")
		b.WriteString(product.Brand)
		b.WriteString("\n类目ID：")
		b.WriteString(product.CategoryID)
		if len(product.Tags) > 0 {
			b.WriteString("\n标签：")
			b.WriteString(strings.Join(product.Tags, "、"))
		}
		if len(product.SellingPoints) > 0 {
			b.WriteString("\n卖点：")
			b.WriteString(strings.Join(product.SellingPoints, "、"))
		}
		if strings.TrimSpace(product.RecommendReason) != "" {
			b.WriteString("\n说明：")
			b.WriteString(truncateRunes(product.RecommendReason, 120))
		}
		b.WriteString("\n\n")
	}
	return b.String()
}

func normalizeProductSearchArguments(constraints productSearchArguments, negative productSearchArguments) productSearchStructuredArguments {
	return productSearchStructuredArguments{
		Constraints: normalizeProductSearchArgument(constraints),
		Negative:    normalizeProductSearchArgument(negative),
	}
}

func normalizeProductSearchArgument(input productSearchArguments) productSearchArguments {
	return productSearchArguments{
		Brands:     uniqueNonEmpty(input.Brands),
		Terms:      uniqueNonEmpty(input.Terms),
		Categories: uniqueNonEmpty(input.Categories),
		Features:   uniqueNonEmpty(input.Features),
	}
}

func emptyProductSearchArguments(input productSearchArguments) bool {
	return len(input.Brands) == 0 && len(input.Terms) == 0 && len(input.Categories) == 0 && len(input.Features) == 0
}

func filterProductsByStructuredNegative(products []domain.ProductCard, negative productSearchArguments) ([]domain.ProductCard, []string) {
	kept, dropped, _ := newProductNegativeFilter(negative, nil, nil).apply(products)
	return kept, dropped
}

func productRelevanceTerms(query string, genericConfig string) []string {
	lower := strings.ToLower(query)
	generic := map[string]bool{
		"推荐": true, "怎么选": true, "好用": true, "商品": true, "产品": true, "一下": true, "几个": true, "一款": true, "适合": true,
	}
	for _, term := range strings.FieldsFunc(genericConfig, func(r rune) bool {
		return r == ',' || r == '，' || r == ';' || r == '；' || r == '\n' || r == ' '
	}) {
		term = strings.TrimSpace(strings.ToLower(term))
		if term != "" {
			generic[term] = true
		}
	}
	out := make([]string, 0)
	seen := map[string]bool{}
	fieldTerms := strings.Fields(lower)
	for _, term := range fieldTerms {
		fieldTerms = append(fieldTerms, stripProductGenericAffix(term, generic)...)
	}
	for _, term := range append(fieldTerms, rag.QueryTerms(query)...) {
		term = strings.TrimSpace(strings.ToLower(term))
		if term == "" || seen[term] || generic[term] {
			continue
		}
		if strings.HasSuffix(term, "推") && strings.Contains(lower, term+"荐") {
			continue
		}
		containsGeneric := false
		for item := range generic {
			if item != "" && strings.Contains(term, item) {
				containsGeneric = true
				break
			}
		}
		if containsGeneric && len([]rune(term)) > 2 {
			continue
		}
		seen[term] = true
		out = append(out, term)
	}
	return removeCoveredProductRelevanceTerms(out, generic)
}

func stripProductGenericAffix(term string, generic map[string]bool) []string {
	out := make([]string, 0, 2)
	for item := range generic {
		if item == "" {
			continue
		}
		if strings.HasSuffix(term, item) {
			value := strings.TrimSpace(strings.TrimSuffix(term, item))
			if value != "" {
				out = append(out, value)
			}
		}
		if strings.HasPrefix(term, item) {
			value := strings.TrimSpace(strings.TrimPrefix(term, item))
			if value != "" {
				out = append(out, value)
			}
		}
	}
	return out
}

func removeCoveredProductRelevanceTerms(terms []string, generic map[string]bool) []string {
	if len(terms) <= 1 {
		return terms
	}
	out := make([]string, 0, len(terms))
	for _, term := range terms {
		covered := false
		termRunes := len([]rune(term))
		for _, other := range terms {
			if term == other {
				continue
			}
			if containsProductGenericTerm(other, generic) {
				continue
			}
			if termRunes < len([]rune(other)) && strings.Contains(other, term) {
				covered = true
				break
			}
		}
		if !covered {
			out = append(out, term)
		}
	}
	return out
}

func containsProductGenericTerm(term string, generic map[string]bool) bool {
	for item := range generic {
		if item != "" && strings.Contains(term, item) {
			return true
		}
	}
	return false
}

func productEvidenceCount(text string, terms []string) int {
	text = strings.ToLower(text)
	count := 0
	for _, term := range terms {
		if strings.Contains(text, strings.ToLower(term)) {
			count++
		}
	}
	return count
}

func productSearchText(product domain.ProductCard) string {
	parts := []string{
		product.ProductID,
		product.Name,
		product.Brand,
		product.CategoryID,
		product.MerchantName,
		product.RecommendReason,
	}
	parts = append(parts, product.Tags...)
	parts = append(parts, product.SellingPoints...)
	parts = append(parts, product.RiskNotes...)
	return strings.ToLower(strings.Join(parts, "\n"))
}

func productSearchMessage(status string, count int) string {
	switch status {
	case relevanceOK:
		return fmt.Sprintf("检索到 %d 个相关商品", count)
	case relevanceWeak:
		return "检索到弱相关候选，但没有达到可推荐要求"
	case relevanceNoMatch:
		return "没有检索到匹配商品"
	default:
		return fmt.Sprintf("检索到 %d 个商品", count)
	}
}
