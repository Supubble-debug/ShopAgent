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

func TestReActModelControlsProductBudgetAcrossTurns(t *testing.T) {
	r, spy, run, _ := preferenceFixture(t, "")
	spy.products = []domain.ProductCard{
		{ProductID: "p_low", Name: "通勤运动鞋", Price: "500.00"},
		{ProductID: "p_mid", Name: "通勤运动鞋轻量版", Price: "999.50"},
		{ProductID: "p_high", Name: "通勤运动鞋加厚版", Price: "999.51"},
	}
	store := &preferenceStreamStore{preferenceTestStore: spy}
	r.replaceStoreForTest(store)
	for role, model := range map[string]string{
		modelRoleMemoryRetrieval: "memory", modelRolePlannerRoute: "route", modelRolePlannerGuideIntent: "intent",
		modelRoleNeedSummary: "need", modelRoleReactGuide: "answer",
	} {
		setReadConfig(t, r, "ai.model."+role, model)
	}
	setReadConfig(t, r, "agent.followups_enabled", "false")
	setReadConfig(t, r, "memory.summary_enabled", "false")

	const initial = "推荐运动鞋，预算500元以内"
	const edit = "预算改成999.5元以内，继续看运动鞋"
	for _, tc := range []struct {
		id, text, prior, price string
		wantCards              []string
	}{
		{"initial", initial, "", `,"max_price":500`, []string{"p_low"}},
		{"inherited", "按原来的预算换一款", initial, `,"max_price":500`, []string{"p_low"}},
		{"edited", edit, initial, `,"max_price":999.5`, []string{"p_low", "p_mid"}},
		{"cleared", "取消预算限制，再推荐运动鞋", edit, "", []string{"p_low", "p_mid", "p_high"}},
	} {
		t.Run(tc.id, func(t *testing.T) {
			run.RunID, run.MessageID = tc.id, "m-"+tc.id
			steps := 0
			r.llm.http.Transport = writeToolRoundTripper(func(req *http.Request) (*http.Response, error) {
				var in struct {
					Model    string        `json:"model"`
					Messages []ChatMessage `json:"messages"`
				}
				if err := json.NewDecoder(req.Body).Decode(&in); err != nil {
					return nil, err
				}
				switch in.Model {
				case "memory":
					if len(in.Messages) != 2 || strings.Contains(in.Messages[0].Content, "来源片段选择器") {
						t.Error("unexpected shopping extraction request", in.Messages)
					}
					return memoryHTTPResponse(`{"has_relevant_memory":false}`), nil
				case "route":
					return memoryHTTPResponse(`{"route":"guide"}`), nil
				case "intent":
					return memoryHTTPResponse(`{"intent":"category_shop_complex","level":"P4","secondary_level":"P4C"}`), nil
				case "need":
					return memoryHTTPResponse("理解本轮选购需求。"), nil
				case "answer":
					steps++
					last := in.Messages[len(in.Messages)-1].Content
					if steps == 1 {
						if !strings.Contains(last, tc.text) || !strings.Contains(last, tc.prior) ||
							!strings.Contains(in.Messages[0].Content, "min_price") || !strings.Contains(in.Messages[0].Content, "max_price") {
							t.Error("ReAct did not receive budget instructions and original messages", last)
						}
						return readModelResponse(`{"type":"tool_call","tool":"search_products","arguments":{"query":"运动鞋"` + tc.price + `}}`), nil
					}
					if !strings.HasPrefix(last, observationPrefix) || strings.Contains(last, `"hard_constraints":`) != (tc.price != "") {
						t.Error("unexpected price filter evidence", last)
					}
					return readModelResponse("<final>已按当前条件检索。<item>p_low</item><item>p_mid</item><item>p_high</item></final>"), nil
				default:
					return nil, fmt.Errorf("unexpected model %s", in.Model)
				}
			})

			var shown []string
			var end domain.SSEEvent
			readBefore := spy.calls[toolSearchProducts]
			message := domain.UserMessage{MessageID: run.MessageID, AccountID: run.AccountID, SessionID: run.SessionID, Content: tc.text}
			if err := r.Stream(t.Context(), run, message, func(e domain.SSEEvent) error {
				if e.Type == "content_delta" && e.Part != nil && e.Part.Product != nil {
					shown = append(shown, e.Part.Product.ProductID)
				}
				if e.Type == "message_end" {
					end = e
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if steps != 2 || spy.calls[toolSearchProducts] != readBefore+1 ||
				end.Generation.TerminationReason != "final_complete" || !slices.Equal(shown, tc.wantCards) {
				t.Fatal(steps, spy.calls, shown, end)
			}
			store.history = append([]domain.ConversationRecord{{RunID: run.RunID, MessageID: run.MessageID, UserQuery: tc.text}}, store.history...)
		})
	}
}
