package store

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/LYP-leo/xzxg-shop/backend/internal/ragtest"
	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

func structuredStoreFixture(t *testing.T) (*MySQLStore, string) {
	t.Helper()
	db := ragtest.Open(t)
	s := NewMySQLStore(db)
	for n := 0; n < 2; n++ {
		if e := s.MigrateStructuredMemory(t.Context()); e != nil {
			t.Fatal(e)
		}
	}
	session, e := s.CreateSession(t.Context(), "acct_user_001", "structured fixture")
	if e != nil {
		t.Fatal(e)
	}
	return s, session.SessionID
}
func addStructuredSource(t *testing.T, s *MySQLStore, session string, n int, at time.Time, status, text string) string {
	t.Helper()
	id := fmt.Sprintf("memory_run_%d", n)
	message := "message_" + id
	if _, e := s.db.Exec(`INSERT INTO user_messages(message_id,session_id,account_id,client_message_id,content,attachments_json,created_at) VALUES(?,?,'acct_user_001',?,?,'[]',?)`, message, session, message, text, at); e != nil {
		t.Fatal(e)
	}
	if _, e := s.db.Exec(`INSERT INTO agent_runs(run_id,session_id,message_id,account_id,status,trace_id,content,created_at,updated_at) VALUES(?,?,?,'acct_user_001',?,'trace','历史回答',?,?)`, id, session, message, status, at, at); e != nil {
		t.Fatal(e)
	}
	return id
}
func structuredChunk(t *testing.T, s *MySQLStore, session, run string, offset int, version int64) domain.StructuredMemory {
	t.Helper()
	r, e := s.StructuredMemorySource(t.Context(), "acct_user_001", session, run)
	if e != nil {
		t.Fatal(e)
	}
	_, _, end := domain.StructuredSourceChunk(r, offset, 256)
	return domain.StructuredMemory{ID: domain.StructuredMemoryID(r, offset), SchemaVersion: 1, Version: version, SourceRunID: r.RunID, SourceMessageID: r.MessageID, OccurredAt: domain.StructuredSourceOccurredAt(r), UpdatedAt: time.Now(), Start: offset, End: end, SourceHash: domain.StructuredSourceHash(r), Items: []domain.StructuredMemoryItem{}}
}
func TestStructuredMemoryExactWindowComplementMySQL(t *testing.T) {
	s, session := structuredStoreFixture(t)
	ctx := t.Context()
	now := time.Now().Truncate(time.Second)
	for n := 1; n <= 10; n++ {
		addStructuredSource(t, s, session, n, now.Add(time.Duration(n-10)*time.Minute), "completed", fmt.Sprintf("问题%d", n))
	}
	addStructuredSource(t, s, session, 11, now, "running", "当前未完成")
	recent := s.ListRecentConversationRecords(ctx, "acct_user_001", session, now.Add(-24*time.Hour), 5)
	if len(recent) != 5 || recent[0].RunID != "memory_run_6" || recent[4].RunID != "memory_run_10" {
		t.Fatal(recent)
	}
	v, e := s.AcquireStructuredMemory(ctx, "acct_user_001", session, "lease")
	if e != nil {
		t.Fatal(e)
	}
	for n := 1; n <= 5; n++ {
		for {
			source, found, e := s.NextStructuredMemorySource(ctx, "acct_user_001", session, now.Add(-24*time.Hour), 5)
			if e != nil || !found || source.Record.RunID != fmt.Sprintf("memory_run_%d", n) {
				t.Fatal(source, found, e)
			}
			m := structuredChunk(t, s, session, source.Record.RunID, source.Offset, v+1)
			if e = s.SaveStructuredMemory(ctx, "acct_user_001", session, "lease", v, m); e != nil {
				t.Fatal(e)
			}
			v++
			if m.End == domain.StructuredSourceLength(source.Record) {
				break
			}
		}
	}
	_, found, e := s.NextStructuredMemorySource(ctx, "acct_user_001", session, now.Add(-24*time.Hour), 5)
	if e != nil || found {
		t.Fatal(found, e)
	}
	// Invalid window-turn config follows the legacy store fallback, including >20.
	source, found, e := s.NextStructuredMemorySource(ctx, "acct_user_001", session, now.Add(-24*time.Hour), 21)
	if e != nil || found {
		t.Fatal(source, found, e)
	}
	s.ReleaseStructuredMemory(ctx, "acct_user_001", session, "lease")
}
func TestStructuredMemoryExpiryUnderFiveAndLateCompletionMySQL(t *testing.T) {
	s, session := structuredStoreFixture(t)
	now := time.Now().Truncate(time.Second)
	ctx := t.Context()
	old := addStructuredSource(t, s, session, 1, now.Add(-26*time.Hour), "completed", "预算3000")
	late := addStructuredSource(t, s, session, 2, now.Add(-25*time.Hour), "running", "较早但尚未完成")
	recent := addStructuredSource(t, s, session, 3, now.Add(-time.Hour), "completed", "继续")
	if got := s.ListRecentConversationRecords(ctx, "acct_user_001", session, now.Add(-24*time.Hour), 5); len(got) != 1 || got[0].RunID != recent {
		t.Fatal(got)
	}
	source, ok, e := s.NextStructuredMemorySource(ctx, "acct_user_001", session, now.Add(-24*time.Hour), 5)
	if e != nil || !ok || source.Record.RunID != old {
		t.Fatal(source, ok, e)
	}
	// A later read with the naturally moved clock discovers expiry without a new run.
	if _, e = s.db.Exec(`UPDATE agent_runs SET status='completed' WHERE run_id=?`, late); e != nil {
		t.Fatal(e)
	}
	v, e := s.AcquireStructuredMemory(ctx, "acct_user_001", session, "lease")
	if e != nil {
		t.Fatal(e)
	}
	for {
		source, ok, e = s.NextStructuredMemorySource(ctx, "acct_user_001", session, now.Add(-24*time.Hour), 5)
		if e != nil {
			t.Fatal(e)
		}
		if !ok {
			break
		}
		m := structuredChunk(t, s, session, source.Record.RunID, source.Offset, v+1)
		if e = s.SaveStructuredMemory(ctx, "acct_user_001", session, "lease", v, m); e != nil {
			t.Fatal(e)
		}
		v++
	}
	source, ok, e = s.NextStructuredMemorySource(ctx, "acct_user_001", session, now.Add(2*time.Hour), 5)
	if e != nil || !ok || source.Record.RunID != recent {
		t.Fatal(source, ok, e)
	}
}
func TestStructuredMemoryLeaseCASAtomicRetryAndIsolationMySQL(t *testing.T) {
	s, session := structuredStoreFixture(t)
	ctx := t.Context()
	run := addStructuredSource(t, s, session, 1, time.Now().Add(-48*time.Hour), "completed", "电脑预算3000")
	// Separate store instances share the database lease; exactly one wins.
	const concurrency = 8
	var wg sync.WaitGroup
	tokens := make(chan string, concurrency)
	for n := 0; n < concurrency; n++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			token := fmt.Sprintf("lease%d", n)
			if _, e := NewMySQLStore(s.db).AcquireStructuredMemory(ctx, "acct_user_001", session, token); e == nil {
				tokens <- token
			}
		}(n)
	}
	wg.Wait()
	close(tokens)
	var token string
	wins := 0
	for v := range tokens {
		token = v
		wins++
	}
	if wins != 1 {
		t.Fatal(wins)
	}
	m := structuredChunk(t, s, session, run, 0, 1)
	// Fault after the memory INSERT, before progress: the entire transaction rolls back.
	if _, e := s.db.Exec(`CREATE TRIGGER memory_coverage_fault BEFORE INSERT ON conversation_memory_coverage FOR EACH ROW SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT='test fault'`); e != nil {
		t.Fatal(e)
	}
	if e := s.SaveStructuredMemory(ctx, "acct_user_001", session, token, 0, m); e == nil {
		t.Fatal("fault ignored")
	}
	var count int
	if e := s.db.QueryRow(`SELECT COUNT(*) FROM conversation_memories`).Scan(&count); e != nil || count != 0 {
		t.Fatal(count, e)
	}
	if v, e := s.StructuredMemoryVersion(ctx, "acct_user_001", session); e != nil || v != 0 {
		t.Fatal(v, e)
	}
	if _, e := s.db.Exec(`DROP TRIGGER memory_coverage_fault`); e != nil {
		t.Fatal(e)
	}
	if e := s.SaveStructuredMemory(ctx, "acct_user_001", session, token, 0, m); e != nil {
		t.Fatal(e)
	}
	if e := s.SaveStructuredMemory(ctx, "acct_user_001", session, token, 0, m); !errors.Is(e, ErrMemoryLease) {
		t.Fatal("duplicate stale task accepted", e)
	}
	if _, e := s.db.Exec(`UPDATE conversation_memory_state SET lease_until=DATE_SUB(NOW(6),INTERVAL 1 SECOND) WHERE session_id=?`, session); e != nil {
		t.Fatal(e)
	}
	if _, e := s.AcquireStructuredMemory(ctx, "acct_user_001", session, "takeover"); e != nil {
		t.Fatal(e)
	}
	next := structuredChunk(t, s, session, run, m.End, 2)
	if e := s.SaveStructuredMemory(ctx, "acct_user_001", session, token, 1, next); !errors.Is(e, ErrMemoryLease) {
		t.Fatal("expired worker accepted", e)
	}
	// Simulated restart resumes exact durable offset, not the next run.
	source, found, e := NewMySQLStore(s.db).NextStructuredMemorySource(ctx, "acct_user_001", session, time.Now().Add(-24*time.Hour), 5)
	if e != nil || !found || source.Offset != m.End {
		t.Fatal(source, found, e)
	}
	if e := s.SaveStructuredMemory(ctx, "acct_user_001", session, "takeover", 1, next); e != nil {
		t.Fatal(e)
	}
	if _, e := s.StructuredMemorySource(ctx, "other", session, run); e == nil {
		t.Fatal("cross-account read")
	}
	other, e := s.CreateSession(ctx, "acct_user_001", "other session")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.StructuredMemorySource(ctx, "acct_user_001", other.SessionID, run); e == nil {
		t.Fatal("cross-session read")
	}
	if got, e := s.ListStructuredMemories(ctx, "other", session, 0, 16); e != nil || len(got) != 0 {
		t.Fatal(got, e)
	}
	if _, e = s.db.Exec(`UPDATE chat_sessions SET deleted_at=NOW() WHERE session_id=?`, session); e != nil {
		t.Fatal(e)
	}
	if got, e := s.ListStructuredMemories(ctx, "acct_user_001", session, 0, 16); e != nil || len(got) != 0 {
		t.Fatal(got, e)
	}
	if _, e = s.StructuredMemorySource(ctx, "acct_user_001", session, run); e == nil {
		t.Fatal("deleted source read")
	}
	if _, e = s.AcquireStructuredMemory(ctx, "acct_user_001", session, "deleted"); e == nil {
		t.Fatal("deleted session claimed")
	}
	if e = s.SaveStructuredMemory(context.Background(), "acct_user_001", session, "takeover", 2, next); e == nil {
		t.Fatal("deleted session write")
	}
}
