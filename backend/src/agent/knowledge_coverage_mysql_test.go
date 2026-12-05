package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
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

func TestKnowledgeCoverageActualModelInputAndTerminalMySQL(t *testing.T) {
	for _, scenario := range []string{"fact_chain", "six_targets_final", "repeated_query", "healthy_empty", "final_http_failure", "final_timeout", "cancel_before_final", "run_deadline"} {
		t.Run(scenario, func(t *testing.T) {
			db := ragtest.Open(t)
			st := store.NewMySQLStore(db)
			if e := st.MigrateToolOperations(t.Context()); e != nil {
				t.Fatal(e)
			}
			for _, p := range []struct{ id, name string }{{"p_cov_base", "Acme Studio Z9 芯片电脑"}, {"p_cov_pro", "Acme Studio Z9 Pro 芯片电脑"}} {
				if _, e := st.CreateProduct(t.Context(), domain.ProductUpsertInput{ProductID: p.id, MerchantID: "m_001", Name: p.name, Brand: "Acme", StockQuantity: 10}); e != nil {
					t.Fatal(e)
				}
				title, body := p.name+" 商品说明", p.name+" 的商家营销资料，性能强劲；没有经过来源验证的核心数、内存带宽或同条件跑分。"
				if _, e := db.Exec(`INSERT INTO knowledge_documents(document_id,merchant_id,title,doc_type,content,status,chunk_count) VALUES(?,'m_001',?,'product_detail',?,'indexed',1)`, p.id+"_doc_marketing", title, body); e != nil {
					t.Fatal(e)
				}
				if _, e := db.Exec(`INSERT INTO knowledge_chunks(chunk_id,title,snippet,source) VALUES(?,?,?,?)`, p.id+"_ck_marketing", title, body, p.id); e != nil {
					t.Fatal(e)
				}
			}
			docs := []domain.KnowledgeDocument{}
			for i := 0; i < 6; i++ {
				product := []string{"p_cov_base", "p_cov_pro"}[i%2]
				doc, e := st.CreateMerchantDocument(t.Context(), domain.KnowledgeDocumentInput{MerchantID: "m_001", ProductID: product, Title: fmt.Sprintf("目标说明%d", i), DocType: "manual", Content: fmt.Sprintf("独立目标%d 的本次取得证据。", i)})
				if e != nil {
					t.Fatal(e)
				}
				docs = append(docs, doc)
			}
			if _, e := db.Exec(`INSERT INTO knowledge_chunks(chunk_id,title,snippet,source) VALUES('noise_pro','RANDOMNOISE Pro 跑鞋','RANDOMNOISE Pro 评价','unknown')`); e != nil {
				t.Fatal(e)
			}
			session, e := st.CreateSession(t.Context(), "acct_user_001", "isolated knowledge coverage")
			if e != nil {
				t.Fatal(e)
			}
			run, message := inquiryRun(t, st, session, "Z9 与 Z9 Pro 芯片的具体性能差异")
			mu := sync.Mutex{}
			inputs := [][]ChatMessage{}
			calls := 0
			query := func(q, p string) string {
				b, _ := json.Marshal(map[string]any{"type": "tool_call", "tool": toolSearchKnowledge, "arguments": map[string]any{"query": q, "product_id": p, "limit": 8}})
				return string(b)
			}
			model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				var in struct {
					Stream   bool          `json:"stream"`
					Model    string        `json:"model"`
					Messages []ChatMessage `json:"messages"`
				}
				if json.NewDecoder(req.Body).Decode(&in) != nil {
					w.WriteHeader(500)
					return
				}
				if !in.Stream {
					text := `{"route":"guide","is_guide":"Yes","intent":"product_deep","level":"P1","secondary_level":"None"}`
					if in.Model == "local-need" {
						text = "正在查证当前资料。"
					}
					b, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": text}}}})
					w.Write(b)
					return
				}
				mu.Lock()
				calls++
				n := calls
				inputs = append(inputs, in.Messages)
				mu.Unlock()
				text := "<final>本地合成协议完成；此文案不作为事实正确性的验收依据。</final>"
				switch scenario {
				case "fact_chain":
					switch n {
					case 1:
						text = query("Z9 Z9 Pro 核心数 内存带宽", "")
					case 2:
						text = `{"type":"tool_call","tool":"search_products","arguments":{"query":"Studio Z9","limit":2,"rerank_model_enabled":false,"llm_filter_enabled":false}}`
					case 3:
						text = query("Z9 核心数和带宽", "p_cov_base")
					case 4:
						text = query("Z9 Pro 核心数和带宽", "p_cov_pro")
					}
				case "six_targets_final":
					if n <= 6 {
						b, _ := json.Marshal(map[string]any{"type": "tool_call", "tool": toolSearchKnowledge, "arguments": map[string]any{"query": "", "document_id": docs[n-1].DocumentID}})
						text = string(b)
					}
				case "healthy_empty":
					if n == 1 {
						text = query("QX99 核心数", "")
					}
					if n == 2 {
						text = query("QX99 内存带宽", "")
					}
				default:
					if n <= 2 {
						text = query("Z9 Z9 Pro 核心数", "")
					}
					if n == 3 && scenario == "final_http_failure" {
						w.WriteHeader(503)
						fmt.Fprint(w, `{"error":{"type":"temporary_error","message":"synthetic failure"}}`)
						return
					}
					if n == 3 && (scenario == "final_timeout" || scenario == "run_deadline") {
						<-req.Context().Done()
						return
					}
				}
				b, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]string{"content": text}, "finish_reason": "stop"}}})
				fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", b)
			}))
			defer model.Close()
			configs := []domain.AppConfig{{ConfigKey: "retrieval.coverage.legacy_compat_enabled", ConfigValue: "true"}, {ConfigKey: "memory.enabled", ConfigValue: "false"}, {ConfigKey: "memory.summary_enabled", ConfigValue: "false"}, {ConfigKey: "agent.followups_enabled", ConfigValue: "false"}, {ConfigKey: "ai.model.need_summary", ConfigValue: "local-need"}, {ConfigKey: "ai.model.react_guide", ConfigValue: "local-main"}}
			timeout := 3 * time.Second
			if scenario == "final_timeout" {
				timeout = 120 * time.Millisecond
			}
			r := NewRuntime(st, configcenter.NewMemoryCenter(configs), slog.New(slog.NewTextHandler(io.Discard, nil)), RuntimeConfig{Models: ModelConfig{APIKey: "local-only", BaseURL: model.URL, SmallModel: "local-main", LargeModel: "local-main", RequestTimeout: timeout}})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if scenario == "run_deadline" {
				var stop context.CancelFunc
				ctx, stop = context.WithTimeout(ctx, 650*time.Millisecond)
				defer stop()
			}
			var events []domain.SSEEvent
			toolStarts := 0
			err := r.Stream(ctx, run, message, func(e domain.SSEEvent) error {
				events = append(events, e)
				if e.Type == "status" && e.Stage == "tool" {
					toolStarts++
					if scenario == "cancel_before_final" && toolStarts == 1 {
						st.UpdateRunStatus(t.Context(), run.AccountID, run.RunID, domain.RunStatusCanceled)
						cancel()
					}
				}
				return nil
			})
			mu.Lock()
			actualCalls := calls
			actualInputs := append([][]ChatMessage(nil), inputs...)
			mu.Unlock()
			ends := []domain.SSEEvent{}
			for _, v := range events {
				if v.Type == "message_end" {
					ends = append(ends, v)
				}
			}
			if len(ends) != 1 {
				t.Fatal("unique terminal lost", events)
			}
			end := ends[0]
			technical := scenario == "final_http_failure" || scenario == "final_timeout" || scenario == "run_deadline"
			if technical {
				if err == nil || end.RunStatus != domain.RunStatusFailed || end.Generation.GenerationStatus != "error" {
					t.Fatal(err, end)
				}
			} else if scenario == "cancel_before_final" {
				if actualCalls != 1 || end.RunStatus != domain.RunStatusCanceled {
					t.Fatal(actualCalls, end)
				}
			} else {
				want := 3
				if scenario == "fact_chain" {
					want = 5
				}
				if scenario == "six_targets_final" {
					want = 7
				}
				if err != nil || actualCalls != want || end.RunStatus != domain.RunStatusCompleted || end.Generation.GenerationStatus != "success" || !end.Generation.ProtocolComplete || end.Generation.AnswerQuality == "correct" {
					t.Fatal(actualCalls, err, end)
				}
			}
			if scenario == "fact_chain" {
				joined, _ := json.Marshal(actualInputs[len(actualInputs)-1])
				input := string(joined)
				for _, want := range []string{"p_cov_base_ck_marketing", "p_cov_pro_ck_marketing", "verified_legacy_import", "fact_sufficiency", "unverified_source", "claim_boundary"} {
					if !strings.Contains(input, want) {
						t.Fatal(want, input)
					}
				}
				// Check observations, not the simulated answer prose or system examples.
				for _, msg := range actualInputs[len(actualInputs)-1] {
					if strings.HasPrefix(msg.Content, observationPrefix) && strings.Contains(msg.Content, "RANDOMNOISE") {
						t.Fatal("unrelated Pro evidence reached final", msg.Content)
					}
				}
			}
			if scenario == "six_targets_final" {
				joined, _ := json.Marshal(actualInputs[6])
				if !strings.Contains(string(joined), "独立目标5") {
					t.Fatal("last tool result omitted", string(joined))
				}
			}
			traces := st.ListAgentTrace(t.Context(), run.AccountID, run.RunID)
			toolTraces := []domain.AgentTraceEvent{}
			for _, tr := range traces {
				if tr.Stage == "tools" {
					toolTraces = append(toolTraces, tr)
				}
			}
			if (scenario == "repeated_query" || scenario == "final_http_failure" || scenario == "final_timeout") && len(toolTraces) != 1 {
				t.Fatal("duplicate query executed again", len(toolTraces))
			}
			var operations int
			db.QueryRow(`SELECT COUNT(*) FROM agent_tool_operations`).Scan(&operations)
			if operations != 0 {
				t.Fatal("read convergence wrote business actions", operations)
			}
			contexttest.Write(t, map[string]any{"validation_kind": "local_http_mock_with_real_isolated_mysql_not_real_model_semantics", "scenario": scenario, "stream_calls": actualCalls, "tool_calls": len(toolTraces), "actual_model_inputs": actualInputs, "tool_traces": toolTraces, "terminal": end, "business_operations": operations})
		})
	}
}
