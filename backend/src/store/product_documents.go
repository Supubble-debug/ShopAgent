package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

// One nullable foreign identifier suffices: a document belongs to at most one product.
// No FK cascade: soft-deleted products retain their documents and association.
type RelationError string

func (e RelationError) Error() string { return string(e) }

type sqlExecutor interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}
type documentReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func uniqueStrings(ids []string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id != "" && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

func (s *MySQLStore) MigrateProductDocuments(ctx context.Context) error {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='knowledge_documents' AND COLUMN_NAME='product_id'`).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		if _, err := s.db.ExecContext(ctx, `ALTER TABLE knowledge_documents ADD COLUMN product_id VARCHAR(64) NULL`); err != nil {
			return err
		}
	}
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM information_schema.STATISTICS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='knowledge_documents' AND INDEX_NAME='idx_knowledge_documents_product'`).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		if _, err := s.db.ExecContext(ctx, `CREATE INDEX idx_knowledge_documents_product ON knowledge_documents(product_id)`); err != nil {
			return err
		}
	}
	return s.MigrateKnowledgeCoverage(ctx)
}
func lockMerchant(ctx context.Context, tx *sql.Tx, id string) error {
	var found string
	err := tx.QueryRowContext(ctx, `SELECT merchant_id FROM merchants WHERE merchant_id=? FOR UPDATE`, id).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return RelationError("merchant_not_found")
	}
	return err
}
func checkProduct(ctx context.Context, tx *sql.Tx, merchant, id string) error {
	var owner, status string
	err := tx.QueryRowContext(ctx, `SELECT merchant_id,status FROM products WHERE product_id=? FOR UPDATE`, id).Scan(&owner, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return RelationError("product_not_found")
	}
	if err != nil {
		return err
	}
	if owner != merchant {
		return RelationError("product_not_owned")
	}
	if status == "deleted" {
		return RelationError("product_deleted")
	}
	return nil
}
func bindDocumentTx(ctx context.Context, tx *sql.Tx, merchant, id, target string, expected *string) error {
	// All merchant mutation paths take the merchant lock first, then product/document locks.
	if target != "" {
		if err := checkProduct(ctx, tx, merchant, target); err != nil {
			return err
		}
	}
	var owner, current string
	err := tx.QueryRowContext(ctx, `SELECT merchant_id,COALESCE(product_id,'') FROM knowledge_documents WHERE document_id=? FOR UPDATE`, id).Scan(&owner, &current)
	if errors.Is(err, sql.ErrNoRows) {
		return RelationError("document_not_found")
	}
	if err != nil {
		return err
	}
	if owner != merchant {
		return RelationError("document_not_owned")
	}
	if current == target {
		if target == "" && expected != nil {
			_, err = tx.ExecContext(ctx, `UPDATE knowledge_documents SET product_link_state='detached',updated_at=NOW() WHERE document_id=?`, id)
		}
		return err
	} // Repeat is idempotent, including unbind.
	if expected != nil && current != *expected {
		return RelationError("association_changed")
	}
	if current != "" && target != "" {
		return RelationError("document_already_bound")
	}
	_, err = tx.ExecContext(ctx, `UPDATE knowledge_documents SET product_id=NULLIF(?,''),product_link_state=?,updated_at=NOW() WHERE document_id=?`, target, map[bool]string{true: "bound", false: "detached"}[target != ""], id)
	return err
}
func (s *MySQLStore) BindDocument(ctx context.Context, merchant, id, target string, expected *string) (domain.KnowledgeDocument, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.KnowledgeDocument{}, err
	}
	defer tx.Rollback()
	if err = lockMerchant(ctx, tx, merchant); err != nil {
		return domain.KnowledgeDocument{}, err
	}
	if target == "" && expected == nil {
		return domain.KnowledgeDocument{}, RelationError("expected_product_required")
	}
	if err = bindDocumentTx(ctx, tx, merchant, id, target, expected); err != nil {
		return domain.KnowledgeDocument{}, err
	}
	doc, err := readDocument(ctx, tx, merchant, id)
	if err != nil {
		return doc, err
	}
	if err = tx.Commit(); err != nil {
		return domain.KnowledgeDocument{}, err
	}
	return doc, nil
}

const documentSelect = `SELECT d.document_id,d.merchant_id,d.title,d.doc_type,d.status,d.chunk_count,COALESCE(d.source_url,''),COALESCE(d.content_hash,''),d.created_at,COALESCE(d.product_id,''),COALESCE(p.name,''),COALESCE(p.status,''),d.content FROM knowledge_documents d LEFT JOIN products p ON p.product_id=d.product_id`

func scanDocument(row interface{ Scan(...any) error }) (domain.KnowledgeDocument, error) {
	var d domain.KnowledgeDocument
	err := row.Scan(&d.DocumentID, &d.MerchantID, &d.Title, &d.DocType, &d.Status, &d.ChunkCount, &d.SourceURL, &d.ContentHash, &d.CreatedAt, &d.ProductID, &d.ProductName, &d.ProductStatus, &d.Content)
	return d, err
}
func readDocument(ctx context.Context, db documentReader, merchant, id string) (domain.KnowledgeDocument, error) {
	d, err := scanDocument(db.QueryRowContext(ctx, documentSelect+` WHERE d.document_id=? AND (?='' OR d.merchant_id=?)`, id, merchant, merchant))
	if errors.Is(err, sql.ErrNoRows) {
		return d, RelationError("document_not_found")
	}
	return d, err
}
func (s *MySQLStore) MerchantDocument(ctx context.Context, merchant, id string) (domain.KnowledgeDocument, error) {
	d, err := readDocument(ctx, s.db, merchant, id)
	if err != nil {
		return d, err
	}
	d.Chunks, err = s.readKnowledge(ctx, knowledgeSelect+` WHERE document_id=? OR (document_id IS NULL AND source=?) ORDER BY chunk_index,sort_order,chunk_id`, id, id)
	return d, err
}
func (s *MySQLStore) MerchantDocuments(ctx context.Context, merchant, productID string) ([]domain.KnowledgeDocument, error) {
	// List excludes full body; the detail endpoint retrieves it on demand.
	rows, err := s.db.QueryContext(ctx, documentSelect+` WHERE d.merchant_id=? AND (?='' OR d.product_id=?) ORDER BY d.created_at DESC,d.document_id`, merchant, productID, productID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	docs := []domain.KnowledgeDocument{}
	for rows.Next() {
		d, err := scanDocument(rows)
		if err != nil {
			return nil, err
		}
		d.Content = ""
		docs = append(docs, d)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	return docs, rows.Close()
}
func (s *MySQLStore) ListMerchantProducts(ctx context.Context, merchant, keyword string) ([]domain.ProductDetail, error) {
	rows, err := s.db.QueryContext(ctx, productDetailSelect()+` WHERE p.merchant_id=? AND p.status<>'deleted' AND p.name LIKE ? ORDER BY p.sort_order,p.product_id`, merchant, "%"+strings.TrimSpace(keyword)+"%")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []domain.ProductDetail{}
	for rows.Next() {
		p, err := scanProductDetail(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	return out, rows.Close()
}
