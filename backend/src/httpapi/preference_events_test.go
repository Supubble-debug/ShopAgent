package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LYP-leo/xzxg-shop/backend/internal/ragtest"
	"github.com/LYP-leo/xzxg-shop/backend/src/agent"
	"github.com/LYP-leo/xzxg-shop/backend/src/configcenter"
	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
	"github.com/LYP-leo/xzxg-shop/backend/src/store"
)

const preferenceModelText = "可以看看下面的选购结果"

func publicAnswerChannels(events []domain.SSEEvent) (text, content string) {
	for _, e := range events {
		if e.Type == "text_delta" {
			text += e.Delta
		}
		if e.Type == "content_delta" && e.Part != nil && e.Part.Type == "text" {
			content += e.Part.Content
		}
	}
	return
}
func checkPublicSnapshot(t *testing.T, run domain.AgentRun, want string) {
	t.Helper()
	if run.Content != want {
		t.Fatalf("inconsistent persisted content: %q want %q", run.Content, want)
	}
	var segments strings.Builder
	for _, s := range run.Segments {
		if s.Type == "text" {
			segments.WriteString(s.Text)
		}

	}
	if segments.String() != want {
		t.Fatalf("snapshot segments differ: %q / %q", segments.String(), want)
	}

}
func decodePreferenceReplay(t *testing.T, raw string) []domain.SSEEvent {
	t.Helper()
	events := []domain.SSEEvent{}
	for _, line := range strings.Split(raw, "\n") {
		if strings.HasPrefix(line, "data: ") {
			var e domain.SSEEvent
			if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &e); err != nil {
				t.Fatal(err)
			}
			events = append(events, e)
		}
	}
	return events
}

type preferenceReplayStore struct {
	*store.MySQLStore
	record func(string)
}

func (s preferenceReplayStore) SearchProductsChecked(ctx context.Context, query string, limit int) ([]domain.ProductCard, error) {
	s.record("search:" + query)
	return s.MySQLStore.SearchProductsChecked(ctx, query, limit)
}

func TestPreferenceAnswerPersistenceAndReplayMySQL(t *testing.T) {
	for _, mode := range []string{"verified_with_cards", "premature_final", "json_final", "partial", "generation_error", "canceled", "ordinary_stream", "ordinary_partial", "price_no_match", "bundle_budget", "brand_exclusion", "model_timeout"} {
		t.Run(mode, func(t *testing.T) {
			db := ragtest.Open(t)
			st := store.NewMySQLStore(db)
			ctx := t.Context()
			ordinary := strings.HasPrefix(mode, "ordinary_")
			query := "air就算了"
			switch {
			case ordinary:
				query = "推荐EventBook"
			case mode == "price_no_match":
				query = "推荐鼠标，预算1元以内。"
			case mode == "brand_exclusion":
				query = "推荐EventBook，不要AirBrand。"
			case mode == "bundle_budget":
				query = "推荐整套总预算5000元以内的手机。"
			}
			// Synthetic catalog and conversation only; ragtest drops the entire database.
			ids := []string{"p_event_air", "p_event_pro14", "p_event_pro16"}
			names := []string{"EventBook Air 13", "EventBook Pro 14", "EventBook Pro 16"}
			for i, id := range ids {
				_, err := db.Exec(`INSERT INTO products SELECT ?,merchant_id,?,'EventBrand',category_id,image_url,image_urls_json,price,market_price,20,'in_stock',tags_json,selling_points_json,recommend_reason,risk_notes_json,attributes_json,suitable_for_json,not_suitable_for_json,description,'active',50,created_at,updated_at FROM products WHERE product_id='p_mouse_001'`, id, names[i])
				if err != nil {
					t.Fatal(err)
				}
			}
			if mode == "brand_exclusion" {
				if _, err := db.Exec("UPDATE products SET brand='AirBrand' WHERE product_id=?", ids[0]); err != nil {
					t.Fatal(err)
				}
			}
			session, err := st.CreateSession(ctx, "acct_user_001", "isolated answer event guard")
			if err != nil {
				t.Fatal(err)
			}
			previousMessage, _, err := st.CreateUserMessage(ctx, domain.UserMessage{AccountID: "acct_user_001", SessionID: session.SessionID, ClientMessageID: "previous", Content: "推荐EventBook"})
			if err != nil {
				t.Fatal(err)
			}
			previous, _, err := st.CreateRun(ctx, previousMessage.AccountID, session.SessionID, previousMessage.MessageID)
			if err != nil {
				t.Fatal(err)
			}
			cards := []domain.AgentBlock{}
			for _, id := range ids {
				p, ok := st.GetProduct(ctx, id)
				if !ok {
					t.Fatal("catalog fixture missing")
				}
				card := p.ProductCard
				cards = append(cards, domain.AgentBlock{Type: "product_card", Product: &card})
			}
			raw, _ := json.Marshal(cards)
			if !st.UpdateRunResult(ctx, previous.AccountID, previous.RunID, "上一轮推荐", string(raw), `[]`, `[]`) {
				t.Fatal("fixture recommendation result")
			}
			st.UpdateRunStatus(ctx, previous.AccountID, previous.RunID, domain.RunStatusCompleted)
			message, _, err := st.CreateUserMessage(ctx, domain.UserMessage{AccountID: previous.AccountID, SessionID: session.SessionID, ClientMessageID: "current", Content: query})
			if err != nil {
				t.Fatal(err)
			}
			run, _, err := st.CreateTextRun(ctx, message.AccountID, message.SessionID, message.MessageID)
			if err != nil {
				t.Fatal(err)
			}
			release, started := make(chan struct{}), make(chan struct{})
			var once sync.Once
			unblock := func() { once.Do(func() { close(release) }) }
			defer unblock()
			steps := 0
			var callsMu sync.Mutex
			var calls []string
			record := func(call string) {
				callsMu.Lock()
				defer callsMu.Unlock()
				calls = append(calls, call)
			}
			model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				var in struct {
					Model    string              `json:"model"`
					Messages []agent.ChatMessage `json:"messages"`
				}
				if json.NewDecoder(req.Body).Decode(&in) != nil {
					w.WriteHeader(400)
					return
				}
				record(in.Model)
				complete := func(value string) {
					json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": value}}}})
				}
				switch in.Model {
				case "event-memory":
					b, _ := json.Marshal(map[string]any{"has_relevant_memory": true, "used_record_ids": []string{previous.RunID}, "referenced_product_ids": []string{}})
					complete(string(b))
					return
				case "event-route":
					complete(`{"route":"guide"}`)
					return
				case "event-intent":
					complete(`{"intent":"category_shop_brand","level":"P4A"}`)
					return
				case "event-need":
					complete("正在核对选购条件。")
					return
				case "event-preference":
					var input struct {
						ID   string `json:"source_message_id"`
						Text string `json:"user_text"`
					}
					json.Unmarshal([]byte(in.Messages[1].Content), &input)
					claim := map[string]any{"action": "exclude", "source_message_id": input.ID, "quote": input.Text}
					if !strings.Contains(in.Messages[0].Content, "独立判断") {
						claim["object"] = "air"
						claim["scope"] = "current_selection"
						claim["condition"] = ""
						claim = map[string]any{"claim": claim}
					}
					b, _ := json.Marshal(claim)
					complete(string(b))
					return
				case "event-answer":
				default:
					w.WriteHeader(400)
					return
				}
				steps++
				w.Header().Set("Content-Type", "text/event-stream")
				delta := func(value string) {
					b, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]string{"content": value}}}})
					fmt.Fprintf(w, "data: %s\n\n", b)
					w.(http.Flusher).Flush()
				}
				if mode != "premature_final" && mode != "json_final" && steps == 1 {
					search := "EventBook"
					negative := `,"negative":{"terms":["Air"]}`
					switch {
					case ordinary:
						negative = ""
					case mode == "brand_exclusion":
						negative = `,"negative":{"terms":["AirBrand"]}`
					case mode == "price_no_match":
						search, negative = "鼠标", ""
					case mode == "bundle_budget":
						search, negative = "手机", ""
					}
					delta(fmt.Sprintf(`{"type":"tool_call","tool":"search_products","arguments":{"query":%q%s,"llm_filter_enabled":false,"rerank_model_enabled":false}}`, search, negative))
					fmt.Fprint(w, "data: [DONE]\n\n")
					return
				}
				first := "<final>" + preferenceModelText
				if ordinary {
					first = "<final>第一段普通推荐。" + `<item>p_event_pro14</item><item>p_event_pro16</item>` + strings.Repeat("继续介绍商品。", 5)
				}
				if mode == "price_no_match" {
					first = "<final>这次没找到1元以内的鼠标"
				}
				if mode == "bundle_budget" {
					first = "<final>可以按整套预算比较各件商品"
				}
				if mode == "brand_exclusion" {
					first += `<item>p_event_air</item><item>p_event_pro14</item><item>p_event_pro16</item>`
				}
				if mode == "verified_with_cards" || mode == "partial" || mode == "canceled" || mode == "generation_error" || mode == "model_timeout" {
					first += `<item>p_event_pro14</item><navigation_action>{"title":"测试结构块","action":{"page":"products"}}</navigation_action><item>p_event_pro16</item>` + strings.Repeat("待核验文案。", 4)
				}
				if mode == "json_final" {
					first = `{"type":"final","text":"` + preferenceModelText + `"}`
				}
				delta(first)
				close(started)
				select {
				case <-release:
				case <-req.Context().Done():
					return
				}
				switch mode {
				case "partial", "canceled", "ordinary_partial":
					return
				case "generation_error":
					fmt.Fprint(w, "data: {\"error\":{\"message\":\"synthetic model failure\"}}\n\n")
					return
				case "json_final":
				default:
					delta("。</final>")
				}
				fmt.Fprint(w, "data: [DONE]\n\n")
			}))
			defer func() { unblock(); model.Close() }()
			configs := []domain.AppConfig{{ConfigKey: "memory.summary_enabled", ConfigValue: "false"}, {ConfigKey: "agent.followups_enabled", ConfigValue: "false"}}
			for role, name := range map[string]string{"memory_retrieval": "memory", "planner_route": "route", "planner_guide_intent": "intent", "need_summary": "need", "product_filter": "preference", "react_guide": "answer"} {
				configs = append(configs, domain.AppConfig{ConfigKey: "ai.model." + role, ConfigValue: "event-" + name})
			}
			center := configcenter.NewMemoryCenter(configs)
			logger := slog.New(slog.NewTextHandler(io.Discard, nil))
			rt := agent.NewRuntime(preferenceReplayStore{MySQLStore: st, record: record}, center, logger, agent.RuntimeConfig{Models: agent.ModelConfig{APIKey: "offline-local-only", BaseURL: model.URL, RequestTimeout: 5 * time.Second}})
			server := NewServer(st, center, rt, logger)
			base := context.Background()
			if mode == "model_timeout" {
				var stop context.CancelFunc
				base, stop = context.WithTimeout(base, 2*time.Second)
				defer stop()
			}
			workerDone := make(chan struct{})
			go func() { defer close(workerDone); server.executeTextRun(base, run, message) }()
			select {
			case <-started:
			case <-time.After(5 * time.Second):
				t.Fatal("model did not start")
			}
			before, err := st.ReadRunOutput(ctx, run.AccountID, run.RunID, 0)
			if err != nil {
				t.Fatal(err)
			}
			if ordinary {
				// The mock is still paused. The normal stream writes before completion,
				// but the output worker may take one batch tick to persist the deltas.
				deadline := time.Now().Add(3 * time.Second)
				for before.Snapshot.Content == "" && time.Now().Before(deadline) {
					time.Sleep(20 * time.Millisecond)
					before, err = st.ReadRunOutput(ctx, run.AccountID, run.RunID, 0)
					if err != nil {
						t.Fatal(err)
					}
				}
				if !strings.Contains(before.Snapshot.Content, "第一段普通推荐") || len(before.Snapshot.Blocks) != 2 {
					t.Fatal("ordinary prose and cards must be visible during generation", before.Snapshot)
				}
			}
			if mode == "canceled" {
				if _, err := st.CancelTextRun(ctx, run.AccountID, run.RunID); err != nil {
					t.Fatal(err)
				}
			}
			if mode != "model_timeout" {
				unblock()
			}
			select {
			case <-workerDone:
			case <-time.After(7 * time.Second):
				t.Fatal("worker did not terminate")
			}
			out, err := st.ReadRunOutput(ctx, run.AccountID, run.RunID, 0)
			if err != nil {
				t.Fatal(err)
			}
			text, content := publicAnswerChannels(out.Events)
			failed := mode == "partial" || mode == "generation_error" || mode == "canceled" || mode == "model_timeout"
			if text != content {
				t.Fatalf("persisted protocol mismatch: %q / %q", text, content)
			}
			if failed {
				if (text == "" && mode != "canceled") || out.Snapshot.Status == domain.RunStatusCompleted || out.Snapshot.Generation.GenerationStatus == "success" {
					t.Fatal("failed output persisted as success", out.Snapshot)
				}
			} else if mode == "ordinary_partial" {
				if text == "" || out.Snapshot.Status != domain.RunStatusFailed || out.Snapshot.Generation.GenerationStatus != "partial" || len(out.Snapshot.Blocks) != 2 {
					t.Fatal("ordinary partial answer must retain its delivered prose and cards", out.Snapshot)
				}
			} else {
				if text == "" || out.Snapshot.Status != domain.RunStatusCompleted {
					t.Fatal("verified output missing", out.Snapshot)
				}
			}
			if (mode == "price_no_match" || mode == "bundle_budget") && len(out.Snapshot.Blocks) != 0 {
				t.Fatal("unexpected cards in saved answer", out.Snapshot.Blocks)
			}
			if mode == "price_no_match" && text != "这次没找到1元以内的鼠标。" {
				t.Fatal("lost model budget explanation", text)
			}
			if mode == "bundle_budget" && text != "可以按整套预算比较各件商品。" {
				t.Fatal("bundle budget interrupted the answer", out.Snapshot)
			}
			if mode == "brand_exclusion" {
				blocks := out.Snapshot.Blocks
				if !strings.Contains(text, "EventBook Air 13，标价 ¥") || len(blocks) != 2 ||
					blocks[0].Product == nil || blocks[0].Product.ProductID != ids[1] ||
					blocks[1].Product == nil || blocks[1].Product.ProductID != ids[2] {
					t.Fatal("excluded brand or wrong card order", out.Snapshot)
				}
			}
			checkPublicSnapshot(t, out.Snapshot, text)
			terminal := out.Events[len(out.Events)-1]
			if terminal.Type != "message_end" || terminal.Snapshot == nil {
				t.Fatal("missing persistent terminal snapshot")
			}
			checkPublicSnapshot(t, *terminal.Snapshot, text)
			saved, ok := st.GetAgentRun(ctx, run.AccountID, run.RunID)
			if !ok {
				t.Fatal("run not saved")
			}
			checkPublicSnapshot(t, saved, text)
			records := st.ListRecentConversationRecords(ctx, run.AccountID, run.SessionID, time.Time{}, 10)
			currentInHistory := false
			for _, record := range records {
				if record.RunID == run.RunID {
					currentInHistory = true
					if record.FinalAnswer != text {
						t.Fatal("conversation history differs from the saved answer", record)
					}
				}
			}
			if currentInHistory != (saved.Status == domain.RunStatusCompleted) {
				t.Fatal("unexpected conversation history eligibility", saved.Status, currentInHistory)
			}
			// Resume with half the events already applied. Do not concatenate a snapshot
			// with deltas: snapshot is a replacement, per the existing protocol.
			cut := len(out.Events) / 2
			cursor := int64(0)
			if cut > 0 {
				cursor = out.Events[cut-1].Seq
			}
			replay := httptest.NewRecorder()
			req := httptest.NewRequest("GET", "/events", nil)
			server.subscribeRunOutput(replay, req, run.AccountID, run.RunID, cursor)
			tail := decodePreferenceReplay(t, replay.Body.String())
			combined := append(append([]domain.SSEEvent{}, out.Events[:cut]...), tail...)
			a, b := publicAnswerChannels(combined)
			if a != text || b != text {
				t.Fatal("reconnection duplicated/lost a text format", a, b, text)
			}
			for i, e := range combined {
				if e.Seq != int64(i+1) {
					t.Fatal("replay order/gap", e.Seq, i)
				}
			}
			if !reflect.DeepEqual(combined, out.Events) {
				t.Fatal("replayed events differ from the persisted stream")
			}
			if mode == "verified_with_cards" {
				kinds := []string{}
				for _, e := range combined {
					if e.Type == "content_delta" && e.Part != nil && e.Part.Type == "product_card" {
						kinds = append(kinds, e.Part.Product.ProductID)
					}
					if e.Type == "block_delta" && e.Block != nil {
						kinds = append(kinds, e.Block.Type)
					}
				}
				if !reflect.DeepEqual(kinds, []string{"p_event_pro14", "navigation_action", "p_event_pro16"}) {
					t.Fatal("persisted/replayed structures changed", kinds)
				}
			}
			traces := st.ListAgentTrace(ctx, run.AccountID, run.RunID)
			rawFound := false
			for _, tr := range traces {
				if strings.HasPrefix(tr.Stage, "react.") && strings.Contains(tr.MetadataJSON, preferenceModelText) {
					rawFound = true
				}
			}
			if !rawFound && !ordinary && mode != "bundle_budget" && mode != "price_no_match" {
				t.Fatal("admin raw debug output unexpectedly removed")
			}
			// Exercise the actual compacted reconnect path on this isolated DB only.
			if _, err := db.Exec(`UPDATE agent_run_streams SET finished_at=DATE_SUB(NOW(6),INTERVAL 8 DAY) WHERE run_id=?`, run.RunID); err != nil {
				t.Fatal(err)
			}
			if err := st.MaintainRunOutput(ctx); err != nil {
				t.Fatal(err)
			}
			compacted := httptest.NewRecorder()
			server.subscribeRunOutput(compacted, httptest.NewRequest("GET", "/events", nil), run.AccountID, run.RunID, 0)
			reset := decodePreferenceReplay(t, compacted.Body.String())
			if len(reset) != 1 || reset[0].Type != "snapshot" || reset[0].Snapshot == nil {
				t.Fatal("missing compacted snapshot", reset)
			}
			checkPublicSnapshot(t, *reset[0].Snapshot, text)
			for _, snap := range []domain.AgentRun{*terminal.Snapshot, saved, *reset[0].Snapshot} {
				if !reflect.DeepEqual(out.Snapshot.Blocks, snap.Blocks) || !reflect.DeepEqual(out.Snapshot.Segments, snap.Segments) || out.Snapshot.Status != snap.Status {
					t.Fatal("saved or reconnected snapshot changed answer order or state", snap)
				}
			}
			callsMu.Lock()
			recorded := append([]string(nil), calls...)
			callsMu.Unlock()
			if directory := os.Getenv("PREFERENCE_EVENT_REPORT_DIR"); directory != "" {
				if err := os.MkdirAll(directory, 0700); err != nil {
					t.Fatal(err)
				}
				data, _ := json.MarshalIndent(map[string]any{"kind": "isolated_MySQL_executeTextRun_Runtime_Stream_replay", "scenario": mode, "text_delta": text, "content_delta_text": content, "snapshot": out.Snapshot, "events": out.Events, "resume_cursor": strconv.FormatInt(cursor, 10), "replayed_events": tail, "compacted_snapshot_events": reset, "admin_debug_retained": rawFound, "calls": recorded, "saved": saved, "before": before.Snapshot, "history": currentInHistory}, "", "  ")
				if err := os.WriteFile(filepath.Join(directory, "mysql-"+mode+".json"), data, 0600); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}
