package store

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

type phase3RaceResult struct {
	operation domain.ToolOperation
	result    domain.ToolOperationResult
	err       error
}

func phase3Race(s *MySQLStore, ops ...domain.ToolOperation) []phase3RaceResult {
	start := make(chan struct{})
	out := make(chan phase3RaceResult, len(ops))
	var wg sync.WaitGroup
	for _, op := range ops {
		wg.Add(1)
		go func(op domain.ToolOperation) {
			defer wg.Done()
			<-start
			r, err := NewMySQLStore(s.db).ExecuteToolOperation(context.Background(), op)
			out <- phase3RaceResult{op, r, err}
		}(op)
	}
	close(start)
	wg.Wait()
	close(out)
	results := []phase3RaceResult{}
	for r := range out {
		results = append(results, r)
	}
	return results
}

func TestPhase3PaymentCancellationRaceMySQL(t *testing.T) {
	for iteration := 0; iteration < 6; iteration++ {
		s, cancel := phase3StoreFixture(t, "cancel_order")
		payment := domain.ToolWriteRequest{Tool: "pay_order", OrderID: cancel.OrderID, Method: "mock_balance"}
		results := phase3Race(s, prepareOperation(t, s, "op_run_a", cancel), prepareOperation(t, s, "op_run_b", payment))
		var status, paymentStatus, transaction string
		if err := s.db.QueryRow(`SELECT o.status,p.status,p.transaction_no FROM orders o JOIN payments p ON p.order_id=o.order_id WHERE o.order_id=?`, cancel.OrderID).Scan(&status, &paymentStatus, &transaction); err != nil {
			t.Fatal(err)
		}
		winners := 0
		for _, r := range results {
			if r.err != nil {
				assertOperationError(t, r.err, "operation_business_failed")
				continue
			}
			winners++
			if len(r.result.Snapshot.Orders) != 1 || r.result.Snapshot.Orders[0].Status != status {
				t.Fatal("winner snapshot differs from committed state")
			}
		}
		if winners != 1 {
			t.Fatal("payment/cancel winners", winners)
		}
		switch status {
		case "canceled":
			if paymentStatus != "failed" || transaction != "" {
				t.Fatal(status, paymentStatus, transaction)
			}
		case "pending_ship":
			if paymentStatus != "success" || transaction == "" {
				t.Fatal(status, paymentStatus, transaction)
			}
		default:
			t.Fatal("invalid race state", status)
		}
	}
}

func TestPhase3CartMutationCheckoutRaceMySQL(t *testing.T) {
	for _, tool := range []string{"update_cart_item", "delete_cart_item"} {
		t.Run(tool, func(t *testing.T) {
			for iteration := 0; iteration < 6; iteration++ {
				s, mutation := phase3StoreFixture(t, tool)
				// Keep selection enabled so both update-first and checkout-first are meaningful.
				if tool == "update_cart_item" {
					mutation.Selected = nil
				}
				results := phase3Race(s, prepareOperation(t, s, "op_run_a", mutation), prepareOperation(t, s, "op_run_b", domain.ToolWriteRequest{Tool: "checkout"}))
				var count, quantity int
				if err := s.db.QueryRow(`SELECT COUNT(*),COALESCE(SUM(quantity),0) FROM order_items`).Scan(&count, &quantity); err != nil {
					t.Fatal(err)
				}
				var checkoutSuccess, mutationSuccess bool
				for _, r := range results {
					if r.err != nil {
						assertOperationError(t, r.err, "operation_business_failed")
						continue
					}
					if r.operation.Request.Tool == "checkout" {
						checkoutSuccess = true
						if len(r.result.Snapshot.Orders) != 1 || len(r.result.Snapshot.Orders[0].Items) != 1 || r.result.Snapshot.Orders[0].Items[0].Quantity != quantity {
							t.Fatal("checkout snapshot not committed state")
						}
					} else {
						mutationSuccess = true
						if r.result.Snapshot.Cart == nil {
							t.Fatal("missing cart snapshot")
						}
						if tool == "update_cart_item" && (len(r.result.Snapshot.Cart.Items) != 1 || r.result.Snapshot.Cart.Items[0].Quantity != 2) {
							t.Fatal("wrong historical update snapshot")
						}
					}
				}
				if tool == "delete_cart_item" {
					if checkoutSuccess == mutationSuccess {
						t.Fatal("delete vs checkout must have one winner")
					}
					if checkoutSuccess && (count != 1 || quantity != 1) {
						t.Fatal(count, quantity)
					}
				} else {
					if !checkoutSuccess || count != 1 {
						t.Fatal("update/checkout state", checkoutSuccess, count)
					}
					expected := 1
					if mutationSuccess {
						expected = 2
					}
					if quantity != expected {
						t.Fatal(quantity, expected)
					}
				}
				if operationQuantity(t, s) != 0 {
					t.Fatal("mutation resurrected checked-out cart")
				}
				var stock int
				if err := s.db.QueryRow(`SELECT stock_quantity FROM products WHERE product_id='p_mouse_001'`).Scan(&stock); err != nil || stock != 120-quantity {
					t.Fatal("inventory mismatch", stock, quantity, err)
				}
			}
		})
	}
}

func TestPhase3CancellationPaymentFailureRollsBackMySQL(t *testing.T) {
	s, r := phase3StoreFixture(t, "cancel_order")
	before := phase3BusinessState(t, s)
	op := prepareOperation(t, s, "op_run_a", r)
	if _, err := s.db.Exec(`CREATE TRIGGER phase3_reject_payment BEFORE UPDATE ON payments FOR EACH ROW SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT='injected payment update failure'`); err != nil {
		t.Fatal(err)
	}
	_, err := s.ExecuteToolOperation(context.Background(), op)
	assertOperationError(t, err, "operation_business_failed")
	if phase3BusinessState(t, s) != before {
		t.Fatal("order changed despite payment update error")
	}
	if _, ok := s.CancelOrder(context.Background(), "acct_user_001", r.OrderID, r.Reason); ok {
		t.Fatal("HTTP wrapper ignored payment update error")
	}
	if phase3BusinessState(t, s) != before {
		t.Fatal("HTTP cancellation was not atomic")
	}
}

func TestPhase3PaymentCancellationDeadlineAfterLockMySQL(t *testing.T) {
	for _, tool := range []string{"pay_order", "cancel_order"} {
		t.Run(tool, func(t *testing.T) {
			s, r := phase3StoreFixture(t, "cancel_order")
			r.Tool = tool
			if tool == "pay_order" {
				r.Reason = ""
				r.Method = "mock_balance"
			}
			op := prepareOperation(t, s, "op_run_a", r)
			ctx := context.Background()
			// Bind times as Go values so the driver's timezone conversion is identical
			// to production writes, rather than assuming the server's SQL NOW timezone.
			if _, err := s.db.Exec(`UPDATE orders SET payment_deadline_at=? WHERE order_id=?`, time.Now().Add(time.Second), r.OrderID); err != nil {
				t.Fatal(err)
			}
			var storedDeadline time.Time
			if err := s.db.QueryRow(`SELECT payment_deadline_at FROM orders WHERE order_id=?`, r.OrderID).Scan(&storedDeadline); err != nil {
				t.Fatal(err)
			}
			tx, err := s.db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			var id string
			if err = tx.QueryRow(`SELECT order_id FROM orders WHERE order_id=? FOR UPDATE`, r.OrderID).Scan(&id); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { _, err := NewMySQLStore(s.db).ExecuteToolOperation(ctx, op); done <- err }()
			// orders uses DATETIME(0): wait past the actual stored/rounded deadline.
			time.Sleep(max(0, time.Until(storedDeadline)+50*time.Millisecond))
			if err = tx.Commit(); err != nil {
				t.Fatal(err)
			}
			assertOperationError(t, <-done, "operation_business_failed")
			var status, payment string
			if err = s.db.QueryRow(`SELECT o.status,p.status FROM orders o JOIN payments p ON p.order_id=o.order_id WHERE o.order_id=?`, r.OrderID).Scan(&status, &payment); err != nil || status != "pending_payment" || payment != "pending" {
				t.Fatal(status, payment, err)
			}
		})
	}
}
