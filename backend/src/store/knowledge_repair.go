package store

import (
	"context"
	"crypto/sha256"
	"fmt"
	"strings"

	"github.com/LYP-leo/xzxg-shop/backend/src/rag"
)

type DocumentRepairChunk struct {
	Title      string `json:"title"`
	ID         string `json:"chunk_id"`
	Source     string `json:"source"`
	DocumentID string `json:"document_id"`
	Content    string `json:"content"`
	Snippet    string `json:"snippet"`
	Origin     string `json:"content_origin"`
	Index      int    `json:"chunk_index"`
	Order      int    `json:"sort_order"`
}
type DocumentRepairReport struct {
	DocumentID    string                `json:"document_id"`
	Title         string                `json:"title"`
	MerchantID    string                `json:"merchant_id"`
	ProductID     string                `json:"product_id"`
	Content       string                `json:"content"`
	SHA256        string                `json:"content_sha256"`
	DeclaredCount int                   `json:"declared_count"`
	Apply         bool                  `json:"apply"`
	Status        string                `json:"status"`
	Before        []DocumentRepairChunk `json:"before"`
	Planned       []DocumentRepairChunk `json:"planned"`
	AmbiguousIDs  []string              `json:"ambiguous_chunk_ids"`
}

// Explicit maintenance, not a runtime retrieval API. The document lock serializes
// concurrent repairs; ambiguous unassociated rows are never linked by title.
func (s *MySQLStore) RepairKnowledgeDocument(ctx context.Context, id, expectedHash string, apply bool, provenance ...DocumentRepairChunk) (DocumentRepairReport, error) {
	out := DocumentRepairReport{DocumentID: id, Apply: apply, Before: []DocumentRepairChunk{}, Planned: []DocumentRepairChunk{}, AmbiguousIDs: []string{}}
	stop := func(code string) (DocumentRepairReport, error) { out.Status = code; return out, fmt.Errorf("%s", code) }
	if strings.TrimSpace(id) == "" {
		return stop("explicit_document_id_required")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	var docType string
	err = tx.QueryRowContext(ctx, `SELECT title,content,doc_type,merchant_id,COALESCE(product_id,''),chunk_count FROM knowledge_documents WHERE document_id=? FOR UPDATE`, id).Scan(&out.Title, &out.Content, &docType, &out.MerchantID, &out.ProductID, &out.DeclaredCount)
	if err != nil {
		return out, err
	}
	out.SHA256 = fmt.Sprintf("%x", sha256.Sum256([]byte(out.Content)))
	if (apply && expectedHash == "") || (expectedHash != "" && expectedHash != out.SHA256) {
		return stop("content_hash_guard_failed")
	}
	drafts := rag.SplitDocument(out.Title, out.Content, docType)
	if len(drafts) == 0 {
		return stop("empty_document")
	}
	rows, err := tx.QueryContext(ctx, `SELECT chunk_id,title,source,COALESCE(document_id,''),COALESCE(content,''),snippet,COALESCE(chunk_index,-1),sort_order,content_origin FROM knowledge_chunks WHERE source=? OR document_id=? ORDER BY sort_order,chunk_id FOR UPDATE`, id, id)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var c DocumentRepairChunk
		if err = rows.Scan(&c.ID, &c.Title, &c.Source, &c.DocumentID, &c.Content, &c.Snippet, &c.Index, &c.Order, &c.Origin); err != nil {
			rows.Close()
			return out, err
		}
		out.Before = append(out.Before, c)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return out, err
	}

	explicit := map[string]DocumentRepairChunk{}
	if len(provenance) > 0 {

		for _, proof := range provenance {
			if proof.ID == "" || proof.Source == "" || proof.Title == "" {
				return stop("incomplete_provenance")
			}
			var c DocumentRepairChunk
			err = tx.QueryRowContext(ctx, `SELECT chunk_id,title,source,COALESCE(document_id,''),COALESCE(content,''),snippet,COALESCE(chunk_index,-1),sort_order,content_origin FROM knowledge_chunks WHERE chunk_id=? FOR UPDATE`, proof.ID).Scan(&c.ID, &c.Title, &c.Source, &c.DocumentID, &c.Content, &c.Snippet, &c.Index, &c.Order, &c.Origin)
			if err != nil {
				return out, err
			}
			if (c.DocumentID != "" && c.DocumentID != id) || c.Source != proof.Source || (c.Title != proof.Title && !(c.DocumentID == id && len(drafts) == 1 && c.Title == drafts[0].Title)) {
				return stop("provenance_guard_failed")
			}
			explicit[c.ID] = proof
			found := false
			for _, old := range out.Before {
				if old.ID == c.ID {
					found = true
				}
			}
			if !found {
				out.Before = append(out.Before, c)
			}
		}
	}
	if len(out.Before) == 0 {
		// Exact text candidates outside explicit provenance may be orphaned old rows.
		// Report rather than silently duplicate/link them. Title similarity alone is never proof.
		for _, d := range drafts {
			rows, err = tx.QueryContext(ctx, `SELECT chunk_id FROM knowledge_chunks WHERE content=? OR snippet=?`, d.Content, d.Snippet)
			if err != nil {
				return out, err
			}
			for rows.Next() {
				var candidate string
				if err = rows.Scan(&candidate); err != nil {
					rows.Close()
					return out, err
				}
				out.AmbiguousIDs = append(out.AmbiguousIDs, candidate)
			}
			err = rows.Err()
			rows.Close()
			if err != nil {
				return out, err
			}
		}
		if len(out.AmbiguousIDs) > 0 {
			return stop("unreliable_orphan_provenance")
		}
		out.Status = "zero_chunks"
	} else if len(out.Before) != len(drafts) {
		return stop("split_count_mismatch")
	} else {
		out.Status = "unchanged"
	}
	changed := false
	for i, d := range drafts {
		c := DocumentRepairChunk{Title: d.Title, ID: fmt.Sprintf("ck_repair_%x", sha256.Sum256([]byte(fmt.Sprintf("%s:%s:%d", id, out.SHA256, i))))[:58], Source: id, DocumentID: id, Content: d.Content, Snippet: d.Snippet, Index: i, Order: d.SortOrder, Origin: "document_repair"}
		if len(out.Before) > 0 {
			old := out.Before[i]
			c.ID = old.ID
			c.Source = old.Source
			c.Origin = old.Origin
			if (old.Source != id && explicit[old.ID].Source != old.Source) || (old.DocumentID != "" && old.DocumentID != id) {
				return stop("unreliable_source")
			}
			if old.Snippet != d.Snippet || old.Order != d.SortOrder || (old.Content != "" && old.Content != d.Content) {
				return stop("split_content_mismatch")
			}
			if old.Title != d.Title || old.DocumentID != id || old.Index != i || old.Content == "" {
				c.Origin = "document_repair"
				out.Status = "association_or_content_missing"
				changed = true
			}
		} else {
			changed = true
		}
		out.Planned = append(out.Planned, c)
	}
	if !apply {
		return out, nil
	}
	for _, c := range out.Planned {
		if len(out.Before) == 0 {
			_, err = tx.ExecContext(ctx, `INSERT INTO knowledge_chunks(chunk_id,title,snippet,source,sort_order,content,document_id,chunk_index,content_origin) VALUES(?,?,?,?,?,?,?,?,?)`, c.ID, drafts[c.Index].Title, c.Snippet, c.Source, c.Order, c.Content, c.DocumentID, c.Index, c.Origin)
		} else if changed {
			_, err = tx.ExecContext(ctx, `UPDATE knowledge_chunks SET title=?,content=?,document_id=?,chunk_index=?,content_origin=? WHERE chunk_id=?`, c.Title, c.Content, c.DocumentID, c.Index, c.Origin, c.ID)
		}
		if err != nil {
			return out, err
		}
	}
	if _, err = tx.ExecContext(ctx, `UPDATE knowledge_documents SET chunk_count=? WHERE document_id=?`, len(out.Planned), id); err != nil {
		return out, err
	}
	if err = tx.Commit(); err != nil {
		return out, err
	}
	if changed || out.DeclaredCount != len(out.Planned) {
		out.Status = "repaired"
	}
	return out, nil
}
