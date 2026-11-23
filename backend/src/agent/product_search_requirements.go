package agent

import (
	"context"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

type productSearchDemand struct {
	resolved   productRequirementResolution
	structured productSearchStructuredArguments
	input      productRerankInput
}

// resolveProductSearchDemand resolves and grounds requirements. Candidate
// counts are only probes for choosing the appropriate requirement model path.
func (r *Runtime) resolveProductSearchDemand(ctx context.Context, s *productSearchState) productSearchDemand {
	run, args, sources := s.run, s.args, s.sources
	// A recall refinement is not a new object in the user's source text.
	requirementsQuery := firstNonEmpty(s.selection.UserScope, args.Query)
	var resolved productRequirementResolution
	switch {
	case len(s.inquiryTargets) > 0:
		resolved = productRequirementResolution{Status: "current_only", Budget: s.currentPrice, PriceStatus: productPriceStatus(sources.Current.Content, s.currentPrice)}
		if resolved.PriceStatus == "unverified" || multipleProductBudgets(sources.Current.Content) {
			resolved.Budget = nil
			resolved.PriceStatus = "unverified"
		}
	case currentProductPriceMiss(sources.Current.Content, requirementsQuery, s.eligible, s.currentPrice):
		resolved = productRequirementResolution{Status: "current_price_no_match_history_not_evaluated", Budget: s.currentPrice, PriceStatus: "strict"}
	default:
		requirementSources := sources
		if recipient, separate, replaceTask, _ := purchaseTaskOpening(sources.Current.Content); recipient != "" || separate || replaceTask {
			requirementSources = productPreferenceTaskSources(sources, s.categories)
		}
		resolved = r.resolveProductRequirements(ctx, run, requirementSources, requirementsQuery, args.RerankModelEnabled, s.work)
		if current, confirmed := preferExplicitCurrentRequirements(requirementSources, s.categories, requirementsQuery, s.exclusions, resolved); confirmed {
			resolved = current
			r.trace(ctx, run, "product.requirements", "current_selection_applied", "", "ok", 0, "", map[string]any{
				"reason": "explicit_current_object_and_exclusion", "task_anchor_message_id": resolved.Anchor, "price_status": resolved.PriceStatus,
			})
		}
	}

	structured := normalizeProductSearchArguments(args.Constraints, s.negative)
	removedConstraints := []string{}
	if sources.Current.MessageID != "" {
		structured.Constraints, removedConstraints = resolved.groundConstraints(sources.Current.Content, structured.Constraints)
	}
	requirements := newProductRerankInput(run, sources, args.Query, structured).withResolvedRequirements(resolved, removedConstraints, structured).withPurchaseExceptions(s.candidates, s.overrides)
	if s.needsLongBudgetRetry(resolved, requirements) {
		long := r.resolveLongProductRequirements(ctx, run, sources, requirementsQuery, args.RerankModelEnabled, s.work)
		if long.Status != "resolved" && resolved.Budget != nil {
			long.Budget, long.PriceStatus, long.TargetCents = resolved.Budget, resolved.PriceStatus, resolved.TargetCents
		}
		resolved = long
		if state := preferenceState(ctx, run); state != nil {
			state.rememberRequirements(sources, requirementsQuery, resolved)
		}
		structured.Constraints, removedConstraints = resolved.groundConstraints(sources.Current.Content, structured.Constraints)
		requirements = newProductRerankInput(run, sources, args.Query, structured).withResolvedRequirements(resolved, removedConstraints, structured).withPurchaseExceptions(s.candidates, s.overrides)
	}
	return productSearchDemand{resolved: resolved, structured: structured, input: requirements}
}

// A self-contained current task can reject this recall on price before any
// evaluation of historical requirements. This probe changes no filter state.
func currentProductPriceMiss(text, query string, products []domain.ProductCard, budget *productPriceConstraint) bool {
	if len(products) == 0 || budget == nil || currentProductRecommendationObject(text, query) == "" ||
		!currentProductGenericPriceClauses(text) || multipleProductBudgets(text) {
		return false
	}
	for _, product := range products {
		if productMatchesPrice(product, budget) {
			return false
		}
	}
	return true
}

// Even a moderately sized query can exceed the request limit when repeated
// for each eligible candidate. Probe with empty documents so this retry
// extracts user evidence only when trimming product fields cannot help.
func (s *productSearchState) needsLongBudgetRetry(resolved productRequirementResolution, requirements productRerankInput) bool {
	values := s.work.values
	modelOn := boolFromMap(values, "retrieval.product.rerank.model_enabled", true)
	if s.args.RerankModelEnabled != nil {
		modelOn = *s.args.RerankModelEnabled
	}
	if resolved.LongInput || requirements.OriginalUserMessage == "" || !modelOn ||
		!boolFromMap(values, "retrieval.product.rerank.enabled", true) || !boolFromMap(values, "retrieval.product.rerank.extraction.enabled", true) {
		return false
	}
	count := 0
	for _, product := range s.eligible {
		if productMatchesPrice(product, resolved.Budget) {
			count++
		}
	}
	if count == 0 {
		return false
	}
	if max := intFromMap(values, "retrieval.product.rerank.max_candidates", count); max > 0 {
		count = min(count, max)
	}
	_, err := productRerankBudget(firstNonEmpty(values["retrieval.product.rerank.model"], "qwen3-vl-rerank"), requirements.Query, make([]RerankDocument, count))
	return err != nil
}
