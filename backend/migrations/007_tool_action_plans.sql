-- Additive metadata only. Legacy operation keys, requests and results are untouched.
CREATE TABLE IF NOT EXISTS agent_tool_action_plans (
 account_id VARCHAR(64) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NOT NULL,
 run_id VARCHAR(64) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NOT NULL,
 plan_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 target_id VARCHAR(64) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NOT NULL,
 mode VARCHAR(16) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 source_hash CHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 plan_json MEDIUMTEXT NOT NULL,
 created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
 retired_at DATETIME(6) NULL,
 PRIMARY KEY(account_id,run_id),
 UNIQUE KEY uk_action_plan_id(account_id,plan_id),
 CONSTRAINT chk_action_plan_json CHECK(JSON_VALID(plan_json))
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS agent_tool_actions (
 account_id VARCHAR(64) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NOT NULL,
 action_ref VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 run_id VARCHAR(64) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NOT NULL,
 operation_id VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
 action_index INT NOT NULL,
 depends_on VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL DEFAULT '',
 confirmed_at DATETIME(6) NULL,
 created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
 PRIMARY KEY(account_id,action_ref),
 UNIQUE KEY uk_action_index(account_id,run_id,action_index),
 UNIQUE KEY uk_action_operation(account_id,operation_id),
 CONSTRAINT fk_action_plan FOREIGN KEY(account_id,run_id) REFERENCES agent_tool_action_plans(account_id,run_id),
 CONSTRAINT fk_action_operation FOREIGN KEY(account_id,operation_id) REFERENCES agent_tool_operations(account_id,operation_id)
) ENGINE=InnoDB;
