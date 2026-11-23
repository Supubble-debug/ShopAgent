package agent

import (
	"slices"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

// These lists preserve the reason and order of removal at each filter boundary.
type productSearchDropped struct {
	named    []string
	negative []string
	excluded []excludedProduct
	category []string
	price    []string
}

func (s *productSearchState) filterNamedSelection() {
	overrides, namedMatches := productSelectionOverrides(s.sources, s.candidates, s.exclusions, s.categories)
	s.overrides = overrides
	s.dropped.named = []string{}
	if len(overrides) != 0 {
		ids := productCardIDs(namedMatches)
		for _, product := range s.candidates {
			if !containsString(ids, product.ProductID) {
				s.dropped.named = append(s.dropped.named, product.ProductID)
			}
		}
		s.candidates = namedMatches
	}
}

func (s *productSearchState) filterPurchaseAndCategory() {
	s.eligible, s.dropped.negative, s.dropped.excluded = filterProductPurchasePreferences(s.candidates, s.exclusions, s.overrides, s.sources.Current.MessageID)
	s.eligible, s.dropped.category = s.categoryScope.filter(s.eligible)
}

// Apply the final price after purchase and category filtering. Each empty
// result keeps the diagnostics from the filter that exhausted the candidates.
func (s *productSearchState) filterProductSearchCandidates() *toolObservation {
	s.scopeExcludedProducts()
	structured, resolved := s.demand.structured, s.demand.resolved
	dropped := &s.dropped
	diagnostics, execution := s.diagnostics, s.execution
	screenedCount := len(s.candidates)
	diagnostics["excluded_count"] = len(dropped.negative)
	diagnostics["excluded_product_ids"] = dropped.negative
	if len(dropped.negative) == screenedCount && len(s.candidateIDs) > 0 {
		diagnostics["items"] = []map[string]any{}
		diagnostics["constraints"] = structured.Constraints
		diagnostics["result_kind"] = "user_excluded_all"
		diagnostics["returned_count"] = 0
		return &toolObservation{
			Tool:                toolSearchProducts,
			OK:                  true,
			Message:             "召回候选全部被用户的选购条件排除；不能据此认定商品不存在或平台不经营该品牌",
			Result:              diagnostics,
			CandidateProductIDs: s.candidateIDs,
			DroppedProductIDs:   dropped.negative,
			RelevanceStatus:     relevanceWeak,
			RelevanceReason:     "候选商品全部命中选购排除条件",
		}
	}
	diagnostics["category_relevance"] = map[string]any{"status": s.categoryScope.Status, "object": s.categoryScope.Object, "dropped_product_ids": dropped.category, "unknown_category_policy": "existing_relevance_path"}
	if len(dropped.category) > 0 && len(dropped.category)+len(dropped.negative) == screenedCount {
		diagnostics["items"], diagnostics["returned_count"], diagnostics["result_kind"] = []any{}, 0, "insufficient_relevance"
		return &toolObservation{Tool: toolSearchProducts, OK: true, Message: "本次召回候选的已知目录品类与检索对象不符；不证明全库无货。", Result: diagnostics, CandidateProductIDs: s.candidateIDs, DroppedProductIDs: appendUnique(dropped.negative, dropped.category...), RelevanceStatus: relevanceNoMatch, RelevanceReason: "已知目录品类不符"}
	}
	s.eligible, dropped.price = filterProductsByPrice(s.eligible, resolved.Budget)
	if resolved.Budget != nil {
		execution["price_filter_status"] = "applied_to_recall"
		execution["price_filtered_count"] = len(dropped.price)
		execution["price_filtered_product_ids"] = dropped.price
		diagnostics["hard_constraints"] = map[string]any{"price": resolved.Budget, "status": "applied_to_recall", "filtered_product_ids": dropped.price, "filtered_count": len(dropped.price), "price_basis": "current_catalog_unit_price", "scope": "bounded_recall_not_platform_absence"}
	}
	if len(s.eligible) == 0 && len(dropped.price) > 0 {
		message := "本次召回中没有可确认" + productPriceDescription(resolved.Budget) + "的商品；不能放宽预算或推荐超预算商品，也不证明全库无货。"
		diagnostics["items"] = []map[string]any{}
		diagnostics["constraints"] = structured.Constraints
		diagnostics["result_kind"] = "hard_constraints_no_match"
		diagnostics["returned_count"] = 0
		return &toolObservation{Tool: toolSearchProducts, OK: true, Message: message, Result: diagnostics,
			CandidateProductIDs: s.candidateIDs, DroppedProductIDs: appendUnique(appendUnique(dropped.negative, dropped.category...), dropped.price...), RelevanceStatus: relevanceNoMatch, RelevanceReason: "本次同品类候选均未通过明确价格边界"}
	}
	return nil
}

// Scope the notice without changing the exclusion IDs used for diagnostics.
func (s *productSearchState) scopeExcludedProducts() {
	if len(s.dropped.excluded) == 0 {
		return
	}
	inScope, _ := s.categoryScope.filter(s.candidates)
	if s.selection.UserScope == "" && s.categoryScope.Status == "known_catalog_category_checked" {
		// Catalog ancestry excludes accessories that only contain the category name.
		scope := recommendationCategoryScope(s.categories, s.categoryScope.Object)
		inScope, _ = scope.filter(inScope)
	}
	inScope, _ = filterProductsByPrice(inScope, s.demand.resolved.Budget)
	ids := make(map[string]bool, len(inScope))
	for _, product := range inScope {
		ids[product.ProductID] = true
	}
	s.dropped.excluded = slices.DeleteFunc(s.dropped.excluded, func(product excludedProduct) bool {
		return !ids[product.ID]
	})
}

func productMatchesPrice(product domain.ProductCard, budget *productPriceConstraint) bool {
	if budget == nil {
		return true
	}
	price, err := productMoneyCents(product.Price)
	return err == nil && (budget.MinCents == nil || price >= *budget.MinCents) && (budget.MaxCents == nil || price <= *budget.MaxCents)
}

func filterProductsByPrice(products []domain.ProductCard, budget *productPriceConstraint) ([]domain.ProductCard, []string) {
	if budget == nil {
		return products, nil
	}
	allowed := make([]domain.ProductCard, 0, len(products))
	dropped := []string{}
	for _, product := range products {
		if !productMatchesPrice(product, budget) {
			dropped = append(dropped, product.ProductID)
			continue
		}
		allowed = append(allowed, product)
	}
	return allowed, dropped
}
