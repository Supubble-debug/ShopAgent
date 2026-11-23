-- Text execution lease and replay cursor. Runs without this row are historical
-- or belong to the unchanged realtime voice path.
CREATE TABLE IF NOT EXISTS agent_run_streams (
  run_id VARCHAR(64) NOT NULL PRIMARY KEY,
  last_seq BIGINT NOT NULL DEFAULT 0,
  replay_floor BIGINT NOT NULL DEFAULT 0,
  deadline_at DATETIME(6) NOT NULL,
  finished_at DATETIME(6) NULL,
  INDEX idx_run_stream_deadline (deadline_at),
  INDEX idx_run_stream_finished (finished_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS agent_run_output_events (
  run_id VARCHAR(64) NOT NULL,
  seq BIGINT NOT NULL,
  payload JSON NOT NULL,
  created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
  PRIMARY KEY (run_id, seq)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

-- All pre-v8 persisted runs are text runs (realtime voice creates no agent_run).
-- Old running executions cannot be resumed after upgrading. Expire them on the
-- first maintenance pass instead of leaving them running indefinitely.
INSERT IGNORE INTO agent_run_streams(run_id,deadline_at)
SELECT run_id,NOW(6) FROM agent_runs WHERE status='running';
