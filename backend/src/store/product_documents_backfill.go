package store

import (
	"context"
	"database/sql"
	"regexp"
	"strings"
)

type ProductLinkBackfillItem struct {
	DocumentID string `json:"document_id"`
	ProductID  string `json:"product_id,omitempty"`
	Status     string `json:"status"`
}
type ProductLinkBackfillReport struct {
	DryRun    bool                      `json:"dry_run"`
	Processed int                       `json:"processed"`
	Linked    int                       `json:"linked"`
	Skipped   int                       `json:"skipped"`
	After     string                    `json:"last_document"`
	Counts    map[string]int            `json:"counts"`
	Items     []ProductLinkBackfillItem `json:"items"`
}

// Conservative provenance: deterministic importer IDs + exact saved content + chunk source + same owner.
// Does not infer anything from titles. Missing/truncated/inconsistent provenance is skipped.
func (s *MySQLStore) BackfillProductDocumentLinks(ctx context.Context, dry bool, limit int, after string, reviewed ...bool) (out ProductLinkBackfillReport, retErr error) {
	defer func() {
		out.Counts = map[string]int{}
		for _, item := range out.Items {
			out.Counts[item.Status]++
		}
	}()
	out = ProductLinkBackfillReport{DryRun: dry, Items: []ProductLinkBackfillItem{}}
	if limit < 1 || limit > 1000 {
		limit = 100
	}
	rows, err := s.db.QueryContext(ctx, `SELECT document_id FROM knowledge_documents WHERE document_id>? ORDER BY document_id LIMIT ?`, after, limit)
	if err != nil {
		return out, err
	}
	ids := []string{}
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return out, err
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return out, err
	}
	pattern := regexp.MustCompile(`^(.+)_doc_(marketing|faq_[0-9]+|review_[0-9]+)$`)
	for _, id := range ids {
		out.Processed++
		out.After = id
		item := ProductLinkBackfillItem{DocumentID: id, Status: "unconfirmed_provenance"}
		match := pattern.FindStringSubmatch(id)
		if len(match) == 0 {
			out.Skipped++
			out.Items = append(out.Items, item)
			continue
		}
		productID := match[1]
		chunkID := productID + "_ck_" + match[2]
		var merchant, content string
		var bound sql.NullString
		err = s.db.QueryRowContext(ctx, `SELECT merchant_id,content,product_id FROM knowledge_documents WHERE document_id=?`, id).Scan(&merchant, &content, &bound)
		if err != nil {
			return out, err
		}
		if bound.Valid && bound.String != "" {
			item.Status = "already_bound"
			if bound.String != productID {
				item.Status = "bound_to_other_product"
			}
			out.Skipped++
			out.Items = append(out.Items, item)
			continue
		}
		tx, e := s.db.BeginTx(ctx, nil)
		if e != nil {
			return out, e
		}
		e = lockMerchant(ctx, tx, merchant)
		if e != nil {
			tx.Rollback()
			return out, e
		}
		var source, chunkDoc, body string
		e = tx.QueryRowContext(ctx, `SELECT source,COALESCE(document_id,''),COALESCE(NULLIF(content,''),snippet) FROM knowledge_chunks WHERE chunk_id=? FOR UPDATE`, chunkID).Scan(&source, &chunkDoc, &body)
		if e == sql.ErrNoRows || (e == nil && (source != productID || (chunkDoc != "" && chunkDoc != id) || strings.TrimSpace(body) != strings.TrimSpace(content))) {
			tx.Rollback()
			out.Skipped++
			item.Status = "import_text_or_source_conflict"
			if e == sql.ErrNoRows {
				item.Status = "missing_import_chunk"
			} else if chunkDoc != "" && chunkDoc != id {
				item.Status = "explicit_document_conflict"
			}
			out.Items = append(out.Items, item)
			continue
		}
		if e != nil {
			tx.Rollback()
			return out, e
		}
		// Re-read and lock the document; a concurrent content change must not invalidate provenance.
		var currentContent, currentState, currentStatus, currentBinding string
		e = tx.QueryRowContext(ctx, `SELECT content,product_link_state,status,COALESCE(product_id,'') FROM knowledge_documents WHERE document_id=? AND merchant_id=? FOR UPDATE`, id, merchant).Scan(&currentContent, &currentState, &currentStatus, &currentBinding)
		if e != nil {
			tx.Rollback()
			return out, e
		}
		if currentState == "detached" || currentStatus != "indexed" || currentBinding != "" && currentBinding != productID {
			tx.Rollback()
			out.Skipped++
			item.Status = "explicitly_detached"
			if currentStatus != "indexed" {
				item.Status = "document_unavailable"
			}
			if currentBinding != "" && currentBinding != productID {
				item.Status = "bound_to_other_product"
			}
			out.Items = append(out.Items, item)
			continue
		}
		if !dry && currentState == "" && currentBinding == "" && (len(reviewed) == 0 || !reviewed[0]) {
			tx.Rollback()
			out.Skipped++
			item.Status = "state_review_required"
			out.Items = append(out.Items, item)
			continue
		}
		if currentContent != content {
			tx.Rollback()
			out.Skipped++
			item.Status = "changed_during_backfill"
			out.Items = append(out.Items, item)
			continue
		}
		var productStatus string
		if e = tx.QueryRowContext(ctx, `SELECT status FROM products WHERE product_id=? AND merchant_id=? FOR UPDATE`, productID, merchant).Scan(&productStatus); e != nil || productStatus != "active" {
			tx.Rollback()
			out.Skipped++
			item.Status = "product_unavailable_or_owner_conflict"
			out.Items = append(out.Items, item)
			continue
		}
		e = bindDocumentTx(ctx, tx, merchant, id, productID, nil)
		if _, ok := e.(RelationError); ok {
			tx.Rollback()
			out.Skipped++
			item.Status = string(e.(RelationError))
			out.Items = append(out.Items, item)
			continue
		}
		if e != nil {
			tx.Rollback()
			return out, e
		}
		// Explicit link legacy importer chunk to its known document as part of the same operation.
		_, e = tx.ExecContext(ctx, `UPDATE knowledge_chunks SET document_id=? WHERE chunk_id=? AND (document_id IS NULL OR document_id='')`, id, chunkID)
		if e != nil {
			tx.Rollback()
			return out, e
		}
		if dry {
			tx.Rollback()
			item.Status = "would_link"
		} else {
			if e = tx.Commit(); e != nil {
				return out, e
			}
			item.Status = "linked"
		}
		item.ProductID = productID
		out.Linked++
		out.Items = append(out.Items, item)
	}
	return out, nil
}
