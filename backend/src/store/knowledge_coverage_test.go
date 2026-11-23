package store

import (
	"context"
	"fmt"
	"github.com/LYP-leo/xzxg-shop/backend/internal/contexttest"
	"github.com/LYP-leo/xzxg-shop/backend/internal/ragtest"
	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
	"github.com/LYP-leo/xzxg-shop/backend/src/rag"
	"strings"
	"testing"
)

func coverageLegacyFixture(t *testing.T) (*MySQLStore, string) {
	t.Helper()
	db := ragtest.Open(t)
	s := NewMySQLStore(db)
	id := "p_coverage_z9"
	if _, err := s.CreateProduct(t.Context(), domain.ProductUpsertInput{ProductID: id, MerchantID: "m_001", Name: "Acme Studio Z9 Pro 芯片电脑", Brand: "Acme", StockQuantity: 10}); err != nil {
		t.Fatal(err)
	}
	title, body := "Studio Z9 Pro 说明", "Z9 Pro 芯片配备带宽说明；营销资料，不能证明同条件性能差异。"
	if _, err := db.Exec(`INSERT INTO knowledge_documents(document_id,merchant_id,title,doc_type,content,status,chunk_count) VALUES(?,'m_001',?,'faq',?,'indexed',1)`, id+"_doc_faq_01", title, body); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO knowledge_chunks(chunk_id,title,snippet,source,sort_order) VALUES(?,?,?,?,50)`, id+"_ck_faq_01", title, body, id); err != nil {
		t.Fatal(err)
	}
	return s, id
}
func TestKnowledgeCoverageLegacyWithPartialBindingMySQL(t *testing.T) {
	for _, bound := range []bool{false, true} {
		t.Run(fmt.Sprint(bound), func(t *testing.T) {
			s, id := coverageLegacyFixture(t)
			if bound {
				if _, err := s.CreateMerchantDocument(t.Context(), domain.KnowledgeDocumentInput{MerchantID: "m_001", ProductID: id, Title: "清洁说明", Content: "只用干布清洁外壳。"}); err != nil {
					t.Fatal(err)
				}
			}
			plan := rag.DefaultRetrievalPlan("Z9 Pro 芯片带宽")
			plan.ProductID = id
			plan.Coverage.LegacyCompat = true
			plan.Recall.Vector.Enabled = false
			result, err := s.SearchKnowledgeByPlan(t.Context(), plan)
			found := false
			for _, c := range result.Items {
				if c.ChunkID == id+"_ck_faq_01" {
					found = true
				}
			}
			if err != nil || !found {
				t.Fatalf("trusted old chunk missing with bound=%t: %+v %v", bound, result, err)
			}
		})
	}
}
func TestKnowledgeCoverageIdentityBeforeCandidateLimitMySQL(t *testing.T) {
	s, _ := coverageLegacyFixture(t)
	for i := 0; i < 8; i++ {
		if _, err := s.db.Exec(`INSERT INTO knowledge_chunks(chunk_id,title,snippet,source,sort_order) VALUES(?,?,?,'legacy_unknown',?)`, fmt.Sprintf("noise_%d", i), "Ultra Pro 跑鞋或手机", strings.Repeat("Pro 舒适体验 ", 10), i); err != nil {
			t.Fatal(err)
		}
	}
	plan := rag.DefaultRetrievalPlan("Z9 Pro 核心带宽")
	plan.Recall.Vector.Enabled = false
	plan.Recall.Keyword.TopN = 3
	plan.Rerank.TopK = 2
	result, err := s.SearchKnowledgeByPlan(context.Background(), plan)
	if err != nil || len(result.Items) == 0 {
		t.Fatal(result, err)
	}
	for _, c := range result.Items {
		if strings.HasPrefix(c.ChunkID, "noise_") {
			t.Fatal("generic Pro crowded out actual generation", result)
		}
	}
}

func TestKnowledgeCoverageDiscoverySafetyAndBudgetsMySQL(t *testing.T) {
	s, id := coverageLegacyFixture(t)
	ctx := t.Context()
	// A bound marketing paragraph is not complete coverage of a quantitative query.
	if _, err := s.CreateMerchantDocument(ctx, domain.KnowledgeDocumentInput{MerchantID: "m_001", ProductID: id, Title: "机身营销", DocType: "product_detail", Content: "轻薄高性能电脑"}); err != nil {
		t.Fatal(err)
	}
	good, err := s.CreateMerchantDocument(ctx, domain.KnowledgeDocumentInput{MerchantID: "m_001", Title: "独立芯片资料", DocType: "manual", Content: "Z9 Pro 芯片的存储通道说明；没有同条件跑分。", Metadata: map[string]any{"applicability": map[string]any{"models": []string{"Studio"}, "chips": []string{"Z9 Pro"}}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []map[string]any{
		{"models": []string{"OtherPhone"}, "chips": []string{"Z9 Pro"}},
		{"models": []string{"Studio"}, "chips": []string{"Z8 Pro"}},
		{"models": []string{"Acme"}},
	} {
		if _, err = s.CreateMerchantDocument(ctx, domain.KnowledgeDocumentInput{MerchantID: "m_001", Title: "Z9 Pro 同品牌干扰", Content: fmt.Sprint(m) + " Z9 Pro 不可靠参数", Metadata: map[string]any{"applicability": m}}); err != nil {
			t.Fatal(err)
		}
	}
	unknown, _ := s.CreateMerchantDocument(ctx, domain.KnowledgeDocumentInput{MerchantID: "m_001", Title: "Z9 Pro 相似标题", Content: "仅仅同名，未声明适用型号。"})
	plan := rag.DefaultRetrievalPlan("Z9 Pro 核心数和带宽")
	plan.ProductID = id
	plan.Coverage.LegacyCompat = true
	plan.Rerank.TopK = 8
	plan.Recall.Vector.Enabled = false
	r, err := s.SearchKnowledgeByPlan(ctx, plan)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, c := range r.Items {
		if c.DocumentID == good.DocumentID {
			found = true
			if c.EvidencePath != "unbound_discovery" || c.Authority != "unverified_source" {
				t.Fatal(c)
			}
		}
		if c.DocumentID == unknown.DocumentID || strings.Contains(c.Content, "不可靠参数") {
			t.Fatal("unverified applicability admitted", c)
		}
	}
	if !found || r.Coverage == nil || r.Coverage.Queries > r.Coverage.MaxQueries || r.Coverage.BodyChars > r.Coverage.MaxBodyChars || r.Coverage.Sufficiency != "unverified" {
		t.Fatal(r)
	}
	// Explicit source never widens to the independently discovered material.
	explicit := plan
	explicit.DocumentID = good.DocumentID
	explicit.ProductID = ""
	explicit.Query = "Z9 Pro"
	only, err := s.SearchKnowledgeByPlan(ctx, explicit)
	if err != nil || len(only.Items) != 1 || only.Items[0].DocumentID != good.DocumentID {
		t.Fatal(only, err)
	}
	// Low caller budget is a partial business result, not a technical failure.
	plan.Coverage = rag.CoveragePlan{MaxQueries: 2, MaxCandidates: 3, MaxBodyChars: 30, TimeoutMS: 500}
	limited, err := s.SearchKnowledgeByPlan(ctx, plan)
	if err != nil || !limited.Coverage.Partial || limited.Coverage.Queries > 2 || limited.Coverage.BodyChars > 30 {
		t.Fatal(limited, err)
	}
	contexttest.Write(t, map[string]any{"validation_kind": "isolated_mysql_synthetic_catalog_and_declared_applicability", "lookup": r, "explicit_document": only, "limited": limited})
}

func TestKnowledgeCoverageUnbindConflictAndBackfillMySQL(t *testing.T) {
	for _, mode := range []string{"detached", "deleted_document", "inactive_product", "owner_conflict", "other_binding", "explicit_other_document", "unknown_source", "missing_document"} {
		t.Run(mode, func(t *testing.T) {
			s, id := coverageLegacyFixture(t)
			ctx := t.Context()
			doc := id + "_doc_faq_01"
			chunk := id + "_ck_faq_01"
			switch mode {
			case "detached":
				_, e := s.BindDocument(ctx, "m_001", doc, id, nil)
				if e != nil {
					t.Fatal(e)
				}
				_, e = s.BindDocument(ctx, "m_001", doc, "", &id)
				if e != nil {
					t.Fatal(e)
				}
			case "deleted_document":
				s.db.Exec(`UPDATE knowledge_documents SET status='deleted' WHERE document_id=?`, doc)
			case "inactive_product":
				s.db.Exec(`UPDATE products SET status='inactive' WHERE product_id=?`, id)
			case "owner_conflict":
				s.db.Exec(`UPDATE knowledge_documents SET merchant_id='different_owner' WHERE document_id=?`, doc)
			case "other_binding":
				s.db.Exec(`UPDATE knowledge_documents SET product_id='p_001' WHERE document_id=?`, doc)
			case "explicit_other_document":
				s.db.Exec(`UPDATE knowledge_chunks SET document_id='different_explicit_document' WHERE chunk_id=?`, chunk)
			case "unknown_source":
				s.db.Exec(`UPDATE knowledge_chunks SET source='not_a_product' WHERE chunk_id=?`, chunk)
			case "missing_document":
				s.db.Exec(`DELETE FROM knowledge_documents WHERE document_id=?`, doc)
			}
			plan := rag.DefaultRetrievalPlan("Z9 Pro")
			plan.ProductID = id
			plan.Coverage.LegacyCompat = true
			got, e := s.SearchKnowledgeByPlan(ctx, plan)
			if mode == "inactive_product" {
				if e == nil || got.ExecutionStatus != "error" {
					t.Fatal(got, e)
				}
			} else if e != nil || len(got.Items) != 0 {
				t.Fatal("compatibility bypassed exclusion", got, e)
			}
			report, e := s.AuditProductKnowledgeLinks(ctx, true, 100, "")
			if e != nil {
				t.Fatal(e)
			}
			for _, v := range report.Items {
				if v.ChunkID == chunk && (v.Status == "recoverable" || v.Status == "restored") {
					t.Fatal(report)
				}
			}
			// The older entry point must also never resurrect a known detached relation.
			if mode == "detached" {
				applied, e := s.BackfillProductDocumentLinks(ctx, false, 100, "")
				if e != nil || applied.Linked != 0 {
					t.Fatal(applied, e)
				}
			}
			contexttest.Write(t, map[string]any{"validation_kind": "isolated_mysql_exclusion_and_dry_run", "mode": mode, "retrieval": got, "audit": report})
		})
	}
}
func TestKnowledgeCoverageAuditIdempotenceConcurrencyAndStableReferencesMySQL(t *testing.T) {
	s, id := coverageLegacyFixture(t)
	ctx := t.Context()
	chunk := id + "_ck_faq_01"
	dry, e := s.AuditProductKnowledgeLinks(ctx, true, 100, "")
	if e != nil || dry.Counts["recoverable"] != 1 {
		t.Fatal(dry, e)
	}
	unreviewed, e := s.AuditProductKnowledgeLinks(ctx, false, 100, "")
	if e != nil || unreviewed.Counts["state_review_required"] != 1 {
		t.Fatal(unreviewed, e)
	}
	var n int
	s.db.QueryRow(`SELECT COUNT(*) FROM knowledge_chunks WHERE document_id IS NOT NULL`).Scan(&n)
	if n != 0 {
		t.Fatal("dry run mutated", n)
	}
	for _, q := range []string{`CREATE TABLE coverage_write_audit(n INT NOT NULL)`, `INSERT INTO coverage_write_audit VALUES(0)`, `CREATE TRIGGER coverage_chunk_write AFTER UPDATE ON knowledge_chunks FOR EACH ROW UPDATE coverage_write_audit SET n=n+1`, `CREATE TRIGGER coverage_document_write AFTER UPDATE ON knowledge_documents FOR EACH ROW UPDATE coverage_write_audit SET n=n+1`} {
		if _, e = s.db.Exec(q); e != nil {
			t.Fatal(e)
		}
	}
	reports := make(chan KnowledgeLinkAudit, 2)
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() { v, e := s.AuditProductKnowledgeLinks(ctx, false, 100, "", true); reports <- v; errs <- e }()
	}
	a, b := <-reports, <-reports
	for i := 0; i < 2; i++ {
		if e := <-errs; e != nil {
			t.Fatal(e)
		}
	}
	repeat, e := s.AuditProductKnowledgeLinks(ctx, false, 100, "", true)
	if e != nil || repeat.Counts["already_correct"] != 1 {
		t.Fatal(repeat, e)
	}
	s.db.QueryRow(`SELECT n FROM coverage_write_audit`).Scan(&n)
	if n != 2 {
		t.Fatal("physical link/chunk mutations must each happen once", n, a, b)
	}
	var gotID, source, doc string
	s.db.QueryRow(`SELECT chunk_id,source,document_id FROM knowledge_chunks WHERE chunk_id=?`, chunk).Scan(&gotID, &source, &doc)
	if gotID != chunk || source != id || doc != id+"_doc_faq_01" {
		t.Fatal(gotID, source, doc)
	}
	page, e := s.AuditProductKnowledgeLinks(ctx, true, 1, repeat.LastChunk)
	if e != nil || len(page.Items) != 0 {
		t.Fatal(page, e)
	}
	// Migration is repeatable and does not alter citation identities.
	if _, e = s.db.Exec(`ALTER TABLE knowledge_documents DROP COLUMN product_link_state`); e != nil {
		t.Fatal(e)
	}
	for i := 0; i < 2; i++ {
		ragtest.ApplyMigration(t, s.db, "009_knowledge_coverage.sql")
		if e = s.MigrateKnowledgeCoverage(ctx); e != nil {
			t.Fatal(e)
		}
	}
	contexttest.Write(t, map[string]any{"validation_kind": "real_isolated_mysql_transactions", "dry_run": dry, "parallel_a": a, "parallel_b": b, "repeat": repeat, "physical_mutations": n, "chunk_id_preserved": gotID, "source_preserved": source, "document_id": doc})
}
func TestKnowledgeCoverageDatabaseFaultIsNotEmptyMySQL(t *testing.T) {
	s, id := coverageLegacyFixture(t)
	s.db.Close()
	plan := rag.DefaultRetrievalPlan("Z9 Pro")
	plan.ProductID = id
	plan.Coverage.LegacyCompat = true
	r, e := s.SearchKnowledgeByPlan(t.Context(), plan)
	if e == nil || r.ExecutionStatus != "error" {
		t.Fatal(r, e)
	}
}

func TestKnowledgeCoverageUnmarkedHistoryRequiresOptInMySQL(t *testing.T) {
	s, id := coverageLegacyFixture(t)
	plan := rag.DefaultRetrievalPlan("Z9 Pro")
	plan.ProductID = id
	r, e := s.SearchKnowledgeByPlan(t.Context(), plan)
	if e != nil || len(r.Items) != 0 || !strings.Contains(strings.Join(r.Coverage.Gaps, ","), "state_review_required") {
		t.Fatal(r, e)
	}
	plan.Coverage.LegacyCompat = true
	r, e = s.SearchKnowledgeByPlan(t.Context(), plan)
	if e != nil || len(r.Items) != 1 {
		t.Fatal(r, e)
	}
}
