package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

func (s *MySQLStore) MigrateGeneration(ctx context.Context) error {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='agent_runs' AND column_name='generation_json'`).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		_, err := s.db.ExecContext(ctx, `ALTER TABLE agent_runs ADD COLUMN generation_json JSON NULL`)
		return err
	}
	return nil
}

// One atomic snapshot; cancellation wins any race with a finishing request.
func (s *MySQLStore) FinalizeRun(ctx context.Context, accountID, runID string, status domain.RunStatus, content, blocks, followups, segments string, g domain.GenerationSummary) (domain.AgentRun, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.AgentRun{}, err
	}
	defer tx.Rollback()
	var current string
	if err = tx.QueryRowContext(ctx, `SELECT status FROM agent_runs WHERE run_id=? AND account_id=? FOR UPDATE`, runID, accountID).Scan(&current); err != nil {
		return domain.AgentRun{}, err
	}
	if current == "canceled" {
		status = domain.RunStatusCanceled
		g.Canceled = true
		g.TerminationReason = "user_canceled"
	} else if current != "running" {
		return domain.AgentRun{}, errors.New("run_already_finalized")
	}
	data, err := json.Marshal(g)
	if err != nil {
		return domain.AgentRun{}, err
	}
	_, err = tx.ExecContext(ctx, `UPDATE agent_runs SET status=?,content=?,blocks_json=CAST(? AS JSON),followups_json=CAST(? AS JSON),segments_json=CAST(? AS JSON),generation_json=CAST(? AS JSON),updated_at=NOW(6) WHERE run_id=? AND account_id=?`, string(status), content, emptyJSON(blocks), emptyJSON(followups), emptyJSON(segments), string(data), runID, accountID)
	if err != nil {
		return domain.AgentRun{}, err
	}
	if err = tx.Commit(); err != nil {
		return domain.AgentRun{}, err
	}
	r, ok := s.getRun(ctx, runID)
	if !ok {
		return r, fmt.Errorf("finalized_run_read_failed")
	}
	return r, nil
}

func (s *MySQLStore) GetAgentRun(ctx context.Context, accountID, runID string) (domain.AgentRun, bool) {
	r, ok := s.getRun(ctx, runID)
	return r, ok && (accountID == "" || accountID == r.AccountID)
}
func (s *MySQLStore) UpdateRunDelivery(ctx context.Context, accountID, runID, delivery string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE agent_runs SET generation_json=JSON_SET(generation_json,'$.delivery_status',?),updated_at=NOW(6) WHERE account_id=? AND run_id=? AND generation_json IS NOT NULL`, delivery, accountID, runID)
	return err
}
