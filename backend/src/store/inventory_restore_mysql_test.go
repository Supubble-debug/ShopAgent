package store

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

const (
	inventoryRestoreProductID = "p_mouse_001"
	inventoryRestoreSKUID     = "sku_mouse_001"
	inventoryRestoreAccountID = "acct_user_001"
	inventoryRestoreQuantity  = 5
)

// inventoryRestoreFixture starts from a stock level that is fully consumed by
// the test order, so out_of_stock and the exact restoration boundary are real.
func inventoryRestoreFixture(t *testing.T) *MySQLStore {
	t.Helper()
	s := operationStoreFixture(t)
	for _, query := range []string{
		`UPDATE products SET stock_quantity=5,stock_status='in_stock' WHERE product_id='p_mouse_001'`,
		`UPDATE product_skus SET stock_quantity=5,stock_status='in_stock' WHERE product_id='p_mouse_001' AND sku_id='sku_mouse_001'`,
	} {
		if _, err := s.db.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

func inventoryRestoreOrder(t *testing.T, s *MySQLStore) domain.Order {
	t.Helper()
	ctx := context.Background()
	if _, ok := s.AddCartItem(ctx, inventoryRestoreAccountID, inventoryRestoreProductID, inventoryRestoreSKUID, inventoryRestoreQuantity); !ok {
		t.Fatal("seed cart")
	}
	orders, ok := s.CreateOrderFromCart(ctx, inventoryRestoreAccountID)
	if !ok || len(orders) != 1 || len(orders[0].Items) != 1 {
		t.Fatalf("seed checkout: ok=%v orders=%+v", ok, orders)
	}
	order := orders[0]
	var skuID string
	var quantity int
	if err := s.db.QueryRow(`SELECT sku_id,quantity FROM order_items WHERE order_id=?`, order.OrderID).Scan(&skuID, &quantity); err != nil {
		t.Fatal(err)
	}
	if skuID != inventoryRestoreSKUID || quantity != inventoryRestoreQuantity {
		t.Fatalf("order item sku=%q quantity=%d", skuID, quantity)
	}
	assertInventoryRestoreState(t, s, 0, "out_of_stock")
	return order
}

func assertInventoryRestoreState(t *testing.T, s *MySQLStore, quantity int, status string) {
	t.Helper()
	var productQuantity, skuQuantity int
	var productStatus, skuStatus string
	if err := s.db.QueryRow(`SELECT stock_quantity,stock_status FROM products WHERE product_id=?`, inventoryRestoreProductID).Scan(&productQuantity, &productStatus); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT stock_quantity,stock_status FROM product_skus WHERE product_id=? AND sku_id=?`, inventoryRestoreProductID, inventoryRestoreSKUID).Scan(&skuQuantity, &skuStatus); err != nil {
		t.Fatal(err)
	}
	if productQuantity != quantity || productStatus != status {
		t.Fatalf("product stock=%d status=%q want stock=%d status=%q", productQuantity, productStatus, quantity, status)
	}
	if skuQuantity != quantity || skuStatus != status {
		t.Fatalf("sku stock=%d status=%q want stock=%d status=%q", skuQuantity, skuStatus, quantity, status)
	}
}

func assertOrderStatus(t *testing.T, s *MySQLStore, orderID, status string) {
	t.Helper()
	var got string
	if err := s.db.QueryRow(`SELECT status FROM orders WHERE order_id=?`, orderID).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != status {
		t.Fatalf("order status=%q want %q", got, status)
	}
}

func TestCancelOrderRestoresProductAndSKUStockMySQL(t *testing.T) {
	s := inventoryRestoreFixture(t)
	ctx := context.Background()
	order := inventoryRestoreOrder(t, s)

	canceled, ok := s.CancelOrder(ctx, inventoryRestoreAccountID, order.OrderID, "用户取消")
	if !ok || canceled.Status != "canceled" {
		t.Fatalf("cancel: ok=%v order=%+v", ok, canceled)
	}
	assertOrderStatus(t, s, order.OrderID, "canceled")
	assertInventoryRestoreState(t, s, inventoryRestoreQuantity, "in_stock")

	// A second cancellation must fail and must not add stock again.
	if _, ok := s.CancelOrder(ctx, inventoryRestoreAccountID, order.OrderID, "用户取消"); ok {
		t.Fatal("second cancellation unexpectedly succeeded")
	}
	assertOrderStatus(t, s, order.OrderID, "canceled")
	assertInventoryRestoreState(t, s, inventoryRestoreQuantity, "in_stock")

	var paymentStatus string
	if err := s.db.QueryRow(`SELECT status FROM payments WHERE order_id=?`, order.OrderID).Scan(&paymentStatus); err != nil || paymentStatus != "failed" {
		t.Fatalf("payment status=%q err=%v", paymentStatus, err)
	}
}

func TestExpirePendingOrdersRestoresProductAndSKUStockMySQL(t *testing.T) {
	s := inventoryRestoreFixture(t)
	ctx := context.Background()
	order := inventoryRestoreOrder(t, s)
	if _, err := s.db.Exec(`UPDATE orders SET payment_deadline_at=? WHERE order_id=?`, time.Now().Add(-time.Minute), order.OrderID); err != nil {
		t.Fatal(err)
	}

	if n := s.ExpirePendingOrders(ctx); n != 1 {
		t.Fatalf("expire closed=%d want 1", n)
	}
	assertOrderStatus(t, s, order.OrderID, "closed_timeout")
	assertInventoryRestoreState(t, s, inventoryRestoreQuantity, "in_stock")

	var paymentStatus string
	if err := s.db.QueryRow(`SELECT status FROM payments WHERE order_id=?`, order.OrderID).Scan(&paymentStatus); err != nil || paymentStatus != "expired" {
		t.Fatalf("payment status=%q err=%v", paymentStatus, err)
	}

	// A second expiry scan must not find the order and must not add stock again.
	if n := s.ExpirePendingOrders(ctx); n != 0 {
		t.Fatalf("second expire closed=%d want 0", n)
	}
	assertOrderStatus(t, s, order.OrderID, "closed_timeout")
	assertInventoryRestoreState(t, s, inventoryRestoreQuantity, "in_stock")
}

func inventoryRestoreConcurrently(n int, run func()) {
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			run()
		}()
	}
	close(start)
	wg.Wait()
}

func TestConcurrentCancelRestoresStockOnceMySQL(t *testing.T) {
	s := inventoryRestoreFixture(t)
	ctx := context.Background()
	order := inventoryRestoreOrder(t, s)

	const attempts = 8
	var cancellations atomic.Int32
	inventoryRestoreConcurrently(attempts, func() {
		if _, ok := NewMySQLStore(s.db).CancelOrder(ctx, inventoryRestoreAccountID, order.OrderID, "用户取消"); ok {
			cancellations.Add(1)
		}
	})
	if cancellations.Load() != 1 {
		t.Fatalf("successful cancellations=%d want 1", cancellations.Load())
	}
	assertOrderStatus(t, s, order.OrderID, "canceled")
	assertInventoryRestoreState(t, s, inventoryRestoreQuantity, "in_stock")

	if _, ok := s.CancelOrder(ctx, inventoryRestoreAccountID, order.OrderID, "用户取消"); ok {
		t.Fatal("serial repeat cancellation unexpectedly succeeded")
	}
	assertInventoryRestoreState(t, s, inventoryRestoreQuantity, "in_stock")
}

func TestConcurrentExpireRestoresStockOnceMySQL(t *testing.T) {
	s := inventoryRestoreFixture(t)
	ctx := context.Background()
	order := inventoryRestoreOrder(t, s)
	if _, err := s.db.Exec(`UPDATE orders SET payment_deadline_at=? WHERE order_id=?`, time.Now().Add(-time.Minute), order.OrderID); err != nil {
		t.Fatal(err)
	}

	const attempts = 8
	var closures atomic.Int32
	inventoryRestoreConcurrently(attempts, func() {
		if n := NewMySQLStore(s.db).ExpirePendingOrders(ctx); n == 1 {
			closures.Add(1)
		}
	})
	if closures.Load() != 1 {
		t.Fatalf("expiry closures=%d want 1", closures.Load())
	}
	assertOrderStatus(t, s, order.OrderID, "closed_timeout")
	assertInventoryRestoreState(t, s, inventoryRestoreQuantity, "in_stock")

	if n := s.ExpirePendingOrders(ctx); n != 0 {
		t.Fatalf("serial repeat expiry closed=%d want 0", n)
	}
	assertInventoryRestoreState(t, s, inventoryRestoreQuantity, "in_stock")
}

// Cancellation and timeout are two entry points to the same pending_payment
// transition. Racing them must still restore each order's stock exactly once.
func TestCancelAndExpireRaceRestoresStockOnceMySQL(t *testing.T) {
	s := inventoryRestoreFixture(t)
	ctx := context.Background()
	order := inventoryRestoreOrder(t, s)
	if _, err := s.db.Exec(`UPDATE orders SET payment_deadline_at=? WHERE order_id=?`, time.Now().Add(-time.Minute), order.OrderID); err != nil {
		t.Fatal(err)
	}

	const attempts = 8
	start := make(chan struct{})
	var wg sync.WaitGroup
	var cancellations atomic.Int32
	for i := 0; i < attempts*2; i++ {
		cancel := i%2 == 0
		wg.Add(1)
		go func() {
			defer wg.Done()
			other := NewMySQLStore(s.db)
			<-start
			if cancel {
				if _, ok := other.CancelOrder(ctx, inventoryRestoreAccountID, order.OrderID, "用户取消"); ok {
					cancellations.Add(1)
				}
				return
			}
			other.ExpirePendingOrders(ctx)
		}()
	}
	close(start)
	wg.Wait()
	if cancellations.Load() != 0 {
		t.Fatalf("cancellations past the deadline succeeded: %d", cancellations.Load())
	}
	assertOrderStatus(t, s, order.OrderID, "closed_timeout")
	assertInventoryRestoreState(t, s, inventoryRestoreQuantity, "in_stock")
}
