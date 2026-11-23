package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
	"github.com/LYP-leo/xzxg-shop/backend/src/store"
)

func (s *Server) executeTextRun(base context.Context, run domain.AgentRun, message domain.UserMessage) {
	ctx, cancel := context.WithTimeout(base, store.TextRunTimeout)
	defer cancel()
	var mu sync.Mutex
	var pending runOutputBatch
	var terminal domain.SSEEvent
	snapshot := run
	closed := false
	var persistErr error
	var currentText strings.Builder
	flushText := func() {
		if currentText.Len() > 0 {
			snapshot.Segments = append(snapshot.Segments, domain.AgentSegment{Type: "text", Text: currentText.String()})
			currentText.Reset()
		}
	}
	// Snapshot includes the current text segment, without splitting it at each DB flush.
	durableSnapshot := func() domain.AgentRun {
		copy := snapshot
		copy.Segments = append([]domain.AgentSegment(nil), snapshot.Segments...)
		if currentText.Len() > 0 {
			copy.Segments = append(copy.Segments, domain.AgentSegment{Type: "text", Text: currentText.String()})
		}
		return copy
	}
	flush := func() error {
		if len(pending.events) == 0 {
			return nil
		}
		writeCtx, stop := context.WithTimeout(ctx, 4*time.Second)
		defer stop()
		err := s.store.CommitRunOutput(writeCtx, durableSnapshot(), pending.events, false)
		if err == nil {
			pending.clear()
			s.outputNotifications.publish(run.RunID)
		}
		return err
	}
	emit := func(e domain.SSEEvent) error {
		mu.Lock()
		defer mu.Unlock()
		if e.Type == "message_end" {
			terminal = e
			return nil
		}
		if closed {
			return context.Canceled
		}
		if persistErr != nil {
			return persistErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		switch e.Type {
		case "text_delta":
			snapshot.Content += e.Delta
			currentText.WriteString(e.Delta)
		case "block_delta", "content_delta":
			block := e.Block
			if e.Type == "content_delta" {
				block = e.Part
			}
			if block != nil && block.Type != "text" {
				flushText()
				snapshot.Blocks = append(snapshot.Blocks, *block)
				b := *block
				snapshot.Segments = append(snapshot.Segments, domain.AgentSegment{Type: "block", Block: &b})
			}
		case "followups":
			snapshot.Followups = append([]string(nil), e.Questions...)
		case "thinking_delta":
			if e.Step != nil {
				snapshot.Segments = upsertThinkingSegment(snapshot.Segments, *e.Step)
			}
		}
		if pending.append(e) {
			persistErr = flush()
			if persistErr != nil {
				cancel()
			}
		}
		return persistErr
	}
	monitorDone := make(chan struct{})
	go func() {
		defer close(monitorDone)
		flushTick := time.NewTicker(250 * time.Millisecond)
		defer flushTick.Stop()
		cancelTick := time.NewTicker(250 * time.Millisecond)
		defer cancelTick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-flushTick.C:
				mu.Lock()
				if !closed && persistErr == nil {
					persistErr = flush()
					if persistErr != nil {
						cancel()
					}
				}
				mu.Unlock()
			case <-cancelTick.C:
				check, stop := context.WithTimeout(ctx, time.Second)
				r, ok := s.store.GetAgentRun(check, run.AccountID, run.RunID)
				stop()
				if ok && r.Status != domain.RunStatusRunning {
					cancel()
					return
				}
			}
		}
	}()
	var streamErr error
	runtimePanicked := false
	func() {
		defer func() {
			if p := recover(); p != nil {
				runtimePanicked = true
				streamErr = fmt.Errorf("runtime panic: %v", p)
			}
		}()
		streamErr = s.runtime.Stream(ctx, run, message, emit)
	}()
	mu.Lock()
	closed = true
	flushText()
	if terminal.Text != "" {
		snapshot.Content = terminal.Text
	}
	snapshot.Status = terminal.RunStatus
	snapshot.Generation = terminal.Generation
	if snapshot.Generation == nil || snapshot.Status == "" || snapshot.Status == domain.RunStatusRunning {
		snapshot.Status = domain.RunStatusFailed
		snapshot.Generation = &domain.GenerationSummary{GenerationStatus: "error", TerminationReason: "runtime_failed", AnswerQuality: "unknown"}
	}
	if runtimePanicked {
		snapshot.Status = domain.RunStatusFailed
		snapshot.Generation.GenerationStatus = "error"
		snapshot.Generation.TerminationReason = "runtime_panic"
	}
	if ctx.Err() != nil && snapshot.Status != domain.RunStatusCanceled {
		snapshot.Status = domain.RunStatusFailed
		snapshot.Generation.TerminationReason = "execution_stopped"
	}
	snapshot.Generation.DeliveryStatus = "persisted"
	cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
	// A failed commit can have an uncertain acknowledgement. Do not append that
	// batch again: the terminal snapshot carries any remaining text as a whole.
	if persistErr != nil {
		pending.clear()
	}
	err := s.store.CommitRunOutput(cleanup, snapshot, pending.events, true)
	stop()
	if err == nil {
		s.outputNotifications.publish(run.RunID)
	}
	mu.Unlock()
	cancel()
	<-monitorDone
	if err != nil && !errors.Is(err, store.ErrRunTerminal) {
		s.logger.Error("persist text run failed; lease will expire", "run_id", run.RunID, "error", err)
	}
	if err == nil || errors.Is(err, store.ErrRunTerminal) {
		audit, stop := context.WithTimeout(context.Background(), 3*time.Second)
		if saved, ok := s.store.GetAgentRun(audit, run.AccountID, run.RunID); ok {
			snapshot = saved
		}
		metadata, _ := json.Marshal(map[string]any{"generation": snapshot.Generation, "run_status": snapshot.Status, "stream_error": streamErr != nil})
		generationStatus := "unknown"
		if snapshot.Generation != nil {
			generationStatus = snapshot.Generation.GenerationStatus
		}
		_ = s.store.RecordAgentTrace(audit, domain.AgentTraceInput{RunID: run.RunID, TraceID: run.TraceID, AccountID: run.AccountID, Stage: "generation", EventType: "summary", Status: generationStatus, MetadataJSON: string(metadata)})
		stop()
	}
	if err == nil && snapshot.Status == domain.RunStatusCompleted {
		s.runtime.UpdateStructuredMemoryAfterRun(context.Background(), snapshot)
	}
	if err == nil && streamErr == nil && snapshot.Generation != nil && snapshot.Generation.GenerationStatus == "success" && !skipSessionSummaryAfterRun(snapshot.Blocks) {
		go func() {
			ctx, stop := context.WithTimeout(context.Background(), 20*time.Second)
			defer stop()
			s.runtime.UpdateSessionSummaryAfterRun(ctx, run, message, snapshot.Content)
		}()
	}
}

func (s *Server) subscribeRunOutput(w http.ResponseWriter, r *http.Request, accountID, runID string, after int64) {
	// Register before reading so a commit between replay and live waiting is
	// still observed. Notifications only wake readers; the database owns output.
	wake, unsubscribe := s.outputNotifications.subscribe(runID)
	defer unsubscribe()
	read := func() (domain.RunOutput, error) {
		ctx, stop := context.WithTimeout(r.Context(), 5*time.Second)
		defer stop()
		return s.store.ReadRunOutput(ctx, accountID, runID, after)
	}
	out, err := read()
	if err != nil {
		switch {
		case errors.Is(err, sql.ErrNoRows):
			writeError(w, 404, "run_not_found", "执行不存在")
		case errors.Is(err, store.ErrRunCursor):
			writeError(w, 400, "invalid_run_cursor", "游标超出执行事件范围")
		default:
			writeError(w, 503, "run_output_unavailable", "回答暂时无法读取，请重连原执行")
		}
		return
	}
	if _, ok := w.(http.Flusher); !ok {
		writeError(w, 500, "stream_unsupported", "当前环境不支持流式响应")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	controller := http.NewResponseController(w)
	write := func(e domain.SSEEvent) error {
		payload, err := json.Marshal(e)
		if err != nil {
			return err
		}
		_ = controller.SetWriteDeadline(time.Now().Add(10 * time.Second))
		_, err = fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", e.Seq, e.Type, payload)
		if err == nil {
			err = controller.Flush()
		}
		return err
	}
	// Other API processes and maintenance workers are covered by this fallback.
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()
	for {
		if out.Reset {
			if err = write(domain.SSEEvent{Type: "snapshot", Seq: out.LastSeq, RunID: runID, RunStatus: out.Snapshot.Status, Snapshot: &out.Snapshot, Code: "replay_compacted"}); err != nil {
				return
			}
			after = out.LastSeq
		}
		for _, e := range out.Events {
			if err = write(e); err != nil {
				return
			}
			after = e.Seq
		}
		if out.Snapshot.Status != domain.RunStatusRunning && after >= out.LastSeq {
			return
		}
		if !out.Enabled {
			return
		}
		// Drain large history immediately; only poll when caught up.
		if after < out.LastSeq {
			out, err = read()
			if err != nil {
				return
			}
			continue
		}
		select {
		case <-r.Context().Done():
			return
		case <-heartbeat.C:
			_ = controller.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if _, err = w.Write([]byte(": heartbeat\n\n")); err != nil {
				return
			}
			if controller.Flush() != nil {
				return
			}
		case <-tick.C:
		case <-wake:
		}
		out, err = read()
		if err != nil {
			return
		}
	}
}

func (s *Server) MaintainTextRuns(ctx context.Context) {
	for {
		check, stop := context.WithTimeout(ctx, 15*time.Second)
		if err := s.store.MaintainRunOutput(check); err != nil && ctx.Err() == nil {
			s.logger.Error("text run maintenance failed", "error", err)
		}
		stop()
		timer := time.NewTimer(time.Minute)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}
