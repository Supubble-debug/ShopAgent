package agent

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/LYP-leo/xzxg-shop/backend/internal/ragtest"
	"github.com/LYP-leo/xzxg-shop/backend/src/configcenter"
	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
	"github.com/LYP-leo/xzxg-shop/backend/src/store"
)

func operationAgentFixture(t *testing.T) (*sql.DB, *Runtime, domain.AgentRun) {
	t.Helper()
	db := ragtest.Open(t)
	ragtest.ApplyMigration(t, db, "005_tool_operations.sql")
	ragtest.ApplyMigration(t, db, "007_tool_action_plans.sql")
	run := domain.AgentRun{RunID: "operation_run", AccountID: "acct_user_001", TraceID: "operation_trace"}
	_, err := db.Exec(`INSERT INTO agent_runs(run_id,account_id,session_id,message_id,status,trace_id,created_at,updated_at) VALUES(?,?,'session_operation','message_operation','running',?,NOW(),NOW())`, run.RunID, run.AccountID, run.TraceID)
	if err != nil {
		t.Fatal(err)
	}
	r := NewRuntime(store.NewMySQLStore(db), configcenter.NewMemoryCenter(nil), slog.New(slog.NewTextHandler(io.Discard, nil)), RuntimeConfig{})
	return db, r, run
}

func sameCoreObservationSnapshot(t *testing.T, a, b toolObservation) {
	t.Helper()
	for _, pair := range [][2]any{{a.Cart, b.Cart}, {a.Orders, b.Orders}, {a.Result, b.Result}} {
		x, _ := json.Marshal(pair[0])
		y, _ := json.Marshal(pair[1])
		var xx, yy any
		if err := json.Unmarshal(x, &xx); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(y, &yy); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(xx, yy) {
			t.Fatalf("snapshot changed: %s / %s", x, y)
		}
	}
}

func TestCoreOperationValidationNormalizationAndIdentityMySQL(t *testing.T) {
	db, r, run := operationAgentFixture(t)
	ctx := context.Background()
	allowed := toolExecutionContext{AllowedAddProductIDs: map[string]bool{"p_mouse_001": true}}
	for _, tc := range []struct{ tool, raw, code, field string }{
		{toolAddCartItem, `{"product_id":"p_mouse_001","quantity":0}`, "invalid_value", "quantity"},
		{toolAddCartItem, `{"product_id":"p_mouse_001","operation_id":"fake"}`, "unknown_field", "operation_id"},
		{toolCheckout, `null`, "null_not_allowed", "$"},
		{toolPayOrder, `{"order_id":"ord_fake","method":"bank"}`, "invalid_value", "method"},
	} {
		obs := r.executeTool(ctx, run, reactAction{Tool: tc.tool, Arguments: json.RawMessage(tc.raw)}, allowed)
		assertWriteArgumentError(t, obs, tc.code, tc.field)
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM agent_tool_operations`).Scan(&n); err != nil || n != 0 {
		t.Fatal("invalid input bound identity", n, err)
	}
	obs := r.toolAddCartItem(ctx, run.AccountID, json.RawMessage(`{"product_id":"p_mouse_001"}`), allowed.AllowedAddProductIDs)
	assertWriteArgumentError(t, obs, "operation_identity_invalid", "operation_id")
	add := reactAction{Tool: toolAddCartItem, Arguments: json.RawMessage(`{"product_id":"p_mouse_001"}`)}
	first := r.executeTool(ctx, run, add, allowed)
	add.Arguments = json.RawMessage(`{"product_id":" p_mouse_001 ","sku_id":"","quantity":1}`)
	second := r.executeTool(ctx, run, add, allowed)
	if !first.OK || !second.OK || first.Operation.OperationID != second.Operation.OperationID || second.Operation.State != "replayed" {
		t.Fatal(first, second)
	}
	sameCoreObservationSnapshot(t, first, second)
	add.Arguments = json.RawMessage(`{"product_id":"p_mouse_001","quantity":2}`)
	conflict := r.executeTool(ctx, run, add, allowed)
	assertWriteArgumentError(t, conflict, "operation_conflict", "operation_id")
	conflict = r.executeTool(ctx, run, reactAction{Tool: toolCheckout}, toolExecutionContext{OperationID: first.Operation.OperationID})
	assertWriteArgumentError(t, conflict, "operation_conflict", "operation_id")
	checkout := r.executeTool(ctx, run, reactAction{Tool: toolCheckout}, toolExecutionContext{})
	if !checkout.OK {
		t.Fatal(observationForModel(checkout))
	}
	replay := r.executeTool(ctx, run, reactAction{Tool: toolCheckout, Arguments: json.RawMessage(`{}`)}, toolExecutionContext{})
	sameCoreObservationSnapshot(t, checkout, replay)
	orderID := checkout.Orders[0].OrderID
	var payment toolObservation
	for i, method := range []string{`,"method":"mock"`, `,"method":"mock_balance"`, ""} {
		v := r.executeTool(ctx, run, reactAction{Tool: toolPayOrder, Arguments: json.RawMessage(fmt.Sprintf(`{"order_id":%q%s}`, orderID, method))}, toolExecutionContext{})
		if !v.OK {
			t.Fatal(observationForModel(v))
		}
		if i == 0 {
			payment = v
		} else {
			if v.Operation.OperationID != payment.Operation.OperationID || v.Operation.State != "replayed" {
				t.Fatal(v)
			}
			sameCoreObservationSnapshot(t, payment, v)
		}
	}
	if _, err := db.Exec(`UPDATE orders SET status='completed' WHERE order_id=?`, orderID); err != nil {
		t.Fatal(err)
	}
	last := r.executeTool(ctx, run, reactAction{Tool: toolPayOrder, Arguments: json.RawMessage(fmt.Sprintf(`{"order_id":%q}`, orderID))}, toolExecutionContext{})
	sameCoreObservationSnapshot(t, payment, last)
	if err := db.QueryRow(`SELECT COUNT(*) FROM agent_tool_operations`).Scan(&n); err != nil || n != 3 {
		t.Fatal(n, err)
	}
}

func TestCoreOperationReactTraceAndModelMySQL(t *testing.T) {
	for _, tool := range []string{toolAddCartItem, toolCheckout, toolPayOrder, "add_conflict"} {
		t.Run(tool, func(t *testing.T) {
			db, r, run := operationAgentFixture(t)
			ctx := context.Background()
			name := tool
			intent := "order_service"
			raw := `{}`
			secondRaw := raw
			s := store.NewMySQLStore(db)
			switch tool {
			case toolAddCartItem, "add_conflict":
				name = toolAddCartItem
				intent = "cart_service"
				raw = `{"product_id":"p_mouse_001"}`
				secondRaw = `{"product_id":"p_mouse_001","quantity":1,"sku_id":""}`
				if tool == "add_conflict" {
					secondRaw = `{"product_id":"p_mouse_001","quantity":2}`
				}
			case toolCheckout:
				if _, ok := s.AddCartItem(ctx, run.AccountID, "p_mouse_001", "", 1); !ok {
					t.Fatal("seed cart")
				}
			case toolPayOrder:
				if _, ok := s.AddCartItem(ctx, run.AccountID, "p_mouse_001", "", 1); !ok {
					t.Fatal("seed cart")
				}
				orders, ok := s.CreateOrderFromCart(ctx, run.AccountID)
				if !ok {
					t.Fatal("seed checkout")
				}
				raw = fmt.Sprintf(`{"order_id":%q,"method":"mock"}`, orders[0].OrderID)
				secondRaw = fmt.Sprintf(`{"order_id":%q}`, orders[0].OrderID)
			}
			r.llm = NewLLMClient(ModelConfig{APIKey: "local-test", BaseURL: "http://model.invalid"})
			requests := 0
			r.llm.http.Transport = writeToolRoundTripper(func(req *http.Request) (*http.Response, error) {
				requests++
				var input struct {
					Messages []ChatMessage `json:"messages"`
				}
				if err := json.NewDecoder(req.Body).Decode(&input); err != nil {
					t.Fatal(err)
				}
				text := "<final>处理完成。</final>"
				if requests < 3 {
					args := raw
					if requests == 2 {
						args = secondRaw
					}
					text = fmt.Sprintf(`{"type":"tool_call","tool":%q,"arguments":%s}`, name, args)
				}
				if requests == 3 {
					last := input.Messages[len(input.Messages)-1].Content
					if tool == "add_conflict" {
						if !strings.Contains(last, `"operation_conflict"`) || !strings.Contains(last, `"state":"conflict"`) {
							t.Fatal(last)
						}
					} else if !strings.Contains(last, `"state":"replayed"`) {
						t.Fatal("model did not receive replay metadata", last)
					}
				}
				chunk, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]string{"content": text}}}})
				return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("data: " + string(chunk) + "\n\ndata: [DONE]\n\n"))}, nil
			})
			result, err := r.runReactAgent(ctx, run, runPlan{Route: "non_guide", Intent: intent}, "处理 p_mouse_001", nil, func(domain.SSEEvent) error { return nil })
			if err != nil || len(result.Observations) != 2 {
				t.Fatal(result, err)
			}
			a, b := result.Observations[0], result.Observations[1]
			if !a.OK || a.Operation.State != "executed" || a.Operation.OperationID != b.Operation.OperationID {
				t.Fatal(a, b)
			}
			if tool != "add_conflict" {
				if !b.OK || b.Operation.State != "replayed" {
					t.Fatal(b)
				}
				sameCoreObservationSnapshot(t, a, b)
			}
			rows, err := db.Query(`SELECT metadata_json FROM agent_trace_events WHERE run_id=? AND stage='tools' ORDER BY created_at,trace_event_id`, run.RunID)
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			count := 0
			for rows.Next() {
				var raw string
				if err = rows.Scan(&raw); err != nil {
					t.Fatal(err)
				}
				var trace struct {
					Operation       *toolOperationMetadata `json:"operation"`
					ObservationJSON string                 `json:"observation_json"`
				}
				if err = json.Unmarshal([]byte(raw), &trace); err != nil {
					t.Fatal(err)
				}
				if trace.Operation == nil || trace.Operation.OperationID != a.Operation.OperationID || !strings.Contains(trace.ObservationJSON, a.Operation.OperationID) {
					t.Fatal("operation lost from trace", raw)
				}
				count++
			}
			if err = rows.Err(); err != nil || count != 2 {
				t.Fatal("trace count", count, err)
			}
		})
	}
}

func TestCoreOperationReactReplayAndWaitingTraceMySQL(t *testing.T) {
	db, r, run := operationAgentFixture(t)
	ctx := context.Background()
	s := store.NewMySQLStore(db)
	// Hold the unique execution claim without committing; ReAct must report
	// waiting, persist its trace even when its request deadline expires, then recover.
	op, err := s.PrepareToolOperation(ctx, run.AccountID, run.RunID, "", domain.ToolWriteRequest{Tool: toolAddCartItem, ProductID: "p_mouse_001", Quantity: 1})
	if err != nil {
		t.Fatal(err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err = tx.Exec(`INSERT INTO agent_tool_operation_results(account_id,operation_id,result_version) VALUES(?,?,0)`, run.AccountID, op.OperationID); err != nil {
		t.Fatal(err)
	}
	r.llm = NewLLMClient(ModelConfig{APIKey: "local-test", BaseURL: "http://model.invalid"})
	invoke := func(callCtx context.Context, intent, query, tool string) (reactRunResult, error) {
		step := 0
		r.llm.http.Transport = writeToolRoundTripper(func(req *http.Request) (*http.Response, error) {
			step++
			if err := req.Context().Err(); err != nil {
				return nil, err
			}
			if step == 1 {
				args := "{}"
				if tool == toolAddCartItem {
					args = `{"product_id":"p_mouse_001"}`
				}
				return readModelResponse(fmt.Sprintf(`{"type":"tool_call","tool":%q,"arguments":%s}`, tool, args)), nil
			}
			return readModelResponse("<final>已根据结果处理。</final>"), nil
		})
		return r.runReactAgent(callCtx, run, runPlan{Route: "non_guide", Intent: intent}, query, nil, func(domain.SSEEvent) error { return nil })
	}
	waitCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	waiting, err := invoke(waitCtx, "cart_service", "把 p_mouse_001 加入购物车", toolAddCartItem)
	cancel()
	if (err != nil && !errors.Is(err, context.DeadlineExceeded)) || len(waiting.Observations) != 1 {
		t.Fatal(waiting, err)
	}
	assertWriteArgumentError(t, waiting.Observations[0], "operation_waiting", "operation_id")
	var traces int
	if err = db.QueryRow(`SELECT COUNT(*) FROM agent_trace_events WHERE run_id=? AND stage='tools' AND JSON_UNQUOTE(JSON_EXTRACT(metadata_json,'$.operation.state'))='waiting'`, run.RunID).Scan(&traces); err != nil || traces != 1 {
		t.Fatal("waiting trace lost", traces, err)
	}
	if err = tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ intent, query, tool string }{{"cart_service", "把 p_mouse_001 加入购物车", toolAddCartItem}, {"order_service", "结算购物车", toolCheckout}} {
		var first toolObservation
		for i := 0; i < 2; i++ {
			result, err := invoke(ctx, tc.intent, tc.query, tc.tool)
			if err != nil || len(result.Observations) != 1 || !result.Observations[0].OK {
				t.Fatal(result, err)
			}
			if i == 0 {
				first = result.Observations[0]
			} else {
				sameCoreObservationSnapshot(t, first, result.Observations[0])
				if result.Observations[0].Operation.State != "replayed" {
					t.Fatal(result)
				}
			}
		}
	}
	var orders int
	if err = db.QueryRow(`SELECT COUNT(*) FROM orders WHERE account_id=?`, run.AccountID).Scan(&orders); err != nil || orders != 1 {
		t.Fatal(orders, err)
	}
}

func TestCoreOperationRepeatedProposalMySQL(t *testing.T) {
	db, r, run := operationAgentFixture(t)
	call := reactAction{Tool: toolAddCartItem, Arguments: json.RawMessage(`{"product_id":"p_mouse_001"}`)}
	exec := toolExecutionContext{AllowedAddProductIDs: map[string]bool{"p_mouse_001": true}}
	first := r.executeTool(context.Background(), run, call, exec)
	if !first.OK {
		t.Fatal(observationForModel(first))
	}
	// A process/Runtime/Store restart must not turn a repeated proposal into a new write.
	r = NewRuntime(store.NewMySQLStore(db), configcenter.NewMemoryCenter(nil), slog.Default(), RuntimeConfig{})
	second := r.executeTool(context.Background(), run, call, exec)
	if !second.OK {
		t.Fatal(observationForModel(second))
	}
	var quantity int
	if err := db.QueryRow(`SELECT quantity FROM cart_items WHERE account_id=? AND product_id='p_mouse_001'`, run.AccountID).Scan(&quantity); err != nil {
		t.Fatal(err)
	}
	if quantity != 1 {
		t.Fatalf("duplicate proposal changed cart %d times; want quantity=1", quantity)
	}
	checkout := reactAction{Tool: toolCheckout}
	first = r.executeTool(context.Background(), run, checkout, toolExecutionContext{})
	if !first.OK || len(first.Orders) == 0 {
		t.Fatal(observationForModel(first))
	}
	second = r.executeTool(context.Background(), run, checkout, toolExecutionContext{})
	if !second.OK || len(second.Orders) != len(first.Orders) {
		t.Fatalf("checkout replay lost completed result: %s", observationForModel(second))
	}
	args, _ := json.Marshal(map[string]string{"order_id": first.Orders[0].OrderID, "method": "mock"})
	pay := reactAction{Tool: toolPayOrder, Arguments: args}
	first = r.executeTool(context.Background(), run, pay, toolExecutionContext{})
	if !first.OK {
		t.Fatal(observationForModel(first))
	}
	second = r.executeTool(context.Background(), run, pay, toolExecutionContext{})
	if !second.OK {
		t.Fatalf("paid order could not replay: %s", observationForModel(second))
	}
}
