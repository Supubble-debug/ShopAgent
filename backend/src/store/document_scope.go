package store

import (
	"context"
	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
	"github.com/LYP-leo/xzxg-shop/backend/src/rag"
	"strings"
)

const publicDocument = `d.status='indexed' AND (d.product_id IS NULL OR EXISTS (SELECT 1 FROM products p WHERE p.product_id=d.product_id AND p.status='active'))`

func (s *MySQLStore) resolveDocumentScope(ctx context.Context, plan rag.RetrievalPlan) (*domain.DocumentScope, error) {
	scope := &domain.DocumentScope{Title: strings.TrimSpace(plan.DocumentTitle), DocumentID: strings.TrimSpace(plan.DocumentID), Status: "not_found", Candidates: []string{}}
	rows, err := s.db.QueryContext(ctx, `SELECT d.document_id,COALESCE(d.product_id,'') FROM knowledge_documents d WHERE `+publicDocument+` AND (?='' OR BINARY TRIM(d.title)=BINARY ?) AND (?='' OR d.document_id=?) ORDER BY d.document_id`, scope.Title, scope.Title, scope.DocumentID, scope.DocumentID)
	if err != nil {
		scope.Status = "error"
		return scope, retrievalError("document_query_failed")
	}
	defer rows.Close()
	visible := 0
	for rows.Next() {
		var id, product string
		if err = rows.Scan(&id, &product); err != nil {
			scope.Status = "error"
			return scope, retrievalError("document_scan_failed")
		}
		visible++
		if plan.ProductID == "" || product == plan.ProductID {
			scope.Candidates = append(scope.Candidates, id)
		}
	}
	if rows.Err() != nil {
		scope.Status = "error"
		return scope, retrievalError("document_rows_failed")
	}
	if len(scope.Candidates) == 0 {
		scope.DocumentID = ""
		if visible > 0 && plan.ProductID != "" {
			scope.Status = "scope_conflict"
		}
		return scope, nil
	}
	if len(scope.Candidates) > 1 {
		scope.Status = "ambiguous"
		scope.DocumentID = ""
		return scope, nil
	}
	scope.DocumentID = scope.Candidates[0]
	scope.Status = "resolved"
	var n int
	if err = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM knowledge_chunks WHERE `+documentChunkPredicate()+` AND COALESCE(NULLIF(content,''),snippet)<>''`, scope.DocumentID).Scan(&n); err != nil {
		scope.Status = "error"
		return scope, retrievalError("document_chunks_failed")
	}
	scope.ReadableChunks = n
	if n == 0 {
		scope.Status = "no_readable_chunks"
	}
	return scope, nil
}
func documentChunkPredicate() string {
	return `EXISTS (SELECT 1 FROM knowledge_documents d WHERE d.document_id=COALESCE(NULLIF(knowledge_chunks.document_id,''),knowledge_chunks.source) AND d.document_id=? AND ` + publicDocument + `)`
}
