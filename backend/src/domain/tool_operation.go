package domain

import (
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"
)

// ToolWriteRequest contains already validated, normalized business arguments.
// Operation IDs are server metadata and never members of this request.
type ToolWriteRequest struct {
	Tool           string
	ProductID      string
	SkuID          string
	Quantity       int
	OrderID        string
	Method         string
	CartItemID     string
	UpdateQuantity *int
	Selected       *bool
	Reason         string
	CouponID       string
	OrderItemID    string
	Rating         int
	Content        string
	Tags           []string
}

// Canonical returns the immutable request and a semantic target slot within a Run.
// The slot deliberately excludes quantity/method; changing them conflicts rather
// than manufacturing a new operation. The fingerprint is not the identity.
func (r ToolWriteRequest) Canonical() (request, slot string, err error) {
	// Keep the three phase-2 encodings byte-for-byte stable. Never marshal this
	// growing request struct to create a fingerprint.
	if r.Tool == "add_cart_item" || r.Tool == "checkout" || r.Tool == "pay_order" {
		if r.CartItemID != "" || r.UpdateQuantity != nil || r.Selected != nil || r.Reason != "" || r.CouponID != "" || r.OrderItemID != "" || r.Rating != 0 || r.Content != "" || len(r.Tags) != 0 {
			return "", "", errors.New("unexpected normalized request fields")
		}
	}
	id := func(s string) bool { return strings.TrimSpace(s) == s && s != "" && utf8.RuneCountInString(s) <= 64 }
	var value, target any
	switch r.Tool {
	case "add_cart_item":
		if !id(r.ProductID) || strings.TrimSpace(r.SkuID) != r.SkuID || utf8.RuneCountInString(r.SkuID) > 64 || r.Quantity < 1 || int64(r.Quantity) > 2147483647 || r.OrderID != "" || r.Method != "" {
			return "", "", errors.New("invalid normalized cart request")
		}
		value = struct {
			ProductID string `json:"product_id"`
			SkuID     string `json:"sku_id"`
			Quantity  int    `json:"quantity"`
		}{r.ProductID, r.SkuID, r.Quantity}
		target = []string{r.ProductID, r.SkuID}
	case "checkout":
		if r.ProductID != "" || r.SkuID != "" || r.Quantity != 0 || r.OrderID != "" || r.Method != "" {
			return "", "", errors.New("invalid normalized checkout request")
		}
		value = struct{}{}
		target = "selected_cart"
	case "pay_order":
		if !id(r.OrderID) || r.Method != "mock_balance" || r.ProductID != "" || r.SkuID != "" || r.Quantity != 0 {
			return "", "", errors.New("invalid normalized payment request")
		}
		value = struct {
			OrderID string `json:"order_id"`
			Method  string `json:"method"`
		}{r.OrderID, r.Method}
		target = []string{r.OrderID}
	default:
		return r.canonicalExtended()
	}
	b, err := json.Marshal(value)
	if err != nil {
		return "", "", err
	}
	key, err := json.Marshal(target)
	return string(b), string(key), err
}

func (r ToolWriteRequest) canonicalExtended() (string, string, error) {
	invalid := func() (string, string, error) { return "", "", errors.New("invalid normalized write request") }
	id := func(s string) bool {
		return s != "" && strings.TrimSpace(s) == s && utf8.ValidString(s) && utf8.RuneCountInString(s) <= 64
	}
	if r.ProductID != "" || r.SkuID != "" || r.Quantity != 0 || r.Method != "" {
		return invalid()
	}
	var value, target any
	noReview := r.OrderItemID == "" && r.Rating == 0 && r.Content == "" && len(r.Tags) == 0
	noCart := r.CartItemID == "" && r.UpdateQuantity == nil && r.Selected == nil
	switch r.Tool {
	case "update_cart_item", "delete_cart_item":
		if !id(r.CartItemID) || r.OrderID != "" || r.Reason != "" || r.CouponID != "" || !noReview {
			return invalid()
		}
		target = []string{r.CartItemID}
		if r.Tool == "update_cart_item" {
			if (r.UpdateQuantity == nil && r.Selected == nil) || (r.UpdateQuantity != nil && (*r.UpdateQuantity < 1 || int64(*r.UpdateQuantity) > 2147483647)) {
				return invalid()
			}
			value = struct {
				CartItemID string `json:"cart_item_id"`
				Quantity   *int   `json:"quantity,omitempty"`
				Selected   *bool  `json:"selected,omitempty"`
			}{r.CartItemID, r.UpdateQuantity, r.Selected}
		} else {
			if r.UpdateQuantity != nil || r.Selected != nil {
				return invalid()
			}
			value = struct {
				CartItemID string `json:"cart_item_id"`
			}{r.CartItemID}
		}
	case "cancel_order", "confirm_receipt":
		if !id(r.OrderID) || !noCart || r.CouponID != "" || !noReview {
			return invalid()
		}
		target = []string{r.OrderID}
		if r.Tool == "cancel_order" {
			if strings.TrimSpace(r.Reason) != r.Reason || r.Reason == "" || utf8.RuneCountInString(r.Reason) > 256 {
				return invalid()
			}
			value = struct {
				OrderID string `json:"order_id"`
				Reason  string `json:"reason"`
			}{r.OrderID, r.Reason}
		} else {
			if r.Reason != "" {
				return invalid()
			}
			value = struct {
				OrderID string `json:"order_id"`
			}{r.OrderID}
		}
	case "claim_coupon":
		if !id(r.CouponID) || !noCart || r.OrderID != "" || r.Reason != "" || !noReview {
			return invalid()
		}
		target = []string{r.CouponID}
		value = struct {
			CouponID string `json:"coupon_id"`
		}{r.CouponID}
	case "create_product_review":
		if !id(r.OrderID) || !id(r.OrderItemID) || !noCart || r.CouponID != "" || r.Reason != "" || r.Rating < 1 || r.Rating > 5 || r.Content == "" || strings.TrimSpace(r.Content) != r.Content || len(r.Content) > 65535 || len(r.Tags) > 20 {
			return invalid()
		}
		for _, tag := range r.Tags {
			if tag == "" || strings.TrimSpace(tag) != tag || utf8.RuneCountInString(tag) > 64 {
				return invalid()
			}
		}
		tags := r.Tags
		if tags == nil {
			tags = []string{}
		}
		target = []string{r.OrderID, r.OrderItemID}
		value = struct {
			OrderID     string   `json:"order_id"`
			OrderItemID string   `json:"order_item_id"`
			Rating      int      `json:"rating"`
			Content     string   `json:"content"`
			Tags        []string `json:"tags"`
		}{r.OrderID, r.OrderItemID, r.Rating, r.Content, tags}
	default:
		return invalid()
	}
	b, err := json.Marshal(value)
	if err != nil {
		return "", "", err
	}
	key, err := json.Marshal(target)
	return string(b), string(key), err
}

type ToolOperation struct {
	AccountID, RunID, OperationID string
	ActionRef, DependsOn          string
	Request                       ToolWriteRequest
	RequestJSON, RequestHash      string
}

type ToolOperationSnapshot struct {
	Savings    *CartSavings   `json:"savings,omitempty"`
	Version    int            `json:"version"`
	Tool       string         `json:"tool"`
	Cart       *Cart          `json:"cart,omitempty"`
	Orders     []Order        `json:"orders,omitempty"`
	Payment    *Payment       `json:"payment,omitempty"`
	UserCoupon *UserCoupon    `json:"user_coupon,omitempty"`
	Review     *ProductReview `json:"review,omitempty"`
}

type ToolOperationResult struct {
	Snapshot        ToolOperationSnapshot
	Replayed        bool
	ClaimDurationMS int64
}

type ToolOperationError struct {
	Code        string
	Reason      string
	OperationID string
}

func (e *ToolOperationError) Error() string { return e.Code + ": " + e.Reason }
