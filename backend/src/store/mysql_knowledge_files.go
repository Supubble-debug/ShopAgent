package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
	"github.com/LYP-leo/xzxg-shop/backend/src/rag"
)

func (s *MySQLStore) filterKnowledgeCandidatesByProductFacets(ctx context.Context, query string, candidates []rag.Candidate) ([]rag.Candidate, error) {
	if query == "" || len(candidates) == 0 {
		return candidates, nil
	}
	products := make(map[string]domain.ProductCard)
	for _, candidate := range candidates {
		if !strings.HasPrefix(candidate.Source, "p_") {
			continue
		}
		if _, ok := products[candidate.Source]; ok {
			continue
		}
		product, err := scanProductCard(s.db.QueryRowContext(ctx, productCardSelect()+` WHERE p.product_id = ?`, candidate.Source))
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return candidates, retrievalError("facet_read_failed")
		}
		products[candidate.Source] = product
	}
	if len(products) == 0 {
		return candidates, nil
	}
	items := make([]domain.ProductCard, 0, len(products))
	for _, product := range products {
		items = append(items, product)
	}
	constraint := parseProductSearchConstraint(query, items)
	if len(constraint.brands) == 0 && len(constraint.categories) == 0 {
		return candidates, nil
	}
	filtered := make([]rag.Candidate, 0, len(candidates))
	for _, candidate := range candidates {
		product, ok := products[candidate.Source]
		if !ok {
			filtered = append(filtered, candidate)
			continue
		}
		if _, ok := scoreProductSearchCandidate(product, constraint); ok {
			filtered = append(filtered, candidate)
		}
	}
	if len(filtered) == 0 {
		return candidates, nil
	}
	return filtered, nil
}

func (s *MySQLStore) ListMerchantDocuments(ctx context.Context, merchantID string) []domain.KnowledgeDocument {
	items, _ := s.ListMerchantDocumentsPage(ctx, merchantID, 1, 100)
	return items
}

func (s *MySQLStore) ListMerchantDocumentsPage(ctx context.Context, merchantID string, page int, pageSize int) ([]domain.KnowledgeDocument, int) {
	page, pageSize = normalizePage(page, pageSize)
	total := s.countRowsWhere(ctx, "knowledge_documents", "merchant_id = ?", merchantID)
	rows, err := s.db.QueryContext(ctx, `
		SELECT document_id, merchant_id, title, doc_type, status, chunk_count, source_url, content_hash, created_at
		FROM knowledge_documents
		WHERE merchant_id = ?
		ORDER BY created_at DESC, document_id DESC
		LIMIT ? OFFSET ?
	`, merchantID, pageSize, pageOffset(page, pageSize))
	if err != nil {
		return nil, 0
	}
	defer rows.Close()

	items := make([]domain.KnowledgeDocument, 0)
	for rows.Next() {
		var item domain.KnowledgeDocument
		if err := rows.Scan(&item.DocumentID, &item.MerchantID, &item.Title, &item.DocType, &item.Status, &item.ChunkCount, &item.SourceURL, &item.ContentHash, &item.CreatedAt); err != nil {
			return nil, 0
		}
		items = append(items, item)
	}
	return items, total
}

func (s *MySQLStore) ListAllDocuments(ctx context.Context) []domain.KnowledgeDocument {
	rows, err := s.db.QueryContext(ctx, `
		SELECT document_id, merchant_id, title, doc_type, status, chunk_count, source_url, content_hash, created_at
		FROM knowledge_documents
		ORDER BY created_at DESC, document_id DESC
	`)
	if err != nil {
		return nil
	}
	defer rows.Close()

	items := make([]domain.KnowledgeDocument, 0)
	for rows.Next() {
		var item domain.KnowledgeDocument
		if err := rows.Scan(&item.DocumentID, &item.MerchantID, &item.Title, &item.DocType, &item.Status, &item.ChunkCount, &item.SourceURL, &item.ContentHash, &item.CreatedAt); err != nil {
			return nil
		}
		items = append(items, item)
	}
	return items
}

func (s *MySQLStore) ListAllDocumentsPage(ctx context.Context, page int, pageSize int) ([]domain.KnowledgeDocument, int) {
	page, pageSize = normalizePage(page, pageSize)
	total := s.countRows(ctx, "knowledge_documents")
	rows, err := s.db.QueryContext(ctx, `
		SELECT document_id, merchant_id, title, doc_type, status, chunk_count, source_url, content_hash, created_at
		FROM knowledge_documents
		ORDER BY created_at DESC, document_id DESC
		LIMIT ? OFFSET ?
	`, pageSize, pageOffset(page, pageSize))
	if err != nil {
		return nil, 0
	}
	defer rows.Close()

	items := make([]domain.KnowledgeDocument, 0)
	for rows.Next() {
		var item domain.KnowledgeDocument
		if err := rows.Scan(&item.DocumentID, &item.MerchantID, &item.Title, &item.DocType, &item.Status, &item.ChunkCount, &item.SourceURL, &item.ContentHash, &item.CreatedAt); err != nil {
			return nil, 0
		}
		items = append(items, item)
	}
	return items, total
}

func (s *MySQLStore) CreateMerchantDocument(ctx context.Context, input domain.KnowledgeDocumentInput) (domain.KnowledgeDocument, error) {
	input.Title = strings.TrimSpace(input.Title)
	input.Content = strings.TrimSpace(input.Content)
	input.DocType = strings.TrimSpace(input.DocType)
	input.SourceURL = strings.TrimSpace(input.SourceURL)
	input.ContentHash = strings.TrimSpace(input.ContentHash)
	if input.ContentHash == "" {
		input.ContentHash = contentHash(input.Content)
	}
	chunks := rag.SplitDocument(input.Title, input.Content, input.DocType)
	if len(chunks) == 0 {
		chunks = []rag.ChunkDraft{{Title: input.Title, Content: input.Content, Snippet: rag.Snippet(input.Content, rag.DefaultSnippetRunes), SortOrder: 10}}
	}
	metadataJSON := "{}"
	if len(input.Metadata) > 0 {
		if data, err := json.Marshal(input.Metadata); err == nil {
			metadataJSON = string(data)
		}
	}
	now := time.Now()
	document := domain.KnowledgeDocument{
		DocumentID:  nextID("doc"),
		MerchantID:  input.MerchantID,
		Title:       input.Title,
		DocType:     input.DocType,
		Status:      "indexed",
		ChunkCount:  len(chunks),
		SourceURL:   input.SourceURL,
		ContentHash: input.ContentHash,
		CreatedAt:   now,
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.KnowledgeDocument{}, err
	}
	defer tx.Rollback()
	if err = lockMerchant(ctx, tx, input.MerchantID); err != nil {
		return domain.KnowledgeDocument{}, err
	}
	if input.ProductID != "" {
		if err = checkProduct(ctx, tx, input.MerchantID, input.ProductID); err != nil {
			return domain.KnowledgeDocument{}, err
		}
	}
	if !input.ForceReindex {
		var existingID string
		e := tx.QueryRowContext(ctx, `SELECT document_id FROM knowledge_documents WHERE merchant_id=? AND content_hash=? AND content_hash<>'' ORDER BY created_at DESC,document_id DESC LIMIT 1 FOR UPDATE`, input.MerchantID, input.ContentHash).Scan(&existingID)
		if e == nil {
			if input.ProductID != "" {
				if err = bindDocumentTx(ctx, tx, input.MerchantID, existingID, input.ProductID, nil); err != nil {
					return domain.KnowledgeDocument{}, err
				}
			}
			existing, err := readDocument(ctx, tx, input.MerchantID, existingID)
			if err != nil {
				return domain.KnowledgeDocument{}, err
			}
			if err = tx.Commit(); err != nil {
				return domain.KnowledgeDocument{}, err
			}
			return existing, nil
		}
		if !errors.Is(e, sql.ErrNoRows) {
			return domain.KnowledgeDocument{}, e
		}
	}

	_, err = tx.ExecContext(ctx, `
		INSERT INTO knowledge_documents (
			document_id, merchant_id, title, doc_type, content, status, chunk_count, source_url, content_hash, metadata_json, created_at, updated_at, product_id,product_link_state
		)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULLIF(?,''),?)
	`, document.DocumentID, document.MerchantID, document.Title, document.DocType, input.Content, document.Status, document.ChunkCount, document.SourceURL, document.ContentHash, metadataJSON, now, now, input.ProductID, map[bool]string{true: "bound", false: "independent"}[input.ProductID != ""])
	if err != nil {
		return domain.KnowledgeDocument{}, fmt.Errorf("insert knowledge document: %w", err)
	}
	for index, chunk := range chunks {
		_, err = tx.ExecContext(ctx, `
   INSERT INTO knowledge_chunks (chunk_id, title, snippet, source, sort_order, created_at, updated_at, content, document_id, chunk_index, content_origin)
   VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
  `, nextID("ck"), chunk.Title, chunk.Snippet, document.DocumentID, chunk.SortOrder, now, now, chunk.Content, document.DocumentID, index, "document")
		if err != nil {
			return domain.KnowledgeDocument{}, fmt.Errorf("insert knowledge chunk: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return domain.KnowledgeDocument{}, err
	}
	document.ProductID = input.ProductID
	return document, nil
}

func (s *MySQLStore) getKnowledgeDocumentByHash(ctx context.Context, merchantID string, hash string) (domain.KnowledgeDocument, bool) {
	var item domain.KnowledgeDocument
	err := s.db.QueryRowContext(ctx, `
		SELECT document_id, merchant_id, title, doc_type, status, chunk_count, source_url, content_hash, created_at
		FROM knowledge_documents
		WHERE merchant_id = ? AND content_hash = ? AND content_hash <> ''
		ORDER BY created_at DESC, document_id DESC
		LIMIT 1
	`, merchantID, hash).Scan(&item.DocumentID, &item.MerchantID, &item.Title, &item.DocType, &item.Status, &item.ChunkCount, &item.SourceURL, &item.ContentHash, &item.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.KnowledgeDocument{}, false
	}
	return item, err == nil
}

func (s *MySQLStore) CreateStoredFile(ctx context.Context, input domain.StoredFileInput) (domain.StoredFile, error) {
	if input.FileID == "" {
		input.FileID = nextID("file")
	}
	if input.StorageProvider == "" {
		input.StorageProvider = "minio"
	}
	now := time.Now()
	file := domain.StoredFile{
		FileID:          input.FileID,
		AccountID:       input.AccountID,
		ObjectKey:       input.ObjectKey,
		URL:             input.URL,
		MimeType:        input.MimeType,
		SizeBytes:       input.SizeBytes,
		ContentHash:     input.ContentHash,
		StorageProvider: input.StorageProvider,
		SourceURL:       input.SourceURL,
		CreatedAt:       now,
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO stored_files (file_id, account_id, object_key, url, mime_type, size_bytes, content_hash, storage_provider, source_url, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, file.FileID, file.AccountID, file.ObjectKey, file.URL, file.MimeType, file.SizeBytes, file.ContentHash, file.StorageProvider, file.SourceURL, file.CreatedAt)
	if err != nil {
		return domain.StoredFile{}, fmt.Errorf("insert stored file: %w", err)
	}
	return file, nil
}

func (s *MySQLStore) GetStoredFile(ctx context.Context, fileID string) (domain.StoredFile, bool) {
	var file domain.StoredFile
	err := s.db.QueryRowContext(ctx, `
		SELECT file_id, account_id, object_key, url, mime_type, size_bytes, content_hash, storage_provider, source_url, created_at
		FROM stored_files
		WHERE file_id = ?
	`, fileID).Scan(
		&file.FileID,
		&file.AccountID,
		&file.ObjectKey,
		&file.URL,
		&file.MimeType,
		&file.SizeBytes,
		&file.ContentHash,
		&file.StorageProvider,
		&file.SourceURL,
		&file.CreatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.StoredFile{}, false
	}
	return file, err == nil
}

func (s *MySQLStore) knowledgeVectorRows(ctx context.Context) []map[string]any {
	rows, err := s.db.QueryContext(ctx, `
		SELECT chunk_id, title, COALESCE(NULLIF(content, ''), snippet), source, sort_order
		FROM knowledge_chunks
		ORDER BY sort_order, chunk_id
	`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	out := make([]map[string]any, 0)
	for rows.Next() {
		var chunkID, title, snippet, source string
		var sortOrder int
		if err := rows.Scan(&chunkID, &title, &snippet, &source, &sortOrder); err != nil {
			return nil
		}
		row := map[string]any{
			"chunk_id":      chunkID,
			"source":        source,
			"source_type":   sourceTypeForKnowledge(source),
			"doc_type":      docTypeForChunk(chunkID),
			"quality_score": 0.8,
			"created_at_ts": time.Now().Unix(),
			"search_text":   strings.Join([]string{title, snippet}, "\n"),
		}
		if strings.HasPrefix(source, "p_") {
			if product, ok := s.GetProduct(ctx, source); ok {
				row["product_id"] = product.ProductID
				row["merchant_id"] = product.MerchantID
				row["category_id"] = product.CategoryID
				row["brand"] = product.Brand
			}
		}
		out = append(out, row)
	}
	return out
}

func sourceTypeForKnowledge(source string) string {
	if strings.HasPrefix(source, "p_") {
		return "product"
	}
	if strings.HasPrefix(source, "doc_") {
		return "merchant_doc"
	}
	return "platform_doc"
}

func docTypeForChunk(chunkID string) string {
	switch {
	case strings.Contains(chunkID, "_faq_"):
		return "faq"
	case strings.Contains(chunkID, "_review_"):
		return "review"
	case strings.Contains(chunkID, "_marketing"):
		return "product_desc"
	default:
		return "document"
	}
}
