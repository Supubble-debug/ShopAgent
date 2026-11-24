package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

func (s *Server) handleCreateAgentSession(w http.ResponseWriter, r *http.Request) {
	account, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	var request struct {
		Title string `json:"title"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil && err.Error() != "EOF" {
		writeError(w, http.StatusBadRequest, "bad_request", "请求 JSON 不合法")
		return
	}
	if request.Title == "" {
		request.Title = "AI 导购"
	}
	session, err := s.store.CreateSession(r.Context(), account.AccountID, request.Title)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "create_session_failed", "创建会话失败")
		return
	}
	writeJSON(w, http.StatusOK, session)
}

func (s *Server) handleListAgentSessions(w http.ResponseWriter, r *http.Request) {
	account, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	page, pageSize := readPagination(r)
	items, total := paginateList(s.store.ListUserSessions(r.Context(), account.AccountID), page, pageSize)
	writeJSON(w, http.StatusOK, pagedPayload(items, page, pageSize, total))
}

func (s *Server) handleSearchAgentSessions(w http.ResponseWriter, r *http.Request) {
	account, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	page, pageSize := readPagination(r)
	items, total := s.store.SearchUserSessions(r.Context(), account.AccountID, r.URL.Query().Get("q"), page, pageSize)
	writeJSON(w, http.StatusOK, pagedPayload(items, page, pageSize, total))
}

func (s *Server) handleAgentSessionAction(w http.ResponseWriter, r *http.Request) {
	account, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, ":pin") {
		sessionID := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/agent/sessions/"), ":pin")
		if sessionID == "" || strings.Contains(sessionID, "/") {
			writeError(w, http.StatusNotFound, "not_found", "接口不存在")
			return
		}
		var request struct {
			Pinned bool `json:"pinned"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "请求 JSON 不合法")
			return
		}
		session, ok := s.store.PinSession(r.Context(), account.AccountID, sessionID, request.Pinned)
		if !ok {
			writeError(w, http.StatusNotFound, "session_not_found", "会话不存在")
			return
		}
		writeJSON(w, http.StatusOK, session)
		return
	}
	if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, ":summarize") {
		sessionID := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/agent/sessions/"), ":summarize")
		if sessionID == "" || strings.Contains(sessionID, "/") {
			writeError(w, http.StatusNotFound, "not_found", "接口不存在")
			return
		}
		detail, ok := s.store.GetSessionDetail(r.Context(), account.AccountID, sessionID)
		if !ok {
			writeError(w, http.StatusNotFound, "session_not_found", "会话不存在")
			return
		}
		title, summary := summarizeSessionDetail(detail)
		session, ok := s.store.UpdateSessionSummary(r.Context(), account.AccountID, sessionID, title, summary)
		if !ok {
			writeError(w, http.StatusNotFound, "session_not_found", "会话不存在")
			return
		}
		writeJSON(w, http.StatusOK, session)
		return
	}
	if r.Method == http.MethodGet {
		sessionID := strings.TrimPrefix(r.URL.Path, "/api/v1/agent/sessions/")
		if sessionID == "" || strings.Contains(sessionID, "/") {
			writeError(w, http.StatusNotFound, "not_found", "接口不存在")
			return
		}
		detail, ok := s.store.GetSessionDetail(r.Context(), account.AccountID, sessionID)
		if !ok {
			writeError(w, http.StatusNotFound, "session_not_found", "会话不存在")
			return
		}
		writeJSON(w, http.StatusOK, detail)
		return
	}
	if r.Method == http.MethodPatch {
		sessionID := strings.TrimPrefix(r.URL.Path, "/api/v1/agent/sessions/")
		if sessionID == "" || strings.Contains(sessionID, "/") {
			writeError(w, http.StatusNotFound, "not_found", "接口不存在")
			return
		}
		var request struct {
			Title   string `json:"title"`
			Summary string `json:"summary"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "请求 JSON 不合法")
			return
		}
		session, ok := s.store.UpdateSessionSummary(r.Context(), account.AccountID, sessionID, request.Title, request.Summary)
		if !ok {
			writeError(w, http.StatusNotFound, "session_not_found", "会话不存在")
			return
		}
		writeJSON(w, http.StatusOK, session)
		return
	}
	if r.Method == http.MethodDelete {
		sessionID := strings.TrimPrefix(r.URL.Path, "/api/v1/agent/sessions/")
		if sessionID == "" || strings.Contains(sessionID, "/") {
			writeError(w, http.StatusNotFound, "not_found", "接口不存在")
			return
		}
		if !s.store.DeleteSession(r.Context(), account.AccountID, sessionID) {
			writeError(w, http.StatusNotFound, "session_not_found", "会话不存在")
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"session_id": sessionID, "status": "deleted"})
		return
	}

	sessionID, action, ok := splitSessionAction(r.URL.Path)
	if !ok || (action != "messages:stream" && action != "messages:cancel") {
		writeError(w, http.StatusNotFound, "not_found", "接口不存在")
		return
	}

	if _, ok := s.store.GetSession(r.Context(), account.AccountID, sessionID); !ok {
		writeError(w, http.StatusNotFound, "session_not_found", "会话不存在")
		return
	}

	var request struct {
		ClientMessageID string              `json:"client_message_id"`
		Content         string              `json:"content"`
		Attachments     []domain.Attachment `json:"attachments"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "请求 JSON 不合法")
		return
	}
	if strings.TrimSpace(request.Content) == "" {
		writeError(w, http.StatusBadRequest, "empty_content", "消息内容不能为空")
		return
	}

	if err := domain.ValidateClientMessageID(request.ClientMessageID); err != nil {
		var identityError *domain.MessageIdentityError
		errors.As(err, &identityError)
		writeMessageIdentityError(w, identityError)
		return
	}
	message, _, err := s.store.CreateUserMessage(r.Context(), domain.UserMessage{
		SessionID:       sessionID,
		AccountID:       account.AccountID,
		ClientMessageID: request.ClientMessageID,
		Content:         request.Content,
		Attachments:     request.Attachments,
	})
	if err != nil {
		var identityError *domain.MessageIdentityError
		if errors.As(err, &identityError) {
			writeMessageIdentityError(w, identityError)
			return
		}
		writeError(w, http.StatusInternalServerError, "create_message_failed", "创建消息失败")
		return
	}

	run, runCreated, err := s.store.CreateTextRun(r.Context(), account.AccountID, sessionID, message.MessageID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "create_run_failed", "创建 Agent 执行失败")
		return
	}
	// Cancellation by logical message also covers losing the first message_start
	// response. A cancel request that wins creation never starts the model.
	if action == "messages:cancel" {
		run, err = s.store.CancelTextRun(r.Context(), account.AccountID, run.RunID)
		if err != nil {
			writeError(w, 503, "cancel_failed", "取消暂时失败，请重试原消息取消")
			return
		}
		s.outputNotifications.publish(run.RunID)
		writeJSON(w, 200, run)
		return
	}
	// Only the unique database creator starts work. Duplicate POSTs attach to
	// the existing durable stream, including when the first response was lost.
	if runCreated {
		go s.executeTextRun(context.WithoutCancel(r.Context()), run, message)
	}
	s.subscribeRunOutput(w, r, account.AccountID, run.RunID, 0)
}

func (s *Server) handleAgentRunAction(w http.ResponseWriter, r *http.Request) {
	account, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	runID, action, ok := splitRunAction(r.URL.Path)
	if !ok || action != "cancel" {
		writeError(w, http.StatusNotFound, "not_found", "接口不存在")
		return
	}
	run, err := s.store.CancelTextRun(r.Context(), account.AccountID, runID)
	if err != nil {
		writeError(w, http.StatusNotFound, "run_not_found", "执行不存在")
		return
	}
	s.outputNotifications.publish(run.RunID)
	writeJSON(w, http.StatusOK, map[string]string{"run_id": run.RunID, "status": string(run.Status)})
}

func (s *Server) handleAgentRunTrace(w http.ResponseWriter, r *http.Request) {
	account, ok := s.requireUser(w, r)
	if !ok {
		return
	}
	if strings.HasSuffix(r.URL.Path, "/events") {
		runID := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/agent/runs/"), "/events")
		after, err := strconv.ParseInt(r.URL.Query().Get("after_seq"), 10, 64)
		if r.URL.Query().Get("after_seq") == "" {
			after, err = 0, nil
		}
		if err != nil || after < 0 || runID == "" || strings.Contains(runID, "/") {
			writeError(w, 400, "invalid_run_cursor", "after_seq 必须为非负整数")
			return
		}
		s.subscribeRunOutput(w, r, account.AccountID, runID, after)
		return
	}
	id := strings.TrimPrefix(r.URL.Path, "/api/v1/agent/runs/")
	if id != "" && !strings.Contains(id, "/") {
		run, found := s.store.GetAgentRun(r.Context(), account.AccountID, id)
		if !found {
			writeError(w, 404, "run_not_found", "执行不存在")
			return
		}
		writeJSON(w, 200, run)
		return
	}
	runID, ok := splitRunTracePath(r.URL.Path)
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "接口不存在")
		return
	}
	events := s.store.ListAgentTrace(r.Context(), account.AccountID, runID)
	writeJSON(w, http.StatusOK, map[string]any{"items": events})
}

func upsertThinkingSegment(segments []domain.AgentSegment, step domain.ThoughtStep) []domain.AgentSegment {
	if step.ID == "" {
		return segments
	}
	for index := range segments {
		if segments[index].Type == "thinking" && segments[index].Thought != nil && segments[index].Thought.ID == step.ID {
			segments[index].Thought = &step
			return segments
		}
	}
	return append(segments, domain.AgentSegment{Type: "thinking", Thought: &step})
}

func skipSessionSummaryAfterRun(blocks []domain.AgentBlock) bool {
	for _, block := range blocks {
		switch block.Type {
		case "cart_state", "order_summary":
			return true
		}
		if block.Type == "warning" {
			switch block.Code {
			case "unsafe_request", "risk_account", "risk_blocked", "vlm_not_configured":
				return true
			}
		}
	}
	return false
}

func summarizeSessionDetail(detail domain.ChatSessionDetail) (string, string) {
	parts := make([]string, 0, len(detail.Messages))
	for _, message := range detail.Messages {
		content := strings.TrimSpace(message.Content)
		if content != "" {
			parts = append(parts, content)
		}
		if len(parts) >= 3 {
			break
		}
	}
	summary := strings.TrimSpace(strings.Join(parts, "；"))
	if summary == "" {
		summary = strings.TrimSpace(detail.Session.Summary)
	}
	title := deriveShortSessionTitle(summary)
	if summary != "" {
		summary = truncateText(summary, 500)
	}
	return title, summary
}

func deriveShortSessionTitle(content string) string {
	content = strings.TrimSpace(strings.Join(strings.Fields(content), ""))
	replacer := strings.NewReplacer("帮我", "", "我想", "", "请你", "", "推荐", "", "一下", "", "？", "", "！", "", "。", "", "，", "", ",", "", ".", "", "?", "", "!", "", "：", "", ":", "", "；", "")
	content = strings.TrimSpace(replacer.Replace(content))
	if content == "" {
		return "导购咨询"
	}
	categoryHints := []string{"手机", "电脑", "耳机", "鼠标", "键盘", "洁面", "护肤", "面霜", "运动鞋", "衣服", "食品", "订单", "优惠券", "购物车"}
	for _, hint := range categoryHints {
		if strings.Contains(content, hint) {
			if len([]rune(hint)) >= 4 {
				return truncateText(hint, 8)
			}
			return truncateText(hint+"咨询", 8)
		}
	}
	return truncateText(content, 8)
}

func truncateText(input string, limit int) string {
	runes := []rune(strings.TrimSpace(input))
	if len(runes) <= limit {
		return string(runes)
	}
	return string(runes[:limit])
}

func splitSessionAction(path string) (string, string, bool) {
	rest := strings.TrimPrefix(path, "/api/v1/agent/sessions/")
	parts := strings.Split(rest, "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", "", false
	}
	return parts[0], parts[1], true
}

func splitRunAction(path string) (string, string, bool) {
	rest := strings.TrimPrefix(path, "/api/v1/agent/runs/")
	parts := strings.Split(rest, ":")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", "", false
	}
	return parts[0], parts[1], true
}

func splitRunTracePath(path string) (string, bool) {
	rest := strings.TrimPrefix(path, "/api/v1/agent/runs/")
	parts := strings.Split(rest, "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] != "trace" {
		return "", false
	}
	return parts[0], true
}
