-- Idempotent additive migration. Select the intended database explicitly.
-- Historical rows stay NULL. No title/source heuristic or vector modification.
SET @link_ddl = IF((SELECT COUNT(*) FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='knowledge_documents' AND COLUMN_NAME='product_id')=0, 'ALTER TABLE knowledge_documents ADD COLUMN product_id VARCHAR(64) NULL', 'SELECT 1');
PREPARE link_stmt FROM @link_ddl;
EXECUTE link_stmt;
DEALLOCATE PREPARE link_stmt;
SET @link_ddl = IF((SELECT COUNT(*) FROM information_schema.STATISTICS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='knowledge_documents' AND INDEX_NAME='idx_knowledge_documents_product')=0, 'CREATE INDEX idx_knowledge_documents_product ON knowledge_documents (product_id)', 'SELECT 1');
PREPARE link_stmt FROM @link_ddl;
EXECUTE link_stmt;
DEALLOCATE PREPARE link_stmt;
