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

type answerGuardRecallSpy struct {
	*readToolSpy
	queries    []string
	recall     map[string][]domain.ProductCard
	brands     []string
	categories []domain.Category
}

func (s *answerGuardRecallSpy) SearchProductsChecked(_ context.Context, query string, _ int) ([]domain.ProductCard, error) {
	s.queries = append(s.queries, query)
	return s.recall[query], nil
}

func (s *answerGuardRecallSpy) ProductBrandLabels(context.Context, []string) ([]string, error) {
	return s.brands, nil
}

func (s *answerGuardRecallSpy) ProductCategoryTreeForRelevance(context.Context) []domain.Category {
	return s.categories
}

func (s *answerGuardRecallSpy) GetProduct(_ context.Context, id string) (domain.ProductDetail, bool) {
	for _, list := range s.recall {
		for _, p := range list {
			if p.ProductID == id {
				return domain.ProductDetail{ProductCard: p}, true
			}
		}
	}
	return domain.ProductDetail{}, false
}

func TestReactAnswerGuardPreservesProseAfterEmptyFirstSearchOutsideFixedScope(t *testing.T) {
	r, base, run, _ := rerankInputFixture(t)
	spy := &answerGuardRecallSpy{
		readToolSpy: base,
		recall: map[string][]domain.ProductCard{
			"裤子": {},
			"休闲裤": {
				{ProductID: "p_pants1", Name: "直筒修身休闲裤", Brand: "优衣库", Price: "299.00", StockStatus: "in_stock"},
				{ProductID: "p_pants2", Name: "宽松透气通勤休闲裤", Brand: "无印良品", Price: "399.00", StockStatus: "in_stock"},
			},
		},
	}
	r.replaceStoreForTest(spy)
	steps := 0
	r.llm.http.Transport = writeToolRoundTripper(func(req *http.Request) (*http.Response, error) {
		steps++
		switch steps {
		case 1:
			return readModelResponse(`{"type":"tool_call","tool":"search_products","arguments":{"query":"裤子","max_price":500,"rerank_model_enabled":false,"llm_filter_enabled":false}}`), nil
		case 2:
			return readModelResponse(`{"type":"tool_call","tool":"search_products","arguments":{"query":"休闲裤","max_price":500,"rerank_model_enabled":false,"llm_filter_enabled":false}}`), nil
		default:
			return readModelResponse(`<final>为你挑了两款500元以内的休闲裤：第一款直筒修身显腿长<item>p_pants1</item>，第二款宽松透气适合通勤<item>p_pants2</item>。</final>`), nil
		}
	})
	ctx := withProductUserSources(t.Context(), run, domain.UserMessage{MessageID: run.MessageID, Content: "推荐500元以内的裤子"}, nil)
	var textDelta, contentDelta strings.Builder
	var shownIDs []string
	result, err := r.runReactAgent(ctx, run, readToolPlan(toolSearchProducts), "推荐500元以内的裤子", nil, func(e domain.SSEEvent) error {
		if e.Type == "text_delta" {
			textDelta.WriteString(e.Delta)
		}
		if e.Type == "content_delta" && e.Part != nil {
			if e.Part.Type == "text" {
				contentDelta.WriteString(e.Part.Content)
			}
			if e.Part.Type == "product_card" && e.Part.Product != nil {
				shownIDs = append(shownIDs, e.Part.Product.ProductID)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Observations) != 2 || result.Observations[1].Result["recommendation_search"] != nil {
		t.Fatalf("expected non-fixed-scope search without recommendation_search, got %+v", result.Observations)
	}
	wantProse := "为你挑了两款500元以内的休闲裤：第一款直筒修身显腿长，第二款宽松透气适合通勤。"
	if result.LastText != wantProse || textDelta.String() != wantProse || contentDelta.String() != wantProse {
		t.Fatalf("prose was unexpectedly replaced or diverged:\nlast=%q\ntext=%q\ncontent=%q", result.LastText, textDelta.String(), contentDelta.String())
	}
	if strings.Contains(result.LastText, "本次没有建立硬性排除条件") || strings.Contains(result.LastText, "当前候选：") {
		t.Fatalf("template leaked into valid recommendation answer: %q", result.LastText)
	}
	if !slices.Equal(shownIDs, []string{"p_pants1", "p_pants2"}) {
		t.Fatalf("expected product cards [p_pants1 p_pants2], got %v", shownIDs)
	}
}

func TestReactAnswerGuardPreservesProseAndAppendsExclusionNoticeWithCardWhitelist(t *testing.T) {
	r, base, run, _ := rerankInputFixture(t)
	excluded := []domain.ProductCard{
		{ProductID: "p_airpods", Name: "AirPods", Brand: "Apple 苹果", CategoryID: "headphones", Price: "1299.00"},
		{ProductID: "p_charger", Name: "苹果充电器", Brand: "Apple 苹果", CategoryID: "accessories", Price: "149.00"},
		{ProductID: "p_case", Name: "苹果保护壳", Brand: "Apple 苹果", CategoryID: "accessories", Price: "399.00"},
		{ProductID: "p_apple_over", Name: "苹果手机高配版", Brand: "Apple 苹果", CategoryID: "phone", Price: "8999.00"},
	}
	for i := 1; i <= 6; i++ {
		excluded = append(excluded, domain.ProductCard{
			ProductID: fmt.Sprintf("p_apple_%d", i), Name: fmt.Sprintf("苹果手机第%d款", i),
			Brand: "Apple 苹果", CategoryID: "phone", Price: "6000.00",
		})
	}
	recalled := append(slices.Clone(excluded),
		domain.ProductCard{ProductID: "p_huawei", Name: "华为手机旗舰版", Brand: "Huawei 华为", CategoryID: "phone", Price: "4599.00", StockStatus: "in_stock"},
		domain.ProductCard{ProductID: "p_xiaomi", Name: "小米手机性能版", Brand: "Xiaomi 小米", CategoryID: "phone", Price: "3999.00", StockStatus: "in_stock"},
		domain.ProductCard{ProductID: "p_over", Name: "华为手机尊享版", Brand: "Huawei 华为", CategoryID: "phone", Price: "6999.00", StockStatus: "in_stock"},
	)
	spy := &answerGuardRecallSpy{
		readToolSpy: base,
		brands:      []string{"Apple 苹果", "Huawei 华为", "Xiaomi 小米"},
		recall:      map[string][]domain.ProductCard{"手机": recalled},
		categories: []domain.Category{
			{CategoryID: "phone", Name: "手机"},
			{CategoryID: "headphones", Name: "耳机"},
			{CategoryID: "accessories", Name: "手机配件"},
		},
	}
	r.replaceStoreForTest(spy)
	steps := 0
	r.llm.http.Transport = writeToolRoundTripper(func(req *http.Request) (*http.Response, error) {
		steps++
		if steps == 1 {
			return readModelResponse(`{"type":"tool_call","tool":"search_products","arguments":{"query":"手机","max_price":6000,"negative":{"brands":["苹果"]},"rerank_model_enabled":false,"llm_filter_enabled":false}}`), nil
		}
		return readModelResponse(`<final>推荐这两款6000元以内的高性价比手机：华为拍照稳<item>p_huawei</item><item>p_apple_1</item><item>p_apple_over</item><item>p_airpods</item>，小米续航强<item>p_xiaomi</item><item>p_over</item>。</final>`), nil
	})
	query := "推荐6000元以内的手机，不要苹果"
	ctx := withProductUserSources(t.Context(), run, domain.UserMessage{MessageID: run.MessageID, Content: query}, nil)
	var textDelta, contentDelta strings.Builder
	var shownIDs []string
	result, err := r.runReactAgent(ctx, run, readToolPlan(toolSearchProducts), query, nil, func(e domain.SSEEvent) error {
		if e.Type == "text_delta" {
			textDelta.WriteString(e.Delta)
		}
		if e.Type == "content_delta" && e.Part != nil {
			if e.Part.Type == "text" {
				contentDelta.WriteString(e.Part.Content)
			}
			if e.Part.Type == "product_card" && e.Part.Product != nil {
				shownIDs = append(shownIDs, e.Part.Product.ProductID)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(result.LastText, "华为拍照稳") || !strings.Contains(result.LastText, "小米续航强") {
		t.Fatalf("model recommendation prose was lost: %q", result.LastText)
	}
	if !strings.Contains(result.LastText, "品牌“苹果”") {
		t.Fatalf("missing backend exclusion notice: %q", result.LastText)
	}
	if textDelta.String() != result.LastText || contentDelta.String() != result.LastText {
		t.Fatalf("channels diverged: text=%q content=%q last=%q", textDelta.String(), contentDelta.String(), result.LastText)
	}
	if !slices.Equal(shownIDs, []string{"p_huawei", "p_xiaomi"}) {
		t.Fatalf("excluded or over-budget cards were not filtered: %v", shownIDs)
	}
	if !slices.Equal(result.ProductIDs, shownIDs) {
		t.Fatalf("unexpected allowlist: %v", result.ProductIDs)
	}
	for _, product := range excluded[:4] {
		if strings.Contains(result.LastText, product.Name) {
			t.Fatalf("out-of-scope product was disclosed: %s", result.LastText)
		}
	}
	for _, product := range excluded[4:9] {
		if !strings.Contains(result.LastText, product.Name) {
			t.Fatalf("eligible product was omitted: %s", result.LastText)
		}
	}
	if strings.Contains(result.LastText, excluded[9].Name) || !strings.Contains(result.LastText, "（其余 1 款略，共 6 款）") {
		t.Fatalf("incorrect disclosure limit: %s", result.LastText)
	}

	for _, observation := range result.Observations {
		if observation.Result["excluded_count"] != len(excluded) || len(observation.excludedProducts) != 6 {
			t.Fatal(observationForModel(observation), observation.excludedProducts)
		}
	}
	spy.recall["手机"] = excluded
	observation := r.toolSearchProducts(ctx, run, json.RawMessage(`{"query":"手机","max_price":6000,"negative":{"brands":["苹果"]},"rerank_model_enabled":false,"llm_filter_enabled":false}`))
	if observation.Result["result_kind"] != "user_excluded_all" || observation.Result["excluded_count"] != len(excluded) ||
		!slices.Equal(observation.DroppedProductIDs, productCardIDs(excluded)) || len(observation.excludedProducts) != 6 {
		t.Fatal(observationForModel(observation), observation.excludedProducts)
	}
}

func TestReactDoesNotAppendDuplicateExclusionNotice(t *testing.T) {
	r, base, run, _ := rerankInputFixture(t)
	r.replaceStoreForTest(&answerGuardRecallSpy{
		readToolSpy: base,
		brands:      []string{"Apple 苹果"},
		recall: map[string][]domain.ProductCard{
			"手机": {
				{ProductID: "p_apple", Name: "苹果手机", Brand: "Apple 苹果", Price: "4999.00"},
				{ProductID: "p_other", Name: "华为手机", Brand: "华为", Price: "3999.00"},
			},
		},
	})
	steps := 0
	const modelText = "可以看看这款华为手机。\n\n以下商品因您的选购条件未列入主推：\n- 苹果手机，标价 ¥4999.00（品牌“苹果”）"
	r.llm.http.Transport = writeToolRoundTripper(func(*http.Request) (*http.Response, error) {
		steps++
		if steps == 1 {
			return readModelResponse(`{"type":"tool_call","tool":"search_products","arguments":{"query":"手机","negative":{"brands":["苹果"]},"rerank_model_enabled":false,"llm_filter_enabled":false}}`), nil
		}
		return readModelResponse("<final>" + modelText + "</final>"), nil
	})
	const query = "再换几款手机看看"
	ctx := withProductUserSources(t.Context(), run, domain.UserMessage{MessageID: run.MessageID, Content: query},
		[]domain.ConversationRecord{{MessageID: "previous", UserQuery: "推荐手机，不要苹果"}})
	var events []domain.SSEEvent
	result, err := r.runReactAgent(ctx, run, readToolPlan(toolSearchProducts), query, nil, func(e domain.SSEEvent) error {
		events = append(events, e)
		return nil
	})
	text, content, _ := preferenceEventChannels(events)
	if err != nil || len(result.Observations) != 1 || len(result.Observations[0].excludedProducts) != 1 ||
		result.LastText != modelText || text != modelText || content != modelText {
		t.Fatal(err, result, text, content)
	}
}

func TestReactKeepsModelAnswerWhenProductSearchIsEmpty(t *testing.T) {
	for _, tc := range []struct {
		query, search, prose, kind string
		products                   []domain.ProductCard
	}{
		{"推荐外套", "外套", "暂时没找到外套，可以帮你看看卫衣。", "recall_empty", nil},
		{"推荐袜子", "袜子", "这次没搜到袜子。", "recall_empty", nil},
		{"推荐500元以内运动鞋", "运动鞋", "这次没有找到500元以内的运动鞋。如果预算有弹性，可以再看看其他款。", "hard_constraints_no_match",
			[]domain.ProductCard{{ProductID: "over", Name: "运动鞋", Price: "501.00"}}},
	} {
		t.Run(tc.kind+"_"+tc.search, func(t *testing.T) {
			r, base, run, _ := rerankInputFixture(t)
			r.replaceStoreForTest(&answerGuardRecallSpy{readToolSpy: base, recall: map[string][]domain.ProductCard{tc.search: tc.products}})
			steps := 0
			r.llm.http.Transport = writeToolRoundTripper(func(*http.Request) (*http.Response, error) {
				steps++
				if steps == 1 {
					if tc.kind == "hard_constraints_no_match" {
						return readModelResponse(`{"type":"tool_call","tool":"search_products","arguments":{"query":"运动鞋","max_price":500}}`), nil
					}
					return readModelResponse(answerSearchCall(tc.search)), nil
				}
				return readModelResponse("<final>" + tc.prose + "<item>over</item><item>invented</item></final>"), nil
			})
			ctx := withProductUserSources(t.Context(), run, domain.UserMessage{MessageID: run.MessageID, Content: tc.query}, nil)
			var events []domain.SSEEvent
			result, err := r.runReactAgent(ctx, run, readToolPlan(toolSearchProducts), tc.query, nil, func(e domain.SSEEvent) error {
				events = append(events, e)
				if e.Part != nil && e.Part.Type == "product_card" {
					t.Fatal("ineligible card", e.Part)
				}
				return nil
			})
			text, content, _ := preferenceEventChannels(events)
			if err != nil || steps != 2 || len(result.Observations) != 1 || result.Observations[0].Result["result_kind"] != tc.kind ||
				len(result.ProductIDs) != 0 || result.LastText != tc.prose || text != tc.prose || content != tc.prose {
				t.Fatal(err, steps, result, text, content)
			}
		})
	}
}

func answerSearchCall(query string) string {
	payload, _ := json.Marshal(map[string]any{
		"type": "tool_call", "tool": toolSearchProducts,
		"arguments": map[string]any{"query": query, "rerank_model_enabled": false, "llm_filter_enabled": false},
	})
	return string(payload)
}

func TestReactSearchProductValidationErrorDoesNotConsumeBudget(t *testing.T) {
	t.Run("typo_does_not_burn_second_search", func(t *testing.T) {
		r, base, run, _ := rerankInputFixture(t)
		spy := &answerGuardRecallSpy{
			readToolSpy: base,
			recall: map[string][]domain.ProductCard{
				"裤子":  {},
				"休闲裤": {{ProductID: "p_pants1", Name: "直筒休闲裤", Brand: "优衣库", Price: "259.00", StockStatus: "in_stock"}},
			},
		}
		r.replaceStoreForTest(spy)
		steps := 0
		r.llm.http.Transport = writeToolRoundTripper(func(req *http.Request) (*http.Response, error) {
			steps++
			switch steps {
			case 1:
				return readModelResponse(`{"type":"tool_call","tool":"search_products","arguments":{"query":"裤子","rerank_model_enabled":false,"llm_filter_enabled":false}}`), nil
			case 2:
				// Deliberate schema typo: "category" instead of "categories".
				return readModelResponse(`{"type":"tool_call","tool":"search_products","arguments":{"query":"休闲裤","constraints":{"category":["男装"]},"rerank_model_enabled":false,"llm_filter_enabled":false}}`), nil
			case 3:
				// Fixed schema field "categories": should still be allowed as the 2nd valid search.
				return readModelResponse(`{"type":"tool_call","tool":"search_products","arguments":{"query":"休闲裤","constraints":{"categories":["男装"]},"rerank_model_enabled":false,"llm_filter_enabled":false}}`), nil
			default:
				return readModelResponse(`<final>这款直筒休闲裤259元，版型利落很好搭。<item>p_pants1</item></final>`), nil
			}
		})
		query := "推荐500元以内的裤子"
		ctx := withProductUserSources(t.Context(), run, domain.UserMessage{MessageID: run.MessageID, Content: query}, nil)
		var shownIDs []string
		result, err := r.runReactAgent(ctx, run, readToolPlan(toolSearchProducts), query, nil, func(e domain.SSEEvent) error {
			if e.Type == "content_delta" && e.Part != nil && e.Part.Type == "product_card" && e.Part.Product != nil {
				shownIDs = append(shownIDs, e.Part.Product.ProductID)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if steps != 4 || result.Generation.TerminationReason != "final_complete" {
			t.Fatalf("expected 4 steps with final_complete, got steps=%d reason=%q", steps, result.Generation.TerminationReason)
		}
		if !slices.Equal(spy.queries, []string{"裤子", "休闲裤"}) {
			t.Fatalf("expected 2 real store searches, got %v", spy.queries)
		}
		if len(result.Observations) != 3 || !result.Observations[0].OK || result.Observations[1].OK || result.Observations[1].Error == nil || !result.Observations[2].OK {
			t.Fatalf("unexpected observations: %+v", result.Observations)
		}
		if !slices.Equal(shownIDs, []string{"p_pants1"}) || !strings.Contains(result.LastText, "版型利落很好搭") {
			t.Fatalf("unexpected result: ids=%v last=%q", shownIDs, result.LastText)
		}
	})

}

func TestReactProductSearchBudgetAllowsOutfitAndRetry(t *testing.T) {
	r, base, run, _ := rerankInputFixture(t)
	spy := &answerGuardRecallSpy{readToolSpy: base, recall: map[string][]domain.ProductCard{
		"卫衣":  {{ProductID: "top", Name: "棉质卫衣", Price: "299.00"}},
		"休闲裤": {{ProductID: "pants", Name: "直筒休闲裤", Price: "259.00"}},
		"运动鞋": {{ProductID: "shoes", Name: "轻便运动鞋", Price: "399.00"}},
		"跑步鞋": {{ProductID: "running", Name: "缓震跑步鞋", Price: "499.00"}},
	}}
	r.replaceStoreForTest(spy)
	queries := []string{"衣服", "卫衣", "休闲裤", "运动鞋", "跑步鞋", "帆布鞋"}
	steps := 0
	const prose = "搭配可以选棉质卫衣、直筒休闲裤和轻便运动鞋。"
	r.llm.http.Transport = writeToolRoundTripper(func(req *http.Request) (*http.Response, error) {
		steps++
		if steps <= len(queries) {
			return readModelResponse(answerSearchCall(queries[steps-1])), nil
		}
		var body struct{ Messages []ChatMessage }
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if last := body.Messages[len(body.Messages)-1].Content; !strings.Contains(last, "原因=search_budget") {
			t.Fatal("reserved final prompt missing", last)
		}
		return readModelResponse("<final>" + prose + "<item>top</item><item>pants</item><item>shoes</item></final>"), nil
	})
	query := "推荐衣服+裤子+鞋子组合"
	ctx := withProductUserSources(t.Context(), run, domain.UserMessage{MessageID: run.MessageID, Content: query}, nil)
	var cards []string
	result, err := r.runReactAgent(ctx, run, readToolPlan(toolSearchProducts), query, nil, func(e domain.SSEEvent) error {
		if e.Part != nil && e.Part.Type == "product_card" {
			cards = append(cards, e.Part.Product.ProductID)
		}
		return nil
	})
	if err != nil || steps != 7 || !slices.Equal(spy.queries, queries[:5]) ||
		!slices.Equal(cards, []string{"top", "pants", "shoes"}) || result.LastText != prose ||
		result.Generation.TerminationReason != "search_budget_finalized" {
		t.Fatal(err, steps, spy.queries, cards, result)
	}
}

func TestReactDoesNotFlushPartialFinalCloseTag(t *testing.T) {
	r, _, run, _ := rerankInputFixture(t)
	const want = "这次暂时没搜到合适的外套。"
	r.llm.http.Transport = writeToolRoundTripper(func(*http.Request) (*http.Response, error) {
		return readModelResponse("<final>" + want + "</fi"), nil
	})
	var events []domain.SSEEvent
	result, err := r.streamReactStep(t.Context(), run, readToolPlan(toolSearchProducts), 1, nil, nil, func(e domain.SSEEvent) error {
		events = append(events, e)
		return nil
	})
	text, content, _ := preferenceEventChannels(events)
	if generationCode(err) != "final_tag_unclosed" || result.FinalText != want || text != want || content != want {
		t.Fatal(err, result, text, content)
	}
}

func TestReactFallsBackForWhitespaceOnlyAnswer(t *testing.T) {
	r, _, run, _ := rerankInputFixture(t)
	r.llm.http.Transport = writeToolRoundTripper(func(*http.Request) (*http.Response, error) {
		return readModelResponse("<final> \n\t  </final>"), nil
	})
	var events []domain.SSEEvent
	result, err := r.runReactAgent(t.Context(), run, readToolPlan(toolSearchProducts), "推荐袜子", nil, func(e domain.SSEEvent) error {
		events = append(events, e)
		return nil
	})
	text, content, _ := preferenceEventChannels(events)
	if err != nil || !result.Generation.FallbackUsed || text != safeGenerationFallback || content != text || result.LastText != text {
		t.Fatal(err, result, text, content)
	}
}

func TestReactFinalReservedProtocolTolerance(t *testing.T) {
	runSearchBudgetScenario := func(t *testing.T, query string, searchQueries []string, maxPrice int, brands []string, recall map[string][]domain.ProductCard, reservedRaw string) (reactRunResult, string, string, []string, error) {
		t.Helper()
		r, base, run, _ := rerankInputFixture(t)
		spy := &answerGuardRecallSpy{readToolSpy: base, brands: brands, recall: recall}
		r.replaceStoreForTest(spy)
		steps := 0
		r.llm.http.Transport = writeToolRoundTripper(func(req *http.Request) (*http.Response, error) {
			steps++
			if steps <= len(searchQueries) {
				args := map[string]any{
					"query":                searchQueries[steps-1],
					"max_price":            maxPrice,
					"rerank_model_enabled": false,
					"llm_filter_enabled":   false,
				}
				if len(brands) > 0 {
					args["negative"] = map[string][]string{"brands": {"苹果"}}
				}
				payload, _ := json.Marshal(map[string]any{"type": "tool_call", "tool": toolSearchProducts, "arguments": args})
				return readModelResponse(string(payload)), nil
			}
			// Verify we are indeed in react.final_reserved.
			var body struct {
				Messages []ChatMessage `json:"messages"`
			}
			if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			last := body.Messages[len(body.Messages)-1].Content
			if !strings.Contains(last, "原因=no_new_related_evidence") {
				t.Fatalf("expected convergence finalization prompt, got %q", last)
			}
			return readModelResponse(reservedRaw), nil
		})
		ctx := withProductUserSources(t.Context(), run, domain.UserMessage{MessageID: run.MessageID, Content: query}, nil)
		var textDelta, contentDelta strings.Builder
		var shownIDs []string
		res, err := r.runReactAgent(ctx, run, readToolPlan(toolSearchProducts), query, nil, func(e domain.SSEEvent) error {
			if e.Type == "text_delta" {
				textDelta.WriteString(e.Delta)
			}
			if e.Type == "content_delta" && e.Part != nil {
				if e.Part.Type == "text" {
					contentDelta.WriteString(e.Part.Content)
				}
				if e.Part.Type == "product_card" && e.Part.Product != nil {
					shownIDs = append(shownIDs, e.Part.Product.ProductID)
				}
			}
			return nil
		})
		return res, textDelta.String(), contentDelta.String(), shownIDs, err
	}

	pantsQueries := []string{"休闲裤", "直筒裤", "运动裤", "长裤"}
	baseRecall := map[string][]domain.ProductCard{
		"休闲裤": {{ProductID: "p_ok", Name: "直筒休闲裤", Brand: "优衣库", Price: "259.00", StockStatus: "in_stock"}},
		"直筒裤": {{ProductID: "p_ok2", Name: "宽松休闲裤", Brand: "无印良品", Price: "299.00", StockStatus: "in_stock"}},
	}

	t.Run("missing_final_tag_chinese_prose_with_item_filter", func(t *testing.T) {
		res, text, content, cards, err := runSearchBudgetScenario(
			t, "推荐500元以内的裤子", pantsQueries, 500, nil, baseRecall,
			`根据已查到的商品，为你推荐这款直筒休闲裤，通勤百搭。<item>p_ok</item><item>p_forged</item>`,
		)
		if err != nil {
			t.Fatal(err)
		}
		want := "根据已查到的商品，为你推荐这款直筒休闲裤，通勤百搭。"
		if res.LastText != want || text != want || content != want {
			t.Fatalf("unexpected text: last=%q text=%q content=%q", res.LastText, text, content)
		}
		if res.Generation.GenerationStatus != "success" || res.Generation.TerminationReason != "no_new_related_evidence_finalized" {
			t.Fatalf("unexpected generation: %+v", res.Generation)
		}
		if !slices.Equal(cards, []string{"p_ok"}) {
			t.Fatalf("item whitelist filter did not run on salvaged output: %v", cards)
		}
	})

	t.Run("unclosed_final_tag_chinese_prose_with_item_filter", func(t *testing.T) {
		res, text, content, cards, err := runSearchBudgetScenario(
			t, "推荐500元以内的裤子", pantsQueries, 500, nil, baseRecall,
			`<final>为您精选这款宽松休闲裤，面料透气。<item>p_ok2</item><item>p_forged</item>`,
		)
		if err != nil {
			t.Fatal(err)
		}
		want := "为您精选这款宽松休闲裤，面料透气。"
		if res.LastText != want || text != want || content != want {
			t.Fatalf("unexpected text (check duplication): last=%q text=%q content=%q", res.LastText, text, content)
		}
		if res.Generation.GenerationStatus != "success" || res.Generation.TerminationReason != "no_new_related_evidence_finalized" {
			t.Fatalf("unexpected generation: %+v", res.Generation)
		}
		if !slices.Equal(cards, []string{"p_ok2"}) {
			t.Fatalf("item whitelist filter did not run on unclosed final output: %v", cards)
		}
	})

	t.Run("missing_final_tag_still_applies_preference_guard", func(t *testing.T) {
		phoneRecall := map[string][]domain.ProductCard{
			"手机": {
				{ProductID: "p_apple", Name: "苹果手机", Brand: "Apple 苹果", Price: "4999.00", StockStatus: "in_stock"},
				{ProductID: "p_huawei", Name: "华为手机", Brand: "Huawei 华为", Price: "4599.00", StockStatus: "in_stock"},
			},
			"华为 手机": {
				{ProductID: "p_xiaomi", Name: "小米手机", Brand: "Xiaomi 小米", Price: "3999.00", StockStatus: "in_stock"},
			},
		}
		res, text, content, cards, err := runSearchBudgetScenario(
			t, "推荐6000元以内的手机，不要苹果", []string{"手机", "华为 手机", "小米 手机", "安卓 手机"}, 6000, []string{"Apple 苹果", "Huawei 华为", "Xiaomi 小米"}, phoneRecall,
			`避开苹果后推荐华为手机，续航和拍照均衡。<item>p_huawei</item><item>p_apple</item>`,
		)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(res.LastText, "避开苹果后推荐华为手机") || !strings.Contains(res.LastText, "品牌“苹果”") {
			t.Fatalf("preference guard notice missing: %q", res.LastText)
		}
		if text != res.LastText || content != res.LastText || !slices.Equal(cards, []string{"p_huawei"}) {
			t.Fatalf("channels or cards invalid: text=%q content=%q cards=%v", text, content, cards)
		}
	})

	t.Run("tool_call_json_still_returns_final_protocol_error", func(t *testing.T) {
		_, _, _, _, err := runSearchBudgetScenario(
			t, "推荐500元以内的裤子", pantsQueries, 500, nil, baseRecall,
			`{"type":"tool_call","tool":"search_products","arguments":{"query":"运动裤"}}`,
		)
		if err == nil || generationCode(err) != "final_protocol_error" {
			t.Fatalf("expected final_protocol_error, got %v", err)
		}
	})

	t.Run("skill_call_json_still_returns_final_protocol_error", func(t *testing.T) {
		_, _, _, _, err := runSearchBudgetScenario(
			t, "推荐500元以内的裤子", pantsQueries, 500, nil, baseRecall,
			`{"type":"skill_call","skill":"open_cart"}`,
		)
		if err == nil || generationCode(err) != "final_protocol_error" {
			t.Fatalf("expected final_protocol_error, got %v", err)
		}
	})

	t.Run("empty_output_still_returns_final_protocol_error", func(t *testing.T) {
		_, _, _, _, err := runSearchBudgetScenario(
			t, "推荐500元以内的裤子", pantsQueries, 500, nil, baseRecall,
			"   \n\t  ",
		)
		if err == nil || generationCode(err) != "final_protocol_error" {
			t.Fatalf("expected final_protocol_error, got %v", err)
		}
	})
}

func TestReactPriceFilterRevokesPreviouslyAllowedCard(t *testing.T) {
	r, s, run, _ := rerankInputFixture(t)
	s.products = []domain.ProductCard{{ProductID: "p_over", Name: "轻便运动鞋", Price: "500.01"}}
	steps := 0
	r.llm.http.Transport = writeToolRoundTripper(func(*http.Request) (*http.Response, error) {
		steps++
		switch steps {
		case 1:
			return readModelResponse(answerSearchCall("运动鞋")), nil
		case 2:
			return readModelResponse(`{"type":"tool_call","tool":"search_products","arguments":{"query":"轻便运动鞋","max_price":500,"rerank_model_enabled":false,"llm_filter_enabled":false}}`), nil
		default:
			return readModelResponse("<final>这次没找到符合预算的运动鞋。<item>p_over</item></final>"), nil
		}
	})
	result, err := r.runReactAgent(t.Context(), run, readToolPlan(toolSearchProducts), "想看看轻便运动鞋", nil, func(e domain.SSEEvent) error {
		if e.Part != nil && e.Part.Type == "product_card" {
			t.Fatal("attached price-filtered product", e.Part)
		}
		return nil
	})
	if err != nil || steps != 3 || len(result.Observations) != 2 ||
		!slices.Equal(result.Observations[0].ProductIDs, []string{"p_over"}) ||
		result.Observations[1].Result["result_kind"] != "hard_constraints_no_match" || len(result.ProductIDs) != 0 {
		t.Fatal(err, steps, result)
	}
}
