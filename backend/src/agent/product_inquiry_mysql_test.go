package agent

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LYP-leo/xzxg-shop/backend/internal/contexttest"
	"github.com/LYP-leo/xzxg-shop/backend/internal/ragtest"
	"github.com/LYP-leo/xzxg-shop/backend/src/configcenter"
	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
	"github.com/LYP-leo/xzxg-shop/backend/src/store"
)

func inquiryFixture(t *testing.T) (*sql.DB, *store.MySQLStore, *Runtime, domain.ChatSession) {
	t.Helper()
	db := ragtest.Open(t)
	st := store.NewMySQLStore(db)
	if err := st.MigrateToolOperations(t.Context()); err != nil {
		t.Fatal(err)
	}
	for i, p := range []struct {
		id, name, brand, status string
		stock                   int
	}{
		{"p_inquiry_pro", "MacBook Pro 14 电脑", "Apple 苹果", "active", 20},
		{"p_inquiry_air", "MacBook Air 13 电脑", "Apple 苹果", "active", 15},
		{"p_inquiry_empty", "TestBook Empty 电脑", "Example", "active", 0},
		{"p_inquiry_inactive", "TestBook Inactive 电脑", "Example", "inactive", 10},
		{"p_inquiry_other", "OtherBook 电脑", "Other", "active", 30},
		{"p_inquiry_skuempty", "TestBook SKUEmpty 电脑", "Example", "active", 10},
	} {
		// Copy a local fixture row only; all mutations occur in rag_phase1_test_*.
		_, err := db.Exec(`INSERT INTO products SELECT ?,merchant_id,?,?,category_id,image_url,image_urls_json,price,market_price,?,'in_stock',tags_json,selling_points_json,recommend_reason,risk_notes_json,attributes_json,suitable_for_json,not_suitable_for_json,description,?,?,created_at,updated_at FROM products WHERE product_id='p_mouse_001'`, p.id, p.name, p.brand, p.stock, p.status, i+50)
		if err != nil {
			t.Fatal(err)
		}
		skuStock := p.stock
		if p.id == "p_inquiry_skuempty" {
			skuStock = 0
		}
		_, err = db.Exec(`INSERT INTO product_skus(sku_id,product_id,sku_name,price,stock_quantity,stock_status,specs_json,is_default) VALUES(?,?,?,129,?,'in_stock','{}',TRUE)`, "sku_"+p.id, p.id, p.name, skuStock)
		if err != nil {
			t.Fatal(err)
		}
	}
	center := configcenter.NewMemoryCenter([]domain.AppConfig{{ConfigKey: "retrieval.product.rerank.model_enabled", ConfigValue: "false"}, {ConfigKey: "retrieval.product.llm_filter_enabled", ConfigValue: "false"}, {ConfigKey: "memory.summary_enabled", ConfigValue: "false"}, {ConfigKey: "agent.followups_enabled", ConfigValue: "false"}})
	r := NewRuntime(st, center, slog.New(slog.NewTextHandler(io.Discard, nil)), RuntimeConfig{})
	session, err := st.CreateSession(t.Context(), "acct_user_001", "isolated product inquiry")
	if err != nil {
		t.Fatal(err)
	}
	return db, st, r, session
}
func inquiryRun(t *testing.T, st *store.MySQLStore, session domain.ChatSession, text string) (domain.AgentRun, domain.UserMessage) {
	t.Helper()
	message, _, err := st.CreateUserMessage(t.Context(), domain.UserMessage{AccountID: "acct_user_001", SessionID: session.SessionID, ClientMessageID: fmt.Sprintf("fixture_%d", time.Now().UnixNano()), Content: text})
	if err != nil {
		t.Fatal(err)
	}
	run, _, err := st.CreateRun(t.Context(), message.AccountID, message.SessionID, message.MessageID)
	if err != nil {
		t.Fatal(err)
	}
	return run, message
}
func mustPresence(t *testing.T, obs toolObservation) domain.ProductPresenceReport {
	t.Helper()
	if obs.Tool != toolCheckProductStock || !obs.OK || len(obs.ProductIDs) != 0 || obs.Result["purpose"] != "existence" || obs.Result["negative_applied"] != false {
		t.Fatal(observationForModel(obs))
	}
	v, ok := obs.Result["presence"].(domain.ProductPresenceReport)
	if !ok {
		t.Fatal(obs.Result)
	}
	if v.PlatformAbsenceProven || v.EvidenceScope == "" {
		t.Fatal(v)
	}
	return v
}
func TestProductInquiryCatalogEvidenceMatrixMySQL(t *testing.T) {
	db, st, r, session := inquiryFixture(t)
	evidence := []map[string]any{}
	for _, tc := range []struct {
		text, raw, expected string
		targets             int
	}{
		{"也没有macbook pro", `{"targets":["macbook pro"]}`, "in_stock", 1},
		{"macbook pro和air都没有吗", `{"targets":["macbook pro","macbook air"]}`, "in_stock", 2},
		{"我不买苹果，但想知道有没有 MacBook", `{"targets":["MacBook"]}`, "in_stock", 1},
		{"TestBook Empty有货吗", `{"targets":["TestBook Empty"]}`, "out_of_stock", 1},
		{"TestBook Inactive在售吗", `{"targets":["TestBook Inactive"]}`, "inactive", 1},
		{"TestBook SKUEmpty有货吗", `{"targets":["TestBook SKUEmpty"]}`, "out_of_stock", 1},
		{"有没有 DefinitelyMissing", `{"targets":["DefinitelyMissing"]}`, "no_match_in_lexical_scope", 1},
	} {
		t.Run(tc.text, func(t *testing.T) {
			run, _ := inquiryRun(t, st, session, tc.text)
			// Deliberately no context override: production scoped persisted source lookup.
			obs := r.executeTool(t.Context(), run, reactAction{Tool: toolCheckProductStock, Arguments: json.RawMessage(tc.raw)}, toolExecutionContext{})
			presence := mustPresence(t, obs)
			if len(presence.Targets) != tc.targets {
				t.Fatal(presence)
			}
			for _, target := range presence.Targets {
				if len(target.Items) == 0 {
					if target.State != tc.expected {
						t.Fatal(target)
					}
				} else {
					if target.Items[0].Availability != tc.expected {
						t.Fatal(target)
					}
				}
			}
			if tc.targets == 2 {
				if presence.Targets[0].Items[0].ProductID != "p_inquiry_pro" || presence.Targets[1].Items[0].ProductID != "p_inquiry_air" {
					t.Fatal(presence)
				}
			}
			evidence = append(evidence, map[string]any{"original_user": tc.text, "source_message_id": run.MessageID, "run_id": run.RunID, "model_arguments": json.RawMessage(tc.raw), "observation": obs})
		})
	}
	t.Run("query_fault_is_not_empty", func(t *testing.T) {
		if _, err := db.Exec(`RENAME TABLE products TO inquiry_products_unavailable`); err != nil {
			t.Fatal(err)
		}
		defer db.Exec(`RENAME TABLE inquiry_products_unavailable TO products`)
		obs := r.toolCheckProductStock(t.Context(), json.RawMessage(`{"targets":["MacBook"]}`))
		report, _ := obs.Result["presence"].(domain.ProductPresenceReport)
		if obs.OK || obs.Result["result_kind"] != "query_error" || obs.Result["execution_status"] != "error" || report.ExecutionStatus != "error" || len(report.Targets) != 0 || report.PlatformAbsenceProven {
			t.Fatal(observationForModel(obs))
		}
		evidence = append(evidence, map[string]any{"case": "SQL table unavailable in isolated DB only", "observation": obs})
	})
	var name, version string
	db.QueryRow(`SELECT DATABASE(),VERSION()`).Scan(&name, &version)
	var writes int
	db.QueryRow(`SELECT COUNT(*) FROM agent_tool_operations`).Scan(&writes)
	if writes != 0 {
		t.Fatal("read inquiry created business operations", writes)
	}
	contexttest.Write(t, map[string]any{"validation_kind": "isolated_mysql_real_catalog_reads_synthetic_queries", "database": name, "mysql_version": version, "business_tool_operations": writes, "cases": evidence})
}
func TestProductNegativePreferencesAndLatestCorrectionMySQL(t *testing.T) {
	db, st, r, session := inquiryFixture(t)
	ctx := t.Context()
	old, _ := inquiryRun(t, st, session, "不要苹果，推荐电脑")
	obs := r.toolSearchProducts(ctx, old, json.RawMessage(`{"query":"电脑","negative":{"brands":["苹果","Apple"]},"rerank_model_enabled":false,"llm_filter_enabled":false}`))
	if !obs.OK || containsString(obs.ProductIDs, "p_inquiry_pro") || !containsString(obs.DroppedProductIDs, "p_inquiry_pro") || !containsString(obs.ProductIDs, "p_inquiry_other") {
		t.Fatal(observationForModel(obs))
	}
	st.UpdateRunResult(ctx, old.AccountID, old.RunID, "用户不要苹果", `[]`, `[]`, `[]`)
	st.UpdateRunStatus(ctx, old.AccountID, old.RunID, domain.RunStatusCompleted)
	run, _ := inquiryRun(t, st, session, "这次推荐苹果")
	rejected := r.toolSearchProducts(ctx, run, json.RawMessage(`{"query":"电脑","negative":{"brands":["苹果"]}}`))
	if !rejected.OK || !containsString(rejected.ProductIDs, "p_inquiry_pro") {
		t.Fatal("revoked model proposal blocked the current preference", observationForModel(rejected))
	}
	corrected := r.toolSearchProducts(ctx, run, json.RawMessage(`{"query":"MacBook","rerank_model_enabled":false,"llm_filter_enabled":false}`))
	if !corrected.OK || !containsString(corrected.ProductIDs, "p_inquiry_pro") {
		t.Fatal(observationForModel(corrected))
	}
	// Filtered-all, lexical empty, and relevance failure are different outcomes.
	excludedRun, _ := inquiryRun(t, st, session, "不要苹果，推荐电脑")
	excluded := r.toolSearchProducts(ctx, excludedRun, json.RawMessage(`{"query":"MacBook","negative":{"brands":["苹果"]},"rerank_model_enabled":false,"llm_filter_enabled":false}`))
	if excluded.Result["result_kind"] != "user_excluded_all" || excluded.Result["excluded_count"] != 2 {
		t.Fatal(observationForModel(excluded))
	}
	missingRun, _ := inquiryRun(t, st, session, "推荐 DefinitelyMissing")
	missing := r.toolSearchProducts(ctx, missingRun, json.RawMessage(`{"query":"DefinitelyMissing","rerank_model_enabled":false,"llm_filter_enabled":false}`))
	if missing.Result["result_kind"] != "recall_empty" {
		t.Fatal(observationForModel(missing))
	}
	r.configs.Upsert(ctx, domain.AppConfigInput{ConfigKey: "retrieval.product.lexical_guard.enabled", ConfigValue: "true"})
	r.configs.Upsert(ctx, domain.AppConfigInput{ConfigKey: "retrieval.product.lexical_guard.min_match_ratio", ConfigValue: "0.99"})
	weakRun, _ := inquiryRun(t, st, session, "取消之前的排除条件，推荐 MacBook QuuxUnknownUltra ZincNoMatch OtherUnknownToken")
	weak := r.toolSearchProducts(ctx, weakRun, json.RawMessage(`{"query":"MacBook QuuxUnknownUltra ZincNoMatch OtherUnknownToken","rerank_model_enabled":false,"llm_filter_enabled":false}`))
	if weak.Result["result_kind"] != "insufficient_relevance" || len(weak.CandidateProductIDs) != 2 || len(weak.ProductIDs) != 0 {
		t.Fatal(observationForModel(weak))
	}
	if !strings.Contains(observationForModel(obs), "catalog_brand_alias_labels") {
		t.Fatal("missing alias provenance", observationForModel(obs))
	}
	var writes int
	db.QueryRow(`SELECT COUNT(*) FROM agent_tool_operations`).Scan(&writes)
	if writes != 0 {
		t.Fatal(writes)
	}
	contexttest.Write(t, map[string]any{"synthetic_strict_relevance_threshold": weak, "validation_kind": "isolated_mysql_user_source_and_catalog_filter", "legitimate_exclusion": obs, "latest_correction_rejects_stale_filter": rejected, "latest_correction_result": corrected, "user_excluded_all": excluded, "recall_empty": missing, "business_operations": writes})
}

// Verifies the persisted source path and the actual emitted answer, even when
// history contains an incorrect availability assertion and an obsolete prompt.
func TestProductInquiryRawHistoryMockModelFactChainMySQL(t *testing.T) {
	for _, tc := range []struct {
		question, answer, availability string
		targets, productNames          []string
		history                        bool
	}{
		{"MacBook Pro 有货吗", "刚核对过，MacBook Pro 14 当前有货。", "in_stock", []string{"MacBook Pro"}, []string{"MacBook Pro 14"}, false},
		{"macbook pro和air都没有吗", "刚核对过，MacBook Pro 14 和 MacBook Air 13 当前都有货。", "in_stock", []string{"macbook pro", "macbook air"}, []string{"MacBook Pro 14", "MacBook Air 13"}, true},
		{"TestBook Empty 在售吗", "TestBook Empty 仍在售，但当前缺货。", "out_of_stock", []string{"TestBook Empty"}, []string{"TestBook Empty"}, false},
	} {
		t.Run(tc.question, func(t *testing.T) {
			db, st, r, session := inquiryFixture(t)
			// Existing published prompt versions may still carry the bad sample.
			// Server validation and mandatory runtime rules must survive that override.
			if err := st.SeedAgentPrompts(t.Context(), []domain.AgentPromptInput{{PromptKey: "agent.prompt.tool_call_protocol", Title: "old published fixture", Content: `search_products 示例 {"query":"电脑","negative":{"brands":["苹果","Apple"],"terms":["MacBook"]}}`}}); err != nil {
				t.Fatal(err)
			}
			var old domain.AgentRun
			if tc.history {
				old, _ = inquiryRun(t, st, session, "也没有macbook pro")
				if !st.UpdateRunResult(t.Context(), old.AccountID, old.RunID, "用户不要苹果；平台没有 MacBook Pro", `[]`, `[]`, `[]`) {
					t.Fatal("history result")
				}
				st.UpdateRunStatus(t.Context(), old.AccountID, old.RunID, domain.RunStatusCompleted)
				raw := `{"candidate_product_ids":["p_inquiry_pro","p_inquiry_air"],"dropped_product_ids":["p_inquiry_pro","p_inquiry_air"],"product_ids":[]}`
				if err := st.RecordAgentTrace(t.Context(), domain.AgentTraceInput{RunID: old.RunID, AccountID: old.AccountID, Stage: "tools", EventType: toolSearchProducts, Status: "ok", MetadataJSON: raw}); err != nil {
					t.Fatal(err)
				}
			}
			question := tc.question
			run, message := inquiryRun(t, st, session, question)
			var mu sync.Mutex
			inputs := [][]ChatMessage{}
			streamCalls := 0
			model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				var in struct {
					Model    string        `json:"model"`
					Stream   bool          `json:"stream"`
					Messages []ChatMessage `json:"messages"`
				}
				if err := json.NewDecoder(req.Body).Decode(&in); err != nil {
					t.Error(err)
					w.WriteHeader(500)
					return
				}
				mu.Lock()
				defer mu.Unlock()
				if !in.Stream {
					text := `{"route":"guide","intent":"product_deep","level":"P1","is_guide":"Yes","secondary_level":"None"}`
					if in.Model == "local-memory" {
						text = fmt.Sprintf(`{"has_relevant_memory":true,"used_record_ids":[%q],"memory_summary":"INVENTED_SUMMARY 用户明确不要苹果，并且平台从不销售 MacBook","referenced_product_ids":[]}`, old.RunID)
					}
					if in.Model == "local-need" {
						text = "正在查证当前商品。"
					}
					body, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": text}}}})
					w.Write(body)
					return
				}
				inputs = append(inputs, in.Messages)
				streamCalls++
				last := in.Messages[len(in.Messages)-1].Content
				var text string
				switch streamCalls {
				case 1:
					if !strings.Contains(in.Messages[0].Content, "用 check_product_stock") {
						t.Error("stock protocol was not added to the runtime prompt")
					}
					raw, _ := json.Marshal(reactAction{Type: "tool_call", Tool: toolCheckProductStock, Arguments: mustStockArguments(tc.targets)})
					text = string(raw)
				case 2:
					var observed struct {
						Tool, Message string
						OK            bool
						Result        struct {
							Presence domain.ProductPresenceReport
						}
					}
					err := json.Unmarshal([]byte(strings.TrimSuffix(strings.TrimPrefix(last, observationPrefix), observationSuffix)), &observed)
					if err != nil || observed.Tool != toolCheckProductStock || !observed.OK ||
						len(observed.Result.Presence.Targets) != len(tc.targets) ||
						observed.Result.Presence.PlatformAbsenceProven {
						t.Error("mock model did not receive verified stock evidence", err, last)
					}
					for i, target := range observed.Result.Presence.Targets {
						if i >= len(tc.targets) || target.Target != tc.targets[i] || len(target.Items) != 1 ||
							!strings.Contains(target.Items[0].Name, tc.productNames[i]) || target.Items[0].Availability != tc.availability {
							t.Error("wrong current stock evidence", target)
						}
					}
					text = "<final>" + tc.answer + "<item>p_inquiry_pro</item></final>"
				default:
					t.Error("unexpected model calls")
					w.WriteHeader(500)
					return
				}
				body, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]string{"content": text}, "finish_reason": "stop"}}})
				fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", body)
			}))
			defer model.Close()
			for key, value := range map[string]string{"ai.model.memory_retrieval": "local-memory", "ai.model.need_summary": "local-need", "ai.model.react_guide": "local-main", "ai.model.planner_route": "local-route", "ai.model.planner_guide_intent": "local-intent"} {
				r.configs.Upsert(t.Context(), domain.AppConfigInput{ConfigKey: key, ConfigValue: value})
			}
			r.baseConfig.Models = ModelConfig{APIKey: "local-only", BaseURL: model.URL, SmallModel: "local-main", LargeModel: "local-main", RequestTimeout: 5 * time.Second}
			r.llm = NewLLMClient(r.baseConfig.Models)
			var events []domain.SSEEvent
			if err := r.Stream(t.Context(), run, message, func(e domain.SSEEvent) error { events = append(events, e); return nil }); err != nil {
				t.Fatal(err)
			}
			if streamCalls != 2 || len(inputs) != 2 {
				t.Fatal("expected model tool call and streamed final answer", streamCalls)
			}
			text, content, _ := preferenceEventChannels(events)
			if text != tc.answer || content != tc.answer || strings.Contains(text, "INVENTED_SUMMARY") || strings.Contains(text, "平台没有") {
				t.Fatal(text, content)
			}
			for _, event := range events {
				for _, block := range []*domain.AgentBlock{event.Part, event.Block} {
					if block != nil && block.Type == "product_card" {
						t.Fatal("stock-only evidence must not authorize cards", block)
					}
				}
			}
			traces := st.ListAgentTrace(t.Context(), run.AccountID, run.RunID)
			tools := []domain.AgentTraceEvent{}
			for _, tr := range traces {
				if tr.Stage == "tools" {
					tools = append(tools, tr)
				}
			}
			if len(tools) != 1 || tools[0].EventType != toolCheckProductStock {
				t.Fatal("expected exactly one unified tool pass", len(tools))
			}
			var n int
			db.QueryRow(`SELECT COUNT(*) FROM agent_tool_operations`).Scan(&n)
			if n != 0 {
				t.Fatal("read chain wrote business", n)
			}
			last := events[len(events)-1]
			if last.Type != "message_end" || last.Generation == nil || last.Generation.TerminationReason != "final_complete" {
				t.Fatal(last)
			}
			// Preserve chronological original source boundaries after actual DB retrieval.
			sources, err := st.ProductUserSources(context.Background(), run.AccountID, run.RunID, time.Now().Add(-time.Hour), 5)
			if err != nil || sources.Current.Content != question {
				t.Fatal(sources, err)
			}
			if tc.history && (len(sources.History) != 1 || sources.History[0].UserQuery != "也没有macbook pro") {
				t.Fatal(sources)
			}
			if !st.UpdateRunResult(t.Context(), run.AccountID, run.RunID, text, `[]`, `[]`, `[]`) {
				t.Fatal("persist stock answer fixture")
			}
			st.UpdateRunStatus(t.Context(), run.AccountID, run.RunID, domain.RunStatusCompleted)
			records := st.ListRecentConversationRecords(t.Context(), run.AccountID, run.SessionID, time.Now().Add(-time.Hour), 5)
			found := false
			for _, record := range records {
				if record.RunID != run.RunID {
					continue
				}
				for _, evidence := range record.ToolEvidence {
					if evidence.Tool == toolCheckProductStock && evidence.StockInquiry && evidence.Historical && !evidence.ValidForCurrentInventory &&
						len(evidence.ProductIDs) == 0 && len(evidence.InquiryDisplayIDs) == len(tc.targets) {
						found = true
					}
				}
			}
			if !found {
				t.Fatal("persisted stock trace should retain references without granting recommendation IDs", records)
			}
			contexttest.Write(t, map[string]any{"validation_kind": "real_isolated_mysql_with_local_http_mock_not_real_model_semantics", "source_run": run, "original_question": question, "with_bad_assistant_history": tc.history, "model_stream_calls": streamCalls, "actual_model_inputs": inputs, "tool_traces": tools, "business_operation_count": n, "terminal_status": events[len(events)-1].RunStatus})
		})
	}
}

func TestProductInquiryCatalogLiteralBoundsMySQL(t *testing.T) {
	db, st, runtime, _ := inquiryFixture(t)
	// Wildcards are literal, not an accidental full-catalog lookup.
	for _, target := range []string{"%", "___"} {
		r, err := st.LookupProductPresence(t.Context(), []string{target})
		if err != nil || len(r.Targets) != 1 || len(r.Targets[0].Items) != 0 {
			t.Fatal(r, err)
		}
	}
	report, err := st.LookupProductPresence(t.Context(), []string{"MacBook Pro", "MacBook Air"})
	if err != nil {
		t.Fatal(err)
	}
	got := []string{report.Targets[0].Items[0].ProductID, report.Targets[1].Items[0].ProductID}
	if !reflect.DeepEqual(got, []string{"p_inquiry_pro", "p_inquiry_air"}) {
		t.Fatal(got)
	}
	if _, err := db.Exec(`UPDATE products SET price=CASE WHEN product_id='p_inquiry_pro' THEN 500 ELSE 500.01 END WHERE product_id IN ('p_inquiry_pro','p_inquiry_air')`); err != nil {
		t.Fatal(err)
	}
	stock := runtime.toolCheckProductStock(t.Context(), json.RawMessage(`{"targets":["MacBook"],"min_price_cents":50000,"max_price_cents":50000}`))
	bounded := mustPresence(t, stock)
	if len(bounded.Targets) != 1 || len(bounded.Targets[0].Items) != 1 || bounded.Targets[0].Items[0].ProductID != "p_inquiry_pro" {
		t.Fatal(observationForModel(stock))
	}
}

func TestUnifiedProductInquiryPersistedPreferencesMySQL(t *testing.T) {
	db, st, r, session := inquiryFixture(t)
	ctx := t.Context()
	// Break the title-score tie with the deliberately inconsistent stock
	// fixtures used by the state matrix. This test exercises preference replay.
	if _, err := db.Exec(`UPDATE products SET sort_order=0 WHERE product_id='p_inquiry_other'`); err != nil {
		t.Fatal(err)
	}
	complete := func(run domain.AgentRun, text string) {
		t.Helper()
		if !st.UpdateRunResult(ctx, run.AccountID, run.RunID, text, `[]`, `[]`, `[]`) {
			t.Fatal("persist fixture result")
		}
		st.UpdateRunStatus(ctx, run.AccountID, run.RunID, domain.RunStatusCompleted)
	}
	edit := func(text string) {
		t.Helper()
		run, message := inquiryRun(t, st, session, text)
		var end domain.SSEEvent
		if err := r.Stream(ctx, run, message, func(e domain.SSEEvent) error {
			if e.Type == "message_end" {
				end = e
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if end.Generation == nil || end.Generation.TerminationReason != "product_preference_updated" {
			t.Fatal(end)
		}
		complete(run, end.Text)
	}
	search := func(text, raw string) (domain.AgentRun, toolObservation) {
		t.Helper()
		run, _ := inquiryRun(t, st, session, text)
		obs := r.toolSearchProducts(ctx, run, json.RawMessage(raw))
		if !obs.OK {
			t.Fatal(observationForModel(obs))
		}
		return run, obs
	}
	edit("不要苹果")
	stockRun, _ := inquiryRun(t, st, session, "macbook有没有")
	stock := r.executeTool(ctx, stockRun, reactAction{Tool: toolCheckProductStock, Arguments: json.RawMessage(`{"targets":["MacBook"]}`)}, toolExecutionContext{})
	presence := mustPresence(t, stock)
	if len(presence.Targets) != 1 || len(presence.Targets[0].Items) != 2 ||
		presence.Targets[0].Items[0].Availability != "in_stock" || presence.Targets[0].Items[1].Availability != "in_stock" {
		t.Fatal(observationForModel(stock))
	}
	_, laptop := search("推荐几台笔记本", `{"query":"电脑","limit":1}`)
	if !containsString(laptop.ProductIDs, "p_inquiry_other") || !containsString(laptop.DroppedProductIDs, "p_inquiry_pro") {
		t.Fatal(observationForModel(laptop))
	}
	edit("可以考虑苹果")
	_, allowed := search("推荐一款 MacBook", `{"query":"MacBook","negative":{"brands":["Apple"]}}`)
	if !containsString(allowed.ProductIDs, "p_inquiry_pro") || len(allowed.DroppedProductIDs) != 0 {
		t.Fatal(observationForModel(allowed))
	}
	edit("不考虑苹果")
	_, blocked := search("推荐几台笔记本", `{"query":"电脑","limit":1}`)
	if !containsString(blocked.DroppedProductIDs, "p_inquiry_pro") || !containsString(blocked.ProductIDs, "p_inquiry_other") {
		t.Fatal(observationForModel(blocked))
	}
	// A similar model can appear in keyword recall but must not appear as
	// either the requested inventory or an eligible recommendation.
	if _, err := db.Exec(`UPDATE products SET name='MacBook Pro 140 电脑' WHERE product_id='p_inquiry_air'`); err != nil {
		t.Fatal(err)
	}
	named := r.toolCheckProductStock(ctx, json.RawMessage(`{"targets":["MacBook Pro 14"]}`))
	report := mustPresence(t, named)
	if len(report.Targets) != 1 || len(report.Targets[0].Items) != 1 || report.Targets[0].Items[0].ProductID != "p_inquiry_pro" {
		t.Fatal(report)
	}
	var writes int
	if err := db.QueryRow(`SELECT COUNT(*) FROM agent_tool_operations`).Scan(&writes); err != nil || writes != 0 {
		t.Fatal("read and preference operations must not write the cart", writes, err)
	}
}

func TestUnifiedProductInquiryDisplayCapDoesNotLimitRecommendationsMySQL(t *testing.T) {
	db, st, r, session := inquiryFixture(t)
	ctx := t.Context()
	for i := 0; i < 21; i++ {
		id := fmt.Sprintf("p_catalog_series_%02d", i)
		brand := "Apple 苹果"
		if i == 20 {
			brand = "Other"
		}
		_, err := db.Exec(`INSERT INTO products SELECT ?,merchant_id,?,?,category_id,image_url,image_urls_json,price,market_price,stock_quantity,stock_status,tags_json,selling_points_json,recommend_reason,risk_notes_json,attributes_json,suitable_for_json,not_suitable_for_json,description,status,?,created_at,updated_at FROM products WHERE product_id='p_inquiry_other'`, id, "CatalogSeries 电脑", brand, i)
		if err != nil {
			t.Fatal(err)
		}
	}
	run, _ := inquiryRun(t, st, session, "不要苹果，但有没有 CatalogSeries")
	obs := r.toolSearchProducts(ctx, run, json.RawMessage(`{"query":"CatalogSeries","limit":1}`))
	stock := r.toolCheckProductStock(ctx, json.RawMessage(`{"targets":["CatalogSeries"]}`))
	presence := mustPresence(t, stock)
	if len(presence.Targets) != 1 || !presence.Targets[0].Truncated || len(presence.Targets[0].Items) != 20 ||
		obs.Result["purpose"] != "recommendation" || obs.Result["presence"] != nil || len(obs.ProductIDs) != 1 || obs.ProductIDs[0] != "p_catalog_series_20" {
		t.Fatal(observationForModel(obs))
	}
}
