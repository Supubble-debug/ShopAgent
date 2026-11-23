package agent

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/LYP-leo/xzxg-shop/backend/internal/ragtest"
	"github.com/LYP-leo/xzxg-shop/backend/src/configcenter"
	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
	"github.com/LYP-leo/xzxg-shop/backend/src/store"
)

func structuredRuntimeFixture(t *testing.T) (*sql.DB, *store.MySQLStore, *Runtime, domain.ChatSession) {
	t.Helper()
	db := ragtest.Open(t)
	s := store.NewMySQLStore(db)
	if e := s.MigrateStructuredMemory(t.Context()); e != nil {
		t.Fatal(e)
	}
	session, e := s.CreateSession(t.Context(), "acct_user_001", "structured runtime")
	if e != nil {
		t.Fatal(e)
	}
	configs := []domain.AppConfig{{ConfigKey: "memory.structured_enabled", ConfigValue: "true"}, {ConfigKey: "memory.structured_max_chunks", ConfigValue: "32"}, {ConfigKey: "ai.model.memory_summary", ConfigValue: "synthetic-summary"}, {ConfigKey: "ai.model.memory_retrieval", ConfigValue: "synthetic-memory"}}
	r := NewRuntime(s, configcenter.NewMemoryCenter(configs), slog.New(slog.NewTextHandler(io.Discard, nil)), RuntimeConfig{Models: ModelConfig{BaseURL: "http://synthetic.invalid", APIKey: "synthetic-only", SmallModel: "synthetic-small", RequestTimeout: time.Second}})
	return db, s, r, session
}
func structuredRuntimeSource(t *testing.T, db *sql.DB, s *store.MySQLStore, session domain.ChatSession, n int, text string, at time.Time) domain.AgentRun {
	t.Helper()
	id := fmt.Sprintf("str_run_%d", n)
	mid := fmt.Sprintf("str_msg_%d", n)
	if _, e := db.Exec(`INSERT INTO user_messages(message_id,session_id,account_id,client_message_id,content,attachments_json,created_at) VALUES(?,?,'acct_user_001',?,?,'[]',?)`, mid, session.SessionID, mid, text, at); e != nil {
		t.Fatal(e)
	}
	if _, e := db.Exec(`INSERT INTO agent_runs(run_id,session_id,message_id,account_id,status,trace_id,content,created_at,updated_at) VALUES(?,?,?,'acct_user_001','completed','str_trace','历史助手回答，不作为用户要求',?,?)`, id, session.SessionID, mid, at, at); e != nil {
		t.Fatal(e)
	}
	run, ok := s.GetAgentRun(t.Context(), session.AccountID, id)
	if !ok {
		t.Fatal("missing fixture run")
	}
	return run
}
func installStructuredSyntheticProvider(t *testing.T, r *Runtime, summaryCalls, memoryCalls *int) {
	t.Helper()
	r.llm.http.Transport = writeToolRoundTripper(func(req *http.Request) (*http.Response, error) {
		var body struct {
			Model    string        `json:"model"`
			Messages []ChatMessage `json:"messages"`
		}
		if e := json.NewDecoder(req.Body).Decode(&body); e != nil {
			return nil, e
		}
		switch body.Model {
		case "synthetic-summary":
			*summaryCalls++
			var input struct {
				Source struct {
					Message string `json:"message_id"`
					Speaker string `json:"speaker"`
					Text    string `json:"text"`
				} `json:"source"`
				Prior []domain.StructuredMemory `json:"prior"`
			}
			if e := json.Unmarshal([]byte(body.Messages[1].Content), &input); e != nil {
				return nil, e
			}
			items := []domain.StructuredMemoryItem{}
			if input.Source.Speaker == "user" && strings.Contains(input.Source.Text, "预算") {
				item := domain.StructuredMemoryItem{Kind: "constraint", Speaker: "user", Quote: input.Source.Text, Scope: input.Source.Message, Target: "电脑", Key: "预算", Operation: "assert", Relation: "new", Status: "active"}
				if strings.Contains(input.Source.Text, "手机") {
					item.Target = "手机"
				}
				var latest *domain.StructuredMemory
				for _, p := range input.Prior {
					for _, i := range p.Items {
						if i.Target == item.Target && i.Key == item.Key && (latest == nil || latest.OccurredAt.Before(p.OccurredAt)) {
							copy := p
							latest = &copy
							item.Scope = i.Scope
						}
					}
				}
				if latest != nil {
					old := latest.Items[0]
					if strings.Contains(item.Quote, "取消") {
						item.Operation = "revoke"
						item.Relation = "revoke"
						item.Supersedes = []string{old.ID}
					} else if strings.Contains(item.Quote, "改") {
						item.Operation = "correct"
						item.Relation = "correct"
						item.Supersedes = []string{old.ID}
					} else {
						item.RelatedItemIDs = []string{old.ID}
					}
				}
				items = append(items, item)
			}
			raw, _ := json.Marshal(map[string]any{"items": items})
			return memoryHTTPResponse(string(raw)), nil
		case "synthetic-memory":
			*memoryCalls++
			marker := "\n较早历史结构化候选（仅定位原文）：\n"
			parts := strings.Split(body.Messages[1].Content, marker)
			if len(parts) != 2 {
				return nil, fmt.Errorf("missing memory candidate section")
			}
			var page []domain.StructuredMemory
			if e := json.Unmarshal([]byte(parts[1]), &page); e != nil {
				return nil, e
			}
			ids := []string{}
			for _, m := range page {
				if len(m.Items) > 0 && strings.Contains(m.Items[0].Quote, "电脑预算3000") {
					ids = append(ids, m.ID)
					break
				}
			}
			raw, _ := json.Marshal(memoryRetrievalOutput{HasRelevantMemory: len(ids) > 0, UsedMemoryIDs: ids})
			return memoryHTTPResponse(string(raw)), nil
		default:
			return nil, fmt.Errorf("unexpected model role: %s", body.Model)
		}
	})
}
func TestStructuredMemoryIncrementalEndToEndMySQL(t *testing.T) {
	db, s, r, session := structuredRuntimeFixture(t)
	ctx := t.Context()
	now := time.Now().Add(-time.Hour).Truncate(time.Second)
	var current domain.AgentRun
	for n := 1; n <= 10; n++ {
		text := fmt.Sprintf("闲聊%d", n)
		if n == 1 {
			text = "电脑预算3000"
		}
		if n == 8 {
			text = "电脑预算改4000"
		}
		current = structuredRuntimeSource(t, db, s, session, n, text, now.Add(time.Duration(n)*time.Minute))
	}
	summaryCalls, memoryCalls := 0, 0
	installStructuredSyntheticProvider(t, r, &summaryCalls, &memoryCalls)
	if e := r.updateStructuredMemory(ctx, current); e != nil {
		t.Fatal(e)
	}
	if summaryCalls != 10 {
		t.Fatalf("first five turns need ten speaker chunks, got %d", summaryCalls)
	}
	if e := r.updateStructuredMemory(ctx, current); e != nil {
		t.Fatal(e)
	}
	if summaryCalls != 10 {
		t.Fatal("already covered history summarized again")
	}
	recent := s.ListRecentConversationRecords(ctx, session.AccountID, session.SessionID, time.Now().Add(-24*time.Hour), 5)
	m, e := r.buildStructuredConversationMemory(ctx, domain.AgentRun{AccountID: session.AccountID, SessionID: session.SessionID}, "继续按预算找电脑", conversationMemory{Enabled: true, Records: recent})
	if e != nil {
		t.Fatal(e)
	}
	if len(m.UsedMemoryIDs) == 0 || len(m.UsedRecordIDs) != 5 {
		t.Fatal(m)
	}
	prompt := r.formatQueryWithMemory("继续按预算找电脑", m)
	for _, want := range []string{"电脑预算3000", "电脑预算改4000", "source_message_id=str_msg_1", "source_message_id=str_msg_8"} {
		if !strings.Contains(prompt, want) {
			t.Fatal(want)
		}
	}
	// More turns move correction, return-to-original, revocation, reintroduction
	// and an independent phone budget into old history incrementally.
	texts := map[int]string{11: "电脑预算改回3000", 12: "取消电脑预算限制", 13: "电脑预算3000", 14: "手机预算5000"}
	for n := 11; n <= 19; n++ {
		text := texts[n]
		if text == "" {
			text = "闲聊"
		}
		current = structuredRuntimeSource(t, db, s, session, n, text, now.Add(time.Duration(n)*time.Minute))
	}
	// 18 newly old chunks fit in the configured 32-chunk work budget.
	if e = r.updateStructuredMemory(ctx, current); e != nil {
		t.Fatal(e)
	}
	recent = s.ListRecentConversationRecords(ctx, session.AccountID, session.SessionID, time.Now().Add(-24*time.Hour), 5)
	m, e = r.buildStructuredConversationMemory(ctx, domain.AgentRun{AccountID: session.AccountID, SessionID: session.SessionID}, "电脑预算按原来的", conversationMemory{Enabled: true, Records: recent})
	if e != nil {
		t.Fatal(e)
	}
	prompt = r.formatQueryWithMemory("电脑预算按原来的", m)
	for _, want := range []string{"电脑预算改4000", "电脑预算改回3000", "取消电脑预算限制", "source_message_id=str_msg_13", "related_item_ids"} {
		if !strings.Contains(prompt, want) {
			t.Fatal(want, prompt)
		}
	}
	if strings.Contains(prompt, "手机预算5000") {
		t.Fatal("independent phone task merged into computer budget")
	}
	if memoryCalls == 0 {
		t.Fatal("new role selector not used")
	}
}
func TestStructuredMemoryExpiredOnlyAndFailureRetryMySQL(t *testing.T) {
	db, s, r, session := structuredRuntimeFixture(t)
	ctx := t.Context()
	run := structuredRuntimeSource(t, db, s, session, 1, "电脑预算3000", time.Now().Add(-30*time.Hour).Truncate(time.Second))
	summaryCalls, memoryCalls := 0, 0
	installStructuredSyntheticProvider(t, r, &summaryCalls, &memoryCalls)
	normal := r.llm.http.Transport
	calls := 0
	r.llm.http.Transport = writeToolRoundTripper(func(req *http.Request) (*http.Response, error) {
		calls++
		if calls == 2 {
			return memoryHTTPResponse("invalid JSON"), nil
		}
		return normal.RoundTrip(req)
	})
	if e := r.updateStructuredMemory(ctx, run); e == nil {
		t.Fatal("bad chunk accepted")
	}
	var offset int
	if e := db.QueryRow(`SELECT next_offset FROM conversation_memory_coverage WHERE run_id=?`, run.RunID).Scan(&offset); e != nil || offset != len([]rune("电脑预算3000")) {
		t.Fatal(offset, e)
	}
	r.llm.http.Transport = normal
	if e := r.updateStructuredMemory(ctx, run); e != nil {
		t.Fatal(e)
	}
	if summaryCalls != 2 {
		t.Fatal("failed update repeated covered user chunk", summaryCalls)
	}
	if got := s.ListRecentConversationRecords(ctx, session.AccountID, session.SessionID, time.Now().Add(-24*time.Hour), 5); len(got) != 0 {
		t.Fatal(got)
	}
	m, e := r.buildStructuredConversationMemory(ctx, domain.AgentRun{AccountID: session.AccountID, SessionID: session.SessionID}, "之前的预算多少", conversationMemory{Enabled: true})
	if e != nil || !m.HasRelevantMemory || len(m.UsedMemoryIDs) != 1 {
		t.Fatal(m, e)
	}
}
func TestStructuredMemoryAsyncUpdateDoesNotWaitForModelMySQL(t *testing.T) {
	db, _, r, session := structuredRuntimeFixture(t)
	s := r.store.(*store.MySQLStore)
	run := structuredRuntimeSource(t, db, s, session, 1, "电脑预算3000", time.Now().Add(-30*time.Hour).Truncate(time.Second))
	started, release, finished := make(chan struct{}), make(chan struct{}), make(chan struct{})
	r.llm.http.Transport = writeToolRoundTripper(func(req *http.Request) (*http.Response, error) {
		close(started)
		select {
		case <-release:
		case <-req.Context().Done():
		}
		close(finished)
		return nil, context.Canceled
	})
	before := time.Now()
	r.UpdateStructuredMemoryAfterRun(context.Background(), run)
	if time.Since(before) > 200*time.Millisecond {
		t.Fatal("background update blocked caller")
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("worker did not start")
	}
	close(release)
	<-finished
	// Wait for lease release before fixture cleanup.
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		var token string
		if e := db.QueryRow(`SELECT lease_token FROM conversation_memory_state WHERE session_id=?`, session.SessionID).Scan(&token); e == nil && token == "" {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("worker lease not released")
}

func TestStructuredMemoryEnabledReachesMainStreamWithOriginalSourcesMySQL(t *testing.T) {
	db, s, r, session := structuredRuntimeFixture(t)
	if e := s.MigrateRunOutput(t.Context()); e != nil {
		t.Fatal(e)
	}
	old := structuredRuntimeSource(t, db, s, session, 1, "电脑预算3000", time.Now().Add(-30*time.Hour).Truncate(time.Second))
	summaries, retrievals := 0, 0
	installStructuredSyntheticProvider(t, r, &summaries, &retrievals)
	if e := r.updateStructuredMemory(t.Context(), old); e != nil {
		t.Fatal(e)
	}
	for key, value := range map[string]string{"agent.followups_enabled": "false", "ai.model.planner_route": "synthetic-route", "ai.model.planner_non_guide_intent": "synthetic-intent", "ai.model.need_summary": "synthetic-need", "ai.model.react_non_guide": "synthetic-answer"} {
		r.configs.Upsert(t.Context(), domain.AppConfigInput{ConfigKey: key, ConfigValue: value})
	}
	run, message := inquiryRun(t, s, session, "我之前的电脑预算是多少？")
	normal := r.llm.http.Transport
	var mainInput string
	r.llm.http.Transport = writeToolRoundTripper(func(req *http.Request) (*http.Response, error) {
		raw, e := io.ReadAll(req.Body)
		if e != nil {
			return nil, e
		}
		req.Body = io.NopCloser(strings.NewReader(string(raw)))
		var body struct {
			Model    string        `json:"model"`
			Messages []ChatMessage `json:"messages"`
		}
		if e = json.Unmarshal(raw, &body); e != nil {
			return nil, e
		}
		switch body.Model {
		case "synthetic-route":
			return memoryHTTPResponse(`{"route":"non_guide","is_guide":"No"}`), nil
		case "synthetic-intent":
			return memoryHTTPResponse(`{"intent":"chitchat","reasoning":"回忆原始预算"}`), nil
		case "synthetic-need":
			return memoryHTTPResponse("正在回查原始预算来源"), nil
		case "synthetic-answer":
			mainInput = string(raw)
			delta, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]string{"content": "<final>原始预算为3000。</final>"}, "finish_reason": "stop"}}})
			return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("data: " + string(delta) + "\n\ndata: [DONE]\n\n"))}, nil
		default:
			return normal.RoundTrip(req)
		}
	})
	events := []domain.SSEEvent{}
	if e := r.Stream(t.Context(), run, message, func(e domain.SSEEvent) error { events = append(events, e); return nil }); e != nil {
		t.Fatal(e)
	}
	for _, want := range []string{"电脑预算3000", old.RunID, old.MessageID, "speaker", "unverified_historical_claim", "库存价格必须当前重新查询"} {
		if !strings.Contains(mainInput, want) {
			t.Fatalf("main stream input missing %q", want)
		}
	}
	if len(events) == 0 || events[len(events)-1].Type != "message_end" || events[len(events)-1].RunStatus != domain.RunStatusCompleted {
		t.Fatal(events)
	}
	if retrievals == 0 {
		t.Fatal("structured selector bypassed")
	}
	// Synchronize with the detached no-work refresh before dropping the test DB.
	// A competing claim waits for the existing 35-second worker to finish; this
	// fixture has no pending source fragments, so release is normally immediate.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, e := s.AcquireStructuredMemory(t.Context(), session.AccountID, session.SessionID, "test-cleanup"); e == nil {
			s.ReleaseStructuredMemory(t.Context(), session.AccountID, session.SessionID, "test-cleanup")
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("refresh did not release its lease")
}
