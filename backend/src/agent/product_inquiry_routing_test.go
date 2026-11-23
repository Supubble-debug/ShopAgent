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

func TestProductInquiryRoutingThroughReact(t *testing.T) {
	for _, tc := range []struct {
		text         string
		query        string
		stockTargets []string
		checkBudget  bool
	}{
		{text: "有没有适合送长辈的降噪耳机", query: "耳机"},
		{text: "有没有续航强一点的手机？", query: "手机"},
		{text: "有没有性价比高的轻薄笔记本推荐", query: "笔记本"},
		{text: "有没有外观简单的水杯？", query: "水杯"},
		{text: "有没有便宜的手机？", query: "手机"},
		{text: "有没有500以内性价比高的蓝牙耳机推荐？", query: "蓝牙耳机", checkBudget: true},
		{text: "有没有 MacBook", stockTargets: []string{"MacBook"}},
		{text: "TestBook Empty有货吗", stockTargets: []string{"TestBook Empty"}},
		{text: "也没有macbook pro", stockTargets: []string{"macbook pro"}},
		{text: "macbook pro和air都没有吗", stockTargets: []string{"macbook pro", "macbook air"}},
		{text: "有没有 DefinitelyMissing", stockTargets: []string{"DefinitelyMissing"}},
		{text: "索尼降噪耳机有货吗？", stockTargets: []string{"索尼降噪耳机"}},
	} {
		t.Run(tc.text, func(t *testing.T) {
			r, spy, run, _ := preferenceFixture(t, tc.text)
			var history []domain.ConversationRecord
			if len(tc.stockTargets) == 0 {
				spy.products = []domain.ProductCard{{ProductID: "p_within", Name: tc.query, Price: "500.00", StockStatus: "in_stock"}}
			}
			if tc.checkBudget {
				spy.products = append(spy.products, domain.ProductCard{ProductID: "p_over", Name: tc.query, Price: "500.01", StockStatus: "in_stock"})
				history = []domain.ConversationRecord{{MessageID: "earlier", RunID: "old-run", UserQuery: "推荐蓝牙耳机，预算800元以内"}}
			}
			ctx := withProductUserSources(t.Context(), run, domain.UserMessage{MessageID: run.MessageID, Content: tc.text}, history)
			const modelText = "可以先看这一款，再按您的使用场景比较。"
			modelSteps, selections := 0, 0
			r.llm.http.Transport = writeToolRoundTripper(func(req *http.Request) (*http.Response, error) {
				var input struct {
					Messages []ChatMessage
					Stream   bool
				}
				if err := json.NewDecoder(req.Body).Decode(&input); err != nil {
					t.Fatal(err)
				}
				if !input.Stream && tc.checkBudget && input.Messages[0].Content == productRequirementsPrompt {
					selections++
					// The selector sees the older budget but omits the current one.
					return productProjectionResponse(`{"status":"resolved","task_anchor_message_id":"earlier","facts":[{"source_message_id":"earlier","field":"budget","quote":"预算800元以内"}]}`), nil
				}
				if !input.Stream {
					t.Fatal("expected a streaming ReAct request")
				}
				modelSteps++
				if len(tc.stockTargets) > 0 {
					if modelSteps == 1 {
						if !strings.Contains(input.Messages[0].Content, "check_product_stock") {
							t.Fatal("stock tool missing from prompt")
						}
						raw, _ := json.Marshal(reactAction{Type: "tool_call", Tool: toolCheckProductStock, Arguments: mustStockArguments(tc.stockTargets)})
						return readModelResponse(string(raw)), nil
					}
					last := input.Messages[len(input.Messages)-1].Content
					if !strings.HasPrefix(last, observationPrefix) || !strings.Contains(last, `"purpose":"existence"`) {
						t.Fatal("expected stock evidence", last)
					}
					return readModelResponse("<final>已核对当前库存。<item>p_pro14</item></final>"), nil
				}
				if modelSteps == 1 {
					return readModelResponse(fmt.Sprintf(`{"type":"tool_call","tool":"search_products","arguments":{"query":%q,"llm_filter_enabled":false,"rerank_model_enabled":false}}`, tc.query)), nil
				}
				last := input.Messages[len(input.Messages)-1].Content
				if !strings.HasPrefix(last, observationPrefix) || !strings.Contains(last, `"purpose":"recommendation"`) {
					t.Fatal("expected a recommendation observation", last)
				}
				return readModelResponse("<final>" + modelText + "<item>p_within</item><item>p_over</item></final>"), nil
			})

			var events []domain.SSEEvent
			result, err := r.runReactAgent(ctx, run, readToolPlan(toolSearchProducts), tc.text, nil, func(e domain.SSEEvent) error {
				events = append(events, e)
				return nil
			})
			if err != nil || len(result.Observations) != 1 {
				t.Fatalf("expected one product search: %v, %v, %v", err, result.Observations, spy.calls)
			}
			obs := result.Observations[0]
			text, content, _ := preferenceEventChannels(events)
			if text == "" || text != content || text != result.LastText {
				t.Fatalf("answer deltas differ from result: %q, %q, %q", text, content, result.LastText)
			}
			if len(tc.stockTargets) > 0 {
				report := mustPresence(t, obs)
				var targets []string
				for _, target := range report.Targets {
					targets = append(targets, target.Target)
				}
				if modelSteps != 2 || result.Generation.TerminationReason != "final_complete" || !slices.Equal(targets, tc.stockTargets) ||
					text != "已核对当前库存。" || spy.calls[toolSearchProducts] != 0 || len(result.ProductIDs) != 0 {
					t.Fatalf("expected ReAct stock answer for %v, got %v, %s, %q, cards %v", tc.stockTargets, targets, result.Generation.TerminationReason, text, result.ProductIDs)
				}
				for _, event := range events {
					if event.Part != nil && event.Part.Product != nil {
						t.Fatal("stock evidence authorized a product card", event)
					}
				}
				return
			}
			if modelSteps != 2 || spy.calls[toolSearchProducts] != 1 || result.Generation.TerminationReason != "final_complete" || text != modelText || spy.searchQuery != tc.query {
				t.Fatalf("expected model-driven search and answer, got %d calls, %s, %q, query %q", modelSteps, result.Generation.TerminationReason, text, spy.searchQuery)
			}
			if tc.checkBudget {
				var shown []string
				for _, event := range events {
					if event.Type == "content_delta" && event.Part != nil && event.Part.Product != nil {
						shown = append(shown, event.Part.Product.ProductID)
					}
				}
				if selections != 1 || !slices.Equal(obs.ProductIDs, []string{"p_within"}) || !slices.Equal(obs.DroppedProductIDs, []string{"p_over"}) || !slices.Equal(shown, []string{"p_within"}) {
					t.Fatal("the current hard budget must survive the switch to recommendation", selections, shown, observationForModel(obs))
				}
			}
		})
	}
}

func mustStockArguments(targets []string) json.RawMessage {
	raw, _ := json.Marshal(map[string][]string{"targets": targets})
	return raw
}

type stockWritePolicyStore struct{ *preferenceTestStore }

func (s stockWritePolicyStore) GetActiveAgentPrompt(_ context.Context, key string) (domain.AgentPrompt, bool) {
	if key == "agent.prompt.intent_tool_policy" {
		return domain.AgentPrompt{Content: `{"category_shop_no_brand":{"tools":["search_products","add_cart_item"]}}`}, true
	}
	return domain.AgentPrompt{}, false
}

func TestProductStockEvidenceCannotAuthorizeAdd(t *testing.T) {
	r, spy, run, _ := preferenceFixture(t, "")
	r.replaceStoreForTest(stockWritePolicyStore{spy})
	const query = "有货的话帮我加购 MacBook Pro 14"
	ctx := withProductUserSources(t.Context(), run, domain.UserMessage{MessageID: run.MessageID, Content: query}, nil)
	steps := 0
	r.llm.http.Transport = writeToolRoundTripper(func(req *http.Request) (*http.Response, error) {
		steps++
		switch steps {
		case 1:
			return readModelResponse(`{"type":"tool_call","tool":"check_product_stock","arguments":{"targets":["MacBook Pro 14"]}}`), nil
		case 2:
			if got := readModelObservation(t, req); !strings.Contains(got, "p_pro14") || !strings.Contains(got, `"availability":"in_stock"`) {
				t.Fatal(got)
			}
			return readModelResponse(`{"type":"tool_call","tool":"add_cart_item","arguments":{"product_id":"p_pro14"}}`), nil
		default:
			return readModelResponse("<final>请先确认要加购的商品。</final>"), nil
		}
	})
	result, err := r.runReactAgent(ctx, run, readToolPlan(toolSearchProducts), query, nil, func(domain.SSEEvent) error { return nil })
	if err != nil || steps != 3 || len(result.Observations) != 2 || len(result.ProductIDs) != 0 ||
		result.Observations[1].Tool != toolAddCartItem || result.Observations[1].OK || spy.calls[toolAddCartItem] != 0 || len(spy.operations) != 0 {
		t.Fatal(result, err, spy.calls, spy.operations)
	}
}

func TestProductStockReadArgumentValidation(t *testing.T) {
	for _, tc := range []struct{ raw, field string }{
		{`{}`, "targets"},
		{`{"targets":[]}`, "targets"},
		{`{"targets":["a","b","c","d","e"]}`, "targets"},
		{`{"targets":["  "]}`, "targets[0]"},
		{`{"targets":["a b c d e f g h i"]}`, "targets[0]"},
		{`{"targets":["MacBook"],"negative":{}}`, "negative"},
		{`{"targets":["MacBook"],"min_price_cents":-1}`, "min_price_cents"},
		{`{"targets":["MacBook"],"max_price_cents":2.5}`, "max_price_cents"},
		{`{"targets":["MacBook"],"min_price_cents":501,"max_price_cents":500}`, "max_price_cents"},
	} {
		t.Run(tc.raw, func(t *testing.T) {
			obs := (&Runtime{}).toolCheckProductStock(t.Context(), json.RawMessage(tc.raw))
			if obs.OK || obs.Error == nil || obs.Error.Field != tc.field {
				t.Fatal(observationForModel(obs))
			}
		})
	}
}
