package agent

import (
	"context"
	"fmt"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

// Only an Agent wiring double. Transaction/concurrency guarantees are tested
// against MySQL in store/tool_operations_mysql_test.go, never inferred here.
func (s *writeToolSpy) PrepareToolOperation(_ context.Context, account, run, id string, request domain.ToolWriteRequest) (domain.ToolOperation, error) {
	canonical, slot, err := request.Canonical()
	if err != nil {
		return domain.ToolOperation{}, err
	}
	if s.operations == nil {
		s.operations = map[string]domain.ToolOperation{}
		s.operationResults = map[string]domain.ToolOperationResult{}
	}
	key := account + "/" + run + "/" + request.Tool + "/" + slot
	if id != "" {
		for k, op := range s.operations {
			if op.AccountID == account && op.OperationID == id {
				key = k
				break
			}
		}
	}
	if op, ok := s.operations[key]; ok {
		if op.RequestJSON != canonical || op.Request.Tool != request.Tool {
			return domain.ToolOperation{}, &domain.ToolOperationError{OperationID: op.OperationID, Code: "operation_conflict", Reason: "request mismatch"}
		}
		return op, nil
	}
	op := domain.ToolOperation{AccountID: account, RunID: run, OperationID: fmt.Sprintf("op_mock_%d", len(s.operations)+1), Request: request, RequestJSON: canonical}
	s.operations[key] = op
	return op, nil
}
func (s *writeToolSpy) ExecuteToolOperation(ctx context.Context, op domain.ToolOperation) (domain.ToolOperationResult, error) {
	if result, ok := s.operationResults[op.OperationID]; ok {
		result.Replayed = true
		return result, nil
	}
	snapshot := domain.ToolOperationSnapshot{Version: 1, Tool: op.Request.Tool}
	switch op.Request.Tool {
	case toolAddCartItem:
		cart, _ := s.AddCartItem(ctx, op.AccountID, op.Request.ProductID, op.Request.SkuID, op.Request.Quantity)
		snapshot.Cart = &cart
	case toolCheckout:
		s.GetCart(ctx, op.AccountID)
		snapshot.Orders, _ = s.CreateOrderFromCart(ctx, op.AccountID)
	case toolPayOrder:
		order, payment, _ := s.PayOrder(ctx, op.AccountID, op.Request.OrderID, op.Request.Method)
		snapshot.Orders = []domain.Order{order}
		snapshot.Payment = &payment
	case toolUpdateCartItem:
		cart, _ := s.UpdateCartItem(ctx, op.AccountID, op.Request.CartItemID, op.Request.UpdateQuantity, op.Request.Selected)
		snapshot.Cart = &cart
	case toolDeleteCartItem:
		cart, _ := s.DeleteCartItem(ctx, op.AccountID, op.Request.CartItemID)
		snapshot.Cart = &cart
	case toolCancelOrder:
		order, _ := s.CancelOrder(ctx, op.AccountID, op.Request.OrderID, op.Request.Reason)
		snapshot.Orders = []domain.Order{order}
	case toolConfirmReceipt:
		order, _ := s.ConfirmReceipt(ctx, op.AccountID, op.Request.OrderID)
		snapshot.Orders = []domain.Order{order}
	case toolClaimCoupon:
		coupon, _ := s.ClaimCoupon(ctx, op.AccountID, op.Request.CouponID)
		snapshot.UserCoupon = &coupon
	case toolCreateReview:
		review, _ := s.CreateProductReview(ctx, op.AccountID, op.Request.OrderID, op.Request.OrderItemID, domain.ProductReviewInput{Rating: op.Request.Rating, Content: op.Request.Content, Tags: op.Request.Tags})
		snapshot.Review = &review
	}
	result := domain.ToolOperationResult{Snapshot: snapshot}
	s.operationResults[op.OperationID] = result
	return result, nil
}
