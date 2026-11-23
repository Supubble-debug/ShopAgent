package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/LYP-leo/xzxg-shop/backend/internal/ragtest"
	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
	"github.com/LYP-leo/xzxg-shop/backend/src/store"
)

// The terminal /add command and product cards both POST /cart/items. Exercise
// their actual unchanged HTTP handler and persisted product/SKU/count contract.
func TestCartAddExplicitEntryCompatibilityMySQL(t *testing.T) {
	db := ragtest.Open(t)
	st := store.NewMySQLStore(db)
	server := &Server{store: st}
	for _, tc := range []struct {
		label, raw string
		want       int
	}{
		{"terminal_default", `{"product_id":"p_mouse_001","quantity":1}`, 1},
		{"terminal_quantity", `{"product_id":"p_mouse_001","quantity":2}`, 3},
		{"card_selected_sku", `{"product_id":"p_mouse_001","sku_id":"sku_mouse_001","quantity":1}`, 4},
	} {
		t.Run(tc.label, func(t *testing.T) {
			// Read the fixture SKU instead of assuming an implementation-specific ID.
			var sku string
			if e := db.QueryRow(`SELECT sku_id FROM product_skus WHERE product_id='p_mouse_001' ORDER BY sku_id LIMIT 1`).Scan(&sku); e != nil {
				t.Fatal(e)
			}
			raw := strings.ReplaceAll(tc.raw, "sku_mouse_001", sku)
			req := httptest.NewRequest(http.MethodPost, "/cart/items", strings.NewReader(raw))
			req = req.WithContext(context.WithValue(req.Context(), accountKey, domain.Account{AccountID: "acct_user_001", Role: domain.AccountRoleUser}))
			w := httptest.NewRecorder()
			server.handleAddCartItem(w, req)
			var result domain.Cart
			if e := json.Unmarshal(w.Body.Bytes(), &result); e != nil || w.Code != 200 || len(result.Items) != 1 || result.Items[0].ProductID != "p_mouse_001" || result.Items[0].SkuID != sku || result.Items[0].Quantity != tc.want {
				t.Fatal(w.Code, w.Body.String(), e)
			}
			var n int
			if e := db.QueryRow(`SELECT quantity FROM cart_items WHERE account_id='acct_user_001' AND product_id='p_mouse_001' AND sku_id=?`, sku).Scan(&n); e != nil || n != tc.want {
				t.Fatal(n, e)
			}
		})
	}
}
