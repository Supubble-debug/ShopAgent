package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
	"net/http"
	"strings"
	"testing"

	"github.com/LYP-leo/xzxg-shop/backend/src/store"
)

// This regression initially fails with operation_conflict on the second update.
func TestActionIdentitySameRunQuantityThenSelectedMySQL(t *testing.T) {
	db, r, run, _ := phase3AgentFixture(t, toolUpdateCartItem)
	ctx := context.Background()
	cart := store.NewMySQLStore(db).GetCart(ctx, run.AccountID)
	id := cart.Items[0].CartItemID
	if _, err := db.Exec(`INSERT INTO user_messages(message_id,session_id,account_id,client_message_id,content,attachments_json,created_at) VALUES('message_operation','session_operation',?,'action_message',?,'[]',NOW())`, run.AccountID, "把鼠标数量改成 3 件，并选中它。"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE cart_items SET selected=FALSE WHERE cart_item_id=?`, id); err != nil {
		t.Fatal(err)
	}
	a := reactAction{Tool: toolUpdateCartItem, Arguments: json.RawMessage(fmt.Sprintf(`{"cart_item_id":%q,"quantity":3}`, id))}
	b := reactAction{Tool: toolUpdateCartItem, Arguments: json.RawMessage(fmt.Sprintf(`{"cart_item_id":%q,"selected":true}`, id))}
	first := r.executeTool(ctx, run, a, toolExecutionContext{})
	second := r.executeTool(ctx, run, b, toolExecutionContext{})
	if !first.OK || !second.OK {
		t.Fatalf("two authorized logical actions must succeed: %s / %s", observationForModel(first), observationForModel(second))
	}
	if first.Operation.OperationID == second.Operation.OperationID {
		t.Fatal("distinct actions share one identity")
	}
	for _, call := range []reactAction{a, b, a} {
		replay := r.executeTool(ctx, run, call, toolExecutionContext{})
		if !replay.OK || replay.Operation.State != "replayed" {
			t.Fatal(observationForModel(replay))
		}
	}
	now := store.NewMySQLStore(db).GetCart(ctx, run.AccountID)
	if now.Items[0].Quantity != 3 || !now.Items[0].Selected {
		t.Fatal("replay reverted later action", now)
	}
	var results int
	if err := db.QueryRow(`SELECT COUNT(*) FROM agent_tool_operation_results`).Scan(&results); err != nil || results != 2 {
		t.Fatal(results, err)
	}
}

func TestActionIdentityReactReferenceCorrectionAndTraceMySQL(t *testing.T) {
	db, r, run, _ := phase3AgentFixture(t, toolUpdateCartItem)
	ctx := context.Background()
	cart := store.NewMySQLStore(db).GetCart(ctx, run.AccountID)
	id := cart.Items[0].CartItemID
	if _, err := db.Exec(`INSERT INTO user_messages(message_id,session_id,account_id,client_message_id,content,attachments_json,created_at) VALUES('message_operation','session_operation',?,'action_message',?,'[]',NOW())`, run.AccountID, "把鼠标数量改成3，再改成4。"); err != nil {
		t.Fatal(err)
	}
	r.llm = NewLLMClient(ModelConfig{APIKey: "local", BaseURL: "http://model.invalid"})
	requests := 0
	var plan domain.ToolActionPlan
	makeCall := func(ref, raw string) string {
		v, _ := json.Marshal(reactAction{Type: "tool_call", Tool: toolUpdateCartItem, ActionRef: ref, Arguments: json.RawMessage(raw)})
		return string(v)
	}
	r.llm.http.Transport = writeToolRoundTripper(func(req *http.Request) (*http.Response, error) {
		requests++
		if requests == 1 {
			var input struct {
				Messages []ChatMessage `json:"messages"`
			}
			if e := json.NewDecoder(req.Body).Decode(&input); e != nil {
				t.Fatal(e)
			}
			if !strings.Contains(input.Messages[0].Content, "plan_cart_updates") || !strings.Contains(input.Messages[0].Content, "action_ref") {
				t.Fatal("protocol not advertised")
			}
			return readModelResponse(fmt.Sprintf(`{"type":"tool_call","tool":"plan_cart_updates","arguments":{"cart_item_id":%q,"mode":"sequential"}}`, id)), nil
		}
		raw := readModelObservation(t, req)
		switch requests {
		case 2:
			var obs struct {
				OK     bool `json:"ok"`
				Result struct {
					Plan domain.ToolActionPlan `json:"plan"`
				} `json:"result"`
			}
			if e := json.Unmarshal([]byte(raw), &obs); e != nil || !obs.OK || len(obs.Result.Plan.Actions) != 2 {
				t.Fatal(raw, e)
			}
			plan = obs.Result.Plan
			return readModelResponse(makeCall("act_forged", plan.Actions[0].RequestJSON)), nil
		case 3:
			assertWriteErrorInJSON(t, raw, "action_reference_invalid", "action_ref")
			return readModelResponse(makeCall(plan.Actions[0].ActionRef, plan.Actions[0].RequestJSON)), nil
		case 4:
			if !strings.Contains(raw, `"state":"executed"`) || !strings.Contains(raw, plan.Actions[0].ActionRef) {
				t.Fatal(raw)
			}
			// Switching steps/format cannot revise an already bound action.
			return readModelResponse(makeCall(plan.Actions[0].ActionRef, fmt.Sprintf(`{ "quantity": 4, "cart_item_id": %q }`, id))), nil
		case 5:
			assertWriteErrorInJSON(t, raw, "operation_conflict", "action_ref")
			return readModelResponse(makeCall(plan.Actions[1].ActionRef, plan.Actions[1].RequestJSON)), nil
		case 6:
			if !strings.Contains(raw, `"state":"executed"`) || !strings.Contains(raw, plan.Actions[0].ActionRef) {
				t.Fatal(raw)
			}
			return readModelResponse("<final>已按顺序完成。</final>"), nil
		}
		return nil, fmt.Errorf("unexpected model request")
	})
	result, e := r.runReactAgent(ctx, run, runPlan{Route: "non_guide", Intent: "cart_service"}, "把鼠标数量改成3，再改成4。", nil, func(domain.SSEEvent) error { return nil })
	if e != nil || requests != 6 || len(result.Observations) != 5 {
		t.Fatal(result, requests, e)
	}
	rows, e := db.Query(`SELECT metadata_json FROM agent_trace_events WHERE run_id=? AND stage='tools' ORDER BY created_at,trace_event_id`, run.RunID)
	if e != nil {
		t.Fatal(e)
	}
	defer rows.Close()
	states := []string{}
	for rows.Next() {
		var raw string
		if e = rows.Scan(&raw); e != nil {
			t.Fatal(e)
		}
		var trace struct {
			Operation       *toolOperationMetadata `json:"operation"`
			ObservationJSON string                 `json:"observation_json"`
			Error           *toolArgumentError     `json:"error"`
			Output          json.RawMessage        `json:"output"`
		}
		if e = json.Unmarshal([]byte(raw), &trace); e != nil || trace.Operation == nil || trace.Operation.RunID != run.RunID {
			t.Fatal(raw, e)
		}
		states = append(states, trace.Operation.State)
		if trace.Operation.State == "executed" {
			if trace.Operation.ActionRef == "" || trace.Operation.OperationID == "" || trace.Operation.RequestHash == "" || trace.Operation.RequestJSON == "" {
				t.Fatal(raw)
			}
			if trace.Operation.ActionRef == plan.Actions[1].ActionRef && trace.Operation.DependsOn != plan.Actions[0].ActionRef {
				t.Fatal("lost dependency", raw)
			}
		}
		if trace.Error != nil {
			assertWriteErrorInJSON(t, trace.ObservationJSON, trace.Error.Code, "action_ref")
			assertWriteErrorInJSON(t, string(trace.Output), trace.Error.Code, "action_ref")
		}
	}
	if e = rows.Err(); e != nil {
		t.Fatal(e)
	}
	if fmt.Sprint(states) != "[planned failed executed conflict executed]" {
		t.Fatal(states)
	}
	if got := store.NewMySQLStore(db).GetCart(ctx, run.AccountID); got.Items[0].Quantity != 4 {
		t.Fatal(got)
	}
	// New Runtime, same refs/requests, same first snapshots; no business state reread.
	r = NewRuntime(store.NewMySQLStore(db), r.configs, r.logger, RuntimeConfig{})
	for i, a := range plan.Actions {
		obs := r.executeTool(ctx, run, reactAction{Tool: toolUpdateCartItem, ActionRef: a.ActionRef, Arguments: json.RawMessage(a.RequestJSON)}, toolExecutionContext{})
		if !obs.OK || obs.Operation.State != "replayed" || obs.Cart.Items[0].Quantity != i+3 {
			t.Fatal(observationForModel(obs))
		}
	}
}

func TestActionIdentityPlanStrictArgumentsBeforeAllocation(t *testing.T) {
	for _, tc := range []struct{ raw, code, field string }{
		{`null`, "null_not_allowed", "$"}, {`{}`, "missing_field", "cart_item_id"}, {`{"cart_item_id":"c","mode":null}`, "null_not_allowed", "mode"},
		{`{"cart_item_id":"c","mode":"new"}`, "invalid_value", "mode"}, {`{"cart_item_id":"c","extra":1}`, "unknown_field", "extra"},
		{`{"cart_item_id":"c","mode":"merged","mode":"sequential"}`, "duplicate_field", "mode"}, {`{"cart_item_id":1}`, "invalid_type", "cart_item_id"},
		{`{"cart_item_id":"c"} {}`, "invalid_json", "$"},
	} {
		t.Run(tc.code+tc.field, func(t *testing.T) {
			s := newWriteToolSpy()
			r := testWriteRuntime(s)
			obs := r.executeTool(context.Background(), domain.AgentRun{AccountID: "acct_test", RunID: "run_test"}, reactAction{Tool: toolPlanCartUpdates, Arguments: json.RawMessage(tc.raw)}, toolExecutionContext{})
			assertWriteArgumentError(t, obs, tc.code, tc.field)
			if len(s.calls) != 0 || len(s.operations) != 0 {
				t.Fatal("invalid allocation reached Store")
			}
		})
	}
}

func TestActionIdentityMergedAutoAndInvalidDoesNotBindMySQL(t *testing.T) {
	db, r, run, _ := phase3AgentFixture(t, toolUpdateCartItem)
	ctx := context.Background()
	id := store.NewMySQLStore(db).GetCart(ctx, run.AccountID).Items[0].CartItemID
	if _, e := db.Exec(`INSERT INTO user_messages(message_id,session_id,account_id,client_message_id,content,attachments_json,created_at) VALUES('message_operation','session_operation',?,'action_message','把鼠标数量改成3，并取消选中它。','[]',NOW())`, run.AccountID); e != nil {
		t.Fatal(e)
	}
	bad := reactAction{Tool: toolUpdateCartItem, Arguments: json.RawMessage(fmt.Sprintf(`{"cart_item_id":%q,"quantity":0,"selected":false}`, id))}
	assertWriteArgumentError(t, r.executeTool(ctx, run, bad, toolExecutionContext{}), "invalid_value", "quantity")
	var n int
	if e := db.QueryRow(`SELECT COUNT(*) FROM agent_tool_action_plans`).Scan(&n); e != nil || n != 0 {
		t.Fatal(n, e)
	}
	good := reactAction{Tool: toolUpdateCartItem, Arguments: json.RawMessage(fmt.Sprintf(`{"cart_item_id":%q,"quantity":3,"selected":false}`, id))}
	first := r.executeTool(ctx, run, good, toolExecutionContext{})
	if !first.OK || first.Operation.ActionRef == "" || first.Cart.Items[0].Selected {
		t.Fatal(observationForModel(first))
	}
	good.Arguments = json.RawMessage(fmt.Sprintf(`{"selected":false,"quantity":3,"cart_item_id":" %s "}`, id))
	replay := r.executeTool(ctx, run, good, toolExecutionContext{})
	if !replay.OK || replay.Operation.OperationID != first.Operation.OperationID || replay.Operation.State != "replayed" {
		t.Fatal(observationForModel(replay))
	}
	sameCoreObservationSnapshot(t, first, replay)
	if e := db.QueryRow(`SELECT COUNT(*) FROM agent_tool_operations`).Scan(&n); e != nil || n != 1 {
		t.Fatal(n, e)
	}
}

func TestActionIdentityDependentModelObservationAndTraceMySQL(t *testing.T) {
	db, r, run, _ := phase3AgentFixture(t, toolUpdateCartItem)
	ctx := context.Background()
	id := store.NewMySQLStore(db).GetCart(ctx, run.AccountID).Items[0].CartItemID
	if _, e := db.Exec(`INSERT INTO user_messages(message_id,session_id,account_id,client_message_id,content,attachments_json,created_at) VALUES('message_operation','session_operation',?,'action_message','把鼠标数量改成3，再改成4。','[]',NOW())`, run.AccountID); e != nil {
		t.Fatal(e)
	}
	p, e := store.NewMySQLStore(db).PlanCartUpdates(ctx, run.AccountID, run.RunID, id, "sequential")
	if e != nil {
		t.Fatal(e)
	}
	r.llm = NewLLMClient(ModelConfig{APIKey: "local", BaseURL: "http://model.invalid"})
	requests := 0
	r.llm.http.Transport = writeToolRoundTripper(func(req *http.Request) (*http.Response, error) {
		requests++
		index := -1
		switch requests {
		case 1:
			index = 1
		case 2:
			assertWriteErrorInJSON(t, readModelObservation(t, req), "action_dependency_pending", "operation_id")
			index = 0
		case 3:
			index = 1
		case 4:
			index = 0
		case 5:
			if !strings.Contains(readModelObservation(t, req), `"state":"replayed"`) {
				t.Fatal("missing replay")
			}
			return readModelResponse("<final>已完成。</final>"), nil
		default:
			t.Fatal("too many model calls")
		}
		a := p.Actions[index]
		raw, _ := json.Marshal(reactAction{Type: "tool_call", Tool: toolUpdateCartItem, ActionRef: a.ActionRef, Arguments: json.RawMessage(a.RequestJSON)})
		return readModelResponse(string(raw)), nil
	})
	result, e := r.runReactAgent(ctx, run, runPlan{Route: "non_guide", Intent: "cart_service"}, "把鼠标数量改成3，再改成4。", nil, func(domain.SSEEvent) error { return nil })
	if e != nil || len(result.Observations) != 4 {
		t.Fatal(result, e)
	}
	rows, e := db.Query(`SELECT metadata_json FROM agent_trace_events WHERE run_id=? AND stage='tools' ORDER BY created_at,trace_event_id`, run.RunID)
	if e != nil {
		t.Fatal(e)
	}
	defer rows.Close()
	states := []string{}
	for rows.Next() {
		var raw string
		if e = rows.Scan(&raw); e != nil {
			t.Fatal(e)
		}
		var trace struct {
			Operation toolOperationMetadata `json:"operation"`
		}
		if e = json.Unmarshal([]byte(raw), &trace); e != nil {
			t.Fatal(e)
		}
		states = append(states, trace.Operation.State)
		if trace.Operation.OperationID == "" || trace.Operation.ActionRef == "" || trace.Operation.RunID != run.RunID {
			t.Fatal(raw)
		}
	}
	if e = rows.Err(); e != nil || fmt.Sprint(states) != "[waiting executed executed replayed]" {
		t.Fatal(states, e)
	}
	if store.NewMySQLStore(db).GetCart(ctx, run.AccountID).Items[0].Quantity != 4 {
		t.Fatal("replay changed later state")
	}
}

func TestActionIdentityDirectPlanRequiresServerContext(t *testing.T) {
	s := newWriteToolSpy()
	r := testWriteRuntime(s)
	obs := r.toolPlanCartUpdates(context.Background(), "acct_test", json.RawMessage(`{"cart_item_id":"c"}`))
	assertWriteArgumentError(t, obs, "operation_identity_invalid", "operation_id")
	if len(s.operations) != 0 || len(s.calls) != 0 {
		t.Fatal("direct entry bypassed identity")
	}
}
