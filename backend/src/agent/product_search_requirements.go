package agent

import (
	"context"
	"slices"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

// productSearchRequest carries the validated inputs shared by demand and
// result processing. It is local to one tool call and adds no runtime state.
type productSearchRequest struct {
	run        domain.AgentRun
	args       readToolArguments
	userScope  string
	sources    domain.ProductUserSources
	categories []domain.Category
	exclusions []userExclusion
}

type productSearchDemand struct {
	resolved   productRequirementResolution
	structured productSearchStructuredArguments
	input      productRerankInput
	eligible   []domain.ProductCard
	dropped    productSearchDropped
}

// resolveProductSearchDemand preserves current-price shortcuts, historical
// corrections/revocations, grounding, and the existing long-input retry/cache.
func (r *Runtime) resolveProductSearchDemand(
	ctx context.Context,
	request productSearchRequest,
	products []domain.ProductCard,
	structured productSearchStructuredArguments,
	overrides map[string][]string,
	categoryScope productCategoryScope,
	currentPrice *productPriceConstraint,
	targets []string,
) productSearchDemand {
	run, args, sources := request.run, request.args, request.sources
	categories, exclusions := request.categories, request.exclusions
	// A recall refinement is not a new object in the user's source text.
	requirementsQuery := firstNonEmpty(request.userScope, args.Query)
	// A trusted, self-contained current task's explicit price can conclusively
	// reject this recall without resolving optional historical preferences.
	// This never admits a candidate or infers absence beyond this recall.
	resolved := productRequirementResolution{}
	var dropped productSearchDropped
	var eligible []domain.ProductCard
	eligible, dropped.negative, dropped.excluded = filterProductPurchasePreferences(products, exclusions, overrides, sources.Current.MessageID)
	eligible, dropped.category = categoryScope.filter(eligible)
	var priced []domain.ProductCard
	currentPriceMiss := false
	if len(targets) == 0 && len(eligible) > 0 && currentPrice != nil &&
		currentProductRecommendationObject(sources.Current.Content, requirementsQuery) != "" &&
		currentProductGenericPriceClauses(sources.Current.Content) && !multipleProductBudgets(sources.Current.Content) {
		priced, dropped.price = filterProductsByPrice(eligible, currentPrice)
		currentPriceMiss = len(priced) == 0
	}
	if len(targets) > 0 {
		resolved = productRequirementResolution{Status: "current_only", Budget: currentPrice, PriceStatus: productPriceStatus(sources.Current.Content, currentPrice)}
		if resolved.PriceStatus == "unverified" || multipleProductBudgets(sources.Current.Content) {
			resolved.Budget = nil
			resolved.PriceStatus = "unverified"
		}
	} else if currentPriceMiss {
		resolved = productRequirementResolution{Status: "current_price_no_match_history_not_evaluated", Budget: currentPrice, PriceStatus: "strict"}
	} else {
		requirementSources := sources
		if recipient, separate, replaceTask, _ := purchaseTaskOpening(sources.Current.Content); recipient != "" || separate || replaceTask {
			requirementSources = productPreferenceTaskSources(sources, categories)
		}
		resolved = r.resolveProductRequirements(ctx, run, requirementSources, requirementsQuery, args.RerankModelEnabled)
		if current, confirmed := preferExplicitCurrentRequirements(requirementSources, categories, requirementsQuery, exclusions, resolved); confirmed {
			resolved = current
			r.trace(ctx, run, "product.requirements", "current_selection_applied", "", "ok", 0, "", map[string]any{
				"reason": "explicit_current_object_and_exclusion", "task_anchor_message_id": resolved.Anchor, "price_status": resolved.PriceStatus,
			})
		}
	}
	removedConstraints := []string{}
	if sources.Current.MessageID != "" {
		structured.Constraints, removedConstraints = resolved.groundConstraints(sources.Current.Content, structured.Constraints)
	}
	requirements := newProductRerankInput(run, sources, args.Query, structured).withResolvedRequirements(resolved, removedConstraints, structured).withPurchaseExceptions(products, overrides)
	// A moderately sized query may still exceed the repeated-query request
	// budget with many candidates. Extract user evidence, not unrelated product
	// fields, when even empty documents cannot fit.
	if priced == nil || resolved.Budget == nil || !sameProductPriceBounds(currentPrice, resolved.Budget) {
		priced, dropped.price = filterProductsByPrice(eligible, resolved.Budget)
	}
	values := r.rerankExtractionValues(ctx)
	modelOn := boolFromMap(values, "retrieval.product.rerank.model_enabled", true)
	if args.RerankModelEnabled != nil {
		modelOn = *args.RerankModelEnabled
	}
	if !resolved.LongInput && requirements.OriginalUserMessage != "" && len(priced) > 0 && modelOn && boolFromMap(values, "retrieval.product.rerank.enabled", true) && boolFromMap(values, "retrieval.product.rerank.extraction.enabled", true) {
		n := len(priced)
		max := intFromMap(values, "retrieval.product.rerank.max_candidates", n)
		if max > 0 && n > max {
			n = max
		}
		if _, e := productRerankBudget(firstNonEmpty(values["retrieval.product.rerank.model"], "qwen3-vl-rerank"), requirements.Query, make([]RerankDocument, n)); e != nil {
			long := r.resolveLongProductRequirements(ctx, run, sources, requirementsQuery, args.RerankModelEnabled)
			if long.Status != "resolved" && resolved.Budget != nil {
				long.Budget, long.PriceStatus, long.TargetCents = resolved.Budget, resolved.PriceStatus, resolved.TargetCents
			}
			resolved = long
			if state := preferenceState(ctx); state != nil {
				state.mu.Lock()
				if state.requirements == nil {
					state.requirements = map[string]productRequirementResolution{}
				}
				state.requirements[productRequirementCacheKey(sources, requirementsQuery)] = resolved
				state.mu.Unlock()
			}
			structured.Constraints, removedConstraints = resolved.groundConstraints(sources.Current.Content, structured.Constraints)
			requirements = newProductRerankInput(run, sources, args.Query, structured).withResolvedRequirements(resolved, removedConstraints, structured).withPurchaseExceptions(products, overrides)
			priced, dropped.price = filterProductsByPrice(eligible, resolved.Budget)
		}
	}
	// Scope the disclosure with the final budget while keeping the original
	// exclusion IDs and counts for candidate filtering and diagnostics.
	if len(dropped.excluded) > 0 {
		inScope, _ := categoryScope.filter(products)
		if request.userScope == "" && categoryScope.Status == "known_catalog_category_checked" {
			// Use catalog ancestry for the notice: e.g. 手机配件 merely contains 手机.
			scope := recommendationCategoryScope(categories, categoryScope.Object)
			inScope, _ = scope.filter(inScope)
		}
		inScope, _ = filterProductsByPrice(inScope, resolved.Budget)
		ids := make(map[string]bool, len(inScope))
		for _, product := range inScope {
			ids[product.ProductID] = true
		}
		dropped.excluded = slices.DeleteFunc(dropped.excluded, func(product excludedProduct) bool {
			return !ids[product.ID]
		})
	}
	return productSearchDemand{resolved: resolved, structured: structured, input: requirements, eligible: priced, dropped: dropped}
}
