package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
	"unicode"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

// LookupCartProducts is a bounded literal identity read, not recommendation
// TopK. The extra row makes incompleteness explicit; callers must never infer
// uniqueness from a truncated result. Include inactive products to distinguish
// unavailable from a lexical miss. No vector/model/filter state participates.
func (s *MySQLStore) LookupCartProducts(ctx context.Context, anchor string) ([]domain.ProductCard, bool, error) {
	if len([]rune(anchor)) < 2 || len([]rune(anchor)) > 80 || strings.IndexFunc(anchor, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) }) >= 0 {
		return nil, false, errors.New("invalid_cart_catalog_anchor")
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	query := productCardSelect() + ` WHERE REGEXP_REPLACE(LOWER(CONCAT_WS(' ',p.name,p.brand)), '[^[:alnum:]]', '') LIKE ? ESCAPE '!' ORDER BY p.product_id LIMIT 65`
	rows, err := s.db.QueryContext(ctx, query, literalLike(anchor))
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	products := []domain.ProductCard{}
	for rows.Next() {
		p, e := scanProductCard(rows)
		if e != nil {
			return nil, false, e
		}
		products = append(products, p)
	}
	if err = rows.Err(); err != nil {
		return nil, false, err
	}
	truncated := len(products) > 64
	if truncated {
		products = products[:64]
	}
	return products, truncated, nil
}

// Error-aware reads for cart resolution only. Existing public catalog methods
// retain their contracts. A SQL fault must not look like "no such product" or
// "no matching SKU" to the write-authorizing parser.
func (s *MySQLStore) GetCartProduct(ctx context.Context, id string) (domain.ProductDetail, []domain.ProductSKU, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	p, err := scanProductDetail(s.db.QueryRowContext(ctx, productDetailSelect()+` WHERE p.product_id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return p, nil, false, nil
	}
	if err != nil {
		return p, nil, false, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT sku_id,product_id,sku_name,price,stock_quantity,stock_status,specs_json FROM product_skus WHERE product_id=? ORDER BY sku_id`, id)
	if err != nil {
		return p, nil, true, err
	}
	defer rows.Close()
	skus := []domain.ProductSKU{}
	for rows.Next() {
		sku, e := scanSKU(rows)
		if e != nil {
			return p, nil, true, e
		}
		skus = append(skus, sku)
	}
	if err = rows.Err(); err != nil {
		return p, nil, true, err
	}
	rows.Close()
	// A catalog category can substantiate a generic user noun even when the
	// title is in another language. It cannot substantiate a model or SKU.
	var category, merchantStatus string
	var defaultCount int
	err = s.db.QueryRowContext(ctx, `SELECT COALESCE(c.name,''),m.status,(SELECT COUNT(*) FROM product_skus ds WHERE ds.product_id=p.product_id AND ds.is_default=TRUE) FROM products p JOIN merchants m ON m.merchant_id=p.merchant_id LEFT JOIN categories c ON c.category_id=p.category_id WHERE p.product_id=?`, id).Scan(&category, &merchantStatus, &defaultCount)
	if errors.Is(err, sql.ErrNoRows) {
		return p, nil, false, nil
	}
	if err != nil {
		return p, nil, true, err
	}
	if defaultCount != 1 {
		p.SkuID = ""
	}
	if category != "" {
		p.Attributes = append(p.Attributes, domain.ProductAttribute{Key: "目录类目", Value: category})
	}
	if merchantStatus != "active" {
		p.Status = "merchant_inactive"
	}
	return p, skus, true, nil
}
