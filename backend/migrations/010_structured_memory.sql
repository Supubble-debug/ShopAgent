-- Additive only. Source chat, tool events and business state remain untouched.
CREATE TABLE IF NOT EXISTS conversation_memory_state (
 account_id VARCHAR(64) NOT NULL,
 session_id VARCHAR(64) NOT NULL,
 version BIGINT NOT NULL DEFAULT 0,
 lease_token VARCHAR(64) NOT NULL DEFAULT '',
 lease_until DATETIME(6) NULL,
 updated_at DATETIME(6) NOT NULL,
 PRIMARY KEY(account_id,session_id)
);
CREATE TABLE IF NOT EXISTS conversation_memory_coverage (
 account_id VARCHAR(64) NOT NULL,
 session_id VARCHAR(64) NOT NULL,
 run_id VARCHAR(64) NOT NULL,
 source_hash VARCHAR(64) NOT NULL,
 next_offset INT NOT NULL,
 complete BOOLEAN NOT NULL DEFAULT FALSE,
 version BIGINT NOT NULL,
 updated_at DATETIME(6) NOT NULL,
 PRIMARY KEY(account_id,session_id,run_id)
);
CREATE TABLE IF NOT EXISTS conversation_memories (
 sequence_id BIGINT NOT NULL AUTO_INCREMENT,
 memory_id VARCHAR(64) NOT NULL,
 account_id VARCHAR(64) NOT NULL,
 session_id VARCHAR(64) NOT NULL,
 run_id VARCHAR(64) NOT NULL,
 start_offset INT NOT NULL,
 end_offset INT NOT NULL,
 payload JSON NOT NULL,
 PRIMARY KEY(sequence_id),
 UNIQUE KEY memory_identity(memory_id),
 UNIQUE KEY source_chunk(account_id,session_id,run_id,start_offset),
 KEY session_page(account_id,session_id,sequence_id)
);
