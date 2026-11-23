package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/LYP-leo/xzxg-shop/backend/internal/ragtest"
	"github.com/LYP-leo/xzxg-shop/backend/src/configcenter"
	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
	"github.com/LYP-leo/xzxg-shop/backend/src/store"
)

func TestMerchantProductDocumentAPIMySQL(t *testing.T) {
	db := ragtest.Open(t)
	st := store.NewMySQLStore(db)
	s := &Server{store: st, configs: configcenter.NewMemoryCenter(nil)}
	call := func(role domain.AccountRole, merchant, method, body, id string, handler http.HandlerFunc) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "/api/v1/test", strings.NewReader(body))
		r.SetPathValue("documentID", id)
		r = r.WithContext(context.WithValue(r.Context(), accountKey, domain.Account{Role: role, MerchantID: merchant}))
		w := httptest.NewRecorder()
		handler(w, r)
		return w
	}
	w := call(domain.AccountRoleMerchant, "m_001", "POST", `{"name":"隔离API商品","price":"2.00"}`, "", s.handleCreateMerchantProduct)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	var p domain.ProductDetail
	json.Unmarshal(w.Body.Bytes(), &p)
	w = call(domain.AccountRoleMerchant, "m_001", "POST", `{"title":"隔离API资料","content":"完整正文：整鞋保修两年，鞋带仅保修三个月。","product_id":"`+p.ProductID+`"}`, "", s.handleCreateMerchantDocument)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	var d domain.KnowledgeDocument
	json.Unmarshal(w.Body.Bytes(), &d)
	w = call(domain.AccountRoleMerchant, "m_001", "GET", "", d.DocumentID, s.handleMerchantDocument)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "整鞋保修两年") || !strings.Contains(w.Body.String(), "chunks") {
		t.Fatal(w.Code, w.Body.String())
	}
	w = call(domain.AccountRoleMerchant, "not_owner", "GET", "", d.DocumentID, s.handleMerchantDocument)
	if w.Code != 404 {
		t.Fatal("detail ownership", w.Code)
	}
	w = call(domain.AccountRoleAdmin, "", "GET", "", d.DocumentID, s.handleAdminDocument)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "整鞋保修两年") {
		t.Fatal("admin detail", w.Code, w.Body.String())
	}
	w = call(domain.AccountRoleUser, "", "GET", "", d.DocumentID, s.handleMerchantDocument)
	if w.Code == 200 {
		t.Fatal("user could read merchant doc")
	}
	w = call(domain.AccountRoleMerchant, "m_001", "PATCH", `{"product_id":"","expected_product_id":"wrong"}`, d.DocumentID, s.handleBindDocument)
	if w.Code != 409 {
		t.Fatal("stale unbind", w.Code, w.Body.String())
	}
	w = call(domain.AccountRoleMerchant, "m_001", "PATCH", `{"product_id":"","expected_product_id":"`+p.ProductID+`"}`, d.DocumentID, s.handleBindDocument)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	w = call(domain.AccountRoleMerchant, "m_001", "GET", "", "", s.handleMerchantProducts)
	if w.Code != 200 || !strings.Contains(w.Body.String(), p.ProductID) {
		t.Fatal(w.Code, w.Body.String())
	}
	w = call(domain.AccountRoleAdmin, "", "POST", `{"query":"整鞋保修","product_id":"`+p.ProductID+`"}`, "", s.handleEvalRAGRecall)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "no_associated_documents") {
		t.Fatal("scope API forwarding", w.Code, w.Body.String())
	}
}
