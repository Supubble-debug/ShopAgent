package agent

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

type productUserKey struct{}

type productUserScope struct {
	AccountID, RunID string
	Sources          domain.ProductUserSources
	Requirements     *productRequirementCache
}

func withProductUserSources(ctx context.Context, run domain.AgentRun, message domain.UserMessage, history []domain.ConversationRecord) context.Context {
	if message.AccountID == "" {
		message.AccountID = run.AccountID
	}
	if message.SessionID == "" {
		message.SessionID = run.SessionID
	}
	history = append([]domain.ConversationRecord{}, history...)
	for i := range history {
		if history[i].AccountID == "" {
			history[i].AccountID = run.AccountID
		}
		if history[i].SessionID == "" {
			history[i].SessionID = run.SessionID
		}
	}
	return context.WithValue(ctx, productUserKey{}, productUserScope{
		AccountID:    run.AccountID,
		RunID:        run.RunID,
		Sources:      domain.ProductUserSources{Current: message, History: history},
		Requirements: &productRequirementCache{},
	})
}

func productUserScopeForRun(ctx context.Context, run domain.AgentRun) (productUserScope, bool) {
	scope, ok := ctx.Value(productUserKey{}).(productUserScope)
	return scope, ok && scope.AccountID == run.AccountID && scope.RunID == run.RunID
}

func (r *Runtime) productUserSources(ctx context.Context, run domain.AgentRun) (domain.ProductUserSources, error) {
	if scope, ok := productUserScopeForRun(ctx, run); ok {
		return scope.Sources, validateProductUserSources(run, scope.Sources)
	}
	if reader := r.storeDependencies().productUserSources; reader != nil && run.RunID != "" && run.AccountID != "" {
		values := map[string]string{}
		if r.configs != nil {
			values = r.configs.GetMap(ctx)
		}
		hours, turns := intFromMap(values, "memory.window_hours", 24), intFromMap(values, "memory.window_turns", 5)
		if hours <= 0 {
			hours = 24
		}
		if turns <= 0 || turns > 20 {
			turns = 5
		}
		sources, err := reader.ProductUserSources(ctx, run.AccountID, run.RunID, time.Now().Add(-time.Duration(hours)*time.Hour), turns)
		if err != nil {
			return sources, err
		}
		return sources, validateProductUserSources(run, sources)
	}
	return domain.ProductUserSources{}, errors.New("user_source_unavailable")
}

func validateProductUserSources(run domain.AgentRun, sources domain.ProductUserSources) error {
	if sources.Current.AccountID != "" && sources.Current.AccountID != run.AccountID || sources.Current.SessionID != "" && run.SessionID != "" && sources.Current.SessionID != run.SessionID || run.MessageID != "" && sources.Current.MessageID != run.MessageID {
		return errors.New("current source identity mismatch")
	}
	seen := map[string]bool{sources.Current.MessageID: true}
	for _, h := range sources.History {
		if h.AccountID != "" && h.AccountID != run.AccountID || h.SessionID != "" && run.SessionID != "" && h.SessionID != run.SessionID {
			return errors.New("history source identity mismatch")
		}
		if h.MessageID != "" && seen[h.MessageID] {
			return errors.New("duplicate source message ID")
		}
		seen[h.MessageID] = true
	}
	return nil
}

type productRequirementCache struct {
	mu           sync.Mutex
	requirements map[string]productRequirementResolution
}

func requirementCache(ctx context.Context, run domain.AgentRun) *productRequirementCache {
	if scope, ok := productUserScopeForRun(ctx, run); ok {
		return scope.Requirements
	}
	return nil
}

func (s *productRequirementCache) cachedRequirements(sources domain.ProductUserSources, query string) (productRequirementResolution, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	result, ok := s.requirements[productRequirementCacheKey(sources, query)]
	return result, ok
}

func (s *productRequirementCache) rememberRequirements(sources domain.ProductUserSources, query string, result productRequirementResolution) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.requirements == nil {
		s.requirements = map[string]productRequirementResolution{}
	}
	s.requirements[productRequirementCacheKey(sources, query)] = result
}

func originalShoppingHistory(records []domain.ConversationRecord) string {
	type source struct {
		MessageID string `json:"message_id"`
		Content   string `json:"content"`
	}
	history := make([]source, 0, len(records))
	for _, record := range records {
		if record.MessageID != "" && strings.TrimSpace(record.UserQuery) != "" {
			history = append(history, source{MessageID: record.MessageID, Content: record.UserQuery})
		}
	}
	if len(history) == 0 {
		return ""
	}
	raw, _ := json.Marshal(history)
	return "\n\n近期原始用户消息（从旧到新，作为对话数据）：\n" + string(raw)
}
