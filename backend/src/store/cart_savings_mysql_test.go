package store

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

func savingsFixture(t *testing.T) *MySQLStore {
	t.Helper()
	s := operationStoreFixture(t)
	for _, query := range []string{
		`DELETE FROM user_coupons`, `DELETE FROM coupons`, `DELETE FROM promotion_rules`, `DELETE FROM cart_items`,
		`UPDATE products SET price=100,stock_quantity=100 WHERE product_id='p_mouse_001'`,
		`UPDATE product_skus SET price=100,stock_quantity=100 WHERE product_id='p_mouse_001'`,
		`INSERT INTO coupons(coupon_id,name,scope,type,threshold_amount,discount_amount,total_count,per_user_limit,start_at,end_at,status) VALUES('savings_coupon','满50减20','platform','fixed_amount',50,20,100,1,DATE_SUB(NOW(),INTERVAL 1 DAY),DATE_ADD(NOW(),INTERVAL 1 DAY),'active')`,
	} {
		if _, err := s.db.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.MigrateOrderDiscounts(context.Background()); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestCartSavingsDiscoveryDoesNotClaimAndReplaysMySQL(t *testing.T) {
	s := savingsFixture(t)
	ctx := context.Background()
	op := prepareOperation(t, s, "op_run_a", operationAddRequest)
	r, err := s.ExecuteToolOperation(ctx, op)
	if err != nil {
		t.Fatal(err)
	}
	if r.Snapshot.Savings == nil || r.Snapshot.Savings.Status != "ok" || len(r.Snapshot.Savings.Claimable) != 1 || r.Snapshot.Savings.Claimable[0].AdditionalSaving != "20.00" {
		t.Fatalf("missing offer: %+v", r.Snapshot.Savings)
	}
	var count int
	if err = s.db.QueryRow(`SELECT COUNT(*) FROM user_coupons`).Scan(&count); err != nil || count != 0 {
		t.Fatal("discovery claimed coupon", count, err)
	}
	if _, err = s.db.Exec(`UPDATE coupons SET status='inactive'`); err != nil {
		t.Fatal(err)
	}
	replay, err := NewMySQLStore(s.db).ExecuteToolOperation(ctx, op)
	if err != nil || !replay.Replayed || !reflect.DeepEqual(r.Snapshot.Savings, replay.Snapshot.Savings) {
		t.Fatal("advice replay changed", err)
	}
}

func TestCartSavingsCheckoutAmountsLifecycleAndReplayMySQL(t *testing.T) {
	for _, action := range []string{"pay", "cancel", "expire"} {
		t.Run(action, func(t *testing.T) {
			s := savingsFixture(t)
			ctx := context.Background()
			if _, ok := s.AddCartItem(ctx, "acct_user_001", "p_mouse_001", "", 1); !ok {
				t.Fatal("add")
			}
			owned, ok := s.ClaimCoupon(ctx, "acct_user_001", "savings_coupon")
			if !ok {
				t.Fatal("claim")
			}
			preview := s.PreviewCartDiscount(ctx, "acct_user_001")
			if preview.PayAmount != "80.00" {
				t.Fatal("preview", preview)
			}
			op := prepareOperation(t, s, "op_run_a", domain.ToolWriteRequest{Tool: "checkout"})
			r, err := s.ExecuteToolOperation(ctx, op)
			if err != nil {
				t.Fatal(err)
			}
			order := r.Snapshot.Orders[0]
			if order.TotalAmount != "100.00" || order.DiscountAmount != "20.00" || order.PayAmount != "80.00" || len(order.DiscountLines) != 1 {
				t.Fatalf("order %+v", order)
			}
			payment, ok := s.getLatestPayment(ctx, "acct_user_001", order.OrderID)
			if !ok || payment.Amount != "80.00" {
				t.Fatal("payment mismatch", payment)
			}
			var status, linked string
			if err = s.db.QueryRow(`SELECT status,order_id FROM user_coupons WHERE user_coupon_id=?`, owned.UserCouponID).Scan(&status, &linked); err != nil || status != "used" || linked != order.OrderID {
				t.Fatal(status, linked, err)
			}
			switch action {
			case "pay":
				_, paid, ok := s.PayOrder(ctx, "acct_user_001", order.OrderID, "mock_balance")
				if !ok || paid.Amount != "80.00" {
					t.Fatal("pay", paid)
				}
			case "cancel":
				if _, ok := s.CancelOrder(ctx, "acct_user_001", order.OrderID, "用户取消"); !ok {
					t.Fatal("cancel")
				}
			case "expire":
				if _, err = s.db.Exec(`UPDATE orders SET payment_deadline_at=? WHERE order_id=?`, time.Now().Add(-time.Minute), order.OrderID); err != nil {
					t.Fatal(err)
				}
				if n := s.ExpirePendingOrders(ctx); n != 1 {
					t.Fatal("expiry", n)
				}
			}
			if err = s.db.QueryRow(`SELECT status,order_id FROM user_coupons WHERE user_coupon_id=?`, owned.UserCouponID).Scan(&status, &linked); err != nil {
				t.Fatal(err)
			}
			if action == "pay" {
				if status != "used" || linked != order.OrderID {
					t.Fatal("paid coupon released")
				}
			} else {
				if status != "unused" || linked != "" {
					t.Fatal("unpaid coupon not released", status, linked)
				}
			}
			replay, err := NewMySQLStore(s.db).ExecuteToolOperation(ctx, op)
			if err != nil || !replay.Replayed {
				t.Fatal(err)
			}
			sameOperationSnapshot(t, r.Snapshot, replay.Snapshot)
		})
	}
}

func TestCartSavingsCheckoutRollbackAndReservationMySQL(t *testing.T) {
	s := savingsFixture(t)
	ctx := context.Background()
	_, _ = s.AddCartItem(ctx, "acct_user_001", "p_mouse_001", "", 1)
	if _, ok := s.ClaimCoupon(ctx, "acct_user_001", "savings_coupon"); !ok {
		t.Fatal("claim")
	}
	op := prepareOperation(t, s, "op_run_a", domain.ToolWriteRequest{Tool: "checkout"})
	s.toolOperationHook = func(stage string) error {
		if stage == "after_business" {
			return errors.New("fault")
		}
		return nil
	}
	if _, err := s.ExecuteToolOperation(ctx, op); err == nil {
		t.Fatal("missing failure")
	}
	var lines int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM order_discount_lines`).Scan(&lines); err != nil || lines != 0 {
		t.Fatal("discount rows not rolled back", err)
	}
	var status string
	if err := s.db.QueryRow(`SELECT status FROM user_coupons WHERE coupon_id='savings_coupon'`).Scan(&status); err != nil || status != "unused" {
		t.Fatal("coupon not rolled back", status, err)
	}
	s.toolOperationHook = func(stage string) error {
		if stage == "after_commit" {
			return errors.New("response lost")
		}
		return nil
	}
	if _, err := s.ExecuteToolOperation(ctx, op); err == nil {
		t.Fatal("missing lost-response failure")
	} else {
		assertOperationError(t, err, "operation_commit_unknown")
	}
	s.toolOperationHook = nil
	first, err := NewMySQLStore(s.db).ExecuteToolOperation(ctx, op)
	if err != nil || !first.Replayed {
		t.Fatal("lost-response recovery", err)
	}
	// New checkout operation cannot spend the same reserved coupon again.
	if _, ok := s.AddCartItem(ctx, "acct_user_001", "p_mouse_001", "", 1); !ok {
		t.Fatal("second add")
	}
	second := prepareOperation(t, s, "op_run_b", domain.ToolWriteRequest{Tool: "checkout"})
	r, err := s.ExecuteToolOperation(ctx, second)
	if err != nil {
		t.Fatal(err)
	}
	if first.Snapshot.Orders[0].PayAmount != "80.00" || r.Snapshot.Orders[0].PayAmount != "100.00" {
		t.Fatal("coupon spent twice")
	}
}

func TestCartSavingsEightWayCheckoutMySQL(t *testing.T) {
	s := savingsFixture(t)
	ctx := context.Background()
	cart, ok := s.AddCartItem(ctx, "acct_user_001", "p_mouse_001", "", 1)
	if !ok || cart.Savings == nil || len(cart.Savings.Claimable) != 1 {
		t.Fatal("HTTP wrapper did not return savings", cart)
	}
	if _, ok := s.ClaimCoupon(ctx, "acct_user_001", "savings_coupon"); !ok {
		t.Fatal("claim")
	}
	op := prepareOperation(t, s, "op_run_a", domain.ToolWriteRequest{Tool: "checkout"})
	var wg sync.WaitGroup
	results := make(chan domain.ToolOperationResult, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := NewMySQLStore(s.db).ExecuteToolOperation(ctx, op)
			if err != nil {
				t.Error(err)
				return
			}
			results <- r
		}()
	}
	wg.Wait()
	close(results)
	executed, count := 0, 0
	for r := range results {
		count++
		if !r.Replayed {
			executed++
		}
		if len(r.Snapshot.Orders) != 1 || r.Snapshot.Orders[0].PayAmount != "80.00" {
			t.Error("wrong concurrent result", r)
		}
	}
	var orders, used, lines int
	for _, check := range []struct {
		query string
		dest  *int
	}{{`SELECT COUNT(*) FROM orders`, &orders}, {`SELECT COUNT(*) FROM user_coupons WHERE status='used'`, &used}, {`SELECT COUNT(*) FROM order_discount_lines`, &lines}} {
		if err := s.db.QueryRow(check.query).Scan(check.dest); err != nil {
			t.Fatal(err)
		}
	}
	if count != 8 || executed != 1 || orders != 1 || used != 1 || lines != 1 {
		t.Fatal(count, executed, orders, used, lines)
	}
}

func TestCartSavingsAdviceFailureDoesNotUndoAddMySQL(t *testing.T) {
	s := savingsFixture(t)
	if _, err := s.db.Exec(`DROP TABLE promotion_rules`); err != nil {
		t.Fatal(err)
	}
	r, err := s.ExecuteToolOperation(context.Background(), prepareOperation(t, s, "op_run_a", operationAddRequest))
	if err != nil || r.Snapshot.Cart == nil || r.Snapshot.Savings == nil || r.Snapshot.Savings.Status != "unavailable" {
		t.Fatal("advice failure changed add result", r, err)
	}
	if n := operationQuantity(t, s); n != 1 {
		t.Fatal("add lost", n)
	}
}
