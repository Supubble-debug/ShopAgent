package agent

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

type budgetStreamStore struct{ *preferenceStreamStore }

func (s budgetStreamStore) ProductCategoryTreeForRelevance(ctx context.Context) []domain.Category {
	return (&categoryReadToolSpy{}).ProductCategoryTreeForRelevance(ctx)
}

func TestProductBudgetContinuationStream(t *testing.T) {
	r, spy, run, _ := preferenceFixture(t, "")
	s := budgetStreamStore{&preferenceStreamStore{preferenceTestStore: spy}}
	r.replaceStoreForTest(s)
	spy.products = []domain.ProductCard{
		{ProductID: "within", Name: "通勤运动鞋", CategoryID: "running", Price: "1000.00"},
		{ProductID: "expensive", Name: "通勤运动鞋", CategoryID: "running", Price: "1000.01"},
		{ProductID: "excluded", Name: "Nike通勤运动鞋", Brand: "Nike", CategoryID: "running", Price: "899.00"},
	}
	for _, name := range []string{"agent.followups_enabled", "memory.summary_enabled"} {
		_, _ = r.configs.Upsert(t.Context(), domain.AppConfigInput{ConfigKey: name, ConfigValue: "false"})
	}
	r.llm.http.Transport = writeToolRoundTripper(func(req *http.Request) (*http.Response, error) {
		var body struct {
			Messages []ChatMessage
			Stream   bool
		}
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			return nil, err
		}
		if body.Stream {
			last := body.Messages[len(body.Messages)-1].Content
			if !strings.HasPrefix(last, observationPrefix) {
				t.Error("the confirmed task should supply the initial recall", last)
			}
			return readModelResponse("<final>这款适合通勤。<item>within</item><item>expensive</item><item>excluded</item></final>"), nil
		}
		return productProjectionResponse(`{"route":"guide","intent":"category_shop_complex","level":"P4","secondary_level":"P4C","has_relevant_memory":false}`), nil
	})
	s.history = []domain.ConversationRecord{{MessageID: "shoe", RunID: "shoe-run", UserQuery: "要500元以内运动鞋，通勤穿，不要Nike"}}
	var final domain.SSEEvent
	var shownIDs []string
	if err := r.Stream(t.Context(), run, domain.UserMessage{MessageID: run.MessageID, SessionID: run.SessionID, AccountID: run.AccountID, Content: "改成1000元"}, func(e domain.SSEEvent) error {
		if e.Type == "content_delta" && e.Part != nil && e.Part.Type == "product_card" && e.Part.Product != nil {
			shownIDs = append(shownIDs, e.Part.Product.ProductID)
		}
		if e.Type == "message_end" {
			final = e
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if spy.searchQuery != "运动鞋" || !strings.Contains(final.Text, "这款适合通勤。") ||
		!strings.Contains(final.Text, "此前提出的“不要Nike”") || strings.Contains(final.Text, "1000.01") ||
		!slices.Equal(shownIDs, []string{"within"}) {
		t.Fatal(spy.searchQuery, final.Text, shownIDs)
	}
	var toolTrace string
	for _, tr := range spy.traces {
		if tr.Stage == "tools" && tr.EventType == toolSearchProducts {
			toolTrace = tr.MetadataJSON
			break
		}
	}
	if !strings.Contains(toolTrace, `"max_cents":100000`) || !strings.Contains(toolTrace, `"comparison_source_message_id":"shoe"`) ||
		!strings.Contains(toolTrace, "通勤穿") || !strings.Contains(toolTrace, `"product_ids":["within"]`) {
		t.Fatal("tool trace did not confirm grounded eligibility", toolTrace)
	}
}

func TestProductBudgetMultiturnRecommendation(t *testing.T) {
	r, s, run, _ := rerankInputFixture(t)
	r.replaceStoreForTest(&categoryReadToolSpy{s})
	s.products = nil
	for _, price := range []string{"500.00", "899.00", "1000.00", "1000.01"} {
		s.products = append(s.products, domain.ProductCard{ProductID: price, Name: "通勤运动鞋", CategoryID: "running", Price: price})
	}
	history := []domain.ConversationRecord{
		{MessageID: "first", UserQuery: "要500元以内运动鞋，通勤穿"},
		{MessageID: "edit", UserQuery: "改成1000元"},
	}
	for i, tc := range []struct {
		name, current string
		max           int64
		results       []string
	}{
		{"initial", history[0].UserQuery, 50000, []string{"500.00"}},
		{"edit", history[1].UserQuery, 100000, []string{"500.00", "899.00", "1000.00"}},
		{"explicit_with_invalid_history", "推荐1000元以内运动鞋，通勤穿", 100000, []string{"500.00", "899.00", "1000.00"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r.llm.http.Transport = writeToolRoundTripper(func(req *http.Request) (*http.Response, error) {
				var body struct{ Messages []ChatMessage }
				if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
					t.Fatal(err)
				}
				if len(body.Messages) == 0 || body.Messages[0].Content != productRequirementsPrompt {
					t.Fatal("unexpected model call", req.URL.Path)
				}
				facts := []productRequirementFact{
					{MessageID: "first", Field: "category", Quote: "运动鞋"},
					{MessageID: "first", Field: "scenario", Quote: "通勤穿"},
					{MessageID: run.MessageID, Field: "budget", Quote: tc.current},
				}
				if i == 2 {
					facts = append(facts, productRequirementFact{MessageID: "first", Field: "scenario", Quote: "并不存在的场景"})
				}
				result, _ := json.Marshal(productRequirementResolution{Status: "resolved", Anchor: "first", Facts: facts})
				return productProjectionResponse(string(result)), nil
			})
			ctx := withProductUserSources(t.Context(), run, domain.UserMessage{MessageID: run.MessageID, Content: tc.current}, history[:i])
			obs := rerankSearch(r, ctx, run, `{"query":"运动鞋","limit":10,"rerank_model_enabled":false,"llm_filter_enabled":false}`)
			got := slices.Clone(obs.ProductIDs)
			slices.Sort(got)
			want := slices.Clone(tc.results)
			slices.Sort(want)
			constraints, _ := obs.Result["hard_constraints"].(map[string]any)
			price, _ := constraints["price"].(*productPriceConstraint)
			trace, _ := json.Marshal(obs.Result["requirements"])
			if !slices.Equal(got, want) || price == nil || price.MaxCents == nil || *price.MaxCents != tc.max ||
				!strings.Contains(string(trace), "通勤穿") || strings.Contains(string(trace), "并不存在") {
				t.Fatal("result:", observationForModel(obs))
			}
		})
	}
}

func TestProductBudgetTargetAndTaskFocus(t *testing.T) {
	categories := (&categoryReadToolSpy{}).ProductCategoryTreeForRelevance(t.Context())
	shoe := domain.ConversationRecord{MessageID: "shoe", UserQuery: "要500元以内运动鞋，通勤穿，不要Nike"}
	ear := domain.ConversationRecord{MessageID: "ear", UserQuery: "推荐300元左右的耳机"}
	parallel := domain.ConversationRecord{MessageID: "parallel", UserQuery: "鞋预算500元以内，耳机预算300元左右"}
	for _, tc := range []struct {
		name, change, object string
		history              []domain.ConversationRecord
		wantMax, wantTarget  int64
	}{
		{"last_task", "改成1000元", "耳机", []domain.ConversationRecord{shoe, ear}, 0, 100000},
		{"explicit_task", "鞋的预算改成1000元", "运动鞋", []domain.ConversationRecord{shoe, ear}, 100000, 0},
		{"parallel_no_focus", "改成1000元", "", []domain.ConversationRecord{parallel}, 0, 0},
		{"parallel_explicit", "鞋的预算改成1000元", "鞋", []domain.ConversationRecord{parallel}, 100000, 0},
		{"bare_then_edit", "改成1000元", "运动鞋", []domain.ConversationRecord{shoe, {MessageID: "bare", UserQuery: "800元"}}, 100000, 0},
		{"explicit_new_comparison", "改成1000元左右", "运动鞋", []domain.ConversationRecord{shoe}, 0, 100000},
		{"standalone_target", "1000元", "", nil, 0, 100000},
		{"standalone_boundary", "1000元以内", "", nil, 100000, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			current := domain.UserMessage{MessageID: "edit", Content: tc.change}
			edit, object := budgetEditObject(tc.change)
			if !edit {
				t.Fatal("price edit was not recognized")
			}
			tasks := recentPreferenceTasks(tc.history, categories)
			at, choices := focusBudgetTask(tasks, tc.history, object, categories)
			if tc.name == "parallel_no_focus" {
				if at >= 0 || !slices.Equal(choices, []string{"鞋", "耳机"}) {
					t.Fatal("parallel tasks acquired an unsupported focus", at, choices)
				}
				return
			}
			resolved := productRequirementResolution{}
			if tc.object == "" {
				parseProductPrice(current.Content, current.MessageID).apply(&resolved)
			} else {
				if at < 0 || tasks[at].object != tc.object {
					t.Fatal("wrong task", at, choices)
				}
				task := tasks[at]
				resolved = productRequirementResolution{Status: "resolved", Anchor: task.anchor.MessageID, Facts: []productRequirementFact{{MessageID: current.MessageID, Field: "budget", Quote: tc.change}}}
				if err := validateProductRequirementsForTask(&resolved, domain.ProductUserSources{Current: current, History: task.history}, task); err != nil {
					t.Fatal(err, resolved)
				}
				history := append(slices.Clone(tc.history), domain.ConversationRecord{MessageID: current.MessageID, UserQuery: tc.change})
				for _, other := range recentPreferenceTasks(history, categories) {
					if other.object == task.object {
						continue
					}
					for _, h := range other.history {
						if h.MessageID == current.MessageID {
							t.Fatal("price change leaked into the other task", other.object)
						}
					}
					unchanged := productRequirementResolution{Anchor: other.anchor.MessageID}
					mergeProductPrice(&unchanged, domain.ProductUserSources{History: other.history}, nil, other)
					if other.object == "耳机" && (unchanged.TargetCents == nil || *unchanged.TargetCents != 30000 || unchanged.Budget != nil) ||
						other.object == "运动鞋" && (unchanged.Budget == nil || *unchanged.Budget.MaxCents != 50000) {
						t.Fatal("other task lost its original budget", other.object, unchanged)
					}
				}
			}
			if tc.wantMax > 0 {
				if resolved.Budget == nil || resolved.Budget.MaxCents == nil || *resolved.Budget.MaxCents != tc.wantMax || resolved.TargetCents != nil {
					t.Fatal("wrong price boundary", resolved)
				}
			} else if resolved.Budget != nil || resolved.TargetCents == nil || *resolved.TargetCents != tc.wantTarget {
				t.Fatal("wrong target price", resolved)
			}
			products := []domain.ProductCard{{ProductID: "exact", Price: "1000.00"}, {ProductID: "over", Price: "1020.00"}}
			got, _ := filterProductsByPrice(products, resolved.Budget)
			if len(got) != 1 && tc.wantMax > 0 || len(got) != 2 && tc.wantMax == 0 {
				t.Fatal("wrong eligible prices", got)
			}
		})
	}
}

func TestProductBudgetComparisonAndNonPriceNumbers(t *testing.T) {
	for _, text := range []string{"最多1000元", "不能超过1000元", "1000 元以内"} {
		price := parseProductPrice(text, "m")
		if price.bounds == nil || price.bounds.MaxCents == nil || *price.bounds.MaxCents != 100000 {
			t.Fatalf("%q: no explicit upper bound: %+v", text, price)
		}
	}
	for _, text := range []string{"要 iPhone 16 Pro", "要2双运动鞋", "42码运动鞋", "单只不超过250克"} {
		if price := parseProductPrice(text, "m"); price.status != "not_provided" {
			t.Fatalf("%q: non-price number was interpreted as budget: %+v", text, price)
		}
	}
}

func TestProductBudgetInaccurateCurrentBudgetQuoteFallback(t *testing.T) {
	newFixture := func(t *testing.T) (*Runtime, domain.AgentRun) {
		t.Helper()
		r, s, run, _ := rerankInputFixture(t)
		r.replaceStoreForTest(&categoryReadToolSpy{s})
		s.products = nil
		for _, price := range []string{"500.00", "899.00", "1000.00", "1000.01"} {
			s.products = append(s.products, domain.ProductCard{ProductID: price, Name: "通勤运动鞋", CategoryID: "running", Price: price})
		}
		return r, run
	}
	history := []domain.ConversationRecord{
		{MessageID: "first", UserQuery: "要500元以内运动鞋，通勤穿，黑色"},
		{MessageID: "edit", UserQuery: "改成1000元"},
	}

	t.Run("space_mismatch_in_current_budget_quote_uses_verbatim_cap", func(t *testing.T) {
		r, run := newFixture(t)
		r.llm.http.Transport = writeToolRoundTripper(func(req *http.Request) (*http.Response, error) {
			result, _ := json.Marshal(productRequirementResolution{
				Status: "resolved",
				Anchor: "first",
				Facts: []productRequirementFact{
					{MessageID: "first", Field: "category", Quote: "运动鞋"},
					{MessageID: "first", Field: "scenario", Quote: "通勤穿"},
					{MessageID: "first", Field: "budget", Quote: "500元以内"},
					{MessageID: run.MessageID, Field: "budget", Quote: "1000 元以内"},
				},
			})
			return productProjectionResponse(string(result)), nil
		})
		ctx := withProductUserSources(t.Context(), run, domain.UserMessage{MessageID: run.MessageID, Content: "推荐1000元以内运动鞋，通勤穿"}, history)
		obs := rerankSearch(r, ctx, run, `{"query":"运动鞋","limit":10,"rerank_model_enabled":false,"llm_filter_enabled":false}`)
		got := slices.Clone(obs.ProductIDs)
		slices.Sort(got)
		want := []string{"1000.00", "500.00", "899.00"}
		constraints, _ := obs.Result["hard_constraints"].(map[string]any)
		price, _ := constraints["price"].(*productPriceConstraint)
		trace, _ := json.Marshal(obs.Result["requirements"])
		if obs.Result["clarification_required"] == true || !slices.Equal(got, want) ||
			price == nil || price.MaxCents == nil || *price.MaxCents != 100000 ||
			!strings.Contains(string(trace), "通勤穿") || strings.Contains(string(trace), "1000 元以内") {
			t.Fatal("unexpected result:", observationForModel(obs))
		}
	})

	t.Run("selector_error_does_not_block_self_contained_current_budget", func(t *testing.T) {
		r, run := newFixture(t)
		r.llm.http.Transport = writeToolRoundTripper(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusServiceUnavailable, Body: io.NopCloser(strings.NewReader("unavailable"))}, nil
		})
		ctx := withProductUserSources(t.Context(), run, domain.UserMessage{MessageID: run.MessageID, Content: "推荐1000元以内运动鞋，通勤穿"}, history)
		obs := rerankSearch(r, ctx, run, `{"query":"运动鞋","limit":10,"rerank_model_enabled":false,"llm_filter_enabled":false}`)
		got := slices.Clone(obs.ProductIDs)
		slices.Sort(got)
		want := []string{"1000.00", "500.00", "899.00"}
		constraints, _ := obs.Result["hard_constraints"].(map[string]any)
		price, _ := constraints["price"].(*productPriceConstraint)
		if obs.Result["clarification_required"] == true || !slices.Equal(got, want) ||
			price == nil || price.MaxCents == nil || *price.MaxCents != 100000 {
			t.Fatal("unexpected result:", observationForModel(obs))
		}
	})

	for _, tc := range []struct {
		name    string
		current string
		facts   func(currentID string) []productRequirementFact
	}{
		{
			name:    "amendment_with_bad_quote_continues",
			current: "改成1000元",
			facts: func(id string) []productRequirementFact {
				return []productRequirementFact{
					{MessageID: "first", Field: "category", Quote: "运动鞋"},
					{MessageID: id, Field: "budget", Quote: "改成 1000 元"},
				}
			},
		},
		{
			name:    "followup_with_bad_history_quote_continues",
			current: "换一款，其他要求不变",
			facts: func(string) []productRequirementFact {
				return []productRequirementFact{
					{MessageID: "first", Field: "budget", Quote: "500 元以内"},
				}
			},
		},
		{
			name:    "non_budget_current_correction_bad_quote_continues",
			current: "推荐1000元以内运动鞋，颜色改成白色",
			facts: func(id string) []productRequirementFact {
				return []productRequirementFact{
					{MessageID: "first", Field: "color", Quote: "黑色"},
					{MessageID: id, Field: "budget", Quote: "1000元以内"},
					{MessageID: id, Field: "color", Quote: "颜色改成 白色"},
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, run := newFixture(t)
			r.llm.http.Transport = writeToolRoundTripper(func(*http.Request) (*http.Response, error) {
				result, _ := json.Marshal(productRequirementResolution{
					Status: "resolved",
					Anchor: "first",
					Facts:  tc.facts(run.MessageID),
				})
				return productProjectionResponse(string(result)), nil
			})
			ctx := withProductUserSources(t.Context(), run, domain.UserMessage{MessageID: run.MessageID, Content: tc.current}, history[:1])
			obs := rerankSearch(r, ctx, run, `{"query":"运动鞋","limit":10,"rerank_model_enabled":false,"llm_filter_enabled":false}`)
			if !obs.OK || obs.Result["clarification_required"] == true || len(obs.ProductIDs) == 0 {
				t.Fatal("expected a usable search:", observationForModel(obs))
			}
		})
	}
}

func TestProductOutfitBudgetEditKeepsEarlierRecallAfterInvalidQuote(t *testing.T) {
	r, spy, run, _ := preferenceFixture(t, "")
	store := budgetStreamStore{&preferenceStreamStore{preferenceTestStore: spy, history: []domain.ConversationRecord{
		{MessageID: "outfit", RunID: "outfit-run", UserQuery: "预算1000，衣服+裤子+鞋子"},
	}}}
	r.replaceStoreForTest(store)
	spy.recallSet = true
	spy.products = []domain.ProductCard{
		{ProductID: "shoe1", Name: "通勤运动鞋", CategoryID: "running", Price: "300.00"},
		{ProductID: "shoe2", Name: "轻便运动鞋", CategoryID: "running", Price: "320.00"},
		{ProductID: "shoe3", Name: "缓震运动鞋", CategoryID: "running", Price: "350.00"},
		{ProductID: "shoe4", Name: "白色运动鞋", CategoryID: "running", Price: "380.00"},
		{ProductID: "shoe5", Name: "黑色运动鞋", CategoryID: "running", Price: "420.00"},
		{ProductID: "shirt", Name: "棉质上衣", Price: "299.00"},
	}
	for _, name := range []string{"agent.followups_enabled", "memory.summary_enabled"} {
		_, _ = r.configs.Upsert(t.Context(), domain.AppConfigInput{ConfigKey: name, ConfigValue: "false"})
	}
	var steps, selections int
	const answer = "预算调整为2000元后，可以先看这五双运动鞋和这件上衣。"
	r.llm.http.Transport = writeToolRoundTripper(func(req *http.Request) (*http.Response, error) {
		var body struct {
			Messages []ChatMessage
			Stream   bool
		}
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			return nil, err
		}
		if body.Messages[0].Content == productRequirementsPrompt {
			selections++
			if selections == 1 {
				return productProjectionResponse(`{"status":"resolved","task_anchor_message_id":"outfit","facts":[{"source_message_id":"outfit","field":"category","quote":"鞋子"}]}`), nil
			}
			return productProjectionResponse(`{"status":"resolved","task_anchor_message_id":"outfit","facts":[{"source_message_id":"outfit","field":"category","quote":"上衣"}]}`), nil
		}
		if !body.Stream {
			return productProjectionResponse(`{"route":"guide","intent":"category_shop_complex","level":"P4","has_relevant_memory":false}`), nil
		}
		steps++
		switch steps {
		case 1:
			if !strings.Contains(body.Messages[1].Content, "预算1000，衣服+裤子+鞋子") {
				t.Errorf("original outfit request missing from answer context: %q", body.Messages[1].Content)
			}
			spy.recall = spy.products[:5]
			return readModelResponse(answerSearchCall("运动鞋")), nil
		case 2:
			spy.recall = spy.products[5:]
			return readModelResponse(answerSearchCall("上衣")), nil
		default:
			last := body.Messages[len(body.Messages)-1].Content
			if !strings.Contains(last, `"status":"history_unresolved"`) || strings.Contains(last, `"price_target_cents"`) || strings.Contains(last, `"hard_constraints"`) {
				t.Errorf("unverified shared budget became a unit price: %s", last)
			}
			return readModelResponse("<final>" + answer + "<item>shoe1</item><item>shoe2</item><item>shoe3</item><item>shoe4</item><item>shoe5</item><item>shirt</item></final>"), nil
		}
	})
	var events []domain.SSEEvent
	var cards []string
	err := r.Stream(t.Context(), run, domain.UserMessage{MessageID: run.MessageID, AccountID: run.AccountID, SessionID: run.SessionID, Content: "预算改为2000"}, func(e domain.SSEEvent) error {
		events = append(events, e)
		if e.Part != nil && e.Part.Type == "product_card" {
			cards = append(cards, e.Part.Product.ProductID)
		}
		return nil
	})
	text, content, _ := preferenceEventChannels(events)
	end := events[len(events)-1]
	if err != nil || selections != 2 || steps != 3 || end.Type != "message_end" || end.Text != answer || text != answer || content != answer ||
		!slices.Equal(cards, []string{"shoe1", "shoe2", "shoe3", "shoe4", "shoe5", "shirt"}) {
		t.Fatal(err, steps, selections, cards, end, text, content)
	}
}
