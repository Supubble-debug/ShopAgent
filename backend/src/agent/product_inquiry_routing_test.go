package agent

import (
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
				if len(tc.stockTargets) > 0 {
					t.Fatal("stock inquiry unexpectedly called the model")
				}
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
			if err != nil || len(result.Observations) != 1 || spy.calls[toolSearchProducts] != 1 {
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
				if result.Generation.TerminationReason != "product_inquiry_complete" || !slices.Equal(targets, tc.stockTargets) {
					t.Fatalf("expected direct inventory answer for %v, got %v and %s", tc.stockTargets, targets, result.Generation.TerminationReason)
				}
				return
			}
			if modelSteps != 2 || result.Generation.TerminationReason != "final_complete" || text != modelText || spy.searchQuery != tc.query {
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
