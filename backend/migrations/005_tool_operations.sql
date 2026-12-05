-- Durable identities outlive retries, Runs and result retention. Never cascade/delete.
CREATE TABLE IF NOT EXISTS agent_tool_operations (
  account_id VARCHAR(64) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NOT NULL,
  operation_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  run_id VARCHAR(64) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NOT NULL,
  tool VARCHAR(32) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  intent_slot VARBINARY(800) NOT NULL,
  request_hash CHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  request_json MEDIUMTEXT CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NOT NULL,
  created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
  retired_at DATETIME(6) NULL,
  PRIMARY KEY (account_id, operation_id),
  UNIQUE KEY uk_tool_operation_intent (account_id, run_id, tool, intent_slot),
  CONSTRAINT chk_tool_operation_request CHECK (JSON_VALID(request_json))
) ENGINE=InnoDB;

-- The placeholder is invisible until the business transaction commits a complete
-- versioned snapshot. A failed transaction removes both claim and business writes.
CREATE TABLE IF NOT EXISTS agent_tool_operation_results (
  account_id VARCHAR(64) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NOT NULL,
  operation_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
  result_version INT NOT NULL,
  result_json JSON NULL,
  created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
  completed_at DATETIME(6) NULL,
  PRIMARY KEY (account_id, operation_id),
  CONSTRAINT fk_tool_operation_result FOREIGN KEY (account_id, operation_id)
    REFERENCES agent_tool_operations(account_id, operation_id)
) ENGINE=InnoDB;
