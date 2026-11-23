package agent

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

func TestCartSavingsFastAndReactReminderMySQL(t *testing.T) {
	for _, mode := range []string{"fast", "react"} {
		t.Run(mode, func(t *testing.T) {
			db, r, run := operationAgentFixture(t)
			for _, query := range []string{`DELETE FROM coupons`, `DELETE FROM promotion_rules`, `UPDATE product_skus SET price=100 WHERE product_id='p_mouse_001'`, `INSERT INTO coupons(coupon_id,name,scope,type,threshold_amount,discount_amount,total_count,per_user_limit,start_at,end_at,status) VALUES('reminder_coupon','满50减20','platform','fixed_amount',50,20,100,1,DATE_SUB(NOW(),INTERVAL 1 DAY),DATE_ADD(NOW(),INTERVAL 1 DAY),'active')`} {
				if _, err := db.Exec(query); err != nil {
					t.Fatal(err)
				}
			}
			events := []domain.SSEEvent{}
			emit := func(e domain.SSEEvent) error { events = append(events, e); return nil }
			if mode == "fast" {
				result, err := r.runFastCartAdd(context.Background(), run, "把 p_mouse_001 加入购物车", emit)
				if err != nil || !strings.Contains(result.LastText, "满50减20") || !strings.Contains(result.LastText, "20.00") {
					t.Fatalf("reminder missing: %s %v", result.LastText, err)
				}
			} else {
				r.llm = NewLLMClient(ModelConfig{APIKey: "local", BaseURL: "http://model.invalid"})
				calls := 0
				r.llm.http.Transport = writeToolRoundTripper(func(req *http.Request) (*http.Response, error) {
					calls++
					if calls == 1 {
						return readModelResponse(`{"type":"tool_call","tool":"add_cart_item","arguments":{"product_id":"p_mouse_001"}}`), nil
					}
					if !strings.Contains(readModelObservation(t, req), "reminder_coupon") {
						t.Fatal("model did not receive offer")
					}
					return readModelResponse("<final>已加购。</final>"), nil
				})
				result, err := r.runReactAgent(context.Background(), run, runPlan{Route: "non_guide", Intent: "cart_service"}, "把 p_mouse_001 加入购物车", nil, emit)
				if err != nil || calls != 2 || len(result.FinalBlocks) == 0 {
					t.Fatal("react blocks", err, calls, result.FinalBlocks)
				}
			}
			found := false
			for _, e := range events {
				if e.Block != nil && e.Block.Type == "coupon_list" && len(e.Block.Items) == 1 {
					found = true
					if e.Block.Items[0]["claimable"] != true || e.Block.Items[0]["coupon_id"] != "reminder_coupon" {
						t.Fatal("invalid offer card", e.Block)
					}
				}
			}
			if !found {
				t.Fatal("no deterministic coupon reminder card")
			}
			var count int
			if err := db.QueryRow(`SELECT COUNT(*) FROM user_coupons`).Scan(&count); err != nil || count != 0 {
				t.Fatal("unexpected auto claim", count, err)
			}
			var traces int
			if err := db.QueryRow(`SELECT COUNT(*) FROM agent_trace_events WHERE metadata_json LIKE '%reminder_coupon%'`).Scan(&traces); err != nil || traces == 0 {
				t.Fatal("offer absent from real trace", traces, err)
			}
		})
	}
}
