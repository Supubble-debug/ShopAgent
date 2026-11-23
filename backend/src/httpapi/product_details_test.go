package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/LYP-leo/xzxg-shop/backend/internal/ragtest"
	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
	"github.com/LYP-leo/xzxg-shop/backend/src/store"
)

func TestMerchantProductDetailsMySQL(t *testing.T) {
	db := ragtest.Open(t)
	st := store.NewMySQLStore(db)
	s := &Server{store: st, logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	ctx := context.Background()
	call := func(merchant, method, id, body string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "/api/v1/merchant/products/"+id, strings.NewReader(body))
		r = r.WithContext(context.WithValue(r.Context(), accountKey, domain.Account{Role: domain.AccountRoleMerchant, MerchantID: merchant}))
		w := httptest.NewRecorder()
		if method == http.MethodPost {
			s.handleCreateMerchantProduct(w, r)
		} else {
			s.handleUpdateMerchantProduct(w, r)
		}
		return w
	}
	save := func(method, id, body string) domain.ProductDetail {
		t.Helper()
		w := call("m_001", method, id, body)
		if w.Code != http.StatusOK {
			t.Fatalf("save: %d %s", w.Code, w.Body.String())
		}
		var p domain.ProductDetail
		if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil {
			t.Fatal(err)
		}
		stored, ok := st.GetProduct(ctx, p.ProductID)
		if !ok || !reflect.DeepEqual(p, stored) {
			t.Fatalf("response/read mismatch: response=%+v stored=%+v", p, stored)
		}
		return p
	}
	assertDetails := func(got, want domain.ProductDetail) {
		t.Helper()
		if !reflect.DeepEqual(got.Attributes, want.Attributes) || !reflect.DeepEqual(got.SuitableFor, want.SuitableFor) || !reflect.DeepEqual(got.NotSuitableFor, want.NotSuitableFor) {
			t.Fatalf("details changed: got=%+v want=%+v", got, want)
		}
	}
	base := `"name":"参数回归商品","price":"19.90","stock_quantity":7`
	details := `"attributes":[{"key":"重量","value":"88","unit":"g"},{"key":"连接方式","value":"蓝牙"}],"suitable_for":["办公人群"],"not_suitable_for":["有线设备用户"]`
	original := domain.ProductDetail{Attributes: []domain.ProductAttribute{{Key: "重量", Value: "88", Unit: "g"}, {Key: "连接方式", Value: "蓝牙"}}, SuitableFor: []string{"办公人群"}, NotSuitableFor: []string{"有线设备用户"}}
	p := save(http.MethodPost, "", `{`+base+`,`+details+`}`)
	assertDetails(p, original)
	id := p.ProductID
	legacy := save(http.MethodPost, "", `{`+base+`}`)
	if legacy.Attributes == nil || legacy.SuitableFor == nil || legacy.NotSuitableFor == nil || len(legacy.Attributes)+len(legacy.SuitableFor)+len(legacy.NotSuitableFor) != 0 {
		t.Fatalf("legacy create must store empty arrays: %+v", legacy)
	}
	partial := save(http.MethodPost, "", `{`+base+`,"suitable_for":["办公人群"]}`)
	assertDetails(partial, domain.ProductDetail{Attributes: []domain.ProductAttribute{}, SuitableFor: []string{"办公人群"}, NotSuitableFor: []string{}})
	p = save(http.MethodPatch, id, `{"name":"仅改名称和价格","price":"29.90","stock_quantity":9}`)
	assertDetails(p, original)
	skus := st.ListProductSKUs(ctx, id)
	if len(skus) != 1 || skus[0].SkuID != "sku_"+id || skus[0].Price != "29.90" || skus[0].StockQuantity != 9 || skus[0].Specs["版本"] != "默认款" {
		t.Fatalf("default SKU regression: %+v", skus)
	}
	for _, field := range []struct {
		name  string
		value string
	}{
		{"attributes", `[{"key":"连接方式","value":"USB"}]`},
		{"suitable_for", `["游戏玩家"]`},
		{"not_suitable_for", `["无线设备用户"]`},
	} {
		t.Run(field.name, func(t *testing.T) {
			want := original
			switch field.name {
			case "attributes":
				want.Attributes = []domain.ProductAttribute{{Key: "连接方式", Value: "USB"}}
			case "suitable_for":
				want.SuitableFor = []string{"游戏玩家"}
			case "not_suitable_for":
				want.NotSuitableFor = []string{"无线设备用户"}
			}
			p = save(http.MethodPatch, id, `{`+base+`,"`+field.name+`":`+field.value+`}`)
			assertDetails(p, want)
			switch field.name {
			case "attributes":
				want.Attributes = []domain.ProductAttribute{}
			case "suitable_for":
				want.SuitableFor = []string{}
			case "not_suitable_for":
				want.NotSuitableFor = []string{}
			}
			p = save(http.MethodPatch, id, `{`+base+`,"`+field.name+`":[]}`)
			assertDetails(p, want)
			// An older client must also preserve an intentionally empty array.
			p = save(http.MethodPatch, id, `{`+base+`}`)
			assertDetails(p, want)
			p = save(http.MethodPatch, id, `{`+base+`,`+details+`}`)
		})
	}
	before, _ := st.GetProduct(ctx, id)
	beforeSKUs := st.ListProductSKUs(ctx, id)
	for _, invalid := range []string{
		`"attributes":null`, `"suitable_for":null`, `"not_suitable_for":null`,
		`"attributes":{}`, `"suitable_for":"办公"`, `"not_suitable_for":[3]`,
		`"attributes":[null]`, `"suitable_for":[null]`, `"not_suitable_for":[null]`,
		`"attributes":[{"key":" ","value":"88"}]`,
		`"attributes":[{"key":"重量","value":" "}]`,
		`"attributes":[{"key":"重量","value":88}]`,
		`"suitable_for":[" "]`, `"not_suitable_for":[""]`,
		`"attributes":[],"suitable_for":[" "]`,
	} {
		t.Run("invalid/"+invalid, func(t *testing.T) {
			for _, method := range []string{http.MethodPost, http.MethodPatch} {
				w := call("m_001", method, id, `{"product_id":"invalid_details","name":"不应保存","price":"99.00",`+invalid+`}`)
				if w.Code != http.StatusBadRequest {
					t.Fatalf("%s invalid input accepted: %d %s", method, w.Code, w.Body.String())
				}
			}
			after, _ := st.GetProduct(ctx, id)
			if !reflect.DeepEqual(after, before) || !reflect.DeepEqual(st.ListProductSKUs(ctx, id), beforeSKUs) {
				t.Fatal("invalid input partially changed product/SKU")
			}
			if _, ok := st.GetProduct(ctx, "invalid_details"); ok {
				t.Fatal("invalid input created a product")
			}
		})
	}
	if _, err := db.Exec(`INSERT INTO merchants(merchant_id,name,description,status) VALUES('m_details_other','其他商家','','active')`); err != nil {
		t.Fatal(err)
	}
	w := call("m_details_other", http.MethodPatch, id, `{`+base+`,"attributes":[]}`)
	if w.Code != http.StatusForbidden {
		t.Fatalf("cross merchant: %d %s", w.Code, w.Body.String())
	}
	after, _ := st.GetProduct(ctx, id)
	if !reflect.DeepEqual(after, before) {
		t.Fatal("cross merchant changed product")
	}
	// Admin moderation uses a separate status-only operation and preserves details.
	r := httptest.NewRequest(http.MethodPatch, "/api/v1/admin/products/"+id, strings.NewReader(`{"status":"inactive"}`))
	r = r.WithContext(context.WithValue(r.Context(), accountKey, domain.Account{Role: domain.AccountRoleAdmin}))
	w = httptest.NewRecorder()
	s.handleUpdateAdminProduct(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("admin moderation: %d %s", w.Code, w.Body.String())
	}
	after, _ = st.GetProduct(ctx, id)
	assertDetails(after, original)
	if after.Status != "inactive" {
		t.Fatal("admin status was not saved")
	}
}
