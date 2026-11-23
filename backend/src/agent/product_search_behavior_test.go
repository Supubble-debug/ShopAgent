package agent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

type searchBehaviorStore struct {
	*readToolSpy
	callsInOrder     *[]any
	inventoryFailure bool
}

func (s *searchBehaviorStore) SearchProductsLimit(ctx context.Context, query string, limit int) []domain.ProductCard {
	*s.callsInOrder = append(*s.callsInOrder, map[string]any{"query": query, "limit": limit})
	return s.readToolSpy.SearchProductsLimit(ctx, query, limit)
}
func (s *searchBehaviorStore) ProductBrandLabels(context.Context, []string) ([]string, error) {
	return []string{"Apple 苹果", "Huawei 华为"}, nil
}
func (s *searchBehaviorStore) LookupProductPresence(context.Context, []string) (domain.ProductPresenceReport, error) {
	*s.callsInOrder = append(*s.callsInOrder, "inventory")
	if s.inventoryFailure {
		return domain.ProductPresenceReport{}, errors.New("fixed inventory failure")
	}
	return domain.ProductPresenceReport{ExecutionStatus: "ok", EvidenceScope: "test_catalog"}, nil
}

// Record mode is explicit so behavior changes can be reviewed in the snapshots.
func TestProductSearchBehaviorBaseline(t *testing.T) {
	cases := []struct {
		name, text string
		history    bool
		mode       string
	}{
		{"single_budget", "推荐 5000 元以内的手机。", false, ""},
		{"single_budget_ranked", "推荐手机，预算5000元以内。", false, ""},
		{"revoke_brand", "推荐手机，预算5000元以内，可以考虑苹果。", true, ""},
		{"correct_budget", "预算改成 3000，刚才排除的品牌还是不要。", true, ""},
		{"inherit_budget", "换一款，预算不变。", true, ""},
		{"no_price_match", "推荐手机，预算100元以内。", false, ""},
		{"inventory_failure", "华为手机有没有货？", false, "inventory_failure"},
		{"rerank_failure", "推荐手机，预算5000元以内。", false, "rerank_failure"},
		{"unresolved_history", "换一款，预算不变。", true, "unresolved"},
		{"repeat_query", "预算改成 3000，刚才排除的品牌还是不要。", true, "repeat"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, spy, run, _ := rerankInputFixture(t)
			spy.products = []domain.ProductCard{
				{ProductID: "apple", Name: "苹果手机", Brand: "Apple 苹果", Price: "2500", StockStatus: "in_stock"},
				{ProductID: "huawei_low", Name: "华为手机青春版", Brand: "Huawei 华为", Price: "2800", StockStatus: "in_stock"},
				{ProductID: "huawei_high", Name: "华为手机旗舰版", Brand: "Huawei 华为", Price: "4800", StockStatus: "in_stock"},
				{ProductID: "over", Name: "华为手机高配版", Brand: "Huawei 华为", Price: "6000", StockStatus: "in_stock"},
			}
			calls := []any{}
			r.replaceStoreForTest(&searchBehaviorStore{readToolSpy: spy, callsInOrder: &calls, inventoryFailure: tc.mode == "inventory_failure"})
			r.llm.http.Transport = writeToolRoundTripper(func(req *http.Request) (*http.Response, error) {
				var payload map[string]any
				if err := json.NewDecoder(req.Body).Decode(&payload); err != nil {
					t.Fatal(err)
				}
				calls = append(calls, map[string]any{"model_path": req.URL.Path, "request": payload})
				if strings.HasSuffix(req.URL.Path, "/text-rerank") {
					if tc.mode == "rerank_failure" {
						return &http.Response{StatusCode: 503, Body: io.NopCloser(strings.NewReader("fixed rerank failure"))}, nil
					}
					input := payload["input"].(map[string]any)
					docs := input["documents"].([]any)
					results := []any{}
					for i := len(docs) - 1; i >= 0; i-- {
						results = append(results, map[string]any{"index": i, "relevance_score": 0.99 - float64(len(docs)-1-i)*0.1})
					}
					body, _ := json.Marshal(map[string]any{"output": map[string]any{"results": results}})
					return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(body)))}, nil
				}
				messages := payload["messages"].([]any)
				system := messages[0].(map[string]any)["content"].(string)
				if system == productRequirementsPrompt {
					if tc.mode == "unresolved" {
						return productProjectionResponse(`{"status":"ambiguous","clarification":"请确认预算"}`), nil
					}
					facts := []productRequirementFact{{MessageID: "old", Field: "category", Quote: "手机"}}
					if tc.name == "revoke_brand" {
						facts = []productRequirementFact{{MessageID: run.MessageID, Field: "category", Quote: "手机"}, {MessageID: run.MessageID, Field: "budget", Quote: "预算5000元以内"}}
					} else if tc.name == "inherit_budget" {
						facts = append(facts, productRequirementFact{MessageID: "old", Field: "budget", Quote: "预算5000元以内"})
					} else {
						facts = append(facts, productRequirementFact{MessageID: run.MessageID, Field: "budget", Quote: "预算改成 3000"})
					}
					body, _ := json.Marshal(productRequirementResolution{Status: "resolved", Anchor: "old", Facts: facts})
					return productProjectionResponse(string(body)), nil
				}
				// No unmocked network request is allowed, including semantic preference checks.
				return productProjectionResponse(`{"claim":{"action":"none","source_message_id":"message","quote":"` + tc.text + `"},"action":"none","source_message_id":"message","quote":"` + tc.text + `"}`), nil
			})
			var history []domain.ConversationRecord
			if tc.history {
				history = []domain.ConversationRecord{{RunID: "old-run", MessageID: "old", UserQuery: "推荐手机，预算5000元以内，不要苹果。"}}
			}
			ctx := withProductUserSources(t.Context(), run, domain.UserMessage{MessageID: run.MessageID, Content: tc.text}, history)
			outcomes := []any{}
			count := 1
			if tc.mode == "repeat" {
				count = 2
			}
			for i := 0; i < count; i++ {
				var obs toolObservation
				if tc.mode == "inventory_failure" {
					obs = r.toolCheckProductStock(ctx, mustStockArguments([]string{"华为手机"}))
				} else {
					obs = rerankSearch(r, ctx, run, `{"query":"手机","llm_filter_enabled":false}`)
				}
				answer := reactRunResult{LastText: "固定模拟模型正文", Observations: []toolObservation{obs}, ProductIDs: obs.ProductIDs, FinalBlocks: blocksFromReact(reactAction{Type: "final"}, obs.ProductIDs, obs.ChunkIDs)}
				var answerEvents []domain.SSEEvent
				if err := r.guardPreferenceAnswer(ctx, run, &answer, func(e domain.SSEEvent) error { answerEvents = append(answerEvents, e); return nil }); err != nil {
					t.Fatal(err)
				}
				outcomes = append(outcomes, map[string]any{"answer_text": answer.LastText, "answer_events": answerEvents, "answer_ids": answer.ProductIDs, "observation": obs, "cards": obs.recommendations, "blocks": blocksFromReact(reactAction{Type: "final"}, obs.ProductIDs, obs.ChunkIDs)})
			}
			actual := map[string]any{"outcomes": outcomes, "calls": calls}
			raw, err := json.Marshal(actual)
			if err != nil {
				t.Fatal(err)
			}
			var normalized any
			if err = json.Unmarshal(raw, &normalized); err != nil {
				t.Fatal(err)
			}
			stripSearchTiming(normalized)
			raw, _ = json.MarshalIndent(normalized, "", "  ")
			path := filepath.Join("testdata", "product-search-behavior", tc.name+".json")
			if os.Getenv("SHOPAGENT_SEARCH_RECORD_BASELINE") == "1" {
				if err = os.MkdirAll(filepath.Dir(path), 0755); err != nil {
					t.Fatal(err)
				}
				if err = os.WriteFile(path, append(raw, '\n'), 0644); err != nil {
					t.Fatal(err)
				}
			}
			expected, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var baseline any
			if err = json.Unmarshal(expected, &baseline); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(baseline, normalized) {
				t.Fatalf("behavior differs from frozen baseline\nactual: %s", raw)
			}
			t.Logf("ids=%v result_kind=%v calls=%d", outcomes[0].(map[string]any)["observation"].(toolObservation).ProductIDs, outcomes[0].(map[string]any)["observation"].(toolObservation).Result["result_kind"], len(calls))
		})
	}
}
func stripSearchTiming(v any) {
	switch node := v.(type) {
	case map[string]any:
		for k, value := range node {
			if k == "duration_ms" || k == "call_id" || k == "logical_call_id" {
				delete(node, k)
			} else {
				stripSearchTiming(value)
			}
		}
	case []any:
		for _, value := range node {
			stripSearchTiming(value)
		}
	}
}
