package agent

import (
	"regexp"
	"strings"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

var explicitProductRequirement = regexp.MustCompile(`必须|务必|一定要|硬性要求|硬要求|只能`)
var onlyMandatoryPrice = regexp.MustCompile(`^(?:(?:预算|价格|价位|单价)\s*)?(?:必须|务必|一定要)(?:(?:预算|价格|价位|单价|控制在|保持在|在|为|是|不超过|不能超过|不得超过|不高于|不低于|至少|最多)\s*)*[¥￥]?` + priceNumber + `(?:元|块|人民币)?(?:以内|以下|之内|以上|封顶)?$`)

func productPriceOrContinuationClause(text string) bool {
	// An unrestricted brand clause is not a product exclusion. This only
	// avoids unrelated extraction; it never revokes historical exclusions.
	return containsString([]string{"预算不限", "不限预算", "不限制预算", "没有预算上限", "取消预算", "撤销预算", "取消价格限制", "价格不限", "不设上限", "不封顶", "其他要求不变", "其它要求不变", "预算不变", "品牌不限", "不限品牌"}, strings.TrimSpace(text))
}

// This recognizes explicit mandatory wording only to disclose missing
// verification. It does not infer attributes, prove satisfaction, or filter
// products by weight/material/color. Keep original clauses, including exceptions.
func unverifiedProductRequirements(sources domain.ProductUserSources, resolved productRequirementResolution) []productRequirementFact {
	texts := []productRequirementFact{{MessageID: sources.Current.MessageID, Quote: sources.Current.Content}}
	if resolved.LongInput {
		texts = append([]productRequirementFact(nil), resolved.Facts...)
	}
	if resolved.Status == "resolved" && !resolved.LongInput {
		for _, f := range resolved.Facts {
			if f.MessageID != sources.Current.MessageID {
				// Keep explicit modality if a selector quotes only an attribute
				// value from a still-active requirement in the original source.
				if f.Field == "material" || f.Field == "color" || f.Field == "preference" || f.Field == "other" {
					for _, h := range sources.History {
						if h.MessageID != f.MessageID {
							continue
						}
						for _, clause := range strings.FieldsFunc(h.UserQuery, func(r rune) bool { return strings.ContainsRune("，,。；;\n", r) }) {
							if strings.Contains(clause, f.Quote) && explicitProductRequirement.MatchString(clause) {
								f.Quote = clause
								break
							}
						}
					}
				}
				texts = append(texts, f)
			}
		}
	}
	out := []productRequirementFact{}
	seen := map[string]bool{}
	for _, source := range texts {
		for _, raw := range strings.FieldsFunc(source.Quote, func(r rune) bool { return strings.ContainsRune("，,。；;\n", r) }) {
			clause := strings.TrimSpace(raw)
			if !explicitProductRequirement.MatchString(clause) || onlyMandatoryPrice.MatchString(clause) || preferenceModality(clause) == "question" || preferenceModality(clause) == "reported" || containsAny(clause, []string{"不必", "不必须", "不一定要", "不再要求", "取消", "无需"}) {
				continue
			}
			key := source.MessageID + "\n" + clause
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, productRequirementFact{MessageID: source.MessageID, Field: "mandatory_not_verified", Quote: clause})
		}
	}
	return out
}

func productConstraintExecution(sources domain.ProductUserSources, resolved productRequirementResolution, structured productSearchStructuredArguments, exclusions []userExclusion) map[string]any {
	unverified := unverifiedProductRequirements(sources, resolved)
	for i := range unverified {
		unverified[i].Quote = redactTraceText(unverified[i].Quote)
	}
	return map[string]any{
		"positive_hard_filter_capabilities": []string{"price"},
		"price_status":                      resolved.PriceStatus,
		"price_filter_status":               "not_applied",
		"price_basis":                       "current_catalog_unit_price",
		"semantic_constraints":              structured.Constraints,
		"semantic_requirements_status":      "ranking_only_not_satisfaction_verification",
		"unverified_mandatory_requirements": unverified,
		"exclusion_status":                  "source_validated_execution_reported_separately",
		"exclusion_rules":                   len(exclusions),
		"exclusion_verification_scope":      "intent_and_catalog_identity_or_literal_text_not_physical_properties",
		"all_requirements_verified":         false,
	}
}

func productUnverifiedNotice(facts []productRequirementFact) string {
	if len(facts) == 0 {
		return ""
	}
	quotes := []string{}
	for _, f := range facts {
		quotes = appendUnique(quotes, redactTraceText(f.Quote))
	}
	return "明确要求“" + strings.Join(quotes, "；") + "”尚未核验；当前没有对应属性的可靠核验能力，商品资料缺失或营销描述不能算通过，以下仅为待核实候选，不能确认全部符合。"
}
