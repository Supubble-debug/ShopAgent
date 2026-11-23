package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
	"github.com/LYP-leo/xzxg-shop/backend/src/rag"
)

// Only stable, non-sensitive codes cross the store boundary.
type retrievalError string

func (e retrievalError) Error() string { return string(e) }

const knowledgeSelect = `SELECT chunk_id, title, snippet, source,
 COALESCE(NULLIF(content, ''), snippet), COALESCE(document_id, ''), COALESCE(chunk_index, -1),
 CASE WHEN content IS NULL OR content = '' THEN 'legacy_snippet' ELSE content_origin END
 FROM knowledge_chunks`

func (s *MySQLStore) SearchKnowledge(ctx context.Context, query string) (domain.RetrievalResult, error) {
	return s.SearchKnowledgeByPlan(ctx, rag.DefaultRetrievalPlan(query))
}

type knowledgeVector interface {
	Configured() bool
	Enabled() bool
	SearchKnowledge(context.Context, string, int) ([]rag.SearchHit, error)
}

func (s *MySQLStore) SearchKnowledgeByPlan(ctx context.Context, plan rag.RetrievalPlan) (domain.RetrievalResult, error) {
	if strings.TrimSpace(plan.ProductID) != "" && strings.TrimSpace(plan.DocumentTitle) == "" && strings.TrimSpace(plan.DocumentID) == "" {
		return s.searchProductKnowledgeLayered(ctx, plan)
	}
	return s.searchKnowledgeByPlan(ctx, plan, s.vector)
}

func (s *MySQLStore) searchKnowledgeByPlan(ctx context.Context, plan rag.RetrievalPlan, vector knowledgeVector) (domain.RetrievalResult, error) {
	plan = rag.NormalizePlan(plan)
	result := domain.RetrievalResult{Items: []domain.Citation{}, ExecutionStatus: "ok", EvidenceStatus: "unknown", Channels: map[string]domain.RetrievalChannel{
		"keyword": {Status: "disabled"}, "vector": {Status: "disabled"}, "hydrate": {Status: "skipped"},
	}}

	plan.ProductID = strings.TrimSpace(plan.ProductID)
	if plan.ProductID != "" {
		var status string
		err := s.db.QueryRowContext(ctx, `SELECT status FROM products WHERE product_id=?`, plan.ProductID).Scan(&status)
		code := ""
		if errors.Is(err, sql.ErrNoRows) {
			code = "product_not_found"
		} else if err != nil {
			code = "scope_query_failed"
		} else if status != "active" {
			code = "product_unavailable"
		}
		if code != "" {
			result.ExecutionStatus = "error"
			result.Channels["scope"] = domain.RetrievalChannel{Status: "error", Code: code}
			return result, retrievalError(code)
		}
		var n int
		if err = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM knowledge_documents WHERE product_id=?`, plan.ProductID).Scan(&n); err != nil {
			result.ExecutionStatus = "error"
			result.Channels["scope"] = domain.RetrievalChannel{Status: "error", Code: "scope_query_failed"}
			return result, retrievalError("scope_query_failed")
		}
		result.Channels["scope"] = domain.RetrievalChannel{Status: "ok", Count: n}
		if n == 0 && plan.DocumentTitle == "" && plan.DocumentID == "" {
			result.Channels["scope"] = domain.RetrievalChannel{Status: "ok", Code: "no_associated_documents"}
			result.EvidenceStatus = "no_match"
			return result, nil
		}
	}

	if strings.TrimSpace(plan.DocumentTitle) != "" || strings.TrimSpace(plan.DocumentID) != "" {
		scope, err := s.resolveDocumentScope(ctx, plan)
		result.DocumentScope = scope
		result.Channels["document"] = domain.RetrievalChannel{Status: "ok", Code: scope.Status, Count: len(scope.Candidates)}
		if err != nil {
			result.ExecutionStatus = "error"
			result.Channels["document"] = domain.RetrievalChannel{Status: "error", Code: err.Error()}
			return result, err
		}
		if scope.Status != "resolved" {
			result.Channels["keyword"] = domain.RetrievalChannel{Status: "skipped"}
			if scope.Status == "not_found" {
				result.EvidenceStatus = "no_match"
			}
			return result, nil
		}
		plan.DocumentID = scope.DocumentID
	}
	candidates := []rag.Candidate{}
	failed, successful := false, false
	if plan.Recall.Keyword.Enabled {
		query, args := knowledgeSelect, []any{}
		if plan.Query != "" {
			clauses := []string{}
			terms := append([]string{plan.Query}, rag.QueryTerms(plan.Query)...)
			if len(terms) > 7 {
				terms = terms[:7]
			}
			for _, term := range terms {
				clauses = append(clauses, `(title LIKE ? OR snippet LIKE ? OR content LIKE ?)`)
				like := "%" + term + "%"
				args = append(args, like, like, like)
			}
			query += ` WHERE (` + strings.Join(clauses, ` OR `) + `)`
		}

		predicate, scopeArgs := knowledgeScopeSQL(plan.ProductID)
		if plan.Query != "" {
			query += ` AND `
		} else {
			query += ` WHERE `
		}
		query += predicate
		if plan.DocumentID != "" {
			query += ` AND ` + documentChunkPredicate()
			scopeArgs = append(scopeArgs, plan.DocumentID)
		}
		args = append(args, scopeArgs...)
		if anchors := rag.IdentityAnchors(plan.Query); len(anchors) > 0 {
			clauses := []string{}
			for _, anchor := range anchors {
				clauses = append(clauses, `REGEXP_LIKE(LOWER(CONCAT_WS(' ',title,snippet,content)), ?)`)
				args = append(args, rag.IdentityPattern(anchor))
			}
			query += ` AND (` + strings.Join(clauses, ` OR `) + `)`
		}
		query += ` ORDER BY sort_order, chunk_id LIMIT ?`
		args = append(args, plan.Recall.Keyword.TopN)
		items, err := s.readKnowledge(ctx, query, args...)
		result.Channels["keyword"] = knowledgeChannel(items, err)
		if err != nil {
			failed = true
		} else {
			successful = true
			candidates = citationsToCandidates(items)
		}
	}
	if plan.Recall.Vector.Enabled && vector != nil && vector.Configured() {
		if !vector.Enabled() {
			result.Channels["vector"] = domain.RetrievalChannel{Status: "error", Code: "vector_not_ready"}
			failed = true
		} else {
			hits, err := vector.SearchKnowledge(ctx, plan.Query, plan.Recall.Vector.TopN)
			if err != nil {
				code := "vector_search_failed"
				var stage *rag.SearchStageError
				if errors.As(err, &stage) {
					code = stage.Code
				}
				result.Channels["vector"] = domain.RetrievalChannel{Status: "error", Code: code}
				failed = true
			} else {
				result.Channels["vector"] = domain.RetrievalChannel{Status: "ok", Count: len(hits)}
				if len(hits) == 0 {
					successful = true // no IDs: no hydrate SQL was executed
				} else {
					items, err := s.knowledgeChunksByIDs(ctx, hitIDs(hits))
					if err == nil && len(items) > 0 {
						predicate, args := knowledgeScopeSQL(plan.ProductID)
						ids := []string{}
						for _, item := range items {
							ids = append(ids, item.ChunkID)
						}
						marks := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
						values := []any{}
						for _, id := range ids {
							values = append(values, id)
						}
						values = append(values, args...)
						if plan.DocumentID != "" {
							predicate += ` AND ` + documentChunkPredicate()
							values = append(values, plan.DocumentID)
						}
						items, err = s.readKnowledge(ctx, knowledgeSelect+` WHERE chunk_id IN (`+marks+`) AND `+predicate, values...)
					}
					result.Channels["hydrate"] = knowledgeChannel(items, err)
					if err != nil {
						failed = true
					} else {
						successful = true
						candidates = mergeCandidates(candidates, citationsToCandidates(items))
					}
				}
			}
		}
	}
	candidates = mergeCandidates(nil, candidates)
	rankPlan := plan
	rankPlan.Rerank.TopK = len(candidates)
	ranked := rag.RankCandidates(rankPlan, candidates)
	filtered, facetErr := s.filterKnowledgeCandidatesByProductFacets(ctx, plan.Query, ranked)
	if facetErr != nil {
		failed = true
		result.Channels["facets"] = domain.RetrievalChannel{Status: "error", Code: facetErr.Error()}
	} else {
		ranked = filtered
	}
	if len(ranked) > plan.Rerank.TopK {
		ranked = ranked[:plan.Rerank.TopK]
	}
	if len(rag.IdentityAnchors(plan.Query)) > 0 {
		result.Channels["identity"] = domain.RetrievalChannel{Status: "ok", Code: "model_generation_gate_before_keyword_limit_and_ranking", Count: len(ranked)}
	}
	for _, item := range ranked {
		path := "global_relevance_unverified"
		if plan.DocumentID != "" {
			path = "explicit_document"
		}
		result.Items = append(result.Items, domain.Citation{Authority: "unverified_source", Applicability: "semantic_relevance_not_fact_sufficiency", EvidencePath: path, EvidenceKind: "unknown", ChunkID: item.ChunkID, Title: item.Title,
			Snippet: rag.Snippet(item.Snippet, plan.Compress.MaxCharsPerChunk), Source: item.Source,
			Content: item.Content, ContentOrigin: item.ContentOrigin, DocumentID: item.DocumentID, ChunkIndex: item.ChunkIndex, Score: item.Score})
	}
	if failed {
		result.ExecutionStatus = "degraded"
		// Healthy empty paths allow degraded execution; all attempted paths failing is an error.
		if len(result.Items) == 0 && !successful {
			result.ExecutionStatus = "error"
		}
	} else if !successful {
		result.ExecutionStatus = "error"
	} else if len(result.Items) == 0 {
		result.EvidenceStatus = "no_match"
	}
	if result.ExecutionStatus == "error" {
		return result, retrievalError("retrieval_failed")
	}
	return result, nil
}

func knowledgeChannel(items []domain.Citation, err error) domain.RetrievalChannel {
	if err != nil {
		return domain.RetrievalChannel{Status: "error", Code: err.Error()}
	}
	return domain.RetrievalChannel{Status: "ok", Count: len(items)}
}

type knowledgeReader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func (s *MySQLStore) readKnowledge(ctx context.Context, query string, args ...any) ([]domain.Citation, error) {
	return readKnowledgeFrom(ctx, s.db, query, args...)
}
func readKnowledgeFrom(ctx context.Context, reader knowledgeReader, query string, args ...any) ([]domain.Citation, error) {
	rows, err := reader.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, retrievalError("sql_query_failed")
	}
	defer rows.Close()
	items := []domain.Citation{}
	for rows.Next() {
		var item domain.Citation
		if err := rows.Scan(&item.ChunkID, &item.Title, &item.Snippet, &item.Source, &item.Content, &item.DocumentID, &item.ChunkIndex, &item.ContentOrigin); err != nil {
			return nil, retrievalError("sql_scan_failed")
		}
		items = append(items, item)
	}
	if rows.Err() != nil {
		return nil, retrievalError("sql_rows_failed")
	}
	if rows.Close() != nil {
		return nil, retrievalError("sql_rows_failed")
	}
	return items, nil
}

func (s *MySQLStore) knowledgeChunksByIDs(ctx context.Context, ids []string) ([]domain.Citation, error) {
	ids = uniqueTerms(ids, len(ids))
	if len(ids) == 0 {
		return []domain.Citation{}, nil
	}
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	items, err := s.readKnowledge(ctx, knowledgeSelect+` WHERE chunk_id IN (`+strings.TrimRight(strings.Repeat("?,", len(ids)), ",")+`)`, args...)
	if err != nil {
		return nil, err
	}
	// Stale/missing vector IDs are an explicit hydrate failure, not an empty success.
	if len(items) != len(ids) {
		return nil, retrievalError("hydrate_missing_chunks")
	}
	return items, nil
}

// MigrateKnowledgeEvidence is incremental and idempotent; it does not backfill text or touch vectors.
func (s *MySQLStore) MigrateKnowledgeEvidence(ctx context.Context) error {
	columns := []struct{ name, ddl string }{
		{"content", "MEDIUMTEXT NULL"}, {"document_id", "VARCHAR(64) NULL"},
		{"chunk_index", "INT NULL"}, {"content_origin", "VARCHAR(32) NOT NULL DEFAULT ''"},
	}
	for _, column := range columns {
		exists, err := s.columnExists(ctx, "knowledge_chunks", column.name)
		if err != nil {
			return err
		}
		if !exists {
			if _, err := s.db.ExecContext(ctx, "ALTER TABLE knowledge_chunks ADD COLUMN "+column.name+" "+column.ddl); err != nil {
				return err
			}
		}
	}
	exists, err := s.indexExists(ctx, "knowledge_chunks", "idx_knowledge_chunks_document_order")
	if err != nil {
		return err
	}
	if !exists {
		_, err = s.db.ExecContext(ctx, "CREATE INDEX idx_knowledge_chunks_document_order ON knowledge_chunks (document_id, chunk_index)")
	}
	return err
}

// Resolve upload legacy source only as document ID, never as product binding.
func knowledgeScopeSQL(productID string) (string, []any) {
	docRef := `d.document_id=COALESCE(NULLIF(knowledge_chunks.document_id,''),knowledge_chunks.source)`
	if productID != "" {
		return `EXISTS (SELECT 1 FROM knowledge_documents d WHERE ` + docRef + ` AND d.product_id=? AND ` + publicDocument + `)`, []any{productID}
	}
	return `NOT EXISTS (SELECT 1 FROM knowledge_documents d WHERE ` + docRef + ` AND NOT (` + publicDocument + `))
 AND (knowledge_chunks.document_id IS NULL OR knowledge_chunks.document_id='' OR EXISTS(SELECT 1 FROM knowledge_documents d WHERE d.document_id=knowledge_chunks.document_id AND ` + publicDocument + `))
 AND NOT EXISTS(SELECT 1 FROM knowledge_documents legacy WHERE legacy.document_id=REPLACE(knowledge_chunks.chunk_id,'_ck_','_doc_') AND legacy.status<>'indexed')`, nil
}
