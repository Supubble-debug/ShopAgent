package agent

import (
	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

// These lists preserve the reason and order of removal at each filter boundary.
type productSearchDropped struct {
	negative []string
	excluded []excludedProduct
	category []string
	price    []string
}

// filterProductSearchCandidates applies purchase exclusions, catalog category,
// and strict price in that order. Each empty-result branch keeps its original
// answer state and diagnostics, before any ranking/model call is made.
func filterProductSearchCandidates(
	products []domain.ProductCard, categoryScope productCategoryScope,
	demand productSearchDemand,
	candidateProductIDs []string, diagnostics, execution map[string]any,
) ([]domain.ProductCard, productSearchDropped, *toolObservation) {
	structured, resolved := demand.structured, demand.resolved
	dropped := demand.dropped
	screenedCount := len(products)
	products = demand.eligible
	diagnostics["excluded_count"] = len(dropped.negative)
	diagnostics["excluded_product_ids"] = dropped.negative
	if len(dropped.negative) == screenedCount && len(candidateProductIDs) > 0 {
		diagnostics["items"] = []map[string]any{}
		diagnostics["constraints"] = structured.Constraints
		diagnostics["result_kind"] = "user_excluded_all"
		diagnostics["returned_count"] = 0
		return products, dropped, &toolObservation{
			Tool:                toolSearchProducts,
			OK:                  true,
			Message:             "召回候选全部被用户的选购条件排除；不能据此认定商品不存在或平台不经营该品牌",
			Result:              diagnostics,
			CandidateProductIDs: candidateProductIDs,
			DroppedProductIDs:   dropped.negative,
			RelevanceStatus:     relevanceWeak,
			RelevanceReason:     "候选商品全部命中选购排除条件",
		}
	}
	diagnostics["category_relevance"] = map[string]any{"status": categoryScope.Status, "object": categoryScope.Object, "dropped_product_ids": dropped.category, "unknown_category_policy": "existing_relevance_path"}
	if len(dropped.category) > 0 && len(dropped.category)+len(dropped.negative) == screenedCount {
		diagnostics["items"], diagnostics["returned_count"], diagnostics["result_kind"] = []any{}, 0, "insufficient_relevance"
		return products, dropped, &toolObservation{Tool: toolSearchProducts, OK: true, Message: "本次召回候选的已知目录品类与检索对象不符；不证明全库无货。", Result: diagnostics, CandidateProductIDs: candidateProductIDs, DroppedProductIDs: appendUnique(dropped.negative, dropped.category...), RelevanceStatus: relevanceNoMatch, RelevanceReason: "已知目录品类不符"}
	}
	if resolved.Budget != nil {
		execution["price_filter_status"] = "applied_to_recall"
		execution["price_filtered_count"] = len(dropped.price)
		execution["price_filtered_product_ids"] = dropped.price
		diagnostics["hard_constraints"] = map[string]any{"price": resolved.Budget, "status": "applied_to_recall", "filtered_product_ids": dropped.price, "filtered_count": len(dropped.price), "price_basis": "current_catalog_unit_price", "scope": "bounded_recall_not_platform_absence"}
	}
	if len(products) == 0 && len(dropped.price) > 0 {
		message := "本次召回中没有可确认" + productPriceDescription(resolved.Budget) + "的商品；不能放宽预算或推荐超预算商品，也不证明全库无货。"
		diagnostics["items"] = []map[string]any{}
		diagnostics["constraints"] = structured.Constraints
		diagnostics["result_kind"] = "hard_constraints_no_match"
		diagnostics["returned_count"] = 0
		return products, dropped, &toolObservation{Tool: toolSearchProducts, OK: true, Message: message, Result: diagnostics,
			CandidateProductIDs: candidateProductIDs, DroppedProductIDs: appendUnique(appendUnique(dropped.negative, dropped.category...), dropped.price...), RelevanceStatus: relevanceNoMatch, RelevanceReason: "本次同品类候选均未通过明确价格边界"}
	}
	return products, dropped, nil
}
