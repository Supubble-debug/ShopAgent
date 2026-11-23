package agent

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

type recommendationQueryDecision struct {
	UserScope      string `json:"user_scope"`
	SubmittedQuery string `json:"submitted_query"`
	ExecutedQuery  string `json:"executed_query"`
	QueryCategory  string `json:"query_category,omitempty"`
	Reason         string `json:"reason"`
}

func managesRecommendationSearch(plan runPlan) bool {
	if plan.Route != "guide" {
		return false
	}
	switch plan.Intent {
	case "category_shop_no_brand", "category_shop_brand", "category_shop_complex":
		return true
	default:
		return false
	}
}

// Legacy recommendation keywords can contain a price. Strip it only after
// verifying that the numeric expression is monetary.
var recommendationPricePrefix = regexp.MustCompile(`^(?:预算\s*)?[¥￥]?\s*` + priceNumber + `\s*(?:元|块钱?)?\s*(?:以内|以下|之内|封顶)\s*的?\s*`)
var recommendationPriceSuffix = regexp.MustCompile(`\s*(?:预算\s*)?[¥￥]?\s*` + priceNumber + `\s*(?:元|块钱?)?\s*(?:以内|以下|之内|封顶)\s*$`)

var simpleRecommendation = regexp.MustCompile(`^(?:(?:请|帮我|给我)\s*)?(?:推荐|找(?:一下)?)\s*(.+)$`)

func simpleBudgetRecommendationTarget(text string) string {
	text = strings.TrimSpace(strings.TrimRight(text, "。！!"))
	m := simpleRecommendation.FindStringSubmatch(text)
	if len(m) == 0 || strings.ContainsAny(m[1], "，,；;\n?？") || productBudgetFromText(text, "") == nil {
		return ""
	}
	target := recommendationPricePrefix.ReplaceAllString(m[1], "")
	if target == m[1] {
		return ""
	}
	return strings.TrimSpace(target)
}

// Limit the new behavior to a single explicit category. Extra clauses can
// supply the already-supported standalone price or exclusion requirements.
func recommendationUserScope(message domain.UserMessage, runID string) string {
	text := strings.TrimSpace(strings.TrimRight(strings.TrimSpace(message.Content), "。！!"))
	if containsAny(text, []string{"?", "？"}) || requirementFollowup(text) || multipleProductBudgets(text) {
		return ""
	}
	clauses := monetaryClause.Split(text, -1)
	opening := strings.TrimSpace(clauses[0])
	scope := simpleBudgetRecommendationTarget(opening)
	priced := scope != ""
	if scope == "" {
		if m := simpleRecommendation.FindStringSubmatch(opening); len(m) != 0 {
			scope = strings.TrimSpace(m[1])
		}
		scope = firstNonEmpty(selectionObject(opening), scope)
	}
	if scope == "" {
		return ""
	}
	for _, clause := range clauses[1:] {
		part := message
		part.Content = strings.TrimSpace(clause)
		if part.Content == "" {
			continue
		}
		if !priced && currentProductGenericPriceClauses(part.Content) && productBudgetFromText(part.Content, "") != nil {
			priced = true
			continue
		}
		edits := standaloneProductPreferenceEdit(part, runID)
		if len(edits) == 0 || edits[0].Action != "exclude" && edits[0].Action != "soft_preference" {
			return ""
		}
	}
	if priced && productBudgetFromText(text, message.MessageID) == nil {
		return ""
	}
	return scope
}

func (s *productSearchState) selectQuery(task preferenceContinuation, execCtx toolExecutionContext) (string, recommendationQueryDecision, *toolArgumentError) {
	current, submitted := s.sources.Current, s.args.Query
	if !execCtx.ManagedRecommendation {
		return firstNonEmpty(simpleBudgetRecommendationTarget(current.Content), submitted), recommendationQueryDecision{}, nil
	}
	scope := firstNonEmpty(task.object, recommendationUserScope(current, s.run.RunID))
	if scope == "" {
		return submitted, recommendationQueryDecision{}, nil
	}
	catalog := recommendationCategoryScope(s.categories, scope)
	if !catalog.knows(scope) {
		// A named product or a user expression outside the category grammar
		// keeps the normal product relevance and requirement checks.
		return submitted, recommendationQueryDecision{}, nil
	}
	decision := recommendationQueryDecision{UserScope: scope, SubmittedQuery: submitted}
	query := stripRecommendationQueryPrice(submitted)
	category, problem := recommendationQueryCategory(s.categories, catalog, query)
	if problem != "" {
		decision.Reason = "category_scope_unverified"
		reason := fmt.Sprintf("检索词“%s”%s。请选择能核实属于“%s”的品类，或依据已查结果回答。", submitted, problem, scope)
		return "", decision, &toolArgumentError{Code: decision.Reason, Field: "query", Reason: reason}
	}
	if execCtx.LastRecommendationQuery != "" && canonPreference(query) == canonPreference(execCtx.LastRecommendationQuery) {
		decision.Reason = "query_already_executed"
		reason := fmt.Sprintf("提交的“%s”对应已执行的查询“%s”。请选择不同的同范围检索词，或依据已查结果回答。", submitted, query)
		return "", decision, &toolArgumentError{Code: decision.Reason, Field: "query", Reason: reason}
	}
	decision.ExecutedQuery, decision.QueryCategory = query, category
	decision.Reason = "verified_in_scope"
	if query != submitted {
		decision.Reason = "verified_in_scope_price_removed"
	}
	return query, decision, nil
}

// Remove only a complete, explicitly monetary prefix or suffix. The model's
// numbers are search text, never a source of a price constraint.
func stripRecommendationQueryPrice(query string) string {
	query = strings.TrimSpace(query)
	for _, pattern := range []*regexp.Regexp{recommendationPricePrefix, recommendationPriceSuffix} {
		span := pattern.FindStringIndex(query)
		if span == nil {
			continue
		}
		price := query[span[0]:span[1]]
		if !containsAny(price, []string{"预算", "元", "块钱", "¥", "￥"}) {
			continue
		}
		if span[0] > 0 {
			previous := rune(query[span[0]-1])
			if previous <= unicode.MaxASCII && (unicode.IsLetter(previous) || unicode.IsDigit(previous) || previous == '.') {
				continue // A number attached to a model identifier is ambiguous.
			}
		}
		query = strings.TrimSpace(strings.Trim(query[:span[0]]+query[span[1]:], " ，,；;"))
	}
	return query
}

const recommendationQueryQuantity = `(?i:[0-9]+(?:\.[0-9]+)?\s*(?:码|号|公斤|千克|克|kg|g)(?:以内|以下|之内)?)`

var recommendationQuantityPrefix = regexp.MustCompile(`^` + recommendationQueryQuantity)
var recommendationQuantitySuffix = regexp.MustCompile(recommendationQueryQuantity + `$`)

func recommendationQueryCategory(categories []domain.Category, scope recommendationCatalogScope, query string) (category, problem string) {
	terms := strings.FieldsFunc(query, func(r rune) bool { return unicode.IsSpace(r) || strings.ContainsRune("，,、；;", r) })
	if scope.knows(query) {
		terms = []string{query}
	}
	for _, term := range terms {
		if !scope.knows(term) {
			// Identify attached size or weight for category validation only.
			// The original qualifier is still passed to recall unchanged.
			term = recommendationQuantitySuffix.ReplaceAllString(recommendationQuantityPrefix.ReplaceAllString(term, ""), "")
		}
		if !scope.knows(term) {
			continue
		}
		if !scope.includes(term) {
			return "", fmt.Sprintf("中的目录品类“%s”超出用户选购范围“%s”", term, scope.Object)
		}
		if category == "" || recommendationCategoryScope(categories, category).includes(term) {
			category = term
		} else if !recommendationCategoryScope(categories, term).includes(category) {
			return "", fmt.Sprintf("包含多个并列品类，无法确认本次检索对象是否符合“%s”范围", scope.Object)
		}
	}
	if category == "" {
		return "", fmt.Sprintf("没有可核实属于用户选购范围“%s”的目录品类", scope.Object)
	}
	return category, ""
}

func attachRecommendationSearch(observation *toolObservation, decision recommendationQueryDecision, scope productCategoryScope, status string) {
	if observation.Result == nil {
		observation.Result = map[string]any{}
	}
	covered := []string{}
	unknown := 0
	for _, product := range observation.recommendations {
		if name := scope.categoryNames[product.CategoryID]; name != "" {
			covered = appendUnique(covered, name)
		} else {
			unknown++
		}
	}
	observation.Result["recommendation_search"] = decision
	observation.Result["execution_status"] = status
	observation.Result["returned_catalog_categories"] = covered
	observation.Result["returned_unknown_category_count"] = unknown
	observation.Result["platform_absence_proven"] = false
}
