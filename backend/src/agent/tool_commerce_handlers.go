package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
	"github.com/LYP-leo/xzxg-shop/backend/src/rag"
)

func (r *Runtime) toolSearchKnowledge(ctx context.Context, raw json.RawMessage) toolObservation {
	return r.toolSearchKnowledgeWithBudget(ctx, raw, nil)
}

func (r *Runtime) toolSearchKnowledgeWithBudget(ctx context.Context, raw json.RawMessage, budget *rag.EvidenceBudget) toolObservation {
	args, argumentErr := decodeReadToolArguments(toolSearchKnowledge, raw)
	if argumentErr != nil {
		return argumentFailure(toolSearchKnowledge, argumentErr)
	}
	plan := r.retrievalPlan(ctx, args.Query)
	plan.DocumentTitle = strings.TrimSpace(args.DocumentTitle)
	plan.DocumentID = strings.TrimSpace(args.DocumentID)
	plan.ProductID = strings.TrimSpace(args.ProductID)
	plan.Rerank.TopK = args.Limit
	retrieval, err := r.store.SearchKnowledgeByPlan(ctx, plan)
	attempts := []map[string]any{knowledgeRetrievalAttempt("requested_query", plan, retrieval)}
	// A lexical miss is not proof that a known source lacks the requested fact.
	// Read a bounded set of that same validated source's chunks once; never widen
	// a title/product scope, change ranking limits, or recover a technical error.
	if err == nil && scopedKnowledgeReadNeeded(plan, retrieval) {
		scoped := plan
		scoped.Query = ""
		retrieval, err = r.store.SearchKnowledgeByPlan(ctx, scoped)
		attempts = append(attempts, knowledgeRetrievalAttempt("bounded_scope_read", scoped, retrieval))
	}
	if err != nil {
		retrieval.ExecutionStatus = "error"
		retrieval.EvidenceStatus = "unknown"
	}
	citations, report := rag.SelectEvidence(retrieval.Items, plan.EvidenceMaxChars, budget)
	items := make([]map[string]any, 0, len(citations))
	ids := []string{}
	for _, item := range citations {
		ids = append(ids, item.ChunkID)
		items = append(items, map[string]any{
			"chunk_id": item.ChunkID, "title": item.Title, "snippet": item.Snippet, "source": item.Source,
			"content": item.Content, "content_origin": item.ContentOrigin, "document_id": item.DocumentID,
			"chunk_index": item.ChunkIndex, "truncated": item.Truncated, "original_chars": item.OriginalChars,
			"evidence_path": item.EvidencePath, "applicability": item.Applicability, "evidence_kind": item.EvidenceKind, "authority": item.Authority,
		})
	}
	message := fmt.Sprintf("检索到 %d 个资料片段；证据充分性尚未判断", len(items))
	if len(attempts) > 1 {
		message += "；原关键词无匹配，已在相同来源范围内补读有限片段，不代表已读全文或已找到所问事实"
	}
	if len(items) == 0 {
		message = "本次未取得新的可用资料证据；不等于资料不存在或全文未记载，不能据此断言未收录"
	}
	if retrieval.ExecutionStatus == "degraded" {
		message = "资料检索部分降级，请仅依据可用证据，缺失信息暂无法确认"
	}
	if err != nil || retrieval.ExecutionStatus == "error" {
		message = "资料检索暂时异常，暂无法确认相关信息"
	}
	if retrieval.DocumentScope != nil && retrieval.DocumentScope.Status != "resolved" {
		message = "指定文档未取得可读证据；依据 document_scope 区分未找到、同名歧义（需澄清）、范围冲突或无片段，不得换其他来源作答"
	}
	return toolObservation{Tool: toolSearchKnowledge, OK: err == nil && retrieval.ExecutionStatus != "error", Message: message,
		ChunkIDs: ids, Result: map[string]any{"items": items, "execution_status": retrieval.ExecutionStatus,
			"retrieval_attempts": attempts, "coverage": retrieval.Coverage,
			"fact_sufficiency": "unverified", "claim_boundary": "相关性/绑定/营销/评价均不证明官方参数或同条件跑分；仅陈述本次能确认的部分，缺项说明未取得足够证据，不称全文未记载或知识库完全没有",
			"document_evidence_partial": retrieval.DocumentScope != nil && (report.Limited || len(citations) < retrieval.DocumentScope.ReadableChunks), "document_scope": retrieval.DocumentScope, "product_id": plan.ProductID, "evidence_status": retrieval.EvidenceStatus, "channels": retrieval.Channels, "evidence_budget": report,
			"limits": map[string]int{"top_k": plan.Rerank.TopK, "keyword_top_n": plan.Recall.Keyword.TopN, "vector_top_n": plan.Recall.Vector.TopN}}}
}

func (r *Runtime) toolGetCart(ctx context.Context, accountID string, raw json.RawMessage) toolObservation {
	if _, err := decodeReadToolArguments(toolGetCart, raw); err != nil {
		return argumentFailure(toolGetCart, err)
	}
	cart := r.store.GetCart(ctx, accountID)
	return toolObservation{
		Tool:    toolGetCart,
		OK:      true,
		Message: fmt.Sprintf("购物车当前有 %d 件商品，选中 %d 件", len(cart.Items), cart.Summary.SelectedCount),
		Result:  map[string]any{"cart": compactCart(cart)},
		Cart:    &cart,
	}
}

func (r *Runtime) toolAddCartItem(ctx context.Context, accountID string, raw json.RawMessage, allowedProductIDs map[string]bool) toolObservation {
	args, err := decodeWriteToolArguments(toolAddCartItem, raw)
	if err != nil {
		return argumentFailure(toolAddCartItem, err)
	}
	if !allowedProductIDs[args.ProductID] {
		return toolObservation{Tool: toolAddCartItem, Message: "该商品 ID 缺少可信加购来源。请先核对当前用户原文、近期真实展示的商品卡或本轮相关搜索结果；仍不明确时请用户确认。"}
	}
	return r.executeCoreWrite(ctx, accountID, toolAddCartItem, args)
}

func (r *Runtime) toolUpdateCartItem(ctx context.Context, accountID string, raw json.RawMessage) toolObservation {
	args, err := decodeWriteToolArguments(toolUpdateCartItem, raw)
	if err != nil {
		return argumentFailure(toolUpdateCartItem, err)
	}
	return r.executeCoreWrite(ctx, accountID, toolUpdateCartItem, args)
}

func (r *Runtime) toolDeleteCartItem(ctx context.Context, accountID string, raw json.RawMessage) toolObservation {
	args, err := decodeWriteToolArguments(toolDeleteCartItem, raw)
	if err != nil {
		return argumentFailure(toolDeleteCartItem, err)
	}
	return r.executeCoreWrite(ctx, accountID, toolDeleteCartItem, args)
}

func (r *Runtime) toolCheckout(ctx context.Context, accountID string, raw json.RawMessage) toolObservation {
	args, err := decodeWriteToolArguments(toolCheckout, raw)
	if err != nil {
		return argumentFailure(toolCheckout, err)
	}
	return r.executeCoreWrite(ctx, accountID, toolCheckout, args)
}

func (r *Runtime) toolListOrders(ctx context.Context, accountID string, raw json.RawMessage) toolObservation {
	args, err := decodeReadToolArguments(toolListOrders, raw)
	if err != nil {
		return argumentFailure(toolListOrders, err)
	}
	status := args.Status
	limit := args.Limit
	orders := filterOrdersByStatus(r.store.ListUserOrders(ctx, accountID), status)
	if len(orders) > limit {
		orders = orders[:limit]
	}
	return toolObservation{
		Tool:    toolListOrders,
		OK:      true,
		Message: fmt.Sprintf("查询到 %d 个订单", len(orders)),
		Result:  map[string]any{"items": compactOrders(orders), "status": status},
		Orders:  orders,
	}
}

func (r *Runtime) toolGetOrder(ctx context.Context, accountID string, raw json.RawMessage) toolObservation {
	args, err := decodeReadToolArguments(toolGetOrder, raw)
	if err != nil {
		return argumentFailure(toolGetOrder, err)
	}
	order, ok := r.store.GetOrder(ctx, accountID, args.OrderID)
	if !ok {
		return toolObservation{Tool: toolGetOrder, Message: "订单不存在或不属于当前用户"}
	}
	return toolObservation{
		Tool:    toolGetOrder,
		OK:      true,
		Message: "已查询到订单",
		Result:  map[string]any{"order": compactOrder(order)},
		Orders:  []domain.Order{order},
	}
}

func (r *Runtime) toolPayOrder(ctx context.Context, accountID string, raw json.RawMessage) toolObservation {
	args, err := decodeWriteToolArguments(toolPayOrder, raw)
	if err != nil {
		return argumentFailure(toolPayOrder, err)
	}
	return r.executeCoreWrite(ctx, accountID, toolPayOrder, args)
}

func (r *Runtime) toolCancelOrder(ctx context.Context, accountID string, raw json.RawMessage) toolObservation {
	args, err := decodeWriteToolArguments(toolCancelOrder, raw)
	if err != nil {
		return argumentFailure(toolCancelOrder, err)
	}
	return r.executeCoreWrite(ctx, accountID, toolCancelOrder, args)
}

func (r *Runtime) toolConfirmReceipt(ctx context.Context, accountID string, raw json.RawMessage) toolObservation {
	args, err := decodeWriteToolArguments(toolConfirmReceipt, raw)
	if err != nil {
		return argumentFailure(toolConfirmReceipt, err)
	}
	return r.executeCoreWrite(ctx, accountID, toolConfirmReceipt, args)
}

func (r *Runtime) toolPreviewDiscount(ctx context.Context, accountID string, raw json.RawMessage) toolObservation {
	if _, err := decodeReadToolArguments(toolPreviewDiscount, raw); err != nil {
		return argumentFailure(toolPreviewDiscount, err)
	}
	preview := r.store.PreviewCartDiscount(ctx, accountID)
	if preview.Status == "unavailable" {
		return toolObservation{Tool: toolPreviewDiscount, Message: "优惠暂时无法查询，请稍后重试", Result: map[string]any{"execution_status": "error"}}
	}
	return toolObservation{
		Tool:    toolPreviewDiscount,
		OK:      true,
		Message: fmt.Sprintf("当前可优惠 %s，应付 %s", preview.DiscountAmount, preview.PayAmount),
		Result:  map[string]any{"discount": preview},
	}
}

func (r *Runtime) toolListCoupons(ctx context.Context, accountID string, raw json.RawMessage) toolObservation {
	args, err := decodeReadToolArguments(toolListCoupons, raw)
	if err != nil {
		return argumentFailure(toolListCoupons, err)
	}
	limit := args.Limit
	coupons := r.store.ListCoupons(ctx, accountID)
	if len(coupons) > limit {
		coupons = coupons[:limit]
	}
	return toolObservation{
		Tool:    toolListCoupons,
		OK:      true,
		Message: fmt.Sprintf("查询到 %d 张可领取优惠券", len(coupons)),
		Result:  map[string]any{"items": compactCoupons(coupons)},
	}
}

func (r *Runtime) toolListUserCoupons(ctx context.Context, accountID string, raw json.RawMessage) toolObservation {
	args, err := decodeReadToolArguments(toolListUserCoupons, raw)
	if err != nil {
		return argumentFailure(toolListUserCoupons, err)
	}
	status := args.Status
	limit := args.Limit
	coupons := filterUserCouponsByStatus(r.store.ListUserCoupons(ctx, accountID), status)
	if len(coupons) > limit {
		coupons = coupons[:limit]
	}
	return toolObservation{
		Tool:    toolListUserCoupons,
		OK:      true,
		Message: fmt.Sprintf("查询到 %d 张我的优惠券", len(coupons)),
		Result:  map[string]any{"items": compactUserCoupons(coupons), "status": status},
	}
}

func (r *Runtime) toolClaimCoupon(ctx context.Context, accountID string, raw json.RawMessage) toolObservation {
	args, err := decodeWriteToolArguments(toolClaimCoupon, raw)
	if err != nil {
		return argumentFailure(toolClaimCoupon, err)
	}
	return r.executeCoreWrite(ctx, accountID, toolClaimCoupon, args)
}

func (r *Runtime) toolListPromotions(ctx context.Context, raw json.RawMessage) toolObservation {
	args, err := decodeReadToolArguments(toolListPromotions, raw)
	if err != nil {
		return argumentFailure(toolListPromotions, err)
	}
	limit := args.Limit
	promotions := r.store.ListPromotions(ctx, strings.TrimSpace(args.MerchantID))
	if len(promotions) > limit {
		promotions = promotions[:limit]
	}
	return toolObservation{
		Tool:    toolListPromotions,
		OK:      true,
		Message: fmt.Sprintf("查询到 %d 个促销活动", len(promotions)),
		Result:  map[string]any{"items": compactPromotions(promotions)},
	}
}

func (r *Runtime) toolListProductReviews(ctx context.Context, raw json.RawMessage) toolObservation {
	args, err := decodeReadToolArguments(toolListReviews, raw)
	if err != nil {
		return argumentFailure(toolListReviews, err)
	}
	limit := args.Limit
	reviews := r.store.ListProductReviews(ctx, args.ProductID)
	if len(reviews) > limit {
		reviews = reviews[:limit]
	}
	return toolObservation{
		Tool:    toolListReviews,
		OK:      true,
		Message: fmt.Sprintf("查询到 %d 条可见评价", len(reviews)),
		Result:  map[string]any{"items": compactReviews(reviews), "summary": reviewSummary(reviews)},
	}
}

func (r *Runtime) toolCreateProductReview(ctx context.Context, accountID string, raw json.RawMessage) toolObservation {
	args, err := decodeWriteToolArguments(toolCreateReview, raw)
	if err != nil {
		return argumentFailure(toolCreateReview, err)
	}
	return r.executeCoreWrite(ctx, accountID, toolCreateReview, args)
}

func reviewSummary(reviews []domain.ProductReview) map[string]any {
	if len(reviews) == 0 {
		return map[string]any{"count": 0, "average_rating": 0}
	}
	total := 0
	tagCounts := map[string]int{}
	for _, review := range reviews {
		total += review.Rating
		for _, tag := range review.Tags {
			tag = strings.TrimSpace(tag)
			if tag != "" {
				tagCounts[tag]++
			}
		}
	}
	tags := make([]string, 0, len(tagCounts))
	for tag := range tagCounts {
		tags = append(tags, tag)
	}
	sort.Slice(tags, func(i, j int) bool {
		if tagCounts[tags[i]] == tagCounts[tags[j]] {
			return tags[i] < tags[j]
		}
		return tagCounts[tags[i]] > tagCounts[tags[j]]
	})
	if len(tags) > 5 {
		tags = tags[:5]
	}
	return map[string]any{
		"count":          len(reviews),
		"average_rating": float64(total) / float64(len(reviews)),
		"top_tags":       tags,
	}
}

func filterOrdersByStatus(orders []domain.Order, status string) []domain.Order {
	if status == "" {
		return orders
	}
	out := make([]domain.Order, 0, len(orders))
	for _, order := range orders {
		if order.Status == status {
			out = append(out, order)
		}
	}
	return out
}

func filterUserCouponsByStatus(coupons []domain.UserCoupon, status string) []domain.UserCoupon {
	if status == "" {
		return coupons
	}
	out := make([]domain.UserCoupon, 0, len(coupons))
	for _, coupon := range coupons {
		if coupon.Status == status {
			out = append(out, coupon)
		}
	}
	return out
}
