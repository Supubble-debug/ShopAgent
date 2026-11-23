package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/LYP-leo/xzxg-shop/backend/migrations"
	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
	mysql "github.com/go-sql-driver/mysql"
)

func (s *MySQLStore) MigrateToolOperations(ctx context.Context) error {
	for _, stmt := range splitSQLStatements(migrations.ToolOperations + "\n" + migrations.ToolActionPlans) {
		if strings.TrimSpace(stmt) == "" {
			continue
		}
		if _, err := s.db.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	return nil
}

func operationError(id, code, reason string) error {
	return &domain.ToolOperationError{OperationID: id, Code: code, Reason: reason}
}
func operationHash(request string) string {
	sum := sha256.Sum256([]byte(request))
	return hex.EncodeToString(sum[:])
}

// Prepare commits identity independently before any business mutation. Duplicate
// semantic slots compete via the unique constraint, never a check-then-write.
func (s *MySQLStore) PrepareToolOperation(ctx context.Context, accountID, runID, operationID string, request domain.ToolWriteRequest) (domain.ToolOperation, error) {
	return s.prepareActionOperation(ctx, accountID, runID, operationID, "", request)
}

func (s *MySQLStore) PrepareActionOperation(ctx context.Context, accountID, runID, actionRef string, request domain.ToolWriteRequest) (domain.ToolOperation, error) {
	if actionRef == "" {
		return domain.ToolOperation{}, operationError("", "operation_identity_invalid", "action_ref 不能为空")
	}
	return s.prepareActionOperation(ctx, accountID, runID, "", actionRef, request)
}

func (s *MySQLStore) prepareActionOperation(ctx context.Context, accountID, runID, operationID, actionRef string, request domain.ToolWriteRequest) (domain.ToolOperation, error) {
	var empty domain.ToolOperation
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if accountID == "" || runID == "" || strings.TrimSpace(accountID) != accountID || strings.TrimSpace(runID) != runID || utf8.RuneCountInString(accountID) > 64 || utf8.RuneCountInString(runID) > 64 {
		return empty, operationError(operationID, "operation_identity_invalid", "必须提供当前账号和持久化 Run 身份")
	}
	canonical, slot, err := request.Canonical()
	if err != nil {
		return empty, operationError(operationID, "invalid_operation_request", "操作请求未完成参数校验和规范化")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return empty, err
	}
	defer tx.Rollback()
	if err = lockOperationRun(ctx, tx, accountID, runID); err != nil {
		return empty, err
	}
	byID := operationID != ""
	if actionRef != "" {
		err = tx.QueryRowContext(ctx, `SELECT operation_id FROM agent_tool_actions WHERE account_id=? AND run_id=? AND action_ref=?`, accountID, runID, actionRef).Scan(&operationID)
		if err != nil {
			return empty, operationError("", "action_reference_invalid", "仅可引用本账号、本 Run 已持久化的 action_ref；先恢复计划，不得自造 ID")
		}
		byID = true
	}
	if !byID && request.Tool == "update_cart_item" {
		plan, planErr := readActionPlan(ctx, tx, accountID, runID)
		if planErr != nil && !errors.Is(planErr, sql.ErrNoRows) {
			return empty, planErr
		}
		if errors.Is(planErr, sql.ErrNoRows) && request.Tool == "update_cart_item" {
			// Preserve old bindings before considering any newly authorized plan.
			var existing string
			oldErr := tx.QueryRowContext(ctx, `SELECT operation_id FROM agent_tool_operations WHERE account_id=? AND run_id=? AND tool=? AND intent_slot=?`, accountID, runID, request.Tool, slot).Scan(&existing)
			if oldErr != nil && !errors.Is(oldErr, sql.ErrNoRows) {
				return empty, oldErr
			}
			if errors.Is(oldErr, sql.ErrNoRows) {
				var text string
				textErr := tx.QueryRowContext(ctx, `SELECT m.content FROM agent_runs r JOIN user_messages m ON m.message_id=r.message_id AND m.account_id=r.account_id WHERE r.run_id=? AND r.account_id=?`, runID, accountID).Scan(&text)
				if textErr != nil && !errors.Is(textErr, sql.ErrNoRows) {
					return empty, textErr
				}
				mode := "sequential"
				if request.UpdateQuantity != nil && request.Selected != nil {
					mode = "merged"
				}
				compiled, compileErr := compileCartActions(text, request.CartItemID, mode)
				if compileErr != nil && (cartActionSentence.MatchString(strings.TrimSpace(text)) || ambiguousCartInstruction(text)) {
					return empty, compileErr
				}
				if compileErr == nil {
					// Invalid or ungrounded edits do not bind either plan or operation.
					matches := 0
					for _, req := range compiled.requests {
						raw, _, _ := req.Canonical()
						if raw == canonical {
							matches++
						}
					}
					if matches == 0 {
						return empty, operationError("", "action_clarification_required", "参数不属于用户原文明确授权的步骤；请纠正或澄清，不分配新动作")
					}
					plan, planErr = s.createCartPlanTx(ctx, tx, accountID, runID, request.CartItemID, mode)
					if planErr != nil {
						return empty, planErr
					}
				}
			}
		}
		if planErr == nil && request.Tool == "update_cart_item" && plan.TargetID == request.CartItemID {
			matches := 0
			for _, action := range plan.Actions {
				if action.Tool == request.Tool && action.RequestJSON == canonical {
					operationID = action.OperationID
					matches++
				}
			}
			if matches == 0 {
				return empty, operationError("", "operation_conflict", "该目标的动作计划已绑定其他请求；禁止用改参或新 step 追加动作")
			}
			if matches > 1 {
				return empty, operationError("", "action_reference_required", "计划中多个动作请求相同；必须明确引用服务端 action_ref，不能按调用次数选择")
			}
			byID = true
		}
	}
	if !byID {
		operationID, err = actionID("op_")
		if err != nil {
			return empty, err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO agent_tool_operations(account_id,operation_id,run_id,tool,intent_slot,request_hash,request_json) VALUES(?,?,?,?,?,?,?)`, accountID, operationID, runID, request.Tool, slot, operationHash(canonical), canonical)
		if err != nil && !isDuplicateKeyError(err) {
			return empty, operationError(operationID, "operation_identity_uncertain", "身份保存未确认；使用相同 Run 和目标恢复")
		}
	}
	op := domain.ToolOperation{AccountID: accountID, Request: request}
	var tool string
	var retired sql.NullTime
	query := `SELECT operation_id,run_id,tool,request_hash,request_json,retired_at FROM agent_tool_operations WHERE account_id=? AND run_id=? AND tool=? AND intent_slot=?`
	values := []any{accountID, runID, request.Tool, slot}
	if byID {
		query = `SELECT operation_id,run_id,tool,request_hash,request_json,retired_at FROM agent_tool_operations WHERE account_id=? AND operation_id=?`
		values = []any{accountID, operationID}
	}
	err = tx.QueryRowContext(ctx, query, values...).Scan(&op.OperationID, &op.RunID, &tool, &op.RequestHash, &op.RequestJSON, &retired)
	if errors.Is(err, sql.ErrNoRows) {
		return empty, operationError(operationID, "operation_not_found", "操作 ID 不存在；只可恢复服务端已持久化的身份")
	}
	if err != nil {
		return empty, err
	}
	if op.RunID != runID {
		return empty, operationError(op.OperationID, "operation_identity_invalid", "操作不属于当前 Run")
	}
	if tool != request.Tool || op.RequestHash != operationHash(canonical) || op.RequestJSON != canonical {
		return empty, operationError(op.OperationID, "operation_conflict", "同一逻辑动作已绑定其他工具或请求；恢复原请求，若需新动作请先分配明确计划或澄清")
	}
	if retired.Valid {
		return empty, operationError(op.OperationID, "operation_expired", "操作已退役，禁止重新执行")
	}
	if err = hydrateAction(ctx, tx, &op); err != nil {
		return empty, err
	}
	if err = tx.Commit(); err != nil {
		return empty, operationError(op.OperationID, "operation_identity_uncertain", "身份保存未确认；沿用相同 Run/目标/action_ref 恢复")
	}
	return op, nil
}

// Execute always INSERTs the unique execution claim before entering business code.
// InnoDB waits for a competing transaction, then either acquires a rolled-back
// claim or reports a duplicate whose committed snapshot can be replayed.
func (s *MySQLStore) ExecuteToolOperation(ctx context.Context, op domain.ToolOperation) (result domain.ToolOperationResult, err error) {
	canonical, _, checkErr := op.Request.Canonical()
	if checkErr != nil || op.OperationID == "" || op.AccountID == "" || canonical != op.RequestJSON || operationHash(canonical) != op.RequestHash {
		return result, operationError(op.OperationID, "operation_identity_invalid", "操作身份或规范化请求不完整")
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return result, operationError(op.OperationID, "operation_retryable", "事务暂时无法开始；沿用原操作重试")
	}
	defer tx.Rollback()
	// Recheck the durable binding even for callers that invoke Store directly.
	var tool, hash, request, owner, runID string
	var retired sql.NullTime
	err = tx.QueryRowContext(ctx, `SELECT o.tool,o.request_hash,o.request_json,o.retired_at,r.account_id,o.run_id FROM agent_tool_operations o JOIN agent_runs r ON r.run_id=o.run_id WHERE o.account_id=? AND o.operation_id=?`, op.AccountID, op.OperationID).Scan(&tool, &hash, &request, &retired, &owner, &runID)
	if errors.Is(err, sql.ErrNoRows) || owner != op.AccountID {
		return result, operationError(op.OperationID, "operation_identity_invalid", "持久化操作不存在或账号归属不一致")
	}
	if err != nil {
		return result, operationError(op.OperationID, "operation_retryable", "操作身份暂时无法读取；沿用原 ID 重试")
	}
	if op.RunID != runID || tool != op.Request.Tool || hash != op.RequestHash || request != canonical {
		return result, operationError(op.OperationID, "operation_conflict", "操作 ID 绑定的工具或规范化请求不一致")
	}
	if retired.Valid {
		return result, operationError(op.OperationID, "operation_expired", "操作已退役，禁止重新执行")
	}
	if err = hydrateAction(ctx, tx, &op); err != nil {
		return result, err
	}
	started := time.Now()
	_, err = tx.ExecContext(ctx, `INSERT INTO agent_tool_operation_results(account_id,operation_id,result_version) VALUES(?,?,0)`, op.AccountID, op.OperationID)
	result.ClaimDurationMS = time.Since(started).Milliseconds()
	if isDuplicateKeyError(err) {
		var version int
		var raw []byte
		// A locking read sees the committed winner even under REPEATABLE READ.
		// Duplicate INSERT already holds a shared record lock. Keep this read shared:
		// upgrading many duplicate waiters to exclusive locks would deadlock them.
		err = tx.QueryRowContext(ctx, `SELECT result_version,result_json FROM agent_tool_operation_results WHERE account_id=? AND operation_id=? FOR SHARE`, op.AccountID, op.OperationID).Scan(&version, &raw)
		if err != nil {
			if ctx.Err() != nil {
				return result, operationError(op.OperationID, "operation_waiting", "等待历史结果超时；沿用原 ID 重试")
			}
			return result, operationError(op.OperationID, "operation_retryable", "历史结果暂时无法读取；沿用原 ID 重试")
		}
		if version != 1 || json.Unmarshal(raw, &result.Snapshot) != nil || !validOperationSnapshot(result.Snapshot, op.Request.Tool) {
			return result, operationError(op.OperationID, "operation_result_unavailable", "历史成功结果版本不支持或快照损坏；禁止重新执行业务，请人工检查")
		}
		result.Replayed = true
		// Release shared execution locks before confirming dependency metadata.
		if err = tx.Commit(); err != nil {
			return result, operationError(op.OperationID, "operation_commit_unknown", "结果恢复事务尚未确认；沿用原动作重试")
		}
		if err = s.confirmAction(ctx, op); err != nil {
			return result, err
		}
		return result, nil
	}
	if err != nil {
		var me *mysql.MySQLError
		if ctx.Err() != nil || (errors.As(err, &me) && me.Number == 1205) {
			return result, operationError(op.OperationID, "operation_waiting", "并发执行仍在等待或等待超时；沿用原 ID 重试以确认结果")
		}
		return result, operationError(op.OperationID, "operation_retryable", "执行权竞争失败，事务已回滚；沿用原 ID 重试")
	}
	if err = checkActionDependency(ctx, tx, op); err != nil {
		return result, err
	}
	result.Snapshot = domain.ToolOperationSnapshot{Version: 1, Tool: op.Request.Tool}
	switch op.Request.Tool {
	case "add_cart_item":
		cart, ok := s.addCartItemTx(ctx, tx, op.AccountID, op.Request.ProductID, op.Request.SkuID, op.Request.Quantity)
		if !ok {
			return result, operationError(op.OperationID, "operation_business_failed", "加购失败，商品或 SKU 可能不存在/不可售；原操作可安全重试")
		}
		result.Snapshot.Cart = &cart
		result.Snapshot.Savings = cartSavingsAdvice(ctx, tx, op.AccountID, cart)
	case "checkout":
		orders, ok := s.createOrderFromCartTx(ctx, tx, op.AccountID)
		if !ok {
			return result, operationError(op.OperationID, "operation_business_failed", "结算失败，可能没有选中商品或库存不足；事务已回滚")
		}
		result.Snapshot.Orders = orders
	case "pay_order":
		order, payment, ok := s.payOrderTx(ctx, tx, op.AccountID, op.Request.OrderID, op.Request.Method)
		if !ok {
			return result, operationError(op.OperationID, "operation_business_failed", "订单不可支付，可能不属于当前账号、已支付、取消或超时；事务已回滚")
		}
		result.Snapshot.Orders = []domain.Order{order}
		result.Snapshot.Payment = &payment
	case "update_cart_item":
		cart, ok := s.updateCartItemTx(ctx, tx, op.AccountID, op.Request.CartItemID, op.Request.UpdateQuantity, op.Request.Selected)
		if !ok {
			return result, operationError(op.OperationID, "operation_business_failed", "购物车项不存在、不属于当前账号或更新失败；事务已回滚")
		}
		result.Snapshot.Cart = &cart
	case "delete_cart_item":
		cart, ok := s.deleteCartItemTx(ctx, tx, op.AccountID, op.Request.CartItemID)
		if !ok {
			return result, operationError(op.OperationID, "operation_business_failed", "购物车项不存在、不属于当前账号或删除失败；事务已回滚")
		}
		result.Snapshot.Cart = &cart
	case "cancel_order":
		order, ok := s.cancelOrderTx(ctx, tx, op.AccountID, op.Request.OrderID, op.Request.Reason)
		if !ok {
			return result, operationError(op.OperationID, "operation_business_failed", "取消失败；仅可取消当前账号未超时的待支付订单，支付更新失败时整体回滚")
		}
		result.Snapshot.Orders = []domain.Order{order}
	case "confirm_receipt":
		order, ok := s.confirmReceiptTx(ctx, tx, op.AccountID, op.Request.OrderID)
		if !ok {
			return result, operationError(op.OperationID, "operation_business_failed", "确认收货失败；仅可确认当前账号的已发货订单，事务已回滚")
		}
		result.Snapshot.Orders = []domain.Order{order}
	case "claim_coupon":
		coupon, ok := s.claimCouponTx(ctx, tx, op.AccountID, op.Request.CouponID)
		if !ok {
			return result, operationError(op.OperationID, "operation_business_failed", "领券失败；可能已达限领次数、已过期或库存不足，事务已回滚")
		}
		result.Snapshot.UserCoupon = &coupon
	case "create_product_review":
		review, ok := s.createProductReviewTx(ctx, tx, op.AccountID, op.Request.OrderID, op.Request.OrderItemID, domain.ProductReviewInput{Rating: op.Request.Rating, Content: op.Request.Content, Tags: op.Request.Tags})
		if !ok {
			return result, operationError(op.OperationID, "operation_business_failed", "评价失败；须为当前账号已完成订单项且不可重复评价，事务已回滚")
		}
		result.Snapshot.Review = &review
	}
	if !validOperationSnapshot(result.Snapshot, op.Request.Tool) {
		return result, operationError(op.OperationID, "operation_result_unavailable", "业务结果缺少完整快照所需字段；事务已回滚，禁止提交部分结果")
	}
	if s.toolOperationHook != nil {
		if err = s.toolOperationHook("after_business"); err != nil {
			return result, operationError(op.OperationID, "operation_retryable", "保存结果前发生故障，事务已回滚；沿用原 ID 重试")
		}
	}
	raw, err := json.Marshal(result.Snapshot)
	if err != nil {
		return result, operationError(op.OperationID, "operation_retryable", "结果无法编码，事务已回滚")
	}
	_, err = tx.ExecContext(ctx, `UPDATE agent_tool_operation_results SET result_version=1,result_json=?,completed_at=NOW(6) WHERE account_id=? AND operation_id=?`, string(raw), op.AccountID, op.OperationID)
	if err != nil {
		return result, operationError(op.OperationID, "operation_retryable", "结果保存失败，事务已回滚；沿用原 ID 重试")
	}
	if err = tx.Commit(); err != nil {
		return domain.ToolOperationResult{}, operationError(op.OperationID, "operation_commit_unknown", "提交结果尚未确认；禁止新建操作，请沿用原 ID 重试并恢复已保存结果")
	}
	if s.toolOperationHook != nil {
		if err = s.toolOperationHook("after_commit"); err != nil {
			return domain.ToolOperationResult{}, operationError(op.OperationID, "operation_commit_unknown", "业务已提交但响应丢失；沿用原 ID 重试恢复结果")
		}
	}
	if err = s.confirmAction(ctx, op); err != nil {
		return result, err
	}
	return result, nil
}

func validOperationSnapshot(snapshot domain.ToolOperationSnapshot, tool string) bool {
	if snapshot.Version != 1 || snapshot.Tool != tool {
		return false
	}
	switch tool {
	case "add_cart_item":
		return snapshot.Cart != nil
	case "update_cart_item", "delete_cart_item":
		return snapshot.Cart != nil && snapshot.Cart.Items != nil && snapshot.Cart.Summary.TotalAmount != "" && snapshot.Cart.Summary.DiscountAmount != "" && snapshot.Cart.Summary.PayAmount != ""
	case "checkout":
		return len(snapshot.Orders) > 0
	case "pay_order":
		return len(snapshot.Orders) == 1 && snapshot.Payment != nil
	case "cancel_order", "confirm_receipt":
		status := "canceled"
		if tool == "confirm_receipt" {
			status = "completed"
		}
		return len(snapshot.Orders) == 1 && snapshot.Orders[0].OrderID != "" && snapshot.Orders[0].AccountID != "" && snapshot.Orders[0].Status == status && snapshot.Orders[0].Items != nil
	case "claim_coupon":
		return snapshot.UserCoupon != nil && snapshot.UserCoupon.UserCouponID != "" && snapshot.UserCoupon.CouponID != "" && snapshot.UserCoupon.Coupon.CouponID == snapshot.UserCoupon.CouponID && snapshot.UserCoupon.Status == "unused" && snapshot.UserCoupon.Coupon.ClaimedCount > 0
	case "create_product_review":
		return snapshot.Review != nil && snapshot.Review.ReviewID != "" && snapshot.Review.OrderItemID != "" && snapshot.Review.OrderID != "" && snapshot.Review.Rating >= 1 && snapshot.Review.Rating <= 5 && strings.TrimSpace(snapshot.Review.Content) != "" && snapshot.Review.Status == "visible"
	}
	return false
}
