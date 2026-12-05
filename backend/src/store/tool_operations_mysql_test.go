package store

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/LYP-leo/xzxg-shop/backend/internal/ragtest"
	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

func operationStoreFixture(t *testing.T) *MySQLStore {
	t.Helper()
	db := ragtest.Open(t)
	ragtest.ApplyMigration(t, db, "005_tool_operations.sql")
	ragtest.ApplyMigration(t, db, "005_tool_operations.sql")
	s := NewMySQLStore(db)
	if err := s.MigrateToolOperations(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, run := range []string{"op_run_a", "op_run_b"} {
		if _, err := db.Exec(`INSERT INTO agent_runs(run_id,account_id,session_id,message_id,status,trace_id,created_at,updated_at) VALUES(?,'acct_user_001','op_session',?,'running','op_trace',NOW(),NOW())`, run, run); err != nil {
			t.Fatal(err)
		}
	}
	return s
}
func prepareOperation(t *testing.T, s *MySQLStore, run string, request domain.ToolWriteRequest) domain.ToolOperation {
	t.Helper()
	op, err := s.PrepareToolOperation(context.Background(), "acct_user_001", run, "", request)
	if err != nil {
		t.Fatal(err)
	}
	return op
}
func assertOperationError(t *testing.T, err error, code string) {
	t.Helper()
	var oe *domain.ToolOperationError
	if !errors.As(err, &oe) || oe.Code != code {
		t.Fatalf("want %s got %v", code, err)
	}
}
func sameOperationSnapshot(t *testing.T, a, b domain.ToolOperationSnapshot) {
	t.Helper()
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	var xx, yy any
	_ = json.Unmarshal(x, &xx)
	_ = json.Unmarshal(y, &yy)
	if !reflect.DeepEqual(xx, yy) {
		t.Fatalf("snapshot mismatch\n%s\n%s", x, y)
	}
}
func operationQuantity(t *testing.T, s *MySQLStore) int {
	t.Helper()
	var n int
	if err := s.db.QueryRow(`SELECT COALESCE(SUM(quantity),0) FROM cart_items WHERE account_id='acct_user_001' AND product_id='p_mouse_001'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

var operationAddRequest = domain.ToolWriteRequest{Tool: "add_cart_item", ProductID: "p_mouse_001", Quantity: 1}

func TestToolOperationIdentityAndConcurrentMySQL(t *testing.T) {
	s := operationStoreFixture(t)
	op := prepareOperation(t, s, "op_run_a", operationAddRequest)
	var prepared, committed int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM agent_tool_operations`).Scan(&prepared); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM agent_tool_operation_results`).Scan(&committed); err != nil {
		t.Fatal(err)
	}
	if prepared != 1 || committed != 0 {
		t.Fatalf("identity must commit before business: prepared=%d committed=%d", prepared, committed)
	}
	const n = 8
	var wg sync.WaitGroup
	results := make(chan domain.ToolOperationResult, n)
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			other := NewMySQLStore(s.db)
			identity, err := other.PrepareToolOperation(context.Background(), op.AccountID, op.RunID, "", operationAddRequest)
			if err == nil {
				if identity.OperationID != op.OperationID {
					err = errors.New("identity changed")
				} else {
					var result domain.ToolOperationResult
					result, err = other.ExecuteToolOperation(context.Background(), identity)
					results <- result
				}
			}
			errs <- err
		}()
	}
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
	for result := range results {
		if !result.Replayed {
			executed++
			first = result.Snapshot
		}
	}
	if executed != 1 || operationQuantity(t, s) != 1 {
		t.Fatalf("executed=%d quantity=%d", executed, operationQuantity(t, s))
	}
	other := NewMySQLStore(s.db)
	replay, err := other.ExecuteToolOperation(context.Background(), op)
	if err != nil || !replay.Replayed {
		t.Fatal(replay, err)
	}
	sameOperationSnapshot(t, first, replay.Snapshot)
	_, err = s.PrepareToolOperation(context.Background(), op.AccountID, op.RunID, op.OperationID, domain.ToolWriteRequest{Tool: "checkout"})
	assertOperationError(t, err, "operation_conflict")
	changed := operationAddRequest
	changed.Quantity = 2
	_, err = s.PrepareToolOperation(context.Background(), op.AccountID, op.RunID, op.OperationID, changed)
	assertOperationError(t, err, "operation_conflict")
	_, err = s.PrepareToolOperation(context.Background(), op.AccountID, op.RunID, "", changed)
	assertOperationError(t, err, "operation_conflict")
	forged := op
	forged.Request = changed
	forged.RequestJSON, _, _ = changed.Canonical()
	forged.RequestHash = operationHash(forged.RequestJSON)
	_, err = s.ExecuteToolOperation(context.Background(), forged)
	assertOperationError(t, err, "operation_conflict")
	op2 := prepareOperation(t, s, "op_run_b", operationAddRequest)
	if op2.OperationID == op.OperationID {
		t.Fatal("new intent reused ID")
	}
	if _, err = s.ExecuteToolOperation(context.Background(), op2); err != nil || operationQuantity(t, s) != 2 {
		t.Fatal(err, operationQuantity(t, s))
	}
	// Replaying the first operation must return its old cart rather than today's cart.
	replay, err = other.ExecuteToolOperation(context.Background(), op)
	if err != nil {
		t.Fatal(err)
	}
	sameOperationSnapshot(t, first, replay.Snapshot)
	_, err = s.PrepareToolOperation(context.Background(), "other_account", op.RunID, op.OperationID, operationAddRequest)
	assertOperationError(t, err, "operation_identity_invalid")
	_, err = s.PrepareToolOperation(context.Background(), op.AccountID, op.RunID, "invented_id", operationAddRequest)
	assertOperationError(t, err, "operation_not_found")
}

func TestToolOperationRollbackAndLostResponseMySQL(t *testing.T) {
	for _, tool := range []string{"add_cart_item", "checkout", "pay_order"} {
		t.Run(tool, func(t *testing.T) {
			s := operationStoreFixture(t)
			ctx := context.Background()
			request := operationAddRequest
			if tool != "add_cart_item" {
				if _, ok := s.AddCartItem(ctx, "acct_user_001", "p_mouse_001", "", 1); !ok {
					t.Fatal("seed cart")
				}
				request = domain.ToolWriteRequest{Tool: "checkout"}
			}
			if tool == "pay_order" {
				orders, ok := s.CreateOrderFromCart(ctx, "acct_user_001")
				if !ok {
					t.Fatal("seed order")
				}
				request = domain.ToolWriteRequest{Tool: "pay_order", OrderID: orders[0].OrderID, Method: "mock_balance"}
			}
			op := prepareOperation(t, s, "op_run_a", request)
			before := operationQuantity(t, s)
			var stock int
			_ = s.db.QueryRow(`SELECT stock_quantity FROM products WHERE product_id='p_mouse_001'`).Scan(&stock)
			s.toolOperationHook = func(stage string) error {
				if stage == "after_business" {
					return errors.New("injected before snapshot")
				}
				return nil
			}
			if _, err := s.ExecuteToolOperation(ctx, op); err == nil {
				t.Fatal("fault accepted")
			}
			if operationQuantity(t, s) != before {
				t.Fatal("cart did not roll back")
			}
			var afterStock, results, identities int
			_ = s.db.QueryRow(`SELECT stock_quantity FROM products WHERE product_id='p_mouse_001'`).Scan(&afterStock)
			_ = s.db.QueryRow(`SELECT COUNT(*) FROM agent_tool_operation_results`).Scan(&results)
			_ = s.db.QueryRow(`SELECT COUNT(*) FROM agent_tool_operations`).Scan(&identities)
			if afterStock != stock || results != 0 || identities != 1 {
				t.Fatalf("stock=%d/%d results=%d identities=%d", stock, afterStock, results, identities)
			}
			if tool == "checkout" {
				var count int
				_ = s.db.QueryRow(`SELECT COUNT(*) FROM orders`).Scan(&count)
				if count != 0 {
					t.Fatal("orders leaked")
				}
			}
			if tool == "pay_order" {
				var status, method string
				_ = s.db.QueryRow(`SELECT status,method FROM payments WHERE order_id=?`, request.OrderID).Scan(&status, &method)
				if status != "pending" || method != "mock" {
					t.Fatal("payment did not roll back", status, method)
				}
			}
			// A successful commit with its response lost must recover from the durable result.
			s.toolOperationHook = func(stage string) error {
				if stage == "after_commit" {
					return errors.New("response lost")
				}
				return nil
			}
			_, err := s.ExecuteToolOperation(ctx, op)
			assertOperationError(t, err, "operation_commit_unknown")
			other := NewMySQLStore(s.db)
			result, err := other.ExecuteToolOperation(ctx, op)
			if err != nil || !result.Replayed {
				t.Fatal(result, err)
			}
			again, err := other.ExecuteToolOperation(ctx, op)
			if err != nil {
				t.Fatal(err)
			}
			sameOperationSnapshot(t, result.Snapshot, again.Snapshot)
			if tool == "checkout" && operationQuantity(t, s) != 0 {
				t.Fatal("checkout replay read current cart")
			}
			if tool == "pay_order" && (len(result.Snapshot.Orders) != 1 || result.Snapshot.Orders[0].Status != "pending_ship" || result.Snapshot.Payment == nil) {
				t.Fatal("incomplete payment snapshot")
			}
		})
	}
}

func TestToolOperationWaitTimeoutAndRetirementMySQL(t *testing.T) {
	s := operationStoreFixture(t)
	op := prepareOperation(t, s, "op_run_a", operationAddRequest)
	entered := make(chan struct{})
	release := make(chan struct{})
	done := make(chan error, 1)
	s.toolOperationHook = func(stage string) error {
		if stage == "after_business" {
			close(entered)
			<-release
		}
		return nil
	}
	go func() { _, err := s.ExecuteToolOperation(context.Background(), op); done <- err }()
	<-entered
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	_, err := NewMySQLStore(s.db).ExecuteToolOperation(ctx, op)
	cancel()
	assertOperationError(t, err, "operation_waiting")
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	replay, err := NewMySQLStore(s.db).ExecuteToolOperation(context.Background(), op)
	if err != nil || !replay.Replayed || operationQuantity(t, s) != 1 {
		t.Fatal(replay, err)
	}
	// A retained tombstone rejects late retries instead of silently applying them again.
	if _, err = s.db.Exec(`UPDATE agent_tool_operations SET retired_at=NOW(6) WHERE account_id=? AND operation_id=?`, op.AccountID, op.OperationID); err != nil {
		t.Fatal(err)
	}
	if _, err = s.db.Exec(`DELETE FROM agent_tool_operation_results WHERE account_id=? AND operation_id=?`, op.AccountID, op.OperationID); err != nil {
		t.Fatal(err)
	}
	_, err = s.PrepareToolOperation(context.Background(), op.AccountID, op.RunID, "", operationAddRequest)
	assertOperationError(t, err, "operation_expired")
	_, err = s.ExecuteToolOperation(context.Background(), op)
	assertOperationError(t, err, "operation_expired")
	if operationQuantity(t, s) != 1 {
		t.Fatal("retired ID executed")
	}
}

func TestToolOperationCheckoutPaymentConcurrencyMySQL(t *testing.T) {
	for _, tool := range []string{"checkout", "pay_order"} {
		t.Run(tool, func(t *testing.T) {
			s := operationStoreFixture(t)
			ctx := context.Background()
			if _, ok := s.AddCartItem(ctx, "acct_user_001", "p_mouse_001", "", 1); !ok {
				t.Fatal("seed cart")
			}
			request := domain.ToolWriteRequest{Tool: tool}
			if tool == "pay_order" {
				orders, ok := s.CreateOrderFromCart(ctx, "acct_user_001")
				if !ok {
					t.Fatal("seed checkout")
				}
				request.OrderID = orders[0].OrderID
				request.Method = "mock_balance"
			}
			op := prepareOperation(t, s, "op_run_a", request)
			const n = 8
			results := make(chan domain.ToolOperationResult, n)
			errs := make(chan error, n)
			var wg sync.WaitGroup
			for i := 0; i < n; i++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					r, err := NewMySQLStore(s.db).ExecuteToolOperation(ctx, op)
					results <- r
					errs <- err
				}()
			}
			wg.Wait()
			close(results)
			close(errs)
			for err := range errs {
				if err != nil {
					t.Fatal(err)
				}
			}
			executed := 0
			var snapshot domain.ToolOperationSnapshot
			all := []domain.ToolOperationSnapshot{}
			for r := range results {
				all = append(all, r.Snapshot)
				if !r.Replayed {
					executed++
					snapshot = r.Snapshot
				}
			}
			if executed != 1 {
				t.Fatalf("%s executed %d times", tool, executed)
			}
			for _, v := range all {
				sameOperationSnapshot(t, snapshot, v)
			}
			var orders, successes, records int
			_ = s.db.QueryRow(`SELECT COUNT(*) FROM orders`).Scan(&orders)
			_ = s.db.QueryRow(`SELECT COUNT(*) FROM payments WHERE status='success'`).Scan(&successes)
			_ = s.db.QueryRow(`SELECT COUNT(*) FROM agent_tool_operation_results`).Scan(&records)
			if orders != 1 || records != 1 || operationQuantity(t, s) != 0 {
				t.Fatalf("orders=%d records=%d", orders, records)
			}
			if tool == "pay_order" && successes != 1 {
				t.Fatal("payment count", successes)
			}
		})
	}
}

func TestToolOperationBusinessFailureAndSnapshotVersionMySQL(t *testing.T) {
	s := operationStoreFixture(t)
	ctx := context.Background()
	op := prepareOperation(t, s, "op_run_a", domain.ToolWriteRequest{Tool: "checkout"})
	_, err := s.ExecuteToolOperation(ctx, op)
	assertOperationError(t, err, "operation_business_failed")
	var records int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM agent_tool_operation_results`).Scan(&records)
	if records != 0 {
		t.Fatal("failed operation left execution row")
	}
	if _, ok := s.AddCartItem(ctx, "acct_user_001", "p_mouse_001", "", 1); !ok {
		t.Fatal("seed cart")
	}
	first, err := s.ExecuteToolOperation(ctx, op)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.db.Exec(`UPDATE orders SET status='canceled' WHERE order_id=?`, first.Snapshot.Orders[0].OrderID); err != nil {
		t.Fatal(err)
	}
	replayed, err := NewMySQLStore(s.db).ExecuteToolOperation(ctx, op)
	if err != nil || !replayed.Replayed {
		t.Fatal(err)
	}
	sameOperationSnapshot(t, first.Snapshot, replayed.Snapshot)
	if _, err = s.db.Exec(`UPDATE agent_tool_operation_results SET result_version=99 WHERE account_id=? AND operation_id=?`, op.AccountID, op.OperationID); err != nil {
		t.Fatal(err)
	}
	_, err = s.ExecuteToolOperation(ctx, op)
	assertOperationError(t, err, "operation_result_unavailable")
	var orders int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM orders`).Scan(&orders)
	if orders != 1 {
		t.Fatal("unsupported result version repeated business")
	}
}
