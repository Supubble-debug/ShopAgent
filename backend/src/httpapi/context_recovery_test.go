package httpapi

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LYP-leo/xzxg-shop/backend/internal/contexttest"
	"github.com/LYP-leo/xzxg-shop/backend/internal/ragtest"
	"github.com/LYP-leo/xzxg-shop/backend/src/agent"
	"github.com/LYP-leo/xzxg-shop/backend/src/configcenter"
	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
	"github.com/LYP-leo/xzxg-shop/backend/src/modelbudget"
	"github.com/LYP-leo/xzxg-shop/backend/src/store"
)

// Real MySQL transactions, synthetic HTTP provider. The trigger counts physical
// cart mutations; neither an Agent spy nor the model's final text proves this.
func TestContextRecoveryAfterCommittedAddAndReplayMySQL(t *testing.T) {
	for _, scenario := range []string{"recover", "cancel_before_retry", "lease_expired_before_retry"} {
		t.Run(scenario, func(t *testing.T) {
			db := ragtest.Open(t)
			st := store.NewMySQLStore(db)
			if err := st.MigrateToolOperations(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := st.SeedAgentPrompts(t.Context(), []domain.AgentPromptInput{{PromptKey: "agent.prompt.intent_tool_policy", Title: "isolated recovery fixture", Content: `{"product_deep":{"tools":["get_cart","add_cart_item"],"skills":[]}}`}}); err != nil {
				t.Fatal(err)
			}
			var database, version string
			if err := db.QueryRow(`SELECT DATABASE(),VERSION()`).Scan(&database, &version); err != nil || !strings.HasPrefix(database, "rag_phase1_test_") {
				t.Fatal("fixture not isolated", database, err)
			}
			for _, stmt := range []string{
				`DELETE FROM cart_items WHERE account_id='acct_user_001'`,
				`INSERT INTO cart_items(cart_item_id,account_id,product_id,sku_id,quantity,selected,created_at,updated_at) VALUES('cart_context','acct_user_001','p_mouse_001','sku_mouse_001',1,TRUE,NOW(),NOW())`,
				`CREATE TABLE context_test_write_audit (id INT PRIMARY KEY,count INT NOT NULL)`,
				`INSERT INTO context_test_write_audit VALUES(1,0)`,
				`CREATE TRIGGER context_test_cart_update AFTER UPDATE ON cart_items FOR EACH ROW UPDATE context_test_write_audit SET count=count+1 WHERE id=1`,
				`CREATE TRIGGER context_test_cart_insert AFTER INSERT ON cart_items FOR EACH ROW UPDATE context_test_write_audit SET count=count+1 WHERE id=1`,
			} {
				if _, err := db.Exec(stmt); err != nil {
					t.Fatal(err)
				}
			}
			var streamCalls, allModelCalls atomic.Int32
			var capturedMu sync.Mutex
			var failedMessages, recoveredMessages []agent.ChatMessage
			var originalOperation, originalRequest, originalResult string
			var terminalRunID string
			model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				allModelCalls.Add(1)
				var request struct {
					Stream   bool                `json:"stream"`
					Model    string              `json:"model"`
					Messages []agent.ChatMessage `json:"messages"`
				}
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					t.Error(err)
					w.WriteHeader(500)
					return
				}
				if !request.Stream {
					text := `{"route":"guide","intent":"product_deep","level":"P1","is_guide":"Yes","secondary_level":"None"}`
					if request.Model == "local-need" {
						text = "理解购物车与商品需求。"
					}
					b, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": text}}}})
					w.Write(b)
					return
				}
				n := streamCalls.Add(1)
				text := ""
				switch n {
				case 1, 2:
					text = `{"type":"tool_call","tool":"get_cart","arguments":{}}`
				case 3:
					text = `{"type":"tool_call","tool":"add_cart_item","arguments":{"product_id":"p_mouse_001","sku_id":"sku_mouse_001","quantity":2}}`
				case 4:
					// The write and complete v1 result have committed before the failing call.
					var op, requestJSON, resultJSON, originalRun string
					err := db.QueryRow(`SELECT op.operation_id,op.request_json,CAST(res.result_json AS CHAR),op.run_id FROM agent_tool_operations op JOIN agent_tool_operation_results res ON res.account_id=op.account_id AND res.operation_id=op.operation_id WHERE op.tool='add_cart_item'`).Scan(&op, &requestJSON, &resultJSON, &originalRun)
					if err != nil {
						t.Error("add did not commit before overflow", err)
					}
					capturedMu.Lock()
					originalOperation, originalRequest, originalResult, terminalRunID = op, requestJSON, resultJSON, originalRun
					failedMessages = append([]agent.ChatMessage(nil), request.Messages...)
					capturedMu.Unlock()
					if scenario == "cancel_before_retry" {
						if _, err = st.CancelTextRun(r.Context(), "acct_user_001", terminalRunID); err != nil {
							t.Error(err)
						}
					}
					if scenario == "lease_expired_before_retry" {
						if _, err = db.Exec(`UPDATE agent_run_streams SET deadline_at=NOW(6)-INTERVAL 1 SECOND WHERE run_id=?`, terminalRunID); err != nil {
							t.Error(err)
						}
					}
					w.WriteHeader(400)
					fmt.Fprint(w, `{"error":{"code":"InvalidParameter","type":"invalid_request_error","message":"Range of input length should be [1, 32768]"}}`)
					return
				case 5:
					capturedMu.Lock()
					recoveredMessages = append([]agent.ChatMessage(nil), request.Messages...)
					capturedMu.Unlock()
					text = "<final>已按原操作加购两件；原动作和结果保持一致。</final>"
				default:
					t.Error("unexpected model restart/re-execution", n)
					w.WriteHeader(500)
					return
				}
				b, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]string{"content": text}, "finish_reason": "stop"}}})
				fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", b)
			}))
			defer model.Close()
			policy := modelbudget.Policy{Mode: "observe", Default: modelbudget.Role{OutputReserve: 1024, SafetyMargin: 256}, Capabilities: []modelbudget.Capability{{Endpoint: model.URL + "/chat/completions", Model: "local-main", Window: modelbudget.Limit{Tokens: 1000000, Source: "synthetic:test/window"}, Input: modelbudget.Limit{Tokens: 900000, Source: "synthetic:test/input"}, Output: modelbudget.Limit{Tokens: 8192, Source: "synthetic:test/output"}, OutputParameter: "max_tokens", ParameterSource: "synthetic:test/parameter", VerifiedAt: "2026-11-04", ErrorAdapter: "dashscope-v1", ErrorSource: "https://help.aliyun.com/en/model-studio/error-code-start"}}}
			policyRaw, _ := json.Marshal(policy)
			configs := []domain.AppConfig{{ConfigKey: "memory.enabled", ConfigValue: "false"}, {ConfigKey: "memory.summary_enabled", ConfigValue: "false"}, {ConfigKey: "agent.followups_enabled", ConfigValue: "false"}, {ConfigKey: "ai.model.need_summary", ConfigValue: "local-need"}, {ConfigKey: "ai.model.react_guide", ConfigValue: "local-main"}, {ConfigKey: "ai.budget.policy", ConfigValue: string(policyRaw)}, {ConfigKey: "ai.context.policy", ConfigValue: `{"reduce_enabled":false,"recover_enabled":true,"max_retries":2,"max_reduction_steps":1}`}, {ConfigKey: "agent.prompt.intent_tool_policy", ConfigValue: `{"product_deep":{"tools":["get_cart","add_cart_item"],"skills":[]}}`}}
			center := configcenter.NewMemoryCenter(configs)
			logger := slog.New(slog.NewTextHandler(io.Discard, nil))
			rt := agent.NewRuntime(st, center, logger, agent.RuntimeConfig{Models: agent.ModelConfig{APIKey: "local-only", BaseURL: model.URL, SmallModel: "local-main", LargeModel: "local-main", RequestTimeout: 3 * time.Second}})
			server := NewServer(st, center, rt, logger)
			session, err := st.CreateSession(t.Context(), "acct_user_001", "isolated context recovery")
			if err != nil {
				t.Fatal(err)
			}
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				r = r.WithContext(context.WithValue(r.Context(), accountKey, domain.Account{AccountID: "acct_user_001", Role: domain.AccountRoleUser}))
				if r.Method == "GET" {
					server.handleAgentRunTrace(w, r)
				} else {
					server.handleAgentSessionAction(w, r)
				}
			}))
			defer api.Close()
			body := `{"client_message_id":"context-original","content":"先查看购物车，再把 p_mouse_001 加入购物车，新增 2 件；不要改动其它商品。"}`
			client := &http.Client{Timeout: 10 * time.Second}
			start, err := client.Post(api.URL+"/api/v1/agent/sessions/"+session.SessionID+"/messages:stream", "application/json", strings.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			scanner := bufio.NewScanner(start.Body)
			var runID string
			var cursor int64
			for scanner.Scan() {
				if strings.HasPrefix(scanner.Text(), "data: ") {
					var e domain.SSEEvent
					json.Unmarshal([]byte(strings.TrimPrefix(scanner.Text(), "data: ")), &e)
					runID = e.RunID
					cursor = e.Seq
					if e.Type == "message_start" {
						break
					}
				}
			}
			start.Body.Close() // Detach before the tools; backend must continue the SAME run.
			if runID == "" {
				t.Fatal("no durable start")
			}
			var output domain.RunOutput
			until := time.Now().Add(8 * time.Second)
			for time.Now().Before(until) {
				output, err = st.ReadRunOutput(t.Context(), "acct_user_001", runID, 0)
				if err != nil {
					t.Fatal(err)
				}
				if output.Snapshot.Status != domain.RunStatusRunning {
					break
				}
				time.Sleep(15 * time.Millisecond)
			}
			expectedStatus := domain.RunStatusCompleted
			expectedCalls := int32(5)
			if scenario != "recover" {
				expectedCalls = 4
				if scenario == "cancel_before_retry" {
					expectedStatus = domain.RunStatusCanceled
				} else {
					expectedStatus = domain.RunStatusFailed
				}
			}
			if output.Snapshot.Status != expectedStatus || streamCalls.Load() != expectedCalls {
				t.Fatalf("status=%s streams=%d expected=%s/%d snapshot=%+v", output.Snapshot.Status, streamCalls.Load(), expectedStatus, expectedCalls, output.Snapshot)
			}
			ends := 0
			for i, e := range output.Events {
				if e.Seq != int64(i+1) {
					t.Fatal("event gap", e.Seq)
				}
				if e.Type == "message_end" {
					ends++
				}
			}
			if ends != 1 {
				t.Fatal("terminal count", ends)
			}
			capturedMu.Lock()
			operationID, requestJSON, resultJSON := originalOperation, originalRequest, originalResult
			capturedMu.Unlock()
			if scenario == "recover" {
				capturedMu.Lock()
				before, after := failedMessages, recoveredMessages
				capturedMu.Unlock()
				if len(before) != len(after) || len(after) < 2 {
					t.Fatal("execution record dropped")
				}
				for _, i := range []int{0, 1, len(after) - 2, len(after) - 1} {
					if before[i].Content != after[i].Content {
						t.Fatal("required state changed", i)
					}
				}
				if !strings.Contains(after[len(after)-1].Content, operationID) || !strings.Contains(after[len(after)-1].Content, `"state":"executed"`) {
					t.Fatal("original operation lost")
				}
			}
			var writes, quantity, operations, results, actions int
			if err = db.QueryRow(`SELECT count FROM context_test_write_audit WHERE id=1`).Scan(&writes); err != nil {
				t.Fatal(err)
			}
			if err = db.QueryRow(`SELECT quantity FROM cart_items WHERE cart_item_id='cart_context'`).Scan(&quantity); err != nil {
				t.Fatal(err)
			}
			db.QueryRow(`SELECT COUNT(*) FROM agent_tool_operations`).Scan(&operations)
			db.QueryRow(`SELECT COUNT(*) FROM agent_tool_operation_results`).Scan(&results)
			db.QueryRow(`SELECT COUNT(*) FROM agent_tool_actions`).Scan(&actions)
			if writes != 1 || quantity != 3 || operations != 1 || results != 1 || actions != 0 {
				t.Fatal("side effects/identity changed", writes, quantity, operations, results, actions)
			}
			var finalRequest, finalResult string
			if err = db.QueryRow(`SELECT op.request_json,CAST(res.result_json AS CHAR) FROM agent_tool_operations op JOIN agent_tool_operation_results res USING(account_id,operation_id) WHERE op.operation_id=?`, operationID).Scan(&finalRequest, &finalResult); err != nil || finalRequest != requestJSON || finalResult != resultJSON {
				t.Fatal("persistent operation/result changed", err)
			}
			countBefore := allModelCalls.Load()
			var toolCallsBefore int
			if err = db.QueryRow(`SELECT COUNT(*) FROM agent_trace_events WHERE run_id=? AND stage='tools'`, runID).Scan(&toolCallsBefore); err != nil || toolCallsBefore != 3 {
				t.Fatal("unexpected tool execution count", toolCallsBefore, err)
			}
			// GET reconnects and repeated POST attach only to the durable original log.
			for i := 0; i < 3; i++ {
				response, err := client.Get(fmt.Sprintf("%s/api/v1/agent/runs/%s/events?after_seq=%d", api.URL, runID, cursor))
				if err != nil {
					t.Fatal(err)
				}
				raw, _ := io.ReadAll(response.Body)
				response.Body.Close()
				if response.StatusCode != 200 || !strings.Contains(string(raw), "message_end") {
					t.Fatal("replay missing terminal", response.StatusCode, string(raw))
				}
			}
			repeated, err := client.Post(api.URL+"/api/v1/agent/sessions/"+session.SessionID+"/messages:stream", "application/json", strings.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			io.Copy(io.Discard, repeated.Body)
			repeated.Body.Close()
			db.QueryRow(`SELECT count FROM context_test_write_audit WHERE id=1`).Scan(&writes)
			var toolCallsAfter int
			if err = db.QueryRow(`SELECT COUNT(*) FROM agent_trace_events WHERE run_id=? AND stage='tools'`, runID).Scan(&toolCallsAfter); err != nil {
				t.Fatal(err)
			}
			replayedOutput, err := st.ReadRunOutput(t.Context(), "acct_user_001", runID, 0)
			if err != nil || replayedOutput.LastSeq != output.LastSeq || len(replayedOutput.Events) != len(output.Events) {
				t.Fatal("subscription created output", err)
			}
			if allModelCalls.Load() != countBefore || writes != 1 || toolCallsAfter != toolCallsBefore {
				t.Fatal("subscription re-executed", allModelCalls.Load(), countBefore, writes)
			}
			traces, err := db.Query(`SELECT metadata_json FROM agent_trace_events WHERE run_id=? AND event_type='llm_budget' ORDER BY created_at,trace_event_id`, runID)
			if err != nil {
				t.Fatal(err)
			}
			var reports []modelbudget.Report
			for traces.Next() {
				var raw string
				traces.Scan(&raw)
				var envelope struct {
					Budget modelbudget.Report `json:"budget"`
				}
				json.Unmarshal([]byte(raw), &envelope)
				if envelope.Budget.Stream {
					reports = append(reports, envelope.Budget)
				}
			}
			traces.Close()
			retries := 0
			for _, r := range reports {
				if r.Attempt > 1 {
					retries++
					if r.LogicalCallID == "" || r.Context.Trigger != "provider_input_context_exceeded" {
						t.Fatal(r)
					}
				}
			}
			if scenario == "recover" && retries != 1 || scenario != "recover" && retries != 0 {
				t.Fatal("retries", retries, reports)
			}
			contexttest.Write(t, map[string]any{"validation_kind": "isolated_mysql_transactions_with_synthetic_provider", "database": database, "mysql_version": version, "scenario": scenario, "operation_id": operationID, "action_ref": "", "action_identity_kind": "legacy_stable_add_slot", "request_json": requestJSON, "result_hash_before": modelbudget.Hash(resultJSON), "result_hash_after": modelbudget.Hash(finalResult), "physical_cart_mutations": writes, "quantity_before": 1, "quantity_after": quantity, "operations": operations, "successful_result_rows": results, "new_action_refs": actions, "model_stream_calls": streamCalls.Load(), "all_model_calls_before_replay": countBefore, "all_model_calls_after_replay": allModelCalls.Load(), "tool_calls_before_replay": toolCallsBefore, "tool_calls_after_replay": toolCallsAfter, "recovery_retries": retries, "terminal_events": ends, "run_status": output.Snapshot.Status, "last_seq": output.LastSeq, "reports": reports})
		})
	}
}
