package httpapi

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LYP-leo/xzxg-shop/backend/internal/generationmock"
	"github.com/LYP-leo/xzxg-shop/backend/internal/ragtest"
	"github.com/LYP-leo/xzxg-shop/backend/src/agent"
	"github.com/LYP-leo/xzxg-shop/backend/src/configcenter"
	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
	"github.com/LYP-leo/xzxg-shop/backend/src/store"
)

func outputFixture(t *testing.T) (*store.MySQLStore, domain.AgentRun) {
	t.Helper()
	st := store.NewMySQLStore(ragtest.Open(t))
	m, _, err := st.CreateUserMessage(t.Context(), domain.UserMessage{AccountID: "acct_user_001", SessionID: "output_session", ClientMessageID: "output_message", Content: "fixture"})
	if err != nil {
		t.Fatal(err)
	}
	r, _, err := st.CreateTextRun(t.Context(), m.AccountID, m.SessionID, m.MessageID)
	if err != nil {
		t.Fatal(err)
	}
	return st, r
}

func TestTextRuntimePanicTerminatesMySQL(t *testing.T) {
	st, run := outputFixture(t)
	s := NewServer(st, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	s.executeTextRun(t.Context(), run, domain.UserMessage{}) // Inject an invalid runtime dependency.
	out, err := st.ReadRunOutput(t.Context(), run.AccountID, run.RunID, 0)
	if err != nil || out.Snapshot.Status != domain.RunStatusFailed || out.Snapshot.Generation.TerminationReason != "runtime_panic" || out.Events[len(out.Events)-1].Type != "message_end" {
		t.Fatal(out, err)
	}
}

func TestRunOutputReconnectHistoryLiveAndFinishedMySQL(t *testing.T) {
	st, run := outputFixture(t)
	server := NewServer(st, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = r.WithContext(context.WithValue(r.Context(), accountKey, domain.Account{AccountID: r.Header.Get("Account"), Role: domain.AccountRoleUser}))
		server.handleAgentRunTrace(w, r)
	}))
	defer api.Close()
	client := &http.Client{Timeout: 10 * time.Second}
	get := func(account, query string) *http.Response {
		req, _ := http.NewRequest("GET", api.URL+"/api/v1/agent/runs/"+run.RunID+"/events?after_seq="+query, nil)
		req.Header.Set("Account", account)
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	commit := func(events ...domain.SSEEvent) {
		t.Helper()
		if err := st.CommitRunOutput(t.Context(), run, events, false); err != nil {
			t.Fatal(err)
		}
	}
	run.Content = "前文"
	commit(domain.SSEEvent{Type: "message_start"}, domain.SSEEvent{Type: "text_delta", Delta: "前文"})
	res := get(run.AccountID, "0")
	scan := bufio.NewScanner(res.Body)
	next := func() domain.SSEEvent {
		t.Helper()
		for scan.Scan() {
			if strings.HasPrefix(scan.Text(), "data: ") {
				var e domain.SSEEvent
				if err := json.Unmarshal([]byte(strings.TrimPrefix(scan.Text(), "data: ")), &e); err != nil {
					t.Fatal(err)
				}
				return e
			}
		}
		t.Fatal("unexpected stream EOF", scan.Err())
		return domain.SSEEvent{}
	}
	if e := next(); e.Seq != 1 {
		t.Fatal(e)
	}
	if e := next(); e.Seq != 2 || e.Delta != "前文" {
		t.Fatal(e)
	}
	res.Body.Close() // Client loses the connection after applying seq 2.
	card := domain.AgentBlock{Type: "product_card"}
	run.Blocks = []domain.AgentBlock{card}
	commit(domain.SSEEvent{Type: "block_delta", Block: &card})
	res = get(run.AccountID, "1") // Persisted cursor intentionally lags applied UI.
	scan = bufio.NewScanner(res.Body)
	var seq int64 = 2
	text := "前文"
	cards := 0
	apply := func(e domain.SSEEvent) {
		if e.Seq <= seq {
			return
		}
		if e.Seq != seq+1 {
			t.Fatalf("gap: %d -> %d", seq, e.Seq)
		}
		seq = e.Seq
		if e.Type == "text_delta" {
			text += e.Delta
		}
		if e.Type == "block_delta" {
			cards++
		}
	}
	apply(next())
	apply(next())
	// The same subscription transitions from history to newly committed output.
	run.Content += "后文"
	commit(domain.SSEEvent{Type: "text_delta", Delta: "后文"})
	apply(next())
	run.Status = domain.RunStatusCompleted
	run.Generation = &domain.GenerationSummary{GenerationStatus: "success"}
	if err := st.CommitRunOutput(t.Context(), run, nil, true); err != nil {
		t.Fatal(err)
	}
	end := next()
	apply(end)
	if end.Snapshot == nil || end.Snapshot.Content != text || cards != 1 || seq != 5 {
		t.Fatalf("lost or duplicate state: %s %d %+v", text, cards, end)
	}
	for scan.Scan() {
	}
	res.Body.Close()
	// Completion while offline still replays the complete result and closes.
	res = get(run.AccountID, "0")
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if !strings.Contains(string(body), `"type": "message_end"`) && !strings.Contains(string(body), `"type":"message_end"`) {
		t.Fatal(string(body))
	}
	res = get("another_account", "0")
	res.Body.Close()
	if res.StatusCode != 404 {
		t.Fatal("foreign run readable", res.StatusCode)
	}
	res = get(run.AccountID, "999")
	res.Body.Close()
	if res.StatusCode != 400 {
		t.Fatal("invalid cursor accepted", res.StatusCode)
	}
}

func TestRunOutputTerminalAtomicCancelAndExpiryMySQL(t *testing.T) {
	st, run := outputFixture(t)
	run.Content = "已保存"
	if err := st.CommitRunOutput(t.Context(), run, []domain.SSEEvent{{Type: "text_delta", Delta: run.Content}}, false); err != nil {
		t.Fatal(err)
	}
	canceled, err := st.CancelTextRun(t.Context(), run.AccountID, run.RunID)
	if err != nil || canceled.Status != domain.RunStatusCanceled {
		t.Fatal(canceled, err)
	}
	if err = st.CommitRunOutput(t.Context(), run, []domain.SSEEvent{{Type: "text_delta", Delta: "不应出现"}}, false); err != store.ErrRunTerminal {
		t.Fatal(err)
	}
	if _, err = st.CancelTextRun(t.Context(), run.AccountID, run.RunID); err != nil {
		t.Fatal("cancel must be idempotent", err)
	}
	out, err := st.ReadRunOutput(t.Context(), run.AccountID, run.RunID, 0)
	if err != nil || len(out.Events) != 2 || out.Events[1].Snapshot.Status != out.Snapshot.Status || out.Snapshot.Content != "已保存" {
		t.Fatal(out, err)
	}
}

func TestRunOutputLeaseRestartAndCompactionMySQL(t *testing.T) {
	db := ragtest.Open(t)
	st := store.NewMySQLStore(db)
	r, _, err := st.CreateTextRun(t.Context(), "acct_user_001", "s", "restart_m")
	if err != nil {
		t.Fatal(err)
	}
	r.Content = "进程退出前已保存"
	if err = st.CommitRunOutput(t.Context(), r, []domain.SSEEvent{{Type: "text_delta", Delta: r.Content}}, false); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`UPDATE agent_run_streams SET deadline_at=DATE_SUB(NOW(6),INTERVAL 1 SECOND)`); err != nil {
		t.Fatal(err)
	}
	// New process/store cannot resume tools; expiry creates one failed terminal.
	restarted := store.NewMySQLStore(db)
	if err = restarted.MaintainRunOutput(t.Context()); err != nil {
		t.Fatal(err)
	}
	out, err := restarted.ReadRunOutput(t.Context(), r.AccountID, r.RunID, 0)
	if err != nil || out.Snapshot.Status != domain.RunStatusFailed || len(out.Events) != 2 || out.Snapshot.Generation.TerminationReason != "execution_expired" {
		t.Fatal(out, err)
	}
	if _, err = db.Exec(`UPDATE agent_run_streams SET finished_at=DATE_SUB(NOW(6),INTERVAL 8 DAY)`); err != nil {
		t.Fatal(err)
	}
	if err = restarted.MaintainRunOutput(t.Context()); err != nil {
		t.Fatal(err)
	}
	out, err = restarted.ReadRunOutput(t.Context(), r.AccountID, r.RunID, 0)
	if err != nil || !out.Reset || out.LastSeq != 2 || len(out.Events) != 0 || out.Snapshot.Content != r.Content {
		t.Fatal(out, err)
	}
	// Existing installations also retire old running rows with no event metadata.
	legacy, _, err := st.CreateRun(t.Context(), r.AccountID, "s", "legacy_m")
	if err != nil {
		t.Fatal(err)
	}
	ragtest.ApplyMigration(t, db, "008_run_output.sql")
	ragtest.ApplyMigration(t, db, "008_run_output.sql")
	if err = restarted.MaintainRunOutput(t.Context()); err != nil {
		t.Fatal(err)
	}
	saved, ok := st.GetAgentRun(t.Context(), legacy.AccountID, legacy.RunID)
	if !ok || saved.Status != domain.RunStatusFailed {
		t.Fatal(saved)
	}
}

func TestRunOutputTransactionRollbackMySQL(t *testing.T) {
	db := ragtest.Open(t)
	st := store.NewMySQLStore(db)
	r, _, err := st.CreateTextRun(t.Context(), "acct_user_001", "s", "rollback_m")
	if err != nil {
		t.Fatal(err)
	}
	// Inject an insert failure after the run snapshot UPDATE. Both must roll back.
	_, err = db.Exec(`CREATE TRIGGER reject_run_output BEFORE INSERT ON agent_run_output_events FOR EACH ROW SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT='injected output failure'`)
	if err != nil {
		t.Fatal(err)
	}
	r.Content = "must roll back"
	r.Status = domain.RunStatusCompleted
	r.Generation = &domain.GenerationSummary{GenerationStatus: "success"}
	if err = st.CommitRunOutput(t.Context(), r, nil, true); err == nil {
		t.Fatal("injection ignored")
	}
	saved, ok := st.GetAgentRun(t.Context(), r.AccountID, r.RunID)
	if !ok || saved.Status != domain.RunStatusRunning || saved.Content != "" {
		t.Fatal("partial terminal commit", saved)
	}
	_, err = db.Exec(`DROP TRIGGER reject_run_output`)
	if err != nil {
		t.Fatal(err)
	}
	if err = st.CommitRunOutput(t.Context(), r, nil, true); err != nil {
		t.Fatal(err)
	}
	out, err := st.ReadRunOutput(t.Context(), r.AccountID, r.RunID, 0)
	if err != nil || out.LastSeq != 1 || out.Events[0].Type != "message_end" {
		t.Fatal(out, err)
	}
}

func TestDetachedRuntimeDisconnectVersusCancelMySQL(t *testing.T) {
	for _, cancelUser := range []bool{false, true} {
		t.Run(map[bool]string{false: "disconnect", true: "cancel"}[cancelUser], func(t *testing.T) {
			db := ragtest.Open(t)
			st := store.NewMySQLStore(db)
			if err := st.MigrateToolOperations(t.Context()); err != nil {
				t.Fatal(err)
			}
			release := make(chan struct{})
			released := false
			upstreamCanceled := make(chan struct{}, 1)
			var executions atomic.Int32
			normal := generationmock.Handler("normal")
			model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var payload map[string]any
				body, _ := io.ReadAll(r.Body)
				_ = json.Unmarshal(body, &payload)
				r.Body = io.NopCloser(strings.NewReader(string(body)))
				if payload["stream"] != true {
					normal.ServeHTTP(w, r)
					return
				}
				executions.Add(1)
				w.Header().Set("Content-Type", "text/event-stream")
				delta := func(text string) {
					b, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]any{"content": text}}}})
					_, _ = w.Write([]byte("data: " + string(b) + "\n\n"))
					w.(http.Flusher).Flush()
				}
				delta("<final>" + strings.Repeat("前半正文，用来触发真实增量输出。", 20))
				select {
				case <-r.Context().Done():
					upstreamCanceled <- struct{}{}
					return
				case <-release:
				}
				delta("后半正文。</final>")
				_, _ = w.Write([]byte("data: [DONE]\n\n"))
			}))
			defer model.Close()
			defer func() {
				if !released {
					close(release)
				}
			}()
			center := configcenter.NewMemoryCenter([]domain.AppConfig{{ConfigKey: "memory.enabled", ConfigValue: "false"}, {ConfigKey: "ai.model.followups", ConfigValue: "test-followups"}})
			logger := slog.New(slog.NewTextHandler(io.Discard, nil))
			rt := agent.NewRuntime(st, center, logger, agent.RuntimeConfig{Models: agent.ModelConfig{APIKey: "local", BaseURL: model.URL, RequestTimeout: 5 * time.Second}})
			server := NewServer(st, center, rt, logger)
			session, err := st.CreateSession(t.Context(), "acct_user_001", "detached")
			if err != nil {
				t.Fatal(err)
			}
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				r = r.WithContext(context.WithValue(r.Context(), accountKey, domain.Account{AccountID: "acct_user_001", Role: domain.AccountRoleUser}))
				server.handleAgentSessionAction(w, r)
			}))
			defer api.Close()
			client := &http.Client{Timeout: 8 * time.Second}
			res, err := client.Post(api.URL+"/api/v1/agent/sessions/"+session.SessionID+"/messages:stream", "application/json", strings.NewReader(`{"client_message_id":"detached","content":"请回答资料参数"}`))
			if err != nil {
				t.Fatal(err)
			}
			scan := bufio.NewScanner(res.Body)
			var runID string
			for scan.Scan() {
				if strings.HasPrefix(scan.Text(), "data: ") {
					var e domain.SSEEvent
					_ = json.Unmarshal([]byte(strings.TrimPrefix(scan.Text(), "data: ")), &e)
					runID = e.RunID
					if e.Type == "text_delta" {
						break
					}
				}
			}
			res.Body.Close()
			if runID == "" {
				t.Fatal("no persisted start")
			}
			if cancelUser {
				if _, err = st.CancelTextRun(t.Context(), "acct_user_001", runID); err != nil {
					t.Fatal(err)
				}
				select {
				case <-upstreamCanceled:
				case <-time.After(2 * time.Second):
					t.Fatal("cancel did not stop in-flight model request")
				}
			} else {
				select {
				case <-upstreamCanceled:
					t.Fatal("network disconnect canceled model")
				case <-time.After(300 * time.Millisecond):
				}
				close(release)
				released = true
			}
			var out domain.RunOutput
			deadline := time.Now().Add(3 * time.Second)
			for time.Now().Before(deadline) {
				out, err = st.ReadRunOutput(t.Context(), "acct_user_001", runID, 0)
				if err != nil {
					t.Fatal(err)
				}
				if out.Snapshot.Status != domain.RunStatusRunning {
					break
				}
				time.Sleep(20 * time.Millisecond)
			}
			want := domain.RunStatusCompleted
			if cancelUser {
				want = domain.RunStatusCanceled
			}
			if out.Snapshot.Status != want || executions.Load() != 1 || out.Events[len(out.Events)-1].Type != "message_end" {
				t.Fatal(out, executions.Load())
			}
			if !cancelUser && !strings.Contains(out.Snapshot.Content, "后半正文") {
				t.Fatal("offline completion lost", out.Snapshot)
			}
		})
	}
}

func TestCancelBeforeStartResponseDoesNotExecuteMySQL(t *testing.T) {
	db := ragtest.Open(t)
	st := store.NewMySQLStore(db)
	s := NewServer(st, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	session, err := st.CreateSession(t.Context(), "acct_user_001", "cancel first")
	if err != nil {
		t.Fatal(err)
	}
	invoke := func(action string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/api/v1/agent/sessions/"+session.SessionID+"/"+action, strings.NewReader(`{"client_message_id":"cancel_first","content":"加购"}`))
		r = r.WithContext(context.WithValue(r.Context(), accountKey, domain.Account{AccountID: "acct_user_001", Role: domain.AccountRoleUser}))
		w := httptest.NewRecorder()
		s.handleAgentSessionAction(w, r)
		return w
	}
	canceled := invoke("messages:cancel")
	if canceled.Code != 200 {
		t.Fatal(canceled.Body.String())
	}
	retry := invoke("messages:stream")
	if retry.Code != 200 || !strings.Contains(retry.Body.String(), `"run_status":"canceled"`) {
		t.Fatal(retry.Body.String())
	}
	for _, table := range []string{"user_messages", "agent_runs"} {
		var n int
		if err = db.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&n); err != nil || n != 1 {
			t.Fatal(table, n, err)
		}
	}
	var starts int
	if err = db.QueryRow(`SELECT COUNT(*) FROM agent_trace_events WHERE stage='run' AND event_type='start'`).Scan(&starts); err != nil || starts != 0 {
		t.Fatal("canceled logical message executed", starts, err)
	}
}
