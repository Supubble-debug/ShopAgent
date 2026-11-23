package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

const productEvidenceRules = `商品事实与来源规则（服务端契约）：
negative 只允许来自当前有效的原始 user 排除或避开偏好，必须能定位 source_message_id/source_run_id。工具示例、assistant 回答和生成摘要不能证明用户偏好。“也没有X”“X没有吗”“X和Y都没有吗”是存在性质疑，不能当作“不要X”。无法确定的表达结合原文理解，只有明确识别的条件才用于过滤。
存在性查证与推荐筛选相互独立：用户即使不买某品牌仍可查询该品牌是否在售；使用当前 presence 证据逐一回答每个对象，区分存在有货、存在缺货、下架、范围内未匹配和查询故障。有限推荐召回/筛选为空不证明全库不存在，也不能证明平台不经营某品牌。历史库存价格必须重新查询；assistant 历史只是未经核验的说法，当前质疑/修正优先。不得将未查询的对象用其他对象的结果代答。`

func productQueryFailure(purpose, kind string) toolObservation {
	return toolObservation{Tool: toolSearchProducts, OK: false, Message: "商品查询失败，当前无法确认；不能把故障解释为没有商品", Result: map[string]any{"purpose": purpose, "execution_status": "error", "result_kind": kind, "evidence_scope": "unavailable", "platform_absence_proven": false}}
}

// Only a complete, recognizable request may choose the catalog inquiry scope.
// Both the precheck and normal tool calls use the same recommendation pipeline.
func (r *Runtime) currentProductInquiry(ctx context.Context, run domain.AgentRun, plan runPlan, query string) (toolObservation, bool) {
	if plan.Route != "guide" || isToolIntent(plan.Intent) || !r.toolAllowedForPlan(ctx, plan, toolSearchProducts) || explicitDocumentTitle(query) != "" {
		return toolObservation{}, false
	}
	sources, err := r.productUserSources(ctx, run)
	if err != nil {
		return toolObservation{}, false
	}
	targets := productInquiryTargets(sources.Current.Content)
	if len(targets) == 0 {
		return toolObservation{}, false
	}
	raw, _ := json.Marshal(map[string]any{"query": strings.Join(targets, " "), "limit": 5})
	start := time.Now()
	observation := r.toolSearchProducts(ctx, run, raw)
	observation.DurationMS = time.Since(start).Milliseconds()
	return observation, true
}

func (r *Runtime) productSearchInventory(ctx context.Context, targets []string, budget *productPriceConstraint, recalled []string) (domain.ProductPresenceReport, error) {
	if reader, ok := r.store.(interface {
		ProductSearchInventory(context.Context, []string, *int64, *int64, []string) (domain.ProductPresenceReport, error)
	}); ok {
		if budget != nil {
			return reader.ProductSearchInventory(ctx, targets, budget.MinCents, budget.MaxCents, recalled)
		}
		return reader.ProductSearchInventory(ctx, targets, nil, nil, recalled)
	}
	if reader, ok := r.store.(interface {
		LookupProductPresence(context.Context, []string) (domain.ProductPresenceReport, error)
	}); ok {
		return reader.LookupProductPresence(ctx, targets)
	}
	return domain.ProductPresenceReport{ExecutionStatus: "unavailable", EvidenceScope: "recommendation_recall_only"}, nil
}

// Evidence is never added to ProductIDs: those IDs drive ordinary recommendation
// cards, recommendation history and authorization for an ensuing tool action.
func attachProductInventory(obs *toolObservation, report domain.ProductPresenceReport, exclusions []userExclusion, budget *productPriceConstraint) {
	obs.Result["purpose"] = "existence"
	obs.Result["presence"] = report
	obs.Result["recommendation_exclusions_applied"] = len(exclusions) != 0
	obs.Result["negative_applied"] = false // the stock read itself ignores purchase preferences
	obs.Result["platform_absence_proven"] = false
	evidence := []productInventoryEvidence{}
	for _, target := range report.Targets {
		for _, item := range target.Items {
			card := domain.ProductCard{ProductID: item.ProductID, Name: item.Name, Brand: item.Brand, Price: item.Price}
			if eligible, _ := filterProductsByPrice([]domain.ProductCard{card}, budget); len(eligible) == 0 {
				continue
			}
			row := productInventoryEvidence{Target: target.Target, Item: item}
			for _, rule := range exclusions {
				if productMatchesExclusion(card, rule) {
					row.Exclusions = append(row.Exclusions, rule)
				}
			}
			evidence = append(evidence, row)
		}
	}
	obs.Result["inventory_evidence"] = evidence
}

type productInventoryEvidence struct {
	Target     string                     `json:"target"`
	Item       domain.ProductPresenceItem `json:"item"`
	Exclusions []userExclusion            `json:"exclusions,omitempty"`
}

func inquiryAnswer(obs toolObservation) (string, []string) {
	if !obs.OK || obs.Result["clarification_required"] == true {
		return obs.Message, nil
	}
	items, _ := obs.Result["items"].([]map[string]any)
	evidence, _ := obs.Result["inventory_evidence"].([]productInventoryEvidence)
	var answer strings.Builder
	if len(items) > 0 {
		answer.WriteString("本次找到以下可推荐商品：\n")
		for _, item := range items {
			fmt.Fprintf(&answer, "- %s，¥%s\n", item["name"], item["price"])
		}
	} else {
		answer.WriteString("本次检索没有可推荐的候选。\n")
	}
	if rules, ok := obs.Result["negative_sources"].([]userExclusion); ok && len(rules) > 0 {
		answer.WriteString("购买推荐沿用的排除条件：")
		quotes := []string{}
		for _, rule := range rules {
			quotes = appendUnique(quotes, "“"+redactTraceText(rule.Quote)+"”")
		}
		answer.WriteString(strings.Join(quotes, "、") + "。\n")
	}
	report, _ := obs.Result["presence"].(domain.ProductPresenceReport)
	displayIDs := []string{}
	for _, target := range report.Targets {
		found := false
		for _, row := range evidence {
			if row.Target != target.Target || containsString(obs.ProductIDs, row.Item.ProductID) {
				found = found || row.Target == target.Target
				continue
			}
			found = true
			item := row.Item
			// Generic category inquiries list the normal recommendations.
			// Individual stock/exclusion evidence is for a named target.
			if obs.Result["inquiry_category_only"] == true {
				continue
			}
			status := map[string]string{"in_stock": "有货", "out_of_stock": "缺货", "inactive": "当前未在售"}[item.Availability]
			if status == "" {
				status = "库存状态待确认"
			}
			fmt.Fprintf(&answer, "- %s，¥%s，%s（查询结果，未列入推荐", item.Name, item.Price, status)
			for _, rule := range row.Exclusions {
				fmt.Fprintf(&answer, "，按“%s”排除", redactTraceText(rule.Quote))
			}
			answer.WriteString("）。\n")
			displayIDs = appendUnique(displayIDs, item.ProductID)
		}
		if !found {
			fmt.Fprintf(&answer, "本次在核对范围内未找到与“%s”及当前价格范围匹配的商品。\n", redactTraceText(target.Target))
		}
	}
	return strings.TrimSpace(answer.String()), displayIDs
}
