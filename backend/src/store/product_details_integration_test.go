package store

import (
	"context"
	"encoding/json"
	"reflect"
	"sync"
	"testing"

	"github.com/LYP-leo/xzxg-shop/backend/internal/ragtest"
	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

func productDetailsInput(t *testing.T, fields string) domain.ProductUpsertInput {
	t.Helper()
	var input domain.ProductUpsertInput
	if err := json.Unmarshal([]byte(`{"merchant_id":"m_001","name":"参数事务回归","price":"19.90","stock_quantity":7,`+fields+`}`), &input); err != nil {
		t.Fatal(err)
	}
	return input
}

func TestProductDetailsAtomicRollbackMySQL(t *testing.T) {
	db := ragtest.Open(t)
	s := NewMySQLStore(db)
	ctx := context.Background()
	input := productDetailsInput(t, `"attributes":[{"key":"重量","value":"88","unit":"g"}],"suitable_for":["办公"],"not_suitable_for":["有线用户"]`)
	doc, err := s.CreateMerchantDocument(ctx, domain.KnowledgeDocumentInput{MerchantID: "m_001", Title: "参数事务资料", Content: "资料关联应与商品和默认SKU共同回滚。"})
	if err != nil {
		t.Fatal(err)
	}
	input.ProductID = "details_rollback"
	input.DocumentIDs = []string{doc.DocumentID, "missing_details_doc"}
	if _, err := s.CreateProduct(ctx, input); err != RelationError("document_not_found") {
		t.Fatalf("expected document failure: %v", err)
	}
	for _, table := range []string{"products", "product_skus"} {
		var n int
		if err := db.QueryRow("SELECT COUNT(*) FROM "+table+" WHERE product_id=?", input.ProductID).Scan(&n); err != nil || n != 0 {
			t.Fatalf("partial %s after failed create: count=%d error=%v", table, n, err)
		}
	}
	actualDoc, err := s.MerchantDocument(ctx, "m_001", doc.DocumentID)
	if err != nil || actualDoc.ProductID != "" {
		t.Fatal("failed create left document bound", actualDoc, err)
	}
	input.DocumentIDs = []string{doc.DocumentID}
	before, err := s.CreateProduct(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO product_skus(sku_id,product_id,sku_name,price,stock_quantity,stock_status,specs_json,is_default) VALUES('details_extra',?,'额外规格','39.90',3,'in_stock','{"版本":"额外规格"}',FALSE)`, input.ProductID); err != nil {
		t.Fatal(err)
	}
	beforeSKUs := s.ListProductSKUs(ctx, input.ProductID)
	assertUnchanged := func() {
		t.Helper()
		after, ok := s.GetProduct(ctx, input.ProductID)
		if !ok || !reflect.DeepEqual(after, before) || !reflect.DeepEqual(s.ListProductSKUs(ctx, input.ProductID), beforeSKUs) {
			t.Fatalf("failed save changed product or SKUs: %+v", after)
		}
		d, err := s.MerchantDocument(ctx, "m_001", doc.DocumentID)
		if err != nil || d.ProductID != input.ProductID {
			t.Fatal("failed update changed document relation", d, err)
		}
	}
	// Direct store callers receive validation before any product, SKU or binding write.
	invalid := productDetailsInput(t, `"attributes":[],"suitable_for":[" "]`)
	invalid.ProductID = "invalid_details_store"
	invalid.DocumentIDs = []string{doc.DocumentID}
	if _, err := s.CreateProduct(ctx, invalid); err == nil {
		t.Fatal("invalid direct create accepted")
	}
	invalid.DocumentIDs = nil
	if _, err := s.UpdateMerchantProduct(ctx, input.ProductID, invalid); err == nil {
		t.Fatal("invalid direct update accepted")
	}
	if _, ok := s.GetProduct(ctx, invalid.ProductID); ok || len(s.ListProductSKUs(ctx, invalid.ProductID)) != 0 {
		t.Fatal("invalid direct create partially persisted")
	}
	assertUnchanged()
	withDocuments := input
	if _, err := s.UpdateMerchantProduct(ctx, input.ProductID, withDocuments); err != RelationError("use_explicit_binding") {
		t.Fatal("update must retain explicit document binding requirement", err)
	}
	assertUnchanged()
	// Fail the default SKU write after the product UPDATE has executed.
	if _, err := db.Exec(`CREATE TRIGGER fail_details_sku BEFORE INSERT ON product_skus FOR EACH ROW SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT='isolated details SKU failure'`); err != nil {
		t.Fatal(err)
	}
	update := productDetailsInput(t, `"attributes":[],"suitable_for":["游戏玩家"]`)
	update.Name = "不得部分保存"
	update.Price = "99.00"
	if _, err := s.UpdateMerchantProduct(ctx, input.ProductID, update); err == nil {
		t.Fatal("SKU failure was swallowed")
	}
	assertUnchanged()
	create := input
	create.ProductID = "details_sku_fail"
	create.DocumentIDs = nil
	if _, err := s.CreateProduct(ctx, create); err == nil {
		t.Fatal("create SKU failure was swallowed")
	}
	if _, ok := s.GetProduct(ctx, create.ProductID); ok || len(s.ListProductSKUs(ctx, create.ProductID)) != 0 {
		t.Fatal("SKU failure left product/SKU behind")
	}
	if _, err := db.Exec(`DROP TRIGGER fail_details_sku`); err != nil {
		t.Fatal(err)
	}
	// Successful changes retain the linked document, product status and extra SKU.
	after, err := s.UpdateMerchantProduct(ctx, input.ProductID, update)
	if err != nil || len(after.Attributes) != 0 || !reflect.DeepEqual(after.NotSuitableFor, before.NotSuitableFor) || after.Status != before.Status {
		t.Fatal("successful update", after, err)
	}
	afterSKUs := s.ListProductSKUs(ctx, input.ProductID)
	if len(afterSKUs) != len(beforeSKUs) {
		t.Fatal("successful update changed SKU count", afterSKUs)
	}
	for i, sku := range afterSKUs {
		if sku.SkuID == "details_extra" && !reflect.DeepEqual(sku, beforeSKUs[i]) {
			t.Fatal("non-default SKU changed", sku)
		}
		if sku.SkuID == "sku_"+input.ProductID && (sku.Price != update.Price || sku.StockQuantity != update.StockQuantity || sku.SkuName != update.Name+" 默认款") {
			t.Fatal("default SKU was not updated", sku)
		}
	}
	d, err := s.MerchantDocument(ctx, "m_001", doc.DocumentID)
	if err != nil || d.ProductID != input.ProductID {
		t.Fatal("successful update changed binding", d, err)
	}
}

func TestProductDetailsConcurrentIndependentUpdatesMySQL(t *testing.T) {
	db := ragtest.Open(t)
	s := NewMySQLStore(db)
	ctx := context.Background()
	input := productDetailsInput(t, `"attributes":[],"suitable_for":[],"not_suitable_for":[]`)
	p, err := s.CreateProduct(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	updates := []domain.ProductUpsertInput{
		productDetailsInput(t, `"attributes":[{"key":"重量","value":"88","unit":"g"}]`),
		productDetailsInput(t, `"suitable_for":["办公"]`),
		productDetailsInput(t, `"not_suitable_for":["有线用户"]`),
		// Old client sends only existing fields alongside detail editors.
		{MerchantID: "m_001", Name: input.Name, Price: input.Price, StockQuantity: input.StockQuantity},
	}
	var wg sync.WaitGroup
	start := make(chan struct{})
	errs := make(chan error, len(updates))
	for _, update := range updates {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, err := s.UpdateMerchantProduct(ctx, p.ProductID, update)
			errs <- err
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	after, ok := s.GetProduct(ctx, p.ProductID)
	if !ok || !reflect.DeepEqual(after.Attributes, *updates[0].Attributes) || !reflect.DeepEqual(after.SuitableFor, *updates[1].SuitableFor) || !reflect.DeepEqual(after.NotSuitableFor, *updates[2].NotSuitableFor) {
		t.Fatalf("concurrent update lost detail fields: %+v", after)
	}
}
