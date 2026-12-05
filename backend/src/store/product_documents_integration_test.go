package store

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/LYP-leo/xzxg-shop/backend/internal/ragtest"
	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
	"github.com/LYP-leo/xzxg-shop/backend/src/rag"
)

func TestProductDocumentLifecycleMySQL(t *testing.T) {
	db := ragtest.Open(t)
	s := NewMySQLStore(db)
	ctx := context.Background()
	if _, err := db.Exec(`INSERT IGNORE INTO merchants(merchant_id,name,description,status) VALUES('m_002','隔离商家','','active')`); err != nil {
		t.Fatal(err)
	}
	product := func(id, merchant string, docs ...string) domain.ProductDetail {
		t.Helper()
		p, err := s.CreateProduct(ctx, domain.ProductUpsertInput{ProductID: id, MerchantID: merchant, Name: id, DocumentIDs: docs, StockQuantity: 7})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	upload := func(title, merchant, productID string) domain.KnowledgeDocument {
		t.Helper()
		d, err := s.CreateMerchantDocument(ctx, domain.KnowledgeDocumentInput{MerchantID: merchant, ProductID: productID, Title: title, DocType: "manual", Content: title + strings.Repeat("资料", 200) + "保修两年，配件仅三个月。"})
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	a := product("assoc_a", "m_001")
	b := product("assoc_b", "m_001")
	other := product("assoc_other", "m_002")
	d1 := upload("A的说明", "m_001", a.ProductID)
	d2 := upload("A的例外", "m_001", a.ProductID)
	dbdoc := upload("B的专属", "m_001", b.ProductID)
	unbound := upload("独立规则", "m_001", "")
	existing := upload("创建前独立资料", "m_001", "")
	c := product("assoc_c", "m_001", existing.DocumentID, existing.DocumentID)
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM knowledge_documents WHERE product_id=?`, c.ProductID).Scan(&count); err != nil || count != 1 {
		t.Fatal("create attach duplicate", count, err)
	}
	for i := 0; i < 2; i++ {
		if _, err := s.BindDocument(ctx, "m_001", d1.DocumentID, a.ProductID, nil); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.BindDocument(ctx, "m_001", unbound.DocumentID, other.ProductID, nil); err != RelationError("product_not_owned") {
		t.Fatal("cross merchant product", err)
	}
	foreign := upload("其他商家资料", "m_002", "")
	if _, err := s.BindDocument(ctx, "m_001", foreign.DocumentID, a.ProductID, nil); err != RelationError("document_not_owned") {
		t.Fatal("cross merchant doc", err)
	}
	if _, err := s.BindDocument(ctx, "m_001", d1.DocumentID, b.ProductID, nil); err != RelationError("document_already_bound") {
		t.Fatal("stole bound doc", err)
	}
	for _, id := range []string{d1.DocumentID, d2.DocumentID, dbdoc.DocumentID, unbound.DocumentID} {
		d, err := s.MerchantDocument(ctx, "m_001", id)
		if err != nil || !strings.Contains(d.Content, "保修两年") || len(d.Chunks) == 0 {
			t.Fatal("full detail", d, err)
		}
	}
	if _, err := s.MerchantDocument(ctx, "m_002", d1.DocumentID); err != RelationError("document_not_found") {
		t.Fatal("detail isolation", err)
	}
	plan := rag.DefaultRetrievalPlan("保修")
	plan.ProductID = a.ProductID
	plan.Recall.Vector.Enabled = false
	result, err := s.SearchKnowledgeByPlan(ctx, plan)
	if err != nil || len(result.Items) != 2 || result.Channels["vector"].Status != "disabled" {
		t.Fatalf("scoped %+v %v", result, err)
	}
	for _, i := range result.Items {
		if i.DocumentID != d1.DocumentID && i.DocumentID != d2.DocumentID {
			t.Fatal("mixed B/unbound", i)
		}
	}
	target := a.ProductID
	for i := 0; i < 2; i++ {
		if _, err := s.BindDocument(ctx, "m_001", d1.DocumentID, "", &target); err != nil {
			t.Fatal(err)
		}
	}
	result, err = s.SearchKnowledgeByPlan(ctx, plan)
	if err != nil || len(result.Items) != 1 || result.Items[0].DocumentID != d2.DocumentID {
		t.Fatal("unbind scope", result, err)
	}
	// Concurrent repeated creation deduplicates under the merchant lock.
	var wg sync.WaitGroup
	ids := make(chan string, 2)
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			d, e := s.CreateMerchantDocument(ctx, domain.KnowledgeDocumentInput{MerchantID: "m_001", ProductID: a.ProductID, Title: "并发资料", Content: "唯一并发正文"})
			ids <- d.DocumentID
			errs <- e
		}()
	}
	wg.Wait()
	close(ids)
	close(errs)
	for e := range errs {
		if e != nil {
			t.Fatal(e)
		}
	}
	first := ""
	for id := range ids {
		if first != "" && id != first {
			t.Fatal("duplicate doc")
		}
		first = id
	}
	// A bound duplicate upload with no new scope preserves its relation; conflicting scope rejects.
	same, err := s.CreateMerchantDocument(ctx, domain.KnowledgeDocumentInput{MerchantID: "m_001", Title: "并发资料", Content: "唯一并发正文"})
	if err != nil || same.ProductID != a.ProductID {
		t.Fatal("dedup lost binding", same, err)
	}
	_, err = s.CreateMerchantDocument(ctx, domain.KnowledgeDocumentInput{MerchantID: "m_001", ProductID: b.ProductID, Title: "并发资料", Content: "唯一并发正文"})
	if err != RelationError("document_already_bound") {
		t.Fatal("dedup stole binding", err)
	}
	// SKU and updates continue to work, without changing other SKU identifiers.
	p, err := s.UpdateMerchantProduct(ctx, a.ProductID, domain.ProductUpsertInput{MerchantID: "m_001", Name: "已编辑", StockQuantity: 9})
	if err != nil || p.StockQuantity != 9 {
		t.Fatal("edit", p, err)
	}
	if err = db.QueryRow(`SELECT stock_quantity FROM product_skus WHERE sku_id=?`, "sku_"+a.ProductID).Scan(&count); err != nil || count != 9 {
		t.Fatal("sku", count, err)
	}
	empty := product("assoc_empty", "m_001")
	plan.ProductID = empty.ProductID
	result, err = s.SearchKnowledgeByPlan(ctx, plan)
	if err != nil || result.ExecutionStatus != "ok" || result.Channels["scope"].Code != "no_associated_documents" {
		t.Fatal("healthy no docs", result, err)
	}
	plan.ProductID = "does_not_exist"
	result, err = s.SearchKnowledgeByPlan(ctx, plan)
	if err == nil || result.ExecutionStatus != "error" || result.Channels["scope"].Code != "product_not_found" {
		t.Fatal("missing product", result, err)
	}
	// Retire A: keep relation, but do not silently generalize its documents.
	if _, ok := s.UpdateProductStatus(ctx, "m_001", a.ProductID, "inactive"); !ok {
		t.Fatal("retire")
	}
	plan.ProductID = a.ProductID
	result, err = s.SearchKnowledgeByPlan(ctx, plan)
	if err == nil || result.Channels["scope"].Code != "product_unavailable" {
		t.Fatal("inactive scope", result, err)
	}
	plan.ProductID = ""
	result, err = s.SearchKnowledgeByPlan(ctx, plan)
	if err != nil {
		t.Fatal(err)
	}
	for _, i := range result.Items {
		if i.DocumentID == d2.DocumentID {
			t.Fatal("inactive evidence leak")
		}
	}
	d, err := s.MerchantDocument(ctx, "m_001", d2.DocumentID)
	if err != nil || d.ProductID != a.ProductID {
		t.Fatal("retained relationship", d, err)
	}
	// Same rule for deletion; the document is never physically deleted.
	s.UpdateProductStatus(ctx, "m_001", a.ProductID, "deleted")
	d, err = s.MerchantDocument(ctx, "m_001", d2.DocumentID)
	if err != nil || d.ProductStatus != "deleted" {
		t.Fatal("delete retained", d, err)
	}
}
func TestProductDocumentAtomicRollbackMySQL(t *testing.T) {
	db := ragtest.Open(t)
	s := NewMySQLStore(db)
	ctx := context.Background()
	d, err := s.CreateMerchantDocument(ctx, domain.KnowledgeDocumentInput{MerchantID: "m_001", Title: "待绑定", Content: "不要部分保存"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.CreateProduct(ctx, domain.ProductUpsertInput{ProductID: "rollback_product", MerchantID: "m_001", Name: "关联失败应回滚", DocumentIDs: []string{d.DocumentID, "missing"}})
	if err == nil {
		t.Fatal("missing doc accepted")
	}
	for _, table := range []string{"products", "product_skus"} {
		var n int
		if err = db.QueryRow("SELECT COUNT(*) FROM " + table + " WHERE product_id='rollback_product'").Scan(&n); err != nil || n != 0 {
			t.Fatal("partial product/sku", table, n, err)
		}
	}
	actual, err := s.MerchantDocument(ctx, "m_001", d.DocumentID)
	if err != nil || actual.ProductID != "" {
		t.Fatal("partial link")
	}
	if _, err = db.Exec(`CREATE TRIGGER fail_sku BEFORE INSERT ON product_skus FOR EACH ROW SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT='isolated failure'`); err != nil {
		t.Fatal(err)
	}
	_, err = s.CreateProduct(ctx, domain.ProductUpsertInput{ProductID: "sku_fail", MerchantID: "m_001", Name: "SKU失败回滚"})
	if err == nil {
		t.Fatal("SKU failure swallowed")
	}
	if _, ok := s.GetProduct(ctx, "sku_fail"); ok {
		t.Fatal("product persisted despite SKU failure")
	}
	if _, err = db.Exec(`CREATE TRIGGER fail_chunk BEFORE INSERT ON knowledge_chunks FOR EACH ROW SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT='isolated failure'`); err != nil {
		t.Fatal(err)
	}
	_, err = s.CreateMerchantDocument(ctx, domain.KnowledgeDocumentInput{MerchantID: "m_001", Title: "片段失败回滚", Content: "失败唯一文本"})
	if err == nil {
		t.Fatal("chunk failure swallowed")
	}
	var n int
	if err = db.QueryRow(`SELECT COUNT(*) FROM knowledge_documents WHERE title='片段失败回滚'`).Scan(&n); err != nil || n != 0 {
		t.Fatal("partial document", n, err)
	}
	db.Close()
	plan := rag.DefaultRetrievalPlan("回滚")
	plan.ProductID = "whatever"
	r, err := s.SearchKnowledgeByPlan(ctx, plan)
	if err == nil || r.Channels["scope"].Code != "scope_query_failed" {
		t.Fatal("scope db fault", r, err)
	}
}
func TestProductLinkMigrationAndReliableBackfillMySQL(t *testing.T) {
	db := ragtest.Open(t)
	s := NewMySQLStore(db)
	ctx := context.Background()
	if _, err := db.Exec(`ALTER TABLE knowledge_documents DROP INDEX idx_knowledge_documents_product,DROP COLUMN product_id`); err != nil {
		t.Fatal(err)
	}
	ragtest.ApplyMigration(t, db, "003_product_documents.sql")
	ragtest.ApplyMigration(t, db, "003_product_documents.sql")
	if err := s.MigrateProductDocuments(ctx); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"p_001_doc_marketing", "unreliable_doc_faq_01", "same_title_upload"} {
		if _, err := db.Exec(`INSERT INTO knowledge_documents(document_id,merchant_id,title,doc_type,content,status,chunk_count) VALUES(?,'m_001','相同标题','manual','可靠正文','indexed',1)`, id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`INSERT INTO knowledge_chunks(chunk_id,title,snippet,source,sort_order) VALUES('p_001_ck_marketing','相同标题','可靠正文','p_001',10)`); err != nil {
		t.Fatal(err)
	}
	dry, err := s.BackfillProductDocumentLinks(ctx, true, 100, "")
	if err != nil || dry.Linked != 1 || dry.Skipped != 2 {
		t.Fatal(dry, err)
	}
	var n int
	db.QueryRow(`SELECT COUNT(*) FROM knowledge_documents WHERE product_id IS NOT NULL`).Scan(&n)
	if n != 0 {
		t.Fatal("dry mutated")
	}
	applied, err := s.BackfillProductDocumentLinks(ctx, false, 100, "", true)
	if err != nil || applied.Linked != 1 {
		t.Fatal(applied, err)
	}
	repeat, err := s.BackfillProductDocumentLinks(ctx, false, 100, "", true)
	if err != nil || repeat.Linked != 0 {
		t.Fatal(repeat, err)
	}
	result, err := s.SearchKnowledgeByPlan(ctx, func() rag.RetrievalPlan {
		p := rag.DefaultRetrievalPlan("可靠正文")
		p.ProductID = "p_001"
		return p
	}())
	if err != nil || len(result.Items) != 1 || result.Items[0].DocumentID != "p_001_doc_marketing" {
		t.Fatal("backfilled scope", result, err)
	}
}

func TestExplicitScopeFiltersVectorHydrationMySQL(t *testing.T) {
	db := ragtest.Open(t)
	s := NewMySQLStore(db)
	ctx := context.Background()
	for _, id := range []string{"vector_a", "vector_b"} {
		if _, err := s.CreateProduct(ctx, domain.ProductUpsertInput{ProductID: id, MerchantID: "m_001", Name: id}); err != nil {
			t.Fatal(err)
		}
	}
	expected := ""
	hits := []rag.SearchHit{}
	for _, id := range []string{"vector_a", "vector_b", ""} {
		d, err := s.CreateMerchantDocument(ctx, domain.KnowledgeDocumentInput{MerchantID: "m_001", ProductID: id, Title: id + "资料", Content: id + "保修范围正文"})
		if err != nil {
			t.Fatal(err)
		}
		doc, err := s.MerchantDocument(ctx, "m_001", d.DocumentID)
		if err != nil {
			t.Fatal(err)
		}
		hits = append(hits, rag.SearchHit{ID: doc.Chunks[0].ChunkID})
		if id == "vector_a" {
			expected = d.DocumentID
		}
	}
	vector := &knowledgeFakeVector{configured: true, ready: true, hits: hits}
	plan := rag.DefaultRetrievalPlan("保修范围")
	plan.ProductID = "vector_a"
	plan.Recall.Keyword.Enabled = false
	plan.Recall.Vector.Enabled = true
	r, err := s.searchKnowledgeByPlan(ctx, plan, vector)
	if err != nil || len(r.Items) != 1 || r.Items[0].DocumentID != expected || r.Channels["hydrate"].Status != "ok" {
		t.Fatal(r, err)
	}
	t.Log("Fake vector hits only: verifies scoped hydration compatibility; does not prove real vector recall.")
}
