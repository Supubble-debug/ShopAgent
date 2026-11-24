package agent

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

type productRerankResult struct {
	Products           []domain.ProductCard
	Scores             []productRerankScore
	Enabled            bool
	Provider           string
	Model              string
	Fallback           bool
	Error              string
	InputBudgetStatus  string
	ModelCallAttempted bool
	ModelCallSucceeded bool
	Evidence           []rerankProductEvidence
	RequestBudget      map[string]any
}

type productRerankScore struct {
	ProductID string
	Score     float64
	Reasons   []string
	Index     int
}

func (r *Runtime) rerankProductsForSearch(ctx context.Context, input productRerankInput, products []domain.ProductCard, structured productSearchStructuredArguments, modelEnabledOverride *bool, work *rerankWork) productRerankResult {
	result := productRerankResult{Products: products, InputBudgetStatus: "not_attempted"}
	if len(products) == 0 {
		return result
	}
	if r.configs == nil {
		return result
	}
	values := r.configs.GetMap(ctx)
	if !boolFromMap(values, "retrieval.product.rerank.enabled", true) {
		return result
	}
	rerankErr := ""
	modelEnabled := boolFromMap(values, "retrieval.product.rerank.model_enabled", true)
	if modelEnabledOverride != nil {
		modelEnabled = *modelEnabledOverride
	}
	if modelEnabled && r.llm != nil {
		modelResult, err := r.rerankProductsByModel(ctx, input.Query, products, values, work)
		if err == nil {
			return modelResult
		}
		result.RequestBudget = modelResult.RequestBudget
		result.Evidence = modelResult.Evidence
		result.InputBudgetStatus = modelResult.InputBudgetStatus
		result.ModelCallAttempted = modelResult.ModelCallAttempted
		rerankErr = err.Error()
		result.Error = rerankErr
		if r.logger != nil {
			r.logger.Warn("product rerank model fallback", "error", err)
		}
		if !boolFromMap(values, "retrieval.product.rerank.fallback_rule_enabled", true) {
			return result
		}
	}
	ruleResult := r.rerankProductsByRule(input.RecallQuery, products, structured, values)
	ruleResult.RequestBudget = result.RequestBudget
	ruleResult.Evidence = result.Evidence
	ruleResult.InputBudgetStatus = result.InputBudgetStatus
	ruleResult.ModelCallAttempted = result.ModelCallAttempted
	result = ruleResult
	if rerankErr != "" {
		result.Error = rerankErr
		result.Fallback = true
	}
	return result
}

func (r *Runtime) rerankProductsByModel(ctx context.Context, query string, products []domain.ProductCard, values map[string]string, work *rerankWork) (productRerankResult, error) {
	maxCandidates := intFromMap(values, "retrieval.product.rerank.max_candidates", len(products))
	if maxCandidates <= 0 || maxCandidates > len(products) {
		maxCandidates = len(products)
	}
	candidates := products
	if len(candidates) > maxCandidates {
		candidates = candidates[:maxCandidates]
	}

	config := RerankConfig{
		BaseURL: strings.TrimSpace(values["retrieval.product.rerank.base_url"]),
		APIKey:  firstNonEmpty(values["retrieval.product.rerank.api_key"], values["ai.qwen.api_key"], values["ai.api_key"]),
		Model:   firstNonEmpty(values["retrieval.product.rerank.model"], "qwen3-vl-rerank"),
		TopN:    maxCandidates,
	}
	documents, evidence, prepErr := r.prepareRerankDocuments(ctx, config.Model, query, candidates, work)
	budgetStatus, err := productRerankBudget(config.Model, query, documents)
	result := productRerankResult{Products: products, InputBudgetStatus: budgetStatus, Evidence: evidence, RequestBudget: productRerankBudgetDiagnostics(config.Model, query, documents)}
	if prepErr != nil {
		return result, prepErr
	}
	if err != nil {
		return result, err
	}
	if err := r.verifyRerankRequestBudget(config, query, documents, result.RequestBudget); err != nil {
		result.InputBudgetStatus = "verified_adapter_limit_exceeded"
		return result, err
	}
	result.ModelCallAttempted = true
	results, err := r.llm.Rerank(ctx, config, query, documents)
	if err != nil {
		return result, err
	}
	if len(results) == 0 {
		return result, errors.New("rerank returned no valid results")
	}
	byID := make(map[string]domain.ProductCard, len(candidates))
	for _, product := range candidates {
		byID[product.ProductID] = product
	}
	seen := map[string]bool{}
	out := make([]domain.ProductCard, 0, len(results))
	scores := make([]productRerankScore, 0, len(results))
	for index, item := range results {
		product, ok := byID[item.ID]
		if !ok || seen[item.ID] {
			continue
		}
		seen[item.ID] = true
		out = append(out, product)
		scores = append(scores, productRerankScore{
			ProductID: item.ID,
			Score:     item.Score,
			Reasons:   []string{"qwen3_vl_rerank"},
			Index:     index,
		})
	}
	for _, product := range candidates {
		if seen[product.ProductID] {
			continue
		}
		out = append(out, product)
		scores = append(scores, productRerankScore{
			ProductID: product.ProductID,
			Score:     0,
			Reasons:   []string{"rerank_not_returned"},
			Index:     len(scores),
		})
	}
	out = filterProductsByModelRerankScore(out, scores, values)
	return productRerankResult{
		Products:           out,
		Scores:             scores,
		Enabled:            true,
		Provider:           "dashscope",
		Model:              config.Model,
		InputBudgetStatus:  budgetStatus,
		ModelCallAttempted: true,
		ModelCallSucceeded: true,
		Evidence:           evidence,
		RequestBudget:      result.RequestBudget,
	}, nil
}

func filterProductsByModelRerankScore(products []domain.ProductCard, scores []productRerankScore, values map[string]string) []domain.ProductCard {
	if len(products) == 0 || len(scores) == 0 {
		return products
	}
	minScore := floatFromMap(values, "retrieval.product.rerank.model_min_score", 0.50)
	maxDelta := floatFromMap(values, "retrieval.product.rerank.model_max_score_delta", 0.12)
	topScore := scores[0].Score
	threshold := minScore
	if maxDelta > 0 && topScore-maxDelta > threshold {
		threshold = topScore - maxDelta
	}
	allowed := make(map[string]bool, len(scores))
	for _, score := range scores {
		if score.Score >= threshold {
			allowed[score.ProductID] = true
		}
	}
	filtered := make([]domain.ProductCard, 0, len(products))
	for _, product := range products {
		if allowed[product.ProductID] {
			filtered = append(filtered, product)
		}
	}
	return filtered
}

func (r *Runtime) rerankProductsByRule(query string, products []domain.ProductCard, structured productSearchStructuredArguments, values map[string]string) productRerankResult {
	result := productRerankResult{Products: products, Enabled: true, Provider: "rule"}
	type scoredProduct struct {
		product domain.ProductCard
		score   productRerankScore
		index   int
	}
	genericTerms := values["retrieval.rerank.generic_terms"]
	terms := productRelevanceTerms(query, genericTerms)
	weights := productRerankWeights{
		QueryTerm:   floatFromMap(values, "retrieval.product.rerank.weight.query_term", 6),
		Constraint:  floatFromMap(values, "retrieval.product.rerank.weight.constraint", 12),
		Brand:       floatFromMap(values, "retrieval.product.rerank.weight.brand", 18),
		Category:    floatFromMap(values, "retrieval.product.rerank.weight.category", 10),
		QueryPhrase: floatFromMap(values, "retrieval.product.rerank.weight.query_phrase", 2),
	}
	scored := make([]scoredProduct, 0, len(products))
	for index, product := range products {
		score := scoreProductForRerank(query, terms, product, structured.Constraints, weights, index)
		scored = append(scored, scoredProduct{product: product, score: score, index: index})
	}
	sort.SliceStable(scored, func(i, j int) bool {
		if scored[i].score.Score == scored[j].score.Score {
			return scored[i].index < scored[j].index
		}
		return scored[i].score.Score > scored[j].score.Score
	})
	maxCandidates := intFromMap(values, "retrieval.product.rerank.max_candidates", len(scored))
	if maxCandidates <= 0 || maxCandidates > len(scored) {
		maxCandidates = len(scored)
	}
	out := make([]domain.ProductCard, 0, len(scored))
	scores := make([]productRerankScore, 0, len(scored))
	for i, item := range scored {
		item.score.Index = i
		scores = append(scores, item.score)
		if i >= maxCandidates {
			continue
		}
		out = append(out, item.product)
	}
	result.Products = out
	result.Scores = scores
	result.Enabled = true
	return result
}

type productRerankWeights struct {
	QueryTerm   float64
	Constraint  float64
	Brand       float64
	Category    float64
	QueryPhrase float64
}

func scoreProductForRerank(query string, queryTerms []string, product domain.ProductCard, constraints productSearchArguments, weights productRerankWeights, index int) productRerankScore {
	text := strings.ToLower(productSearchText(product))
	name := strings.ToLower(product.Name)
	brand := strings.ToLower(product.Brand)
	category := strings.ToLower(product.CategoryID)
	score := 0.0
	reasons := make([]string, 0, 6)
	for _, term := range queryTerms {
		term = strings.TrimSpace(strings.ToLower(term))
		if term == "" || !strings.Contains(text, term) {
			continue
		}
		score += weights.QueryTerm
		reasons = append(reasons, "query_term:"+term)
		if strings.Contains(name, term) {
			score += weights.QueryTerm * 0.5
			reasons = append(reasons, "title:"+term)
		}
	}
	for _, term := range constraints.Brands {
		term = strings.TrimSpace(strings.ToLower(term))
		if term == "" || !strings.Contains(text, term) {
			continue
		}
		score += weights.Constraint
		reasons = append(reasons, "constraint:"+term)
		if strings.Contains(brand, term) {
			score += weights.Brand
			reasons = append(reasons, "brand:"+term)
		}
	}
	for _, term := range constraints.Categories {
		term = strings.TrimSpace(strings.ToLower(term))
		if term == "" || !strings.Contains(text, term) {
			continue
		}
		score += weights.Constraint + weights.Category
		reasons = append(reasons, "category:"+term)
		if strings.Contains(category, term) {
			score += weights.Category
		}
	}
	for _, term := range constraints.Terms {
		term = strings.TrimSpace(strings.ToLower(term))
		if term == "" || !strings.Contains(text, term) {
			continue
		}
		score += weights.Constraint
		reasons = append(reasons, "constraint:"+term)
	}
	query = strings.TrimSpace(strings.ToLower(query))
	if query != "" && strings.Contains(text, query) {
		score += weights.QueryPhrase
		reasons = append(reasons, "query_phrase")
	}
	if len(reasons) == 0 {
		reasons = append(reasons, "original_order")
	}
	return productRerankScore{ProductID: product.ProductID, Score: score, Reasons: reasons, Index: index}
}

func productRerankDocument(product domain.ProductCard) string {
	parts := []string{
		"product_id: " + product.ProductID,
		"name: " + product.Name,
		"brand: " + product.Brand,
		"price: " + product.Price,
		"category_id: " + product.CategoryID,
		"merchant: " + product.MerchantName,
		"stock_status: " + product.StockStatus,
		"merchant_id: " + product.MerchantID,
		"risk_notes: " + strings.Join(product.RiskNotes, "；"),
	}
	if len(product.Tags) > 0 {
		parts = append(parts, "tags: "+strings.Join(product.Tags, "、"))
	}
	if len(product.SellingPoints) > 0 {
		parts = append(parts, "selling_points: "+strings.Join(product.SellingPoints, "、"))
	}
	if strings.TrimSpace(product.RecommendReason) != "" {
		parts = append(parts, "recommend_reason: "+product.RecommendReason)
	}
	return strings.Join(parts, "\n")
}

func rerankQuery(query string, structured productSearchStructuredArguments) string {
	parts := []string{"召回关键词（无可信原文的兼容输入）：" + strings.TrimSpace(query)}
	if !emptyProductSearchArguments(structured.Constraints) {
		raw, _ := json.Marshal(structured.Constraints)
		parts = append(parts, "正向约束："+string(raw))
	}
	if !emptyProductSearchArguments(structured.Negative) {
		raw, _ := json.Marshal(structured.Negative)
		parts = append(parts, "负向约束："+string(raw))
	}
	return strings.Join(parts, "\n")
}

func traceRerankScores(scores []productRerankScore, limit int) []map[string]any {
	if limit <= 0 || limit > len(scores) {
		limit = len(scores)
	}
	out := make([]map[string]any, 0, limit)
	for _, score := range scores[:limit] {
		out = append(out, map[string]any{
			"product_id": score.ProductID,
			"score":      score.Score,
			"reasons":    score.Reasons,
			"rank":       score.Index + 1,
		})
	}
	return out
}
