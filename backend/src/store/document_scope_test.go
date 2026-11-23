package store

import (
	"context"
	"github.com/LYP-leo/xzxg-shop/backend/internal/ragtest"
	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
	"github.com/LYP-leo/xzxg-shop/backend/src/rag"
	"testing"
)

func TestDocumentScopeMySQL(t *testing.T) {
	db := ragtest.Open(t)
	s := NewMySQLStore(db)
	ctx := context.Background()
	for _, id := range []string{"scope_a", "scope_b"} {
		if _, e := s.CreateProduct(ctx, domain.ProductUpsertInput{ProductID: id, MerchantID: "m_001", Name: id}); e != nil {
			t.Fatal(e)
		}
	}
	docs := map[string]string{}
	for _, v := range []struct{ title, product, text string }{{"资料A", "scope_a", "A保修两年"}, {"资料B", "scope_b", "B保修五年"}, {"重复资料", "scope_a", "重复一"}, {"重复资料", "scope_b", "重复二"}} {
		d, e := s.CreateMerchantDocument(ctx, domain.KnowledgeDocumentInput{MerchantID: "m_001", Title: v.title, ProductID: v.product, Content: v.text})
		if e != nil {
			t.Fatal(e)
		}
		docs[v.title] = d.DocumentID
	}
	check := func(title, product, query, status string, n int) {
		t.Helper()
		plan := rag.DefaultRetrievalPlan(query)
		plan.DocumentTitle = title
		plan.ProductID = product
		r, e := s.SearchKnowledgeByPlan(ctx, plan)
		if e != nil || r.DocumentScope == nil || r.DocumentScope.Status != status || len(r.Items) != n {
			t.Fatalf("%s %+v %v", title, r, e)
		}
		for _, i := range r.Items {
			if status == "resolved" && i.DocumentID != r.DocumentScope.DocumentID {
				t.Fatal("foreign evidence")
			}
		}
	}
	check("资料A", "", "", "resolved", 1)
	check("资料A", "", "保修", "resolved", 1)
	check("资料A", "", "xyzmissing", "resolved", 0)
	check("资料A", "scope_b", "", "scope_conflict", 0)
	check("重复资料", "", "", "ambiguous", 0)
	check("重复资料", "scope_a", "", "resolved", 1)
	check("不存在", "", "", "not_found", 0)
	db.Exec(`INSERT INTO knowledge_documents(document_id,merchant_id,title,doc_type,content,status,chunk_count) VALUES('no_chunk','m_001','无片段','manual','正文','indexed',1)`)
	check("无片段", "", "", "no_readable_chunks", 0)
	s.UpdateProductStatus(ctx, "m_001", "scope_a", "deleted")
	check("资料A", "", "", "not_found", 0)
	db.Close()
	p := rag.DefaultRetrievalPlan("保修")
	p.DocumentTitle = "资料B"
	r, e := s.SearchKnowledgeByPlan(ctx, p)
	if e == nil || r.ExecutionStatus != "error" || r.DocumentScope.Status != "error" {
		t.Fatal("SQL error hidden", r, e)
	}
}
