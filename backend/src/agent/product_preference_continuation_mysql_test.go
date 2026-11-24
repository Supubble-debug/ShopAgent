package agent

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/LYP-leo/xzxg-shop/backend/internal/contexttest"
	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

func TestModelDrivenProductPreferenceRuntimeMySQL(t *testing.T) {
	db, st, r, session := inquiryFixture(t)
	ctx := t.Context()
	for _, row := range []struct{ id, name, brand, category, price string }{
		{"p_choice_iphone", "Apple iPhone 12 手机", "Apple 苹果", "c_phone", "3500"},
		{"p_choice_iphone_alt", "iPhone 13 手机", "Apple", "choice_phone_alt", "4500"},
		{"p_choice_over", "Apple iPhone 17 手机", "Apple", "c_phone", "5500"},
		{"p_choice_apple_other", "Apple OtherSeries 手机", "Apple", "c_phone", "3900"},
		{"p_choice_accessory", "iPhone 补光灯", "Other", "choice_accessory", "100"},
		{"p_choice_apple_accessory", "Apple iPhone 保护壳", "Apple", "choice_accessory", "100"},
		{"p_choice_other", "Other CameraPhone 手机", "Other", "c_phone", "4200"},
		{"p_choice_other_over", "Other CameraPhone Max 手机", "Other", "c_phone", "6500"},
		{"p_choice_nova", "Nova Wave X1 耳机", "Nova 诺瓦", "choice_headphones", "350"},
		{"p_choice_nova_alt", "Wave X2 耳机", "Nova", "choice_headphones_alt", "400"},
		{"p_choice_nova_other", "Nova Pulse 耳机", "Nova", "choice_headphones", "200"},
		{"p_choice_headphones_other", "Other Studio 耳机", "Other", "choice_headphones", "280"},
	} {
		if _, err := db.Exec(`INSERT INTO products SELECT ?,merchant_id,?,?,?,image_url,image_urls_json,?,market_price,stock_quantity,stock_status,tags_json,selling_points_json,recommend_reason,risk_notes_json,attributes_json,suitable_for_json,not_suitable_for_json,description,status,sort_order,created_at,updated_at FROM products WHERE product_id='p_inquiry_other'`,
			row.id, row.name, row.brand, row.category, row.price); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO product_skus(sku_id,product_id,sku_name,price,stock_quantity,stock_status,specs_json,is_default) VALUES(?,?,?,?,10,'in_stock','{}',TRUE)`, "sku_"+row.id, row.id, row.name, row.price); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`INSERT INTO categories(category_id,name,sort_order) VALUES('choice_phone_alt','智能手机',60),('choice_accessory','拍摄配件',61),('choice_headphones','耳机',62),('choice_headphones_alt','真无线耳机',63)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE products p JOIN categories c USING(category_id) SET p.tags_json=JSON_ARRAY(c.name),p.selling_points_json=JSON_ARRAY(c.name) WHERE p.product_id LIKE 'p_choice_%'`); err != nil {
		t.Fatal(err)
	}
	models := ModelConfig{APIKey: "local-only", BaseURL: "http://model.invalid", SmallModel: "test-choice", LargeModel: "test-choice"}
	r.baseConfig.Models = models
	r.llm = NewLLMClient(models)
	_, _ = r.configs.Upsert(ctx, domain.AppConfigInput{ConfigKey: "retrieval.product.rerank.model_enabled", ConfigValue: "true"})
	var mu sync.Mutex
	inputs := []recordedProductRerank{}
	recallQuery := ""
	finalIDs := []string{}
	var negativeBrands []string
	var budgetSource, scenarioQuote string
	r.llm.http.Transport = writeToolRoundTripper(func(req *http.Request) (*http.Response, error) {
		mu.Lock()
		defer mu.Unlock()
		if strings.HasSuffix(req.URL.Path, "/text-rerank") {
			var b recordedProductRerank
			if err := json.NewDecoder(req.Body).Decode(&b); err != nil {
				return nil, err
			}
			inputs = append(inputs, b)
			indices := []map[string]any{}
			for i := range b.Input.Documents {
				indices = append(indices, map[string]any{"index": i, "relevance_score": 0.99})
			}
			raw, _ := json.Marshal(map[string]any{"output": map[string]any{"results": indices}})
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(raw)))}, nil
		}
		var in struct {
			Messages []ChatMessage
			Stream   bool
		}
		if err := json.NewDecoder(req.Body).Decode(&in); err != nil {
			return nil, err
		}
		if in.Stream {
			last := in.Messages[len(in.Messages)-1].Content
			if strings.HasPrefix(last, observationPrefix) && strings.Contains(last, `"tool":"check_product_stock"`) {
				if !strings.Contains(last, `"availability":"in_stock"`) || !strings.Contains(last, "p_choice_iphone") {
					t.Error("stock observation did not contain the requested in-stock iPhone", last)
				}
				return readModelResponse("<final>iPhone 12 有货；推荐仍按“不要苹果”排除。</final>"), nil
			}
			if recallQuery == "" && strings.Contains(last, "iPhone 12 有货吗？") {
				return readModelResponse(`{"type":"tool_call","tool":"check_product_stock","arguments":{"targets":["iPhone 12"]}}`), nil
			}
			if strings.HasPrefix(last, "Observation:") {
				return readModelResponse("<final>已按当前要求查找。<item>" + strings.Join(finalIDs, "</item><item>") + "</item></final>"), nil
			}
			if recallQuery == "" {
				return readModelResponse("<final>可以考虑苹果。你想接着看哪一项？</final>"), nil
			}
			arguments := map[string]any{"query": recallQuery}
			if len(negativeBrands) > 0 {
				arguments["negative"] = map[string][]string{"brands": negativeBrands}
			}
			req, _ := json.Marshal(map[string]any{"type": "tool_call", "tool": toolSearchProducts, "arguments": arguments})
			return readModelResponse(string(req)), nil
		}
		if len(in.Messages) == 2 && in.Messages[0].Content == productRelevanceLLMSystemPrompt() {
			value, _ := json.Marshal(map[string]any{"relevant_product_ids": finalIDs})
			return productProjectionResponse(string(value)), nil
		}
		if len(in.Messages) == 2 && in.Messages[0].Content == productRequirementsPrompt {
			type message struct {
				ID   string `json:"message_id"`
				Text string `json:"content"`
			}
			var source struct {
				Current message   `json:"current"`
				History []message `json:"history_oldest_first"`
			}
			if err := json.Unmarshal([]byte(in.Messages[1].Content), &source); err != nil {
				return nil, err
			}
			resolved := productRequirementResolution{Status: "resolved", Anchor: source.Current.ID, Facts: []productRequirementFact{
				{MessageID: source.Current.ID, Field: "other", Quote: source.Current.Text},
			}}
			for _, previous := range source.History {
				if budgetSource != "" && strings.Contains(previous.Text, budgetSource) {
					resolved.Anchor = previous.ID
					resolved.Facts = append(resolved.Facts, productRequirementFact{MessageID: previous.ID, Field: "budget", Quote: budgetSource})
					if scenarioQuote != "" && strings.Contains(previous.Text, scenarioQuote) {
						resolved.Facts = append(resolved.Facts, productRequirementFact{MessageID: previous.ID, Field: "scenario", Quote: scenarioQuote})
					}
				}
			}
			if budgetSource != "" && resolved.Anchor == source.Current.ID {
				t.Errorf("missing expected inherited price source %q in %s", budgetSource, in.Messages[1].Content)
			}
			body, _ := json.Marshal(resolved)
			return productProjectionResponse(string(body)), nil
		}
		// The memory selector leaves raw history available to the main model
		// and the separate source-verified requirement projection.
		return productProjectionResponse(`{"route":"guide","intent":"category_shop_complex","level":"P4","secondary_level":"P4C","has_relevant_memory":false}`), nil
	})

	type turnResult struct {
		End     domain.SSEEvent
		Cards   []string
		Reranks []recordedProductRerank
	}
	cases := []map[string]any{}
	turn := func(s domain.ChatSession, text, query, negative, inheritedBudget, scenario string, ids ...string) turnResult {
		t.Helper()
		mu.Lock()
		recallQuery, finalIDs, inputs = query, ids, nil
		budgetSource, scenarioQuote = inheritedBudget, scenario
		negativeBrands = nil
		if negative != "" {
			negativeBrands = []string{negative}
		}
		mu.Unlock()
		run, message := inquiryRun(t, st, s, text)
		var result turnResult
		blocks := []domain.AgentBlock{}
		if err := r.Stream(ctx, run, message, func(e domain.SSEEvent) error {
			if e.Type == "message_end" {
				result.End = e
			}
			for _, block := range []*domain.AgentBlock{e.Part, e.Block} {
				if block != nil && block.Type == "product_card" && block.Product != nil {
					blocks = append(blocks, *block)
					result.Cards = appendUnique(result.Cards, block.Product.ProductID)
				}
			}
			return nil
		}); err != nil {
			t.Fatal(text, err)
		}
		mu.Lock()
		result.Reranks = append([]recordedProductRerank(nil), inputs...)
		mu.Unlock()
		raw, _ := json.Marshal(blocks)
		if !st.UpdateRunResult(ctx, run.AccountID, run.RunID, result.End.Text, string(raw), `[]`, `[]`) {
			t.Fatal("persist turn")
		}
		st.UpdateRunStatus(ctx, run.AccountID, run.RunID, result.End.RunStatus)
		if len(result.Cards) == 0 {
			for _, tr := range st.ListAgentTrace(ctx, run.AccountID, run.RunID) {
				if tr.Stage == "tools" || tr.Stage == "tools.search_products.rerank" || strings.HasPrefix(tr.Stage, "react") {
					var data map[string]json.RawMessage
					_ = json.Unmarshal([]byte(tr.MetadataJSON), &data)
					t.Log(text, tr.Stage, tr.EventType, tr.Status, string(data["raw_output"]), string(data["error"]), string(data["summary"]), string(data["rerank_scores"]), string(data["product_ids"]))
				}
			}
		}
		cases = append(cases, map[string]any{"user": text, "run_id": run.RunID, "result": result})
		return result
	}
	startSession := func() domain.ChatSession {
		t.Helper()
		s, err := st.CreateSession(ctx, "acct_user_001", "separate fixture")
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	docs := func(result turnResult) string {
		t.Helper()
		if len(result.Reranks) != 1 {
			t.Fatal("expected one ranking", result.End.Text, len(result.Reranks))
		}
		return strings.Join(result.Reranks[0].Input.Documents, "\n")
	}
	turn(session, "推荐预算5000以内、拍照好的手机", "手机", "", "", "", "p_choice_other")
	exclusion := turn(session, "不要苹果", "手机", "苹果", "预算5000以内", "拍照好", "p_choice_other")
	if !strings.Contains(docs(exclusion), "p_choice_other") || strings.Contains(docs(exclusion), "p_choice_iphone") {
		t.Fatal(exclusion)
	}
	allowed := turn(session, "可以考虑苹果", "手机", "", "预算5000以内", "拍照好", "p_choice_iphone", "p_choice_other")
	ranked := docs(allowed)
	if !strings.Contains(ranked, "p_choice_iphone") || !strings.Contains(ranked, "p_choice_other") || strings.Contains(ranked, "p_choice_over") ||
		!strings.Contains(allowed.Reranks[0].Input.Query, "拍照好") || !strings.Contains(allowed.Reranks[0].Input.Query, "5000.00") ||
		!strings.Contains(allowed.Reranks[0].Input.Query, "召回关键词：手机") || !containsString(allowed.Cards, "p_choice_iphone") {
		t.Fatal(allowed)
	}

	turn(session, "预算改成4300元以内", "手机", "", "", "", "p_choice_other")
	rejected := turn(session, "还是不考虑苹果", "手机", "苹果", "预算改成4300元以内", "", "p_choice_other")
	if strings.Contains(docs(rejected), "p_choice_iphone") || !containsString(rejected.Cards, "p_choice_other") ||
		!strings.Contains(rejected.Reranks[0].Input.Query, "4300.00") {
		t.Fatal(rejected)
	}

	none := turn(startSession(), "可以考虑苹果", "", "", "", "")
	if len(none.Reranks) != 0 || none.End.Generation.TerminationReason != "final_complete" {
		t.Fatal(none)
	}
	multiple := startSession()
	turn(multiple, "推荐手机", "手机", "", "", "", "p_choice_other")
	turn(multiple, "推荐耳机", "耳机", "", "", "", "p_choice_nova")
	ambiguous := turn(multiple, "可以考虑苹果", "", "", "", "")
	if len(ambiguous.Reranks) != 0 || ambiguous.End.Generation.TerminationReason != "final_complete" ||
		ambiguous.End.Text != "可以考虑苹果。你想接着看哪一项？" {
		t.Fatal(ambiguous)
	}

	named := startSession()
	turn(named, "不要苹果", "", "", "", "")
	checked := turn(named, "iPhone 12 有货吗？", "", "", "", "")
	if len(checked.Reranks) != 0 || !strings.Contains(checked.End.Text, "按“不要苹果”排除") || containsString(checked.Cards, "p_choice_iphone") {
		t.Fatal(checked)
	}
	picked := turn(named, "推荐 iPhone", "iPhone 手机", "", "", "", "p_choice_iphone", "p_choice_iphone_alt")
	ranked = docs(picked)
	if !strings.Contains(ranked, "p_choice_iphone_alt") || !containsString(picked.Cards, "p_choice_iphone") ||
		strings.Contains(ranked, "p_choice_accessory") || strings.Contains(ranked, "p_choice_apple_accessory") {
		t.Fatal(picked)
	}
	generic := turn(named, "推荐一些手机", "手机", "苹果", "", "", "p_choice_other")
	if strings.Contains(docs(generic), "p_choice_iphone") {
		t.Fatal(generic)
	}
	conflict := startSession()
	turn(conflict, "推荐手机，预算5000元以内，主要用于记录旅行", "手机", "", "", "", "p_choice_other")
	turn(conflict, "不要苹果，想要 iOS", "手机", "苹果", "预算5000元以内", "记录旅行", "p_choice_other")
	turn(conflict, "可以考虑苹果，推荐 iPhone", "iPhone 手机", "", "", "", "p_choice_iphone")
	latest := turn(conflict, "推荐几款手机，不要苹果", "手机", "苹果", "预算5000元以内", "记录旅行", "p_choice_other")
	actual := docs(latest)
	if !containsString(latest.Cards, "p_choice_other") || strings.Contains(actual, "p_choice_iphone") ||
		strings.Contains(actual, "p_choice_other_over") || strings.Contains(latest.End.Text, "旧偏好冲突") ||
		!strings.Contains(latest.Reranks[0].Input.Query, "5000.00") || !strings.Contains(latest.Reranks[0].Input.Query, "记录旅行") ||
		strings.Contains(latest.Reranks[0].Input.Query, "iOS") {
		t.Fatal(latest)
	}
	dependent := turn(conflict, "推荐几款手机，不要苹果，其他要求不变", "手机", "苹果", "预算5000元以内", "记录旅行", "p_choice_other")
	if len(dependent.Reranks) != 1 || !containsString(dependent.Cards, "p_choice_other") || strings.Contains(docs(dependent), "p_choice_iphone") {
		t.Fatal(dependent)
	}
	isolated := turn(startSession(), "推荐几款手机，不要苹果", "手机", "苹果", "", "", "p_choice_other")
	if !strings.Contains(docs(isolated), "p_choice_other_over") ||
		strings.Contains(isolated.Reranks[0].Input.Query, "记录旅行") {
		t.Fatal(isolated)
	}

	refinement := startSession()
	turn(refinement, "推荐手机", "手机", "", "", "", "p_choice_other")
	turn(refinement, "推荐预算5000以内的手机", "手机", "", "", "", "p_choice_other")
	refined := turn(refinement, "可以考虑苹果", "手机", "", "预算5000以内", "", "p_choice_iphone", "p_choice_other")
	actual = docs(refined)
	if !strings.Contains(actual, "p_choice_iphone") || !strings.Contains(actual, "p_choice_other") ||
		strings.Contains(actual, "p_choice_other_over") || !strings.Contains(refined.Reranks[0].Input.Query, "5000.00") {
		t.Fatal(refined)
	}
	turn(refinement, "换个话题，推荐耳机，预算400元以内", "耳机", "", "", "", "p_choice_nova")
	switched := turn(refinement, "可以考虑诺瓦", "耳机", "", "预算400元以内", "", "p_choice_nova", "p_choice_headphones_other")
	if strings.Contains(docs(switched), "p_choice_iphone") || strings.Contains(switched.Reranks[0].Input.Query, "5000") ||
		!strings.Contains(switched.Reranks[0].Input.Query, "400.00") {
		t.Fatal(switched)
	}

	recipients := startSession()
	turn(recipients, "给自己买手机，预算4000元以内", "手机", "", "", "", "p_choice_iphone")
	turn(recipients, "另外给家人买手机，预算5000元以内", "手机", "", "", "", "p_choice_iphone_alt")
	who := turn(recipients, "可以考虑苹果", "", "", "", "")
	if len(who.Reranks) != 0 || who.End.Generation.TerminationReason != "final_complete" {
		t.Fatal(who)
	}
	family := turn(recipients, "给家人买的，可以考虑苹果", "手机", "", "预算5000元以内", "", "p_choice_iphone_alt", "p_choice_other")
	if !strings.Contains(docs(family), "p_choice_iphone_alt") || !containsString(family.Cards, "p_choice_other") ||
		strings.Contains(family.Reranks[0].Input.Query, "4000") || !strings.Contains(family.Reranks[0].Input.Query, "5000.00") {
		t.Fatal(family)
	}

	headphones := startSession()
	turn(headphones, "排除诺瓦", "", "", "", "")
	wave := turn(headphones, "推荐 Wave", "Wave 耳机", "", "", "", "p_choice_nova", "p_choice_nova_alt")
	if !strings.Contains(docs(wave), "p_choice_nova_alt") ||
		!containsString(wave.Cards, "p_choice_nova") {
		t.Fatal(wave)
	}

	alternative := startSession()
	turn(alternative, "推荐耳机，预算400元以内", "耳机", "", "", "", "p_choice_headphones_other")
	turn(alternative, "可以考虑诺瓦，推荐 Wave", "Wave 耳机", "", "", "", "p_choice_nova")
	otherLatest := turn(alternative, "推荐几款耳机，不要诺瓦", "耳机", "诺瓦", "预算400元以内", "", "p_choice_headphones_other")
	if !containsString(otherLatest.Cards, "p_choice_headphones_other") || strings.Contains(docs(otherLatest), "p_choice_nova") ||
		!strings.Contains(otherLatest.Reranks[0].Input.Query, "400.00") {
		t.Fatal(otherLatest)
	}
	var writes int
	if err := db.QueryRow(`SELECT COUNT(*) FROM agent_tool_operations`).Scan(&writes); err != nil || writes != 0 {
		t.Fatal(writes, err)
	}
	add := turn(headphones, "把第二款加购", "", "", "", "")
	if add.End.RunStatus != domain.RunStatusCompleted {
		t.Fatal(add)
	}
	var sku string
	if err := db.QueryRow(`SELECT sku_id FROM cart_items WHERE account_id='acct_user_001' AND product_id='p_choice_nova_alt'`).Scan(&sku); err != nil || sku != "sku_p_choice_nova_alt" {
		t.Fatal(add, sku, err)
	}
	contexttest.Write(t, map[string]any{"cases": cases, "read_turn_business_writes": writes, "explicit_add_sku": sku})
}
