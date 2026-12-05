package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
	"github.com/LYP-leo/xzxg-shop/backend/src/memorytext"
	"github.com/LYP-leo/xzxg-shop/backend/src/rag"
)

const (
	toolSearchProducts    = "search_products"
	toolCheckProductStock = "check_product_stock"
	toolSearchImage       = "search_image_products"
	toolSearchKnowledge   = "search_knowledge"
	toolGetCart           = "get_cart"
	toolAddCartItem       = "add_cart_item"
	toolUpdateCartItem    = "update_cart_item"
	toolDeleteCartItem    = "delete_cart_item"
	toolCheckout          = "checkout"
	toolListOrders        = "list_orders"
	toolGetOrder          = "get_order"
	toolPayOrder          = "pay_order"
	toolCancelOrder       = "cancel_order"
	toolConfirmReceipt    = "confirm_receipt"
	toolPreviewDiscount   = "preview_discount"
	toolListCoupons       = "list_coupons"
	toolListUserCoupons   = "list_user_coupons"
	toolClaimCoupon       = "claim_coupon"
	toolListPromotions    = "list_promotions"
	toolListReviews       = "list_product_reviews"
	toolCreateReview      = "create_product_review"
)

const (
	relevanceOK      = "ok"
	relevanceWeak    = "weak"
	relevanceNoMatch = "no_match"
)

const toolPlanCartUpdates = "plan_cart_updates"

type reactAction struct {
	ActionRef string          `json:"action_ref,omitempty"`
	Type      string          `json:"type"`
	Tool      string          `json:"tool,omitempty"`
	Skill     string          `json:"skill,omitempty"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
	Text      string          `json:"text,omitempty"`
	Blocks    []reactBlock    `json:"blocks,omitempty"`
}

type reactBlock struct {
	Type       string   `json:"type"`
	ProductIDs []string `json:"product_ids,omitempty"`
	ChunkIDs   []string `json:"chunk_ids,omitempty"`
}

type toolObservation struct {
	Tool                string                 `json:"tool"`
	OK                  bool                   `json:"ok"`
	Message             string                 `json:"message,omitempty"`
	Error               *toolArgumentError     `json:"error,omitempty"`
	Operation           *toolOperationMetadata `json:"operation,omitempty"`
	Result              map[string]any         `json:"result,omitempty"`
	ProductIDs          []string               `json:"product_ids,omitempty"`
	CandidateProductIDs []string               `json:"candidate_product_ids,omitempty"`
	DroppedProductIDs   []string               `json:"dropped_product_ids,omitempty"`
	ChunkIDs            []string               `json:"chunk_ids,omitempty"`
	RelevanceStatus     string                 `json:"relevance_status,omitempty"`
	RelevanceReason     string                 `json:"relevance_reason,omitempty"`
	Blocks              []domain.AgentBlock    `json:"blocks,omitempty"`
	Cart                *domain.Cart           `json:"-"`
	Orders              []domain.Order         `json:"-"`
	recommendations     []domain.ProductCard
	excludedProducts    []excludedProduct
	priceDroppedIDs     []string
	DurationMS          int64 `json:"duration_ms"`
}

type toolExecutionContext struct {
	// Server-only retry metadata; never populated from model/business arguments.
	OperationID             string
	ActionRef               string
	TrustedDocumentTitle    string
	KnowledgeBudget         *rag.EvidenceBudget
	AllowedAddProductIDs    map[string]bool
	Attachments             []domain.Attachment
	ManagedRecommendation   bool
	LastRecommendationQuery string
}

var productIDPattern = regexp.MustCompile(`\bp_[A-Za-z0-9_]+\b`)

type productSearchArguments struct {
	Brands     []string `json:"brands,omitempty"`
	Terms      []string `json:"terms,omitempty"`
	Categories []string `json:"categories,omitempty"`
	Features   []string `json:"features,omitempty"`
}

type productSearchStructuredArguments struct {
	Constraints productSearchArguments `json:"constraints,omitempty"`
	Negative    productSearchArguments `json:"negative,omitempty"`
}

func productIDSetFromText(text string) map[string]bool {
	ids := make(map[string]bool)
	for _, id := range productIDPattern.FindAllString(text, -1) {
		ids[id] = true
	}
	return ids
}

func addProductIDsToSet(set map[string]bool, ids ...string) {
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id != "" {
			set[id] = true
		}
	}
}

func (r *Runtime) executeTool(ctx context.Context, run domain.AgentRun, call reactAction, execCtx toolExecutionContext) toolObservation {
	ctx = context.WithValue(ctx, toolOperationContextKey{}, toolOperationScope{AccountID: run.AccountID, RunID: run.RunID, OperationID: execCtx.OperationID, ActionRef: call.ActionRef})
	if execCtx.ActionRef != "" {
		scope := ctx.Value(toolOperationContextKey{}).(toolOperationScope)
		scope.ActionRef = execCtx.ActionRef
		ctx = context.WithValue(ctx, toolOperationContextKey{}, scope)
	}
	startedAt := time.Now()
	tool := strings.TrimSpace(call.Tool)
	observation := toolObservation{Tool: tool, OK: false}
	defer func() {
		observation.DurationMS = time.Since(startedAt).Milliseconds()
	}()

	if tool == "" {
		observation.Message = "工具名称为空"
		return observation
	}
	if r.store.IsRunCanceled(ctx, run.RunID) {
		observation.Message = "运行已取消"
		return observation
	}

	switch tool {
	case toolPlanCartUpdates:
		observation = r.toolPlanCartUpdates(ctx, run.AccountID, call.Arguments)
	case toolSearchProducts:
		observation = r.toolSearchProductsWithContext(ctx, run, call.Arguments, execCtx)
	case toolCheckProductStock:
		observation = r.toolCheckProductStock(ctx, call.Arguments)
	case toolSearchImage:
		observation = r.toolSearchImageProducts(ctx, run, call.Arguments, execCtx.Attachments)
	case toolSearchKnowledge:
		raw := call.Arguments
		if execCtx.TrustedDocumentTitle != "" {
			var err *toolArgumentError
			raw, err = documentScopedArguments(raw, execCtx.TrustedDocumentTitle)
			if err != nil {
				observation = argumentFailure(toolSearchKnowledge, err)
				break
			}
		}
		observation = r.toolSearchKnowledgeWithBudget(ctx, raw, execCtx.KnowledgeBudget)
	case toolGetCart:
		observation = r.toolGetCart(ctx, run.AccountID, call.Arguments)
	case toolAddCartItem:
		observation = r.toolAddCartItem(ctx, run.AccountID, call.Arguments, execCtx.AllowedAddProductIDs)
	case toolUpdateCartItem:
		observation = r.toolUpdateCartItem(ctx, run.AccountID, call.Arguments)
	case toolDeleteCartItem:
		observation = r.toolDeleteCartItem(ctx, run.AccountID, call.Arguments)
	case toolCheckout:
		observation = r.toolCheckout(ctx, run.AccountID, call.Arguments)
	case toolListOrders:
		observation = r.toolListOrders(ctx, run.AccountID, call.Arguments)
	case toolGetOrder:
		observation = r.toolGetOrder(ctx, run.AccountID, call.Arguments)
	case toolPayOrder:
		observation = r.toolPayOrder(ctx, run.AccountID, call.Arguments)
	case toolCancelOrder:
		observation = r.toolCancelOrder(ctx, run.AccountID, call.Arguments)
	case toolConfirmReceipt:
		observation = r.toolConfirmReceipt(ctx, run.AccountID, call.Arguments)
	case toolPreviewDiscount:
		observation = r.toolPreviewDiscount(ctx, run.AccountID, call.Arguments)
	case toolListCoupons:
		observation = r.toolListCoupons(ctx, run.AccountID, call.Arguments)
	case toolListUserCoupons:
		observation = r.toolListUserCoupons(ctx, run.AccountID, call.Arguments)
	case toolClaimCoupon:
		observation = r.toolClaimCoupon(ctx, run.AccountID, call.Arguments)
	case toolListPromotions:
		observation = r.toolListPromotions(ctx, call.Arguments)
	case toolListReviews:
		observation = r.toolListProductReviews(ctx, call.Arguments)
	case toolCreateReview:
		observation = r.toolCreateProductReview(ctx, run.AccountID, call.Arguments)
	default:
		observation.Message = "未知工具：" + tool
	}
	observation.Tool = tool
	observation.DurationMS = time.Since(startedAt).Milliseconds()
	return observation
}

func parseReactAction(content string) (reactAction, error) {
	var action reactAction
	if err := json.Unmarshal([]byte(extractJSONObject(content)), &action); err != nil {
		return action, err
	}
	action.Type = strings.TrimSpace(action.Type)
	action.Tool = strings.TrimSpace(action.Tool)
	action.Skill = strings.TrimSpace(action.Skill)
	switch action.Type {
	case "tool_call", "skill_call", "final":
		return action, nil
	default:
		return action, errors.New("unknown action type: " + action.Type)
	}
}

func observationForModel(observation toolObservation) string {
	payload := map[string]any{
		"tool":                  observation.Tool,
		"ok":                    observation.OK,
		"message":               observation.Message,
		"error":                 observation.Error,
		"operation":             observation.Operation,
		"result":                observation.Result,
		"duration_ms":           observation.DurationMS,
		"relevance_status":      observation.RelevanceStatus,
		"relevance_reason":      observation.RelevanceReason,
		"product_ids":           observation.ProductIDs,
		"candidate_product_ids": observation.CandidateProductIDs,
		"dropped_product_ids":   observation.DroppedProductIDs,
		"blocks":                observation.Blocks,
	}
	bytes, err := json.Marshal(payload)
	if err != nil {
		return fmt.Sprintf(`{"tool":%q,"ok":false,"message":"observation marshal failed"}`, observation.Tool)
	}
	return string(bytes)
}

func compactCart(cart domain.Cart) map[string]any {
	items := make([]map[string]any, 0, len(cart.Items))
	for i, item := range cart.Items {
		items = append(items, map[string]any{
			"index":        i + 1,
			"cart_item_id": item.CartItemID,
			"product_id":   item.ProductID,
			"sku_id":       item.SkuID,
			"name":         item.Name,
			"price":        item.Price,
			"quantity":     item.Quantity,
			"selected":     item.Selected,
			"merchant_id":  item.MerchantID,
		})
	}
	return map[string]any{
		"items":   items,
		"summary": cart.Summary,
	}
}

func compactOrders(orders []domain.Order) []map[string]any {
	items := make([]map[string]any, 0, len(orders))
	for _, order := range orders {
		items = append(items, compactOrder(order))
	}
	return items
}

func compactOrder(order domain.Order) map[string]any {
	result := map[string]any{
		"order_id":            order.OrderID,
		"order_no":            order.OrderNo,
		"merchant_id":         order.MerchantID,
		"merchant_name":       order.MerchantName,
		"status":              order.Status,
		"total_amount":        order.TotalAmount,
		"discount_amount":     order.DiscountAmount,
		"pay_amount":          order.PayAmount,
		"payment_deadline_at": order.PaymentDeadlineAt,
		"paid_at":             order.PaidAt,
		"closed_at":           order.ClosedAt,
		"completed_at":        order.CompletedAt,
		"cancel_reason":       order.CancelReason,
		"created_at":          order.CreatedAt,
		"item_count":          len(order.Items),
		"items":               compactOrderItems(order.Items),
	}
	if len(order.DiscountLines) > 0 {
		result["discount_lines"] = order.DiscountLines
	}
	return result
}

func compactOrderItems(items []domain.OrderItem) []map[string]any {
	out := make([]map[string]any, 0, len(items))
	for _, item := range items {
		out = append(out, map[string]any{
			"order_item_id": item.OrderItemID,
			"product_id":    item.ProductID,
			"sku_id":        item.SkuID,
			"name":          item.Name,
			"price":         item.Price,
			"quantity":      item.Quantity,
			"merchant_id":   item.MerchantID,
		})
	}
	return out
}

func compactPayment(payment domain.Payment) map[string]any {
	return map[string]any{
		"payment_id":     payment.PaymentID,
		"order_id":       payment.OrderID,
		"amount":         payment.Amount,
		"status":         payment.Status,
		"method":         payment.Method,
		"transaction_no": payment.TransactionNo,
		"paid_at":        payment.PaidAt,
	}
}

func compactCoupons(coupons []domain.Coupon) []map[string]any {
	out := make([]map[string]any, 0, len(coupons))
	for _, coupon := range coupons {
		out = append(out, compactCoupon(coupon))
	}
	return out
}

func compactCoupon(coupon domain.Coupon) map[string]any {
	return map[string]any{
		"coupon_id":        coupon.CouponID,
		"name":             coupon.Name,
		"scope":            coupon.Scope,
		"merchant_id":      coupon.MerchantID,
		"type":             coupon.Type,
		"threshold_amount": coupon.ThresholdAmount,
		"discount_amount":  coupon.DiscountAmount,
		"claimed_count":    coupon.ClaimedCount,
		"total_count":      coupon.TotalCount,
		"per_user_limit":   coupon.PerUserLimit,
		"start_at":         coupon.StartAt,
		"end_at":           coupon.EndAt,
		"status":           coupon.Status,
	}
}

func compactUserCoupons(coupons []domain.UserCoupon) []map[string]any {
	out := make([]map[string]any, 0, len(coupons))
	for _, coupon := range coupons {
		out = append(out, compactUserCoupon(coupon))
	}
	return out
}

func compactUserCoupon(coupon domain.UserCoupon) map[string]any {
	return map[string]any{
		"user_coupon_id": coupon.UserCouponID,
		"coupon_id":      coupon.CouponID,
		"status":         coupon.Status,
		"order_id":       coupon.OrderID,
		"claimed_at":     coupon.ClaimedAt,
		"used_at":        coupon.UsedAt,
		"coupon":         compactCoupon(coupon.Coupon),
	}
}

func compactPromotions(promotions []domain.PromotionRule) []map[string]any {
	out := make([]map[string]any, 0, len(promotions))
	for _, promotion := range promotions {
		out = append(out, map[string]any{
			"promotion_id":     promotion.PromotionID,
			"name":             promotion.Name,
			"scope":            promotion.Scope,
			"merchant_id":      promotion.MerchantID,
			"product_id":       promotion.ProductID,
			"category_id":      promotion.CategoryID,
			"type":             promotion.Type,
			"threshold_amount": promotion.ThresholdAmount,
			"discount_amount":  promotion.DiscountAmount,
			"discount_rate":    promotion.DiscountRate,
			"stackable":        promotion.Stackable,
			"start_at":         promotion.StartAt,
			"end_at":           promotion.EndAt,
			"status":           promotion.Status,
		})
	}
	return out
}

func compactReviews(reviews []domain.ProductReview) []map[string]any {
	out := make([]map[string]any, 0, len(reviews))
	for _, review := range reviews {
		out = append(out, compactReview(review))
	}
	return out
}

func compactReview(review domain.ProductReview) map[string]any {
	return map[string]any{
		"review_id":           review.ReviewID,
		"order_id":            review.OrderID,
		"order_item_id":       review.OrderItemID,
		"product_id":          review.ProductID,
		"sku_id":              review.SkuID,
		"username":            review.Username,
		"rating":              review.Rating,
		"content":             truncateRunes(review.Content, 260),
		"tags":                review.Tags,
		"status":              review.Status,
		"merchant_reply":      truncateRunes(review.MerchantReply, 220),
		"merchant_replied_at": review.MerchantRepliedAt,
		"created_at":          review.CreatedAt,
	}
}

func truncateRunes(text string, limit int) string {
	return memorytext.Truncate(text, limit)
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func productCardIDs(products []domain.ProductCard) []string {
	ids := make([]string, 0, len(products))
	for _, product := range products {
		if strings.TrimSpace(product.ProductID) != "" {
			ids = append(ids, product.ProductID)
		}
	}
	return ids
}

func limitProductCards(products []domain.ProductCard, limit int) []domain.ProductCard {
	if limit <= 0 || limit >= len(products) {
		return products
	}
	return products[:limit]
}

func boolFromMap(values map[string]string, key string, fallback bool) bool {
	if value, ok := values[key]; ok {
		return parseBool(value, fallback)
	}
	return fallback
}

func intFromMap(values map[string]string, key string, fallback int) int {
	value := strings.TrimSpace(values[key])
	if value == "" {
		return fallback
	}
	parsed, err := strconv.Atoi(value)
	if err != nil {
		return fallback
	}
	return parsed
}

func floatFromMap(values map[string]string, key string, fallback float64) float64 {
	value := strings.TrimSpace(values[key])
	if value == "" {
		return fallback
	}
	parsed, err := strconv.ParseFloat(value, 64)
	if err != nil {
		return fallback
	}
	return parsed
}

func rawArgs(values map[string]any) json.RawMessage {
	bytes, _ := json.Marshal(values)
	return bytes
}

func parseQuantityArgument(value any, fallback int) int {
	switch typed := value.(type) {
	case float64:
		if typed > 0 {
			return int(typed)
		}
	case int:
		if typed > 0 {
			return typed
		}
	case string:
		if parsed, err := strconv.Atoi(strings.TrimSpace(typed)); err == nil && parsed > 0 {
			return parsed
		}
	}
	return fallback
}

func knowledgeEvidenceLimited(observation toolObservation) bool {
	report, ok := observation.Result["evidence_budget"].(rag.EvidenceReport)
	return ok && report.Limited
}

func toolTraceStatus(observation toolObservation) string {
	if status, ok := observation.Result["execution_status"].(string); observation.Tool == toolSearchKnowledge && ok {
		return status
	}
	return traceStatus(observation.OK)
}
