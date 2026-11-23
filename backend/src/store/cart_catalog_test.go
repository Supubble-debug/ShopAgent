package store

import (
	"context"
	"fmt"
	"testing"

	"github.com/LYP-leo/xzxg-shop/backend/internal/ragtest"
)

func TestCartCatalogLiteralScopeAndBoundMySQL(t *testing.T) {
	db := ragtest.Open(t)
	s := NewMySQLStore(db)
	ctx := context.Background()
	for i, name := range []string{"Apple iPhone X 智能手机", "Apple iPhone XR 智能手机", "Apple iPhone XS 智能手机"} {
		id := fmt.Sprintf("p_catalog_%d", i)
		_, e := db.Exec(`INSERT INTO products SELECT ?,merchant_id,?,'Apple',category_id,image_url,image_urls_json,price,market_price,50,'in_stock',tags_json,selling_points_json,recommend_reason,risk_notes_json,attributes_json,suitable_for_json,not_suitable_for_json,description,'active',50,created_at,updated_at FROM products WHERE product_id='p_mouse_001'`, id, name)
		if e != nil {
			t.Fatal(e)
		}
		_, e = db.Exec(`INSERT INTO product_skus(sku_id,product_id,sku_name,price,stock_quantity,stock_status,specs_json,is_default) VALUES(?,?,?,100,20,'in_stock','{"存储":"256GB","颜色":"黑色"}',TRUE)`, id+"_sku", id, name)
		if e != nil {
			t.Fatal(e)
		}
	}
	products, truncated, e := s.LookupCartProducts(ctx, "iphonex")
	if e != nil || truncated || len(products) != 3 {
		t.Fatal(products, truncated, e)
	}
	p, skus, found, e := s.GetCartProduct(ctx, "p_catalog_0")
	if e != nil || !found || p.Name != "Apple iPhone X 智能手机" || p.SkuID != "p_catalog_0_sku" || len(skus) != 1 || skus[0].Specs["存储"] != "256GB" {
		t.Fatal(p, skus, found, e)
	}
	_, e = db.Exec(`INSERT INTO product_skus(sku_id,product_id,sku_name,price,stock_quantity,stock_status,specs_json,is_default) VALUES('duplicate_default','p_catalog_0','other SKU',100,20,'in_stock','{}',TRUE)`)
	if e != nil {
		t.Fatal(e)
	}
	ambiguous, _, exists, err := s.GetCartProduct(ctx, "p_catalog_0")
	if err != nil || !exists || ambiguous.SkuID != "" {
		t.Fatal("multiple defaults treated as legal default", ambiguous, err)
	}
	_, _, found, e = s.GetCartProduct(ctx, "p_missing")
	if e != nil || found {
		t.Fatal(found, e)
	}
	for i := 0; i < 65; i++ {
		_, e = db.Exec(`INSERT INTO products SELECT ?,merchant_id,?,'BoundBrand',category_id,image_url,image_urls_json,price,market_price,50,'in_stock',tags_json,selling_points_json,recommend_reason,risk_notes_json,attributes_json,suitable_for_json,not_suitable_for_json,description,'active',50,created_at,updated_at FROM products WHERE product_id='p_mouse_001'`, fmt.Sprint("p_bound_", i), fmt.Sprint("BoundModel ", i))
		if e != nil {
			t.Fatal(e)
		}
	}
	products, truncated, e = s.LookupCartProducts(ctx, "boundmodel")
	if e != nil || !truncated || len(products) != 64 {
		t.Fatal("incomplete scope reported unique", len(products), truncated, e)
	}
	if _, _, e = s.LookupCartProducts(ctx, "%"); e == nil {
		t.Fatal("wildcard accepted")
	}
}
func TestCartCatalogErrorsStayErrorsMySQL(t *testing.T) {
	db := ragtest.Open(t)
	s := NewMySQLStore(db)
	ctx := context.Background()
	if _, e := db.Exec(`RENAME TABLE product_skus TO unavailable_skus`); e != nil {
		t.Fatal(e)
	}
	if _, _, e := s.LookupCartProducts(ctx, "mouse"); e == nil {
		t.Fatal("query fault became empty catalog")
	}
	if _, _, _, e := s.GetCartProduct(ctx, "p_mouse_001"); e == nil {
		t.Fatal("read fault became missing product/SKU")
	}
}
