package agent

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

func TestCartSavingsReactReminderMySQL(t *testing.T) {
	db, st, r, session := inquiryFixture(t)
	ctx := t.Context()
	for _, query := range []string{
		`DELETE FROM coupons`, `DELETE FROM promotion_rules`,
		`INSERT INTO coupons(coupon_id,name,scope,type,threshold_amount,discount_amount,total_count,per_user_limit,start_at,end_at,status) VALUES('reminder_coupon','满50减20','platform','fixed_amount',50,20,100,1,DATE_SUB(NOW(),INTERVAL 1 DAY),DATE_ADD(NOW(),INTERVAL 1 DAY),'active')`,
	} {
		if _, err := db.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	earlier, _ := inquiryRun(t, st, session, "推荐两款 MacBook")
	pro, ok := st.GetProduct(ctx, "p_inquiry_pro")
	if !ok {
		t.Fatal("missing Pro fixture")
	}
	air, ok := st.GetProduct(ctx, "p_inquiry_air")
	if !ok {
		t.Fatal("missing Air fixture")
	}
	first := domain.AgentBlock{Type: "product_card", Product: &air.ProductCard}
	second := domain.AgentBlock{Type: "product_card", Product: &pro.ProductCard}
	blocks, _ := json.Marshal([]domain.AgentBlock{{Type: "product_refs", ProductIDs: []string{"p_inquiry_pro", "p_inquiry_air"}}, first, second})
	segments, _ := json.Marshal([]domain.AgentSegment{{Type: "block", Block: &first}, {Type: "block", Block: &second}})
	if !st.UpdateRunResult(ctx, earlier.AccountID, earlier.RunID, "已展示两款电脑。", string(blocks), `[]`, string(segments)) {
		t.Fatal("persist recommendation")
	}
	st.UpdateRunStatus(ctx, earlier.AccountID, earlier.RunID, domain.RunStatusCompleted)

	models := ModelConfig{APIKey: "local-test", BaseURL: "http://model.invalid"}
	r.baseConfig.Models = models
	r.llm = NewLLMClient(models)
	for role, model := range map[string]string{
		modelRoleMemoryRetrieval: "memory", modelRolePlannerRoute: "route", modelRolePlannerNonGuide: "intent",
		modelRoleNeedSummary: "need", modelRoleReactNonGuide: "answer",
	} {
		setReadConfig(t, r, "ai.model."+role, model)
	}
	run, message := inquiryRun(t, st, session, "把第二款加两件")
	steps := 0
	r.llm.http.Transport = writeToolRoundTripper(func(req *http.Request) (*http.Response, error) {
		var in struct {
			Model    string
			Messages []ChatMessage
		}
		if err := json.NewDecoder(req.Body).Decode(&in); err != nil {
			return nil, err
		}
		switch in.Model {
		case "memory":
			// The authorization and display order survive an unselected memory.
			return memoryHTTPResponse(`{"has_relevant_memory":false}`), nil
		case "route":
			return memoryHTTPResponse(`{"route":"non_guide"}`), nil
		case "intent":
			return memoryHTTPResponse(`{"intent":"cart_service"}`), nil
		case "need":
			return memoryHTTPResponse("识别本轮加购请求。"), nil
		case "answer":
			steps++
			last := in.Messages[len(in.Messages)-1].Content
			if steps == 1 {
				for _, want := range []string{message.Content, earlier.RunID, `"position":1,"product_id":"p_inquiry_air"`, `"position":2,"product_id":"p_inquiry_pro"`, pro.Name} {
					if !strings.Contains(last, want) {
						t.Error("historical display evidence missing", want, last)
					}
				}
				if !strings.Contains(in.Messages[0].Content, "本次新增件数") {
					t.Error("missing quantity instructions")
				}
				return readModelResponse(fmt.Sprintf(`{"type":"tool_call","tool":"add_cart_item","arguments":{"product_id":%q,"sku_id":%q,"quantity":2}}`, pro.ProductID, pro.SkuID)), nil
			}
			if !strings.Contains(last, "reminder_coupon") || !strings.Contains(last, `"ok":true`) {
				t.Error("model did not receive successful cart and offer", last)
			}
			return readModelResponse("<final>已把两件 MacBook Pro 加入购物车，可领取满50减20券。</final>"), nil
		default:
			return nil, fmt.Errorf("unexpected model %s", in.Model)
		}
	})

	var cartBlocks, couponBlocks int
	var final domain.SSEEvent
	if err := r.Stream(ctx, run, message, func(e domain.SSEEvent) error {
		if e.Block != nil && e.Block.Type == "cart_state" {
			cartBlocks++
			if e.Block.Cart == nil || len(e.Block.Cart.Items) != 1 ||
				e.Block.Cart.Items[0].ProductID != pro.ProductID || e.Block.Cart.Items[0].Quantity != 2 {
				t.Error("invalid cart block", e.Block.Cart)
			}
		}
		if e.Block != nil && e.Block.Type == "coupon_list" {
			couponBlocks++
			if len(e.Block.Items) != 1 || e.Block.Items[0]["claimable"] != true ||
				e.Block.Items[0]["coupon_id"] != "reminder_coupon" || e.Block.Items[0]["additional_saving"] != "20.00" {
				t.Error("invalid coupon block", e.Block)
			}
		}
		if e.Type == "message_end" {
			final = e
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if steps != 2 || cartBlocks != 1 || couponBlocks != 1 || final.RunStatus != domain.RunStatusCompleted ||
		final.Generation.TerminationReason != "final_complete" || !strings.Contains(final.Text, "满50减20") {
		t.Fatal(steps, cartBlocks, couponBlocks, final)
	}
	var sku string
	var quantity, writes, claimed, traces int
	if err := db.QueryRow(`SELECT sku_id,quantity FROM cart_items WHERE account_id=? AND product_id=?`, run.AccountID, pro.ProductID).Scan(&sku, &quantity); err != nil || sku != pro.SkuID || quantity != 2 {
		t.Fatal(sku, quantity, err)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM agent_tool_operations WHERE run_id=?`, run.RunID).Scan(&writes); err != nil || writes != 1 {
		t.Fatal(writes, err)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM user_coupons`).Scan(&claimed); err != nil || claimed != 0 {
		t.Fatal(claimed, err)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM agent_trace_events WHERE run_id=? AND metadata_json LIKE '%reminder_coupon%'`, run.RunID).Scan(&traces); err != nil || traces == 0 {
		t.Fatal(traces, err)
	}
}
