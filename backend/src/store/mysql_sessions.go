package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

func (s *MySQLStore) CreateSession(ctx context.Context, accountID string, title string) (domain.ChatSession, error) {
	now := time.Now()
	session := domain.ChatSession{
		SessionID:     nextID("sess"),
		AccountID:     accountID,
		Title:         title,
		Summary:       "",
		MessageCount:  0,
		LastMessageAt: now,
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO chat_sessions (session_id, account_id, title, summary, message_count, last_message_at, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
	`, session.SessionID, session.AccountID, session.Title, session.Summary, session.MessageCount, session.LastMessageAt, session.CreatedAt, session.UpdatedAt)
	if err != nil {
		return domain.ChatSession{}, fmt.Errorf("insert chat session: %w", err)
	}
	return session, nil
}

func (s *MySQLStore) GetSession(ctx context.Context, accountID string, sessionID string) (domain.ChatSession, bool) {
	var session domain.ChatSession
	var summary sql.NullString
	var lastMessageAt, pinnedAt, deletedAt sql.NullTime
	err := s.db.QueryRowContext(ctx, `
		SELECT session_id, account_id, title, summary, message_count, last_message_at, pinned_at, deleted_at, created_at, updated_at
		FROM chat_sessions
		WHERE session_id = ? AND account_id = ? AND deleted_at IS NULL
	`, sessionID, accountID).Scan(&session.SessionID, &session.AccountID, &session.Title, &summary, &session.MessageCount, &lastMessageAt, &pinnedAt, &deletedAt, &session.CreatedAt, &session.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.ChatSession{}, false
	}
	if summary.Valid {
		session.Summary = summary.String
	}
	if lastMessageAt.Valid {
		session.LastMessageAt = lastMessageAt.Time
	}
	if pinnedAt.Valid {
		session.PinnedAt = pinnedAt.Time
	}
	if deletedAt.Valid {
		session.DeletedAt = deletedAt.Time
	}
	return session, err == nil
}

func (s *MySQLStore) ListUserSessions(ctx context.Context, accountID string) []domain.ChatSession {
	rows, err := s.db.QueryContext(ctx, `
		SELECT session_id, account_id, title, summary, message_count, last_message_at, pinned_at, deleted_at, created_at, updated_at
		FROM chat_sessions
		WHERE account_id = ? AND message_count > 0 AND deleted_at IS NULL
		ORDER BY CASE WHEN pinned_at IS NULL THEN 1 ELSE 0 END, pinned_at DESC, COALESCE(last_message_at, created_at) DESC, created_at DESC
	`, accountID)
	if err != nil {
		return nil
	}
	defer rows.Close()

	items := make([]domain.ChatSession, 0)
	for rows.Next() {
		var item domain.ChatSession
		var summary sql.NullString
		var lastMessageAt, pinnedAt, deletedAt sql.NullTime
		if err := rows.Scan(&item.SessionID, &item.AccountID, &item.Title, &summary, &item.MessageCount, &lastMessageAt, &pinnedAt, &deletedAt, &item.CreatedAt, &item.UpdatedAt); err != nil {
			return nil
		}
		if summary.Valid {
			item.Summary = summary.String
		}
		if lastMessageAt.Valid {
			item.LastMessageAt = lastMessageAt.Time
		}
		if pinnedAt.Valid {
			item.PinnedAt = pinnedAt.Time
		}
		if deletedAt.Valid {
			item.DeletedAt = deletedAt.Time
		}
		items = append(items, item)
	}
	return items
}

func (s *MySQLStore) SearchUserSessions(ctx context.Context, accountID string, keyword string, page int, pageSize int) ([]domain.ChatSession, int) {
	page, pageSize = normalizePage(page, pageSize)
	keyword = strings.TrimSpace(keyword)
	if keyword == "" {
		items := s.ListUserSessions(ctx, accountID)
		total := len(items)
		start := pageOffset(page, pageSize)
		if start >= total {
			return []domain.ChatSession{}, total
		}
		end := start + pageSize
		if end > total {
			end = total
		}
		return items[start:end], total
	}
	like := "%" + keyword + "%"
	var total int
	_ = s.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM (
			SELECT DISTINCT s.session_id
			FROM chat_sessions s
			LEFT JOIN user_messages m ON m.session_id = s.session_id AND m.account_id = s.account_id
			WHERE s.account_id = ?
			  AND s.message_count > 0
			  AND s.deleted_at IS NULL
			  AND (s.title LIKE ? OR s.summary LIKE ? OR m.content LIKE ?)
		) hits
	`, accountID, like, like, like).Scan(&total)

	rows, err := s.db.QueryContext(ctx, `
		SELECT DISTINCT s.session_id, s.account_id, s.title, s.summary, s.message_count, s.last_message_at, s.pinned_at, s.deleted_at, s.created_at, s.updated_at
		FROM chat_sessions s
		LEFT JOIN user_messages m ON m.session_id = s.session_id AND m.account_id = s.account_id
		WHERE s.account_id = ?
		  AND s.message_count > 0
		  AND s.deleted_at IS NULL
		  AND (s.title LIKE ? OR s.summary LIKE ? OR m.content LIKE ?)
		ORDER BY CASE WHEN s.pinned_at IS NULL THEN 1 ELSE 0 END, s.pinned_at DESC, COALESCE(s.last_message_at, s.updated_at, s.created_at) DESC, s.created_at DESC
		LIMIT ? OFFSET ?
	`, accountID, like, like, like, pageSize, pageOffset(page, pageSize))
	if err != nil {
		return nil, 0
	}
	defer rows.Close()

	items := make([]domain.ChatSession, 0)
	for rows.Next() {
		var item domain.ChatSession
		var summary sql.NullString
		var lastMessageAt, pinnedAt, deletedAt sql.NullTime
		if err := rows.Scan(&item.SessionID, &item.AccountID, &item.Title, &summary, &item.MessageCount, &lastMessageAt, &pinnedAt, &deletedAt, &item.CreatedAt, &item.UpdatedAt); err != nil {
			return nil, 0
		}
		if summary.Valid {
			item.Summary = summary.String
		}
		if lastMessageAt.Valid {
			item.LastMessageAt = lastMessageAt.Time
		}
		if pinnedAt.Valid {
			item.PinnedAt = pinnedAt.Time
		}
		if deletedAt.Valid {
			item.DeletedAt = deletedAt.Time
		}
		items = append(items, item)
	}
	return items, total
}

func (s *MySQLStore) UpdateSessionSummary(ctx context.Context, accountID string, sessionID string, title string, summary string) (domain.ChatSession, bool) {
	sets := []string{"updated_at = ?"}
	args := []any{time.Now()}
	if strings.TrimSpace(title) != "" {
		sets = append(sets, "title = ?")
		args = append(args, truncateRunes(strings.TrimSpace(title), 128))
	}
	if strings.TrimSpace(summary) != "" {
		sets = append(sets, "summary = ?")
		args = append(args, truncateRunes(strings.TrimSpace(summary), 500))
	}
	args = append(args, sessionID, accountID)
	result, err := s.db.ExecContext(ctx, `UPDATE chat_sessions SET `+strings.Join(sets, ", ")+` WHERE session_id = ? AND account_id = ? AND deleted_at IS NULL`, args...)
	if err != nil {
		return domain.ChatSession{}, false
	}
	affected, err := result.RowsAffected()
	if err != nil || affected == 0 {
		return domain.ChatSession{}, false
	}
	return s.GetSession(ctx, accountID, sessionID)
}

func (s *MySQLStore) PinSession(ctx context.Context, accountID string, sessionID string, pinned bool) (domain.ChatSession, bool) {
	var pinnedAt any
	if pinned {
		pinnedAt = time.Now()
	}
	result, err := s.db.ExecContext(ctx, `
		UPDATE chat_sessions
		SET pinned_at = ?, updated_at = ?
		WHERE session_id = ? AND account_id = ? AND deleted_at IS NULL
	`, pinnedAt, time.Now(), sessionID, accountID)
	if err != nil {
		return domain.ChatSession{}, false
	}
	affected, err := result.RowsAffected()
	if err != nil || affected == 0 {
		return domain.ChatSession{}, false
	}
	return s.GetSession(ctx, accountID, sessionID)
}

func (s *MySQLStore) DeleteSession(ctx context.Context, accountID string, sessionID string) bool {
	result, err := s.db.ExecContext(ctx, `
		UPDATE chat_sessions
		SET deleted_at = ?, updated_at = ?
		WHERE session_id = ? AND account_id = ? AND deleted_at IS NULL
	`, time.Now(), time.Now(), sessionID, accountID)
	if err != nil {
		return false
	}
	affected, err := result.RowsAffected()
	return err == nil && affected > 0
}

func (s *MySQLStore) GetSessionDetail(ctx context.Context, accountID string, sessionID string) (domain.ChatSessionDetail, bool) {
	session, ok := s.GetSession(ctx, accountID, sessionID)
	if !ok {
		return domain.ChatSessionDetail{}, false
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT message_id, session_id, account_id, client_message_id, content, attachments_json, created_at
		FROM user_messages
		WHERE account_id = ? AND session_id = ?
		ORDER BY created_at, message_id
	`, accountID, sessionID)
	if err != nil {
		return domain.ChatSessionDetail{}, false
	}
	defer rows.Close()

	messages := make([]domain.UserMessageWithRuns, 0)
	for rows.Next() {
		var message domain.UserMessageWithRuns
		var attachmentsJSON string
		if err := rows.Scan(
			&message.MessageID,
			&message.SessionID,
			&message.AccountID,
			&message.ClientMessageID,
			&message.Content,
			&attachmentsJSON,
			&message.CreatedAt,
		); err != nil {
			return domain.ChatSessionDetail{}, false
		}
		if strings.TrimSpace(attachmentsJSON) != "" {
			_ = json.Unmarshal([]byte(attachmentsJSON), &message.Attachments)
		}
		message.Runs = s.listRunsByMessage(ctx, accountID, message.MessageID)
		messages = append(messages, message)
	}
	return domain.ChatSessionDetail{Session: session, Messages: messages}, true
}

func (s *MySQLStore) CreateUserMessage(ctx context.Context, input domain.UserMessage) (domain.UserMessage, bool, error) {
	if err := domain.ValidateClientMessageID(input.ClientMessageID); err != nil {
		return domain.UserMessage{}, false, err
	}
	input.MessageID = nextID("msg")
	input.CreatedAt = time.Now()
	attachments, err := json.Marshal(input.Attachments)
	if err != nil {
		return domain.UserMessage{}, false, fmt.Errorf("marshal attachments: %w", err)
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO user_messages (message_id, session_id, account_id, client_message_id, content, attachments_json, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
	`, input.MessageID, input.SessionID, input.AccountID, input.ClientMessageID, input.Content, string(attachments), input.CreatedAt)
	if err != nil {
		if isDuplicateKeyError(err) {
			if existing, ok := s.getUserMessageByClientMessageID(ctx, input.AccountID, input.SessionID, input.ClientMessageID); ok {
				normalizeAttachments := func(values []domain.Attachment) string {
					if values == nil {
						values = []domain.Attachment{}
					}
					raw, _ := json.Marshal(values)
					return string(raw)
				}
				if existing.ClientMessageID != input.ClientMessageID || existing.Content != input.Content || normalizeAttachments(existing.Attachments) != normalizeAttachments(input.Attachments) {
					return domain.UserMessage{}, false, &domain.MessageIdentityError{Code: "client_message_conflict", Reason: "该 client_message_id 已绑定其他内容或附件；重试必须使用原始消息，新意图才可使用新编号"}
				}
				return existing, false, nil
			}
		}
		return domain.UserMessage{}, false, fmt.Errorf("insert user message: %w", err)
	}
	title := deriveSessionTitle(input.Content)
	summary := deriveSessionSummary(input.Content)
	_, _ = s.db.ExecContext(ctx, `
		UPDATE chat_sessions
		SET
			title = CASE WHEN title = '' OR title = 'AI 导购' THEN ? ELSE title END,
			summary = CASE WHEN summary IS NULL OR summary = '' THEN ? ELSE summary END,
			message_count = message_count + 1,
			last_message_at = ?,
			updated_at = ?
		WHERE session_id = ? AND account_id = ?
	`, title, summary, input.CreatedAt, input.CreatedAt, input.SessionID, input.AccountID)
	return input, true, nil
}

func (s *MySQLStore) getUserMessageByClientMessageID(ctx context.Context, accountID string, sessionID string, clientMessageID string) (domain.UserMessage, bool) {
	var message domain.UserMessage
	var attachmentsRaw string
	err := s.db.QueryRowContext(ctx, `
		SELECT message_id, session_id, account_id, client_message_id, content, attachments_json, created_at
		FROM user_messages
		WHERE account_id = ? AND session_id = ? AND client_message_id = ?
	`, accountID, sessionID, clientMessageID).Scan(
		&message.MessageID,
		&message.SessionID,
		&message.AccountID,
		&message.ClientMessageID,
		&message.Content,
		&attachmentsRaw,
		&message.CreatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.UserMessage{}, false
	}
	if err != nil {
		return domain.UserMessage{}, false
	}
	_ = json.Unmarshal([]byte(attachmentsRaw), &message.Attachments)
	return message, true
}

func (s *MySQLStore) listRunsByMessage(ctx context.Context, accountID string, messageID string) []domain.AgentRun {
	rows, err := s.db.QueryContext(ctx, `
		SELECT run_id, session_id, message_id, account_id, status, trace_id, COALESCE(content, ''), COALESCE(CAST(blocks_json AS CHAR), ''), COALESCE(CAST(followups_json AS CHAR), ''), COALESCE(CAST(segments_json AS CHAR), ''), COALESCE(CAST(generation_json AS CHAR), ''), created_at, updated_at
		FROM agent_runs
		WHERE account_id = ? AND message_id = ?
		ORDER BY created_at, run_id
	`, accountID, messageID)
	if err != nil {
		return nil
	}
	defer rows.Close()

	items := make([]domain.AgentRun, 0)
	for rows.Next() {
		item, err := scanAgentRun(rows)
		if err != nil {
			return nil
		}
		items = append(items, item)
	}
	return items
}

func (s *MySQLStore) ListRecentAgentRuns(ctx context.Context, limit int) []domain.AgentRun {
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT
			ar.run_id, ar.session_id, ar.message_id, ar.account_id, ar.status, ar.trace_id,
			COALESCE(um.content, ''),
			COALESCE(ar.content, ''), COALESCE(CAST(ar.blocks_json AS CHAR), ''), COALESCE(CAST(ar.followups_json AS CHAR), ''), COALESCE(CAST(ar.segments_json AS CHAR), ''), COALESCE(CAST(ar.generation_json AS CHAR), ''),
			ar.created_at, ar.updated_at
		FROM agent_runs ar
		LEFT JOIN user_messages um ON um.message_id = ar.message_id AND um.account_id = ar.account_id
		ORDER BY ar.created_at DESC, ar.run_id DESC
		LIMIT ?
	`, limit)
	if err != nil {
		return nil
	}
	defer rows.Close()

	items := make([]domain.AgentRun, 0)
	for rows.Next() {
		item, err := scanAgentRunWithQueryTitle(rows)
		if err != nil {
			return nil
		}
		items = append(items, item)
	}
	return items
}

func (s *MySQLStore) ListAgentRunsPage(ctx context.Context, page int, pageSize int) ([]domain.AgentRun, int) {
	page, pageSize = normalizePage(page, pageSize)
	total := s.countRows(ctx, "agent_runs")
	rows, err := s.db.QueryContext(ctx, `
		SELECT
			ar.run_id, ar.session_id, ar.message_id, ar.account_id, ar.status, ar.trace_id,
			COALESCE(um.content, ''),
			COALESCE(ar.content, ''), COALESCE(CAST(ar.blocks_json AS CHAR), ''), COALESCE(CAST(ar.followups_json AS CHAR), ''), COALESCE(CAST(ar.segments_json AS CHAR), ''), COALESCE(CAST(ar.generation_json AS CHAR), ''),
			ar.created_at, ar.updated_at
		FROM agent_runs ar
		LEFT JOIN user_messages um ON um.message_id = ar.message_id AND um.account_id = ar.account_id
		ORDER BY ar.created_at DESC, ar.run_id DESC
		LIMIT ? OFFSET ?
	`, pageSize, pageOffset(page, pageSize))
	if err != nil {
		return nil, 0
	}
	defer rows.Close()

	items := make([]domain.AgentRun, 0)
	for rows.Next() {
		item, err := scanAgentRunWithQueryTitle(rows)
		if err != nil {
			return nil, 0
		}
		items = append(items, item)
	}
	return items, total
}

func (s *MySQLStore) CreateRun(ctx context.Context, accountID string, sessionID string, messageID string) (domain.AgentRun, bool, error) {
	return s.createRun(ctx, accountID, sessionID, messageID, false)
}

func (s *MySQLStore) CreateTextRun(ctx context.Context, accountID, sessionID, messageID string) (domain.AgentRun, bool, error) {
	return s.createRun(ctx, accountID, sessionID, messageID, true)
}

func (s *MySQLStore) createRun(ctx context.Context, accountID, sessionID, messageID string, text bool) (domain.AgentRun, bool, error) {
	now := time.Now()
	run := domain.AgentRun{
		RunID:     nextID("run"),
		SessionID: sessionID,
		MessageID: messageID,
		AccountID: accountID,
		Status:    domain.RunStatusRunning,
		TraceID:   nextID("trace"),
		CreatedAt: now,
		UpdatedAt: now,
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.AgentRun{}, false, err
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `
		INSERT INTO agent_runs (run_id, session_id, message_id, account_id, status, trace_id, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
	`, run.RunID, run.SessionID, run.MessageID, run.AccountID, string(run.Status), run.TraceID, run.CreatedAt, run.UpdatedAt)
	if err != nil {
		_ = tx.Rollback()
		if isDuplicateKeyError(err) {
			if existing, ok := s.getRunByMessage(ctx, accountID, messageID); ok {
				return existing, false, nil
			}
		}
		return domain.AgentRun{}, false, fmt.Errorf("insert agent run: %w", err)
	}
	if text {
		_, err = tx.ExecContext(ctx, `INSERT INTO agent_run_streams(run_id, deadline_at) VALUES (?, DATE_ADD(NOW(6), INTERVAL 300 SECOND))`, run.RunID)
		if err != nil {
			return domain.AgentRun{}, false, err
		}
	}
	if err = tx.Commit(); err != nil {
		return domain.AgentRun{}, false, err
	}
	return run, true, nil
}

func (s *MySQLStore) getRunByMessage(ctx context.Context, accountID string, messageID string) (domain.AgentRun, bool) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT run_id, session_id, message_id, account_id, status, trace_id, COALESCE(content, ''), COALESCE(CAST(blocks_json AS CHAR), ''), COALESCE(CAST(followups_json AS CHAR), ''), COALESCE(CAST(segments_json AS CHAR), ''), COALESCE(CAST(generation_json AS CHAR), ''), created_at, updated_at
		FROM agent_runs
		WHERE account_id = ? AND message_id = ?
		ORDER BY created_at, run_id
		LIMIT 1
	`, accountID, messageID)
	if err != nil {
		return domain.AgentRun{}, false
	}
	defer rows.Close()
	if !rows.Next() {
		return domain.AgentRun{}, false
	}
	item, err := scanAgentRun(rows)
	return item, err == nil
}

func (s *MySQLStore) UpdateRunStatus(ctx context.Context, accountID string, runID string, status domain.RunStatus) (domain.AgentRun, bool) {
	now := time.Now()
	whereStatus := ""
	switch status {
	case domain.RunStatusCompleted, domain.RunStatusFailed, domain.RunStatusCanceled:
		whereStatus = " AND status = 'running'"
	}
	result, err := s.db.ExecContext(ctx, `
		UPDATE agent_runs
		SET status = ?, updated_at = ?
		WHERE run_id = ? AND account_id = ?`+whereStatus+`
	`, string(status), now, runID, accountID)
	if err != nil {
		return domain.AgentRun{}, false
	}
	affected, err := result.RowsAffected()
	if err != nil || affected == 0 {
		return domain.AgentRun{}, false
	}
	return s.getRun(ctx, runID)
}

func (s *MySQLStore) UpdateRunResult(ctx context.Context, accountID string, runID string, content string, blocksJSON string, followupsJSON string, segmentsJSON string) bool {
	_, err := s.db.ExecContext(ctx, `
		UPDATE agent_runs
		SET content = ?, blocks_json = CAST(? AS JSON), followups_json = CAST(? AS JSON), segments_json = CAST(? AS JSON), updated_at = ?
		WHERE run_id = ? AND account_id = ?
	`, content, emptyJSON(blocksJSON), emptyJSON(followupsJSON), emptyJSON(segmentsJSON), time.Now(), runID, accountID)
	return err == nil
}

func (s *MySQLStore) ListRecentConversationRecords(ctx context.Context, accountID string, sessionID string, since time.Time, limit int) []domain.ConversationRecord {
	if limit <= 0 || limit > 20 {
		limit = 5
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT
			ar.run_id,
			ar.session_id,
			ar.message_id,
			ar.account_id,
			um.content,
			COALESCE(ar.content, ''),
			COALESCE(CAST(ar.blocks_json AS CHAR), ''),
			ar.created_at,
			ar.updated_at
 `+ConversationHistoryEligibilitySQL+`
 AND ar.account_id = ? AND ar.session_id = ? AND ar.created_at >= ?
		ORDER BY ar.created_at DESC, ar.run_id DESC
		LIMIT ?
	`, accountID, sessionID, since, limit)
	if err != nil {
		return nil
	}
	defer rows.Close()

	items := make([]domain.ConversationRecord, 0, limit)
	for rows.Next() {
		var item domain.ConversationRecord
		var blocksJSON string
		if err := rows.Scan(
			&item.RunID,
			&item.SessionID,
			&item.MessageID,
			&item.AccountID,
			&item.UserQuery,
			&item.FinalAnswer,
			&blocksJSON,
			&item.CreatedAt,
			&item.UpdatedAt,
		); err != nil {
			return nil
		}
		item.ProductIDs, item.ProductRefs = productRefsFromBlocksJSON(blocksJSON)
		items = append(items, item)
	}
	if rows.Err() != nil {
		return nil
	}
	rows.Close() // release before the evidence query, including single-connection stores
	s.conversationToolEvidence(ctx, items)
	for i, j := 0, len(items)-1; i < j; i, j = i+1, j-1 {
		items[i], items[j] = items[j], items[i]
	}
	return items
}

func productRefsFromBlocksJSON(blocksJSON string) ([]string, []domain.ProductCard) {
	var blocks []domain.AgentBlock
	if strings.TrimSpace(blocksJSON) == "" {
		return nil, nil
	}
	if err := json.Unmarshal([]byte(blocksJSON), &blocks); err != nil {
		return nil, nil
	}
	ids := make([]string, 0)
	seen := map[string]bool{}
	refs := make([]domain.ProductCard, 0)
	for _, block := range blocks {
		for _, id := range block.ProductIDs {
			id = strings.TrimSpace(id)
			if id == "" || seen[id] {
				continue
			}
			seen[id] = true
			ids = append(ids, id)
		}
		if block.Product != nil {
			product := *block.Product
			id := strings.TrimSpace(product.ProductID)
			if id != "" && !seen[id] {
				seen[id] = true
				ids = append(ids, id)
			}
			if id != "" {
				refs = append(refs, product)
			}
		}
	}
	return ids, refs
}

func (s *MySQLStore) IsRunCanceled(ctx context.Context, runID string) bool {
	run, ok := s.getRun(ctx, runID)
	return ok && run.Status == domain.RunStatusCanceled
}

func (s *MySQLStore) RecordAgentTrace(ctx context.Context, input domain.AgentTraceInput) error {
	metadata := input.MetadataJSON
	if strings.TrimSpace(metadata) == "" {
		metadata = "{}"
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO agent_trace_events (
			trace_event_id, run_id, trace_id, account_id, stage, event_type, model, status,
			duration_ms, error, metadata_json, created_at
		)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, nextID("trc"), input.RunID, input.TraceID, input.AccountID, input.Stage, input.EventType, input.Model, input.Status, input.DurationMS, input.Error, metadata, time.Now())
	if err != nil {
		return fmt.Errorf("insert agent trace event: %w", err)
	}
	return nil
}

func (s *MySQLStore) ListAgentTrace(ctx context.Context, accountID string, runID string) []domain.AgentTraceEvent {
	rows, err := s.db.QueryContext(ctx, `
		SELECT trace_event_id, run_id, trace_id, account_id, stage, event_type, model, status,
			duration_ms, COALESCE(error, ''), COALESCE(CAST(metadata_json AS CHAR), ''), created_at
		FROM agent_trace_events
		WHERE run_id = ? AND account_id = ?
		ORDER BY created_at, trace_event_id
	`, runID, accountID)
	if err != nil {
		return nil
	}
	defer rows.Close()
	return scanAgentTraceEvents(rows)
}

func (s *MySQLStore) ListAgentTraceByRun(ctx context.Context, runID string) []domain.AgentTraceEvent {
	rows, err := s.db.QueryContext(ctx, `
		SELECT trace_event_id, run_id, trace_id, account_id, stage, event_type, model, status,
			duration_ms, COALESCE(error, ''), COALESCE(CAST(metadata_json AS CHAR), ''), created_at
		FROM agent_trace_events
		WHERE run_id = ?
		ORDER BY created_at, trace_event_id
	`, runID)
	if err != nil {
		return nil
	}
	defer rows.Close()
	return scanAgentTraceEvents(rows)
}

func (s *MySQLStore) SeedAgentPrompts(ctx context.Context, defaults []domain.AgentPromptInput) error {
	for _, input := range defaults {
		key := strings.TrimSpace(input.PromptKey)
		if key == "" || strings.TrimSpace(input.Content) == "" {
			continue
		}
		var count int
		if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM agent_prompts WHERE prompt_key = ?`, key).Scan(&count); err != nil {
			return fmt.Errorf("count prompt %s: %w", key, err)
		}
		if count > 0 {
			continue
		}
		now := time.Now()
		_, err := s.db.ExecContext(ctx, `
			INSERT INTO agent_prompts (
				prompt_id, prompt_key, title, content, status, version, description,
				created_by, published_at, created_at, updated_at
			)
			VALUES (?, ?, ?, ?, 'active', 1, ?, 'system', ?, ?, ?)
		`, nextID("prm"), key, emptyFallback(input.Title, key), input.Content, input.Description, now, now, now)
		if err != nil {
			return fmt.Errorf("seed prompt %s: %w", key, err)
		}
	}
	return nil
}

func (s *MySQLStore) ListAgentPromptsPage(ctx context.Context, page int, pageSize int) ([]domain.AgentPrompt, int) {
	page, pageSize = normalizePage(page, pageSize)
	total := 0
	if err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM agent_prompts p
		JOIN (
			SELECT prompt_key, MAX(version) AS version
			FROM agent_prompts
			GROUP BY prompt_key
		) latest ON latest.prompt_key = p.prompt_key AND latest.version = p.version
	`).Scan(&total); err != nil {
		return nil, 0
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT p.prompt_id, p.prompt_key, p.title, p.content, p.status, p.version,
			COALESCE(p.description, ''), p.created_by, p.published_at, p.created_at, p.updated_at
		FROM agent_prompts p
		JOIN (
			SELECT prompt_key, MAX(version) AS version
			FROM agent_prompts
			GROUP BY prompt_key
		) latest ON latest.prompt_key = p.prompt_key AND latest.version = p.version
		ORDER BY p.prompt_key
		LIMIT ? OFFSET ?
	`, pageSize, pageOffset(page, pageSize))
	if err != nil {
		return nil, 0
	}
	defer rows.Close()
	return scanAgentPrompts(rows), total
}

func (s *MySQLStore) GetActiveAgentPrompt(ctx context.Context, promptKey string) (domain.AgentPrompt, bool) {
	promptKey = strings.TrimSpace(promptKey)
	if promptKey == "" {
		return domain.AgentPrompt{}, false
	}
	row := s.db.QueryRowContext(ctx, `
		SELECT prompt_id, prompt_key, title, content, status, version,
			COALESCE(description, ''), created_by, published_at, created_at, updated_at
		FROM agent_prompts
		WHERE prompt_key = ? AND status = 'active'
		ORDER BY version DESC
		LIMIT 1
	`, promptKey)
	var item domain.AgentPrompt
	var publishedAt sql.NullTime
	err := row.Scan(
		&item.PromptID,
		&item.PromptKey,
		&item.Title,
		&item.Content,
		&item.Status,
		&item.Version,
		&item.Description,
		&item.CreatedBy,
		&publishedAt,
		&item.CreatedAt,
		&item.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.AgentPrompt{}, false
	}
	if err != nil {
		return domain.AgentPrompt{}, false
	}
	if publishedAt.Valid {
		item.PublishedAt = publishedAt.Time
	}
	return item, true
}

func (s *MySQLStore) SaveAgentPromptDraft(ctx context.Context, input domain.AgentPromptInput) (domain.AgentPrompt, error) {
	key := strings.TrimSpace(input.PromptKey)
	content := strings.TrimSpace(input.Content)
	if key == "" {
		return domain.AgentPrompt{}, errors.New("prompt key is empty")
	}
	if content == "" {
		return domain.AgentPrompt{}, errors.New("prompt content is empty")
	}
	var latestVersion int
	if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(version), 0) FROM agent_prompts WHERE prompt_key = ?`, key).Scan(&latestVersion); err != nil {
		return domain.AgentPrompt{}, fmt.Errorf("read latest prompt version: %w", err)
	}
	now := time.Now()
	item := domain.AgentPrompt{
		PromptID:    nextID("prm"),
		PromptKey:   key,
		Title:       emptyFallback(input.Title, key),
		Content:     input.Content,
		Status:      "draft",
		Version:     latestVersion + 1,
		Description: input.Description,
		CreatedBy:   input.CreatedBy,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO agent_prompts (
			prompt_id, prompt_key, title, content, status, version, description,
			created_by, created_at, updated_at
		)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, item.PromptID, item.PromptKey, item.Title, item.Content, item.Status, item.Version, item.Description, item.CreatedBy, item.CreatedAt, item.UpdatedAt)
	if err != nil {
		return domain.AgentPrompt{}, fmt.Errorf("insert prompt draft: %w", err)
	}
	return item, nil
}

func (s *MySQLStore) PublishAgentPrompt(ctx context.Context, promptKey string, publishedBy string, publishTarget string) (domain.AgentPrompt, domain.AgentPromptPublishRecord, error) {
	promptKey = strings.TrimSpace(promptKey)
	if promptKey == "" {
		return domain.AgentPrompt{}, domain.AgentPromptPublishRecord{}, errors.New("prompt key is empty")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.AgentPrompt{}, domain.AgentPromptPublishRecord{}, err
	}
	defer tx.Rollback()

	var prompt domain.AgentPrompt
	var publishedAt sql.NullTime
	err = tx.QueryRowContext(ctx, `
		SELECT prompt_id, prompt_key, title, content, status, version,
			COALESCE(description, ''), created_by, published_at, created_at, updated_at
		FROM agent_prompts
		WHERE prompt_key = ?
		ORDER BY version DESC
		LIMIT 1
	`, promptKey).Scan(
		&prompt.PromptID, &prompt.PromptKey, &prompt.Title, &prompt.Content, &prompt.Status, &prompt.Version,
		&prompt.Description, &prompt.CreatedBy, &publishedAt, &prompt.CreatedAt, &prompt.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.AgentPrompt{}, domain.AgentPromptPublishRecord{}, errors.New("prompt not found")
	}
	if err != nil {
		return domain.AgentPrompt{}, domain.AgentPromptPublishRecord{}, fmt.Errorf("read prompt: %w", err)
	}
	now := time.Now()
	if _, err := tx.ExecContext(ctx, `UPDATE agent_prompts SET status = 'archived', updated_at = ? WHERE prompt_key = ? AND status = 'active'`, now, promptKey); err != nil {
		return domain.AgentPrompt{}, domain.AgentPromptPublishRecord{}, fmt.Errorf("archive active prompt: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE agent_prompts SET status = 'active', published_at = ?, updated_at = ? WHERE prompt_id = ?`, now, now, prompt.PromptID); err != nil {
		return domain.AgentPrompt{}, domain.AgentPromptPublishRecord{}, fmt.Errorf("activate prompt: %w", err)
	}
	record := domain.AgentPromptPublishRecord{
		RecordID:      nextID("prmpub"),
		PromptKey:     promptKey,
		PromptID:      prompt.PromptID,
		Version:       prompt.Version,
		PublishedBy:   publishedBy,
		PublishTarget: emptyFallback(publishTarget, "database"),
		CreatedAt:     now,
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO agent_prompt_publish_records (
			record_id, prompt_key, prompt_id, version, published_by, nacos_data_id, created_at
		)
		VALUES (?, ?, ?, ?, ?, ?, ?)
	`, record.RecordID, record.PromptKey, record.PromptID, record.Version, record.PublishedBy, record.PublishTarget, record.CreatedAt); err != nil {
		return domain.AgentPrompt{}, domain.AgentPromptPublishRecord{}, fmt.Errorf("insert prompt publish record: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return domain.AgentPrompt{}, domain.AgentPromptPublishRecord{}, err
	}
	prompt.Status = "active"
	prompt.PublishedAt = now
	prompt.UpdatedAt = now
	return prompt, record, nil
}

func (s *MySQLStore) ListAgentPromptPublishRecords(ctx context.Context, promptKey string, limit int) []domain.AgentPromptPublishRecord {
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	query := `
		SELECT record_id, prompt_key, prompt_id, version, published_by, nacos_data_id, created_at
		FROM agent_prompt_publish_records
	`
	args := []any{}
	if strings.TrimSpace(promptKey) != "" {
		query += " WHERE prompt_key = ?"
		args = append(args, strings.TrimSpace(promptKey))
	}
	query += " ORDER BY created_at DESC, record_id DESC LIMIT ?"
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil
	}
	defer rows.Close()
	items := make([]domain.AgentPromptPublishRecord, 0)
	for rows.Next() {
		var item domain.AgentPromptPublishRecord
		if err := rows.Scan(&item.RecordID, &item.PromptKey, &item.PromptID, &item.Version, &item.PublishedBy, &item.PublishTarget, &item.CreatedAt); err != nil {
			return nil
		}
		items = append(items, item)
	}
	return items
}

func (s *MySQLStore) getRun(ctx context.Context, runID string) (domain.AgentRun, bool) {
	var run domain.AgentRun
	var status string
	var blocksJSON, followupsJSON, segmentsJSON, generationJSON string
	err := s.db.QueryRowContext(ctx, `
		SELECT run_id, session_id, message_id, account_id, status, trace_id, COALESCE(content, ''), COALESCE(CAST(blocks_json AS CHAR), ''), COALESCE(CAST(followups_json AS CHAR), ''), COALESCE(CAST(segments_json AS CHAR), ''), COALESCE(CAST(generation_json AS CHAR), ''), created_at, updated_at
		FROM agent_runs
		WHERE run_id = ?
	`, runID).Scan(&run.RunID, &run.SessionID, &run.MessageID, &run.AccountID, &status, &run.TraceID, &run.Content, &blocksJSON, &followupsJSON, &segmentsJSON, &generationJSON, &run.CreatedAt, &run.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.AgentRun{}, false
	}
	run.Status = domain.RunStatus(status)
	_ = json.Unmarshal([]byte(generationJSON), &run.Generation)
	decodeRunJSON(&run, blocksJSON, followupsJSON, segmentsJSON)
	return run, err == nil
}

func scanAgentRun(rows interface{ Scan(...any) error }) (domain.AgentRun, error) {
	var item domain.AgentRun
	var status string
	var blocksJSON, followupsJSON, segmentsJSON, generationJSON string
	err := rows.Scan(
		&item.RunID,
		&item.SessionID,
		&item.MessageID,
		&item.AccountID,
		&status,
		&item.TraceID,
		&item.Content,
		&blocksJSON,
		&followupsJSON,
		&segmentsJSON,
		&generationJSON,
		&item.CreatedAt,
		&item.UpdatedAt,
	)
	item.Status = domain.RunStatus(status)
	_ = json.Unmarshal([]byte(generationJSON), &item.Generation)
	decodeRunJSON(&item, blocksJSON, followupsJSON, segmentsJSON)
	return item, err
}

func scanAgentRunWithQueryTitle(rows *sql.Rows) (domain.AgentRun, error) {
	var item domain.AgentRun
	var status string
	var blocksJSON, followupsJSON, segmentsJSON, generationJSON string
	err := rows.Scan(
		&item.RunID,
		&item.SessionID,
		&item.MessageID,
		&item.AccountID,
		&status,
		&item.TraceID,
		&item.QueryTitle,
		&item.Content,
		&blocksJSON,
		&followupsJSON,
		&segmentsJSON,
		&generationJSON,
		&item.CreatedAt,
		&item.UpdatedAt,
	)
	item.Status = domain.RunStatus(status)
	_ = json.Unmarshal([]byte(generationJSON), &item.Generation)
	decodeRunJSON(&item, blocksJSON, followupsJSON, segmentsJSON)
	return item, err
}

func decodeRunJSON(run *domain.AgentRun, blocksJSON string, followupsJSON string, segmentsJSON string) {
	if strings.TrimSpace(blocksJSON) != "" {
		_ = json.Unmarshal([]byte(blocksJSON), &run.Blocks)
	}
	if strings.TrimSpace(followupsJSON) != "" {
		_ = json.Unmarshal([]byte(followupsJSON), &run.Followups)
	}
	if strings.TrimSpace(segmentsJSON) != "" {
		_ = json.Unmarshal([]byte(segmentsJSON), &run.Segments)
	}
}

func scanAgentTraceEvents(rows *sql.Rows) []domain.AgentTraceEvent {
	items := make([]domain.AgentTraceEvent, 0)
	for rows.Next() {
		var item domain.AgentTraceEvent
		if err := rows.Scan(
			&item.TraceEventID,
			&item.RunID,
			&item.TraceID,
			&item.AccountID,
			&item.Stage,
			&item.EventType,
			&item.Model,
			&item.Status,
			&item.DurationMS,
			&item.Error,
			&item.MetadataJSON,
			&item.CreatedAt,
		); err != nil {
			return nil
		}
		items = append(items, item)
	}
	return items
}

func scanAgentPrompts(rows *sql.Rows) []domain.AgentPrompt {
	items := make([]domain.AgentPrompt, 0)
	for rows.Next() {
		var item domain.AgentPrompt
		var publishedAt sql.NullTime
		if err := rows.Scan(
			&item.PromptID,
			&item.PromptKey,
			&item.Title,
			&item.Content,
			&item.Status,
			&item.Version,
			&item.Description,
			&item.CreatedBy,
			&publishedAt,
			&item.CreatedAt,
			&item.UpdatedAt,
		); err != nil {
			return nil
		}
		if publishedAt.Valid {
			item.PublishedAt = publishedAt.Time
		}
		items = append(items, item)
	}
	return items
}

func deriveSessionTitle(content string) string {
	content = strings.TrimSpace(strings.Join(strings.Fields(content), " "))
	if content == "" {
		return "AI 导购"
	}
	cleaner := strings.NewReplacer("，", "", "。", "", "？", "", "！", "", ",", "", ".", "", "?", "", "!", "", "我想", "", "帮我", "", "推荐", "")
	content = strings.TrimSpace(cleaner.Replace(content))
	if content == "" {
		return "导购咨询"
	}
	return truncateRunes(content, 8)
}

func deriveSessionSummary(content string) string {
	content = strings.TrimSpace(strings.Join(strings.Fields(content), " "))
	if content == "" {
		return ""
	}
	return truncateRunes("用户咨询："+content, 120)
}
