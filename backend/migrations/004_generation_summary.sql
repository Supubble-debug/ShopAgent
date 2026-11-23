-- Repeatable incremental migration. NULL means historical state unrecorded.
SET @generation_column_exists = (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='agent_runs' AND column_name='generation_json');
SET @generation_ddl = IF(@generation_column_exists=0, 'ALTER TABLE agent_runs ADD COLUMN generation_json JSON NULL', 'SELECT 1');
PREPARE generation_stmt FROM @generation_ddl;
EXECUTE generation_stmt;
DEALLOCATE PREPARE generation_stmt;
