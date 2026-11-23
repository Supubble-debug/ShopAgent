-- Incremental, idempotent MySQL migration. Select the intended database first.
-- Does not recover legacy text and does not touch Milvus.
-- Equivalent to: go run ./cmd/rag-maintenance -migrate
SET @rag_ddl = IF((SELECT COUNT(*) FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='knowledge_chunks' AND COLUMN_NAME='content')=0, 'ALTER TABLE knowledge_chunks ADD COLUMN content MEDIUMTEXT NULL', 'SELECT 1');
PREPARE rag_stmt FROM @rag_ddl;
EXECUTE rag_stmt;
DEALLOCATE PREPARE rag_stmt;
SET @rag_ddl = IF((SELECT COUNT(*) FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='knowledge_chunks' AND COLUMN_NAME='document_id')=0, 'ALTER TABLE knowledge_chunks ADD COLUMN document_id VARCHAR(64) NULL', 'SELECT 1');
PREPARE rag_stmt FROM @rag_ddl;
EXECUTE rag_stmt;
DEALLOCATE PREPARE rag_stmt;
SET @rag_ddl = IF((SELECT COUNT(*) FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='knowledge_chunks' AND COLUMN_NAME='chunk_index')=0, 'ALTER TABLE knowledge_chunks ADD COLUMN chunk_index INT NULL', 'SELECT 1');
PREPARE rag_stmt FROM @rag_ddl;
EXECUTE rag_stmt;
DEALLOCATE PREPARE rag_stmt;
SET @rag_ddl = IF((SELECT COUNT(*) FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='knowledge_chunks' AND COLUMN_NAME='content_origin')=0, 'ALTER TABLE knowledge_chunks ADD COLUMN content_origin VARCHAR(32) NOT NULL DEFAULT ''''', 'SELECT 1');
PREPARE rag_stmt FROM @rag_ddl;
EXECUTE rag_stmt;
DEALLOCATE PREPARE rag_stmt;
SET @rag_ddl = IF((SELECT COUNT(*) FROM information_schema.STATISTICS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='knowledge_chunks' AND INDEX_NAME='idx_knowledge_chunks_document_order')=0, 'CREATE INDEX idx_knowledge_chunks_document_order ON knowledge_chunks (document_id, chunk_index)', 'SELECT 1');
PREPARE rag_stmt FROM @rag_ddl;
EXECUTE rag_stmt;
DEALLOCATE PREPARE rag_stmt;
