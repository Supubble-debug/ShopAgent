package agent

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

func TestUnifiedProductSearchPriceAndRerank(t *testing.T) {
	for _, text := range []string{"有没有500以内的鞋", "推荐500以内的鞋", "红色女鞋不是有500以内的吗", "有没有10000以内的iphone"} {
		t.Run(text, func(t *testing.T) {
			r, s, run, requests := rerankInputFixture(t)
			r.replaceStoreForTest(&categoryReadToolSpy{s})
			query, name, price, over := "鞋", "红色女鞋", "251.93", "500.01"
			if strings.HasPrefix(text, "推荐") {
				query = "运动鞋"
			}
			if strings.HasPrefix(text, "红色") {
				query = "红色女鞋"
			}
			if strings.Contains(text, "iphone") {
				query, name, price, over = "iphone", "Apple iPhone 17 Pro", "8999.00", "10000.01"
			}
			s.products = []domain.ProductCard{
				{ProductID: "over", Name: name, Price: over},
				{ProductID: "within", Name: name, Price: price},
				{ProductID: "unknown", Name: name, Price: ""},
			}
			history := []domain.ConversationRecord{}
			if strings.HasPrefix(text, "红色") {
				history = append(history, domain.ConversationRecord{MessageID: "old", UserQuery: "推荐运动鞋，预算800元以内"})
			}
			ctx := withProductUserSources(t.Context(), run, domain.UserMessage{MessageID: run.MessageID, Content: text}, history)
			args, _ := json.Marshal(map[string]any{"query": query, "llm_filter_enabled": false})
			obs := r.executeTool(ctx, run, reactAction{Tool: toolSearchProducts, Arguments: args}, toolExecutionContext{
				ManagedRecommendation: strings.HasPrefix(text, "推荐"),
			})
			if !obs.OK || obs.Result["presence"] != nil || s.searchQuery != query || s.calls[toolSearchProducts] != 1 || len(*requests) != 1 || strings.Join(obs.ProductIDs, ",") != "within" {
				t.Fatal(s.searchQuery, s.calls, observationForModel(obs))
			}
			input := (*requests)[0].Input
			if len(input.Documents) != 1 || !strings.Contains(input.Documents[0], price) || !strings.Contains(input.Query, text) || !strings.Contains(input.Query, "价格边界") {
				t.Fatal(input)
			}
			t.Logf("recall=%q, outbound=%+v, returned=%v", s.searchQuery, input, obs.ProductIDs)
		})
	}
}

func TestUnifiedProductPurchaseIntentReplay(t *testing.T) {
	r, s, run, requests := rerankInputFixture(t)
	s.products = []domain.ProductCard{
		{ProductID: "mac", Name: "Apple MacBook Pro 14", Brand: "Apple 苹果", Price: "8999"},
		{ProductID: "apple-other", Name: "Apple OtherBook", Brand: "Apple 苹果", Price: "7999"},
		{ProductID: "other", Name: "Other 笔记本", Brand: "Other", Price: "3999"},
	}
	r.replaceStoreForTest(&preferenceTestStore{readToolSpy: s})
	modelTransport := r.llm.http.Transport
	r.llm.http.Transport = writeToolRoundTripper(func(req *http.Request) (*http.Response, error) {
		if !strings.HasSuffix(req.URL.Path, "/text-rerank") && strings.Contains(req.URL.Path, "chat/completions") {
			var in struct {
				Messages []ChatMessage `json:"messages"`
			}
			_ = json.NewDecoder(req.Body).Decode(&in)
			if len(in.Messages) == 2 && in.Messages[0].Content == productRequirementsPrompt {
				var input struct {
					Current struct {
						ID   string `json:"message_id"`
						Text string `json:"content"`
					} `json:"current"`
				}
				_ = json.Unmarshal([]byte(in.Messages[1].Content), &input)
				got, _ := json.Marshal(map[string]any{"status": "resolved", "task_anchor_message_id": input.Current.ID, "facts": []productRequirementFact{{MessageID: input.Current.ID, Field: "other", Quote: input.Current.Text}}})
				return productProjectionResponse(string(got)), nil
			}
			t.Fatal("unexpected added preference model call")
		}
		return modelTransport.RoundTrip(req)
	})
	edit := func(id, text string) domain.ConversationRecord {
		current := run
		current.MessageID = id
		ctx := withProductUserSources(t.Context(), current, domain.UserMessage{MessageID: id, Content: text}, nil)
		sources, _ := r.productUserSources(ctx, current)
		if len(standaloneProductPreferenceEdit(sources.Current, current.RunID)) == 0 {
			t.Fatal(text)
		}
		return domain.ConversationRecord{MessageID: id, RunID: "run-" + id, UserQuery: text}
	}
	noApple := edit("first", "不要苹果")
	allowApple := edit("second", "可以考虑苹果")
	noAgain := edit("fourth", "不考虑苹果")
	selected := domain.ConversationRecord{MessageID: "third", RunID: "run-third", UserQuery: "推荐一款 MacBook"}
	for _, tc := range []struct {
		name, text, raw         string
		history                 []domain.ConversationRecord
		wantMac, wantOtherApple bool
	}{
		{"brand restored", "推荐一款 MacBook", `{"query":"MacBook","negative":{"brands":["Apple"]},"llm_filter_enabled":false}`, []domain.ConversationRecord{noApple, allowApple}, true, true},
		{"model only", "推荐一款 MacBook", `{"query":"MacBook","llm_filter_enabled":false}`, []domain.ConversationRecord{noApple}, true, false},
		{"inquiry", "macbook有没有", `{"query":"macbook","llm_filter_enabled":false}`, []domain.ConversationRecord{noApple}, false, false},
		{"same message", "我不要苹果，但有没有 MacBook", `{"query":"macbook","llm_filter_enabled":false}`, nil, false, false},
		{"still excluded after asking stock", "推荐几台笔记本", `{"query":"笔记本","limit":1,"llm_filter_enabled":false}`, []domain.ConversationRecord{noApple, {MessageID: "stock", UserQuery: "macbook有没有"}}, false, false},
		{"excluded again", "推荐几台笔记本", `{"query":"笔记本","limit":1,"llm_filter_enabled":false}`, []domain.ConversationRecord{noApple, allowApple, selected, noAgain}, false, false},
		{"unique inquiry object subsequently approved", "把这款也纳入比较", `{"query":"MacBook","llm_filter_enabled":false}`, []domain.ConversationRecord{noApple, {RunID: "stock-run", MessageID: "stock", UserQuery: "macbook有没有", ToolEvidence: []domain.ConversationToolEvidence{{Speaker: "tool", Tool: toolCheckProductStock, Status: "ok", RunID: "stock-run", InquiryDisplayIDs: []string{"mac"}}}}}, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			*requests = nil
			ctx := withProductUserSources(t.Context(), run, domain.UserMessage{MessageID: run.MessageID, Content: tc.text}, tc.history)
			obs := rerankSearch(r, ctx, run, tc.raw)
			if !obs.OK {
				t.Fatal(observationForModel(obs))
			}
			var docs string
			if len(*requests) > 0 {
				docs = strings.Join((*requests)[0].Input.Documents, "\n")
			}
			if strings.Contains(docs, "product_id: mac") != tc.wantMac || strings.Contains(docs, "product_id: apple-other") != tc.wantOtherApple {
				t.Fatal(docs, observationForModel(obs))
			}
			if obs.Result["purpose"] != "recommendation" || obs.Result["presence"] != nil {
				t.Fatal("recommendation search inferred an inventory query", observationForModel(obs))
			}
			if tc.name == "inquiry" || tc.name == "same message" {
				stock := r.toolCheckProductStock(ctx, mustStockArguments([]string{"MacBook Pro 14"}))
				report := mustPresence(t, stock)
				if len(report.Targets) != 1 || len(report.Targets[0].Items) != 1 ||
					report.Targets[0].Items[0].ProductID != "mac" || report.Targets[0].Items[0].Availability != "in_stock" ||
					containsString(obs.ProductIDs, "mac") || !containsString(obs.DroppedProductIDs, "mac") || !containsString(obs.DroppedProductIDs, "apple-other") {
					t.Fatal(observationForModel(stock), observationForModel(obs))
				}
			}

			if strings.Contains(tc.name, "excluded") && !containsString(obs.ProductIDs, "other") {
				t.Fatal("first eligible candidate was lost", observationForModel(obs))
			}
			t.Logf("recall=%q, returned=%v, excluded=%v, override=%v", s.searchQuery, obs.ProductIDs, obs.DroppedProductIDs, obs.Result["purchase_preference_overrides"])
		})
	}
	if s.calls[toolAddCartItem] != 0 {
		t.Fatal("read or preference edit wrote the cart", s.calls)
	}
}

func TestUnifiedProductHistoricalEvidenceCannotAuthorizeAdd(t *testing.T) {
	s := newWriteToolSpy()
	r := testWriteRuntime(s)
	calls := 0
	r.llm.http.Transport = writeToolRoundTripper(func(req *http.Request) (*http.Response, error) {
		calls++
		if calls == 1 {
			return readModelResponse(`{"type":"tool_call","tool":"add_cart_item","arguments":{"product_id":"p_rejected"}}`), nil
		}
		return readModelResponse("<final>请明确要加购哪款商品。</final>"), nil
	})
	query := "当前用户问题：\n把刚才那台加购\n\n相关会话记忆：\n历史召回：{\"candidate_ids\":[\"p_rejected\"],\"dropped_ids\":[\"p_rejected\"]}"
	run := domain.AgentRun{RunID: "run_test", AccountID: "acct_test"}
	result, err := r.runReactAgent(t.Context(), run, runPlan{Route: "non_guide", Intent: "cart_service"}, query, nil, func(domain.SSEEvent) error { return nil })
	if err != nil || len(result.Observations) != 1 || result.Observations[0].OK || s.calls[toolAddCartItem] != 0 || len(s.operations) != 0 {
		t.Fatal(result, err, s.calls)
	}
}
