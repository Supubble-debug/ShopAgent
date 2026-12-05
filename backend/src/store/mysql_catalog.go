package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
	"github.com/LYP-leo/xzxg-shop/backend/src/imagevector"
	"github.com/LYP-leo/xzxg-shop/backend/src/rag"
)

func (s *MySQLStore) SearchProducts(ctx context.Context, query string) []domain.ProductCard {
	return s.SearchProductsLimit(ctx, query, 40)
}

func (s *MySQLStore) SearchProductsLimit(ctx context.Context, query string, vectorLimit int) []domain.ProductCard {
	items, _ := s.SearchProductsChecked(ctx, query, vectorLimit)
	return items
}

func (s *MySQLStore) ListCategories(ctx context.Context) []domain.Category {
	rows, err := s.db.QueryContext(ctx, `
		SELECT category_id, COALESCE(parent_id, ''), name
		FROM categories
		ORDER BY sort_order, category_id
	`)
	if err != nil {
		return nil
	}
	defer rows.Close()

	categories := make([]domain.Category, 0)
	for rows.Next() {
		var item domain.Category
		if err := rows.Scan(&item.CategoryID, &item.ParentID, &item.Name); err != nil {
			return nil
		}
		item.Children = []domain.Category{}
		categories = append(categories, item)
	}
	return buildCategoryTree(categories)
}

func (s *MySQLStore) ListMerchants(ctx context.Context) []domain.Merchant {
	items, _ := s.queryMerchants(ctx, `
		SELECT merchant_id, name, logo_url, description, service_phone, status
		FROM merchants
		WHERE status = 'active'
		ORDER BY merchant_id
	`)
	return items
}

func (s *MySQLStore) ListMerchantsPage(ctx context.Context, page int, pageSize int) ([]domain.Merchant, int) {
	page, pageSize = normalizePage(page, pageSize)
	total := s.countRowsWhere(ctx, "merchants", "status = 'active'")
	items, _ := s.queryMerchants(ctx, `
		SELECT merchant_id, name, logo_url, description, service_phone, status
		FROM merchants
		WHERE status = 'active'
		ORDER BY merchant_id
		LIMIT ? OFFSET ?
	`, pageSize, pageOffset(page, pageSize))
	return items, total
}

func (s *MySQLStore) queryMerchants(ctx context.Context, query string, args ...any) ([]domain.Merchant, int) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, 0
	}
	defer rows.Close()

	items := make([]domain.Merchant, 0)
	for rows.Next() {
		var item domain.Merchant
		if err := rows.Scan(&item.MerchantID, &item.Name, &item.LogoURL, &item.Description, &item.ServicePhone, &item.Status); err != nil {
			return nil, 0
		}
		items = append(items, item)
	}
	return items, len(items)
}

func (s *MySQLStore) ListAllMerchantsPage(ctx context.Context, page int, pageSize int) ([]domain.Merchant, int) {
	page, pageSize = normalizePage(page, pageSize)
	total := s.countRows(ctx, "merchants")
	items, _ := s.queryMerchants(ctx, `
		SELECT merchant_id, name, logo_url, description, service_phone, status
		FROM merchants
		ORDER BY merchant_id
		LIMIT ? OFFSET ?
	`, pageSize, pageOffset(page, pageSize))
	return items, total
}

func (s *MySQLStore) UpdateMerchantStatus(ctx context.Context, merchantID string, status string) (domain.Merchant, bool) {
	result, err := s.db.ExecContext(ctx, `
		UPDATE merchants
		SET status = ?, updated_at = ?
		WHERE merchant_id = ?
	`, status, time.Now(), merchantID)
	if err != nil {
		return domain.Merchant{}, false
	}
	affected, err := result.RowsAffected()
	if err != nil || affected == 0 {
		return domain.Merchant{}, false
	}
	var merchant domain.Merchant
	err = s.db.QueryRowContext(ctx, `
		SELECT merchant_id, name, logo_url, description, service_phone, status
		FROM merchants
		WHERE merchant_id = ?
	`, merchantID).Scan(&merchant.MerchantID, &merchant.Name, &merchant.LogoURL, &merchant.Description, &merchant.ServicePhone, &merchant.Status)
	if err != nil {
		return domain.Merchant{}, false
	}
	return merchant, true
}

func (s *MySQLStore) ListProducts(ctx context.Context, keyword string, categoryID string) []domain.ProductCard {
	query, args := productListQuery(keyword, categoryID)
	query += " ORDER BY p.sort_order, p.product_id"
	return s.queryProductCards(ctx, query, args...)
}

func (s *MySQLStore) ListProductsPage(ctx context.Context, keyword string, categoryID string, page int, pageSize int) ([]domain.ProductCard, int) {
	page, pageSize = normalizePage(page, pageSize)
	query, args := productListQuery(keyword, categoryID)
	countQuery := strings.Replace(query, productCardSelect(), "SELECT COUNT(*)"+productCardFrom(), 1)
	total := 0
	_ = s.db.QueryRowContext(ctx, countQuery, args...).Scan(&total)
	query += " ORDER BY p.sort_order, p.product_id LIMIT ? OFFSET ?"
	args = append(args, pageSize, pageOffset(page, pageSize))
	return s.queryProductCards(ctx, query, args...), total
}

func productListQuery(keyword string, categoryID string) (string, []any) {
	args := make([]any, 0, 3)
	query := productCardSelect() + ` WHERE ` + activeProductCardPredicate()
	if categoryID != "" {
		query += " AND (p.category_id = ? OR c.parent_id = ?)"
		args = append(args, categoryID, categoryID)
	}
	if keyword != "" {
		terms := append([]string{keyword}, rag.QueryTerms(keyword)...)
		clauses := make([]string, 0, len(terms)*5)
		for _, term := range uniqueTerms(terms, 10) {
			like := "%" + term + "%"
			clauses = append(clauses, `p.name LIKE ?`, `p.brand LIKE ?`, `c.name LIKE ?`, `p.tags_json LIKE ?`, `p.selling_points_json LIKE ?`)
			args = append(args, like, like, like, like, like)
		}
		if len(clauses) > 0 {
			query += ` AND (` + strings.Join(clauses, ` OR `) + `)`
		}
	}
	return query, args
}

func (s *MySQLStore) ListAllProducts(ctx context.Context) []domain.ProductCard {
	return s.queryProductCards(ctx, productCardSelect()+" ORDER BY p.sort_order, p.product_id")
}

func (s *MySQLStore) ListAllProductsPage(ctx context.Context, page int, pageSize int) ([]domain.ProductCard, int) {
	page, pageSize = normalizePage(page, pageSize)
	total := 0
	if err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM products p
		JOIN merchants m ON m.merchant_id = p.merchant_id
		LEFT JOIN categories c ON c.category_id = p.category_id
	`).Scan(&total); err != nil {
		return nil, 0
	}
	items := s.queryProductCards(ctx, productCardSelect()+" ORDER BY p.sort_order, p.product_id LIMIT ? OFFSET ?", pageSize, pageOffset(page, pageSize))
	return items, total
}

func (s *MySQLStore) GetProduct(ctx context.Context, productID string) (domain.ProductDetail, bool) {
	row := s.db.QueryRowContext(ctx, productDetailSelect()+` WHERE p.product_id = ?`, productID)
	product, err := scanProductDetail(row)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.ProductDetail{}, false
	}
	if err != nil {
		return domain.ProductDetail{}, false
	}
	return product, true
}

func (s *MySQLStore) SearchProductsByImageVector(ctx context.Context, vector []float32, limit int) ([]domain.ProductCard, error) {
	if s.vector == nil {
		return nil, errors.New("image vector index disabled")
	}
	hits, err := s.vector.SearchProductImages(ctx, vector, limit)
	if err != nil {
		return nil, err
	}
	productIDs := make([]string, 0, len(hits))
	seen := make(map[string]bool, len(hits))
	for _, hit := range hits {
		productID := fmt.Sprint(hit.Fields["product_id"])
		if productID == "" || productID == "<nil>" || seen[productID] {
			continue
		}
		seen[productID] = true
		productIDs = append(productIDs, productID)
	}
	if len(productIDs) == 0 {
		return []domain.ProductCard{}, nil
	}
	cards := s.productCardMapByIDs(ctx, productIDs)
	out := make([]domain.ProductCard, 0, len(productIDs))
	for _, id := range productIDs {
		if card, ok := cards[id]; ok {
			out = append(out, card)
		}
	}
	return out, nil
}

func (s *MySQLStore) CreateProduct(ctx context.Context, input domain.ProductUpsertInput) (domain.ProductDetail, error) {
	if err := input.ValidateDetails(); err != nil {
		return domain.ProductDetail{}, err
	}
	if input.ProductID == "" {
		input.ProductID = nextID("prod")
	}
	input = normalizeProductInput(input)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.ProductDetail{}, err
	}
	defer tx.Rollback()
	if err = lockMerchant(ctx, tx, input.MerchantID); err != nil {
		return domain.ProductDetail{}, err
	}
	if err = insertProductWith(ctx, tx, input); err != nil {
		return domain.ProductDetail{}, err
	}
	if err = upsertDefaultSKUWith(ctx, tx, input); err != nil {
		return domain.ProductDetail{}, err
	}
	for _, id := range uniqueStrings(input.DocumentIDs) {
		if err = bindDocumentTx(ctx, tx, input.MerchantID, id, input.ProductID, nil); err != nil {
			return domain.ProductDetail{}, err
		}
	}
	product, err := scanProductDetail(tx.QueryRowContext(ctx, productDetailSelect()+` WHERE p.product_id = ?`, input.ProductID))
	if err != nil {
		return domain.ProductDetail{}, err
	}
	if err = tx.Commit(); err != nil {
		return domain.ProductDetail{}, err
	}
	return product, nil
}

func insertProductWith(ctx context.Context, db sqlExecutor, input domain.ProductUpsertInput) error {
	_, err := db.ExecContext(ctx, `
		INSERT INTO products (
			product_id, merchant_id, name, brand, category_id, image_url, image_urls_json,
			price, market_price, stock_quantity, stock_status, tags_json, selling_points_json,
			recommend_reason, risk_notes_json, attributes_json, suitable_for_json,
			not_suitable_for_json, description, status, sort_order, created_at, updated_at
		)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, COALESCE(?, JSON_ARRAY()), COALESCE(?, JSON_ARRAY()), COALESCE(?, JSON_ARRAY()), ?, 'active', 100, ?, ?)
	`,
		input.ProductID,
		input.MerchantID,
		input.Name,
		input.Brand,
		input.CategoryID,
		input.ImageURL,
		mustJSON([]string{input.ImageURL}),
		input.Price,
		input.MarketPrice,
		input.StockQuantity,
		input.StockStatus,
		mustJSON(input.Tags),
		mustJSON(input.SellingPoints),
		input.RecommendReason,
		mustJSON(input.RiskNotes),
		optionalProductArrayJSON(input.Attributes),
		optionalProductArrayJSON(input.SuitableFor),
		optionalProductArrayJSON(input.NotSuitableFor),
		input.Description,
		time.Now(),
		time.Now(),
	)
	if err != nil {
		return fmt.Errorf("insert product: %w", err)
	}
	return nil
}

func (s *MySQLStore) upsertDefaultSKU(ctx context.Context, input domain.ProductUpsertInput) error {
	return upsertDefaultSKUWith(ctx, s.db, input)
}

func upsertDefaultSKUWith(ctx context.Context, db sqlExecutor, input domain.ProductUpsertInput) error {
	skuID := "sku_" + input.ProductID
	_, err := db.ExecContext(ctx, `
		INSERT INTO product_skus (sku_id, product_id, sku_name, price, stock_quantity, stock_status, specs_json, is_default, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, TRUE, ?, ?)
		ON DUPLICATE KEY UPDATE sku_name = VALUES(sku_name), price = VALUES(price),
			stock_quantity = VALUES(stock_quantity), stock_status = VALUES(stock_status),
			specs_json = VALUES(specs_json), is_default = TRUE, updated_at = VALUES(updated_at)
	`, skuID, input.ProductID, input.Name+" 默认款", input.Price, input.StockQuantity, input.StockStatus, mustJSON(map[string]string{"版本": "默认款"}), time.Now(), time.Now())
	if err != nil {
		return fmt.Errorf("upsert default sku: %w", err)
	}
	return nil
}

func (s *MySQLStore) UpdateProduct(ctx context.Context, productID string, input domain.ProductUpsertInput) (domain.ProductDetail, bool) {
	p, err := s.UpdateMerchantProduct(ctx, productID, input)
	return p, err == nil
}

func (s *MySQLStore) UpdateMerchantProduct(ctx context.Context, productID string, input domain.ProductUpsertInput) (domain.ProductDetail, error) {
	if err := input.ValidateDetails(); err != nil {
		return domain.ProductDetail{}, err
	}
	input.ProductID = productID
	normalized := normalizeProductInput(input)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.ProductDetail{}, err
	}
	defer tx.Rollback()
	if err = lockMerchant(ctx, tx, input.MerchantID); err != nil {
		return domain.ProductDetail{}, err
	}
	if err = checkProduct(ctx, tx, input.MerchantID, productID); err != nil {
		return domain.ProductDetail{}, err
	}
	if len(input.DocumentIDs) > 0 {
		return domain.ProductDetail{}, RelationError("use_explicit_binding")
	}
	_, err = tx.ExecContext(ctx, `
		UPDATE products
		SET name = ?, brand = ?, category_id = ?, image_url = ?, image_urls_json = ?,
			price = ?, market_price = ?, stock_quantity = ?, stock_status = ?,
			tags_json = ?, selling_points_json = ?, recommend_reason = ?,
			risk_notes_json = ?, attributes_json = COALESCE(?, attributes_json), suitable_for_json = COALESCE(?, suitable_for_json),
			not_suitable_for_json = COALESCE(?, not_suitable_for_json), description = ?, updated_at = ?
		WHERE product_id = ? AND merchant_id = ?
	`,
		normalized.Name,
		normalized.Brand,
		normalized.CategoryID,
		normalized.ImageURL,
		mustJSON([]string{normalized.ImageURL}),
		normalized.Price,
		normalized.MarketPrice,
		normalized.StockQuantity,
		normalized.StockStatus,
		mustJSON(normalized.Tags),
		mustJSON(normalized.SellingPoints),
		normalized.RecommendReason,
		mustJSON(normalized.RiskNotes),
		optionalProductArrayJSON(normalized.Attributes),
		optionalProductArrayJSON(normalized.SuitableFor),
		optionalProductArrayJSON(normalized.NotSuitableFor),
		normalized.Description,
		time.Now(),
		productID,
		normalized.MerchantID,
	)
	if err != nil {
		return domain.ProductDetail{}, err
	}
	if err = upsertDefaultSKUWith(ctx, tx, normalized); err != nil {
		return domain.ProductDetail{}, err
	}
	product, err := scanProductDetail(tx.QueryRowContext(ctx, productDetailSelect()+` WHERE p.product_id = ?`, productID))
	if err != nil {
		return domain.ProductDetail{}, err
	}
	if err = tx.Commit(); err != nil {
		return domain.ProductDetail{}, err
	}
	return product, nil
}

func (s *MySQLStore) UpdateProductStatus(ctx context.Context, merchantID string, productID string, status string) (domain.ProductDetail, bool) {
	args := []any{status, time.Now(), productID}
	query := `UPDATE products SET status = ?, updated_at = ? WHERE product_id = ?`
	if merchantID != "" {
		query += ` AND merchant_id = ?`
		args = append(args, merchantID)
	}
	result, err := s.db.ExecContext(ctx, query, args...)
	if err != nil {
		return domain.ProductDetail{}, false
	}
	affected, err := result.RowsAffected()
	if err != nil || affected == 0 {
		return domain.ProductDetail{}, false
	}
	product, ok := s.GetProduct(ctx, productID)
	return product, ok
}

func (s *MySQLStore) ListProductSKUs(ctx context.Context, productID string) []domain.ProductSKU {
	rows, err := s.db.QueryContext(ctx, `
		SELECT sku_id, product_id, sku_name, price, stock_quantity, stock_status, specs_json
		FROM product_skus
		WHERE product_id = ?
		ORDER BY sku_id
	`, productID)
	if err != nil {
		return nil
	}
	defer rows.Close()

	items := make([]domain.ProductSKU, 0)
	for rows.Next() {
		item, err := scanSKU(rows)
		if err != nil {
			return nil
		}
		items = append(items, item)
	}
	return items
}

func (s *MySQLStore) queryProductCards(ctx context.Context, query string, args ...any) []domain.ProductCard {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil
	}
	defer rows.Close()

	items := make([]domain.ProductCard, 0)
	for rows.Next() {
		item, err := scanProductCard(rows)
		if err != nil {
			return nil
		}
		items = append(items, item)
	}
	return items
}

func (s *MySQLStore) productCardsByIDs(ctx context.Context, productIDs []string) []domain.ProductCard {
	productIDs = uniqueTerms(productIDs, 100)
	if len(productIDs) == 0 {
		return nil
	}
	placeholders := strings.TrimRight(strings.Repeat("?,", len(productIDs)), ",")
	args := make([]any, 0, len(productIDs))
	for _, id := range productIDs {
		args = append(args, id)
	}
	items := s.queryProductCards(ctx, productCardSelect()+` WHERE `+activeProductCardPredicate()+` AND p.product_id IN (`+placeholders+`)`, args...)
	byID := make(map[string]domain.ProductCard, len(items))
	for _, item := range items {
		byID[item.ProductID] = item
	}
	ordered := make([]domain.ProductCard, 0, len(items))
	for _, id := range productIDs {
		if item, ok := byID[id]; ok {
			ordered = append(ordered, item)
		}
	}
	return ordered
}

func (s *MySQLStore) productCardMapByIDs(ctx context.Context, productIDs []string) map[string]domain.ProductCard {
	cards := s.productCardsByIDs(ctx, productIDs)
	byID := make(map[string]domain.ProductCard, len(cards))
	for _, card := range cards {
		byID[card.ProductID] = card
	}
	return byID
}

func (s *MySQLStore) productVectorRows(ctx context.Context) []map[string]any {
	rows, err := s.db.QueryContext(ctx, productDetailSelect()+` WHERE `+activeProductCardPredicate()+` ORDER BY p.product_id`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	out := make([]map[string]any, 0)
	for rows.Next() {
		product, err := scanProductDetail(rows)
		if err != nil {
			return nil
		}
		out = append(out, map[string]any{
			"product_id":    product.ProductID,
			"merchant_id":   product.MerchantID,
			"category_id":   product.CategoryID,
			"brand":         product.Brand,
			"status":        "active",
			"stock_status":  product.StockStatus,
			"price":         parseFloat(product.Price),
			"updated_at_ts": time.Now().Unix(),
			"search_text":   productSearchText(product),
		})
	}
	return out
}

func (s *MySQLStore) productImageVectorRows(ctx context.Context) []map[string]any {
	rows, err := s.db.QueryContext(ctx, productDetailSelect()+` WHERE `+activeProductCardPredicate()+` ORDER BY p.product_id`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	type imageTask struct {
		vectorID   string
		productID  string
		merchantID string
		categoryID string
		brand      string
		source     string
		imageType  string
	}
	tasks := make([]imageTask, 0)
	for rows.Next() {
		product, err := scanProductDetail(rows)
		if err != nil {
			return nil
		}
		sources := product.ImageURLs
		if len(sources) == 0 && product.ImageURL != "" {
			sources = []string{product.ImageURL}
		}
		for index, source := range sources {
			imageType := "detail"
			if index == 0 {
				imageType = "main"
			}
			tasks = append(tasks, imageTask{
				vectorID:   fmt.Sprintf("img_%s_%d", product.ProductID, index),
				productID:  product.ProductID,
				merchantID: product.MerchantID,
				categoryID: product.CategoryID,
				brand:      product.Brand,
				source:     source,
				imageType:  imageType,
			})
		}
	}
	embedder := s.imageEmbedder
	if embedder == nil {
		embedder = imagevector.NewLocalHistogramEmbedder()
	}
	out := make([]map[string]any, 0, len(tasks))
	var mu sync.Mutex
	var wg sync.WaitGroup
	jobs := make(chan imageTask)
	workerCount := 4
	if len(tasks) < workerCount {
		workerCount = len(tasks)
	}
	for i := 0; i < workerCount; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for task := range jobs {
				vector, err := embedder.EmbedSource(ctx, task.source)
				if err != nil || len(vector) == 0 {
					continue
				}
				item := map[string]any{
					"image_vector_id": task.vectorID,
					"product_id":      task.productID,
					"merchant_id":     task.merchantID,
					"category_id":     task.categoryID,
					"brand":           task.brand,
					"image_url":       task.source,
					"image_type":      task.imageType,
					"quality_score":   0.8,
					"updated_at_ts":   time.Now().Unix(),
					"embedding":       vector,
				}
				mu.Lock()
				out = append(out, item)
				mu.Unlock()
			}
		}()
	}
	for _, task := range tasks {
		select {
		case <-ctx.Done():
			close(jobs)
			wg.Wait()
			return out
		case jobs <- task:
		}
	}
	close(jobs)
	wg.Wait()
	sort.Slice(out, func(i, j int) bool {
		return fmt.Sprint(out[i]["image_vector_id"]) < fmt.Sprint(out[j]["image_vector_id"])
	})
	return out
}

func (s *MySQLStore) firstSKU(ctx context.Context, productID string) string {
	var skuID string
	_ = s.db.QueryRowContext(ctx, `
		SELECT sku_id
		FROM product_skus
		WHERE product_id = ?
		ORDER BY sku_id
		LIMIT 1
	`, productID).Scan(&skuID)
	return skuID
}

type productCardScanner interface {
	Scan(dest ...any) error
}

func productSearchText(product domain.ProductDetail) string {
	attributes := make([]string, 0, len(product.Attributes))
	for _, item := range product.Attributes {
		attributes = append(attributes, item.Key+"："+item.Value)
	}
	return strings.Join([]string{
		product.Name,
		product.Brand,
		product.CategoryID,
		strings.Join(product.Tags, " "),
		strings.Join(product.SellingPoints, " "),
		strings.Join(attributes, " "),
		strings.Join(product.SuitableFor, " "),
		product.RecommendReason,
		product.Description,
	}, "\n")
}

func scanProductCard(scanner productCardScanner) (domain.ProductCard, error) {
	var item domain.ProductCard
	var tagsJSON string
	var sellingPointsJSON string
	var riskNotesJSON string
	err := scanner.Scan(
		&item.ProductID,
		&item.SkuID,
		&item.MerchantID,
		&item.MerchantName,
		&item.Name,
		&item.Brand,
		&item.CategoryID,
		&item.ImageURL,
		&item.Price,
		&item.MarketPrice,
		&item.StockStatus,
		&item.Status,
		&tagsJSON,
		&sellingPointsJSON,
		&item.RecommendReason,
		&riskNotesJSON,
	)
	if err != nil {
		return domain.ProductCard{}, err
	}
	decodeJSON(tagsJSON, &item.Tags)
	decodeJSON(sellingPointsJSON, &item.SellingPoints)
	decodeJSON(riskNotesJSON, &item.RiskNotes)
	return item, nil
}

func scanProductDetail(scanner productCardScanner) (domain.ProductDetail, error) {
	var product domain.ProductDetail
	var tagsJSON string
	var sellingPointsJSON string
	var riskNotesJSON string
	var imageURLsJSON string
	var attributesJSON string
	var suitableForJSON string
	var notSuitableForJSON string
	err := scanner.Scan(
		&product.ProductID,
		&product.SkuID,
		&product.MerchantID,
		&product.MerchantName,
		&product.Name,
		&product.Brand,
		&product.CategoryID,
		&product.ImageURL,
		&product.Price,
		&product.MarketPrice,
		&product.StockStatus,
		&product.Status,
		&tagsJSON,
		&sellingPointsJSON,
		&product.RecommendReason,
		&riskNotesJSON,
		&imageURLsJSON,
		&product.StockQuantity,
		&attributesJSON,
		&suitableForJSON,
		&notSuitableForJSON,
		&product.Description,
	)
	if err != nil {
		return domain.ProductDetail{}, err
	}
	decodeJSON(tagsJSON, &product.Tags)
	decodeJSON(sellingPointsJSON, &product.SellingPoints)
	decodeJSON(riskNotesJSON, &product.RiskNotes)
	decodeJSON(imageURLsJSON, &product.ImageURLs)
	decodeJSON(attributesJSON, &product.Attributes)
	decodeJSON(suitableForJSON, &product.SuitableFor)
	decodeJSON(notSuitableForJSON, &product.NotSuitableFor)
	return product, nil
}

func scanSKU(scanner productCardScanner) (domain.ProductSKU, error) {
	var item domain.ProductSKU
	var specsJSON string
	err := scanner.Scan(&item.SkuID, &item.ProductID, &item.SkuName, &item.Price, &item.StockQuantity, &item.StockStatus, &specsJSON)
	if err != nil {
		return domain.ProductSKU{}, err
	}
	decodeJSON(specsJSON, &item.Specs)
	return item, nil
}

func productCardSelect() string {
	return `
		SELECT p.product_id, COALESCE(ps.sku_id, ''), p.merchant_id, m.name,
			p.name, p.brand, p.category_id, p.image_url, p.price, p.market_price,
			p.stock_status, p.status, p.tags_json, p.selling_points_json, p.recommend_reason,
			p.risk_notes_json
	` + productCardFrom()
}

func productCardFrom() string {
	return `
		FROM products p
		JOIN merchants m ON m.merchant_id = p.merchant_id
		LEFT JOIN categories c ON c.category_id = p.category_id
		LEFT JOIN product_skus ps ON ps.product_id = p.product_id AND ps.is_default = TRUE
	`
}

func productDetailSelect() string {
	return `
		SELECT p.product_id, COALESCE(ps.sku_id, ''), p.merchant_id, m.name,
			p.name, p.brand, p.category_id, p.image_url, p.price, p.market_price,
			p.stock_status, p.status, p.tags_json, p.selling_points_json, p.recommend_reason,
			p.risk_notes_json, p.image_urls_json, p.stock_quantity,
			p.attributes_json, p.suitable_for_json, p.not_suitable_for_json, p.description
		FROM products p
		JOIN merchants m ON m.merchant_id = p.merchant_id
		LEFT JOIN categories c ON c.category_id = p.category_id
		LEFT JOIN product_skus ps ON ps.product_id = p.product_id AND ps.is_default = TRUE
	`
}

func activeProductCardPredicate() string {
	return "p.status = '" + domain.ProductStatusActive + "' AND m.status = '" + domain.MerchantStatusActive + "'"
}

func rankProductSearchResults(query string, items []domain.ProductCard) []domain.ProductCard {
	if len(items) == 0 {
		return items
	}
	constraint := parseProductSearchConstraint(query, items)
	ranked := make([]productSearchCandidate, 0, len(items))
	for index, item := range items {
		score, ok := scoreProductSearchCandidate(item, constraint)
		if !ok {
			continue
		}
		ranked = append(ranked, productSearchCandidate{item: item, score: score, index: index})
	}
	sort.SliceStable(ranked, func(i, j int) bool {
		if ranked[i].score == ranked[j].score {
			return ranked[i].index < ranked[j].index
		}
		return ranked[i].score > ranked[j].score
	})
	out := make([]domain.ProductCard, 0, len(ranked))
	for _, candidate := range ranked {
		out = append(out, candidate.item)
	}
	return out
}

type productSearchCandidate struct {
	item  domain.ProductCard
	score int
	index int
}

type productSearchConstraint struct {
	terms       []string
	brands      []string
	categories  []string
	sportsShoes bool
}

func parseProductSearchConstraint(query string, items []domain.ProductCard) productSearchConstraint {
	lower := strings.ToLower(query)
	constraint := productSearchConstraint{
		terms: uniqueTerms(append([]string{query}, rag.QueryTerms(query)...), 12),
	}
	brandTerms := make([]string, 0)
	categoryTerms := make([]string, 0)
	for _, item := range items {
		brandTerms = append(brandTerms, productSearchBrandTerms(item.Brand)...)
		categoryTerms = append(categoryTerms, productSearchCategoryTerms(item)...)
	}
	for _, term := range uniqueTerms(brandTerms, 80) {
		if productSearchQueryMatchesFacet(lower, term) {
			constraint.brands = append(constraint.brands, term)
		}
	}
	for _, term := range uniqueTerms(append(categoryTerms, productSearchCategoryAliases(lower)...), 120) {
		if containsAny(lower, term) {
			constraint.categories = append(constraint.categories, term)
		}
	}
	// The catalog uses concrete footwear subtypes (running shoes, sneakers,
	// basketball shoes) under a broad sports/clothing parent. A request for
	// sports shoes must not admit every cheap item in that parent category.
	if strings.Contains(lower, "运动鞋") && !containsAny(lower, "鞋垫", "鞋带", "鞋盒", "清洗", "清洁", "收纳", "配件", "袜子") {
		constraint.sportsShoes = true
		constraint.categories = []string{"运动鞋", "跑步鞋", "跑鞋", "篮球鞋", "板鞋", "休闲鞋", "训练鞋", "健步鞋", "网球鞋", "羽毛球鞋", "足球鞋", "男鞋", "女鞋", "sneakers", "trainers", "shoes", "footwear"}
	}
	return constraint
}

func scoreProductSearchCandidate(item domain.ProductCard, constraint productSearchConstraint) (int, bool) {
	text := strings.ToLower(strings.Join([]string{
		item.Name,
		item.Brand,
		item.CategoryID,
		strings.Join(item.Tags, " "),
		strings.Join(item.SellingPoints, " "),
		item.RecommendReason,
	}, " "))
	facetText := strings.ToLower(strings.Join(append([]string{
		item.Brand,
		item.CategoryID,
	}, productSearchCategoryTerms(item)...), " "))
	// Preserve minimal merchant-created records whose name is the only subtype
	// evidence. Typed accessories must not borrow a shoe name from their title.
	if constraint.sportsShoes && len(item.Tags) == 0 && len(item.SellingPoints) == 0 && !containsAny(strings.ToLower(item.Name), "鞋垫", "鞋带", "鞋盒", "清洗", "清洁", "收纳", "配件", "袜子") {
		facetText += " " + strings.ToLower(item.Name)
	}

	if len(constraint.brands) > 0 && !containsAny(text, constraint.brands...) {
		return 0, false
	}
	if len(constraint.categories) > 0 && !containsAny(facetText, constraint.categories...) {
		return 0, false
	}

	score := 0
	for _, term := range constraint.terms {
		if strings.Contains(text, strings.ToLower(term)) {
			score++
		}
	}
	firstTerm := ""
	if len(constraint.terms) > 0 {
		firstTerm = strings.TrimSpace(constraint.terms[0])
	}
	if firstTerm != "" && strings.Contains(strings.ToLower(item.Name), strings.ToLower(firstTerm)) {
		score += 4
	}
	if len(constraint.brands) > 0 && containsAny(strings.ToLower(item.Brand), constraint.brands...) {
		score += 10
	}
	if len(constraint.categories) > 0 && containsAny(facetText, constraint.categories...) {
		score += 8
	}
	return score, true
}

func productSearchBrandTerms(brand string) []string {
	terms := rag.QueryTerms(brand)
	brand = strings.TrimSpace(strings.ToLower(brand))
	if brand != "" {
		terms = append(terms, brand)
	}
	return terms
}

func productSearchCategoryTerms(item domain.ProductCard) []string {
	terms := make([]string, 0)
	brandTerms := productSearchBrandTerms(item.Brand)
	add := func(term string) {
		term = strings.TrimSpace(term)
		if term == "" || containsAny(strings.ToLower(term), brandTerms...) || isBroadProductCategoryTerm(term) {
			return
		}
		terms = append(terms, term)
	}
	for _, tag := range item.Tags {
		add(tag)
	}
	for _, point := range item.SellingPoints {
		if strings.Contains(point, "：") || strings.Contains(point, ":") {
			continue
		}
		add(point)
	}
	add(strings.TrimPrefix(item.CategoryID, "c_dataset_"))
	return terms
}

func isBroadProductCategoryTerm(term string) bool {
	switch strings.TrimSpace(strings.ToLower(term)) {
	case "数码电子", "美妆护肤", "服饰运动", "食品饮料", "digital", "beauty", "clothes", "food":
		return true
	default:
		return false
	}
}

func productSearchCategoryAliases(query string) []string {
	aliases := map[string][]string{
		"电脑":        {"笔记本电脑", "笔记本", "轻薄本", "laptop"},
		"笔记本":       {"笔记本电脑", "笔记本", "轻薄本", "laptop"},
		"matebook":  {"笔记本电脑", "笔记本", "轻薄本", "laptop"},
		"macbook":   {"笔记本电脑", "笔记本", "轻薄本", "laptop"},
		"thinkbook": {"笔记本电脑", "笔记本", "轻薄本", "laptop"},
		"thinkpad":  {"笔记本电脑", "笔记本", "轻薄本", "laptop"},
		"手机":        {"智能手机", "手机", "iphone"},
		"平板":        {"平板电脑", "平板", "ipad", "matepad", "pad"},
		"耳机":        {"真无线耳机", "耳机", "freebuds"},
	}
	out := make([]string, 0)
	for trigger, terms := range aliases {
		if strings.Contains(query, trigger) {
			out = append(out, terms...)
		}
	}
	return out
}

func productSearchQueryMatchesFacet(query string, facet string) bool {
	facet = strings.TrimSpace(strings.ToLower(facet))
	if facet == "" {
		return false
	}
	if strings.Contains(query, facet) {
		return true
	}
	for _, term := range rag.QueryTerms(facet) {
		if strings.Contains(query, term) {
			return true
		}
	}
	return false
}

func normalizeProductInput(input domain.ProductUpsertInput) domain.ProductUpsertInput {
	if input.Brand == "" {
		input.Brand = "未设置"
	}
	if input.CategoryID == "" {
		input.CategoryID = "c_phone"
	}
	if input.ImageURL == "" {
		input.ImageURL = "https://images.unsplash.com/photo-1516321318423-f06f85e504b3?auto=format&fit=crop&w=640&q=80"
	}
	if input.Price == "" {
		input.Price = "0.00"
	}
	if input.MarketPrice == "" {
		input.MarketPrice = input.Price
	}
	if input.StockStatus == "" {
		input.StockStatus = "in_stock"
	}
	if input.Tags == nil {
		input.Tags = []string{}
	}
	if input.SellingPoints == nil {
		input.SellingPoints = []string{}
	}
	if input.RiskNotes == nil {
		input.RiskNotes = []string{}
	}
	return input
}

func buildCategoryTree(categories []domain.Category) []domain.Category {
	byID := make(map[string]*domain.Category, len(categories))
	rootIDs := make([]string, 0)
	for i := range categories {
		byID[categories[i].CategoryID] = &categories[i]
	}
	for i := range categories {
		item := &categories[i]
		if item.ParentID == "" {
			rootIDs = append(rootIDs, item.CategoryID)
			continue
		}
		parent, ok := byID[item.ParentID]
		if !ok {
			rootIDs = append(rootIDs, item.CategoryID)
			continue
		}
		parent.Children = append(parent.Children, *item)
	}
	roots := make([]domain.Category, 0, len(rootIDs))
	for _, id := range rootIDs {
		roots = append(roots, *byID[id])
	}
	return roots
}
