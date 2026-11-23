package agent

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"
)

// See docs/TOOL_CALLING_PHASE1.md for the contract and database/policy bounds.
type toolArgumentError struct {
	Code   string `json:"code"`
	Field  string `json:"field"`
	Reason string `json:"reason"`
}

func argumentFailure(tool string, err *toolArgumentError) toolObservation {
	return toolObservation{Tool: tool, Error: err, Message: fmt.Sprintf("参数 %s：%s", err.Field, err.Reason)}
}

var writeToolFields = map[string][]string{
	toolAddCartItem:    {"product_id", "sku_id", "quantity"},
	toolUpdateCartItem: {"cart_item_id", "quantity", "selected"},
	toolDeleteCartItem: {"cart_item_id"},
	toolCheckout:       {},
	toolPayOrder:       {"order_id", "method"},
	toolCancelOrder:    {"order_id", "reason"},
	toolConfirmReceipt: {"order_id"},
	toolClaimCoupon:    {"coupon_id"},
	toolCreateReview:   {"order_id", "order_item_id", "rating", "content", "tags"},
}

type writeToolArguments struct {
	ProductID, SkuID, CartItemID, OrderID, OrderItemID, CouponID string
	Method, Reason, Content                                      string
	Quantity                                                     *int
	Selected                                                     *bool
	Rating                                                       int
	Tags                                                         []string
}

// No caller may use this result when err != nil. In particular, a valid field
// preceding an invalid one must never cause a partial business update.
func decodeWriteToolArguments(tool string, raw json.RawMessage) (writeToolArguments, *toolArgumentError) {
	var args writeToolArguments
	obj := decodeWriteObject(tool, raw)
	if obj.err != nil {
		return args, obj.err
	}
	switch tool {
	case toolAddCartItem:
		args.ProductID = obj.stringField("product_id", true, "", 1, 64)
		args.SkuID = obj.stringField("sku_id", false, "", 0, 64)
		args.Quantity = obj.intField("quantity", false, 1, 2147483647)
		if args.Quantity == nil && obj.err == nil {
			one := 1
			args.Quantity = &one
		}
	case toolUpdateCartItem:
		args.CartItemID = obj.stringField("cart_item_id", true, "", 1, 64)
		args.Quantity = obj.intField("quantity", false, 1, 2147483647)
		args.Selected = obj.boolField("selected")
		if args.Quantity == nil && args.Selected == nil {
			obj.fail("invalid_value", "$", "至少提供 quantity 或 selected；selected=false 也是有效更新")
		}
	case toolDeleteCartItem:
		args.CartItemID = obj.stringField("cart_item_id", true, "", 1, 64)
	case toolPayOrder:
		args.OrderID = obj.stringField("order_id", true, "", 1, 64)
		args.Method = obj.stringField("method", false, "mock_balance", 1, 32)
		switch args.Method {
		case "mock":
			args.Method = "mock_balance" // Legacy prompt alias; never persist it.
		case "mock_balance":
		default:
			obj.fail("invalid_value", "method", "仅支持 mock_balance（兼容旧值 mock）；省略时默认 mock_balance")
		}
	case toolCancelOrder:
		args.OrderID = obj.stringField("order_id", true, "", 1, 64)
		args.Reason = obj.stringField("reason", false, "用户取消", 1, 256)
	case toolConfirmReceipt:
		args.OrderID = obj.stringField("order_id", true, "", 1, 64)
	case toolClaimCoupon:
		args.CouponID = obj.stringField("coupon_id", true, "", 1, 64)
	case toolCreateReview:
		args.OrderID = obj.stringField("order_id", true, "", 1, 64)
		args.OrderItemID = obj.stringField("order_item_id", true, "", 1, 64)
		if rating := obj.intField("rating", true, 1, 5); rating != nil {
			args.Rating = *rating
		}
		args.Content = obj.stringField("content", true, "", 1, 0)
		if len(args.Content) > 65535 {
			obj.fail("invalid_value", "content", "去除首尾空白后不能超过 65535 UTF-8 字节（TEXT 容量）")
		}
		args.Tags = obj.tagsField()
	}
	if obj.err != nil {
		return writeToolArguments{}, obj.err
	}
	return args, nil
}

func decodeWriteObject(tool string, raw json.RawMessage) *toolArgumentObject {
	allowed, supported := writeToolFields[tool]
	obj := decodeToolArgumentObject(raw, allowed, tool == toolCheckout, "")
	if !supported && obj.err == nil {
		obj.fail("invalid_value", "$", "工具没有写参数契约")
	}
	return obj
}

func (o *toolArgumentObject) tagsField() []string {
	raw, exists := o.field("tags", false)
	if !exists {
		if o.err != nil {
			return nil
		}
		return []string{}
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		o.fail("invalid_type", "tags", "必须是字符串数组")
		return nil
	}
	if len(items) > 20 {
		o.fail("invalid_value", "tags", "最多允许 20 个标签")
		return nil
	}
	tags := make([]string, 0, len(items))
	for i, item := range items {
		name := fmt.Sprintf("tags[%d]", i)
		if bytes.Equal(item, []byte("null")) {
			o.fail("null_not_allowed", name, "标签不能为 null")
			return nil
		}
		var tag string
		if err := json.Unmarshal(item, &tag); err != nil {
			o.fail("invalid_type", name, "标签必须是字符串")
			return nil
		}
		tag = strings.TrimSpace(tag)
		if length := utf8.RuneCountInString(tag); length == 0 || length > 64 {
			o.fail("invalid_value", name, "标签去除首尾空白后必须为 1..64 字符")
			return nil
		}
		tags = append(tags, tag)
	}
	return tags
}
