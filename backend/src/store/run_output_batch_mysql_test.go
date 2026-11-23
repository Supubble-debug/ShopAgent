package store

import (
	"testing"

	"github.com/LYP-leo/xzxg-shop/backend/internal/ragtest"
	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

func TestRunOutputBatchUsesOneInsertAndPreservesReplayMySQL(t *testing.T) {
	db := ragtest.Open(t)
	db.SetMaxOpenConns(1) // Keep session status counters on the same connection.
	s := NewMySQLStore(db)
	message, _, err := s.CreateUserMessage(t.Context(), domain.UserMessage{AccountID: "acct_user_001", SessionID: "batch_session", ClientMessageID: "batch_message", Content: "batch"})
	if err != nil {
		t.Fatal(err)
	}
	run, _, err := s.CreateTextRun(t.Context(), message.AccountID, message.SessionID, message.MessageID)
	if err != nil {
		t.Fatal(err)
	}
	insertCount := func() uint64 {
		t.Helper()
		var key string
		var count uint64
		if err := db.QueryRow("SHOW SESSION STATUS LIKE 'Com_insert'").Scan(&key, &count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	events := []domain.SSEEvent{
		{Type: "content_delta", Part: &domain.AgentBlock{Type: "text", Content: "甲"}},
		{Type: "text_delta", Delta: "甲"},
		{Type: "block_delta", Block: &domain.AgentBlock{Type: "product_card"}},
		{Type: "text_delta", Delta: "乙"},
	}
	run.Content = "甲乙"
	before := insertCount()
	if err := s.CommitRunOutput(t.Context(), run, events, false); err != nil {
		t.Fatal(err)
	}
	if delta := insertCount() - before; delta != 1 {
		t.Fatalf("four events used %d INSERT statements, want one", delta)
	}
	out, err := s.ReadRunOutput(t.Context(), run.AccountID, run.RunID, 0)
	if err != nil || out.LastSeq != 4 || len(out.Events) != 4 || out.Snapshot.Content != "甲乙" {
		t.Fatalf("invalid snapshot/replay: %+v, %v", out, err)
	}
	for i, event := range out.Events {
		if event.Seq != int64(i+1) || event.Type != events[i].Type {
			t.Fatalf("event order changed: %+v", out.Events)
		}
	}
	out, err = s.ReadRunOutput(t.Context(), run.AccountID, run.RunID, 2)
	if err != nil || len(out.Events) != 2 || out.Events[0].Type != "block_delta" || out.Events[1].Delta != "乙" {
		t.Fatalf("cursor replay changed: %+v, %v", out, err)
	}
	before = insertCount()
	if err := s.CommitRunOutput(t.Context(), run, nil, false); err != nil {
		t.Fatal(err)
	}
	if insertCount() != before {
		t.Fatal("empty batch inserted an event")
	}
	run.Status = domain.RunStatusCompleted
	run.Generation = &domain.GenerationSummary{GenerationStatus: "success"}
	if err := s.CommitRunOutput(t.Context(), run, nil, true); err != nil {
		t.Fatal(err)
	}
	out, err = s.ReadRunOutput(t.Context(), run.AccountID, run.RunID, 4)
	if err != nil || out.LastSeq != 5 || len(out.Events) != 1 || out.Events[0].Type != "message_end" || out.Events[0].Snapshot.Content != "甲乙" {
		t.Fatalf("terminal snapshot/replay changed: %+v, %v", out, err)
	}
}
