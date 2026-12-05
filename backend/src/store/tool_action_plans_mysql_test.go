package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

func actionFixture(t *testing.T, sentence string) (*MySQLStore, string) {
	t.Helper()
	s := operationStoreFixture(t)
	ctx := context.Background()
	cart, ok := s.AddCartItem(ctx, "acct_user_001", "p_mouse_001", "", 1)
	if !ok {
		t.Fatal("seed")
	}
	id := cart.Items[0].CartItemID
	if _, err := s.db.Exec(`UPDATE cart_items SET selected=FALSE WHERE cart_item_id=?`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO user_messages(message_id,session_id,account_id,client_message_id,content,attachments_json,created_at) VALUES('op_run_a','op_session','acct_user_001','action_message',?,'[]',NOW())`, sentence); err != nil {
		t.Fatal(err)
	}
	return s, id
}
func actionRequest(t *testing.T, p domain.ToolActionPlan, index int) domain.ToolWriteRequest {
	t.Helper()
	var v struct {
		CartItemID string `json:"cart_item_id"`
		Quantity   *int   `json:"quantity"`
		Selected   *bool  `json:"selected"`
	}
	if err := json.Unmarshal([]byte(p.Actions[index].RequestJSON), &v); err != nil {
		t.Fatal(err)
	}
	return domain.ToolWriteRequest{Tool: "update_cart_item", CartItemID: v.CartItemID, UpdateQuantity: v.Quantity, Selected: v.Selected}
}
func prepareAction(t *testing.T, s *MySQLStore, p domain.ToolActionPlan, i int) domain.ToolOperation {
	t.Helper()
	op, err := s.PrepareActionOperation(context.Background(), "acct_user_001", "op_run_a", p.Actions[i].ActionRef, actionRequest(t, p, i))
	if err != nil {
		t.Fatal(err)
	}
	return op
}
func actionPlan(t *testing.T, s *MySQLStore, id, mode string) domain.ToolActionPlan {
	t.Helper()
	p, e := s.PlanCartUpdates(context.Background(), "acct_user_001", "op_run_a", id, mode)
	if e != nil {
		t.Fatal(e)
	}
	return p
}
func assertActionCounts(t *testing.T, s *MySQLStore, plans, actions, results int) {
	t.Helper()
	for table, want := range map[string]int{"agent_tool_action_plans": plans, "agent_tool_actions": actions, "agent_tool_operation_results": results} {
		var n int
		if e := s.db.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&n); e != nil || n != want {
			t.Fatalf("%s %d want %d: %v", table, n, want, e)
		}
	}
}

func TestActionPlanAllocationAndExecutionConcurrentMySQL(t *testing.T) {
	s, id := actionFixture(t, "把鼠标数量改成 3 件，并选中它。")
	ctx := context.Background()
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	plans := make(chan domain.ToolActionPlan, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p, e := NewMySQLStore(s.db).PlanCartUpdates(ctx, "acct_user_001", "op_run_a", id, "sequential")
			plans <- p
			errs <- e
		}()
	}
	wg.Wait()
	close(plans)
	close(errs)
	for e := range errs {
		if e != nil {
			t.Fatal(e)
		}
	}
	var p domain.ToolActionPlan
	for candidate := range plans {
		if p.PlanID != "" && p.PlanID != candidate.PlanID {
			t.Fatal("duplicate plan")
		}
		p = candidate
	}
	assertActionCounts(t, s, 1, 2, 0)
	var executed atomic.Int32
	s.toolOperationHook = func(stage string) error {
		if stage == "after_business" {
			executed.Add(1)
		}
		return nil
	}
	for index := 0; index < 2; index++ {
		op := prepareAction(t, s, p, index)
		results := make(chan domain.ToolOperationResult, 8)
		errs = make(chan error, 8)
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func() { defer wg.Done(); v, e := s.ExecuteToolOperation(ctx, op); results <- v; errs <- e }()
		}
		wg.Wait()
		close(results)
		close(errs)
		for e := range errs {
			if e != nil {
				t.Fatal(e)
			}
		}
		n := 0
		for v := range results {
			if !v.Replayed {
				n++
			}
		}
		if n != 1 {
			t.Fatal("executed", n)
		}
	}
	if executed.Load() != 2 {
		t.Fatal("business executions", executed.Load())
	}
	assertActionCounts(t, s, 1, 2, 2)
	now := s.GetCart(ctx, "acct_user_001")
	if now.Items[0].Quantity != 3 || !now.Items[0].Selected {
		t.Fatal(now)
	}
	// Replay A after B reconstructs its old unselected snapshot without reverting B.
	replay, e := NewMySQLStore(s.db).ExecuteToolOperation(ctx, prepareAction(t, s, p, 0))
	if e != nil || !replay.Replayed || replay.Snapshot.Cart.Items[0].Selected {
		t.Fatal(replay, e)
	}
	if !s.GetCart(ctx, "acct_user_001").Items[0].Selected {
		t.Fatal("A replay reverted B")
	}
}

func TestActionPlanDependencyRollbackAndUncertainRecoveryMySQL(t *testing.T) {
	for _, stage := range []string{"after_business", "after_commit"} {
		t.Run(stage, func(t *testing.T) {
			s, id := actionFixture(t, "把鼠标数量改成3，再改成4。")
			p := actionPlan(t, s, id, "sequential")
			a := prepareAction(t, s, p, 0)
			b := prepareAction(t, s, p, 1)
			ctx := context.Background()
			// Out-of-order calls and forged omission of dependency metadata cannot bypass it.
			forged := b
			forged.DependsOn = ""
			forged.ActionRef = ""
			_, e := s.ExecuteToolOperation(ctx, forged)
			assertOperationError(t, e, "action_dependency_pending")
			s.toolOperationHook = func(point string) error {
				if point == stage {
					return errors.New("injected response/transaction fault")
				}
				return nil
			}
			_, e = s.ExecuteToolOperation(ctx, a)
			code := "operation_retryable"
			count := 0
			if stage == "after_commit" {
				code = "operation_commit_unknown"
				count = 1
			}
			assertOperationError(t, e, code)
			assertActionCounts(t, s, 1, 2, count)
			_, e = NewMySQLStore(s.db).ExecuteToolOperation(ctx, b)
			assertOperationError(t, e, "action_dependency_pending")
			if stage == "after_business" && operationQuantity(t, s) != 1 {
				t.Fatal("business was not rolled back")
			}
			recovered, e := NewMySQLStore(s.db).ExecuteToolOperation(ctx, a)
			if e != nil || recovered.Replayed != (stage == "after_commit") {
				t.Fatal(recovered, e)
			}
			done, e := NewMySQLStore(s.db).ExecuteToolOperation(ctx, b)
			if e != nil || done.Replayed {
				t.Fatal(done, e)
			}
			replay, e := NewMySQLStore(s.db).ExecuteToolOperation(ctx, a)
			if e != nil || !replay.Replayed || replay.Snapshot.Cart.Items[0].Quantity != 3 || operationQuantity(t, s) != 4 {
				t.Fatal(replay, e)
			}
			assertActionCounts(t, s, 1, 2, 2)
		})
	}
}

func TestActionPlanBindingsReferencesAndAmbiguityMySQL(t *testing.T) {
	ctx := context.Background()
	t.Run("request_and_reference", func(t *testing.T) {
		s, id := actionFixture(t, "把鼠标数量改成3，再改成4。")
		p := actionPlan(t, s, id, "sequential")
		req := actionRequest(t, p, 0)
		n := 9
		req.UpdateQuantity = &n
		_, e := s.PrepareActionOperation(ctx, "acct_user_001", "op_run_a", p.Actions[0].ActionRef, req)
		assertOperationError(t, e, "operation_conflict")
		_, e = s.PrepareToolOperation(ctx, "acct_user_001", "op_run_a", "", req)
		assertOperationError(t, e, "operation_conflict")
		for _, ref := range []string{"act_forged", p.Actions[0].OperationID} {
			_, e = s.PrepareActionOperation(ctx, "acct_user_001", "op_run_a", ref, actionRequest(t, p, 0))
			assertOperationError(t, e, "action_reference_invalid")
		}
		_, e = s.PrepareActionOperation(ctx, "acct_user_001", "op_run_b", p.Actions[0].ActionRef, actionRequest(t, p, 0))
		assertOperationError(t, e, "action_reference_invalid")
		_, e = s.PrepareActionOperation(ctx, "acct_user_001", "op_run_a", p.Actions[0].ActionRef, domain.ToolWriteRequest{Tool: "delete_cart_item", CartItemID: id})
		assertOperationError(t, e, "operation_conflict")
		_, e = s.PlanCartUpdates(ctx, "acct_user_001", "op_run_a", id, "merged")
		assertOperationError(t, e, "action_plan_conflict")
		assertActionCounts(t, s, 1, 2, 0)
	})
	t.Run("same_requests_require_ref", func(t *testing.T) {
		s, id := actionFixture(t, "把鼠标数量改成3，再改成3。")
		p := actionPlan(t, s, id, "sequential")
		_, e := s.PrepareToolOperation(ctx, "acct_user_001", "op_run_a", "", actionRequest(t, p, 0))
		assertOperationError(t, e, "action_reference_required")
		for i := 0; i < 2; i++ {
			if _, e = s.ExecuteToolOperation(ctx, prepareAction(t, s, p, i)); e != nil {
				t.Fatal(e)
			}
		}
		assertActionCounts(t, s, 1, 2, 2)
	})
	for _, text := range []string{"把鼠标数量改成3，如果合适再改成4。", "把鼠标改一下，然后看看。", "请修改购物车", "把鼠标数量改成0，并选中它。", "把鼠标数量改成2147483648，并选中它。", "把鼠标数量改成3，并选中它，然后支付。"} {
		t.Run(text, func(t *testing.T) {
			s, id := actionFixture(t, text)
			_, e := s.PlanCartUpdates(ctx, "acct_user_001", "op_run_a", id, "sequential")
			assertOperationError(t, e, "action_clarification_required")
			assertActionCounts(t, s, 0, 0, 0)
		})
	}
}

func TestActionPlanMergeFalseAndHistoricalFenceMySQL(t *testing.T) {
	ctx := context.Background()
	t.Run("merged_false", func(t *testing.T) {
		s, id := actionFixture(t, "把鼠标数量改成3，并取消选中它。")
		p := actionPlan(t, s, id, "merged")
		if len(p.Actions) != 1 {
			t.Fatal(p)
		}
		op := prepareAction(t, s, p, 0)
		if op.Request.Selected == nil || *op.Request.Selected {
			t.Fatal(op)
		}
		if _, e := s.ExecuteToolOperation(ctx, op); e != nil {
			t.Fatal(e)
		}
		assertActionCounts(t, s, 1, 1, 1)
	})
	t.Run("legacy_cannot_be_reallocated", func(t *testing.T) {
		s, id := actionFixture(t, "单次更新")
		n := 3
		req := domain.ToolWriteRequest{Tool: "update_cart_item", CartItemID: id, UpdateQuantity: &n}
		old := prepareOperation(t, s, "op_run_a", req)
		first, e := s.ExecuteToolOperation(ctx, old)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = s.db.Exec(`UPDATE user_messages SET content='把鼠标数量改成3，再改成4。' WHERE message_id='op_run_a'`); e != nil {
			t.Fatal(e)
		}
		_, e = s.PlanCartUpdates(ctx, "acct_user_001", "op_run_a", id, "sequential")
		assertOperationError(t, e, "action_plan_conflict")
		legacy := prepareOperation(t, NewMySQLStore(s.db), "op_run_a", req)
		if legacy.OperationID != old.OperationID {
			t.Fatal("old identity changed")
		}
		replay, e := s.ExecuteToolOperation(ctx, legacy)
		if e != nil || !replay.Replayed {
			t.Fatal(replay, e)
		}
		sameOperationSnapshot(t, first.Snapshot, replay.Snapshot)
		assertActionCounts(t, s, 0, 0, 1)
	})
	t.Run("retired_or_corrupt", func(t *testing.T) {
		s, id := actionFixture(t, "把鼠标数量改成3，再改成4。")
		p := actionPlan(t, s, id, "sequential")
		op := prepareAction(t, s, p, 0)
		if _, e := s.db.Exec(`UPDATE agent_tool_action_plans SET retired_at=NOW(6)`); e != nil {
			t.Fatal(e)
		}
		_, e := s.PrepareActionOperation(ctx, "acct_user_001", "op_run_a", p.Actions[0].ActionRef, op.Request)
		assertOperationError(t, e, "operation_expired")
		_, e = s.ExecuteToolOperation(ctx, op)
		assertOperationError(t, e, "operation_expired")
		if _, e = s.db.Exec(`UPDATE agent_tool_action_plans SET retired_at=NULL,plan_json='{"version":99}'`); e != nil {
			t.Fatal(e)
		}
		_, e = s.PlanCartUpdates(ctx, "acct_user_001", "op_run_a", id, "sequential")
		assertOperationError(t, e, "operation_result_unavailable")
	})
}

func TestActionPlanAllocationLegacyRaceAndUniqueTargetsMySQL(t *testing.T) {
	s, id := actionFixture(t, "把鼠标数量改成3，并选中它。")
	ctx := context.Background()
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	n := 3
	req := domain.ToolWriteRequest{Tool: "update_cart_item", CartItemID: id, UpdateQuantity: &n}
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			var e error
			if i%2 == 0 {
				_, e = NewMySQLStore(s.db).PlanCartUpdates(ctx, "acct_user_001", "op_run_a", id, "sequential")
			} else {
				_, e = NewMySQLStore(s.db).PrepareToolOperation(ctx, "acct_user_001", "op_run_a", "", req)
			}
			errs <- e
		}(i)
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		if e != nil {
			t.Fatal(e)
		}
	}
	assertActionCounts(t, s, 1, 2, 0)
	var count int
	if e := s.db.QueryRow(`SELECT COUNT(*) FROM agent_tool_operations`).Scan(&count); e != nil || count != 2 {
		t.Fatal(count, e)
	}
	// Another SKU of the same category makes the original target ambiguous.
	other, id2 := actionFixture(t, "把鼠标数量改成3，并选中它。")
	if _, e := other.db.Exec(`INSERT INTO product_skus(sku_id,product_id,sku_name,price,stock_quantity,stock_status,specs_json,is_default) VALUES('action_sku','p_mouse_001','second',129,100,'in_stock','{}',FALSE)`); e != nil {
		t.Fatal(e)
	}
	if _, ok := other.AddCartItem(ctx, "acct_user_001", "p_mouse_001", "action_sku", 1); !ok {
		t.Fatal("second SKU")
	}
	_, e := other.PlanCartUpdates(ctx, "acct_user_001", "op_run_a", id2, "sequential")
	assertOperationError(t, e, "action_clarification_required")
	assertActionCounts(t, other, 0, 0, 0)
}

func TestActionPlanWaitingPredecessorMySQL(t *testing.T) {
	s, id := actionFixture(t, "把鼠标数量改成3，再改成4。")
	p := actionPlan(t, s, id, "sequential")
	a := prepareAction(t, s, p, 0)
	b := prepareAction(t, s, p, 1)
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
	go func() { _, e := s.ExecuteToolOperation(context.Background(), a); done <- e }()
	<-entered
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	_, e := NewMySQLStore(s.db).ExecuteToolOperation(ctx, b)
	if e == nil {
		t.Fatal("canceled dependent executed")
	}
	close(release)
	if e = <-done; e != nil {
		t.Fatal(e)
	}
	if operationQuantity(t, s) != 3 {
		t.Fatal("dependent executed first")
	}
	if _, e = NewMySQLStore(s.db).ExecuteToolOperation(context.Background(), b); e != nil {
		t.Fatal(fmt.Sprint(e))
	}
	if operationQuantity(t, s) != 4 {
		t.Fatal("dependent not applied")
	}
}

func TestActionPlanBusinessFailureAndDamagedMetadataMySQL(t *testing.T) {
	t.Run("business_failure", func(t *testing.T) {
		s, id := actionFixture(t, "把鼠标数量改成3，再改成4。")
		p := actionPlan(t, s, id, "sequential")
		a := prepareAction(t, s, p, 0)
		b := prepareAction(t, s, p, 1)
		if _, e := s.db.Exec(`DELETE FROM cart_items WHERE cart_item_id=?`, id); e != nil {
			t.Fatal(e)
		}
		_, e := s.ExecuteToolOperation(context.Background(), a)
		assertOperationError(t, e, "operation_business_failed")
		_, e = s.ExecuteToolOperation(context.Background(), b)
		assertOperationError(t, e, "action_dependency_pending")
		assertActionCounts(t, s, 1, 2, 0)
		recovered, e := NewMySQLStore(s.db).PlanCartUpdates(context.Background(), "acct_user_001", "op_run_a", id, "")
		if e != nil || recovered.PlanID != p.PlanID {
			t.Fatal("plan recovery depended on deleted cart", recovered, e)
		}
	})
	for _, damage := range []string{"plan_version", "action_relation", "result_version"} {
		t.Run(damage, func(t *testing.T) {
			s, id := actionFixture(t, "把鼠标数量改成3，再改成4。")
			p := actionPlan(t, s, id, "sequential")
			op := prepareAction(t, s, p, 0)
			if _, e := s.ExecuteToolOperation(context.Background(), op); e != nil {
				t.Fatal(e)
			}
			switch damage {
			case "plan_version":
				if _, e := s.db.Exec(`UPDATE agent_tool_action_plans SET plan_json='{"version":99}'`); e != nil {
					t.Fatal(e)
				}
			case "action_relation":
				if _, e := s.db.Exec(`DELETE FROM agent_tool_actions WHERE action_ref=?`, op.ActionRef); e != nil {
					t.Fatal(e)
				}
			case "result_version":
				if _, e := s.db.Exec(`UPDATE agent_tool_operation_results SET result_version=99 WHERE operation_id=?`, op.OperationID); e != nil {
					t.Fatal(e)
				}
			}
			_, e := NewMySQLStore(s.db).ExecuteToolOperation(context.Background(), op)
			assertOperationError(t, e, "operation_result_unavailable")
			if operationQuantity(t, s) != 3 {
				t.Fatal("damaged metadata reexecuted")
			}
		})
	}
}
