package store

import (
	"context"
	"github.com/LYP-leo/xzxg-shop/backend/internal/ragtest"
	"github.com/LYP-leo/xzxg-shop/backend/src/rag"
	"sync"
	"testing"
)

func TestTargetedKnowledgeRepairMySQL(t *testing.T) {
	db := ragtest.Open(t)
	s := NewMySQLStore(db)
	ctx := context.Background()
	_, err := db.Exec(`INSERT INTO knowledge_documents(document_id,merchant_id,title,doc_type,content,status,chunk_count) VALUES('legacy','m_001','旧资料','manual','型号为PX，容量三百毫升。','indexed',9)`)
	if err != nil {
		t.Fatal(err)
	}
	batch, err := s.BackfillKnowledge(ctx, KnowledgeBackfillOptions{DryRun: true})
	if err != nil || batch.Documents != 0 {
		t.Fatal(batch, err)
	}
	dry, err := s.RepairKnowledgeDocument(ctx, "legacy", "", false)
	if err != nil || dry.Status != "zero_chunks" || len(dry.Planned) != 1 {
		t.Fatal(dry, err)
	}
	var n int
	db.QueryRow(`SELECT COUNT(*) FROM knowledge_chunks`).Scan(&n)
	if n != 0 {
		t.Fatal("dry wrote")
	}
	if _, err = s.RepairKnowledgeDocument(ctx, "legacy", "wrong", true); err == nil {
		t.Fatal("hash guard missing")
	}
	var wg sync.WaitGroup
	fail := make(chan error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); _, e := s.RepairKnowledgeDocument(ctx, "legacy", dry.SHA256, true); fail <- e }()
	}
	wg.Wait()
	close(fail)
	for e := range fail {
		if e != nil {
			t.Fatal(e)
		}
	}
	again, err := s.RepairKnowledgeDocument(ctx, "legacy", dry.SHA256, true)
	if err != nil || again.Status != "unchanged" || again.Before[0].ID != dry.Planned[0].ID {
		t.Fatal(again, err)
	}
	db.QueryRow(`SELECT COUNT(*) FROM knowledge_chunks`).Scan(&n)
	if n != 1 {
		t.Fatal("duplicate", n)
	}
	db.QueryRow(`SELECT chunk_count FROM knowledge_documents WHERE document_id='legacy'`).Scan(&n)
	if n != 1 {
		t.Fatal("count", n)
	}
	result, err := s.SearchKnowledgeByPlan(ctx, rag.DefaultRetrievalPlan("PX"))
	if err != nil || len(result.Items) != 1 || result.Items[0].DocumentID != "legacy" || result.Items[0].Content != dry.Content {
		t.Fatal(result, err)
	}
	// Missing association with explicit document source is repaired without changing ID/source.
	db.Exec(`UPDATE knowledge_chunks SET document_id=NULL,chunk_index=NULL WHERE source='legacy'`)
	fixed, err := s.RepairKnowledgeDocument(ctx, "legacy", dry.SHA256, true)
	if err != nil || fixed.Status != "repaired" || fixed.Planned[0].ID != again.Before[0].ID {
		t.Fatal(fixed, err)
	}
	db.Exec(`UPDATE knowledge_chunks SET source='unknown' WHERE document_id='legacy'`)
	if _, err = s.RepairKnowledgeDocument(ctx, "legacy", dry.SHA256, true); err == nil {
		t.Fatal("unreliable source accepted")
	}
	db.Exec(`UPDATE knowledge_chunks SET document_id=NULL WHERE source='unknown'`)
	report, err := s.RepairKnowledgeDocument(ctx, "legacy", dry.SHA256, true)
	if err == nil || report.Status != "unreliable_orphan_provenance" {
		t.Fatal(report, err)
	}
}
func TestTargetedRepairRollbackMySQL(t *testing.T) {
	db := ragtest.Open(t)
	s := NewMySQLStore(db)
	ctx := context.Background()
	db.Exec(`INSERT INTO knowledge_documents(document_id,merchant_id,title,doc_type,content,status,chunk_count) VALUES('zero','m_001','故障资料','manual','唯一故障文本','indexed',7)`)
	d, err := s.RepairKnowledgeDocument(ctx, "zero", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`CREATE TRIGGER reject_doc_update BEFORE UPDATE ON knowledge_documents FOR EACH ROW SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT='isolated fault'`); err != nil {
		t.Fatal(err)
	}
	if _, err = s.RepairKnowledgeDocument(ctx, "zero", d.SHA256, true); err == nil {
		t.Fatal("write error swallowed")
	}
	var n int
	db.QueryRow(`SELECT COUNT(*) FROM knowledge_chunks`).Scan(&n)
	if n != 0 {
		t.Fatal("partial write")
	}
	db.Exec(`UPDATE knowledge_documents SET content='changed' WHERE document_id='zero'`) // trigger rejects: remove then change
	db.Exec(`DROP TRIGGER reject_doc_update`)
	db.Exec(`UPDATE knowledge_documents SET content='changed' WHERE document_id='zero'`)
	if _, err = s.RepairKnowledgeDocument(ctx, "zero", d.SHA256, true); err == nil {
		t.Fatal("changed text accepted")
	}
}

func TestExplicitSeedProvenanceRepairMySQL(t *testing.T) {
	db := ragtest.Open(t)
	s := NewMySQLStore(db)
	ctx := context.Background()
	db.Exec(`INSERT INTO knowledge_documents(document_id,merchant_id,title,doc_type,content,status,chunk_count) VALUES('seed_doc','m_001','种子资料','manual','种子完整正文','indexed',1)`)
	db.Exec(`INSERT INTO knowledge_chunks(chunk_id,title,snippet,source,sort_order) VALUES('seed_chunk','旧片段标题','种子完整正文','mysql_seed',10)`)
	dry, e := s.RepairKnowledgeDocument(ctx, "seed_doc", "", false)
	if e == nil || dry.Status != "unreliable_orphan_provenance" {
		t.Fatal(dry, e)
	}
	proof := DocumentRepairChunk{ID: "seed_chunk", Source: "mysql_seed", Title: "旧片段标题"}
	plan, e := s.RepairKnowledgeDocument(ctx, "seed_doc", "", false, proof)
	if e != nil || plan.Planned[0].Source != "mysql_seed" {
		t.Fatal(plan, e)
	}
	for i := 0; i < 2; i++ {
		r, e := s.RepairKnowledgeDocument(ctx, "seed_doc", plan.SHA256, true, proof)
		if e != nil || r.Planned[0].ID != "seed_chunk" {
			t.Fatal(r, e)
		}
	}
	var n int
	db.QueryRow(`SELECT COUNT(*) FROM knowledge_chunks`).Scan(&n)
	if n != 1 {
		t.Fatal(n)
	}
}
