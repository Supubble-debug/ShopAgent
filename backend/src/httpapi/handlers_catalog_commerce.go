package httpapi

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

func (s *Server) handleListCategories(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"items": s.store.ListCategories(r.Context())})
}

func (s *Server) handleListMerchants(w http.ResponseWriter, r *http.Request) {
	page, pageSize := readPagination(r)
	items, total := s.store.ListMerchantsPage(r.Context(), page, pageSize)
	writeJSON(w, http.StatusOK, pagedPayload(items, page, pageSize, total))
}

func (s *Server) handleListProducts(w http.ResponseWriter, r *http.Request) {
	keyword := r.URL.Query().Get("keyword")
	categoryID := r.URL.Query().Get("category_id")
	page, pageSize := readPagination(r)
	items, total := s.store.ListProductsPage(r.Context(), keyword, categoryID, page, pageSize)
	writeJSON(w, http.StatusOK, pagedPayload(items, page, pageSize, total))
}

func (s *Server) handleProductAction(w http.ResponseWriter, r *http.Request) {
	productID, action, ok := splitProductAction(r.URL.Path)
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "接口不存在")
		return
	}
	if action == "skus" {
		// SKU 与商品详情分开查询，前端可在详情页懒加载规格信息。
		page, pageSize := readPagination(r)
		items, total := paginateList(s.store.ListProductSKUs(r.Context(), productID), page, pageSize)
		writeJSON(w, http.StatusOK, pagedPayload(items, page, pageSize, total))
		return
	}
	if action == "reviews" {
		// 商品评价是公开信息，只返回 visible 状态的评价。
		page, pageSize := readPagination(r)
		items, total := s.store.ListProductReviewsPage(r.Context(), productID, page, pageSize)
		writeJSON(w, http.StatusOK, pagedPayload(items, page, pageSize, total))
		return
	}
	if action != "" {
		writeError(w, http.StatusNotFound, "not_found", "接口不存在")
		return
	}
	product, ok := s.store.GetProduct(r.Context(), productID)
	if !ok {
		writeError(w, http.StatusNotFound, "product_not_found", "商品不存在")
		return
	}
	writeJSON(w, http.StatusOK, product)
}

func (s *Server) handleListPromotions(w http.ResponseWriter, r *http.Request) {
	page, pageSize := readPagination(r)
	items, total := s.store.ListPromotionsPage(r.Context(), "", page, pageSize)
	writeJSON(w, http.StatusOK, pagedPayload(items, page, pageSize, total))
}

func (s *Server) handleListCoupons(w http.ResponseWriter, r *http.Request) {
	account, _ := accountFromContext(r.Context())
	page, pageSize := readPagination(r)
	items, total := s.store.ListCouponsPage(r.Context(), account.AccountID, page, pageSize)
	writeJSON(w, http.StatusOK, pagedPayload(items, page, pageSize, total))
}

func (s *Server) handleListUserCoupons(w http.ResponseWriter, r *http.Request) {
	account, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	page, pageSize := readPagination(r)
	items, total := s.store.ListUserCouponsPage(r.Context(), account.AccountID, page, pageSize)
	writeJSON(w, http.StatusOK, pagedPayload(items, page, pageSize, total))
}

func (s *Server) handleCouponAction(w http.ResponseWriter, r *http.Request) {
	account, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	couponID, action, ok := splitCouponAction(r.URL.Path)
	if !ok || action != "claim" {
		writeError(w, http.StatusNotFound, "not_found", "接口不存在")
		return
	}
	coupon, ok := s.store.ClaimCoupon(r.Context(), account.AccountID, couponID)
	if !ok {
		writeError(w, http.StatusConflict, "claim_failed", "优惠券不可领取，可能已领过、已过期或已领完")
		return
	}
	writeJSON(w, http.StatusOK, coupon)
}

func (s *Server) handleGetCart(w http.ResponseWriter, r *http.Request) {
	account, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, s.store.GetCart(r.Context(), account.AccountID))
}

func (s *Server) handleCartDiscountPreview(w http.ResponseWriter, r *http.Request) {
	account, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, s.store.PreviewCartDiscount(r.Context(), account.AccountID))
}

func (s *Server) handleAddCartItem(w http.ResponseWriter, r *http.Request) {
	account, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	var request struct {
		ProductID string `json:"product_id"`
		SkuID     string `json:"sku_id"`
		Quantity  int    `json:"quantity"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "请求 JSON 不合法")
		return
	}
	if request.ProductID == "" {
		writeError(w, http.StatusBadRequest, "empty_product_id", "商品 ID 不能为空")
		return
	}
	cart, ok := s.store.AddCartItem(r.Context(), account.AccountID, request.ProductID, request.SkuID, request.Quantity)
	if !ok {
		writeError(w, http.StatusNotFound, "product_not_found", "商品不存在")
		return
	}
	writeJSON(w, http.StatusOK, cart)
}

func (s *Server) handleCartItemAction(w http.ResponseWriter, r *http.Request) {
	account, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	cartItemID := strings.TrimPrefix(r.URL.Path, "/api/v1/cart/items/")
	if cartItemID == "" {
		writeError(w, http.StatusNotFound, "not_found", "接口不存在")
		return
	}

	if r.Method == http.MethodDelete {
		cart, ok := s.store.DeleteCartItem(r.Context(), account.AccountID, cartItemID)
		if !ok {
			writeError(w, http.StatusNotFound, "cart_item_not_found", "购物车项不存在")
			return
		}
		writeJSON(w, http.StatusOK, cart)
		return
	}

	var request struct {
		Quantity *int  `json:"quantity"`
		Selected *bool `json:"selected"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "请求 JSON 不合法")
		return
	}
	cart, ok := s.store.UpdateCartItem(r.Context(), account.AccountID, cartItemID, request.Quantity, request.Selected)
	if !ok {
		writeError(w, http.StatusNotFound, "cart_item_not_found", "购物车项不存在")
		return
	}
	writeJSON(w, http.StatusOK, cart)
}

func (s *Server) handleListUserOrders(w http.ResponseWriter, r *http.Request) {
	account, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	page, pageSize := readPagination(r)
	items, total := s.store.ListUserOrdersPage(r.Context(), account.AccountID, page, pageSize)
	writeJSON(w, http.StatusOK, pagedPayload(items, page, pageSize, total))
}

func (s *Server) handleCheckout(w http.ResponseWriter, r *http.Request) {
	account, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	orders, ok := s.store.CreateOrderFromCart(r.Context(), account.AccountID)
	if !ok {
		writeError(w, http.StatusBadRequest, "empty_cart", "请选择购物车商品后再下单")
		return
	}
	// checkout 只创建待支付订单，不直接进入待发货；支付动作由 /orders/{id}:pay 完成。
	writeJSON(w, http.StatusOK, map[string]any{"items": orders})
}

func (s *Server) handleUserOrderAction(w http.ResponseWriter, r *http.Request) {
	account, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	if r.Method == http.MethodPost {
		if orderID, orderItemID, ok := splitOrderItemReviewPath(r.URL.Path); ok {
			// 评价强绑定已完成订单项，防止用户绕过订单直接刷评价。
			var request domain.ProductReviewInput
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				writeError(w, http.StatusBadRequest, "bad_request", "请求 JSON 不合法")
				return
			}
			review, ok := s.store.CreateProductReview(r.Context(), account.AccountID, orderID, orderItemID, request)
			if !ok {
				writeError(w, http.StatusConflict, "review_failed", "评价失败，只有已完成订单项可评价且不可重复评价")
				return
			}
			writeJSON(w, http.StatusOK, review)
			return
		}
	}
	orderID, action, hasAction := splitOrderAction(r.URL.Path)
	if orderID == "" {
		writeError(w, http.StatusNotFound, "not_found", "接口不存在")
		return
	}
	if r.Method == http.MethodGet && !hasAction {
		order, ok := s.store.GetOrder(r.Context(), account.AccountID, orderID)
		if !ok {
			writeError(w, http.StatusNotFound, "order_not_found", "订单不存在")
			return
		}
		writeJSON(w, http.StatusOK, order)
		return
	}
	if r.Method != http.MethodPost || !hasAction {
		writeError(w, http.StatusNotFound, "not_found", "接口不存在")
		return
	}
	switch action {
	case "pay":
		// 虚拟支付只推进本地订单状态，不接第三方支付网关。
		var request struct {
			Method string `json:"method"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil && err.Error() != "EOF" {
			writeError(w, http.StatusBadRequest, "bad_request", "请求 JSON 不合法")
			return
		}
		order, payment, ok := s.store.PayOrder(r.Context(), account.AccountID, orderID, request.Method)
		if !ok {
			writeError(w, http.StatusConflict, "pay_failed", "订单不可支付，可能已支付、取消或超时关闭")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"order": order, "payment": payment})
	case "cancel":
		// MVP 只允许取消待支付订单；已支付订单后续走售后/退款流程。
		var request struct {
			Reason string `json:"reason"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil && err.Error() != "EOF" {
			writeError(w, http.StatusBadRequest, "bad_request", "请求 JSON 不合法")
			return
		}
		order, ok := s.store.CancelOrder(r.Context(), account.AccountID, orderID, request.Reason)
		if !ok {
			writeError(w, http.StatusConflict, "cancel_failed", "订单不可取消，只有待支付订单可以取消")
			return
		}
		writeJSON(w, http.StatusOK, order)
	case "confirm-receipt":
		// 用户确认收货后订单进入 completed，随后才允许评价。
		order, ok := s.store.ConfirmReceipt(r.Context(), account.AccountID, orderID)
		if !ok {
			writeError(w, http.StatusConflict, "confirm_failed", "订单不可确认收货，只有已发货订单可以确认")
			return
		}
		writeJSON(w, http.StatusOK, order)
	default:
		writeError(w, http.StatusNotFound, "not_found", "接口不存在")
	}
}

func splitOrderAction(path string) (string, string, bool) {
	rest := strings.TrimPrefix(path, "/api/v1/orders/")
	if rest == "" {
		return "", "", false
	}
	parts := strings.Split(rest, ":")
	if len(parts) == 1 {
		return parts[0], "", false
	}
	if len(parts) == 2 && parts[0] != "" && parts[1] != "" {
		return parts[0], parts[1], true
	}
	return "", "", false
}

func splitOrderItemReviewPath(path string) (string, string, bool) {
	rest := strings.TrimPrefix(path, "/api/v1/orders/")
	parts := strings.Split(rest, "/")
	if len(parts) != 3 || parts[0] == "" || parts[1] != "items" {
		return "", "", false
	}
	itemParts := strings.Split(parts[2], ":")
	if len(itemParts) != 2 || itemParts[0] == "" || itemParts[1] != "review" {
		return "", "", false
	}
	return parts[0], itemParts[0], true
}

func splitCouponAction(path string) (string, string, bool) {
	rest := strings.TrimPrefix(path, "/api/v1/coupons/")
	parts := strings.Split(rest, ":")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", "", false
	}
	return parts[0], parts[1], true
}

func splitProductAction(path string) (string, string, bool) {
	rest := strings.TrimPrefix(path, "/api/v1/products/")
	parts := strings.Split(rest, "/")
	if len(parts) == 1 && parts[0] != "" {
		return parts[0], "", true
	}
	if len(parts) == 2 && parts[0] != "" && parts[1] != "" {
		return parts[0], parts[1], true
	}
	return "", "", false
}
