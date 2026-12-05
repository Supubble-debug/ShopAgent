package main

import (
	"context"
	"strings"
	"testing"

	"github.com/LYP-leo/xzxg-shop/backend/internal/ragtest"
	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
	"github.com/LYP-leo/xzxg-shop/backend/src/store"
)

func knowledgeFixture() datasetProduct {
	return datasetProduct{ProductID: "p_test_import", Title: "测试鞋", RAGKnowledge: datasetRAGData{
		MarketingDescription: strings.Repeat("外", 399) + "整鞋保修两年，鞋带仅保修三个月" + strings.Repeat("观", 180),
		OfficialFAQ:          []datasetFAQ{{Question: "保修多久", Answer: "整鞋保修两年，鞋带仅保修三个月"}},
		UserReviews:          []datasetReview{{Nickname: "小明", Rating: 5, Content: strings.Repeat("评", 450)}},
	}}
}
func TestBuildKnowledgeFullContentAndAssociation(t *testing.T) {
	product := knowledgeFixture()
	docs, chunks := buildKnowledge(product)
	if len(docs) != 3 || len(chunks) != 3 {
		t.Fatal("missing marketing, FAQ or review document")
	}
	for i, c := range chunks {
		if docs[i].ProductID != product.ProductID || c.Source != product.ProductID || c.DocumentID != docs[i].DocumentID || c.Content == "" || c.ChunkIndex != 0 || len([]rune(c.Snippet)) > 160 {
			t.Fatalf("bad import row %+v", c)
		}
	}
	if !strings.Contains(chunks[0].Content, "鞋带仅保修三个月") || strings.Contains(chunks[0].Snippet, "鞋带") {
		t.Fatal("import lost full text")
	}
}
func TestImportKnowledgeUpsertMySQL(t *testing.T) {
	db := ragtest.Open(t)
	ctx := context.Background()
	if _, err := db.Exec(`INSERT INTO merchants(merchant_id,name,description,status) VALUES('m_dataset_001','隔离导入商家','','active')`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.NewMySQLStore(db).CreateProduct(ctx, domain.ProductUpsertInput{ProductID: "p_test_import", MerchantID: "m_dataset_001", Name: "测试鞋"}); err != nil {
		t.Fatal(err)
	}
	docs, chunks := buildKnowledge(knowledgeFixture())
	for repeat := 0; repeat < 2; repeat++ {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range docs {
			if err := upsertDocument(ctx, tx, d); err != nil {
				tx.Rollback()
				t.Fatal(err)
			}
		}
		for i, c := range chunks {
			if err := upsertChunk(ctx, tx, c, i*10); err != nil {
				tx.Rollback()
				t.Fatal(err)
			}
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	var count int
	if err := db.QueryRow("SELECT COUNT(*) FROM knowledge_chunks").Scan(&count); err != nil || count != 3 {
		t.Fatal("repeat import duplicates chunks")
	}
	for _, c := range chunks {
		var content, preview, source, doc string
		if err := db.QueryRow("SELECT content,snippet,source,document_id FROM knowledge_chunks WHERE chunk_id=?", c.ChunkID).Scan(&content, &preview, &source, &doc); err != nil || content != c.Content || preview != c.Snippet || source != c.Source || doc != c.DocumentID {
			t.Fatalf("import persistence mismatch %v", err)
		}
	}
}

func TestImportedDocumentBindingRejectsConflictMySQL(t *testing.T) {
	db := ragtest.Open(t)
	ctx := context.Background()
	if _, err := db.Exec(`INSERT INTO merchants(merchant_id,name,description,status) VALUES('m_dataset_001','隔离导入商家','','active')`); err != nil {
		t.Fatal(err)
	}
	s := store.NewMySQLStore(db)
	for _, id := range []string{"p_test_import", "p_another_import"} {
		if _, err := s.CreateProduct(ctx, domain.ProductUpsertInput{ProductID: id, MerchantID: "m_dataset_001", Name: id}); err != nil {
			t.Fatal(err)
		}
	}
	docs, _ := buildKnowledge(knowledgeFixture())
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = upsertDocument(ctx, tx, docs[0]); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	var bound string
	if err = db.QueryRow(`SELECT product_id FROM knowledge_documents WHERE document_id=?`, docs[0].DocumentID).Scan(&bound); err != nil || bound != "p_test_import" {
		t.Fatal("import binding not persisted", bound, err)
	}
	row := docs[0]
	row.ProductID = "p_another_import"
	tx, err = db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = upsertDocument(ctx, tx, row); err == nil {
		tx.Rollback()
		t.Fatal("import stole existing document")
	}
	tx.Rollback()
	if err = db.QueryRow(`SELECT product_id FROM knowledge_documents WHERE document_id=?`, docs[0].DocumentID).Scan(&bound); err != nil || bound != "p_test_import" {
		t.Fatal("conflict changed binding", bound, err)
	}
}
