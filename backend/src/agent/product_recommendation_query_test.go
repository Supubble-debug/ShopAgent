package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

type recommendationRecallSpy struct {
	*readToolSpy
	queries []string
	recall  map[string][]domain.ProductCard
	failed  string
}

func (s *recommendationRecallSpy) SearchProductsChecked(_ context.Context, query string, _ int) ([]domain.ProductCard, error) {
	s.queries = append(s.queries, query)
	if query == s.failed {
		return nil, context.DeadlineExceeded
	}
	return s.recall[query], nil
}

func (s *recommendationRecallSpy) GetProduct(_ context.Context, id string) (domain.ProductDetail, bool) {
	for _, candidates := range s.recall {
		for _, product := range candidates {
			if product.ProductID == id {
				return domain.ProductDetail{ProductCard: product}, true
			}
		}
	}
	return domain.ProductDetail{}, false
}

func (*recommendationRecallSpy) ProductCategoryTreeForRelevance(context.Context) []domain.Category {
	return []domain.Category{{CategoryID: "mixed", Name: "服饰运动", Children: []domain.Category{
		{CategoryID: "tshirt", Name: "短袖T恤"}, {CategoryID: "hoodie", Name: "卫衣"},
		{CategoryID: "running", Name: "跑步鞋"}, {CategoryID: "casual", Name: "休闲鞋"}, {CategoryID: "bag", Name: "背包"},
		{CategoryID: "headphones", Name: "耳机"}, {CategoryID: "wireless", Name: "真无线耳机"}, {CategoryID: "wired", Name: "有线耳机"},
	}}}
}

func TestProductRecommendationQueries(t *testing.T) {
	shoe := domain.ProductCard{ProductID: "running", Name: "轻便跑步鞋", CategoryID: "running", Price: "199.00"}
	overShoe := domain.ProductCard{ProductID: "over-shoe", Name: "跑步鞋", CategoryID: "running", Price: "500.01"}
	bag := domain.ProductCard{ProductID: "bag", Name: "运动背包", CategoryID: "bag", Price: "99.00"}
	const numericQuery = "运动鞋42码 Pegasus 41 250克以下"
	products := map[string][]domain.ProductCard{
		"T恤": {
			{ProductID: "ok-shirt", Name: "短袖T恤", CategoryID: "tshirt", Price: "500.00"},
			{ProductID: "over-budget", Name: "宽松T恤", CategoryID: "tshirt", Price: "500.01"},
			{ProductID: "excluded-brand", Name: "Nike T恤", Brand: "Nike", CategoryID: "tshirt", Price: "100.00"},
			{ProductID: "wrong-category", Name: "公路跑步鞋", CategoryID: "running", Price: "100.00"},
		},
		"鞋":          {shoe, overShoe, bag},
		"运动鞋":        {shoe, overShoe, bag, {ProductID: "casual", Name: "休闲鞋", CategoryID: "casual", Price: "99.00"}},
		numericQuery: {shoe, overShoe, bag},
		"卫衣":         {{ProductID: "hoodie", Name: "套头卫衣", CategoryID: "hoodie", Price: "299.00", SellingPoints: []string{"加绒内里"}}},
		"跑鞋":         {shoe},
		"背包":         {bag},
		"真无线耳机": {
			{ProductID: "headphones", Name: "入耳式真无线耳机", CategoryID: "wireless", Price: "199.00"},
			{ProductID: "wired", Name: "有线耳机", CategoryID: "wired", Price: "99.00"},
		},
	}
	const hoodieReason = "推荐套头卫衣，商品资料注明加绒内里，适合想要保暖时穿。"
	for _, tc := range []struct {
		name, text   string
		submitted    []string
		wantQueries  []string
		wantIDs      []string
		wantReason   string
		withHistory  bool
		checkPartial bool
		queryFailure string
		modelAnswer  string
		wantText     string
	}{
		{
			name: "clothes_retry_keeps_current_budget_and_exclusion", text: "推荐500元以内的衣服，不要Nike",
			submitted: []string{"衣服", "T恤"}, wantQueries: []string{"衣服", "T恤"}, wantIDs: []string{"ok-shirt"}, withHistory: true,
			checkPartial: true, modelAnswer: "这轮先找到了500.00元以内的短袖T恤，已避开Nike。", wantText: "短袖T恤",
		},
		{
			name: "shoe_first_search_uses_model_subcategory", text: "推荐500元以内的鞋",
			submitted: []string{"运动鞋"}, wantQueries: []string{"运动鞋"}, wantIDs: []string{"running"},
			modelAnswer: "这款轻便跑步鞋标价199元。", wantText: "这款轻便跑步鞋标价199元。",
		},
		{
			name: "clean_explicit_price", text: "推荐500元以内的鞋",
			submitted: []string{"500元以内的鞋"}, wantQueries: []string{"鞋"}, wantIDs: []string{"running"},
		},
		{
			name: "tool_price_cannot_relax_budget_or_erase_other_numbers", text: "推荐500元以内的鞋",
			submitted: []string{"800元以内的" + numericQuery}, wantQueries: []string{numericQuery}, wantIDs: []string{"running"},
		},
		{
			name: "reject_backpack_without_falling_back_to_shoes", text: "推荐500元以内的鞋",
			submitted: []string{"背包"}, wantReason: "category_scope_unverified", wantText: "鞋",
			modelAnswer: "这次提交的背包超出了鞋类范围，暂未完成鞋类检索。",
		},
		{
			name: "wireless_headphones_are_in_headphones_scope", text: "推荐耳机",
			submitted: []string{"真无线耳机"}, wantQueries: []string{"真无线耳机"}, wantIDs: []string{"headphones"},
		},
		{
			name: "sports_shoes_do_not_authorize_all_shoes", text: "推荐运动鞋",
			submitted: []string{"鞋"}, wantReason: "category_scope_unverified",
		},
		{
			name: "hoodie_answer_keeps_verified_reason", text: "推荐卫衣",
			submitted: []string{"卫衣"}, wantQueries: []string{"卫衣"}, wantIDs: []string{"hoodie"},
			modelAnswer: hoodieReason + "<item>hoodie</item><item>bag</item>", wantText: hoodieReason,
		},
		{
			name: "hoodie_timeout_is_not_a_category_question", text: "推荐卫衣",
			submitted: []string{"卫衣"}, wantQueries: []string{"卫衣"},
			queryFailure: "卫衣", modelAnswer: "暂时无法查询卫衣，请稍后再试。", wantText: "暂时无法查询",
		},
		{
			name: "failed_retry_keeps_first_verified_result", text: "推荐卫衣",
			submitted: []string{"卫衣", "卫衣 加绒"}, wantQueries: []string{"卫衣", "卫衣 加绒"}, wantIDs: []string{"hoodie"},
			queryFailure: "卫衣 加绒", modelAnswer: hoodieReason + "补充查询失败，暂时只能确认上面这款。", wantText: hoodieReason,
		},
		{
			name: "reject_out_of_scope_retry", text: "推荐500元以内的卫衣",
			submitted: []string{"卫衣", "跑鞋"}, wantQueries: []string{"卫衣"}, wantIDs: []string{"hoodie"}, wantReason: "category_scope_unverified",
		},
		{
			name: "reject_out_of_scope_first_query", text: "推荐卫衣",
			submitted: []string{"跑鞋", "卫衣"}, wantQueries: []string{"卫衣"}, wantIDs: []string{"hoodie"}, wantReason: "category_scope_unverified",
		},
		{
			name: "mixed_parent_cannot_prove_clothing_membership", text: "推荐500元以内的衣服",
			submitted: []string{"衣服", "服饰运动"}, wantQueries: []string{"衣服"}, wantReason: "category_scope_unverified",
		},
		{
			name: "unknown_category_cannot_be_guessed", text: "推荐500元以内的衣服",
			submitted: []string{"衣服", "新品"}, wantQueries: []string{"衣服"}, wantReason: "category_scope_unverified",
		},
		{
			name: "same_actual_query_is_not_repeated", text: "推荐500元以内的鞋",
			submitted: []string{"鞋", "500元以内的鞋"}, wantQueries: []string{"鞋"}, wantIDs: []string{"running"}, wantReason: "query_already_executed",
		},
		{
			name: "partial_results_cannot_claim_unsearched_stock", text: "推荐500元以内的衣服",
			submitted: []string{"衣服", "卫衣"}, wantQueries: []string{"衣服", "卫衣"}, wantIDs: []string{"hoodie"}, checkPartial: true,
			modelAnswer: hoodieReason + "这轮先找到了500.00元以内的卫衣，你想继续看T恤吗？", wantText: "继续看T恤",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, s, run, _ := rerankInputFixture(t)
			recall := &recommendationRecallSpy{readToolSpy: s, recall: products, failed: tc.queryFailure}
			r.replaceStoreForTest(recall)
			var history []domain.ConversationRecord
			if tc.withHistory {
				history = []domain.ConversationRecord{{RunID: "old-run", MessageID: "old", UserQuery: "推荐800元以内的衣服"}}
			}
			ctx := withProductUserSources(t.Context(), run, domain.UserMessage{MessageID: run.MessageID, Content: tc.text}, history)
			steps, selections := 0, 0
			rejectionSeen := false
			r.llm.http.Transport = writeToolRoundTripper(func(req *http.Request) (*http.Response, error) {
				var body struct{ Messages []ChatMessage }
				if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
					t.Fatal(err)
				}
				if body.Messages[0].Content == productRequirementsPrompt {
					selections++
					if !tc.withHistory || !strings.Contains(body.Messages[1].Content, `"recall_query":"衣服"`) {
						t.Fatal("requirement selection changed shopping object", body.Messages[1])
					}
					return productProjectionResponse(`{"status":"resolved","task_anchor_message_id":"old","facts":[{"source_message_id":"old","field":"budget","quote":"800元以内"}]}`), nil
				}
				steps++
				if tc.wantReason != "" && steps > 1 {
					for _, message := range body.Messages {
						if !strings.HasPrefix(message.Content, observationPrefix) || !strings.Contains(message.Content, tc.wantReason) {
							continue
						}
						rejectionSeen = true
						if tc.name == "reject_backpack_without_falling_back_to_shoes" && !strings.Contains(message.Content, "超出用户选购范围") {
							t.Fatal("rejection did not identify the scope", message.Content)
						}
					}
				}
				if steps <= len(tc.submitted) {
					negative := ""
					if tc.withHistory {
						negative = `,"negative":{"brands":["Nike"]}`
					}
					return readModelResponse(fmt.Sprintf(`{"type":"tool_call","tool":"search_products","arguments":{"query":%q,"rerank_model_enabled":false,"llm_filter_enabled":false%s}}`, tc.submitted[steps-1], negative)), nil
				}
				last := body.Messages[len(body.Messages)-1].Content
				if tc.checkPartial {
					category := "卫衣"
					if tc.withHistory {
						category = "短袖T恤"
					}
					if !strings.Contains(body.Messages[0].Content, "不能推断未查品类无货") ||
						!strings.Contains(last, `"returned_catalog_categories":["`+category+`"]`) ||
						!strings.Contains(last, `"platform_absence_proven":false`) {
						t.Fatal("model did not receive bounded coverage evidence", last)
					}
				}
				if tc.queryFailure != "" && (!strings.Contains(last, `"execution_status":"error"`) || !strings.Contains(last, `"executed_query":"`+tc.queryFailure+`"`)) {
					t.Fatal("model did not receive the failed query status", last)
				}
				defaultAnswer := "可以根据本轮检索结果推荐商品。"
				return readModelResponse("<final>" + firstNonEmpty(tc.modelAnswer, defaultAnswer) + "</final>"), nil
			})
			var answer, content strings.Builder
			var shownIDs []string
			result, err := r.runReactAgent(ctx, run, readToolPlan(toolSearchProducts), tc.text, nil, func(e domain.SSEEvent) error {
				if e.Type == "text_delta" {
					answer.WriteString(e.Delta)
				}
				if e.Type == "content_delta" && e.Part != nil {
					if e.Part.Type == "text" {
						content.WriteString(e.Part.Content)
					}
					if e.Part.Product != nil {
						shownIDs = append(shownIDs, e.Part.Product.ProductID)
					}
				}
				return nil
			})
			if err != nil || !slices.Equal(recall.queries, tc.wantQueries) || !slices.Equal(result.ProductIDs, tc.wantIDs) || steps != len(tc.submitted)+1 {
				t.Fatalf("queries=%v ids=%v steps=%d answer=%q err=%v", recall.queries, result.ProductIDs, steps, result.LastText, err)
			}
			if tc.withHistory {
				if selections != 1 || !slices.Equal(result.Observations[1].DroppedProductIDs, []string{"excluded-brand", "wrong-category", "over-budget"}) {
					t.Fatalf("selection calls=%d result=%s", selections, observationForModel(result.Observations[1]))
				}
			}
			foundReason := tc.wantReason == ""
			for i, observation := range result.Observations {
				decision, ok := observation.Result["recommendation_search"].(recommendationQueryDecision)
				if !ok || decision.SubmittedQuery != tc.submitted[i] {
					t.Fatal("missing query selection diagnostics", observationForModel(observation))
				}
				if decision.Reason == tc.wantReason {
					foundReason = !observation.OK && decision.ExecutedQuery == "" && strings.Contains(observation.Message, decision.SubmittedQuery) &&
						(observation.Error.Code == "query_already_executed" || strings.Contains(observation.Message, decision.UserScope))
				}
			}
			if !foundReason || tc.wantReason != "" && !rejectionSeen {
				t.Fatal("missing rejection", result.Observations)
			}
			if tc.name == "hoodie_answer_keeps_verified_reason" && !slices.Equal(shownIDs, []string{"hoodie"}) {
				t.Fatal("only verified items can be attached", shownIDs)
			}
			if tc.wantText != "" && !strings.Contains(result.LastText, tc.wantText) {
				t.Fatal("missing answer evidence", result.LastText)
			}
			if tc.queryFailure != "" && len(tc.wantIDs) > 0 && !strings.Contains(result.LastText, "补充查询失败") {
				t.Fatal("missing retry failure notice", result.LastText)
			}
			if (tc.queryFailure != "" || tc.name == "hoodie_answer_keeps_verified_reason") &&
				(strings.Contains(result.LastText, "你想先看") || strings.Contains(result.LastText, "你想继续看")) {
				t.Fatal("forced category question", result.LastText)
			}
			if content.String() != answer.String() || strings.TrimSpace(answer.String()) != result.LastText {
				t.Fatal("answer channels diverged", content.String(), answer.String(), result.LastText)
			}
			if tc.checkPartial && (strings.Contains(result.LastText, "T恤无货") || strings.Contains(result.LastText, "所有品类都搜过")) {
				t.Fatal("unsupported inventory claim", result.LastText)
			}
		})
	}
}
