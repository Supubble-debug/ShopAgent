package agent

import (
	"context"
	"slices"
	"strings"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

func (s *productSearchState) prepareDiagnostics() {
	s.execution = productConstraintExecution(s.sources, s.demand.resolved, s.demand.structured, s.exclusions)
	effectiveIDs := []string{}
	for _, exclusion := range s.exclusions {
		effectiveIDs = appendUnique(effectiveIDs, exclusion.ProductIDs...)
	}
	s.diagnostics = map[string]any{
		"purpose":                             "recommendation",
		"requested_negative":                  s.args.Negative,
		"negative":                            s.demand.structured.Negative,
		"negative_sources":                    s.exclusions,
		"constraint_status":                   "validated",
		"negative_applied":                    len(s.dropped.negative) > 0,
		"effective_excluded_product_ids":      effectiveIDs,
		"recall_count":                        len(s.candidates),
		"evidence_scope":                      "bounded_recommendation_recall",
		"platform_absence_proven":             false,
		"execution_status":                    s.searchStatus,
		"requirements":                        s.demand.input.traceValue(),
		"constraint_execution":                s.execution,
		"purchase_preference_overrides":       s.overrides,
		"named_selection_dropped_product_ids": s.dropped.named,
	}
	if s.searchStatus == "degraded" {
		s.diagnostics["query_error"] = "recall_channel_unavailable"
	}
}

func (r *Runtime) rankProductSearch(ctx context.Context, s *productSearchState) {
	structured := s.demand.structured
	s.rerank = r.rerankProductsForSearch(ctx, s.demand.input, s.eligible, structured, s.args.RerankModelEnabled, s.work)
	s.rerankTrace = r.productSearchRerankDiagnostics(ctx, s)
	structured.Negative = productSearchArguments{}
	s.relevance = r.classifyProductSearchRelevanceWithRun(ctx, s.run, s.args.Query, s.rerank.Products, structured, s.args.LLMFilterEnabled)
	s.relevance.CandidateProductIDs = s.candidateIDs
	s.relevance.DroppedProductIDs = appendUnique(s.relevance.DroppedProductIDs, s.dropped.named...)
	filtered := appendUnique(s.dropped.negative, s.dropped.category...)
	filtered = appendUnique(filtered, s.dropped.price...)
	s.relevance.DroppedProductIDs = appendUnique(s.relevance.DroppedProductIDs, filtered...)
}

// productSearchRerankDiagnostics records the same payload after ranking and
// before relevance classification. Candidate counts precede the reranker cap.
func (r *Runtime) productSearchRerankDiagnostics(ctx context.Context, s *productSearchState) map[string]any {
	rerank := s.rerank
	structured := s.demand.structured
	rerankPayload := map[string]any{
		"enabled":                               rerank.Enabled,
		"provider":                              rerank.Provider,
		"model":                                 rerank.Model,
		"fallback":                              rerank.Fallback,
		"error":                                 redactTraceText(rerank.Error),
		"scores":                                traceRerankScores(rerank.Scores, 20),
		"requirements":                          s.demand.input.traceValue(),
		"input_budget_status":                   rerank.InputBudgetStatus,
		"model_call_attempted":                  rerank.ModelCallAttempted,
		"model_call_succeeded":                  rerank.ModelCallSucceeded,
		"requirements_satisfied":                "not_verified_by_transmission",
		"constraint_execution":                  s.execution,
		"product_evidence":                      rerank.Evidence,
		"request_budget":                        rerank.RequestBudget,
		"candidate_count_before_configured_cap": len(s.eligible),
	}
	if strings.TrimSpace(s.run.RunID) != "" {
		status := "skipped"
		if rerank.ModelCallSucceeded {
			status = "ok"
		} else if rerank.Error != "" {
			status = "degraded"
		}
		r.trace(ctx, s.run, "tools.search_products.rerank", "rerank", "", status, 0, "", map[string]any{
			"query":                 s.args.Query,
			"rerank":                rerankPayload,
			"provider":              rerank.Provider,
			"model":                 rerank.Model,
			"fallback":              rerank.Fallback,
			"error":                 redactTraceText(rerank.Error),
			"candidate_product_ids": s.candidateIDs,
			"product_ids":           productCardIDs(rerank.Products),
			"dropped_product_ids":   s.dropped.negative,
			"rerank_scores":         traceRerankScores(rerank.Scores, 20),
			"constraints":           structured.Constraints,
			"negative":              structured.Negative,
		})
	}
	return rerankPayload
}

// finishProductSearch rechecks the price after relevance/fallback, applies the
// display limit and assembles cards and diagnostics.
func (s *productSearchState) finishProductSearch() toolObservation {
	resolved, structured := s.demand.resolved, s.demand.structured
	diagnostics, relevance := s.diagnostics, s.relevance
	limit := s.args.Limit
	products := relevance.AllowedProducts
	if resolved.Budget != nil {
		// Ranking and relevance may only return cards from the price-checked
		// input. Verify that invariant without reparsing the prices.
		eligibleIDs := make(map[string]bool, len(s.eligible))
		for _, p := range s.eligible {
			eligibleIDs[p.ProductID] = true
		}
		products = slices.DeleteFunc(slices.Clone(products), func(p domain.ProductCard) bool {
			return !eligibleIDs[p.ProductID]
		})
		s.execution["price_final_recheck"] = "completed"
	}
	diagnostics["relevance_allowed_count"] = len(products)
	diagnostics["relevance_dropped_count"] = len(relevance.DroppedProductIDs) - len(appendUnique(s.dropped.negative, s.dropped.price...))
	if len(products) > limit {
		products = products[:limit]
		relevance.AllowedProductIDs = productCardIDs(products)
	}
	items := make([]map[string]any, 0, len(products))
	productIDs := make([]string, 0, len(products))
	for _, product := range products {
		productIDs = append(productIDs, product.ProductID)
		items = append(items, map[string]any{
			"product_id":       product.ProductID,
			"sku_id":           product.SkuID,
			"name":             product.Name,
			"brand":            product.Brand,
			"price":            product.Price,
			"image_url":        product.ImageURL,
			"stock_status":     product.StockStatus,
			"merchant_name":    product.MerchantName,
			"selling_points":   product.SellingPoints,
			"risk_notes":       product.RiskNotes,
			"recommend_reason": truncateRunes(product.RecommendReason, 180),
		})
	}
	if len(productIDs) == 0 && relevance.Status == relevanceOK {
		relevance.Status = relevanceNoMatch
		relevance.Reason = "检索成功但没有达到可挂品相关性要求的商品"
	}
	diagnostics["items"] = items
	diagnostics["constraints"] = structured.Constraints
	diagnostics["rerank"] = s.rerankTrace
	diagnostics["returned_count"] = len(items)
	diagnostics["result_kind"] = "recommendations"
	if len(items) == 0 {
		if len(s.candidateIDs) == 0 {
			diagnostics["result_kind"] = "recall_empty"
		} else {
			diagnostics["result_kind"] = "insufficient_relevance"
		}
	}
	unverified := unverifiedProductRequirements(s.sources, resolved)
	return toolObservation{
		Tool:                toolSearchProducts,
		OK:                  true,
		Message:             productSearchMessage(relevance.Status, len(items)) + "；仅代表本次推荐候选范围，不证明全库不存在或平台不经营某品牌。" + productUnverifiedNotice(unverified),
		Result:              diagnostics,
		ProductIDs:          productIDs,
		recommendations:     products,
		CandidateProductIDs: relevance.CandidateProductIDs,
		DroppedProductIDs:   relevance.DroppedProductIDs,
		RelevanceStatus:     relevance.Status,
		RelevanceReason:     relevance.Reason,
	}
}
