package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

var phase3OperationTools = []string{"update_cart_item", "delete_cart_item", "cancel_order", "confirm_receipt", "claim_coupon", "create_product_review"}

func phase3Int(n int) *int    { return &n }
func phase3Bool(b bool) *bool { return &b }

func phase3StoreFixture(t *testing.T, tool string) (*MySQLStore, domain.ToolWriteRequest) {
	t.Helper()
	s := operationStoreFixture(t)
	ctx := context.Background()
	r := domain.ToolWriteRequest{Tool: tool}
	if tool == "claim_coupon" {
		_, err := s.db.Exec(`INSERT INTO coupons(coupon_id,name,scope,type,total_count,per_user_limit,start_at,end_at,status) VALUES('phase3_coupon','test','platform','fixed',100,10,DATE_SUB(NOW(),INTERVAL 1 DAY),DATE_ADD(NOW(),INTERVAL 1 DAY),'active')`)
		if err != nil {
			t.Fatal(err)
		}
		r.CouponID = "phase3_coupon"
		return s, r
	}
	cart, ok := s.AddCartItem(ctx, "acct_user_001", "p_mouse_001", "", 1)
	if !ok || len(cart.Items) != 1 {
		t.Fatal("seed cart")
	}
	if tool == "update_cart_item" || tool == "delete_cart_item" {
		r.CartItemID = cart.Items[0].CartItemID
		if tool == "update_cart_item" {
			r.UpdateQuantity = phase3Int(2)
			r.Selected = phase3Bool(false)
		}
		return s, r
	}
	orders, ok := s.CreateOrderFromCart(ctx, "acct_user_001")
	if !ok || len(orders) != 1 {
		t.Fatal("seed checkout")
	}
	r.OrderID = orders[0].OrderID
	switch tool {
	case "cancel_order":
		r.Reason = "用户取消"
	case "confirm_receipt":
		if _, err := s.db.Exec(`UPDATE orders SET status='shipped' WHERE order_id=?`, r.OrderID); err != nil {
			t.Fatal(err)
		}
	case "create_product_review":
		if _, err := s.db.Exec(`UPDATE orders SET status='completed' WHERE order_id=?`, r.OrderID); err != nil {
			t.Fatal(err)
		}
		r.OrderItemID = orders[0].Items[0].OrderItemID
		r.Rating = 5
		r.Content = "做工好"
		r.Tags = []string{}
	}
	return s, r
}

// Compare every business column, including inventory, timestamps, payment rows
// and generated identifiers. Identity rows deliberately survive failed attempts.
func phase3BusinessState(t *testing.T, s *MySQLStore) string {
	t.Helper()
	state := map[string]any{}
	for _, table := range []struct{ name, key string }{{"cart_items", "cart_item_id"}, {"products", "product_id"}, {"product_skus", "sku_id"}, {"orders", "order_id"}, {"order_items", "order_item_id"}, {"payments", "payment_id"}, {"coupons", "coupon_id"}, {"user_coupons", "user_coupon_id"}, {"product_reviews", "review_id"}} {
		rows, err := s.db.Query(`SELECT * FROM ` + table.name + ` ORDER BY ` + table.key)
		if err != nil {
			t.Fatal(err)
		}
		columns, err := rows.Columns()
		if err != nil {
			rows.Close()
			t.Fatal(err)
		}
		items := [][]any{}
		for rows.Next() {
			values := make([]any, len(columns))
			pointers := make([]any, len(columns))
			for i := range values {
				pointers[i] = &values[i]
			}
			if err = rows.Scan(pointers...); err != nil {
				rows.Close()
				t.Fatal(err)
			}
			items = append(items, values)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			t.Fatal(err)
		}
		state[table.name] = items
	}
	data, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func assertPhase3Snapshot(t *testing.T, snapshot domain.ToolOperationSnapshot, request domain.ToolWriteRequest) {
	t.Helper()
	switch request.Tool {
	case "update_cart_item":
		if snapshot.Cart == nil || len(snapshot.Cart.Items) != 1 || snapshot.Cart.Items[0].Quantity != 2 || snapshot.Cart.Items[0].Selected {
			t.Fatal("incomplete update snapshot", snapshot)
		}
	case "delete_cart_item":
		if snapshot.Cart == nil || len(snapshot.Cart.Items) != 0 {
			t.Fatal("incomplete deletion snapshot", snapshot)
		}
	case "cancel_order", "confirm_receipt":
		status := "canceled"
		if request.Tool == "confirm_receipt" {
			status = "completed"
		}
		if len(snapshot.Orders) != 1 || snapshot.Orders[0].Status != status || len(snapshot.Orders[0].Items) != 1 {
			t.Fatal("incomplete order snapshot", snapshot)
		}
	case "claim_coupon":
		if snapshot.UserCoupon == nil || snapshot.UserCoupon.Status != "unused" || snapshot.UserCoupon.Coupon.ClaimedCount != 1 || snapshot.UserCoupon.AccountID != "acct_user_001" {
			t.Fatal("incomplete coupon snapshot", snapshot)
		}
	case "create_product_review":
		if snapshot.Review == nil || snapshot.Review.Content != request.Content || snapshot.Review.OrderItemID != request.OrderItemID || snapshot.Review.Status != "visible" {
			t.Fatal("incomplete review snapshot", snapshot)
		}
	}
}

func TestPhase3SixToolSerialAndEightWayConcurrencyMySQL(t *testing.T) {
	for _, tool := range phase3OperationTools {
		t.Run(tool, func(t *testing.T) {
			s, request := phase3StoreFixture(t, tool)
			op := prepareOperation(t, s, "op_run_a", request)
			var executions atomic.Int32
			const n = 8
			start := make(chan struct{})
			results := make(chan domain.ToolOperationResult, n)
			errs := make(chan error, n)
			var wg sync.WaitGroup
			for i := 0; i < n; i++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					other := NewMySQLStore(s.db)
					other.toolOperationHook = func(stage string) error {
						if stage == "after_business" {
							executions.Add(1)
						}
						return nil
					}
					result, err := other.ExecuteToolOperation(context.Background(), op)
					results <- result
					errs <- err
				}()
			}
			close(start)
			wg.Wait()
			close(results)
			close(errs)
			for err := range errs {
				if err != nil {
					t.Fatal(err)
				}
			}
			executed := 0
			var first domain.ToolOperationSnapshot
			all := []domain.ToolOperationSnapshot{}
			for result := range results {
				all = append(all, result.Snapshot)
				if !result.Replayed {
					executed++
					first = result.Snapshot
				}
			}
			if executed != 1 || executions.Load() != 1 {
				t.Fatalf("executed=%d business=%d", executed, executions.Load())
			}
			assertPhase3Snapshot(t, first, request)
			for _, snapshot := range all {
				sameOperationSnapshot(t, first, snapshot)
			}
			state := phase3BusinessState(t, s)
			for i := 0; i < 2; i++ {
				result, err := NewMySQLStore(s.db).ExecuteToolOperation(context.Background(), op)
				if err != nil || !result.Replayed {
					t.Fatal(result, err)
				}
				sameOperationSnapshot(t, first, result.Snapshot)
			}
			if phase3BusinessState(t, s) != state {
				t.Fatal("serial replay changed business state")
			}
			var count int
			if err := s.db.QueryRow(`SELECT COUNT(*) FROM agent_tool_operation_results`).Scan(&count); err != nil || count != 1 {
				t.Fatal("execution record count", count, err)
			}
		})
	}
}

func TestPhase3SixToolRollbackLostResponseAndChangedStateMySQL(t *testing.T) {
	for _, tool := range phase3OperationTools {
		t.Run(tool, func(t *testing.T) {
			s, request := phase3StoreFixture(t, tool)
			op := prepareOperation(t, s, "op_run_a", request)
			ctx := context.Background()
			before := phase3BusinessState(t, s)
			s.toolOperationHook = func(stage string) error {
				if stage == "after_business" {
					return errors.New("injected before result")
				}
				return nil
			}
			if _, err := s.ExecuteToolOperation(ctx, op); err == nil {
				t.Fatal("fault accepted")
			}
			if phase3BusinessState(t, s) != before {
				t.Fatal("business transaction did not roll back completely")
			}
			var results, identities int
			if err := s.db.QueryRow(`SELECT COUNT(*) FROM agent_tool_operation_results`).Scan(&results); err != nil {
				t.Fatal(err)
			}
			if err := s.db.QueryRow(`SELECT COUNT(*) FROM agent_tool_operations`).Scan(&identities); err != nil {
				t.Fatal(err)
			}
			if results != 0 || identities != 1 {
				t.Fatal("rollback records", results, identities)
			}
			s.toolOperationHook = func(stage string) error {
				if stage == "after_commit" {
					return errors.New("lost response")
				}
				return nil
			}
			_, err := s.ExecuteToolOperation(ctx, op)
			assertOperationError(t, err, "operation_commit_unknown")
			var raw []byte
			if err = s.db.QueryRow(`SELECT result_json FROM agent_tool_operation_results WHERE account_id=? AND operation_id=?`, op.AccountID, op.OperationID).Scan(&raw); err != nil {
				t.Fatal(err)
			}
			var original domain.ToolOperationSnapshot
			if err = json.Unmarshal(raw, &original); err != nil {
				t.Fatal(err)
			}
			assertPhase3Snapshot(t, original, request)
			switch tool {
			case "update_cart_item":
				_, err = s.db.Exec(`DELETE FROM cart_items WHERE cart_item_id=?`, request.CartItemID)
			case "delete_cart_item":
				_, ok := s.AddCartItem(ctx, "acct_user_001", "p_mouse_001", "", 7)
				if !ok {
					t.Fatal("change cart")
				}
			case "cancel_order", "confirm_receipt":
				_, err = s.db.Exec(`UPDATE orders SET status='closed_timeout',cancel_reason='admin changed' WHERE order_id=?`, request.OrderID)
			case "claim_coupon":
				_, err = s.db.Exec(`UPDATE user_coupons SET status='used',used_at=NOW(),order_id='later_order' WHERE user_coupon_id=?`, original.UserCoupon.UserCouponID)
			case "create_product_review":
				_, err = s.db.Exec(`UPDATE product_reviews SET status='hidden',content='admin changed',merchant_reply='later reply' WHERE review_id=?`, original.Review.ReviewID)
			}
			if err != nil {
				t.Fatal(err)
			}
			changed := phase3BusinessState(t, s)
			other := NewMySQLStore(s.db)
			result, err := other.ExecuteToolOperation(ctx, op)
			if err != nil || !result.Replayed {
				t.Fatal(result, err)
			}
			sameOperationSnapshot(t, original, result.Snapshot)
			if phase3BusinessState(t, s) != changed {
				t.Fatal("replay depended on or modified today's state")
			}
			partial := fmt.Sprintf(`{"version":1,"tool":%q,"cart":{},"orders":[{}],"user_coupon":{"user_coupon_id":"x","coupon_id":"y"},"review":{"review_id":"x","order_item_id":"y"}}`, tool)
			for _, bad := range []struct {
				version int
				json    string
			}{{99, string(raw)}, {1, `{}`}, {1, partial}} {
				if _, err = s.db.Exec(`UPDATE agent_tool_operation_results SET result_version=?,result_json=? WHERE account_id=? AND operation_id=?`, bad.version, bad.json, op.AccountID, op.OperationID); err != nil {
					t.Fatal(err)
				}
				_, err = other.ExecuteToolOperation(ctx, op)
				assertOperationError(t, err, "operation_result_unavailable")
				if phase3BusinessState(t, s) != changed {
					t.Fatal("bad snapshot executed business")
				}
			}
		})
	}
}

func TestPhase3PresenceConflictsNoOpOwnershipAndDefaultsMySQL(t *testing.T) {
	s, r := phase3StoreFixture(t, "update_cart_item")
	ctx := context.Background()
	r.UpdateQuantity = nil
	r.Selected = phase3Bool(true) // Already true: a legitimate no-op.
	op := prepareOperation(t, s, "op_run_a", r)
	before := phase3BusinessState(t, s)
	if _, err := s.ExecuteToolOperation(ctx, op); err != nil {
		t.Fatal(err)
	}
	if phase3BusinessState(t, s) != before {
		t.Fatal("no-op mutated timestamps/business state")
	}
	changed := r
	changed.UpdateQuantity = phase3Int(1)
	_, err := s.PrepareToolOperation(ctx, op.AccountID, op.RunID, "", changed)
	assertOperationError(t, err, "operation_conflict")
	changed = r
	changed.Selected = phase3Bool(false)
	_, err = s.PrepareToolOperation(ctx, op.AccountID, op.RunID, op.OperationID, changed)
	assertOperationError(t, err, "operation_conflict")
	_, err = s.PrepareToolOperation(ctx, op.AccountID, op.RunID, op.OperationID, domain.ToolWriteRequest{Tool: "delete_cart_item", CartItemID: r.CartItemID})
	assertOperationError(t, err, "operation_conflict")
	missing := r
	missing.CartItemID = "missing_cart"
	missingOp := prepareOperation(t, s, "op_run_a", missing)
	_, err = s.ExecuteToolOperation(ctx, missingOp)
	assertOperationError(t, err, "operation_business_failed")
	if _, err = s.db.Exec(`UPDATE cart_items SET account_id='another_account' WHERE cart_item_id=?`, r.CartItemID); err != nil {
		t.Fatal(err)
	}
	other := prepareOperation(t, s, "op_run_b", r)
	_, err = s.ExecuteToolOperation(ctx, other)
	assertOperationError(t, err, "operation_business_failed")
	// These are identity comparisons, not permanent deduplication by parameters.
	for _, tool := range []string{"claim_coupon", "create_product_review"} {
		t.Run(tool, func(t *testing.T) {
			s, r := phase3StoreFixture(t, tool)
			a := prepareOperation(t, s, "op_run_a", r)
			if _, err := s.ExecuteToolOperation(ctx, a); err != nil {
				t.Fatal(err)
			}
			b := prepareOperation(t, s, "op_run_b", r)
			if a.OperationID == b.OperationID {
				t.Fatal("new Run reused ID")
			}
			_, err := s.ExecuteToolOperation(ctx, b)
			if tool == "claim_coupon" {
				if err != nil {
					t.Fatal(err)
				}
				var count int
				if err = s.db.QueryRow(`SELECT COUNT(*) FROM user_coupons WHERE coupon_id=?`, r.CouponID).Scan(&count); err != nil || count != 2 {
					t.Fatal(count, err)
				}
			} else {
				assertOperationError(t, err, "operation_business_failed")
			}
		})
	}
}

func phase3AdditionalRuns(t *testing.T, s *MySQLStore, n int) []string {
	t.Helper()
	runs := []string{}
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("phase3_race_%d", i)
		if _, err := s.db.Exec(`INSERT INTO agent_runs(run_id,account_id,session_id,message_id,status,trace_id,created_at,updated_at) VALUES(?,'acct_user_001','op_session',?,'running','op_trace',NOW(),NOW())`, id, id); err != nil {
			t.Fatal(err)
		}
		runs = append(runs, id)
	}
	return runs
}

func TestPhase3DifferentOperationCouponLimitsAndReviewUniquenessMySQL(t *testing.T) {
	for _, tc := range []struct {
		tool               string
		total, limit, want int
	}{{"claim_coupon", 3, 20, 3}, {"claim_coupon", 100, 2, 2}, {"create_product_review", 0, 0, 1}} {
		t.Run(fmt.Sprintf("%s/%d/%d", tc.tool, tc.total, tc.limit), func(t *testing.T) {
			s, r := phase3StoreFixture(t, tc.tool)
			if tc.tool == "claim_coupon" {
				if _, err := s.db.Exec(`UPDATE coupons SET total_count=?,per_user_limit=? WHERE coupon_id=?`, tc.total, tc.limit, r.CouponID); err != nil {
					t.Fatal(err)
				}
			}
			const n = 8
			runs := phase3AdditionalRuns(t, s, n)
			ops := []domain.ToolOperation{}
			for _, run := range runs {
				ops = append(ops, prepareOperation(t, s, run, r))
			}
			start := make(chan struct{})
			errs := make(chan error, n)
			var wg sync.WaitGroup
			for _, op := range ops {
				wg.Add(1)
				go func(op domain.ToolOperation) {
					defer wg.Done()
					<-start
					_, err := NewMySQLStore(s.db).ExecuteToolOperation(context.Background(), op)
					errs <- err
				}(op)
			}
			close(start)
			wg.Wait()
			close(errs)
			successes := 0
			for err := range errs {
				if err == nil {
					successes++
				} else {
					assertOperationError(t, err, "operation_business_failed")
				}
			}
			if successes != tc.want {
				t.Fatalf("committed=%d want=%d", successes, tc.want)
			}
			var count int
			table := "user_coupons"
			if tc.tool == "create_product_review" {
				table = "product_reviews"
			}
			if err := s.db.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&count); err != nil || count != tc.want {
				t.Fatal("rows", count, err)
			}
			if tc.tool == "claim_coupon" {
				var claimed int
				if err := s.db.QueryRow(`SELECT claimed_count FROM coupons WHERE coupon_id=?`, r.CouponID).Scan(&claimed); err != nil || claimed != count {
					t.Fatal("counter inconsistent", claimed, count, err)
				}
			}
		})
	}
}
