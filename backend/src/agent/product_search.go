package agent

import (
	"context"
	"encoding/json"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

// productSearchState belongs to a single search. ReAct supplies query history,
// and only the user preference and requirement cache is shared across calls.
type productSearchState struct {
	run        domain.AgentRun
	args       readToolArguments
	sources    domain.ProductUserSources
	exclusions []userExclusion
	negative   productSearchArguments
	categories []domain.Category
	selection  recommendationQueryDecision

	searchStatus   string
	categoryScope  productCategoryScope
	currentPrice   *productPriceConstraint
	inquiryTargets []string
	inventory      *domain.ProductPresenceReport
	candidates     []domain.ProductCard
	candidateIDs   []string

	overrides map[string][]string
	eligible  []domain.ProductCard
	dropped   productSearchDropped
	demand    productSearchDemand
	work      *rerankWork

	execution   map[string]any
	diagnostics map[string]any
	rerank      productRerankResult
	rerankTrace map[string]any
	relevance   productRelevanceResult
}

func (r *Runtime) toolSearchProducts(ctx context.Context, run domain.AgentRun, raw json.RawMessage) toolObservation {
	return r.toolSearchProductsWithContext(ctx, run, raw, toolExecutionContext{})
}

func (r *Runtime) toolSearchProductsWithContext(ctx context.Context, run domain.AgentRun, raw json.RawMessage, execCtx toolExecutionContext) toolObservation {
	ctx = withProductPreferenceState(ctx, run)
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
	search.filterNamedSelection()
	search.work = r.newRerankWork(ctx, search.run)

	// Resolve demand against the same candidates that survived the first two
	// filters. Only the final resolved budget can set the actual price drops.
	search.filterPurchaseAndCategory()
	search.demand = r.resolveProductSearchDemand(ctx, search)
	search.prepareDiagnostics()
	if early := search.filterProductSearchCandidates(); early != nil {
		return *early
	}

	r.rankProductSearch(ctx, search)
	return search.finishProductSearch()
}

func (s *productSearchState) completeObservation(observation toolObservation) toolObservation {
	observation.excludedProducts = s.dropped.excluded
	if s.inventory != nil {
		observation.Result["inquiry_category_only"] = len(s.inquiryTargets) == 1 && categoryScopeMatchesInquiry(s.categoryScope, s.inquiryTargets[0])
		attachProductInventory(&observation, *s.inventory, s.exclusions, s.currentPrice)
	}
	if s.selection.UserScope != "" {
		attachRecommendationSearch(&observation, s.selection, s.categoryScope, s.searchStatus)
	}
	return observation
}
