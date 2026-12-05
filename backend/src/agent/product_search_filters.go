package agent

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

// These lists preserve the reason and order of removal at each filter boundary.
type productSearchDropped struct {
	negative []string
	excluded []excludedProduct
	category []string
	price    []string
}

type excludedProduct struct {
	ID, Name, Price string
	Reasons         []string
}

type productNegativeFilter struct {
	negative   productSearchArguments
	brands     map[string]string
	categories map[string]string
}

func (r *Runtime) productNegativeFilter(ctx context.Context, negative productSearchArguments, categories []domain.Category) productNegativeFilter {
	var labels []string
	if reader := r.storeDependencies().brandLabels; reader != nil && len(negative.Brands) > 0 {
		labels, _ = reader.ProductBrandLabels(ctx, negative.Brands)
	}
	return newProductNegativeFilter(negative, labels, categories)
}

func newProductNegativeFilter(negative productSearchArguments, labels []string, categories []domain.Category) productNegativeFilter {
	filter := productNegativeFilter{negative: negative, brands: map[string]string{}, categories: map[string]string{}}
	for _, brand := range negative.Brands {
		key := canonPreference(brand)
		filter.brands[key] = brand
		for _, label := range labels {
			parts := brandComponents(label)
			if canonPreference(label) == key || containsString(parts, key) {
				filter.brands[canonPreference(label)] = brand
				for _, part := range parts {
					filter.brands[part] = brand
				}
			}
		}
	}
	for _, category := range negative.Categories {
		filter.categories[canonPreference(category)] = category
		addExcludedCategories(filter.categories, categories, category, false)
	}
	return filter
}

func addExcludedCategories(ids map[string]string, categories []domain.Category, target string, excluded bool) {
	for _, category := range categories {
		matches := excluded || canonPreference(category.CategoryID) == canonPreference(target) || canonicalProductCategory(category.Name) == canonicalProductCategory(target)
		if matches {
			ids[canonPreference(category.CategoryID)] = target
		}
		addExcludedCategories(ids, category.Children, target, matches)
	}
}

func canonPreference(s string) string {
	return strings.ToLower(strings.Join(strings.Fields(strings.Trim(s, " \"'“”‘’")), " "))
}

func brandComponents(label string) []string {
	return strings.FieldsFunc(canonPreference(label), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) })
}

// Catalog tokens match literally. Latin words such as Air need boundaries.
func containsCatalogTerm(text, term string) bool {
	text, term = strings.ToLower(text), strings.ToLower(strings.TrimSpace(term))
	if term == "" {
		return false
	}
	word := func(r rune) bool { return r < utf8.RuneSelf && (unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_') }
	first, _ := utf8.DecodeRuneInString(term)
	last, _ := utf8.DecodeLastRuneInString(term)
	for offset := 0; offset <= len(text)-len(term); {
		index := strings.Index(text[offset:], term)
		if index < 0 {
			return false
		}
		index += offset
		before, _ := utf8.DecodeLastRuneInString(text[:index])
		after, _ := utf8.DecodeRuneInString(text[index+len(term):])
		if (!word(first) || !word(before)) && (!word(last) || !word(after)) {
			return true
		}
		offset = index + len(term)
	}
	return false
}

func (f productNegativeFilter) reasons(p domain.ProductCard) []string {
	var reasons []string
	for _, brand := range append([]string{canonPreference(p.Brand)}, brandComponents(p.Brand)...) {
		if excluded := f.brands[brand]; excluded != "" {
			reasons = appendUnique(reasons, "品牌“"+redactTraceText(excluded)+"”")
		}
	}
	for _, term := range f.negative.Terms {
		if containsCatalogTerm(p.Name, term) || strings.EqualFold(p.ProductID, term) {
			reasons = appendUnique(reasons, "商品词“"+redactTraceText(term)+"”")
		}
	}
	if excluded := f.categories[canonPreference(p.CategoryID)]; excluded != "" {
		reasons = appendUnique(reasons, "类目“"+redactTraceText(excluded)+"”")
	}
	if len(f.negative.Features) > 0 {
		features := strings.Join([]string{p.Name, strings.Join(p.Tags, " "), strings.Join(p.SellingPoints, " ")}, " ")
		for _, feature := range f.negative.Features {
			if containsCatalogTerm(features, feature) {
				reasons = appendUnique(reasons, "特征“"+redactTraceText(feature)+"”")
			}
		}
	}
	return reasons
}

func (f productNegativeFilter) apply(products []domain.ProductCard) ([]domain.ProductCard, []string, []excludedProduct) {
	if emptyProductSearchArguments(f.negative) {
		return products, nil, nil
	}
	kept := make([]domain.ProductCard, 0, len(products))
	var dropped []string
	var excluded []excludedProduct
	for _, p := range products {
		reasons := f.reasons(p)
		if len(reasons) == 0 {
			kept = append(kept, p)
			continue
		}
		dropped = append(dropped, p.ProductID)
		excluded = append(excluded, excludedProduct{ID: p.ProductID, Name: p.Name, Price: p.Price, Reasons: reasons})
	}
	return kept, dropped, excluded
}

// Apply the final price after purchase and category filtering. Each empty
// result keeps the diagnostics from the filter that exhausted the candidates.
func (s *productSearchState) filterProductSearchCandidates() *toolObservation {
	dropped := &s.dropped
	s.eligible, dropped.negative, dropped.excluded = s.negativeFilter.apply(s.candidates)
	s.eligible, dropped.category = s.categoryScope.filter(s.eligible)
	s.scopeExcludedProducts()
	diagnostics := s.diagnostics
	diagnostics["negative_applied"] = len(dropped.negative) > 0
	screenedCount := len(s.candidates)
	diagnostics["excluded_count"] = len(dropped.negative)
	diagnostics["excluded_product_ids"] = dropped.negative
	if len(dropped.negative) == screenedCount && len(s.candidateIDs) > 0 {
		diagnostics["items"] = []map[string]any{}
		diagnostics["constraints"] = s.structured.Constraints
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
	minPrice, maxPrice := s.args.MinPriceCents, s.args.MaxPriceCents
	s.eligible, dropped.price = filterProductsByPrice(s.eligible, minPrice, maxPrice)
	if minPrice != nil || maxPrice != nil {
		price := map[string]int64{}
		if minPrice != nil {
			price["min_cents"] = *minPrice
		}
		if maxPrice != nil {
			price["max_cents"] = *maxPrice
		}
		diagnostics["hard_constraints"] = map[string]any{"price": price, "status": "applied_to_recall", "filtered_product_ids": dropped.price, "filtered_count": len(dropped.price), "price_basis": "current_catalog_unit_price", "scope": "bounded_recall_not_platform_absence"}
	}
	if len(s.eligible) == 0 && len(dropped.price) > 0 {
		message := "本次召回中没有可确认" + productPriceDescription(minPrice, maxPrice) + "的商品；不能放宽预算或推荐超预算商品，也不证明全库无货。"
		diagnostics["items"] = []map[string]any{}
		diagnostics["constraints"] = s.structured.Constraints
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
	inScope, _ = filterProductsByPrice(inScope, s.args.MinPriceCents, s.args.MaxPriceCents)
	ids := make(map[string]bool, len(inScope))
	for _, product := range inScope {
		ids[product.ProductID] = true
	}
	s.dropped.excluded = slices.DeleteFunc(s.dropped.excluded, func(product excludedProduct) bool {
		return !ids[product.ID]
	})
}

func filterProductsByPrice(products []domain.ProductCard, minPrice, maxPrice *int64) ([]domain.ProductCard, []string) {
	if minPrice == nil && maxPrice == nil {
		return products, nil
	}
	allowed := make([]domain.ProductCard, 0, len(products))
	var dropped []string
	for _, product := range products {
		price, err := productMoneyCents(product.Price)
		if err != nil || (minPrice != nil && price < *minPrice) || (maxPrice != nil && price > *maxPrice) {
			dropped = append(dropped, product.ProductID)
			continue
		}
		allowed = append(allowed, product)
	}
	return allowed, dropped
}

// Shift the decimal point in the original digits to preserve exact cents,
// including JSON exponent notation, without passing through a float.
func productMoneyCents(text string) (int64, error) {
	invalid := errors.New("invalid_price")
	mantissa, exponent, hasExponent := strings.Cut(strings.ToLower(strings.TrimSpace(text)), "e")
	mantissa, negative := strings.CutPrefix(mantissa, "-")
	whole, fraction, hasFraction := strings.Cut(mantissa, ".")
	digits := whole + fraction
	if whole == "" || (hasFraction && fraction == "") || strings.IndexFunc(digits, func(r rune) bool { return r < '0' || r > '9' }) >= 0 {
		return 0, invalid
	}
	digits = strings.TrimLeft(digits, "0")
	var power int64
	if hasExponent {
		var err error
		power, err = strconv.ParseInt(exponent, 10, 32)
		if err != nil {
			return 0, invalid
		}
	}
	if digits == "" {
		return 0, nil
	}
	if negative {
		return 0, invalid
	}
	scale := power + 2 - int64(len(fraction))
	if scale < 0 {
		trimmed := strings.TrimRight(digits, "0")
		if -scale > int64(len(digits)-len(trimmed)) {
			return 0, invalid
		}
		digits = digits[:int64(len(digits))+scale]
	} else {
		if int64(len(digits))+scale > 19 {
			return 0, invalid
		}
		digits += strings.Repeat("0", int(scale))
	}
	return strconv.ParseInt(digits, 10, 64)
}

func productPriceDescription(minPrice, maxPrice *int64) string {
	format := func(n int64) string { return fmt.Sprintf("%d.%02d", n/100, n%100) }
	if minPrice != nil && maxPrice != nil {
		return "当前标价在" + format(*minPrice) + "至" + format(*maxPrice) + "元之间"
	}
	if minPrice != nil {
		return "当前标价不低于" + format(*minPrice) + "元"
	}
	return "当前标价不超过" + format(*maxPrice) + "元"
}
