package httpapi

import (
	"bufio"
	"context"
	"encoding/json"
	"github.com/LYP-leo/xzxg-shop/backend/internal/generationmock"
	"github.com/LYP-leo/xzxg-shop/backend/internal/ragtest"
	"github.com/LYP-leo/xzxg-shop/backend/src/agent"
	"github.com/LYP-leo/xzxg-shop/backend/src/configcenter"
	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
	"github.com/LYP-leo/xzxg-shop/backend/src/store"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestGenerationRuntimeHTTPMySQL(t *testing.T) {
	for _, scenario := range []string{"normal", "timeout", "read_error", "premature_eof", "unclosed_final", "protocol_error", "empty", "filtered_empty", "disabled", "cancel", "disconnect", "aux_failure", "no_answer", "recovery", "finish_only", "upstream_http", "cart_clarification", "writer_failure", "terminal_write_failure", "cancel_disconnect"} {
		t.Run(scenario, func(t *testing.T) {
			db := ragtest.Open(t)
			st := store.NewMySQLStore(db)
			ctx := context.Background()
			// Re-run incremental migration against an old schema, preserving NULL history.
			if _, err := db.Exec(`ALTER TABLE agent_runs DROP COLUMN generation_json`); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(`INSERT IGNORE INTO agent_runs(run_id,session_id,message_id,account_id,status,trace_id,created_at,updated_at) VALUES('legacy','legacy','legacy','acct_user_001','completed','legacy',NOW(),NOW())`); err != nil {
				t.Fatal(err)
			}
			ragtest.ApplyMigration(t, db, "004_generation_summary.sql")
			ragtest.ApplyMigration(t, db, "004_generation_summary.sql")
			legacy, ok := st.GetAgentRun(ctx, "acct_user_001", "legacy")
			if !ok || legacy.Generation != nil {
				t.Fatal("historical run inferred as generated")
			}
			mockScenario := scenario
			if scenario == "cancel_disconnect" {
				mockScenario = "disconnect"
			}
			if scenario == "writer_failure" {
				mockScenario = "upstream_http"
			}
			mock := httptest.NewServer(generationmock.Handler(mockScenario))
			defer mock.Close()
			configs := []domain.AppConfig{{ConfigKey: "memory.enabled", ConfigValue: "false"}}
			for role, model := range map[string]string{"planner_route": "test-route", "planner_guide_intent": "test-guide", "planner_non_guide_intent": "test-guide", "react_guide": "test-main", "react_non_guide": "test-main", "need_summary": "test-summary", "followups": "test-followups"} {
				configs = append(configs, domain.AppConfig{ConfigKey: "ai.model." + role, ConfigValue: model})
			}
			key := "local-test"
			if scenario == "disabled" {
				key = ""
			}
			center := configcenter.NewMemoryCenter(configs)
			rt := agent.NewRuntime(st, center, slog.New(slog.NewTextHandler(io.Discard, nil)), agent.RuntimeConfig{Models: agent.ModelConfig{BaseURL: mock.URL, APIKey: key, RequestTimeout: func() time.Duration {
				if scenario == "timeout" {
					return 150 * time.Millisecond
				}
				return 2 * time.Second
			}()}})
			server := NewServer(st, center, rt, slog.Default())
			session, err := st.CreateSession(ctx, "acct_user_001", "隔离故障验收")
			if err != nil {
				t.Fatal(err)
			}
			question := "查询资料参数"
			if scenario == "cart_clarification" {
				question = "加购"
			}
			msg, _, err := st.CreateUserMessage(ctx, domain.UserMessage{AccountID: "acct_user_001", SessionID: session.SessionID, ClientMessageID: scenario, Content: question})
			if err != nil {
				t.Fatal(err)
			}
			run, _, err := st.CreateTextRun(ctx, "acct_user_001", session.SessionID, msg.MessageID)
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan struct{})
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer close(done)
				if scenario == "writer_failure" || scenario == "terminal_write_failure" {
					w = &generationFailWriter{ResponseWriter: w, terminal: scenario == "terminal_write_failure"}
				}
				server.streamAgentRun(w, r, run, msg)
			}))
			defer api.Close()
			res, err := http.Get(api.URL)
			if err != nil {
				t.Fatal(err)
			}
			var events []domain.SSEEvent
			var text strings.Builder
			scan := bufio.NewScanner(res.Body)
			for scan.Scan() {
				line := scan.Text()
				if !strings.HasPrefix(line, "data: ") {
					continue
				}
				var e domain.SSEEvent
				if err = json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &e); err != nil {
					t.Fatal(err)
				}
				events = append(events, e)
				if e.Type == "text_delta" {
					text.WriteString(e.Delta)
					if scenario == "cancel" || scenario == "cancel_disconnect" {
						st.CancelTextRun(ctx, run.AccountID, run.RunID)
					}
					if scenario == "disconnect" || scenario == "cancel_disconnect" {
						res.Body.Close()
						break
					}
				}
			}
			res.Body.Close()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("cleanup did not finish")
			}
			rows, _ := st.ListAgentRunsPage(ctx, 1, 100)
			var saved domain.AgentRun
			for _, r := range rows {
				if r.RunID == run.RunID {
					saved = r
				}
			}
			if saved.Generation == nil {
				t.Fatal("generation not persisted")
			}
			g := saved.Generation
			want := "success"
			life := domain.RunStatusCompleted
			switch scenario {
			case "timeout", "protocol_error", "empty", "filtered_empty", "disabled", "upstream_http":
				want = "fallback"
			case "step_limit":
				// The synthetic provider refuses the reserved final-only call
				// and keeps proposing a tool; retain the real protocol failure.
				want = "error"
				life = domain.RunStatusFailed
			case "read_error", "premature_eof", "unclosed_final":
				want = "partial"
				life = domain.RunStatusFailed
			case "cancel", "cancel_disconnect":
				want = "partial"
				life = domain.RunStatusCanceled
			case "writer_failure":
				want = "fallback"
			}
			quality := "unknown"
			if scenario == "step_limit" {
				quality = "insufficient_evidence"
			}
			if g.GenerationStatus != want || saved.Status != life || g.AnswerQuality != quality {
				t.Fatalf("want %s/%s got %+v", life, want, saved)
			}
			if scenario == "cart_clarification" &&
				(saved.Content != "请确认要加入购物车的商品。" || len(saved.Blocks) != 0 || g.TerminationReason != "final_complete") {
				t.Fatalf("expected ReAct clarification without a cart write: %+v", saved)
			}
			if want == "partial" && (!strings.Contains(saved.Content, "正文") || strings.Contains(saved.Content, "回答服务暂时异常") || !g.HadPartialOutput) {
				t.Fatalf("partial lost/mixed: %+v", saved)
			}
			if want == "fallback" && !g.FallbackUsed {
				t.Fatal("fallback hidden")
			}
			if scenario == "recovery" && len(g.Issues) == 0 {
				t.Fatal("initial parse error lost")
			}
			if scenario == "aux_failure" && len(g.Issues) != 0 {
				t.Fatal("auxiliary error contaminated main state")
			}
			if g.DeliveryStatus != "persisted" {
				t.Fatalf("transport must not affect execution: %+v", g)
			}
			ends := 0
			for _, e := range events {
				if e.Type == "message_end" {
					ends++
					a, _ := json.Marshal(e.Generation)
					b, _ := json.Marshal(saved.Generation)
					if string(a) != string(b) || e.RunStatus != saved.Status {
						t.Fatal("SSE differs from persistence")
					}
				}
			}
			if scenario != "disconnect" && scenario != "cancel_disconnect" && scenario != "writer_failure" && scenario != "terminal_write_failure" && ends != 1 {
				t.Fatalf("end count %d", ends)
			}
			if scenario != "disconnect" && scenario != "cancel_disconnect" && scenario != "writer_failure" && scenario != "terminal_write_failure" && saved.Content != text.String() {
				t.Fatalf("saved/client text differ %q %q", saved.Content, text.String())
			}
			if saved.Status == domain.RunStatusCanceled {
				if _, ok := st.UpdateRunStatus(ctx, run.AccountID, run.RunID, domain.RunStatusCompleted); ok {
					t.Fatal("canceled overwritten")
				}
			}
			// Re-open a store and query history, not just the in-memory summary.
			again := store.NewMySQLStore(db)
			history, ok := again.GetSessionDetail(ctx, run.AccountID, session.SessionID)
			if !ok {
				t.Fatal("history unavailable")
			}
			trace := st.ListAgentTraceByRun(ctx, run.RunID)
			record := map[string]any{"scenario": scenario, "injection": "local generationmock; actual Runtime/HTTP + isolated MySQL", "events": events, "client_text": text.String(), "persisted": saved, "requeried_history": history, "trace": trace, "review": "not a factual quality evaluation"}
			if dir := os.Getenv("GENERATION_TEST_OUTPUT"); dir != "" {
				os.MkdirAll(dir, 0755)
				b, _ := json.MarshalIndent(record, "", "  ")
				if err = os.WriteFile(filepath.Join(dir, scenario+".json"), b, 0600); err != nil {
					t.Fatal(err)
				}
			}
			t.Logf("%s -> %s/%s reason=%s", scenario, saved.Status, g.GenerationStatus, g.TerminationReason)
		})
	}
}

type generationFailWriter struct {
	http.ResponseWriter
	statuses int
	terminal bool
}

func (w *generationFailWriter) Write(b []byte) (int, error) {
	if w.terminal && strings.Contains(string(b), "event: message_end") {
		return 0, io.ErrClosedPipe
	}
	if strings.Contains(string(b), "event: status") {
		w.statuses++
		if w.statuses == 2 && !w.terminal {
			return 0, io.ErrClosedPipe
		}
	}
	return w.ResponseWriter.Write(b)
}
func (w *generationFailWriter) Flush()                      { w.ResponseWriter.(http.Flusher).Flush() }
func (w *generationFailWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (s *Server) streamAgentRun(w http.ResponseWriter, r *http.Request, run domain.AgentRun, message domain.UserMessage) {
	done := make(chan struct{})
	go func() { defer close(done); s.executeTextRun(context.WithoutCancel(r.Context()), run, message) }()
	s.subscribeRunOutput(w, r, run.AccountID, run.RunID, 0)
	<-done
}
