package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/LYP-leo/xzxg-shop/backend/src/store"
)

func writeRelationError(w http.ResponseWriter, err error) {
	var code store.RelationError
	if !errors.As(err, &code) {
		writeError(w, 500, "product_document_save_failed", "操作失败或结果未确认，请刷新核对后再操作")
		return
	}
	status := http.StatusConflict
	message := "资料已关联其他商品或关联已变化，请刷新后先解除原关联"
	switch string(code) {
	case "merchant_not_found", "product_not_found", "document_not_found":
		status = 404
		message = "商品或资料不存在"
	case "product_not_owned", "document_not_owned":
		status = 403
		message = "商品和资料必须属于当前商家"
	case "product_deleted":
		message = "不能关联已删除商品"
	case "expected_product_required":
		status = 400
		message = "解除关联需提供当前关联商品 ID"
	case "use_explicit_binding":
		status = 400
		message = "编辑商品时请通过资料关联操作单独绑定或解除"
	}
	writeError(w, status, string(code), message)
}
func (s *Server) handleMerchantProducts(w http.ResponseWriter, r *http.Request) {
	a, ok := s.requireMerchant(w, r)
	if !ok {
		return
	}
	products, err := s.store.ListMerchantProducts(r.Context(), a.MerchantID, r.URL.Query().Get("keyword"))
	if err != nil {
		writeError(w, 500, "products_read_failed", "读取商品失败")
		return
	}
	writeJSON(w, 200, map[string]any{"items": products, "total": len(products)})
}
func (s *Server) handleMerchantDocument(w http.ResponseWriter, r *http.Request) {
	a, ok := s.requireMerchant(w, r)
	if !ok {
		return
	}
	d, err := s.store.MerchantDocument(r.Context(), a.MerchantID, r.PathValue("documentID"))
	if err != nil {
		writeRelationError(w, err)
		return
	}
	writeJSON(w, 200, d)
}
func (s *Server) handleAdminDocument(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	d, err := s.store.MerchantDocument(r.Context(), "", r.PathValue("documentID"))
	if err != nil {
		writeRelationError(w, err)
		return
	}
	writeJSON(w, 200, d)
}
func (s *Server) handleBindDocument(w http.ResponseWriter, r *http.Request) {
	a, ok := s.requireMerchant(w, r)
	if !ok {
		return
	}
	var input struct {
		ProductID string  `json:"product_id"`
		Expected  *string `json:"expected_product_id"`
	}
	if json.NewDecoder(r.Body).Decode(&input) != nil {
		writeError(w, 400, "bad_request", "请求 JSON 不合法")
		return
	}
	d, err := s.store.BindDocument(r.Context(), a.MerchantID, r.PathValue("documentID"), strings.TrimSpace(input.ProductID), input.Expected)
	if err != nil {
		writeRelationError(w, err)
		return
	}
	writeJSON(w, 200, d)
}
func (s *Server) handleProductDocuments(w http.ResponseWriter, r *http.Request) {
	a, ok := s.requireMerchant(w, r)
	if !ok {
		return
	}
	product, found := s.store.GetProduct(r.Context(), r.PathValue("productID"))
	if !found || product.MerchantID != a.MerchantID {
		writeError(w, 404, "product_not_found", "商品不存在或不属于当前商家")
		return
	}
	docs, err := s.store.MerchantDocuments(r.Context(), a.MerchantID, product.ProductID)
	if err != nil {
		writeError(w, 500, "documents_read_failed", "读取资料失败")
		return
	}
	writeJSON(w, 200, map[string]any{"items": docs, "product_id": product.ProductID})
}
