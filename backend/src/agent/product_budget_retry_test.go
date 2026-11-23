package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

type categoryReadToolSpy struct{ *readToolSpy }

func (*categoryReadToolSpy) ProductCategoryTreeForRelevance(context.Context) []domain.Category {
	return []domain.Category{
		{CategoryID: "fashion", Name: "服饰鞋包", Children: []domain.Category{{CategoryID: "shoes", Name: "男鞋"}, {CategoryID: "pants", Name: "运动长裤"}}},
		{CategoryID: "sport", Name: "服饰运动", Children: []domain.Category{{CategoryID: "running", Name: "跑步鞋"}, {CategoryID: "hat", Name: "帽子"}}},
		{CategoryID: "digital", Name: "数码", Children: []domain.Category{{CategoryID: "laptop", Name: "笔记本电脑"}, {CategoryID: "tablet", Name: "平板电脑"}}},
	}
}

func TestBudgetRetryActualRerankRequests(t *testing.T) {
	for _, tc := range []struct{ name, text string }{
		{"full", "推荐一双运动鞋，预算500元以内，夏天通勤穿，每天步行约一万步，希望轻便透气，外观简洁，品牌不限"},
		{"full_without_identity", "推荐一双运动鞋，预算500元以内，夏天通勤穿，每天步行约一万步，希望轻便透气，外观简洁，品牌不限"},
		{"unitless", "推荐500以内，夏天通勤，一万步，简洁，品牌不限的鞋子"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, s, run, requests := rerankInputFixture(t)
			r.replaceStoreForTest(&categoryReadToolSpy{s})
			s.products = []domain.ProductCard{
				{ProductID: "within", CategoryID: "running", Name: "跑步鞋", Price: "399.00"},
				{ProductID: "over", CategoryID: "shoes", Name: "运动鞋", Price: "899.00"},
				{ProductID: "unknown-price", CategoryID: "shoes", Name: "运动鞋", Price: "unknown"},
				{ProductID: "hat", CategoryID: "hat", Name: "轻便透气运动帽", Price: "199.00"},
				{ProductID: "pants", CategoryID: "pants", Name: "轻便透气运动长裤", Price: "149.00"},
			}
			ctx := withProductUserSources(t.Context(), run, domain.UserMessage{MessageID: run.MessageID, Content: tc.text}, []domain.ConversationRecord{{MessageID: "old", UserQuery: "推荐500以内，夏天通勤的鞋子"}, {MessageID: "phone", UserQuery: "买手机预算2000元以内"}})
			original, selectionCalls := r.llm.http.Transport, 0
			r.llm.http.Transport = writeToolRoundTripper(func(req *http.Request) (*http.Response, error) {
				if strings.HasSuffix(req.URL.Path, "/text-rerank") {
					return original.RoundTrip(req)
				}
				selectionCalls++
				facts := []productRequirementFact{{MessageID: "old", Field: "budget", Quote: "500以内"}}
				if tc.name == "full" {
					facts = append(facts, productRequirementFact{MessageID: run.MessageID, Field: "category", Quote: "运动鞋"}, productRequirementFact{MessageID: run.MessageID, Field: "preference", Quote: "轻便透气"})
					if selectionCalls == 1 {
						facts = append(facts, productRequirementFact{MessageID: run.MessageID, Field: "budget", Quote: "预算500元以内"})
					}
				} else if tc.name == "full_without_identity" {
					facts = []productRequirementFact{{MessageID: "old", Field: "scenario", Quote: "夏天通勤"}}
				} else {
					facts = append(facts, productRequirementFact{MessageID: run.MessageID, Field: "budget", Quote: "500以内"})
				}
				b, _ := json.Marshal(map[string]any{"status": "resolved", "task_anchor_message_id": "old", "facts": facts})
				return productProjectionResponse(string(b)), nil
			})
			for _, query := range []string{"运动鞋 轻便 透气", "运动鞋"} {
				args, _ := json.Marshal(map[string]any{"query": query, "llm_filter_enabled": false})
				obs := rerankSearch(r, ctx, run, string(args))
				if !obs.OK || len(obs.ProductIDs) != 1 || obs.ProductIDs[0] != "within" || len(*requests) == 0 {
					t.Fatal(observationForModel(obs))
				}
				input := (*requests)[len(*requests)-1].Input
				if len(input.Documents) != 1 || !strings.Contains(input.Documents[0], "399.00") || !strings.Contains(input.Query, tc.text) || strings.Contains(input.Query, "2000") || s.searchQuery != query {
					t.Fatal(input, s.searchQuery)
				}
				b, _ := json.Marshal(map[string]any{"actual_http_input": input, "filter": obs.Result["hard_constraints"], "category": obs.Result["category_relevance"]})
				t.Log(string(b))
			}
			if selectionCalls != 2 || len(*requests) != 2 {
				t.Fatal(selectionCalls, len(*requests))
			}
		})
	}
}

func TestBudgetRetryMissingSelectionPreservesExceptions(t *testing.T) {
	for _, tc := range []struct {
		text, status string
		max          int64
	}{
		{"找运动鞋，预算800元以内，夏天通勤", "strict", 80000},
		{"找运动鞋，预算500元以内，超过一点我也接受", "flexible", 0},
		{"找运动鞋，取消预算，其他要求不变", "revoked", 0},
	} {
		sources := domain.ProductUserSources{Current: domain.UserMessage{MessageID: "current", Content: tc.text}, History: []domain.ConversationRecord{{MessageID: "old", UserQuery: "找运动鞋预算500以内"}}}
		resolved := productRequirementResolution{Status: "resolved", Anchor: "old", Facts: []productRequirementFact{{MessageID: "old", Field: "budget", Quote: "预算500以内"}, {MessageID: "current", Field: "category", Quote: "运动鞋"}}}
		if err := validateProductRequirements(&resolved, sources); err != nil || resolved.PriceStatus != tc.status || tc.max > 0 && (resolved.Budget == nil || *resolved.Budget.MaxCents != tc.max) || tc.max == 0 && resolved.Budget != nil {
			t.Fatal(tc, err, resolved)
		}
		for _, f := range resolved.Facts {
			if f.Field == "budget" && f.MessageID == "old" {
				t.Fatal("old budget resurrected", resolved)
			}
		}
	}
}

func TestBudgetRetryUnitlessPriceIsNotPhysicalQuantity(t *testing.T) {
	for _, tc := range []struct {
		text string
		max  int64
	}{
		{"推荐五百以内的鞋子", 50000}, {"推荐800以内，夏天通勤，每天一万步", 80000},
		{"推荐500以内，超过一点我也接受", 0}, {"重量500以内", 0}, {"必须单只250以内", 0}, {"尺寸500以内", 0}, {"500克以内", 0}, {"500g以内", 0}, {"容量500以内", 0},
	} {
		b := productBudgetFromText(tc.text, "current")
		if tc.max == 0 && b != nil || tc.max > 0 && (b == nil || b.MaxCents == nil || *b.MaxCents != tc.max) {
			t.Fatal(tc, b)
		}
	}
}

func TestBudgetRetryRepeatedRequestCanSelectOlderCopy(t *testing.T) {
	for _, text := range []string{"推荐一双运动鞋，预算500元以内，夏天通勤", "推荐500以内，夏天通勤的鞋子", "推荐运动鞋，预算800元以内"} {
		sources := domain.ProductUserSources{Current: domain.UserMessage{MessageID: "current", Content: text}, History: []domain.ConversationRecord{{MessageID: "old", UserQuery: "推荐运动鞋，预算500元以内，夏天通勤"}}}
		resolved := productRequirementResolution{Status: "resolved", Anchor: "old", Facts: []productRequirementFact{{MessageID: "old", Field: "category", Quote: "运动鞋"}, {MessageID: "old", Field: "budget", Quote: "预算500元以内"}, {MessageID: "old", Field: "scenario", Quote: "夏天通勤"}}}
		if err := validateProductRequirements(&resolved, sources); err != nil || resolved.Budget == nil || resolved.Budget.MessageID != "current" || !sameProductPriceBounds(resolved.Budget, productBudgetFromText(text, "current")) {
			t.Fatal(text, err, resolved)
		}
	}
}

func TestBudgetRetryOtherTaskPriceStillCannotOverride(t *testing.T) {
	sources := domain.ProductUserSources{Current: domain.UserMessage{MessageID: "current", Content: "运动鞋继续按之前的要求找；另外手机预算2000元以内。"}, History: []domain.ConversationRecord{{MessageID: "old", UserQuery: "运动鞋预算500元以内"}}}
	resolved := productRequirementResolution{Status: "resolved", Anchor: "old", Facts: []productRequirementFact{{MessageID: "old", Field: "category", Quote: "运动鞋"}, {MessageID: "old", Field: "budget", Quote: "预算500元以内"}}}
	if err := validateProductRequirements(&resolved, sources); err != nil || resolved.Budget == nil || *resolved.Budget.MaxCents != 50000 || resolved.Budget.MessageID != "old" {
		t.Fatal(err, resolved)
	}
	sources.Current.Content = "运动鞋继续按之前找，手机预算2000元以内。"
	resolved = productRequirementResolution{Status: "resolved", Anchor: "old", Facts: []productRequirementFact{{MessageID: "old", Field: "category", Quote: "运动鞋"}, {MessageID: "old", Field: "budget", Quote: "预算500元以内"}}}
	if err := validateProductRequirements(&resolved, sources); err == nil || resolved.Budget != nil {
		t.Fatal("an unselected named object's price must not become this task's cap", err, resolved)
	}
}

func TestBudgetRetryTwoNoMatchesConvergeAndGenerateAnswer(t *testing.T) {
	r, s, run, requests := rerankInputFixture(t)
	s.products = []domain.ProductCard{{ProductID: "over", Name: "运动鞋", Price: "899.00"}}
	steps := 0
	r.llm.http.Transport = writeToolRoundTripper(func(req *http.Request) (*http.Response, error) {
		steps++
		if steps == 3 {
			return readModelResponse("<final>本次没找到500元以内的运动鞋。</final>"), nil
		}
		if steps > 3 || strings.HasSuffix(req.URL.Path, "/text-rerank") {
			t.Fatal("unnecessary model call", steps, req.URL.Path)
		}
		query := "运动鞋 透气"
		if steps == 2 {
			query = "运动鞋"
		}
		b, _ := json.Marshal(map[string]any{"type": "tool_call", "tool": "search_products", "arguments": map[string]any{"query": query, "llm_filter_enabled": false}})
		return readModelResponse(string(b)), nil
	})
	ctx := withProductUserSources(t.Context(), run, domain.UserMessage{MessageID: run.MessageID, Content: "推荐运动鞋，预算500元以内"}, []domain.ConversationRecord{{MessageID: "old", UserQuery: "推荐运动鞋，预算900元以内"}})
	var visible strings.Builder
	result, err := r.runReactAgent(ctx, run, readToolPlan(toolSearchProducts), "推荐运动鞋，预算500元以内", nil, func(e domain.SSEEvent) error {
		if e.Type == "text_delta" {
			visible.WriteString(e.Delta)
		}
		return nil
	})
	if err != nil || steps != 3 || len(*requests) != 0 || len(result.ProductIDs) != 0 || result.Generation.TerminationReason != "no_new_related_evidence_finalized" || visible.String() != "本次没找到500元以内的运动鞋。" {
		t.Fatal(err, steps, result, visible.String())
	}
}

func TestBudgetRetryCatalogScopeIsBounded(t *testing.T) {
	r, s, _, _ := rerankInputFixture(t)
	r.replaceStoreForTest(&categoryReadToolSpy{s})
	if kept, dropped := r.productRecallCategoryScope(t.Context(), "运动鞋").filter([]domain.ProductCard{{ProductID: "broad", CategoryID: "fashion"}}); len(kept) != 1 || len(dropped) != 0 {
		t.Fatal("a broad category is not proof of an incompatible object", kept, dropped)
	}
	for _, tc := range []struct{ query, allowed, dropped string }{
		{"鞋子", "shoes", "hat"}, {"休闲鞋 网面 透气", "running", "pants"}, {"笔记本电脑", "laptop", "tablet"}, {"运动长裤", "pants", "running"},
	} {
		scope := r.productRecallCategoryScope(t.Context(), tc.query)
		kept, dropped := scope.filter([]domain.ProductCard{{ProductID: "yes", CategoryID: tc.allowed}, {ProductID: "no", CategoryID: tc.dropped}, {ProductID: "unknown", CategoryID: "unknown"}})
		if len(kept) != 2 || len(dropped) != 1 || dropped[0] != "no" {
			t.Fatal(tc, scope, kept, dropped)
		}
	}
	for _, query := range []string{"手机壳", "电脑包", "轻便 透气", "运动鞋 手机", "运动鞋 笔记本电脑", "运动长裤 帽子"} {
		if scope := r.productRecallCategoryScope(t.Context(), query); scope.Status == "known_catalog_category_checked" {
			t.Fatal(query, scope)
		}
	}
}

func TestBudgetRetryUnrestrictedBrandKeepsExclusionChecks(t *testing.T) {
	for _, clause := range []string{"品牌不限", "不限品牌"} {
		r, _, run, ctx := preferenceFixture(t, "推荐笔记本，预算500元以内，"+clause)
		sources, err := r.productUserSources(ctx, run)
		if err != nil {
			t.Fatal(err)
		}
		r.llm.http.Transport = writeToolRoundTripper(func(req *http.Request) (*http.Response, error) {
			t.Fatal("unrestricted brand must not trigger unrelated exclusion extraction")
			return nil, nil
		})
		sources.History[0].UserQuery = "不要Nike"
		sources.History[0].MessageID = "m-rec"
		got := r.productSemanticExclusions(ctx, run, sources, nil)
		if len(got) != 1 || got[0].Value != "Nike" {
			t.Fatal(got)
		}
	}
	// An unrestricted-brand clause alone does not need a preference check.
	r, _, run, ctx := preferenceFixture(t, "推荐笔记本，预算500元以内，品牌不限")
	sources, _ := r.productUserSources(ctx, run)
	calls := 0
	preferenceModel(t, r, "question", "笔记本", func(c *preferenceClaim) { c.Quote = "预算 500 元以内" }, &calls)
	got := r.productSemanticExclusions(ctx, run, sources, nil)
	if len(got) != 0 || calls != 0 {
		t.Fatal(got, calls)
	}
}
