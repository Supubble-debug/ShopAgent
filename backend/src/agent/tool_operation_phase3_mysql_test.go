package agent

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
	"github.com/LYP-leo/xzxg-shop/backend/src/store"
)

var phase3Tools = []string{toolUpdateCartItem, toolDeleteCartItem, toolCancelOrder, toolConfirmReceipt, toolClaimCoupon, toolCreateReview}

func phase3AgentFixture(t *testing.T, tool string) (*sql.DB, *Runtime, domain.AgentRun, json.RawMessage) {
	t.Helper()
	db, r, run := operationAgentFixture(t)
	ctx := context.Background()
	s := store.NewMySQLStore(db)
	if tool == toolClaimCoupon {
		_, err := db.Exec(`INSERT INTO coupons(coupon_id,name,scope,type,total_count,per_user_limit,start_at,end_at,status) VALUES('phase3_coupon','test','platform','fixed',100,10,DATE_SUB(NOW(),INTERVAL 1 DAY),DATE_ADD(NOW(),INTERVAL 1 DAY),'active')`)
		if err != nil {
			t.Fatal(err)
		}
		return db, r, run, json.RawMessage(`{"coupon_id":"phase3_coupon"}`)
	}
	cart, ok := s.AddCartItem(ctx, run.AccountID, "p_mouse_001", "", 1)
	if !ok || len(cart.Items) != 1 {
		t.Fatal("seed cart")
	}
	if tool == toolUpdateCartItem {
		return db, r, run, json.RawMessage(fmt.Sprintf(`{"cart_item_id":%q,"selected":false}`, cart.Items[0].CartItemID))
	}
	if tool == toolDeleteCartItem {
		return db, r, run, json.RawMessage(fmt.Sprintf(`{"cart_item_id":%q}`, cart.Items[0].CartItemID))
	}
	orders, ok := s.CreateOrderFromCart(ctx, run.AccountID)
	if !ok || len(orders) != 1 {
		t.Fatal("seed checkout")
	}
	if tool == toolConfirmReceipt || tool == toolCreateReview {
		status := "shipped"
		if tool == toolCreateReview {
			status = "completed"
		}
		if _, err := db.Exec(`UPDATE orders SET status=? WHERE order_id=?`, status, orders[0].OrderID); err != nil {
			t.Fatal(err)
		}
	}
	if tool == toolCreateReview {
		return db, r, run, json.RawMessage(fmt.Sprintf(`{"order_id":%q,"order_item_id":%q,"rating":5,"content":"做工好"}`, orders[0].OrderID, orders[0].Items[0].OrderItemID))
	}
	return db, r, run, json.RawMessage(fmt.Sprintf(`{"order_id":%q}`, orders[0].OrderID))
}

func TestPhase3SixToolsRequirePersistentReplayMySQL(t *testing.T) {
	for _, tool := range phase3Tools {
		t.Run(tool, func(t *testing.T) {
			db, r, run, raw := phase3AgentFixture(t, tool)
			ctx := context.Background()
			call := reactAction{Tool: tool, Arguments: raw}
			first := r.executeTool(ctx, run, call, toolExecutionContext{})
			if !first.OK {
				t.Fatal(observationForModel(first))
			}
			if first.Operation == nil {
				t.Error("successful write has no persistent operation metadata")
			}
			r = NewRuntime(store.NewMySQLStore(db), r.configs, r.logger, RuntimeConfig{})
			second := r.executeTool(ctx, run, call, toolExecutionContext{})
			if !second.OK {
				t.Error("retry lost first successful result:", observationForModel(second))
			}
			if second.Operation == nil || second.Operation.State != "replayed" {
				t.Error("retry did not replay persistent result:", observationForModel(second))
			}
			sameCoreObservationSnapshot(t, first, second)
		})
	}
}

func phase3DirectCall(r *Runtime, account, tool string, raw json.RawMessage) toolObservation {
	ctx := context.Background()
	switch tool {
	case toolUpdateCartItem:
		return r.toolUpdateCartItem(ctx, account, raw)
	case toolDeleteCartItem:
		return r.toolDeleteCartItem(ctx, account, raw)
	case toolCancelOrder:
		return r.toolCancelOrder(ctx, account, raw)
	case toolConfirmReceipt:
		return r.toolConfirmReceipt(ctx, account, raw)
	case toolClaimCoupon:
		return r.toolClaimCoupon(ctx, account, raw)
	default:
		return r.toolCreateProductReview(ctx, account, raw)
	}
}

func phase3ChangedRaw(t *testing.T, raw json.RawMessage, field string, value any) json.RawMessage {
	t.Helper()
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	fields[field] = value
	result, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestPhase3SixToolDirectContextInvalidInputAndExplicitConflictMySQL(t *testing.T) {
	for _, tool := range phase3Tools {
		t.Run(tool, func(t *testing.T) {
			db, r, run, raw := phase3AgentFixture(t, tool)
			ctx := context.Background()
			assertWriteArgumentError(t, phase3DirectCall(r, run.AccountID, tool, raw), "operation_identity_invalid", "operation_id")
			badField := ""
			var badValue any
			code := "null_not_allowed"
			switch tool {
			case toolUpdateCartItem:
				badField = "selected"
			case toolDeleteCartItem:
				badField = "cart_item_id"
			case toolCancelOrder:
				badField = "reason"
				badValue = ""
				code = "invalid_value"
			case toolConfirmReceipt:
				badField = "order_id"
			case toolClaimCoupon:
				badField = "coupon_id"
			case toolCreateReview:
				badField = "rating"
				badValue = 6
				code = "invalid_value"
			}
			bad := phase3ChangedRaw(t, raw, badField, badValue)
			assertWriteArgumentError(t, r.executeTool(ctx, run, reactAction{Tool: tool, Arguments: bad}, toolExecutionContext{}), code, badField)
			assertWriteArgumentError(t, phase3DirectCall(r, run.AccountID, tool, bad), code, badField)
			var count int
			if err := db.QueryRow(`SELECT COUNT(*) FROM agent_tool_operations`).Scan(&count); err != nil || count != 0 {
				t.Fatal("invalid parameters/context polluted identity", count, err)
			}
			first := r.executeTool(ctx, run, reactAction{Tool: tool, Arguments: raw}, toolExecutionContext{})
			if !first.OK {
				t.Fatal(observationForModel(first))
			}
			id := first.Operation.OperationID
			conflict := r.executeTool(ctx, run, reactAction{Tool: toolCheckout}, toolExecutionContext{OperationID: id})
			assertWriteArgumentError(t, conflict, "operation_conflict", "operation_id")
			changedField := "order_id"
			changedValue := any("different_order")
			switch tool {
			case toolUpdateCartItem:
				changedField = "quantity"
				changedValue = 1
			case toolDeleteCartItem:
				changedField = "cart_item_id"
				changedValue = "different_cart"
			case toolCancelOrder:
				changedField = "reason"
				changedValue = "不同原因"
			case toolClaimCoupon:
				changedField = "coupon_id"
				changedValue = "different_coupon"
			case toolCreateReview:
				changedField = "content"
				changedValue = "不同内容"
			}
			conflict = r.executeTool(ctx, run, reactAction{Tool: tool, Arguments: phase3ChangedRaw(t, raw, changedField, changedValue)}, toolExecutionContext{OperationID: id})
			assertWriteArgumentError(t, conflict, "operation_conflict", "operation_id")
			// Defaults normalize to the same request, while update presence stays distinct.
			normalized := raw
			if tool == toolCancelOrder {
				normalized = phase3ChangedRaw(t, raw, "reason", " 用户取消 ")
			}
			if tool == toolCreateReview {
				normalized = phase3ChangedRaw(t, raw, "tags", []string{})
			}
			replay := r.executeTool(ctx, run, reactAction{Tool: tool, Arguments: normalized}, toolExecutionContext{})
			if !replay.OK || replay.Operation.State != "replayed" {
				t.Fatal(observationForModel(replay))
			}
			sameCoreObservationSnapshot(t, first, replay)
		})
	}
}

func phase3Intent(tool string) string {
	switch tool {
	case toolUpdateCartItem, toolDeleteCartItem:
		return "cart_service"
	case toolClaimCoupon:
		return "coupon_service"
	case toolCreateReview:
		return "review_service"
	default:
		return "order_service"
	}
}

func phase3AssertTraces(t *testing.T, db *sql.DB, run domain.AgentRun, wantStates []string) {
	t.Helper()
	rows, err := db.Query(`SELECT metadata_json FROM agent_trace_events WHERE run_id=? AND stage='tools' ORDER BY created_at,trace_event_id`, run.RunID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	index := 0
	id := ""
	for rows.Next() {
		var raw string
		if err = rows.Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var trace struct {
			Error           *toolArgumentError     `json:"error"`
			Operation       *toolOperationMetadata `json:"operation"`
			ObservationJSON string                 `json:"observation_json"`
			Output          struct {
				Operation *toolOperationMetadata `json:"operation"`
			} `json:"output"`
		}
		if err = json.Unmarshal([]byte(raw), &trace); err != nil {
			t.Fatal(err)
		}
		if index >= len(wantStates) {
			t.Fatal("extra trace")
		}
		state := wantStates[index]
		if state == "validation" {
			if trace.Error == nil || trace.Operation != nil || !strings.Contains(trace.ObservationJSON, `"unknown_field"`) {
				t.Fatal("validation trace lost", raw)
			}
		} else {
			if trace.Operation == nil || trace.Output.Operation == nil || trace.Operation.State != state || trace.Output.Operation.State != state || !strings.Contains(trace.ObservationJSON, trace.Operation.OperationID) {
				t.Fatal("operation lost from trace", raw)
			}
			if id == "" {
				id = trace.Operation.OperationID
			} else if id != trace.Operation.OperationID {
				t.Fatal("trace identity changed")
			}
		}
		index++
	}
	if err = rows.Err(); err != nil || index != len(wantStates) {
		t.Fatal("trace count", index, err)
	}
}

// The wrapper injects only response loss AFTER real MySQL Store execution commits.
// It does not implement, replace or fake any business transaction.
type phase3LostResponseStore struct {
	store.Store
	lost bool
}

func (s *phase3LostResponseStore) ExecuteToolOperation(ctx context.Context, op domain.ToolOperation) (domain.ToolOperationResult, error) {
	result, err := s.Store.ExecuteToolOperation(ctx, op)
	if err == nil && !s.lost && !result.Replayed {
		s.lost = true
		return domain.ToolOperationResult{}, &domain.ToolOperationError{Code: "operation_commit_unknown", OperationID: op.OperationID, Reason: "injected response loss after real commit"}
	}
	return result, err
}

func TestPhase3SixToolReactModelErrorsReplayAndUncertainTraceMySQL(t *testing.T) {
	for _, tool := range phase3Tools {
		for _, lost := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/lost=%v", tool, lost), func(t *testing.T) {
				db, r, run, raw := phase3AgentFixture(t, tool)
				if lost {
					r.replaceStoreForTest(&phase3LostResponseStore{Store: r.store})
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
					last := input.Messages[len(input.Messages)-1].Content
					text := "<final>处理完成。</final>"
					args := raw
					if !lost {
						if requests == 1 {
							args = phase3ChangedRaw(t, raw, "operation_id", "model_must_not_bind")
						}
						if requests == 2 {
							if !strings.Contains(last, `"unknown_field"`) {
								t.Fatal("model lost parameter error", last)
							}
							var count int
							if err := db.QueryRow(`SELECT COUNT(*) FROM agent_tool_operations`).Scan(&count); err != nil || count != 0 {
								t.Fatal("bad input bound identity", count, err)
							}
						}
						if requests == 3 && !strings.Contains(last, `"state":"executed"`) {
							t.Fatal(last)
						}
						if requests == 4 && !strings.Contains(last, `"state":"replayed"`) {
							t.Fatal(last)
						}
						if requests < 4 {
							text = fmt.Sprintf(`{"type":"tool_call","tool":%q,"arguments":%s}`, tool, args)
						}
					} else {
						if requests == 2 && (!strings.Contains(last, `"operation_commit_unknown"`) || !strings.Contains(last, `"state":"uncertain"`)) {
							t.Fatal("uncertainty lost from model observation", last)
						}
						if requests == 3 && !strings.Contains(last, `"state":"replayed"`) {
							t.Fatal(last)
						}
						if requests < 3 {
							text = fmt.Sprintf(`{"type":"tool_call","tool":%q,"arguments":%s}`, tool, args)
						}
					}
					chunk, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]string{"content": text}}}})
					return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("data: " + string(chunk) + "\n\ndata: [DONE]\n\n"))}, nil
				})
				result, err := r.runReactAgent(context.Background(), run, runPlan{Route: "non_guide", Intent: phase3Intent(tool)}, "处理当前业务", nil, func(domain.SSEEvent) error { return nil })
				if err != nil {
					t.Fatal(err)
				}
				if lost {
					if len(result.Observations) != 2 || result.Observations[0].OK || !result.Observations[1].OK {
						t.Fatal(result)
					}
					phase3AssertTraces(t, db, run, []string{"uncertain", "replayed"})
				} else {
					if len(result.Observations) != 3 || result.Observations[0].OK || !result.Observations[1].OK || !result.Observations[2].OK {
						t.Fatal(result)
					}
					sameCoreObservationSnapshot(t, result.Observations[1], result.Observations[2])
					phase3AssertTraces(t, db, run, []string{"validation", "executed", "replayed"})
				}
			})
		}
	}
}

func TestPhase3UpdatePresenceConflictActualTraceMySQL(t *testing.T) {
	db, r, run, raw := phase3AgentFixture(t, toolUpdateCartItem)
	r.llm = NewLLMClient(ModelConfig{APIKey: "local", BaseURL: "http://model.invalid"})
	requests := 0
	r.llm.http.Transport = writeToolRoundTripper(func(req *http.Request) (*http.Response, error) {
		requests++
		text := "<final>需要新消息明确新的修改。</final>"
		if requests < 3 {
			args := raw
			if requests == 2 {
				args = phase3ChangedRaw(t, raw, "quantity", 1)
			}
			text = fmt.Sprintf(`{"type":"tool_call","tool":"update_cart_item","arguments":%s}`, args)
		} else {
			var input struct {
				Messages []ChatMessage `json:"messages"`
			}
			if err := json.NewDecoder(req.Body).Decode(&input); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(input.Messages[len(input.Messages)-1].Content, `"operation_conflict"`) {
				t.Fatal("conflict not returned to model")
			}
		}
		chunk, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]string{"content": text}}}})
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("data: " + string(chunk) + "\n\ndata: [DONE]\n\n"))}, nil
	})
	result, err := r.runReactAgent(context.Background(), run, runPlan{Route: "non_guide", Intent: "cart_service"}, "修改选中状态", nil, func(domain.SSEEvent) error { return nil })
	if err != nil || len(result.Observations) != 2 {
		t.Fatal(result, err)
	}
	assertWriteArgumentError(t, result.Observations[1], "operation_conflict", "operation_id")
	phase3AssertTraces(t, db, run, []string{"executed", "conflict"})
}

type phase3BlockedClaimStore struct {
	store.Store
	db      *sql.DB
	blocker *sql.Tx
}

func (s *phase3BlockedClaimStore) PrepareToolOperation(ctx context.Context, account, run, id string, request domain.ToolWriteRequest) (domain.ToolOperation, error) {
	op, err := s.Store.PrepareToolOperation(ctx, account, run, id, request)
	if err != nil {
		return op, err
	}
	if s.blocker == nil {
		s.blocker, err = s.db.BeginTx(context.Background(), nil)
		if err != nil {
			return op, err
		}
		_, err = s.blocker.Exec(`INSERT INTO agent_tool_operation_results(account_id,operation_id,result_version) VALUES(?,?,0)`, account, op.OperationID)
	}
	return op, err
}

func TestPhase3SixToolWaitingTraceAndRecoveryMySQL(t *testing.T) {
	for _, tool := range phase3Tools {
		t.Run(tool, func(t *testing.T) {
			db, r, run, raw := phase3AgentFixture(t, tool)
			realStore := r.store
			blocked := &phase3BlockedClaimStore{Store: realStore, db: db}
			r.replaceStoreForTest(blocked)
			t.Cleanup(func() {
				if blocked.blocker != nil {
					_ = blocked.blocker.Rollback()
				}
			})
			r.llm = NewLLMClient(ModelConfig{APIKey: "local", BaseURL: "http://model.invalid"})
			r.llm.http.Transport = writeToolRoundTripper(func(req *http.Request) (*http.Response, error) {
				if err := req.Context().Err(); err != nil {
					return nil, err
				}
				text := fmt.Sprintf(`{"type":"tool_call","tool":%q,"arguments":%s}`, tool, raw)
				chunk, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]string{"content": text}}}})
				return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("data: " + string(chunk) + "\n\ndata: [DONE]\n\n"))}, nil
			})
			ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
			result, err := r.runReactAgent(ctx, run, runPlan{Route: "non_guide", Intent: phase3Intent(tool)}, "执行当前业务", nil, func(domain.SSEEvent) error { return nil })
			cancel()
			if err != nil && !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
				t.Fatal("unexpected caller error", err)
			}
			if len(result.Observations) != 1 {
				t.Fatal(result)
			}
			waiting := result.Observations[0]
			assertWriteArgumentError(t, waiting, "operation_waiting", "operation_id")
			phase3AssertTraces(t, db, run, []string{"waiting"})
			if blocked.blocker == nil {
				t.Fatal("missing blocking transaction")
			}
			if err = blocked.blocker.Rollback(); err != nil {
				t.Fatal(err)
			}
			r = NewRuntime(realStore, r.configs, r.logger, RuntimeConfig{})
			recovered := r.executeTool(context.Background(), run, reactAction{Tool: tool, Arguments: raw}, toolExecutionContext{})
			if !recovered.OK || recovered.Operation.State != "executed" || recovered.Operation.OperationID != waiting.Operation.OperationID {
				t.Fatal("waiting retry did not recover original identity", observationForModel(recovered))
			}
		})
	}
}
