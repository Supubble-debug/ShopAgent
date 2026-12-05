package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
	"github.com/LYP-leo/xzxg-shop/backend/src/store"
)

// Embed the interface so unexpected Store calls panic instead of silently succeeding.
type writeToolSpy struct {
	store.Store
	calls                            map[string]int
	quantity                         int
	selected                         *bool
	method, reason, productID, skuID string
	review                           domain.ProductReviewInput
	traces                           []domain.AgentTraceInput
	operations                       map[string]domain.ToolOperation
	operationResults                 map[string]domain.ToolOperationResult
}

func newWriteToolSpy() *writeToolSpy                               { return &writeToolSpy{calls: map[string]int{}} }
func (s *writeToolSpy) IsRunCanceled(context.Context, string) bool { return false }
func (s *writeToolSpy) GetCart(context.Context, string) domain.Cart {
	s.calls[toolGetCart]++
	return domain.Cart{Items: []domain.CartItem{{ProductID: "p_test", Name: "测试商品"}}, Summary: domain.CartSummary{SelectedCount: 1}}
}
func (s *writeToolSpy) AddCartItem(_ context.Context, _, productID, skuID string, quantity int) (domain.Cart, bool) {
	s.calls[toolAddCartItem]++
	s.productID, s.skuID, s.quantity = productID, skuID, quantity
	return domain.Cart{}, true
}
func (s *writeToolSpy) UpdateCartItem(_ context.Context, _, _ string, quantity *int, selected *bool) (domain.Cart, bool) {
	s.calls[toolUpdateCartItem]++
	s.selected = selected
	if quantity != nil {
		s.quantity = *quantity
	}
	return domain.Cart{}, true
}
func (s *writeToolSpy) DeleteCartItem(context.Context, string, string) (domain.Cart, bool) {
	s.calls[toolDeleteCartItem]++
	return domain.Cart{}, true
}
func (s *writeToolSpy) CreateOrderFromCart(context.Context, string) ([]domain.Order, bool) {
	s.calls[toolCheckout]++
	return []domain.Order{{OrderID: "ord_test"}}, true
}
func (s *writeToolSpy) PayOrder(_ context.Context, _, _, method string) (domain.Order, domain.Payment, bool) {
	s.calls[toolPayOrder]++
	s.method = method
	return domain.Order{}, domain.Payment{}, true
}
func (s *writeToolSpy) CancelOrder(_ context.Context, _, _, reason string) (domain.Order, bool) {
	s.calls[toolCancelOrder]++
	s.reason = reason
	return domain.Order{}, true
}
func (s *writeToolSpy) ConfirmReceipt(context.Context, string, string) (domain.Order, bool) {
	s.calls[toolConfirmReceipt]++
	return domain.Order{}, true
}
func (s *writeToolSpy) ClaimCoupon(context.Context, string, string) (domain.UserCoupon, bool) {
	s.calls[toolClaimCoupon]++
	return domain.UserCoupon{}, true
}
func (s *writeToolSpy) CreateProductReview(_ context.Context, _, _, _ string, input domain.ProductReviewInput) (domain.ProductReview, bool) {
	s.calls[toolCreateReview]++
	s.review = input
	return domain.ProductReview{}, true
}

var validWriteArguments = map[string]string{
	toolAddCartItem:    `{"product_id":"p_test"}`,
	toolUpdateCartItem: `{"cart_item_id":"cart_test","selected":false}`,
	toolDeleteCartItem: `{"cart_item_id":"cart_test"}`,
	toolCheckout:       `{}`,
	toolPayOrder:       `{"order_id":"ord_test"}`,
	toolCancelOrder:    `{"order_id":"ord_test"}`,
	toolConfirmReceipt: `{"order_id":"ord_test"}`,
	toolClaimCoupon:    `{"coupon_id":"coupon_test"}`,
	toolCreateReview:   `{"order_id":"ord_test","order_item_id":"oi_test","rating":5,"content":"满意"}`,
}

// Exercise direct methods as well as executeTool, because both are callable in this package.
func invokeWriteTool(r *Runtime, tool, raw string, direct bool) toolObservation {
	ctx := context.Background()
	ctx = context.WithValue(ctx, toolOperationContextKey{}, toolOperationScope{AccountID: "acct_test", RunID: "run_test"})
	args := json.RawMessage(raw)
	if direct {
		switch tool {
		case toolAddCartItem:
			return r.toolAddCartItem(ctx, "acct_test", args, map[string]bool{"p_test": true})
		case toolUpdateCartItem:
			return r.toolUpdateCartItem(ctx, "acct_test", args)
		case toolDeleteCartItem:
			return r.toolDeleteCartItem(ctx, "acct_test", args)
		case toolCheckout:
			return r.toolCheckout(ctx, "acct_test", args)
		case toolPayOrder:
			return r.toolPayOrder(ctx, "acct_test", args)
		case toolCancelOrder:
			return r.toolCancelOrder(ctx, "acct_test", args)
		case toolConfirmReceipt:
			return r.toolConfirmReceipt(ctx, "acct_test", args)
		case toolClaimCoupon:
			return r.toolClaimCoupon(ctx, "acct_test", args)
		case toolCreateReview:
			return r.toolCreateProductReview(ctx, "acct_test", args)
		}
	}
	return r.executeTool(ctx, domain.AgentRun{AccountID: "acct_test", RunID: "run_test"}, reactAction{Tool: tool, Arguments: args}, toolExecutionContext{AllowedAddProductIDs: map[string]bool{"p_test": true}})
}

func assertWriteArgumentError(t *testing.T, obs toolObservation, code, field string) {
	t.Helper()
	var payload struct {
		Error *struct{ Code, Field, Reason string } `json:"error"`
	}
	if err := json.Unmarshal([]byte(observationForModel(obs)), &payload); err != nil {
		t.Fatal(err)
	}
	if obs.OK || payload.Error == nil || payload.Error.Code != code || payload.Error.Field != field || payload.Error.Reason == "" {
		t.Errorf("want error %s at %s, got %s", code, field, observationForModel(obs))
	}
}

func changedWriteArguments(tool, field, value string) string {
	var fields map[string]json.RawMessage
	_ = json.Unmarshal([]byte(validWriteArguments[tool]), &fields)
	if value == "<missing>" {
		delete(fields, field)
	} else {
		fields[field] = json.RawMessage(value)
	}
	raw, _ := json.Marshal(fields)
	return string(raw)
}

func TestWriteToolsRejectMalformedArgumentsBeforeStore(t *testing.T) {
	for tool := range validWriteArguments {
		for _, tc := range []struct{ raw, code, field string }{
			{`{"product_id":"p_test",`, "invalid_json", "$"},
			{`{} {}`, "invalid_json", "$"},
			{`[]`, "expected_object", "$"}, {`"x"`, "expected_object", "$"}, {`1`, "expected_object", "$"}, {`true`, "expected_object", "$"},
			{`null`, "null_not_allowed", "$"}, {` `, "invalid_json", "$"},
			{changedWriteArguments(tool, "unexpected", "1"), "unknown_field", "unexpected"},
			{`{"order_id":"a","order_id":"b"}`, "duplicate_field", "order_id"},
		} {
			for _, direct := range []bool{false, true} {
				t.Run(tool+"/"+tc.raw+map[bool]string{true: "/direct", false: "/dispatch"}[direct], func(t *testing.T) {
					s := newWriteToolSpy()
					r := &Runtime{store: s}
					obs := invokeWriteTool(r, tool, tc.raw, direct)
					assertWriteArgumentError(t, obs, tc.code, tc.field)
					for method, count := range s.calls {
						if count != 0 {
							t.Errorf("Store.%s called %d times", method, count)
						}
					}
				})
			}
		}
	}
}

func TestWriteToolsMissingArgumentsAndEmptyObjects(t *testing.T) {
	for tool := range validWriteArguments {
		if tool == toolCheckout {
			continue
		}
		firstRequired := map[string]string{toolAddCartItem: "product_id", toolUpdateCartItem: "cart_item_id", toolDeleteCartItem: "cart_item_id", toolPayOrder: "order_id", toolCancelOrder: "order_id", toolConfirmReceipt: "order_id", toolClaimCoupon: "coupon_id", toolCreateReview: "order_id"}[tool]
		for _, tc := range []struct{ raw, field string }{{"", "$"}, {"{}", firstRequired}} {
			for _, direct := range []bool{true, false} {
				s := newWriteToolSpy()
				obs := invokeWriteTool(&Runtime{store: s}, tool, tc.raw, direct)
				assertWriteArgumentError(t, obs, "missing_field", tc.field)
				if len(s.calls) != 0 {
					t.Errorf("%s called Store: %v", tool, s.calls)
				}
			}
		}
	}
}

func TestWriteToolsStringBoundsAndExactFieldNames(t *testing.T) {
	for _, tc := range []struct {
		tool, field string
		max         int
	}{
		{toolAddCartItem, "product_id", 64}, {toolAddCartItem, "sku_id", 64},
		{toolUpdateCartItem, "cart_item_id", 64}, {toolDeleteCartItem, "cart_item_id", 64},
		{toolPayOrder, "order_id", 64}, {toolCancelOrder, "order_id", 64}, {toolCancelOrder, "reason", 256},
		{toolConfirmReceipt, "order_id", 64}, {toolClaimCoupon, "coupon_id", 64},
		{toolCreateReview, "order_id", 64}, {toolCreateReview, "order_item_id", 64},
	} {
		t.Run(tc.tool+"/"+tc.field, func(t *testing.T) {
			for _, value := range []string{"", strings.Repeat("中", tc.max+1)} {
				if tc.field == "sku_id" && value == "" {
					continue
				}
				encoded, _ := json.Marshal(value)
				s := newWriteToolSpy()
				obs := invokeWriteTool(&Runtime{store: s}, tc.tool, changedWriteArguments(tc.tool, tc.field, string(encoded)), true)
				assertWriteArgumentError(t, obs, "invalid_value", tc.field)
				if len(s.calls) != 0 {
					t.Errorf("Store calls=%v", s.calls)
				}
			}
			// A case-variant key must not be decoded using Go's case-insensitive matching.
			key := strings.ToUpper(tc.field)
			s := newWriteToolSpy()
			obs := invokeWriteTool(&Runtime{store: s}, tc.tool, changedWriteArguments(tc.tool, key, `"x"`), true)
			assertWriteArgumentError(t, obs, "unknown_field", key)
			if len(s.calls) != 0 {
				t.Errorf("Store calls=%v", s.calls)
			}
		})
	}
}

func TestWriteToolsAcceptExplicitValuesAndBoundaries(t *testing.T) {
	quote := func(s string) string { raw, _ := json.Marshal(s); return string(raw) }
	for _, tc := range []struct{ tool, raw string }{
		{toolAddCartItem, `{"product_id":" p_test ","sku_id":" ","quantity":2147483647}`},
		{toolUpdateCartItem, `{"cart_item_id":"cart_test","quantity":1}`},
		{toolUpdateCartItem, `{"cart_item_id":"cart_test","quantity":2147483647,"selected":false}`},
		{toolUpdateCartItem, `{"cart_item_id":"cart_test","selected":true}`},
		{toolCancelOrder, changedWriteArguments(toolCancelOrder, "reason", quote(strings.Repeat("中", 256)))},
		{toolCreateReview, changedWriteArguments(toolCreateReview, "content", quote(strings.Repeat("中", 21845)))},
		{toolCreateReview, changedWriteArguments(toolCreateReview, "rating", `1`)},
		{toolCreateReview, changedWriteArguments(toolCreateReview, "tags", `[`+strings.Repeat(quote(strings.Repeat("中", 64))+`,`, 19)+quote(strings.Repeat("中", 64))+`]`)},
	} {
		t.Run(tc.tool+"/"+tc.raw[:min(50, len(tc.raw))], func(t *testing.T) {
			s := newWriteToolSpy()
			obs := invokeWriteTool(&Runtime{store: s}, tc.tool, tc.raw, true)
			if !obs.OK || s.calls[tc.tool] != 1 {
				t.Fatalf("obs=%+v calls=%v", obs, s.calls)
			}
			if tc.tool == toolAddCartItem && (s.productID != "p_test" || s.skuID != "" || s.quantity != 2147483647) {
				t.Fatalf("normalization/boundary: %+v", s)
			}
		})
	}
	// Normalization and an explicit empty array retain the declared semantics.
	s := newWriteToolSpy()
	obs := invokeWriteTool(&Runtime{store: s}, toolCreateReview, `{"order_id":" ord_test ","order_item_id":"oi_test","rating":5,"content":" 满意 ","tags":[" 做工好 "]}`, true)
	if !obs.OK || s.review.Content != "满意" || len(s.review.Tags) != 1 || s.review.Tags[0] != "做工好" {
		t.Fatalf("review normalization: %+v obs=%+v", s.review, obs)
	}
	for _, direct := range []bool{true, false} {
		s := newWriteToolSpy()
		obs := invokeWriteTool(&Runtime{store: s}, toolCheckout, "", direct)
		if !obs.OK || s.calls[toolCheckout] != 1 {
			t.Fatalf("checkout omitted args: obs=%+v calls=%v", obs, s.calls)
		}
	}
}

func TestWriteToolsRejectInvalidFieldsBeforeStore(t *testing.T) {
	type fieldCase struct {
		tool, field string
		required    bool
		badType     string
	}
	fields := []fieldCase{
		{toolAddCartItem, "product_id", true, `1`}, {toolAddCartItem, "sku_id", false, `false`}, {toolAddCartItem, "quantity", false, `"abc"`},
		{toolUpdateCartItem, "cart_item_id", true, `1`}, {toolUpdateCartItem, "quantity", false, `"abc"`}, {toolUpdateCartItem, "selected", false, `0`},
		{toolDeleteCartItem, "cart_item_id", true, `1`}, {toolPayOrder, "order_id", true, `1`}, {toolPayOrder, "method", false, `false`},
		{toolCancelOrder, "order_id", true, `1`}, {toolCancelOrder, "reason", false, `[]`}, {toolConfirmReceipt, "order_id", true, `1`},
		{toolClaimCoupon, "coupon_id", true, `1`}, {toolCreateReview, "order_id", true, `1`}, {toolCreateReview, "order_item_id", true, `1`},
		{toolCreateReview, "rating", true, `"5"`}, {toolCreateReview, "content", true, `1`}, {toolCreateReview, "tags", false, `"a"`},
	}
	for _, f := range fields {
		cases := []struct{ value, code string }{{"null", "null_not_allowed"}, {f.badType, "invalid_type"}}
		if f.required {
			cases = append(cases, struct{ value, code string }{"<missing>", "missing_field"})
		}
		for _, tc := range cases {
			for _, direct := range []bool{false, true} {
				t.Run(f.tool+"/"+f.field+"/"+tc.value+map[bool]string{true: "/direct", false: "/dispatch"}[direct], func(t *testing.T) {
					s := newWriteToolSpy()
					obs := invokeWriteTool(&Runtime{store: s}, f.tool, changedWriteArguments(f.tool, f.field, tc.value), direct)
					assertWriteArgumentError(t, obs, tc.code, f.field)
					if len(s.calls) != 0 {
						t.Errorf("unexpected Store calls: %v", s.calls)
					}
				})
			}
		}
	}
}

func TestWriteToolsRejectInvalidValuesBeforeStore(t *testing.T) {
	quote := func(s string) string { b, _ := json.Marshal(s); return string(b) }
	for _, tc := range []struct{ tool, field, value, code, errorField string }{
		{toolAddCartItem, "product_id", `" "`, "invalid_value", "product_id"},
		{toolAddCartItem, "product_id", quote(strings.Repeat("中", 65)), "invalid_value", "product_id"},
		{toolAddCartItem, "sku_id", quote(strings.Repeat("s", 65)), "invalid_value", "sku_id"},
		{toolAddCartItem, "quantity", `0`, "invalid_value", "quantity"}, {toolAddCartItem, "quantity", `-1`, "invalid_value", "quantity"},
		{toolAddCartItem, "quantity", `2147483648`, "invalid_value", "quantity"}, {toolAddCartItem, "quantity", `1.5`, "invalid_type", "quantity"},
		{toolAddCartItem, "quantity", `1e0`, "invalid_type", "quantity"}, {toolAddCartItem, "quantity", `99999999999999999999999`, "invalid_value", "quantity"},
		{toolUpdateCartItem, "quantity", `0`, "invalid_value", "quantity"}, {toolUpdateCartItem, "quantity", `-1`, "invalid_value", "quantity"},
		{toolUpdateCartItem, "quantity", `2147483648`, "invalid_value", "quantity"}, {toolUpdateCartItem, "selected", "<missing>", "invalid_value", "$"},
		{toolPayOrder, "method", `"alipay"`, "invalid_value", "method"}, {toolPayOrder, "method", `""`, "invalid_value", "method"},
		{toolPayOrder, "method", `"MOCK"`, "invalid_value", "method"},
		{toolCancelOrder, "reason", `" "`, "invalid_value", "reason"}, {toolCancelOrder, "reason", quote(strings.Repeat("中", 257)), "invalid_value", "reason"},
		{toolCreateReview, "rating", `0`, "invalid_value", "rating"}, {toolCreateReview, "rating", `6`, "invalid_value", "rating"},
		{toolCreateReview, "rating", `3.5`, "invalid_type", "rating"}, {toolCreateReview, "content", `" "`, "invalid_value", "content"},
		{toolCreateReview, "content", quote(strings.Repeat("中", 21846)), "invalid_value", "content"},
		{toolCreateReview, "tags", `[null]`, "null_not_allowed", "tags[0]"}, {toolCreateReview, "tags", `[1]`, "invalid_type", "tags[0]"},
		{toolCreateReview, "tags", `[" "]`, "invalid_value", "tags[0]"}, {toolCreateReview, "tags", `[` + quote(strings.Repeat("中", 65)) + `]`, "invalid_value", "tags[0]"},
		{toolCreateReview, "tags", `[` + strings.Repeat(`"a",`, 20) + `"a"]`, "invalid_value", "tags"},
	} {
		t.Run(tc.tool+"/"+tc.field+"/"+tc.code+"/"+tc.errorField+"/"+tc.value[:min(len(tc.value), 20)], func(t *testing.T) {
			s := newWriteToolSpy()
			obs := invokeWriteTool(&Runtime{store: s}, tc.tool, changedWriteArguments(tc.tool, tc.field, tc.value), true)
			assertWriteArgumentError(t, obs, tc.code, tc.errorField)
			if len(s.calls) != 0 {
				t.Errorf("unexpected Store calls: %v", s.calls)
			}
		})
	}
}

func TestWriteToolsValidDefaultsAndUpdates(t *testing.T) {
	for tool, raw := range validWriteArguments {
		t.Run(tool, func(t *testing.T) {
			s := newWriteToolSpy()
			obs := invokeWriteTool(&Runtime{store: s}, tool, raw, true)
			if !obs.OK || s.calls[tool] != 1 {
				t.Fatalf("obs=%+v calls=%v", obs, s.calls)
			}
			switch tool {
			case toolAddCartItem:
				if s.quantity != 1 || s.skuID != "" {
					t.Errorf("defaults: %+v", s)
				}
			case toolUpdateCartItem:
				if s.selected == nil || *s.selected {
					t.Errorf("selected=false lost: %+v", s)
				}
			case toolPayOrder:
				if s.method != "mock_balance" {
					t.Errorf("method=%q", s.method)
				}
			case toolCancelOrder:
				if s.reason != "用户取消" {
					t.Errorf("reason=%q", s.reason)
				}
			case toolCreateReview:
				if s.review.Tags == nil || len(s.review.Tags) != 0 {
					t.Errorf("tags=%v", s.review.Tags)
				}
			}
		})
	}
	for _, raw := range []string{"", `{}`} {
		s := newWriteToolSpy()
		if obs := invokeWriteTool(&Runtime{store: s}, toolCheckout, raw, false); !obs.OK {
			t.Errorf("checkout %q: %+v", raw, obs)
		}
	}
	for _, method := range []string{`"mock"`, `"mock_balance"`, `" mock "`} {
		s := newWriteToolSpy()
		obs := invokeWriteTool(&Runtime{store: s}, toolPayOrder, changedWriteArguments(toolPayOrder, "method", method), true)
		if !obs.OK || s.method != "mock_balance" {
			t.Errorf("method %s: %+v, %s", method, obs, s.method)
		}
	}
}
