package agent

import (
	"context"
	"slices"
	"strings"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

// productSearchRerankDiagnostics records the same payload after ranking and
// before relevance classification. Candidate counts refer to the pre-retry set.
func (r *Runtime) productSearchRerankDiagnostics(
	ctx context.Context,
	request productSearchRequest,
	rerank productRerankResult,
	demand productSearchDemand,
	execution map[string]any,
	candidateProductIDs, negativeDropped []string,
) map[string]any {
	run, args := request.run, request.args
	requirements, structured, products := demand.input, demand.structured, rerank.Products
	rerankPayload := map[string]any{
		"enabled":                               rerank.Enabled,
		"provider":                              rerank.Provider,
		"model":                                 rerank.Model,
		"fallback":                              rerank.Fallback,
		"error":                                 redactTraceText(rerank.Error),
		"scores":                                traceRerankScores(rerank.Scores, 20),
		"requirements":                          requirements.traceValue(),
		"input_budget_status":                   rerank.InputBudgetStatus,
		"model_call_attempted":                  rerank.ModelCallAttempted,
		"model_call_succeeded":                  rerank.ModelCallSucceeded,
		"requirements_satisfied":                "not_verified_by_transmission",
		"constraint_execution":                  execution,
		"product_evidence":                      rerank.Evidence,
		"request_budget":                        rerank.RequestBudget,
		"candidate_count_before_configured_cap": len(demand.eligible),
	}
	if strings.TrimSpace(run.RunID) != "" {
		status := "skipped"
		if rerank.ModelCallSucceeded {
			status = "ok"
		} else if rerank.Error != "" {
			status = "degraded"
		}
		r.trace(ctx, run, "tools.search_products.rerank", "rerank", "", status, 0, "", map[string]any{
			"query":                 args.Query,
			"rerank":                rerankPayload,
			"provider":              rerank.Provider,
			"model":                 rerank.Model,
			"fallback":              rerank.Fallback,
			"error":                 redactTraceText(rerank.Error),
			"candidate_product_ids": candidateProductIDs,
			"product_ids":           productCardIDs(products),
			"dropped_product_ids":   negativeDropped,
			"rerank_scores":         traceRerankScores(rerank.Scores, 20),
			"constraints":           structured.Constraints,
			"negative":              structured.Negative,
		})
	}
	return rerankPayload
}

// finishProductSearch rechecks the price after relevance/fallback, applies the
// display limit and assembles cards and diagnostics.
func (r *Runtime) finishProductSearch(
	request productSearchRequest,
	demand productSearchDemand,
	unverified []productRequirementFact,
	diagnostics, rerankPayload, execution map[string]any,
	relevance productRelevanceResult,
	negativeDropped, priceDropped []string,
) toolObservation {
	resolved, structured := demand.resolved, demand.structured
	limit, candidateProductIDs := request.args.Limit, relevance.CandidateProductIDs
	products := relevance.AllowedProducts
	if resolved.Budget != nil {
		// Ranking and relevance may only return cards from the price-checked
		// input. Verify that invariant without reparsing the prices.
		eligibleIDs := make(map[string]bool, len(demand.eligible))
		for _, p := range demand.eligible {
			eligibleIDs[p.ProductID] = true
		}
		products = slices.DeleteFunc(slices.Clone(products), func(p domain.ProductCard) bool {
			return !eligibleIDs[p.ProductID]
		})
		execution["price_final_recheck"] = "completed"
	}
	diagnostics["relevance_allowed_count"] = len(products)
	diagnostics["relevance_dropped_count"] = len(relevance.DroppedProductIDs) - len(appendUnique(append([]string{}, negativeDropped...), priceDropped...))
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
	diagnostics["rerank"] = rerankPayload
	diagnostics["returned_count"] = len(items)
	diagnostics["result_kind"] = "recommendations"
	if len(items) == 0 {
		if len(candidateProductIDs) == 0 {
			diagnostics["result_kind"] = "recall_empty"
		} else {
			diagnostics["result_kind"] = "insufficient_relevance"
		}
	}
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
