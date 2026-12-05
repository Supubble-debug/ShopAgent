package store

import "testing"

func TestCartActionProductNamesAreData(t *testing.T) {
	for _, name := range []string{"苹果手机", "不锈钢锅", "先科音箱", "坚果投影仪", "若客积木"} {
		t.Run(name, func(t *testing.T) {
			plan, err := compileCartActions("把"+name+"数量改成3件，并选中它。", "cart_test", "merged")
			if err != nil || plan.target != name || len(plan.requests) != 1 {
				t.Fatalf("valid product name rejected: %+v, %v", plan, err)
			}
			action := plan.requests[0]
			if action.UpdateQuantity == nil || *action.UpdateQuantity != 3 || action.Selected == nil || !*action.Selected {
				t.Fatalf("wrong action: %+v", action)
			}
		})
	}
}

func TestCartActionStillRequiresWholeAuthorizedSentence(t *testing.T) {
	for _, query := range []string{
		"如果有货，把苹果手机数量改成3件，并选中它。",
		"把苹果手机数量改成3件，并选中它，然后付款。",
		"把苹果手机数量改成3件，或者选中它。",
		"把苹果手机数量改成3件，并选中它？",
	} {
		if _, err := compileCartActions(query, "cart_test", "merged"); err == nil {
			t.Fatalf("unsupported instruction accepted: %s", query)
		}
	}
}
