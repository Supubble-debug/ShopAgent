package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

type toolOperationContextKey struct{}
type toolOperationScope struct {
	AccountID, RunID, OperationID, ActionRef string
	ExpectedAddQuantity                      *int
}

type toolOperationMetadata struct {
	RunID           string `json:"run_id,omitempty"`
	ActionRef       string `json:"action_ref,omitempty"`
	DependsOn       string `json:"depends_on,omitempty"`
	RequestHash     string `json:"request_hash,omitempty"`
	RequestJSON     string `json:"request_json,omitempty"`
	OperationID     string `json:"operation_id,omitempty"`
	State           string `json:"state"`
	ClaimDurationMS int64  `json:"claim_duration_ms,omitempty"`
}

func (r *Runtime) executeCoreWrite(ctx context.Context, accountID, tool string, args writeToolArguments) toolObservation {
	scope, ok := ctx.Value(toolOperationContextKey{}).(toolOperationScope)
	if !ok || scope.RunID == "" || scope.AccountID != accountID || accountID == "" || (scope.OperationID != "" && scope.ActionRef != "") {
		return operationFailure(tool, "", &domain.ToolOperationError{Code: "operation_identity_invalid", Reason: "写工具必须通过带当前账号和持久化 Run 身份的执行入口调用"})
	}
	request := domain.ToolWriteRequest{Tool: tool}
	switch tool {
	case toolAddCartItem:
		request.ProductID = args.ProductID
		request.SkuID = args.SkuID
		request.Quantity = *args.Quantity
	case toolPayOrder:
		request.OrderID = args.OrderID
		request.Method = args.Method
	case toolUpdateCartItem:
		request.CartItemID = args.CartItemID
		request.UpdateQuantity = args.Quantity
		request.Selected = args.Selected
	case toolDeleteCartItem:
		request.CartItemID = args.CartItemID
	case toolCancelOrder:
		request.OrderID = args.OrderID
		request.Reason = args.Reason
	case toolConfirmReceipt:
		request.OrderID = args.OrderID
	case toolClaimCoupon:
		request.CouponID = args.CouponID
	case toolCreateReview:
		request.OrderID = args.OrderID
		request.OrderItemID = args.OrderItemID
		request.Rating = args.Rating
		request.Content = args.Content
		request.Tags = args.Tags
	}
	var op domain.ToolOperation
	var err error
	if scope.ActionRef != "" {
		op, err = r.store.PrepareActionOperation(ctx, accountID, scope.RunID, scope.ActionRef, request)
	} else {
		op, err = r.store.PrepareToolOperation(ctx, accountID, scope.RunID, scope.OperationID, request)
	}
	if err != nil {
		obs := operationFailure(tool, scope.OperationID, err)
		obs.Operation.RunID = scope.RunID
		obs.Operation.ActionRef = scope.ActionRef
		obs.Operation.RequestJSON, _, _ = request.Canonical()
		obs.Operation.RequestHash = operationRequestHash(obs.Operation.RequestJSON)
		if scope.ActionRef != "" {
			obs.Error.Field = "action_ref"
		}
		return obs
	}
	result, err := r.store.ExecuteToolOperation(ctx, op)
	if err != nil {
		obs := operationFailure(tool, op.OperationID, err)
		addActionMetadata(obs.Operation, op)
		obs.Operation.ClaimDurationMS = result.ClaimDurationMS
		return obs
	}
	state := "executed"
	if result.Replayed {
		state = "replayed"
	}
	obs := toolObservation{Tool: tool, OK: true, Operation: &toolOperationMetadata{OperationID: op.OperationID, State: state, ClaimDurationMS: result.ClaimDurationMS}}
	addActionMetadata(obs.Operation, op)
	// Reconstruct only from the stored versioned domain snapshot. Cart/Orders have
	// json:"-" on toolObservation, so serializing toolObservation alone loses UI data.
	snapshot := result.Snapshot
	switch tool {
	case toolAddCartItem, toolUpdateCartItem, toolDeleteCartItem:
		if snapshot.Version != 1 || snapshot.Tool != tool || snapshot.Cart == nil {
			return operationFailure(tool, op.OperationID, errors.New("incomplete cart snapshot"))
		}
		obs.Message = map[string]string{toolAddCartItem: "已加入购物车", toolUpdateCartItem: "购物车已更新", toolDeleteCartItem: "商品已从购物车删除"}[tool]
		obs.Cart = snapshot.Cart
		obs.Result = map[string]any{"cart": compactCart(*snapshot.Cart)}
		if tool == toolAddCartItem && snapshot.Savings != nil {
			obs.Result["savings"] = snapshot.Savings
			if message := cartSavingsMessage(snapshot.Savings); message != "" {
				obs.Message += "。" + message
			}
		}
	case toolCheckout:
		if snapshot.Version != 1 || snapshot.Tool != tool || len(snapshot.Orders) == 0 {
			return operationFailure(tool, op.OperationID, errors.New("incomplete order snapshot"))
		}
		obs.Message = fmt.Sprintf("已创建 %d 个待支付订单", len(snapshot.Orders))
		if message := checkoutSavingsMessage(snapshot.Orders); message != "" {
			obs.Message += "。" + message
		}
		obs.Orders = snapshot.Orders
		obs.Result = map[string]any{"orders": compactOrders(snapshot.Orders)}
	case toolPayOrder:
		if snapshot.Version != 1 || snapshot.Tool != tool || len(snapshot.Orders) != 1 || snapshot.Payment == nil {
			return operationFailure(tool, op.OperationID, errors.New("incomplete payment snapshot"))
		}
		obs.Message = "支付成功，订单已进入待发货"
		obs.Orders = snapshot.Orders
		obs.Result = map[string]any{"order": compactOrder(snapshot.Orders[0]), "payment": compactPayment(*snapshot.Payment)}
	case toolCancelOrder, toolConfirmReceipt:
		if snapshot.Version != 1 || snapshot.Tool != tool || len(snapshot.Orders) != 1 {
			return operationFailure(tool, op.OperationID, errors.New("incomplete order snapshot"))
		}
		obs.Message = map[string]string{toolCancelOrder: "订单已取消", toolConfirmReceipt: "已确认收货，订单已完成"}[tool]
		obs.Orders = snapshot.Orders
		obs.Result = map[string]any{"order": compactOrder(snapshot.Orders[0])}
	case toolClaimCoupon:
		if snapshot.Version != 1 || snapshot.Tool != tool || snapshot.UserCoupon == nil {
			return operationFailure(tool, op.OperationID, errors.New("incomplete coupon snapshot"))
		}
		obs.Message = "优惠券领取成功"
		obs.Result = map[string]any{"coupon": compactUserCoupon(*snapshot.UserCoupon)}
	case toolCreateReview:
		if snapshot.Version != 1 || snapshot.Tool != tool || snapshot.Review == nil {
			return operationFailure(tool, op.OperationID, errors.New("incomplete review snapshot"))
		}
		obs.Message = "评价已发布"
		obs.Result = map[string]any{"review": compactReview(*snapshot.Review)}
	}
	return obs
}

func operationFailure(tool, id string, err error) toolObservation {
	code, reason, state := "operation_unavailable", "操作结果暂时无法确认；沿用原操作重试，不要生成新业务操作", "failed"
	var oe *domain.ToolOperationError
	if errors.As(err, &oe) {
		code = oe.Code
		reason = oe.Reason
		if oe.OperationID != "" {
			id = oe.OperationID
		}
	}
	switch code {
	case "operation_conflict", "action_plan_conflict":
		state = "conflict"
	case "operation_waiting", "action_dependency_pending":
		state = "waiting"
	case "operation_commit_unknown", "operation_identity_uncertain":
		state = "uncertain"
	case "operation_expired":
		state = "expired"
	}
	obs := argumentFailure(tool, &toolArgumentError{Code: code, Field: "operation_id", Reason: reason})
	obs.Operation = &toolOperationMetadata{OperationID: id, State: state}
	return obs
}

func addActionMetadata(m *toolOperationMetadata, op domain.ToolOperation) {
	m.RunID = op.RunID
	m.ActionRef = op.ActionRef
	m.DependsOn = op.DependsOn
	m.RequestHash = op.RequestHash
	m.RequestJSON = op.RequestJSON
}

func (r *Runtime) toolPlanCartUpdates(ctx context.Context, accountID string, raw json.RawMessage) toolObservation {
	o := decodeToolArgumentObject(raw, []string{"cart_item_id", "mode"}, false, "")
	id := o.stringField("cart_item_id", true, "", 1, 64)
	mode := o.stringField("mode", false, "", 1, 16)
	if o.err == nil && mode != "" && mode != "merged" && mode != "sequential" {
		o.fail("invalid_value", "mode", "仅接受 merged 或 sequential")
	}
	if o.err != nil {
		return argumentFailure(toolPlanCartUpdates, o.err)
	}
	scope, ok := ctx.Value(toolOperationContextKey{}).(toolOperationScope)
	if !ok || accountID == "" || scope.AccountID != accountID || scope.RunID == "" || scope.ActionRef != "" || scope.OperationID != "" {
		return operationFailure(toolPlanCartUpdates, "", &domain.ToolOperationError{Code: "operation_identity_invalid", Reason: "计划分配必须使用当前账号和 Run，不能引用任意操作身份"})
	}
	plan, err := r.store.PlanCartUpdates(ctx, accountID, scope.RunID, id, mode)
	if err != nil {
		obs := operationFailure(toolPlanCartUpdates, "", err)
		obs.Operation.RunID = scope.RunID
		return obs
	}
	return toolObservation{Tool: toolPlanCartUpdates, OK: true, Message: "动作计划已持久化；优先合并更新，严格按依赖执行；相同动作重试沿用 action_ref", Operation: &toolOperationMetadata{RunID: scope.RunID, State: "planned"}, Result: map[string]any{"plan": plan}}
}

func operationRequestHash(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}
