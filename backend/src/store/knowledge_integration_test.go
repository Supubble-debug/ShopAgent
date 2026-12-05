package store

import (
	"context"
	"strings"
	"testing"

	"github.com/LYP-leo/xzxg-shop/backend/internal/ragtest"
	"github.com/LYP-leo/xzxg-shop/backend/src/rag"
)

func TestKnowledgeIncrementalMigrationAndBackfillMySQL(t *testing.T) {
	db := ragtest.Open(t)
	s := NewMySQLStore(db)
	ctx := context.Background()
	if _, err := db.Exec("ALTER TABLE knowledge_chunks DROP COLUMN content, DROP COLUMN document_id, DROP COLUMN chunk_index, DROP COLUMN content_origin"); err != nil {
		t.Fatal(err)
	}
	full := strings.Repeat("旧", 399) + "整鞋保修两年，鞋带仅保修三个月" + strings.Repeat("文", 184)
	for _, d := range []struct{ id, title, content string }{
		{"a_good", "历史上传", full}, {"z_bad", "无法匹配", "新版拆分内容"},
		{"p_001_doc_marketing", "商品说明", full}, {"p_001_doc_faq_01", "商品问答", "整鞋保修两年，鞋带仅保修三个月"},
	} {
		if _, err := db.Exec(`INSERT INTO knowledge_documents (document_id,merchant_id,title,doc_type,content,status,chunk_count) VALUES (?,'m_001',?,'manual',?,'indexed',1)`, d.id, d.title, d.content); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct{ id, title, preview, source string }{
		{"old_upload", "历史上传", rag.Snippet(full, 160), "a_good"},
		{"old_bad", "无法匹配", "旧版预览不同", "z_bad"},
		{"p_001_ck_marketing", "商品说明", full, "p_001"},
		{"p_001_ck_faq_01", "商品问答", "整鞋保修两年，鞋带仅保修三个月", "p_001"},
		{"p_001_ck_review_01", "用户评价", "小明，评分 5：" + full, "p_001"},
	} {
		if _, err := db.Exec(`INSERT INTO knowledge_chunks (chunk_id,title,snippet,source,sort_order) VALUES (?,?,?,?,10)`, c.id, c.title, c.preview, c.source); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 2; i++ {
		if err := s.MigrateKnowledgeEvidence(ctx); err != nil {
			t.Fatal(err)
		}
	}
	// Verify the standalone SQL upgrade against the same legacy schema, twice.
	if _, err := db.Exec("ALTER TABLE knowledge_chunks DROP COLUMN content, DROP COLUMN document_id, DROP COLUMN chunk_index, DROP COLUMN content_origin"); err != nil {
		t.Fatal(err)
	}
	ragtest.ApplyMigration(t, db, "002_knowledge_evidence.sql")
	ragtest.ApplyMigration(t, db, "002_knowledge_evidence.sql")
	var original string
	if err := db.QueryRow("SELECT snippet FROM knowledge_chunks WHERE chunk_id='old_upload'").Scan(&original); err != nil || original != rag.Snippet(full, 160) {
		t.Fatal("incremental migration changed preview")
	}
	old, err := s.SearchKnowledgeByPlan(ctx, rag.DefaultRetrievalPlan("历史上传"))
	if err != nil || len(old.Items) != 1 || old.Items[0].ContentOrigin != "legacy_snippet" || old.Items[0].Content != original {
		t.Fatalf("legacy fallback: %+v %v", old, err)
	}
	dry, err := s.BackfillKnowledge(ctx, KnowledgeBackfillOptions{DryRun: true, Limit: 100})
	if err != nil || dry.Recovered != 1 || dry.ProductRecovered != 3 || dry.Unmatched != 1 {
		t.Fatalf("dry run %+v %v", dry, err)
	}
	var n int
	if err := db.QueryRow("SELECT COUNT(*) FROM knowledge_chunks WHERE content IS NOT NULL").Scan(&n); err != nil || n != 0 {
		t.Fatal("dry-run mutated data")
	}
	applied, err := s.BackfillKnowledge(ctx, KnowledgeBackfillOptions{Limit: 100})
	if err != nil || applied.Recovered != 1 || applied.ProductRecovered != 3 || applied.Unmatched != 1 {
		t.Fatalf("backfill %+v %v", applied, err)
	}
	repeated, err := s.BackfillKnowledge(ctx, KnowledgeBackfillOptions{Limit: 100})
	if err != nil || repeated.Recovered != 0 || repeated.ProductRecovered != 0 || repeated.Unchanged != 4 {
		t.Fatalf("repeat %+v %v", repeated, err)
	}
	if err := db.QueryRow("SELECT COUNT(*) FROM knowledge_chunks").Scan(&n); err != nil || n != 5 {
		t.Fatal("backfill duplicated chunk IDs")
	}
	var restored, docID, source, origin string
	var index int
	if err := db.QueryRow("SELECT content, document_id, chunk_index FROM knowledge_chunks WHERE chunk_id='old_upload'").Scan(&restored, &docID, &index); err != nil || restored != full || docID != "a_good" || index != 0 {
		t.Fatal("upload restoration/association failed")
	}
	if err := db.QueryRow("SELECT content, source, document_id, content_origin FROM knowledge_chunks WHERE chunk_id='p_001_ck_review_01'").Scan(&restored, &source, &docID, &origin); err != nil || source != "p_001" || docID != "p_001_doc_review_01" || origin != "product_import_snippet" {
		t.Fatal("product review provenance failed")
	}
	found := false
	for _, row := range s.knowledgeVectorRows(ctx) {
		if row["chunk_id"] == "old_upload" {
			found = strings.Contains(row["search_text"].(string), "鞋带仅保修三个月")
		}
	}
	if !found {
		t.Fatal("future vector build still uses preview")
	}
	page, err := s.BackfillKnowledge(ctx, KnowledgeBackfillOptions{DryRun: true, Limit: 1})
	if err != nil || page.Documents != 1 || page.LastDocument != "a_good" {
		t.Fatalf("first batch: %+v %v", page, err)
	}
	page, err = s.BackfillKnowledge(ctx, KnowledgeBackfillOptions{DryRun: true, Limit: 1, AfterDocument: page.LastDocument, AfterChunk: page.LastChunk})
	if err != nil || page.LastDocument != "z_bad" {
		t.Fatalf("cursor: %+v %v", page, err)
	}
	t.Logf("dry_run=%+v applied=%+v repeated=%+v chunk_count=%d", dry, applied, repeated, n)
}
