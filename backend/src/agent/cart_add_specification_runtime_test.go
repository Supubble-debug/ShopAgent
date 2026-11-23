package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

func TestCartSpecificationRuntimeStream(t *testing.T) {
	for _, tc := range []struct {
		name, q, id, sku string
		n                int
		history          bool
		pending          bool
	}{
		{"phones_second", "把3台刚才第二款加入购物车", "p_phone_max", "p_phone_max_256_orange", 3, true, false},
		{"fourth_reference", "请把刚才推荐的第四款加入购物车", "p_digital_012", "p_digital_012_1", 1, false, false},
		{"full_name", "把两台Apple iPhone 17 Pro Max 6.9英寸 A19 Pro 256GB加入购物车", "p_phone_max", "p_phone_max_256_orange", 2, false, false},
		{"joined_model", "给我加一台iPhoneX", "p_phone_x", "p_phone_x_256_orange", 1, false, false},
		{"sku_clarification", "把两台Apple iPhone 17 Pro Max 6.9英寸 A19 Pro 256GB加入购物车", "p_phone_max", "p_phone_max_256_blue", 2, false, true},
		{"past_not_authorized", "刚才已经把第二款加入购物车了", "", "", 0, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, s, run, src := specificationFixture(t)
			if tc.history {
				prior := s.runs["display"]
				prior.Blocks = nil
				prior.Segments = nil
				for i, id := range []string{"p_phone_pro", "p_phone_max"} {
					p := s.products[id].ProductCard
					b := domain.AgentBlock{Type: "product_card", Product: &p}
					prior.Blocks = append(prior.Blocks, b)
					prior.Segments = append(prior.Segments, domain.AgentSegment{Type: "text", Text: string(rune('1'+i)) + ". 推荐"}, domain.AgentSegment{Type: "block", Block: &b})
				}
				s.runs["display"] = prior
			} else if tc.name != "fourth_reference" {
				src.History = nil
			}
			if tc.pending {
				p := s.products[tc.id]
				p.SkuID = ""
				s.products[tc.id] = p
			}
			s.history = src.History
			for role, model := range map[string]string{modelRoleMemoryRetrieval: "memory", modelRolePlannerRoute: "route", modelRolePlannerNonGuide: "intent", modelRoleNeedSummary: "need"} {
				r.configs.Upsert(t.Context(), domain.AppConfigInput{ConfigKey: "ai.model." + role, ConfigValue: model})
			}
			var mu sync.Mutex
			calls := map[string]int{}
			r.llm.http.Transport = writeToolRoundTripper(func(req *http.Request) (*http.Response, error) {
				var in struct {
					Model string `json:"model"`
				}
				if e := json.NewDecoder(req.Body).Decode(&in); e != nil {
					return nil, e
				}
				mu.Lock()
				calls[in.Model]++
				mu.Unlock()
				switch in.Model {
				case "memory":
					return memoryHTTPResponse(`{"has_relevant_memory":false}`), nil
				case "route":
					return memoryHTTPResponse(`{"route":"non_guide"}`), nil
				case "intent":
					return memoryHTTPResponse(`{"intent":"cart_service"}`), nil
				case "need":
					return memoryHTTPResponse("正在核对商品和规格。"), nil
				default:
					t.Errorf("unexpected model call %s", in.Model)
					return memoryHTTPResponse("不应调用回答模型"), nil
				}
			})
			allEvents := [][]domain.SSEEvent{}
			clarifications := 0
			invoke := func(q string) string {
				events := []domain.SSEEvent{}
				var eventMu sync.Mutex
				msg := src.Current
				msg.Content = q
				msg.MessageID = run.MessageID
				if e := r.Stream(context.Background(), run, msg, func(e domain.SSEEvent) error {
					eventMu.Lock()
					defer eventMu.Unlock()
					events = append(events, e)
					return nil
				}); e != nil {
					t.Fatal(e)
				}
				eventMu.Lock()
				defer eventMu.Unlock()
				text, content, _ := preferenceEventChannels(events)
				last := events[len(events)-1]
				if text == "" || last.Type != "message_end" || last.Text != text || last.RunStatus != domain.RunStatusCompleted || (content != "" && content != text) {
					t.Fatal("inconsistent answer", events)
				}
				if strings.Contains(text, "请确认") || strings.Contains(text, "请补充") || strings.Contains(text, "请核对") {
					clarifications++
				}
				allEvents = append(allEvents, events)
				return text
			}
			answer := invoke(tc.q)
			if tc.pending {
				if len(s.writes) != 0 || !strings.Contains(answer, "颜色") || strings.Contains(answer, "具体哪款") {
					t.Fatal(answer, s.writes)
				}
				previous := run
				previous.Content = answer
				previous.Status = domain.RunStatusCompleted
				s.runs[run.RunID] = previous
				s.history = append(s.history, domain.ConversationRecord{RunID: run.RunID, MessageID: run.MessageID, AccountID: run.AccountID, SessionID: run.SessionID, UserQuery: tc.q, FinalAnswer: answer, CreatedAt: time.Now()})
				run.RunID = "sku_followup"
				run.MessageID = "sku_followup_message"
				answer = invoke("蓝色")
			}
			if tc.id == "" {
				if len(s.writes) != 0 {
					t.Fatal(s.writes)
				}
			} else if len(s.writes) != 1 || s.writes[0] != (cartTargetWrite{tc.id, tc.sku, tc.n}) {
				t.Fatal(answer, s.writes)
			}
			wantClarifications := 0
			if tc.pending {
				wantClarifications = 1
			}
			if tc.id != "" && clarifications != wantClarifications {
				t.Fatal("unnecessary or repeated identity clarification", clarifications, answer)
			}
			if dir := os.Getenv("CART_SPEC_REPORT_DIR"); dir != "" {
				if e := os.MkdirAll(dir, 0755); e != nil {
					t.Fatal(e)
				}
				mu.Lock()
				raw, _ := json.MarshalIndent(map[string]any{"query": tc.q, "answer": answer, "events": allEvents, "writes": s.writes, "clarification_count": clarifications, "catalog_queries": s.lookups, "model_calls": calls, "traces": s.ListAgentTrace(context.Background(), run.AccountID, "cart"), "followup_traces": s.ListAgentTrace(context.Background(), run.AccountID, "sku_followup")}, "", "  ")
				mu.Unlock()
				if e := os.WriteFile(filepath.Join(dir, tc.name+".json"), raw, 0644); e != nil {
					t.Fatal(e)
				}
			}
		})
	}
}
