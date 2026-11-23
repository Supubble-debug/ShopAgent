package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
	"github.com/LYP-leo/xzxg-shop/backend/src/store"
)

func TestCartTargetPersistenceMySQL(t *testing.T) {
	db, r, _ := operationAgentFixture(t)
	st := r.store.(*store.MySQLStore)
	ctx := context.Background()
	// Fresh rag_phase1_test_* database only, automatically dropped by fixture.
	_, synthetic, _, _ := cartTargetFixture(t, true)
	ids := []string{"p_digital_020", "p_digital_006", "p_dummyjson_078", "p_digital_012"}
	cards := []domain.AgentBlock{}
	segments := []domain.AgentSegment{}
	for i, id := range ids {
		p := synthetic.products[id]
		_, e := db.Exec(`INSERT INTO products SELECT ?,merchant_id,?,'TestBrand',category_id,image_url,image_urls_json,price,market_price,50,'in_stock',tags_json,selling_points_json,recommend_reason,risk_notes_json,attributes_json,suitable_for_json,not_suitable_for_json,description,'active',50,created_at,updated_at FROM products WHERE product_id='p_mouse_001'`, id, p.Name)
		if e != nil {
			t.Fatal(e)
		}
		_, e = db.Exec(`INSERT INTO product_skus (sku_id,product_id,sku_name,price,stock_quantity,stock_status,specs_json,is_default) VALUES(?,?,?,100,50,'in_stock','{}',TRUE)`, p.SkuID, id, p.Name)
		if e != nil {
			t.Fatal(e)
		}
		b := domain.AgentBlock{Type: "product_card", Product: &p.ProductCard}
		cards = append(cards, b)
		segments = append(segments, domain.AgentSegment{Type: "text", Text: fmt.Sprintf("%d. %s", i+1, p.Name)}, domain.AgentSegment{Type: "block", Block: &b})
	}
	session, e := st.CreateSession(ctx, "acct_user_001", "isolated target resolver")
	if e != nil {
		t.Fatal(e)
	}
	previousMessage, _, e := st.CreateUserMessage(ctx, domain.UserMessage{AccountID: session.AccountID, SessionID: session.SessionID, ClientMessageID: "recommendation", Content: "推荐电脑"})
	if e != nil {
		t.Fatal(e)
	}
	previous, _, e := st.CreateRun(ctx, previousMessage.AccountID, session.SessionID, previousMessage.MessageID)
	if e != nil {
		t.Fatal(e)
	}
	raw, _ := json.Marshal(cards)
	segs, _ := json.Marshal(segments)
	if !st.UpdateRunResult(ctx, previous.AccountID, previous.RunID, "已展示四款商品", string(raw), `[]`, string(segs)) {
		t.Fatal("persist display")
	}
	st.UpdateRunStatus(ctx, previous.AccountID, previous.RunID, domain.RunStatusCompleted)
	newRun := func(query string) (domain.AgentRun, domain.UserMessage) {
		msg, _, err := st.CreateUserMessage(ctx, domain.UserMessage{AccountID: session.AccountID, SessionID: session.SessionID, ClientMessageID: fmt.Sprint("cart", query), Content: query})
		if err != nil {
			t.Fatal(err)
		}
		run, _, err := st.CreateRun(ctx, msg.AccountID, msg.SessionID, msg.MessageID)
		if err != nil {
			t.Fatal(err)
		}
		return run, msg
	}
	query := "往购物车里加两台第四款"
	run, _ := newRun(query)
	first, e := r.runFastCartAdd(ctx, run, query, func(domain.SSEEvent) error { return nil })
	if e != nil || len(first.Observations) != 1 || !first.Observations[0].OK {
		t.Fatal(first, e)
	}
	second, e := r.runFastCartAdd(ctx, run, query, func(domain.SSEEvent) error { return nil })
	if e != nil || len(second.Observations) != 1 || !second.Observations[0].OK || second.Observations[0].Operation.State != "replayed" {
		t.Fatal(second, e)
	}
	var id, sku string
	var quantity, count int
	if e = db.QueryRow(`SELECT product_id,sku_id,quantity FROM cart_items WHERE account_id=?`, run.AccountID).Scan(&id, &sku, &quantity); e != nil || id != "p_digital_012" || sku != "p_digital_012_1" || quantity != 2 {
		t.Fatal(id, sku, quantity, e)
	}
	if e = db.QueryRow(`SELECT COUNT(*) FROM agent_tool_operations WHERE run_id=?`, run.RunID).Scan(&count); e != nil || count != 1 {
		t.Fatal(count, e)
	}
	another, _ := newRun("往购物车里加一台第四款")
	third, e := r.runFastCartAdd(ctx, another, "往购物车里加一台第四款", func(domain.SSEEvent) error { return nil })
	if e != nil || len(third.Observations) != 1 || !third.Observations[0].OK {
		t.Fatal(third, e)
	}
	if e = db.QueryRow(`SELECT quantity FROM cart_items WHERE account_id=? AND product_id=? AND sku_id=?`, run.AccountID, id, sku).Scan(&quantity); e != nil || quantity != 3 {
		t.Fatal(quantity, e)
	}
	// Persisted backend clarification and source authorization survive a new
	// Runtime/context; the follow-up contains neither an action verb nor quantity.
	ambiguous := "往购物车里添加两台macbook"
	pending, _ := newRun(ambiguous)
	blocked, e := r.runFastCartAdd(ctx, pending, ambiguous, func(domain.SSEEvent) error { return nil })
	if e != nil || len(blocked.Observations) != 0 {
		t.Fatal(blocked, e)
	}
	st.UpdateRunResult(ctx, pending.AccountID, pending.RunID, blocked.LastText, `[]`, `[]`, `[]`)
	st.UpdateRunStatus(ctx, pending.AccountID, pending.RunID, domain.RunStatusCompleted)
	reply, _ := newRun("第四款")
	resolved, handled, e := r.runNonGuideAction(ctx, reply, runPlan{Route: "guide"}, "第四款", func(domain.SSEEvent) error { return nil })
	if e != nil || !handled || len(resolved.Observations) != 1 || !resolved.Observations[0].OK {
		t.Fatal(resolved, handled, e)
	}
	if e = db.QueryRow(`SELECT quantity FROM cart_items WHERE account_id=? AND product_id=? AND sku_id=?`, run.AccountID, id, sku).Scan(&quantity); e != nil || quantity != 5 {
		t.Fatal(quantity, e)
	}
}
