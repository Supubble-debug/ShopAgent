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

var simpleRecommendation = regexp.MustCompile(`^(?:(?:请|帮我|给我)\s*)?(?:推荐|找(?:一下)?)\s*(?:(?:一|几|两|[0-9]+)[款台个件双套]\s*)?(.+)$`)

// The first clause can identify a single explicit category. Leave the other
// clauses to the model's tool arguments and the independent price checks.
func recommendationUserScope(message domain.UserMessage) string {
	text := strings.TrimSpace(strings.TrimRight(strings.TrimSpace(message.Content), "。！!"))
	if containsAny(text, []string{"?", "？"}) {
		return ""
	}
	clauses := strings.FieldsFunc(text, func(r rune) bool { return strings.ContainsRune("，,。；;\n", r) })
	if len(clauses) == 0 {
		return ""
	}
	for _, clause := range clauses[1:] {
		if simpleRecommendation.MatchString(strings.TrimSpace(clause)) {
			return ""
		}
	}
	opening := strings.TrimSpace(clauses[0])
	if match := simpleRecommendation.FindStringSubmatch(opening); len(match) > 0 {
		return strings.TrimSpace(match[1])
	}
	return ""
}

func (s *productSearchState) selectQuery(execCtx toolExecutionContext) (string, recommendationQueryDecision, *toolArgumentError) {
	current, submitted := s.sources.Current, s.args.Query
	if !execCtx.ManagedRecommendation {
		return submitted, recommendationQueryDecision{}, nil
	}
	scope := recommendationUserScope(current)
	if scope == "" {
		return submitted, recommendationQueryDecision{}, nil
	}
	catalog := recommendationCategoryScope(s.categories, scope)
	if !catalog.knows(scope) {
		// A leading modifier can introduce a bare catalog category with 的.
		if i := strings.LastIndex(scope, "的"); i >= 0 {
			scope = strings.TrimSpace(scope[i+len("的"):])
			catalog = recommendationCategoryScope(s.categories, scope)
		}
	}
	if !catalog.knows(scope) {
		// A named product or a user expression outside the category grammar
		// keeps the normal product relevance checks.
		return submitted, recommendationQueryDecision{}, nil
	}
	decision := recommendationQueryDecision{UserScope: scope, SubmittedQuery: submitted}
	query := submitted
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
	return query, decision, nil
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
