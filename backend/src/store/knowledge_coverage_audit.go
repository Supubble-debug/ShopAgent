package store

import (
	"context"
	"database/sql"
)

type KnowledgeLinkAuditItem struct {
	RelationHistory string `json:"relation_history,omitempty"`
	ChunkID         string `json:"chunk_id"`
	DocumentID      string `json:"document_id,omitempty"`
	ProductID       string `json:"product_id,omitempty"`
	Status          string `json:"status"`
	Reason          string `json:"reason"`
	ContentSHA256   string `json:"content_sha256,omitempty"`
}
type KnowledgeLinkAudit struct {
	DryRun    bool                     `json:"dry_run"`
	LastChunk string                   `json:"last_chunk"`
	Items     []KnowledgeLinkAuditItem `json:"items"`
	Counts    map[string]int           `json:"counts"`
}

// Explicit bounded maintenance, never invoked by retrieval. No body/citation ID
// is replaced. Apply rechecks under the merchant/product/document/chunk locks.
func (s *MySQLStore) AuditProductKnowledgeLinks(ctx context.Context, dry bool, limit int, after string, reviewed ...bool) (out KnowledgeLinkAudit, retErr error) {
	out = KnowledgeLinkAudit{DryRun: dry, Items: []KnowledgeLinkAuditItem{}, Counts: map[string]int{}}
	if limit <= 0 || limit > 100 {
		limit = 100
	}
	rows, err := s.db.QueryContext(ctx, `SELECT chunk_id FROM knowledge_chunks WHERE chunk_id>? ORDER BY chunk_id LIMIT ?`, after, limit)
	if err != nil {
		return out, retrievalError("coverage_audit_query_failed")
	}
	ids := []string{}
	for rows.Next() {
		var id string
		if rows.Scan(&id) != nil {
			rows.Close()
			return out, retrievalError("coverage_audit_scan_failed")
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return out, retrievalError("coverage_audit_rows_failed")
	}
	for _, id := range ids {
		out.LastChunk = id
		item := KnowledgeLinkAuditItem{ChunkID: id, Status: "unknown_source", Reason: "unconfirmed_import_layout"}
		product, document, known := importerDocument(id)
		item.ProductID = product
		item.DocumentID = document
		if !known {
			out.Items = append(out.Items, item)
			out.Counts[item.Status]++
			continue
		}
		tx, e := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: dry})
		if e != nil {
			return out, retrievalError("coverage_audit_transaction_failed")
		}
		func() {
			defer tx.Rollback()
			var merchant, status string
			suffix := ""
			if !dry {
				suffix = " FOR UPDATE"
			}
			// Resolve merchant before acquiring the common mutation lock, then re-read
			// product owner/status under that lock before changing any relation.
			e = tx.QueryRowContext(ctx, `SELECT merchant_id FROM products WHERE product_id=?`, product).Scan(&merchant)
			if e == sql.ErrNoRows {
				item.Status = "missing_material"
				item.Reason = "product_missing"
				return
			}
			if e != nil {
				retErr = retrievalError("coverage_audit_product_failed")
				return
			}
			if !dry {
				if e = lockMerchant(ctx, tx, merchant); e != nil {
					retErr = e
					return
				}
			}
			var lockedOwner string
			e = tx.QueryRowContext(ctx, `SELECT merchant_id,status FROM products WHERE product_id=?`+suffix, product).Scan(&lockedOwner, &status)
			if e != nil {
				retErr = retrievalError("coverage_audit_product_failed")
				return
			}
			if lockedOwner != merchant || status != "active" {
				item.Status = "skipped"
				item.Reason = "product_unavailable_or_owner_conflict"
				return
			}
			candidates, e := s.coverageRows(ctx, tx, `LEFT JOIN knowledge_documents d ON d.document_id=REPLACE(c.chunk_id,'_ck_','_doc_')`, `c.chunk_id=?`, []any{id}, 1, false, !dry)
			if e != nil || len(candidates) != 1 {
				retErr = retrievalError("coverage_audit_provenance_failed")
				return
			}
			c := candidates[0]
			item.ContentSHA256 = c.hash
			item.Reason = legacyCoverageReason(c, product, merchant)
			switch item.Reason {
			case "verified_import_id_owner_full_text":
				if c.product == product && c.citation.DocumentID == document {
					item.Status = "already_correct"
					return
				}
				item.Status = "recoverable"
			case "missing_import_document":
				item.Status = "missing_material"
				return
			case "explicit_document_conflict", "bound_to_other_product", "ownership_conflict", "full_import_text_mismatch":
				item.Status = "conflict"
				return
			case "explicitly_detached", "document_unavailable":
				item.Status = "skipped"
				return
			default:
				item.Status = "unknown_source"
				return
			}
			if c.state == "" && c.product == "" {
				item.RelationHistory = "unrecorded_requires_operator_review"
				if !dry && (len(reviewed) == 0 || !reviewed[0]) {
					item.Status = "state_review_required"
					return
				}
			}
			if dry {
				return
			}
			if e = checkProduct(ctx, tx, merchant, product); e != nil {
				retErr = e
				return
			}
			if _, e = tx.ExecContext(ctx, `UPDATE knowledge_documents SET product_id=?,product_link_state='bound' WHERE document_id=? AND (product_id IS NULL OR product_id=?) AND product_link_state<>'detached' AND status='indexed'`, product, document, product); e != nil {
				retErr = retrievalError("coverage_audit_link_failed")
				return
			}
			_, e = tx.ExecContext(ctx, `UPDATE knowledge_chunks SET document_id=?,chunk_index=COALESCE(chunk_index,0),content=COALESCE(NULLIF(content,''),snippet),content_origin=IF(content_origin='','verified_import_backfill',content_origin) WHERE chunk_id=? AND (document_id IS NULL OR document_id='' OR document_id=?)`, document, id, document)
			if e != nil {
				retErr = retrievalError("coverage_audit_chunk_failed")
				return
			}
			if tx.Commit() != nil {
				retErr = retrievalError("coverage_audit_commit_uncertain")
				return
			}
			item.Status = "restored"
		}()
		out.Items = append(out.Items, item)
		out.Counts[item.Status]++
		if retErr != nil {
			return out, retErr
		}
	}
	return out, nil
}
