package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
	"github.com/LYP-leo/xzxg-shop/backend/src/store"
)

func readToolPlan(tool string) runPlan {
	switch tool {
	case toolSearchProducts, toolSearchImage:
		return runPlan{Route: "guide", Intent: "category_shop_no_brand"}
	case toolSearchKnowledge:
		return runPlan{Route: "non_guide", Intent: "after_sales_service"}
	case toolGetCart, toolPreviewDiscount:
		return runPlan{Route: "non_guide", Intent: "cart_service"}
	case toolListCoupons, toolListUserCoupons, toolListPromotions:
		return runPlan{Route: "non_guide", Intent: "coupon_service"}
	case toolListReviews:
		return runPlan{Route: "non_guide", Intent: "review_service"}
	default:
		return runPlan{Route: "non_guide", Intent: "order_service"}
	}
}
func readModelResponse(text string) *http.Response {
	chunk, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]string{"content": text}}}})
	return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("data: " + string(chunk) + "\n\ndata: [DONE]\n\n"))}
}
func readModelObservation(t *testing.T, req *http.Request) string {
	t.Helper()
	var input struct {
		Messages []ChatMessage `json:"messages"`
	}
	if err := json.NewDecoder(req.Body).Decode(&input); err != nil {
		t.Fatal(err)
	}
	last := input.Messages[len(input.Messages)-1].Content
	if !strings.HasPrefix(last, "Observation:\n") {
		t.Fatalf("no observation in model request: %s", last)
	}
	return strings.SplitN(strings.TrimPrefix(last, "Observation:\n"), "\n\n", 2)[0]
}

func TestReadToolsReactCorrectionObservationAndActualTrace(t *testing.T) {
	for tool, valid := range validReadArguments {
		t.Run(tool, func(t *testing.T) {
			s := newReadToolSpy()
			r := readImageRuntime(s)
			r.logger = slog.New(slog.NewTextHandler(io.Discard, nil))
			r.llm = NewLLMClient(ModelConfig{APIKey: "local", BaseURL: "http://model.invalid"})
			requests := 0
			bad := changedReadArguments(t, tool, "unexpected", `1`)
			r.llm.http.Transport = writeToolRoundTripper(func(req *http.Request) (*http.Response, error) {
				requests++
				switch requests {
				case 1:
					return readModelResponse(fmt.Sprintf(`{"type":"tool_call","tool":%q,"arguments":%s}`, tool, bad)), nil
				case 2:
					if len(s.calls) != 0 {
						t.Fatalf("bad ReAct input invoked business: %v", s.calls)
					}
					assertWriteErrorInJSON(t, readModelObservation(t, req), "unknown_field", "unexpected")
					assertWriteErrorTrace(t, s.writeToolSpy, tool, "unknown_field", "unexpected")
					return readModelResponse(fmt.Sprintf(`{"type":"tool_call","tool":%q,"arguments":%s}`, tool, valid)), nil
				case 3:
					if s.calls[tool] != 1 {
						t.Fatal("corrected request count", s.calls)
					}
					observation := readModelObservation(t, req)
					if !strings.Contains(observation, `"ok":true`) {
						t.Fatal(observation)
					}
					return readModelResponse("<final>已根据查询结果处理。</final>"), nil
				default:
					t.Fatalf("unexpected request %d", requests)
					return nil, fmt.Errorf("unexpected model request")
				}
			})
			result, err := r.runReactAgent(context.Background(), domain.AgentRun{RunID: "run_test", AccountID: "acct_test"}, readToolPlan(tool), "查询当前信息", nil, func(domain.SSEEvent) error { return nil })
			if err != nil || requests != 3 || len(result.Observations) != 2 || result.Observations[0].OK || !result.Observations[1].OK {
				t.Fatal(result, requests, err)
			}
		})
	}
}

func TestReadToolsTrustedDocumentOriginalErrorsReachModelAndTrace(t *testing.T) {
	for _, tc := range []struct{ raw, code, field string }{
		{`{"query":"one","query":"two"}`, "duplicate_field", "query"},
		{`{"query":123}`, "invalid_type", "query"}, {`{"document_id":null}`, "null_not_allowed", "document_id"},
		{`[]`, "expected_object", "$"}, {`{"limit":0}`, "invalid_value", "limit"},
	} {
		t.Run(tc.code, func(t *testing.T) {
			s := newReadToolSpy()
			r := readRuntime(s)
			r.logger = slog.New(slog.NewTextHandler(io.Discard, nil))
			r.llm = NewLLMClient(ModelConfig{APIKey: "local", BaseURL: "http://model.invalid"})
			requests := 0
			r.llm.http.Transport = writeToolRoundTripper(func(req *http.Request) (*http.Response, error) {
				requests++
				if requests == 1 {
					return readModelResponse(fmt.Sprintf(`{"type":"tool_call","tool":"search_knowledge","arguments":%s}`, tc.raw)), nil
				}
				if requests == 2 {
					assertWriteErrorInJSON(t, readModelObservation(t, req), tc.code, tc.field)
					assertWriteErrorTrace(t, s.writeToolSpy, toolSearchKnowledge, tc.code, tc.field)
					if len(s.calls) != 0 {
						t.Fatal(s.calls)
					}
					return readModelResponse(`{"type":"tool_call","tool":"search_knowledge","arguments":{"query":"用户标题","document_id":"guessed","product_id":"p_intersection"}}`), nil
				}
				return readModelResponse("<final>当前未取得可用资料。</final>"), nil
			})
			result, err := r.runReactAgent(context.Background(), domain.AgentRun{RunID: "run_test", AccountID: "acct_test"}, readToolPlan(toolSearchKnowledge), "根据《用户标题》回答", nil, func(domain.SSEEvent) error { return nil })
			if err != nil || len(result.Observations) != 2 || len(s.plans) != 1 || s.plans[0].DocumentTitle != "用户标题" || s.plans[0].DocumentID != "" || s.plans[0].ProductID != "p_intersection" || s.plans[0].Query != "" {
				t.Fatal(result, s.plans, err)
			}
			// Preserve original raw parameters for diagnostics even when DB JSON would
			// normalize duplicate keys in the structured arguments value.
			for _, trace := range s.traces {
				if trace.Stage == "tools" {
					var payload struct {
						Raw string `json:"arguments_raw"`
					}
					if err := json.Unmarshal([]byte(trace.MetadataJSON), &payload); err != nil {
						t.Fatal(err)
					}
					if payload.Raw != tc.raw {
						t.Fatal("original input washed from trace", payload.Raw, tc.raw)
					}
					break
				}
			}
		})
	}
}

func TestReadToolsInvalidOrderArgumentsCannotExpireOrdersMySQL(t *testing.T) {
	db, r, run := operationAgentFixture(t)
	ctx := context.Background()
	s := store.NewMySQLStore(db)
	if _, ok := s.AddCartItem(ctx, run.AccountID, "p_mouse_001", "", 1); !ok {
		t.Fatal("seed cart")
	}
	orders, ok := s.CreateOrderFromCart(ctx, run.AccountID)
	if !ok || len(orders) != 1 {
		t.Fatal("seed order")
	}
	if _, err := db.Exec(`UPDATE orders SET payment_deadline_at=? WHERE order_id=?`, time.Now().Add(-time.Hour), orders[0].OrderID); err != nil {
		t.Fatal(err)
	}
	for _, call := range []reactAction{{Tool: toolListOrders, Arguments: json.RawMessage(`{"limit":0}`)}, {Tool: toolGetOrder, Arguments: json.RawMessage(`{"order_id":null}`)}} {
		obs := r.executeTool(ctx, run, call, toolExecutionContext{})
		if obs.OK || obs.Error == nil {
			t.Fatal(observationForModel(obs))
		}
	}
	assertPending := func() {
		t.Helper()
		var status, payment string
		if err := db.QueryRow(`SELECT o.status,p.status FROM orders o JOIN payments p ON p.order_id=o.order_id WHERE o.order_id=?`, orders[0].OrderID).Scan(&status, &payment); err != nil || status != "pending_payment" || payment != "pending" {
			t.Fatal("parameter error triggered expiry cleanup", status, payment, err)
		}
	}
	assertPending()
	r.llm = NewLLMClient(ModelConfig{APIKey: "local", BaseURL: "http://model.invalid"})
	requests := 0
	r.llm.http.Transport = writeToolRoundTripper(func(req *http.Request) (*http.Response, error) {
		requests++
		if requests == 1 {
			return readModelResponse(`{"type":"tool_call","tool":"list_orders","arguments":{"limit":0}}`), nil
		}
		if requests == 2 {
			assertPending()
			assertWriteErrorInJSON(t, readModelObservation(t, req), "invalid_value", "limit")
			return readModelResponse(`{"type":"tool_call","tool":"list_orders","arguments":{"limit":10,"status":"closed_timeout"}}`), nil
		}
		return readModelResponse("<final>订单已超时关闭。</final>"), nil
	})
	result, err := r.runReactAgent(ctx, run, readToolPlan(toolListOrders), "查询订单", nil, func(domain.SSEEvent) error { return nil })
	if err != nil || len(result.Observations) != 2 || !result.Observations[1].OK || len(result.Observations[1].Orders) != 1 || result.Observations[1].Orders[0].Status != "closed_timeout" {
		t.Fatal(result, err)
	}
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM agent_trace_events WHERE run_id=? AND stage='tools' AND JSON_UNQUOTE(JSON_EXTRACT(metadata_json,'$.error.code'))='invalid_value' AND JSON_UNQUOTE(JSON_EXTRACT(metadata_json,'$.error.field'))='limit'`, run.RunID).Scan(&count); err != nil || count != 1 {
		t.Fatal("parameter error absent from persisted trace", count, err)
	}
}
