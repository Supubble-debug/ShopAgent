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

	"github.com/LYP-leo/xzxg-shop/backend/src/configcenter"
	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

func (s *writeToolSpy) GetActiveAgentPrompt(context.Context, string) (domain.AgentPrompt, bool) {
	return domain.AgentPrompt{}, false
}
func (s *writeToolSpy) RecordAgentTrace(_ context.Context, trace domain.AgentTraceInput) error {
	s.traces = append(s.traces, trace)
	return nil
}

type writeToolRoundTripper func(*http.Request) (*http.Response, error)

func (f writeToolRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func testWriteRuntime(s *writeToolSpy) *Runtime {
	return NewRuntime(s, configcenter.NewMemoryCenter(nil), slog.New(slog.NewTextHandler(io.Discard, nil)), RuntimeConfig{Models: ModelConfig{APIKey: "test-only", BaseURL: "http://model.invalid"}})
}

func assertWriteErrorInJSON(t *testing.T, raw, code, field string) {
	t.Helper()
	var payload struct {
		Error *toolArgumentError `json:"error"`
	}
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Error == nil || payload.Error.Code != code || payload.Error.Field != field || payload.Error.Reason == "" {
		t.Fatalf("structured error lost in %s", raw)
	}
}

func assertWriteErrorTrace(t *testing.T, s *writeToolSpy, tool, code, field string) {
	t.Helper()
	for _, trace := range s.traces {
		if trace.Stage != "tools" || trace.EventType != tool {
			continue
		}
		if trace.Status != "failed" {
			t.Fatalf("invalid tool trace status=%s", trace.Status)
		}
		assertWriteErrorInJSON(t, trace.MetadataJSON, code, field)
		var payload struct {
			Observation     json.RawMessage `json:"observation"`
			ObservationJSON string          `json:"observation_json"`
			Output          json.RawMessage `json:"output"`
		}
		if err := json.Unmarshal([]byte(trace.MetadataJSON), &payload); err != nil {
			t.Fatal(err)
		}
		assertWriteErrorInJSON(t, string(payload.Observation), code, field)
		assertWriteErrorInJSON(t, payload.ObservationJSON, code, field)
		assertWriteErrorInJSON(t, string(payload.Output), code, field)
		return
	}
	t.Fatalf("no tools trace for %s", tool)
}

// Run the actual ReAct loop with an in-memory model transport. The next request
// must contain the structured error; only the corrected call may reach Store.
func TestWriteToolsReactErrorObservationTraceAndCorrection(t *testing.T) {
	for _, tc := range []struct{ tool, intent, raw, code, field string }{
		{toolAddCartItem, "cart_service", `{"product_id":"p_test","quantity":"abc"}`, "invalid_type", "quantity"},
		{toolUpdateCartItem, "cart_service", `{"cart_item_id":"cart_test","selected":false,"quantity":null}`, "null_not_allowed", "quantity"},
		{toolDeleteCartItem, "cart_service", `{"cart_item_id":"cart_test","extra":1}`, "unknown_field", "extra"},
		{toolCheckout, "order_service", `null`, "null_not_allowed", "$"},
		{toolPayOrder, "order_service", `{"order_id":"ord_test","method":"alipay"}`, "invalid_value", "method"},
		{toolCancelOrder, "order_service", `{"order_id":"ord_test","reason":" "}`, "invalid_value", "reason"},
		{toolConfirmReceipt, "order_service", `{"order_id":null}`, "null_not_allowed", "order_id"},
		{toolClaimCoupon, "coupon_service", `{}`, "missing_field", "coupon_id"},
		{toolCreateReview, "review_service", `{"order_id":"ord_test","order_item_id":"oi_test","rating":6,"content":"满意"}`, "invalid_value", "rating"},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			s := newWriteToolSpy()
			r := testWriteRuntime(s)
			requests := 0
			r.llm.http.Transport = writeToolRoundTripper(func(req *http.Request) (*http.Response, error) {
				requests++
				var request struct {
					Messages []ChatMessage `json:"messages"`
				}
				if err := json.NewDecoder(req.Body).Decode(&request); err != nil {
					t.Fatal(err)
				}
				text := ""
				switch requests {
				case 1:
					text = fmt.Sprintf(`{"type":"tool_call","tool":%q,"arguments":%s}`, tc.tool, tc.raw)
				case 2:
					if len(s.calls) != 0 {
						t.Fatalf("invalid ReAct call reached Store: %v", s.calls)
					}
					last := request.Messages[len(request.Messages)-1].Content
					start := strings.Index(last, "Observation:\n")
					if start < 0 {
						t.Fatalf("no observation in next model request: %s", last)
					}
					observation := strings.SplitN(last[start+len("Observation:\n"):], "\n\n", 2)[0]
					assertWriteErrorInJSON(t, observation, tc.code, tc.field)
					assertWriteErrorTrace(t, s, tc.tool, tc.code, tc.field)
					text = fmt.Sprintf(`{"type":"tool_call","tool":%q,"arguments":%s}`, tc.tool, validWriteArguments[tc.tool])
				case 3:
					if s.calls[tc.tool] != 1 {
						t.Fatalf("corrected call count=%v", s.calls)
					}
					text = "<final>已根据结果处理。</final>"
				default:
					t.Fatalf("unexpected model call %d", requests)
				}
				chunk, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]string{"content": text}}}})
				return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("data: " + string(chunk) + "\n\ndata: [DONE]\n\n"))}, nil
			})
			result, err := r.runReactAgent(context.Background(), domain.AgentRun{RunID: "run_test", AccountID: "acct_test"}, runPlan{Route: "non_guide", Intent: tc.intent}, "处理 p_test", nil, func(domain.SSEEvent) error { return nil })
			if err != nil {
				t.Fatal(err)
			}
			if requests != 3 || len(result.Observations) != 2 || result.Observations[0].OK || !result.Observations[1].OK || result.LastText == "" {
				t.Fatalf("result=%+v requests=%d", result, requests)
			}
		})
	}
}

func TestWriteToolsFastActionsRemainValidated(t *testing.T) {
	for _, tc := range []struct{ intent, query, tool string }{
		{"cart_service", "把 p_test 加入购物车", toolAddCartItem}, {"cart_add", "把 p_test 加入购物车", toolAddCartItem},
		{"order_service", "结算购物车", toolCheckout}, {"checkout_confirm", "结算购物车", toolCheckout},
	} {
		t.Run(tc.intent, func(t *testing.T) {
			s := newWriteToolSpy()
			r := testWriteRuntime(s)
			if tc.tool == toolAddCartItem {
				r.replaceStoreForTest(legacyCartCatalogSpy(s))
			}
			result, handled, err := r.runNonGuideAction(context.Background(), domain.AgentRun{AccountID: "acct_test", RunID: "run_test"}, runPlan{Route: "non_guide", Intent: tc.intent}, tc.query, func(domain.SSEEvent) error { return nil })
			if err != nil || !handled || len(result.Observations) != 1 || !result.Observations[0].OK || s.calls[tc.tool] != 1 {
				t.Fatalf("result=%+v handled=%v err=%v calls=%v", result, handled, err, s.calls)
			}
			if tc.tool == toolAddCartItem && s.quantity != 1 {
				t.Errorf("fast add quantity=%d", s.quantity)
			}
		})
	}
	// A literal ID from the quick action parser must still meet the tool contract.
	s := newWriteToolSpy()
	r := testWriteRuntime(s)
	result, handled, err := r.runNonGuideAction(context.Background(), domain.AgentRun{AccountID: "acct_test", RunID: "run_test"}, runPlan{Route: "non_guide", Intent: "cart_service"}, "把 p_"+strings.Repeat("a", 64)+" 加入购物车", func(domain.SSEEvent) error { return nil })
	if err != nil || !handled || len(result.Observations) != 1 {
		t.Fatalf("result=%+v handled=%v err=%v", result, handled, err)
	}
	assertWriteArgumentError(t, result.Observations[0], "invalid_value", "product_id")
	if len(s.calls) != 0 {
		t.Fatalf("invalid fast action reached Store: %v", s.calls)
	}
	assertWriteErrorTrace(t, s, toolAddCartItem, "invalid_value", "product_id")
}
