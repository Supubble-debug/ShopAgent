package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Reads the original Run/lease; never takes over, renews or allocates identities.
func (s *MySQLStore) RunExecutionDeadline(ctx context.Context, accountID, runID string) (time.Time, error) {
	started := time.Now()
	var running bool
	var micros sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT ar.status='running',TIMESTAMPDIFF(MICROSECOND,NOW(6),rs.deadline_at) FROM agent_runs ar LEFT JOIN agent_run_streams rs ON rs.run_id=ar.run_id WHERE ar.run_id=? AND ar.account_id=?`, runID, accountID).Scan(&running, &micros)
	if err != nil {
		return time.Time{}, errors.New("run_execution_unavailable")
	}
	if !running || micros.Valid && micros.Int64 <= 0 {
		return time.Time{}, errors.New("run_execution_stopped")
	}
	if micros.Valid {
		return started.Add(time.Duration(micros.Int64) * time.Microsecond), nil
	}
	return time.Time{}, nil // legacy/non-text running Run has no text execution lease
}
func (s *MySQLStore) CheckRunExecution(ctx context.Context, accountID, runID string) error {
	_, err := s.RunExecutionDeadline(ctx, accountID, runID)
	return err
}
