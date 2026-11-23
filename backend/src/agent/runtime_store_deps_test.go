package agent

import (
	"testing"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
	"github.com/LYP-leo/xzxg-shop/backend/src/store"
)

// Store swaps in fixtures must also replace the optional readers bound by NewRuntime.
func (r *Runtime) replaceStoreForTest(s store.Store) {
	r.store = s
	r.storeDeps = bindRuntimeStoreDeps(s)
}

func TestRuntimeStoreDepsPreserveLegacyCatalogReads(t *testing.T) {
	for _, tc := range []struct {
		name string
		new  func(store.Store) *Runtime
	}{
		{"constructor", func(s store.Store) *Runtime { return NewRuntime(s, nil, nil, RuntimeConfig{}) }},
		{"literal", func(s store.Store) *Runtime { return &Runtime{store: s} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			base := newReadToolSpy()
			base.products = []domain.ProductCard{{ProductID: "shoe", Name: "跑步鞋", Price: "199.00"}}
			calls := []any{}
			r := tc.new(&searchBehaviorStore{readToolSpy: base, callsInOrder: &calls})

			cards, err := r.recallProductSearch(ctx, "跑步鞋")
			if err != nil || len(cards) != 1 || cards[0].ProductID != "shoe" {
				t.Fatalf("legacy recall returned %v, %v", cards, err)
			}
			stock := r.toolCheckProductStock(ctx, mustStockArguments([]string{"跑步鞋"}))
			report := mustPresence(t, stock)
			if report.ExecutionStatus != "ok" || len(calls) != 2 || calls[1] != "inventory" {
				t.Fatalf("legacy inventory fallback returned %+v, calls %v", report, calls)
			}
			_, evidence, err := r.prepareRerankDocuments(ctx, "qwen3-vl-rerank", "跑步鞋", cards, nil)
			if err != nil || len(evidence) != 1 || evidence[0].DetailStatus != "capability_unavailable_card_only" {
				t.Fatalf("missing details should use card evidence, got %+v, %v", evidence, err)
			}

			r.replaceStoreForTest(base)
			stock = r.toolCheckProductStock(ctx, mustStockArguments([]string{"跑步鞋"}))
			if stock.OK || stock.Result["execution_status"] != "unavailable" || stock.Result["result_kind"] != "inventory_unavailable" {
				t.Fatalf("store without inventory support returned %+v", stock)
			}
		})
	}
}
