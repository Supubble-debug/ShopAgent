package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/LYP-leo/xzxg-shop/backend/migrations"
	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

var ErrRunTerminal = errors.New("run_already_finalized")
var ErrRunCursor = errors.New("invalid_run_cursor")

const runSelect = `SELECT run_id,session_id,message_id,account_id,status,trace_id,COALESCE(content,''),COALESCE(CAST(blocks_json AS CHAR),''),COALESCE(CAST(followups_json AS CHAR),''),COALESCE(CAST(segments_json AS CHAR),''),COALESCE(CAST(generation_json AS CHAR),''),created_at,updated_at FROM agent_runs `

func (s *MySQLStore) MigrateRunOutput(ctx context.Context) error {
	for _, stmt := range splitSQLStatements(migrations.RunOutput) {
		if strings.TrimSpace(stmt) != "" {
			if _, err := s.db.ExecContext(ctx, stmt); err != nil {
				return err
			}
		}
	}
	return nil
}

// Lock the run first everywhere (including cancellation/expiry). A batch and its
// snapshot are one commit; a terminal event can never precede the final result.
func (s *MySQLStore) CommitRunOutput(ctx context.Context, snapshot domain.AgentRun, events []domain.SSEEvent, terminal bool) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var status string
	if err = tx.QueryRowContext(ctx, `SELECT status FROM agent_runs WHERE run_id=? AND account_id=? FOR UPDATE`, snapshot.RunID, snapshot.AccountID).Scan(&status); err != nil {
		return err
	}
	if status != "running" {
		return ErrRunTerminal
	}
	var seq int64
	var expired bool
	if err = tx.QueryRowContext(ctx, `SELECT last_seq,deadline_at<=NOW(6) FROM agent_run_streams WHERE run_id=? FOR UPDATE`, snapshot.RunID).Scan(&seq, &expired); err != nil {
		return err
	}
	if expired {
		// A late worker must never overwrite the last durable snapshot or complete
		// successfully after its execution lease has expired.
		snapshot, err = scanAgentRun(tx.QueryRowContext(ctx, runSelect+`WHERE run_id=?`, snapshot.RunID))
		if err != nil {
			return err
		}
		failRun(&snapshot, "execution_expired")
		events, terminal = nil, true
	}
	if terminal {
		if (snapshot.Status != domain.RunStatusCompleted && snapshot.Status != domain.RunStatusFailed && snapshot.Status != domain.RunStatusCanceled) || snapshot.Generation == nil {
			return errors.New("invalid_terminal_snapshot")
		}
		events = append(events, domain.SSEEvent{Type: "message_end", RunID: snapshot.RunID, RunStatus: snapshot.Status, Generation: snapshot.Generation, Snapshot: &snapshot})
	} else {
		snapshot.Status = domain.RunStatusRunning
	}
	if err = saveOutputTx(ctx, tx, snapshot, events, seq, terminal); err != nil {
		return err
	}
	return tx.Commit()
}

func saveOutputTx(ctx context.Context, tx *sql.Tx, snapshot domain.AgentRun, events []domain.SSEEvent, seq int64, terminal bool) error {
	blocks, _ := json.Marshal(snapshot.Blocks)
	followups, _ := json.Marshal(snapshot.Followups)
	segments, _ := json.Marshal(snapshot.Segments)
	generation, _ := json.Marshal(snapshot.Generation)
	_, err := tx.ExecContext(ctx, `UPDATE agent_runs SET status=?,content=?,blocks_json=CAST(? AS JSON),followups_json=CAST(? AS JSON),segments_json=CAST(? AS JSON),generation_json=CAST(? AS JSON),updated_at=NOW(6) WHERE run_id=? AND account_id=?`, snapshot.Status, snapshot.Content, string(blocks), string(followups), string(segments), string(generation), snapshot.RunID, snapshot.AccountID)
	if err != nil {
		return err
	}
	values := make([]string, 0, len(events))
	args := make([]any, 0, 3*len(events))
	for _, e := range events {
		seq++
		e.Seq, e.RunID = seq, snapshot.RunID
		payload, err := json.Marshal(e)
		if err != nil {
			return err
		}
		values = append(values, "(?,?,CAST(? AS JSON))")
		args = append(args, snapshot.RunID, seq, string(payload))
	}
	if len(values) > 0 {
		if _, err = tx.ExecContext(ctx, `INSERT INTO agent_run_output_events(run_id,seq,payload) VALUES `+strings.Join(values, ","), args...); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, `UPDATE agent_run_streams SET last_seq=?,finished_at=IF(?,NOW(6),finished_at) WHERE run_id=?`, seq, terminal, snapshot.RunID)
	return err
}

func failRun(r *domain.AgentRun, reason string) {
	r.Status = domain.RunStatusFailed
	r.Generation = &domain.GenerationSummary{GenerationStatus: "error", TerminationReason: reason, HadPartialOutput: r.Content != "", AnswerQuality: "unknown", DeliveryStatus: "persisted"}
}

func (s *MySQLStore) CancelTextRun(ctx context.Context, accountID, runID string) (domain.AgentRun, error) {
	return s.stopTextRun(ctx, accountID, runID, false)
}

func (s *MySQLStore) stopTextRun(ctx context.Context, accountID, runID string, onlyExpired bool) (domain.AgentRun, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.AgentRun{}, err
	}
	defer tx.Rollback()
	r, err := scanAgentRun(tx.QueryRowContext(ctx, runSelect+`WHERE run_id=? AND account_id=? FOR UPDATE`, runID, accountID))
	if err != nil {
		return r, err
	}
	if r.Status != domain.RunStatusRunning {
		return r, nil
	}
	var seq int64
	var expired bool
	if err = tx.QueryRowContext(ctx, `SELECT last_seq,deadline_at<=NOW(6) FROM agent_run_streams WHERE run_id=? FOR UPDATE`, runID).Scan(&seq, &expired); err != nil {
		return r, err
	}
	if onlyExpired && !expired {
		return r, nil
	}
	if onlyExpired {
		failRun(&r, "execution_expired")
	} else {
		r.Status = domain.RunStatusCanceled
		r.Generation = &domain.GenerationSummary{GenerationStatus: "partial", Canceled: true, TerminationReason: "user_canceled", HadPartialOutput: r.Content != "", AnswerQuality: "unknown", DeliveryStatus: "persisted"}
	}
	e := domain.SSEEvent{Type: "message_end", RunID: runID, RunStatus: r.Status, Generation: r.Generation, Snapshot: &r}
	if err = saveOutputTx(ctx, tx, r, []domain.SSEEvent{e}, seq, true); err != nil {
		return r, err
	}
	return r, tx.Commit()
}

// Repeatable-read keeps cursor, status, snapshot and replay batch consistent.
// Every subsequent poll starts from the last emitted seq: there is no handoff
// between historical and live delivery, and therefore no lost-wakeup window.
func (s *MySQLStore) ReadRunOutput(ctx context.Context, accountID, runID string, after int64) (domain.RunOutput, error) {
	var out domain.RunOutput
	if after < 0 {
		return out, ErrRunCursor
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	out.Snapshot, err = scanAgentRun(tx.QueryRowContext(ctx, runSelect+`WHERE run_id=? AND account_id=?`, runID, accountID))
	if err != nil {
		return out, err
	}
	var floor int64
	var expired bool
	err = tx.QueryRowContext(ctx, `SELECT last_seq,replay_floor,deadline_at<=NOW(6) FROM agent_run_streams WHERE run_id=?`, runID).Scan(&out.LastSeq, &floor, &expired)
	if errors.Is(err, sql.ErrNoRows) {
		out.Reset = true
		return out, nil
	}
	if err != nil {
		return out, err
	}
	if expired && out.Snapshot.Status == domain.RunStatusRunning {
		_ = tx.Rollback()
		if _, err = s.stopTextRun(ctx, accountID, runID, true); err != nil {
			return out, err
		}
		return s.ReadRunOutput(ctx, accountID, runID, after)
	}
	out.Enabled = true
	if after > out.LastSeq {
		return out, ErrRunCursor
	}
	if after < floor {
		out.Reset = true
		return out, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT payload FROM agent_run_output_events WHERE run_id=? AND seq>? ORDER BY seq LIMIT 256`, runID, after)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var payload []byte
		var e domain.SSEEvent
		if err = rows.Scan(&payload); err != nil {
			return out, err
		}
		if err = json.Unmarshal(payload, &e); err != nil {
			return out, err
		}
		if e.Seq != after+int64(len(out.Events))+1 {
			out.Reset = true
			out.Events = nil
			return out, nil
		}
		out.Events = append(out.Events, e)
	}
	if err = rows.Err(); err != nil {
		return out, err
	}
	if len(out.Events) == 0 && after < out.LastSeq {
		out.Reset = true
	}
	return out, nil
}

// Called on startup and every minute. Fixed five-minute leases bound orphaned
// running state across process restarts without attempting tool checkpoints.
func (s *MySQLStore) MaintainRunOutput(ctx context.Context) error {
	rows, err := s.db.QueryContext(ctx, `SELECT r.account_id,r.run_id FROM agent_runs r JOIN agent_run_streams s ON s.run_id=r.run_id WHERE r.status='running' AND s.deadline_at<=NOW(6) LIMIT 256`)
	if err != nil {
		return err
	}
	type key struct{ account, run string }
	var keys []key
	for rows.Next() {
		var k key
		if err = rows.Scan(&k.account, &k.run); err != nil {
			rows.Close()
			return err
		}
		keys = append(keys, k)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, k := range keys {
		if _, err = s.stopTextRun(ctx, k.account, k.run, true); err != nil {
			return err
		}
	}
	// Retain all running output, and seven days after termination. The floor and
	// deletion commit together; old cursors receive an explicit full snapshot.
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `UPDATE agent_run_streams SET replay_floor=last_seq WHERE finished_at<DATE_SUB(NOW(6),INTERVAL 7 DAY)`); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE e FROM agent_run_output_events e JOIN agent_run_streams s ON s.run_id=e.run_id WHERE s.finished_at<DATE_SUB(NOW(6),INTERVAL 7 DAY)`); err != nil {
		return err
	}
	return tx.Commit()
}

const TextRunTimeout = 5 * time.Minute
