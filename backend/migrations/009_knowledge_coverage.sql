-- Additive only. Empty state means legacy history is not recorded, not explicit consent.
SET @coverage_ddl = IF((SELECT COUNT(*) FROM information_schema.COLUMNS WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='knowledge_documents' AND COLUMN_NAME='product_link_state')=0, 'ALTER TABLE knowledge_documents ADD COLUMN product_link_state VARCHAR(32) NOT NULL DEFAULT ''''', 'SELECT 1');
PREPARE coverage_stmt FROM @coverage_ddl;
EXECUTE coverage_stmt;
DEALLOCATE PREPARE coverage_stmt;
