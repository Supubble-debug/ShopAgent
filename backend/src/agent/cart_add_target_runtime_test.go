package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

// End-to-end Runtime.Stream with synthetic provider responses only. The answer
// model must never be asked to guess targets or claim a write succeeded.
func TestCartTargetRuntimeStream(t *testing.T) {
	for _, tc := range []struct {
		label, q, id string
		n            int
		four         bool
	}{
		{"A_two", "往购物车里加两台14寸 pro", "p_digital_006", 2, false},
		{"A_one", "往购物车里加一台14寸 pro", "p_digital_006", 1, false},
		{"B_ambiguous", "往购物车里添加两台macbook", "", 2, false},
		{"C_fourth", "往购物车里加一台第四款", "p_digital_012", 1, true},
		{"C_full_name", "往购物车里加两台MacBook Pro 16英寸 (M5 Pro芯片)", "p_digital_012", 2, true},
		{"C_ambiguous14", "往购物车里加两台14寸Pro", "", 2, true},
	} {
		t.Run(tc.label, func(t *testing.T) {
			r, s, run, src := cartTargetFixture(t, tc.four)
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
					return memoryHTTPResponse(`{"has_relevant_memory":true,"used_record_ids":["display"],"referenced_product_ids":["p_digital_012","p_digital_020","p_digital_006"]}`), nil
				case "route":
					return memoryHTTPResponse(`{"route":"non_guide"}`), nil
				case "intent":
					return memoryHTTPResponse(`{"intent":"cart_service"}`), nil
				case "need":
					return memoryHTTPResponse("正在确认加购商品与数量。"), nil
				default:
					t.Errorf("unexpected answer/selection model call %q", in.Model)
					return memoryHTTPResponse("不应调用"), nil
				}
			})
			events := []domain.SSEEvent{}
			var eventMu sync.Mutex
			msg := src.Current
			msg.Content = tc.q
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
			if text == "" || (content != "" && text != content) || events[len(events)-1].Text != text || events[len(events)-1].RunStatus != domain.RunStatusCompleted {
				t.Fatal("inconsistent public channels", events)
			}
			if tc.id == "" {
				if len(s.writes) != 0 {
					t.Fatal(s.writes)
				}
			} else if len(s.writes) != 1 || s.writes[0] != (cartTargetWrite{tc.id, tc.id + "_1", tc.n}) {
				t.Fatal("wrong actual write", s.writes)
			}
			for _, tr := range s.ListAgentTrace(context.Background(), run.AccountID, run.RunID) {
				if tr.Stage == "tools" && tr.EventType == toolAddCartItem {
					var meta struct {
						Arguments struct {
							ProductID string `json:"product_id"`
							SkuID     string `json:"sku_id"`
							Quantity  int    `json:"quantity"`
						} `json:"arguments"`
						OK bool `json:"ok"`
					}
					if json.Unmarshal([]byte(tr.MetadataJSON), &meta) != nil || !meta.OK || meta.Arguments.ProductID != tc.id || meta.Arguments.Quantity != tc.n || meta.Arguments.SkuID != tc.id+"_1" {
						t.Fatal(tr)
					}
				}
			}
			if dir := os.Getenv("CART_TARGET_REPORT_DIR"); dir != "" {
				if e := os.MkdirAll(dir, 0755); e != nil {
					t.Fatal(e)
				}
				mu.Lock()
				data, e := json.MarshalIndent(map[string]any{"query": tc.q, "writes": s.writes, "events": events, "traces": s.ListAgentTrace(context.Background(), run.AccountID, run.RunID), "model_calls": calls}, "", "  ")
				mu.Unlock()
				if e != nil {
					t.Fatal(e)
				}
				if e = os.WriteFile(filepath.Join(dir, tc.label+".json"), data, 0644); e != nil {
					t.Fatal(e)
				}
			}
		})
	}
}
