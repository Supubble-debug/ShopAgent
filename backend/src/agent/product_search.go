package agent

import (
	"context"
	"encoding/json"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

// productSearchState belongs to a single search. Each call supplies its own price bounds.
type productSearchState struct {
	run        domain.AgentRun
	args       readToolArguments
	sources    domain.ProductUserSources
	structured productSearchStructuredArguments
	categories []domain.Category
	selection  recommendationQueryDecision

	searchStatus  string
	categoryScope productCategoryScope
	candidates    []domain.ProductCard
	candidateIDs  []string

	negativeFilter productNegativeFilter
	eligible       []domain.ProductCard
	dropped        productSearchDropped
	input          productRerankInput

	diagnostics map[string]any
	rerank      productRerankResult
	rerankTrace map[string]any
	relevance   productRelevanceResult
}

func (r *Runtime) toolSearchProducts(ctx context.Context, run domain.AgentRun, raw json.RawMessage) toolObservation {
	return r.toolSearchProductsWithContext(ctx, run, raw, toolExecutionContext{})
}

func (r *Runtime) toolSearchProductsWithContext(ctx context.Context, run domain.AgentRun, raw json.RawMessage, execCtx toolExecutionContext) toolObservation {
	search := productSearchState{run: run, searchStatus: "not_executed"}
	observation := r.runProductSearch(ctx, &search, raw, execCtx)
	return search.completeObservation(observation)
}

func (r *Runtime) runProductSearch(ctx context.Context, search *productSearchState, raw json.RawMessage, execCtx toolExecutionContext) toolObservation {
	args, err := decodeReadToolArguments(toolSearchProducts, raw)
	if err != nil {
		return argumentFailure(toolSearchProducts, err)
	}
	search.args = args
	if early := r.recallProductSearchCandidates(ctx, search, execCtx); early != nil {
		return *early
	}
	search.input = newProductRerankInput(search.run, search.sources, search.args.Query, search.structured)
	search.prepareDiagnostics()
	if early := search.filterProductSearchCandidates(); early != nil {
		return *early
	}

	r.rankProductSearch(ctx, search)
	return search.finishProductSearch()
}

func (s *productSearchState) completeObservation(observation toolObservation) toolObservation {
	observation.excludedProducts = s.dropped.excluded
	observation.priceDroppedIDs = s.dropped.price
	if s.selection.UserScope != "" {
		attachRecommendationSearch(&observation, s.selection, s.categoryScope, s.searchStatus)
	}
	return observation
}
