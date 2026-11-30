package agent

import (
	"context"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

func (r *Runtime) recallProductSearchCandidates(ctx context.Context, s *productSearchState, execCtx toolExecutionContext) *toolObservation {
	s.categories = r.productCategoryTree(ctx)
	if sources, err := r.productUserSources(ctx, s.run); err == nil {
		s.sources = sources
	}
	s.structured = normalizeProductSearchArguments(s.args.Constraints, s.args.Negative)
	query, selection, selectionErr := s.selectQuery(execCtx)
	s.selection = selection
	if selectionErr != nil {
		failure := argumentFailure(toolSearchProducts, selectionErr)
		return &failure
	}
	s.args.Query = query
	products, queryErr := r.recallProductSearch(ctx, query)
	s.searchStatus = "ok"
	if queryErr != nil && len(products) == 0 {
		s.searchStatus = "error"
		return &toolObservation{
			Tool:    toolSearchProducts,
			Message: "商品查询失败，当前无法确认；不能把故障解释为没有商品",
			Result: map[string]any{
				"purpose": "recommendation", "execution_status": "error", "result_kind": "query_error",
				"evidence_scope": "unavailable", "platform_absence_proven": false,
			},
		}
	}
	if queryErr != nil {
		s.searchStatus = "degraded"
	}
	if selection.UserScope != "" {
		s.categoryScope = recommendationCategoryScope(s.categories, selection.QueryCategory).productCategoryScope
	} else {
		s.categoryScope = productCategoryScopeForQuery(s.categories, query)
	}
	s.negativeFilter = r.productNegativeFilter(ctx, s.structured.Negative, s.categories)
	s.candidates = products
	s.candidateIDs = productCardIDs(products)
	return nil
}

// recallProductSearch keeps checked-query and legacy-store fallback behavior.
func (r *Runtime) recallProductSearch(ctx context.Context, query string) ([]domain.ProductCard, error) {
	configValues := map[string]string{}
	if r.configs != nil {
		configValues = r.configs.GetMap(ctx)
	}
	initialVectorLimit := intFromMap(configValues, "retrieval.product.initial_vector_limit", 80)
	keywordEnabled := boolFromMap(configValues, "retrieval.keyword.enabled", true)
	vectorEnabled := boolFromMap(configValues, "retrieval.vector.enabled", true)
	deps := r.storeDependencies()
	if reader := deps.searchChannels; reader != nil {
		return reader.SearchProductsWithChannels(ctx, query, keywordEnabled, vectorEnabled, initialVectorLimit)
	}
	if reader := deps.checkedSearch; reader != nil {
		return reader.SearchProductsChecked(ctx, query, initialVectorLimit)
	}
	return deps.catalog.SearchProductsLimit(ctx, query, initialVectorLimit), nil
}
