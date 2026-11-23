package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
	"github.com/LYP-leo/xzxg-shop/backend/src/store"
)

func TestCartSpecificationPersistenceMySQL(t *testing.T) {
	db, r, _ := operationAgentFixture(t)
	st := r.store.(*store.MySQLStore)
	ctx := context.Background()
	_, catalog, _, _ := specificationFixture(t)
	for _, id := range []string{"p_phone_max", "p_phone_x", "p_phone_xr", "p_phone_xs", "p_digital_012"} {
		p := catalog.products[id]
		_, e := db.Exec(`INSERT INTO products SELECT ?,merchant_id,?,'Apple',category_id,image_url,image_urls_json,price,market_price,100,'in_stock',tags_json,selling_points_json,recommend_reason,risk_notes_json,attributes_json,suitable_for_json,not_suitable_for_json,description,'active',50,created_at,updated_at FROM products WHERE product_id='p_mouse_001'`, id, p.Name)
		if e != nil {
			t.Fatal(e)
		}
		skus := catalog.skus[id]
		if id == "p_digital_012" {
			skus = []domain.ProductSKU{{SkuID: id + "_32", SkuName: p.Name, Specs: map[string]string{"内存": "32GB", "颜色": "黑色"}}, {SkuID: id + "_64", SkuName: p.Name, Specs: map[string]string{"内存": "64GB", "颜色": "银色"}}}
		}
		for i, sku := range skus {
			raw, _ := json.Marshal(sku.Specs)
			_, e = db.Exec(`INSERT INTO product_skus(sku_id,product_id,sku_name,price,stock_quantity,stock_status,specs_json,is_default) VALUES(?,?,?,100,100,'in_stock',?,?)`, sku.SkuID, id, sku.SkuName, string(raw), i == 0)
			if e != nil {
				t.Fatal(e)
			}
		}
	}
	session, e := st.CreateSession(ctx, "acct_user_001", "isolated natural cart target/specification")
	if e != nil {
		t.Fatal(e)
	}
	counter := 0
	queries := map[string]string{}
	evidence := []map[string]any{}
	newRun := func(q string) domain.AgentRun {
		counter++
		msg, _, err := st.CreateUserMessage(ctx, domain.UserMessage{AccountID: session.AccountID, SessionID: session.SessionID, ClientMessageID: fmt.Sprint("spec", counter), Content: q})
		if err != nil {
			t.Fatal(err)
		}
		run, _, err := st.CreateRun(ctx, msg.AccountID, msg.SessionID, msg.MessageID)
		if err != nil {
			t.Fatal(err)
		}
		queries[run.RunID] = q
		return run
	}
	finish := func(run domain.AgentRun, text string) {
		if !st.UpdateRunResult(ctx, run.AccountID, run.RunID, text, `[]`, `[]`, `[]`) {
			t.Fatal("persist clarification")
		}
		st.UpdateRunStatus(ctx, run.AccountID, run.RunID, domain.RunStatusCompleted)
	}
	shown := newRun("推荐两款手机")
	blocks := []domain.AgentBlock{}
	for _, id := range []string{"p_phone_x", "p_phone_max"} {
		p, ok := st.GetProduct(ctx, id)
		if !ok {
			t.Fatal(id)
		}
		card := p.ProductCard
		blocks = append(blocks, domain.AgentBlock{Type: "product_card", Product: &card})
	}
	raw, _ := json.Marshal(blocks)
	if !st.UpdateRunResult(ctx, shown.AccountID, shown.RunID, "第一款X，第二款Max", string(raw), `[]`, `[]`) {
		t.Fatal("display fixture")
	}
	st.UpdateRunStatus(ctx, shown.AccountID, shown.RunID, domain.RunStatusCompleted)
	verifyWrite := func(run domain.AgentRun, res reactRunResult, id, sku string, n int) {
		t.Helper()
		if len(res.Observations) != 1 || !res.Observations[0].OK {
			t.Fatal(res)
		}
		var gotID, gotSKU string
		var quantity, operations int
		if err := db.QueryRow(`SELECT product_id,sku_id,quantity FROM cart_items WHERE account_id=?`, run.AccountID).Scan(&gotID, &gotSKU, &quantity); err != nil || gotID != id || gotSKU != sku || quantity != n {
			t.Fatal(gotID, gotSKU, quantity, err)
		}
		if err := db.QueryRow(`SELECT COUNT(*) FROM agent_tool_operations WHERE run_id=?`, run.RunID).Scan(&operations); err != nil || operations != 1 {
			t.Fatal(operations, err)
		}
		traces := st.ListAgentTrace(ctx, run.AccountID, run.RunID)
		calls := 0
		for _, tr := range traces {
			if tr.Stage == "tools" && tr.EventType == toolAddCartItem {
				var m struct {
					Arguments struct {
						ID  string `json:"product_id"`
						SKU string `json:"sku_id"`
						N   int    `json:"quantity"`
					} `json:"arguments"`
					OK bool `json:"ok"`
				}
				if json.Unmarshal([]byte(tr.MetadataJSON), &m) != nil || !m.OK || m.Arguments.ID != id || m.Arguments.N != n || m.Arguments.SKU != sku {
					t.Fatal(tr)
				}
				calls++
			}
		}
		if calls != 1 {
			t.Fatal("wrong tool call count", calls)
		}
		record := map[string]any{"kind": "isolated_sql_write", "query": queries[run.RunID], "run_id": run.RunID, "cart_row": map[string]any{"product_id": gotID, "sku_id": gotSKU, "quantity": quantity}, "operation_count": operations, "tool_call_count": calls, "traces": traces}
		evidence = append(evidence, record)
		t.Logf("isolated SQL cart product_id=%s sku_id=%s quantity=%d operations=%d tool_calls=%d", gotID, gotSKU, quantity, operations, calls)
	}
	for _, tc := range []struct {
		q, id, sku string
		n          int
	}{
		{"把3台刚才第二款加入购物车", "p_phone_max", "p_phone_max_256_orange", 3},
		{"把两台Apple iPhone 17 Pro Max 6.9英寸 A19 Pro 256GB加入购物车", "p_phone_max", "p_phone_max_256_orange", 2},
		{"给我加一台iPhoneX", "p_phone_x", "p_phone_x_256_orange", 1},
		{"把 p_digital_012 的64GB版本加两台", "p_digital_012", "p_digital_012_64", 2},
	} {
		if _, e = db.Exec(`DELETE FROM cart_items`); e != nil {
			t.Fatal(e)
		}
		run := newRun(tc.q)
		res, err := r.runFastCartAdd(ctx, run, tc.q, func(domain.SSEEvent) error { return nil })
		if err != nil {
			t.Fatal(err)
		}
		verifyWrite(run, res, tc.id, tc.sku, tc.n)
		replay, err := r.runFastCartAdd(ctx, run, tc.q, func(domain.SSEEvent) error { return nil })
		if err != nil || len(replay.Observations) != 1 || replay.Observations[0].Operation.State != "replayed" {
			t.Fatal(replay, err)
		}
		var quantity int
		if err = db.QueryRow(`SELECT quantity FROM cart_items WHERE account_id=?`, run.AccountID).Scan(&quantity); err != nil || quantity != tc.n {
			t.Fatal("duplicate write", quantity, err)
		}
		evidence = append(evidence, map[string]any{"kind": "same_run_replay", "query": tc.q, "run_id": run.RunID, "persisted_quantity_after_retry": quantity, "operation_state": replay.Observations[0].Operation.State, "operation_id": replay.Observations[0].Operation.OperationID})
		finish(run, res.LastText)
	}
	if _, e = db.Exec(`DELETE FROM cart_items`); e != nil {
		t.Fatal(e)
	}
	session, e = st.CreateSession(ctx, "acct_user_001", "isolated SKU clarification without displayed choice")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = db.Exec(`UPDATE product_skus SET is_default=FALSE WHERE product_id='p_phone_max'`); e != nil {
		t.Fatal(e)
	}
	q := "把两台Apple iPhone 17 Pro Max 6.9英寸 A19 Pro 256GB加入购物车"
	pending := newRun(q)
	first, err := r.runFastCartAdd(ctx, pending, q, func(domain.SSEEvent) error { return nil })
	if err != nil || len(first.Observations) != 0 || !strings.Contains(first.LastText, "颜色") || strings.Contains(first.LastText, "具体哪款") {
		t.Fatal(first, err)
	}
	var operations int
	if err = db.QueryRow(`SELECT COUNT(*) FROM agent_tool_operations WHERE run_id=?`, pending.RunID).Scan(&operations); err != nil || operations != 0 {
		t.Fatal(operations, err)
	}
	evidence = append(evidence, map[string]any{"kind": "sku_clarification", "query": q, "run_id": pending.RunID, "answer": first.LastText, "operation_count": operations, "traces": st.ListAgentTrace(ctx, pending.AccountID, pending.RunID)})
	finish(pending, first.LastText)
	reply := newRun("蓝色")
	res, handled, err := r.runNonGuideAction(ctx, reply, runPlan{Route: "guide"}, "蓝色", func(domain.SSEEvent) error { return nil })
	if err != nil || !handled {
		t.Fatal(res, handled, err)
	}
	verifyWrite(reply, res, "p_phone_max", "p_phone_max_256_blue", 2)
	if directory := os.Getenv("CART_SPEC_REPORT_DIR"); directory != "" {
		if err = os.MkdirAll(directory, 0755); err != nil {
			t.Fatal(err)
		}
		raw, _ := json.MarshalIndent(map[string]any{"validation": "automatic rag_phase1_test_* database; dropped on cleanup; synthetic catalog only", "records": evidence}, "", "  ")
		if err = os.WriteFile(filepath.Join(directory, "isolated-sql-writes.json"), raw, 0644); err != nil {
			t.Fatal(err)
		}
	}
}
