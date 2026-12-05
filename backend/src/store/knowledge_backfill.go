package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/LYP-leo/xzxg-shop/backend/src/rag"
)

type KnowledgeBackfillOptions struct {
	DryRun        bool
	Limit         int
	AfterDocument string
	AfterChunk    string
}
type KnowledgeBackfillStats struct {
	DryRun           bool     `json:"dry_run"`
	Documents        int      `json:"documents"`
	Recovered        int      `json:"recovered"`
	ProductRecovered int      `json:"product_recovered"`
	Unchanged        int      `json:"unchanged"`
	Unmatched        int      `json:"unmatched"`
	LastDocument     string   `json:"last_document"`
	LastChunk        string   `json:"last_chunk"`
	Notes            []string `json:"notes"`
}

// BackfillKnowledge preserves every existing chunk ID. Ambiguous splitter matches
// are skipped and reported, rather than replacing rows or invalidating citations.
// Each document/product chunk is committed independently; reruns are safe.
func (s *MySQLStore) BackfillKnowledge(ctx context.Context, opts KnowledgeBackfillOptions) (KnowledgeBackfillStats, error) {
	stats := KnowledgeBackfillStats{DryRun: opts.DryRun, Notes: []string{}}
	if opts.Limit <= 0 {
		opts.Limit = 100
	}
	rows, err := s.db.QueryContext(ctx, `SELECT d.document_id FROM knowledge_documents d
  WHERE d.document_id > ? AND EXISTS (SELECT 1 FROM knowledge_chunks c WHERE c.source = d.document_id)
  ORDER BY d.document_id LIMIT ?`, opts.AfterDocument, opts.Limit)
	if err != nil {
		return stats, err
	}
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return stats, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return stats, err
	}
	rows.Close()
	for _, id := range ids {
		delta := KnowledgeBackfillStats{}
		if err := s.backfillDocument(ctx, id, opts.DryRun, &delta); err != nil {
			return stats, err
		}
		mergeBackfillStats(&stats, delta)
		stats.Documents++
		stats.LastDocument = id
	}
	rows, err = s.db.QueryContext(ctx, `SELECT c.chunk_id FROM knowledge_chunks c
  JOIN products p ON p.product_id = c.source WHERE c.chunk_id > ? ORDER BY c.chunk_id LIMIT ?`, opts.AfterChunk, opts.Limit)
	if err != nil {
		return stats, err
	}
	ids = nil
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return stats, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return stats, err
	}
	rows.Close()
	for _, id := range ids {
		delta := KnowledgeBackfillStats{}
		if err := s.backfillProductChunk(ctx, id, opts.DryRun, &delta); err != nil {
			return stats, err
		}
		mergeBackfillStats(&stats, delta)
		stats.LastChunk = id
	}
	return stats, nil
}

func (s *MySQLStore) backfillDocument(ctx context.Context, id string, dry bool, stats *KnowledgeBackfillStats) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var title, content, docType string
	if err := tx.QueryRowContext(ctx, `SELECT title, content, doc_type FROM knowledge_documents WHERE document_id = ? FOR UPDATE`, id).Scan(&title, &content, &docType); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT chunk_id, snippet, COALESCE(content, ''), sort_order FROM knowledge_chunks WHERE source = ? ORDER BY sort_order, chunk_id FOR UPDATE`, id)
	if err != nil {
		return err
	}
	type oldChunk struct {
		id, preview, content string
		order                int
	}
	old := []oldChunk{}
	for rows.Next() {
		var c oldChunk
		if err := rows.Scan(&c.id, &c.preview, &c.content, &c.order); err != nil {
			rows.Close()
			return err
		}
		old = append(old, c)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	drafts := rag.SplitDocument(title, content, docType)
	matches := len(drafts) == len(old) && len(old) > 0
	if matches {
		for i, c := range old {
			if c.preview != drafts[i].Snippet || c.order != drafts[i].SortOrder {
				matches = false
				break
			}
		}
	}
	if !matches {
		stats.Unmatched += len(old)
		stats.Notes = append(stats.Notes, fmt.Sprintf("document %s: splitter count/preview/order mismatch; preserved all IDs, no changes", id))
		return nil
	}
	for i, c := range old {
		if c.content != "" {
			stats.Unchanged++
			continue
		}
		if !dry {
			if _, err := tx.ExecContext(ctx, `UPDATE knowledge_chunks SET content = ?, document_id = ?, chunk_index = ?, content_origin = 'document_backfill' WHERE chunk_id = ? AND (content IS NULL OR content = '')`, drafts[i].Content, id, i, c.id); err != nil {
				return err
			}
		}
		stats.Recovered++
	}
	if dry {
		return nil
	}
	return tx.Commit()
}

func (s *MySQLStore) backfillProductChunk(ctx context.Context, id string, dry bool, stats *KnowledgeBackfillStats) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var source, title, preview, content, merchant string
	if err := tx.QueryRowContext(ctx, `SELECT c.source, c.title, c.snippet, COALESCE(c.content, ''), p.merchant_id FROM knowledge_chunks c JOIN products p ON p.product_id=c.source WHERE c.chunk_id = ? FOR UPDATE`, id).Scan(&source, &title, &preview, &content, &merchant); err != nil {
		return err
	}
	if content != "" {
		stats.Unchanged++
		return nil
	}
	docID, docType, origin := "", "", "product_document_backfill"
	switch {
	case id == source+"_ck_marketing":
		docID = source + "_doc_marketing"
		docType = "product_detail"
	case strings.HasPrefix(id, source+"_ck_faq_"):
		docID = strings.Replace(id, source+"_ck_faq_", source+"_doc_faq_", 1)
		docType = "faq"
	case strings.HasPrefix(id, source+"_ck_review_"):
		docID = strings.Replace(id, source+"_ck_review_", source+"_doc_review_", 1)
		docType = "review"
	default:
		stats.Unmatched++
		stats.Notes = append(stats.Notes, "chunk "+id+": unknown product import layout; retained legacy snippet fallback")
		return nil
	}
	createReviewDocument := false
	if docType == "review" {
		// This importer historically stored the entire formatted review in snippet.
		content = preview
		origin = "product_import_snippet"
		var existing string
		err = tx.QueryRowContext(ctx, `SELECT content FROM knowledge_documents WHERE document_id = ? FOR UPDATE`, docID).Scan(&existing)
		if err == sql.ErrNoRows {
			createReviewDocument = true
		} else if err != nil {
			return err
		} else if existing != content {
			stats.Unmatched++
			stats.Notes = append(stats.Notes, "chunk "+id+": review document differs from import text; unchanged")
			return nil
		}
	} else {
		err = tx.QueryRowContext(ctx, `SELECT content FROM knowledge_documents WHERE document_id = ? FOR UPDATE`, docID).Scan(&content)
		if err == sql.ErrNoRows {
			stats.Unmatched++
			stats.Notes = append(stats.Notes, "chunk "+id+": missing import document; retained legacy snippet fallback")
			return nil
		}
		if err != nil {
			return err
		}
		// Verify the known importer provenance; do not pretend arbitrary preview text is recoverable.
		if preview != content {
			stats.Unmatched++
			stats.Notes = append(stats.Notes, "chunk "+id+": import document differs from legacy snippet; unchanged")
			return nil
		}
	}
	if !dry {
		if createReviewDocument {
			_, err = tx.ExecContext(ctx, `INSERT INTO knowledge_documents (document_id, merchant_id, title, doc_type, content, status, chunk_count) VALUES (?, ?, ?, ?, ?, 'indexed', 1)`, docID, merchant, title, docType, content)
			if err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, `UPDATE knowledge_chunks SET content = ?, snippet = ?, document_id = ?, chunk_index = 0, content_origin = ? WHERE chunk_id = ? AND (content IS NULL OR content = '')`, content, rag.Snippet(content, rag.DefaultSnippetRunes), docID, origin, id)
		if err != nil {
			return err
		}
	}
	if !dry {
		if _, err := tx.ExecContext(ctx, `UPDATE knowledge_documents SET chunk_count = 1 WHERE document_id = ?`, docID); err != nil {
			return err
		}
	}
	stats.ProductRecovered++
	if dry {
		return nil
	}
	return tx.Commit()
}

func mergeBackfillStats(stats *KnowledgeBackfillStats, delta KnowledgeBackfillStats) {
	stats.Recovered += delta.Recovered
	stats.ProductRecovered += delta.ProductRecovered
	stats.Unchanged += delta.Unchanged
	stats.Unmatched += delta.Unmatched
	stats.Notes = append(stats.Notes, delta.Notes...)
}
