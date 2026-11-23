package agent

import (
	"context"
	"encoding/json"
	"github.com/LYP-leo/xzxg-shop/backend/src/store"
	"net/http"
	"strings"
	"testing"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

func TestFastCartAddRespectsExplicitQuantity(t *testing.T) {
	for _, tc := range []struct {
		query string
		want  int
	}{
		{"把两件该鼠标加入购物车 p_test", 2},
		{"往购物车加两个鼠标 p_test", 2},
		{"把 p_test 加入购物车，数量为2", 2},
		{"把 p_test 加入购物车 3件", 3},
		{"把 p_test 加入购物车 十二件", 12},
		{"把 p_test 加入购物车 两百零三件", 203},
		{"把 p_test 加入购物车", 1},
		{"把第2个13英寸商品 p_test 加入购物车", 1},
	} {
		t.Run(tc.query, func(t *testing.T) {
			s := newWriteToolSpy()
			r := testWriteRuntime(s)
			r.replaceStoreForTest(legacyCartCatalogSpy(s))
			result, handled, err := r.runNonGuideAction(context.Background(), domain.AgentRun{RunID: "run_test", AccountID: "acct_test"}, runPlan{Route: "non_guide", Intent: "cart_service"}, tc.query, func(domain.SSEEvent) error { return nil })
			if err != nil || !handled || s.calls[toolAddCartItem] != 1 || s.quantity != tc.want {
				t.Fatalf("want quantity=%d, got %d, calls=%v, error=%v", tc.want, s.quantity, s.calls, err)
			}
			if len(result.Observations) != 1 || !result.Observations[0].OK {
				t.Fatal(result)
			}
			for _, trace := range s.traces {
				if trace.Stage == "tools" && trace.EventType == toolAddCartItem {
					var meta struct {
						Arguments struct {
							Quantity int `json:"quantity"`
						} `json:"arguments"`
					}
					if e := json.Unmarshal([]byte(trace.MetadataJSON), &meta); e != nil || meta.Arguments.Quantity != tc.want {
						t.Fatal(trace.MetadataJSON, e)
					}
				}
			}
		})
	}
}

func TestFastCartAddRejectsUncertainQuantityBeforeWrites(t *testing.T) {
	for _, query := range []string{
		"把 p_test 加入购物车 零个", "把 p_test 加入购物车 0件", "把 p_test 加入购物车 -2件",
		"把 p_test 加入购物车 1.5件", "把 p_test 加入购物车 2147483648件", "把 p_test 加入购物车 两三个",
		"把 p_test 加入购物车 两到三件", "把 p_test 加入购物车 几个", "把 p_test 加入购物车 半个",
		"把 p_test 加入购物车2件，再加3件", "把 p_test 和 p_other 加入购物车2件",
	} {
		t.Run(query, func(t *testing.T) {
			s := newWriteToolSpy()
			r := testWriteRuntime(s)
			result, err := r.runFastCartAdd(context.Background(), domain.AgentRun{RunID: "run_test", AccountID: "acct_test"}, query, func(domain.SSEEvent) error { return nil })
			if err != nil || s.calls[toolAddCartItem] != 0 || len(s.operations) != 0 {
				t.Fatal("uncertain quantity wrote business/bound identity", s.calls, s.operations, err)
			}
			if !strings.Contains(result.LastText, "数量") {
				t.Fatal("no clarification", result.LastText)
			}
		})
	}
}

func TestFastCartQuantityReActCorrection(t *testing.T) {
	s := newWriteToolSpy()
	r := testWriteRuntime(s)
	requests := 0
	r.llm.http.Transport = writeToolRoundTripper(func(req *http.Request) (*http.Response, error) {
		requests++
		switch requests {
		case 1:
			return readModelResponse(`{"type":"tool_call","tool":"add_cart_item","arguments":{"product_id":"p_test"}}`), nil
		case 2:
			assertWriteErrorInJSON(t, readModelObservation(t, req), "quantity_mismatch", "quantity")
			if s.calls[toolAddCartItem] != 0 || len(s.operations) != 0 {
				t.Fatal("wrong model quantity wrote/bound identity")
			}
			return readModelResponse(`{"type":"tool_call","tool":"add_cart_item","arguments":{"product_id":"p_test","quantity":2}}`), nil
		case 3:
			return readModelResponse(`{"type":"tool_call","tool":"add_cart_item","arguments":{"quantity":2,"product_id":"p_test","sku_id":""}}`), nil
		default:
			return readModelResponse("<final>已新增2件。</final>"), nil
		}
	})
	result, e := r.runReactAgent(context.Background(), domain.AgentRun{RunID: "run_test", AccountID: "acct_test"}, runPlan{Route: "non_guide", Intent: "cart_service"}, "把两件 p_test 加入购物车", nil, func(domain.SSEEvent) error { return nil })
	if e != nil || len(result.Observations) != 3 || s.quantity != 2 || s.calls[toolAddCartItem] != 1 || result.Observations[2].Operation.State != "replayed" {
		t.Fatal(result, e, s.quantity, s.calls)
	}
	assertWriteErrorTrace(t, s, toolAddCartItem, "quantity_mismatch", "quantity")
}

func TestFastCartQuantityPersistenceMySQL(t *testing.T) {
	db, r, run := operationAgentFixture(t)
	ctx := context.Background()
	query := "往购物车加两个鼠标 p_mouse_001"
	first, e := r.runFastCartAdd(ctx, run, query, func(domain.SSEEvent) error { return nil })
	if e != nil || len(first.Observations) != 1 || !first.Observations[0].OK || first.Observations[0].Cart.Items[0].Quantity != 2 {
		t.Fatal(first, e)
	}
	if !strings.Contains(first.LastText, "2 件") {
		t.Fatal(first.LastText)
	}
	r = NewRuntime(store.NewMySQLStore(db), r.configs, r.logger, RuntimeConfig{})
	replay, e := r.runFastCartAdd(ctx, run, query, func(domain.SSEEvent) error { return nil })
	if e != nil || !replay.Observations[0].OK || replay.Observations[0].Operation.State != "replayed" {
		t.Fatal(replay, e)
	}
	sameCoreObservationSnapshot(t, first.Observations[0], replay.Observations[0])
	var quantity, records int
	if e = db.QueryRow(`SELECT quantity FROM cart_items WHERE account_id=? AND product_id='p_mouse_001'`, run.AccountID).Scan(&quantity); e != nil || quantity != 2 {
		t.Fatal(quantity, e)
	}
	if e = db.QueryRow(`SELECT COUNT(*) FROM agent_tool_operation_results`).Scan(&records); e != nil || records != 1 {
		t.Fatal(records, e)
	}
	rows, e := db.Query(`SELECT metadata_json FROM agent_trace_events WHERE run_id=? AND stage='tools' AND event_type='add_cart_item'`, run.RunID)
	if e != nil {
		t.Fatal(e)
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var raw string
		if e = rows.Scan(&raw); e != nil {
			t.Fatal(e)
		}
		var v struct {
			Arguments struct {
				Quantity int `json:"quantity"`
			} `json:"arguments"`
		}
		if e = json.Unmarshal([]byte(raw), &v); e != nil || v.Arguments.Quantity != 2 {
			t.Fatal(raw, e)
		}
		count++
	}
	if count != 2 {
		t.Fatal(count)
	}
}
