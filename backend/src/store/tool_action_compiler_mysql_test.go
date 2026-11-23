package store

import "testing"

func TestCartActionProductNamesExecuteMySQL(t *testing.T) {
	for _, name := range []string{"苹果手机", "不锈钢锅"} {
		t.Run(name, func(t *testing.T) {
			s, id := actionFixture(t, "把"+name+"数量改成3件，并选中它。")
			if _, err := s.db.Exec("UPDATE products SET name=? WHERE product_id='p_mouse_001'", name); err != nil {
				t.Fatal(err)
			}
			plan := actionPlan(t, s, id, "merged")
			if _, err := s.ExecuteToolOperation(t.Context(), prepareAction(t, s, plan, 0)); err != nil {
				t.Fatal(err)
			}
			cart := s.GetCart(t.Context(), "acct_user_001")
			if len(cart.Items) != 1 || cart.Items[0].Quantity != 3 || !cart.Items[0].Selected {
				t.Fatalf("wrong cart result: %+v", cart)
			}
		})
	}
}

func TestCartActionConditionalTargetCannotBindAnotherProductMySQL(t *testing.T) {
	s, id := actionFixture(t, "把如果降价就买的鼠标数量改成3件，并选中它。")
	_, err := s.PlanCartUpdates(t.Context(), "acct_user_001", "op_run_a", id, "merged")
	assertOperationError(t, err, "action_clarification_required")
	cart := s.GetCart(t.Context(), "acct_user_001")
	if len(cart.Items) != 1 || cart.Items[0].Quantity != 1 || cart.Items[0].Selected {
		t.Fatalf("unbound target changed the cart: %+v", cart)
	}
}
