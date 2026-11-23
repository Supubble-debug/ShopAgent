package agent

import (
	"context"
	"slices"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

func (r *Runtime) recallProductSearchCandidates(ctx context.Context, s *productSearchState, execCtx toolExecutionContext) *toolObservation {
	s.categories = r.productCategoryTree(ctx)
	s.sources, s.exclusions, s.negative = r.productNegative(ctx, s.run, s.categories)
	s.inquiryTargets = productInquiryTargets(s.sources.Current.Content)
	query, selection, selectionErr := s.selectQuery(continuationFromContext(ctx), execCtx)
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
		failure := productQueryFailure("recommendation", "query_error")
		return &failure
	}
	if queryErr != nil {
		s.searchStatus = "degraded"
	}
	if selection.UserScope != "" {
		s.categoryScope = recommendationCategoryScope(s.categories, selection.QueryCategory).productCategoryScope
	} else {
		s.categoryScope = productCategoryScopeForQuery(s.categories, query)
	}
	s.currentPrice = productBudgetFromText(s.sources.Current.Content, s.sources.Current.MessageID)
	if len(s.inquiryTargets) > 0 {
		stockProducts, report, err := r.applyProductSearchInventory(ctx, s.inquiryTargets, s.currentPrice, products)
		if err != nil {
			failure := productQueryFailure("existence", "query_error")
			return &failure
		}
		products = stockProducts
		s.inventory = &report
	}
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
	var products []domain.ProductCard
	var queryErr error
	if reader, ok := r.store.(interface {
		SearchProductsChecked(context.Context, string, int) ([]domain.ProductCard, error)
	}); ok {
		products, queryErr = reader.SearchProductsChecked(ctx, query, initialVectorLimit)
	} else {
		products = r.store.SearchProductsLimit(ctx, query, initialVectorLimit)
	}
	return products, queryErr
}

// applyProductSearchInventory reconciles recalled candidates with current stock.
func (r *Runtime) applyProductSearchInventory(ctx context.Context, targets []string, currentPrice *productPriceConstraint, products []domain.ProductCard) ([]domain.ProductCard, domain.ProductPresenceReport, error) {
	report, err := r.productSearchInventory(ctx, targets, currentPrice, productCardIDs(products))
	if err != nil {
		return products, report, err
	}
	if report.ExecutionStatus == "ok" {
		available := append([]string(nil), report.AvailableRecallIDs...)
		for _, target := range report.Targets {
			for _, item := range target.Items {
				if item.Availability == "in_stock" {
					available = append(available, item.ProductID)
				}
			}
		}
		products = slices.DeleteFunc(slices.Clone(products), func(p domain.ProductCard) bool {
			eligible, _ := filterProductsByPrice([]domain.ProductCard{p}, currentPrice)
			return len(eligible) > 0 && !containsString(available, p.ProductID)
		})
		// The current inquiry already names the object. Old shopping
		// budgets and task ambiguity cannot prevent an inventory check.
	}
	return products, report, nil
}
