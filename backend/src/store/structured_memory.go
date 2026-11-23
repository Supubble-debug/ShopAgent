package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/LYP-leo/xzxg-shop/backend/migrations"
	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

var ErrMemoryLease = errors.New("structured_memory_lease_or_version_conflict")

func (s *MySQLStore) MigrateStructuredMemory(ctx context.Context) error {
	for _, stmt := range splitSQLStatements(migrations.StructuredMemory) {
		if strings.TrimSpace(stmt) != "" {
			if _, err := s.db.ExecContext(ctx, stmt); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *MySQLStore) AcquireStructuredMemory(ctx context.Context, account, session, token string) (int64, error) {
	if account == "" || session == "" || token == "" {
		return 0, sql.ErrNoRows
	}
	_, err := s.db.ExecContext(ctx, `INSERT IGNORE INTO conversation_memory_state(account_id,session_id,updated_at) SELECT account_id,session_id,NOW(6) FROM chat_sessions WHERE account_id=? AND session_id=? AND deleted_at IS NULL`, account, session)
	if err != nil {
		return 0, err
	}
	res, err := s.db.ExecContext(ctx, `UPDATE conversation_memory_state ms JOIN chat_sessions cs ON cs.account_id=ms.account_id AND cs.session_id=ms.session_id SET ms.lease_token=?,ms.lease_until=DATE_ADD(NOW(6),INTERVAL 45 SECOND),ms.updated_at=NOW(6) WHERE ms.account_id=? AND ms.session_id=? AND cs.deleted_at IS NULL AND (ms.lease_until IS NULL OR ms.lease_until<NOW(6))`, token, account, session)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	if n != 1 {
		return 0, ErrMemoryLease
	}
	var v int64
	err = s.db.QueryRowContext(ctx, `SELECT version FROM conversation_memory_state WHERE account_id=? AND session_id=? AND lease_token=?`, account, session, token).Scan(&v)
	return v, err
}
func (s *MySQLStore) ReleaseStructuredMemory(ctx context.Context, account, session, token string) {
	_, _ = s.db.ExecContext(ctx, `UPDATE conversation_memory_state SET lease_token='',lease_until=NULL WHERE account_id=? AND session_id=? AND lease_token=?`, account, session, token)
}

const structuredRecordSelect = `SELECT ar.run_id,ar.session_id,ar.message_id,ar.account_id,um.content,COALESCE(ar.content,''),COALESCE(CAST(ar.blocks_json AS CHAR),''),ar.created_at,ar.updated_at,um.created_at `

func scanStructuredRecord(row interface{ Scan(...any) error }, extra ...any) (domain.ConversationRecord, error) {
	var r domain.ConversationRecord
	var blocks string
	args := []any{&r.RunID, &r.SessionID, &r.MessageID, &r.AccountID, &r.UserQuery, &r.FinalAnswer, &blocks, &r.CreatedAt, &r.UpdatedAt, &r.SourceMessageAt}
	args = append(args, extra...)
	err := row.Scan(args...)
	r.ProductIDs, r.ProductRefs = productRefsFromBlocksJSON(blocks)
	return r, err
}
func normalizedMemoryTurns(turns int) int {
	if turns <= 0 || turns > 20 {
		return 5
	}
	return turns
}

// Compute the complement of the exact live query, not a fixed ordinal or a
// timestamp cursor. Late completion and natural expiry are both discoverable.
func (s *MySQLStore) NextStructuredMemorySource(ctx context.Context, account, session string, since time.Time, turns int) (domain.StructuredMemorySource, bool, error) {
	var out domain.StructuredMemorySource
	row := s.db.QueryRowContext(ctx, structuredRecordSelect+`,COALESCE((SELECT next_offset FROM conversation_memory_coverage c WHERE c.account_id=ar.account_id AND c.session_id=ar.session_id AND c.run_id=ar.run_id),0) `+ConversationHistoryEligibilitySQL+`
 AND um.session_id=ar.session_id AND ar.account_id=? AND ar.session_id=?
 AND NOT EXISTS(SELECT 1 FROM conversation_memory_coverage c WHERE c.account_id=ar.account_id AND c.session_id=ar.session_id AND c.run_id=ar.run_id AND c.complete=TRUE)
 AND ar.run_id NOT IN (SELECT recent.run_id FROM (SELECT ar.run_id `+ConversationHistoryEligibilitySQL+` AND ar.account_id=? AND ar.session_id=? AND ar.created_at>=? ORDER BY ar.created_at DESC,ar.run_id DESC LIMIT ?) recent)
 ORDER BY ar.created_at,ar.run_id LIMIT 1`, account, session, account, session, since, normalizedMemoryTurns(turns))
	r, err := scanStructuredRecord(row, &out.Offset)
	out.Record = r
	if errors.Is(err, sql.ErrNoRows) {
		return out, false, nil
	}
	if err != nil {
		return out, false, err
	}
	records := []domain.ConversationRecord{r}
	s.conversationToolEvidence(ctx, records)
	out.Record = records[0]
	return out, true, nil
}

// Pages have bounded request size at the caller. No fixed total-history cap:
// an earlier constraint remains discoverable after many recommendation rounds.
func (s *MySQLStore) ListStructuredMemories(ctx context.Context, account, session string, after int64, limit int) ([]domain.StructuredMemory, error) {
	if limit <= 0 || limit > 32 {
		limit = 16
	}
	rows, err := s.db.QueryContext(ctx, `SELECT m.sequence_id,CAST(m.payload AS CHAR) FROM conversation_memories m JOIN agent_runs ar ON ar.run_id=m.run_id AND ar.account_id=m.account_id AND ar.session_id=m.session_id JOIN user_messages um ON um.message_id=ar.message_id AND um.account_id=ar.account_id AND um.session_id=ar.session_id JOIN chat_sessions cs ON cs.account_id=m.account_id AND cs.session_id=m.session_id WHERE m.account_id=? AND m.session_id=? AND cs.deleted_at IS NULL AND ar.status='completed' AND COALESCE(ar.content,'')<>'' AND (JSON_LENGTH(m.payload,'$.items')>0 OR JSON_LENGTH(m.payload,'$.ordered_product_ids')>0 OR JSON_LENGTH(m.payload,'$.historical_tool_evidence')>0) AND m.sequence_id>? ORDER BY m.sequence_id LIMIT ?`, account, session, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []domain.StructuredMemory{}
	for rows.Next() {
		var id int64
		var raw string
		var m domain.StructuredMemory
		if err = rows.Scan(&id, &raw); err != nil {
			return nil, err
		}
		if err = json.Unmarshal([]byte(raw), &m); err != nil {
			return nil, err
		}
		m.Sequence = id
		out = append(out, m)
	}
	return out, rows.Err()
}
func (s *MySQLStore) StructuredMemorySource(ctx context.Context, account, session, run string) (domain.ConversationRecord, error) {
	r, err := scanStructuredRecord(s.db.QueryRowContext(ctx, structuredRecordSelect+ConversationHistoryEligibilitySQL+` AND um.session_id=ar.session_id AND ar.account_id=? AND ar.session_id=? AND ar.run_id=?`, account, session, run))
	if err != nil {
		return r, err
	}
	records := []domain.ConversationRecord{r}
	s.conversationToolEvidence(ctx, records)
	return records[0], nil
}

// New memory, source offset and session version commit together. A stale worker
// cannot publish after takeover, expiry, deletion or a competing successful commit.
func (s *MySQLStore) SaveStructuredMemory(ctx context.Context, account, session, token string, expected int64, m domain.StructuredMemory) (err error) {
	evidence, err := s.StructuredMemorySource(ctx, account, session, m.SourceRunID)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var sessionID string
	if err = tx.QueryRowContext(ctx, `SELECT session_id FROM chat_sessions WHERE account_id=? AND session_id=? AND deleted_at IS NULL FOR UPDATE`, account, session).Scan(&sessionID); err != nil {
		return err
	}
	var version int64
	var lease string
	var alive bool
	if err = tx.QueryRowContext(ctx, `SELECT version,lease_token,COALESCE(lease_until>NOW(6),FALSE) FROM conversation_memory_state WHERE account_id=? AND session_id=? FOR UPDATE`, account, session).Scan(&version, &lease, &alive); err != nil {
		return err
	}
	if version != expected || lease != token || !alive || m.Version != expected+1 {
		return ErrMemoryLease
	}
	r, err := scanStructuredRecord(tx.QueryRowContext(ctx, structuredRecordSelect+ConversationHistoryEligibilitySQL+` AND um.session_id=ar.session_id AND ar.account_id=? AND ar.session_id=? AND ar.run_id=?`, account, session, m.SourceRunID))
	if err != nil {
		return err
	}
	var offset int
	var hash string
	var complete bool
	err = tx.QueryRowContext(ctx, `SELECT next_offset,source_hash,complete FROM conversation_memory_coverage WHERE account_id=? AND session_id=? AND run_id=?`, account, session, r.RunID).Scan(&offset, &hash, &complete)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if complete || offset != m.Start || (hash != "" && hash != m.SourceHash) {
		return errors.New("memory_coverage_conflict")
	}
	// Scope and supersession references are resolved only inside this account/session.
	prior := []domain.StructuredMemory{}
	ids := map[string]bool{}
	for _, item := range m.Items {
		for _, id := range append(append([]string{}, item.Supersedes...), item.RelatedItemIDs...) {
			at := strings.LastIndex(id, "_")
			if at < 5 {
				return errors.New("invalid_memory_item_id")
			}
			ids[id[:at]] = true
		}
	}
	// Scope anchors may be referenced without replacing an item. Read only matching
	// prior payloads via JSON, bounded by the model's <=16 source-checked items.
	for _, item := range m.Items {
		if item.Speaker != "user" || item.Scope == r.MessageID {
			continue
		}
		var raw string
		err = tx.QueryRowContext(ctx, `SELECT CAST(payload AS CHAR) FROM conversation_memories WHERE account_id=? AND session_id=? AND JSON_SEARCH(payload,'one',?,NULL,'$.items[*].scope') IS NOT NULL ORDER BY sequence_id DESC LIMIT 1`, account, session, item.Scope).Scan(&raw)
		if err != nil {
			return err
		}
		var p domain.StructuredMemory
		if err = json.Unmarshal([]byte(raw), &p); err != nil {
			return err
		}
		prior = append(prior, p)
	}
	for id := range ids {
		var raw string
		if err = tx.QueryRowContext(ctx, `SELECT CAST(payload AS CHAR) FROM conversation_memories WHERE account_id=? AND session_id=? AND memory_id=?`, account, session, id).Scan(&raw); err != nil {
			return err
		}
		var p domain.StructuredMemory
		if err = json.Unmarshal([]byte(raw), &p); err != nil {
			return err
		}
		prior = append(prior, p)
	}
	for _, p := range prior {
		original, e := scanStructuredRecord(tx.QueryRowContext(ctx, structuredRecordSelect+ConversationHistoryEligibilitySQL+` AND um.session_id=ar.session_id AND ar.account_id=? AND ar.session_id=? AND ar.run_id=?`, account, session, p.SourceRunID))
		if e != nil {
			return e
		}
		if p.SourceMessageID != original.MessageID || p.SourceHash != domain.StructuredSourceHash(original) || !p.OccurredAt.Equal(domain.StructuredSourceOccurredAt(original)) {
			return errors.New("memory_relation_source_mismatch")
		}
		speaker, chunk, end := domain.StructuredSourceChunk(original, p.Start, p.End-p.Start)
		if end != p.End {
			return errors.New("memory_relation_coverage_mismatch")
		}
		for _, item := range p.Items {
			if item.Speaker != speaker || item.Quote == "" || !strings.Contains(chunk, item.Quote) {
				return errors.New("memory_relation_quote_mismatch")
			}
		}
	}
	if err = domain.ValidateStructuredMemory(m, r, prior); err != nil {
		return err
	}
	// Never trust model-supplied products or tool evidence. Those are server data.
	m.ProductIDs = r.ProductIDs
	m.Products = r.ProductRefs
	m.ToolEvidence = evidence.ToolEvidence
	if m.Start > 0 {
		m.ProductIDs = nil
		m.Products = nil
		m.ToolEvidence = nil
	}
	// Memory batches are immutable. Reverse links/effective hints are derived
	// during retrieval from original source order, never update timestamps.
	payload, err := json.Marshal(m)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO conversation_memories(memory_id,account_id,session_id,run_id,start_offset,end_offset,payload) VALUES(?,?,?,?,?,?,CAST(? AS JSON))`, m.ID, account, session, r.RunID, m.Start, m.End, string(payload))
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO conversation_memory_coverage(account_id,session_id,run_id,source_hash,next_offset,complete,version,updated_at) VALUES(?,?,?,?,?,?,?,NOW(6)) ON DUPLICATE KEY UPDATE next_offset=VALUES(next_offset),complete=VALUES(complete),version=VALUES(version),updated_at=NOW(6)`, account, session, r.RunID, m.SourceHash, m.End, m.End == domain.StructuredSourceLength(r), m.Version)
	if err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `UPDATE conversation_memory_state SET version=?,updated_at=NOW(6) WHERE account_id=? AND session_id=? AND version=? AND lease_token=? AND lease_until>NOW(6)`, m.Version, account, session, expected, token)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n != 1 {
		return fmt.Errorf("%w: late commit", ErrMemoryLease)
	}
	return tx.Commit()
}

func (s *MySQLStore) StructuredMemoryVersion(ctx context.Context, account, session string) (int64, error) {
	var v int64
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(ms.version,0) FROM chat_sessions cs LEFT JOIN conversation_memory_state ms ON ms.account_id=cs.account_id AND ms.session_id=cs.session_id WHERE cs.account_id=? AND cs.session_id=? AND cs.deleted_at IS NULL`, account, session).Scan(&v)
	return v, err
}
func (s *MySQLStore) StructuredMemoryUpdateContext(ctx context.Context, account, session, text string) ([]domain.StructuredMemory, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT CAST(m.payload AS CHAR) FROM conversation_memories m JOIN chat_sessions cs ON cs.account_id=m.account_id AND cs.session_id=m.session_id WHERE m.account_id=? AND m.session_id=? AND cs.deleted_at IS NULL AND JSON_SEARCH(m.payload,'one','user',NULL,'$.items[*].speaker') IS NOT NULL ORDER BY EXISTS(SELECT 1 FROM JSON_TABLE(m.payload,'$.items[*]' COLUMNS(target VARCHAR(128) PATH '$.target', fact_key VARCHAR(64) PATH '$.key')) j WHERE (j.target<>'' AND LOCATE(j.target,?)>0) OR (j.fact_key<>'' AND LOCATE(j.fact_key,?)>0)) DESC,m.sequence_id DESC LIMIT 8`, account, session, text, text)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []domain.StructuredMemory{}
	for rows.Next() {
		var raw string
		var m domain.StructuredMemory
		if err = rows.Scan(&raw); err != nil {
			return nil, err
		}
		if err = json.Unmarshal([]byte(raw), &m); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}
