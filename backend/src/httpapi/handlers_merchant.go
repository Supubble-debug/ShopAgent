package httpapi

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
	"github.com/LYP-leo/xzxg-shop/backend/src/ingest"
)

func (s *Server) handleCreateMerchantProduct(w http.ResponseWriter, r *http.Request) {
	account, ok := s.requireMerchant(w, r)
	if !ok {
		return
	}
	var request domain.ProductUpsertInput
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "请求 JSON 不合法")
		return
	}
	if strings.TrimSpace(request.Name) == "" {
		writeError(w, http.StatusBadRequest, "empty_name", "商品名称不能为空")
		return
	}
	request.MerchantID = account.MerchantID
	if err := request.ValidateDetails(); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_product_details", err.Error())
		return
	}
	product, err := s.store.CreateProduct(r.Context(), request)
	if err != nil {
		s.logger.Error("create merchant product failed", "error", err, "merchant_id", account.MerchantID)
		writeRelationError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, product)
}

func (s *Server) handleUpdateMerchantProduct(w http.ResponseWriter, r *http.Request) {
	account, ok := s.requireMerchant(w, r)
	if !ok {
		return
	}
	productID := strings.TrimPrefix(r.URL.Path, "/api/v1/merchant/products/")
	if productID == "" {
		writeError(w, http.StatusNotFound, "not_found", "接口不存在")
		return
	}
	var request domain.ProductUpsertInput
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "请求 JSON 不合法")
		return
	}
	if strings.TrimSpace(request.Name) == "" {
		writeError(w, http.StatusBadRequest, "empty_name", "商品名称不能为空")
		return
	}
	request.MerchantID = account.MerchantID
	if err := request.ValidateDetails(); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_product_details", err.Error())
		return
	}
	product, err := s.store.UpdateMerchantProduct(r.Context(), productID, request)
	if err != nil {
		writeRelationError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, product)
}

func (s *Server) handleDeleteMerchantProduct(w http.ResponseWriter, r *http.Request) {
	account, ok := s.requireMerchant(w, r)
	if !ok {
		return
	}
	productID := strings.TrimPrefix(r.URL.Path, "/api/v1/merchant/products/")
	if productID == "" {
		writeError(w, http.StatusNotFound, "not_found", "接口不存在")
		return
	}
	if _, ok := s.store.UpdateProductStatus(r.Context(), account.MerchantID, productID, "deleted"); !ok {
		writeError(w, http.StatusNotFound, "product_not_found", "商品不存在或不属于当前商家")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"product_id": productID, "status": "deleted"})
}

func (s *Server) handleListMerchantDocuments(w http.ResponseWriter, r *http.Request) {
	account, ok := s.requireMerchant(w, r)
	if !ok {
		return
	}
	page, pageSize := readPagination(r)
	all, err := s.store.MerchantDocuments(r.Context(), account.MerchantID, r.URL.Query().Get("product_id"))
	if err != nil {
		writeError(w, 500, "documents_read_failed", "读取资料失败")
		return
	}
	if r.URL.Query().Get("unbound") == "true" {
		filtered := all[:0]
		for _, d := range all {
			if d.ProductID == "" {
				filtered = append(filtered, d)
			}
		}
		all = filtered
	}
	total := len(all)
	start := (page - 1) * pageSize
	if start > total {
		start = total
	}
	end := start + pageSize
	if end > total {
		end = total
	}
	items := all[start:end]
	writeJSON(w, http.StatusOK, pagedPayload(items, page, pageSize, total))
}

func (s *Server) handleCreateMerchantDocument(w http.ResponseWriter, r *http.Request) {
	account, ok := s.requireMerchant(w, r)
	if !ok {
		return
	}
	var request domain.KnowledgeDocumentInput
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "请求 JSON 不合法")
		return
	}
	if strings.TrimSpace(request.Title) == "" || strings.TrimSpace(request.Content) == "" {
		writeError(w, http.StatusBadRequest, "empty_document", "资料标题和内容不能为空")
		return
	}
	if request.DocType == "" {
		request.DocType = "product_detail"
	}
	request.MerchantID = account.MerchantID
	document, err := s.store.CreateMerchantDocument(r.Context(), request)
	if err != nil {
		s.logger.Error("create merchant document failed", "error", err, "merchant_id", account.MerchantID)
		writeRelationError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, document)
}

func (s *Server) handleCreateMerchantUnstructuredIngestion(w http.ResponseWriter, r *http.Request) {
	account, ok := s.requireMerchant(w, r)
	if !ok {
		return
	}
	var request domain.UnstructuredIngestRequest
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "请求 JSON 不合法")
		return
	}
	request.MerchantID = account.MerchantID
	s.createUnstructuredIngestion(w, r, request)
}

func (s *Server) handleCreateAdminUnstructuredIngestion(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	var request domain.UnstructuredIngestRequest
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "请求 JSON 不合法")
		return
	}
	if strings.TrimSpace(request.MerchantID) == "" {
		writeError(w, http.StatusBadRequest, "empty_merchant_id", "管理员入库必须指定 merchant_id")
		return
	}
	s.createUnstructuredIngestion(w, r, request)
}

func (s *Server) createUnstructuredIngestion(w http.ResponseWriter, r *http.Request, request domain.UnstructuredIngestRequest) {
	parsed, err := ingest.Parse(r.Context(), request)
	if err != nil {
		writeError(w, http.StatusBadRequest, "parse_ingestion_failed", err.Error())
		return
	}
	hash := sha256.Sum256([]byte(parsed.Content))
	startedAt := time.Now()
	contentHash := hex.EncodeToString(hash[:])
	document, err := s.store.CreateMerchantDocument(r.Context(), domain.KnowledgeDocumentInput{
		MerchantID:   strings.TrimSpace(request.MerchantID),
		Title:        parsed.Title,
		DocType:      parsed.DocType,
		Content:      parsed.Content,
		SourceURL:    parsed.SourceURL,
		ContentHash:  contentHash,
		Metadata:     parsed.Metadata,
		ForceReindex: request.ForceReindex,
	})
	if err != nil {
		s.logger.Error("create unstructured ingestion failed", "error", err, "merchant_id", request.MerchantID)
		writeError(w, http.StatusInternalServerError, "create_ingestion_failed", "非结构化资料入库失败")
		return
	}
	writeJSON(w, http.StatusCreated, domain.UnstructuredIngestResult{
		Document:  document,
		Duplicate: document.ContentHash == contentHash && document.CreatedAt.Before(startedAt),
		TextRunes: parsed.TextRunes,
	})
}

func (s *Server) handleListMerchantOrders(w http.ResponseWriter, r *http.Request) {
	account, ok := s.requireMerchant(w, r)
	if !ok {
		return
	}
	page, pageSize := readPagination(r)
	items, total := s.store.ListMerchantOrdersPage(r.Context(), account.MerchantID, page, pageSize)
	writeJSON(w, http.StatusOK, pagedPayload(items, page, pageSize, total))
}

func (s *Server) handleUpdateMerchantOrder(w http.ResponseWriter, r *http.Request) {
	account, ok := s.requireMerchant(w, r)
	if !ok {
		return
	}
	orderID := strings.TrimPrefix(r.URL.Path, "/api/v1/merchant/orders/")
	var request struct {
		Status string `json:"status"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "请求 JSON 不合法")
		return
	}
	if !allowedOrderStatus(request.Status) {
		writeError(w, http.StatusBadRequest, "bad_status", "订单状态不合法")
		return
	}
	order, ok := s.store.UpdateOrderStatus(r.Context(), account.MerchantID, orderID, request.Status)
	if !ok {
		writeError(w, http.StatusNotFound, "order_not_found", "订单不存在或不属于当前商家")
		return
	}
	writeJSON(w, http.StatusOK, order)
}

func (s *Server) handleListMerchantPromotions(w http.ResponseWriter, r *http.Request) {
	account, ok := s.requireMerchant(w, r)
	if !ok {
		return
	}
	page, pageSize := readPagination(r)
	items, total := s.store.ListPromotionsPage(r.Context(), account.MerchantID, page, pageSize)
	writeJSON(w, http.StatusOK, pagedPayload(items, page, pageSize, total))
}

func (s *Server) handleCreateMerchantPromotion(w http.ResponseWriter, r *http.Request) {
	account, ok := s.requireMerchant(w, r)
	if !ok {
		return
	}
	var request domain.PromotionRuleInput
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "请求 JSON 不合法")
		return
	}
	request.Scope = "merchant"
	request.MerchantID = account.MerchantID
	promotion, err := s.store.CreatePromotion(r.Context(), request)
	if err != nil {
		writeError(w, http.StatusBadRequest, "create_promotion_failed", "创建促销失败")
		return
	}
	writeJSON(w, http.StatusOK, promotion)
}

func (s *Server) handleUpdateMerchantPromotion(w http.ResponseWriter, r *http.Request) {
	account, ok := s.requireMerchant(w, r)
	if !ok {
		return
	}
	promotionID := strings.TrimPrefix(r.URL.Path, "/api/v1/merchant/promotions/")
	var request struct {
		Status string `json:"status"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "请求 JSON 不合法")
		return
	}
	if !allowedEnabledStatus(request.Status) {
		writeError(w, http.StatusBadRequest, "bad_status", "促销状态不合法")
		return
	}
	promotion, ok := s.store.UpdatePromotionStatus(r.Context(), promotionID, account.MerchantID, request.Status)
	if !ok {
		writeError(w, http.StatusNotFound, "promotion_not_found", "促销不存在或不属于当前商家")
		return
	}
	writeJSON(w, http.StatusOK, promotion)
}

func (s *Server) handleListMerchantReviews(w http.ResponseWriter, r *http.Request) {
	account, ok := s.requireMerchant(w, r)
	if !ok {
		return
	}
	page, pageSize := readPagination(r)
	items, total := s.store.ListMerchantReviewsPage(r.Context(), account.MerchantID, page, pageSize)
	writeJSON(w, http.StatusOK, pagedPayload(items, page, pageSize, total))
}

func (s *Server) handleMerchantReviewAction(w http.ResponseWriter, r *http.Request) {
	account, ok := s.requireMerchant(w, r)
	if !ok {
		return
	}
	reviewID, action, ok := splitReviewAction(r.URL.Path, "/api/v1/merchant/reviews/")
	if !ok || action != "reply" {
		writeError(w, http.StatusNotFound, "not_found", "接口不存在")
		return
	}
	var request struct {
		Reply string `json:"reply"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "请求 JSON 不合法")
		return
	}
	review, ok := s.store.ReplyReview(r.Context(), account.MerchantID, reviewID, request.Reply)
	if !ok {
		writeError(w, http.StatusNotFound, "review_not_found", "评价不存在或不属于当前商家")
		return
	}
	writeJSON(w, http.StatusOK, review)
}

func splitReviewAction(path string, prefix string) (string, string, bool) {
	rest := strings.TrimPrefix(path, prefix)
	parts := strings.Split(rest, ":")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", "", false
	}
	return parts[0], parts[1], true
}
