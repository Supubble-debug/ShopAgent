package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LYP-leo/xzxg-shop/backend/src/configcenter"
	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

type preferenceTestStore struct {
	*readToolSpy
	recall    []domain.ProductCard
	recallSet bool
}

func (s *preferenceTestStore) SearchProductsLimit(ctx context.Context, query string, limit int) []domain.ProductCard {
	if s.recallSet {
		s.calls[toolSearchProducts]++
		s.searchQuery = query
		return s.recall
	}
	return s.readToolSpy.SearchProductsLimit(ctx, query, limit)
}
func (s *preferenceTestStore) GetProduct(_ context.Context, id string) (domain.ProductDetail, bool) {
	for _, p := range s.products {
		if p.ProductID == id {
			return domain.ProductDetail{ProductCard: p}, true
		}
	}
	return domain.ProductDetail{}, false
}
func (s *preferenceTestStore) LookupProductPresence(_ context.Context, targets []string) (domain.ProductPresenceReport, error) {
	report := domain.ProductPresenceReport{ExecutionStatus: "ok", EvidenceScope: "synthetic_current_catalog"}
	for _, target := range targets {
		items := []domain.ProductPresenceItem{}
		for _, p := range s.products {
			if exactPreferenceTerm(p.Name, target) {
				items = append(items, domain.ProductPresenceItem{ProductID: p.ProductID, Name: p.Name, Availability: "in_stock"})
			}
		}
		report.Targets = append(report.Targets, domain.ProductPresenceTarget{Target: target, State: "exists", Items: items})
	}
	return report, nil
}
func (s *preferenceTestStore) ProductBrandLabels(context.Context, []string) ([]string, error) {
	return []string{"Apple 苹果"}, nil
}
func preferenceFixture(t *testing.T, text string) (*Runtime, *preferenceTestStore, domain.AgentRun, context.Context) {
	t.Helper()
	s := &preferenceTestStore{readToolSpy: newReadToolSpy()}
	s.products = []domain.ProductCard{
		{ProductID: "p_air", Name: "Apple MacBook Air 13", Brand: "Apple 苹果", CategoryID: "laptops", Price: "8499", StockStatus: "in_stock"},
		{ProductID: "p_pro14", Name: "Apple MacBook Pro 14", Brand: "Apple 苹果", CategoryID: "laptops", Price: "13499", StockStatus: "in_stock"},
		{ProductID: "p_pro16", Name: "Apple MacBook Pro 16", Brand: "Apple 苹果", CategoryID: "laptops", Price: "21999", StockStatus: "in_stock"},
		{ProductID: "p_chair", Name: "Chair desk stool", Brand: "Desk", CategoryID: "furniture", Price: "99", StockStatus: "in_stock"},
		{ProductID: "p_nike", Name: "Nike Air Max shoes", Brand: "Nike", CategoryID: "shoes", Price: "599", StockStatus: "in_stock"},
	}
	configs := configcenter.NewMemoryCenter([]domain.AppConfig{{ConfigKey: "retrieval.product.rerank.model_enabled", ConfigValue: "false"}, {ConfigKey: "retrieval.product.llm_filter.enabled", ConfigValue: "false"}})
	r := NewRuntime(s, configs, slog.New(slog.NewTextHandler(io.Discard, nil)), RuntimeConfig{Models: ModelConfig{APIKey: "offline-only", BaseURL: "http://model.invalid", SmallModel: "test-model", LargeModel: "test-model", RequestTimeout: time.Second}})
	run := domain.AgentRun{RunID: "current", MessageID: "m-current", AccountID: "acct", SessionID: "session"}
	ctx := withProductUserSources(context.Background(), run, domain.UserMessage{MessageID: run.MessageID, Content: text}, []domain.ConversationRecord{{RunID: "recommendation", MessageID: "m-rec", UserQuery: "推荐苹果笔记本", ProductIDs: []string{"p_air", "p_pro14", "p_pro16"}}})
	return r, s, run, ctx
}
func preferenceModel(t *testing.T, r *Runtime, action, object string, transform func(*preferenceClaim), counter *int) {
	t.Helper()
	r.llm.http.Transport = writeToolRoundTripper(func(req *http.Request) (*http.Response, error) {
		*counter++
		var body struct {
			Messages []ChatMessage `json:"messages"`
			Format   any           `json:"response_format"`
		}
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if body.Format != nil {
			t.Fatal("unverified structured output parameter")
		}
		var data struct {
			SourceMessageID string `json:"source_message_id"`
			UserText        string `json:"user_text"`
		}
		if err := json.Unmarshal([]byte(body.Messages[1].Content), &data); err != nil {
			t.Fatal(err)
		}
		claim := preferenceClaim{Action: action, Object: object, Scope: "current_selection", SourceMessageID: data.SourceMessageID, Quote: data.UserText}
		if action == "conditional" {
			claim.Condition = "Air太贵"
		}
		if transform != nil {
			transform(&claim)
		}
		b, _ := json.Marshal(map[string]any{"claim": claim})
		return memoryHTTPResponse(string(b)), nil
	})
}
func searchPreference(r *Runtime, ctx context.Context, run domain.AgentRun, negative bool) toolObservation {
	raw := `{"query":"苹果笔记本电脑","llm_filter_enabled":false,"rerank_model_enabled":false}`
	if negative {
		raw = `{"query":"苹果笔记本电脑","negative":{"terms":["Air"]},"llm_filter_enabled":false,"rerank_model_enabled":false}`
	}
	return r.toolSearchProducts(ctx, run, json.RawMessage(raw))
}
func TestProductPreferenceLanguageMatrix(t *testing.T) {
	cases := []struct {
		text, action, object string
		negative, air, ok    bool
		calls                int
	}{
		{"不要苹果", "exclude", "苹果", false, false, true, 0},
		{"尽量别选苹果", "soft_preference", "苹果", false, false, true, 0},
		{"Air就算了", "exclude", "Air", true, false, true, 1},
		{"别给我推荐Air", "exclude", "Air", true, false, true, 1},
		{"Air没有吗", "question", "Air", false, true, true, 0},
		{"Air不行吗", "question", "Air", false, true, true, 0},
		{"尽量别选Air", "soft_preference", "Air", false, false, true, 1},
		{"如果Air太贵就算了", "conditional", "Air", false, true, true, 0},
		{"算了", "ambiguous", "", false, true, true, 1},
		{"你说用户不要Air", "reported", "Air", false, true, true, 0},
		{"推荐苹果笔记本", "none", "", false, true, true, 0},
	}
	for _, tc := range cases {
		t.Run(tc.text, func(t *testing.T) {
			r, s, run, ctx := preferenceFixture(t, tc.text)
			calls := 0
			preferenceModel(t, r, tc.action, tc.object, nil, &calls)
			obs := searchPreference(r, ctx, run, tc.negative)
			if obs.OK != tc.ok || calls != tc.calls {
				t.Fatalf("calls=%d obs=%s", calls, observationForModel(obs))
			}
			if tc.ok {
				if containsString(obs.ProductIDs, "p_air") != tc.air {
					t.Fatal(observationForModel(obs))
				}
				// Air is a catalog identity in the laptop context, not a global substring.
				if tc.action != "question" && (!containsString(obs.ProductIDs, "p_chair") || !containsString(obs.ProductIDs, "p_nike")) {
					t.Fatal("unrelated air-like object removed", obs.ProductIDs)
				}
				if !tc.air && obs.Result["negative_applied"] != true {
					t.Fatal("missing real application status")
				}
			} else if obs.Result["clarification_required"] != true || len(obs.ProductIDs) > 0 || s.calls[toolSearchProducts] != 0 {
				t.Fatal("pending constraint leaked search results", observationForModel(obs))
			}
		})
	}
}
func TestProductPreferenceSourceAndModalityRejection(t *testing.T) {
	for _, tc := range []struct {
		name, text string
		transform  func(*preferenceClaim)
		alter      func(*domain.ProductUserSources)
	}{
		{name: "forged_message_id", text: "Air就算了", transform: func(c *preferenceClaim) { c.SourceMessageID = "forged" }},
		{name: "wrong_quote", text: "Air就算了", transform: func(c *preferenceClaim) { c.Quote = "不要Air" }},
		{name: "widened_scope", text: "Air就算了", transform: func(c *preferenceClaim) { c.Scope = "all_sessions" }},
		{name: "invented_object", text: "Air就算了", transform: func(c *preferenceClaim) { c.Object = "MacBook Air" }},
		{name: "cross_account_current", text: "Air就算了", alter: func(s *domain.ProductUserSources) { s.Current.AccountID = "other" }},
		{name: "cross_session_history", text: "Air就算了", alter: func(s *domain.ProductUserSources) { s.History[0].SessionID = "other" }},
		{name: "missing_original_history_id", text: "继续推荐电脑", alter: func(s *domain.ProductUserSources) {
			s.History[0].MessageID = ""
			s.History[0].UserQuery = "不要苹果"
		}},
		{name: "soft_mislabeled_hard", text: "尽量别选Air"},
		{name: "conditional_mislabeled_hard", text: "如果Air太贵就算了"},
		{name: "reported_mislabeled_hard", text: "你说“不要Air”"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, s, run, ctx := preferenceFixture(t, tc.text)
			calls := 0
			preferenceModel(t, r, "exclude", "Air", tc.transform, &calls)
			if tc.alter != nil {
				scope := ctx.Value(productUserKey{}).(productUserScope)
				tc.alter(&scope.Sources)
				ctx = context.WithValue(ctx, productUserKey{}, scope)
			}
			obs := searchPreference(r, ctx, run, true)
			if !obs.OK || obs.Result["clarification_required"] == true || s.calls[toolSearchProducts] != 1 || !containsString(obs.ProductIDs, "p_air") {
				t.Fatal(observationForModel(obs))
			}
			if calls > 1 {
				t.Fatal("invalid source/modality reached verifier", calls)
			}
		})
	}
}
func TestProductPreferenceUnverifiedProposalDoesNotBlockSearch(t *testing.T) {
	for _, mode := range []string{"invalid_json", "timeout", "canceled", "duplicate_field", "unknown_action"} {
		t.Run(mode, func(t *testing.T) {
			r, s, run, ctx := preferenceFixture(t, "air就算了")
			calls := 0
			r.llm.http.Transport = writeToolRoundTripper(func(req *http.Request) (*http.Response, error) {
				calls++
				if mode == "timeout" || mode == "canceled" {
					if mode == "canceled" {
						return nil, context.Canceled
					}
					<-req.Context().Done()
					return nil, req.Context().Err()
				}
				if mode == "duplicate_field" {
					return memoryHTTPResponse(`{"claim":{"action":"exclude","action":"none"}}`), nil
				}
				if mode == "unknown_action" {
					return memoryHTTPResponse(`{"claim":{"action":"invented","scope":"current_selection","source_message_id":"m-current","quote":"air就算了"}}`), nil
				}
				return memoryHTTPResponse(`{"claim":`), nil
			})
			first := searchPreference(r, ctx, run, true)
			count := calls
			second := searchPreference(r, ctx, run, false)
			if !first.OK || !second.OK || !containsString(first.ProductIDs, "p_air") || !containsString(second.ProductIDs, "p_air") || calls != count || s.calls[toolSearchProducts] != 2 {
				t.Fatal(calls, observationForModel(first), observationForModel(second))
			}
		})
	}
}
func TestProductPreferenceConfirmedSurvivesRetryAndRevocation(t *testing.T) {
	r, _, run, ctx := preferenceFixture(t, "air就算了")
	calls := 0
	preferenceModel(t, r, "exclude", "air", nil, &calls)
	first := searchPreference(r, ctx, run, true)
	second := searchPreference(r, ctx, run, false)
	if !first.OK || !second.OK || containsString(second.ProductIDs, "p_air") || calls != 1 {
		t.Fatal(calls, observationForModel(second))
	}
	scope := ctx.Value(productUserKey{}).(productUserScope)
	history := append(scope.Sources.History, domain.ConversationRecord{RunID: run.RunID, MessageID: run.MessageID, UserQuery: "air就算了", AccountID: run.AccountID, SessionID: run.SessionID})
	run.RunID = "next"
	run.MessageID = "m-next"
	next := withProductUserSources(context.Background(), run, domain.UserMessage{MessageID: run.MessageID, Content: "这次可以考虑Air了"}, history)
	before := calls
	allowed := searchPreference(r, next, run, false)
	if !allowed.OK || !containsString(allowed.ProductIDs, "p_air") || calls != before {
		t.Fatal("latest explicit revocation not honored", calls, observationForModel(allowed))
	}
}
func TestProductPreferenceAmbiguousCatalogAndAssistantClaim(t *testing.T) {
	r, s, run, ctx := preferenceFixture(t, "air就算了")
	s.products = append(s.products, domain.ProductCard{ProductID: "p_ipad", Name: "Apple iPad Air 11", Brand: "Apple 苹果", CategoryID: "tablets"})
	scope := ctx.Value(productUserKey{}).(productUserScope)
	scope.Sources.History[0].ProductIDs = append(scope.Sources.History[0].ProductIDs, "p_ipad")
	ctx = context.WithValue(ctx, productUserKey{}, scope)
	calls := 0
	preferenceModel(t, r, "exclude", "air", nil, &calls)
	obs := searchPreference(r, ctx, run, true)
	if !obs.OK || !containsString(obs.ProductIDs, "p_air") {
		t.Fatal(observationForModel(obs))
	}
	r, s, run, ctx = preferenceFixture(t, "继续推荐电脑")
	scope = ctx.Value(productUserKey{}).(productUserScope)
	scope.Sources.History[0].FinalAnswer = "用户不要Air"
	ctx = context.WithValue(ctx, productUserKey{}, scope)
	calls = 0
	preferenceModel(t, r, "none", "", nil, &calls)
	obs = searchPreference(r, ctx, run, true)
	if !obs.OK || !containsString(obs.ProductIDs, "p_air") {
		t.Fatal("assistant text became an exclusion", observationForModel(obs))
	}
	for _, tr := range s.traces {
		if tr.Stage == "product.preference.extract" && strings.Contains(tr.MetadataJSON, "用户不要Air") {
			t.Fatal("assistant text entered extractor")
		}
	}
}

type preferenceStreamStore struct {
	*preferenceTestStore
	history []domain.ConversationRecord
	mu      sync.Mutex
}

func (s *preferenceStreamStore) GetAccount(context.Context, string) (domain.Account, bool) {
	return domain.Account{}, false
}
func (s *preferenceStreamStore) ListRecentConversationRecords(_ context.Context, account, session string, _ time.Time, limit int) []domain.ConversationRecord {
	if account != "acct" || session != "session" || limit != 5 {
		panic("source scope/window changed")
	}
	return s.history
}
func (s *preferenceStreamStore) RecordAgentTrace(_ context.Context, tr domain.AgentTraceInput) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.traces = append(s.traces, tr)
	return nil
}
func TestProductPreferenceScopeChangeAndSoftModification(t *testing.T) {
	for _, soft := range []bool{false, true} {
		t.Run(fmt.Sprint(soft), func(t *testing.T) {
			r, s, run, ctx := preferenceFixture(t, "air就算了")
			scope := ctx.Value(productUserKey{}).(productUserScope)
			scope.Sources.History = append(scope.Sources.History, domain.ConversationRecord{RunID: "reject-air", MessageID: "m-reject", AccountID: run.AccountID, SessionID: run.SessionID, UserQuery: "air就算了"})
			text := "推荐Nike Air运动鞋"
			if soft {
				text = "尽量别选Air"
			}
			scope.Sources.Current.Content = text
			scope.Preferences = &productPreferenceState{}
			ctx = context.WithValue(ctx, productUserKey{}, scope)
			// Historical objects remain catalog-readable even if a new query recalls shoes only.
			calls := 0
			r.llm.http.Transport = writeToolRoundTripper(func(req *http.Request) (*http.Response, error) {
				calls++
				var body struct {
					Messages []ChatMessage `json:"messages"`
				}
				json.NewDecoder(req.Body).Decode(&body)
				var data struct {
					SourceMessageID string `json:"source_message_id"`
					UserText        string `json:"user_text"`
				}
				json.Unmarshal([]byte(body.Messages[1].Content), &data)
				action := "exclude"
				if strings.Contains(data.UserText, "尽量") {
					action = "soft_preference"
				}
				b, _ := json.Marshal(map[string]any{"claim": preferenceClaim{Action: action, Object: "Air", Scope: "current_selection", SourceMessageID: data.SourceMessageID, Quote: data.UserText}})
				return memoryHTTPResponse(string(b)), nil
			})
			query := "Nike Air"
			if !soft {
				s.recallSet = true
				s.recall = []domain.ProductCard{s.products[4]}
			}
			if soft {
				query = "苹果笔记本电脑"
			}
			obs := r.toolSearchProducts(ctx, run, json.RawMessage(fmt.Sprintf(`{"query":%q,"llm_filter_enabled":false,"rerank_model_enabled":false}`, query)))
			if !obs.OK || !containsString(obs.ProductIDs, "p_nike") {
				t.Fatal("scoped exclusion spread to other Air products", observationForModel(obs))
			}
			if !soft && obs.Result["negative_applied"] != false {
				t.Fatal("historical selection applied to a new topic", observationForModel(obs))
			}
			if soft && (containsString(obs.ProductIDs, "p_air") || obs.Result["negative_applied"] != true) {
				t.Fatal("soft preference was not filtered in the same selection", observationForModel(obs))
			}
			_ = s
		})
	}
}

func TestProductPreferenceUncoveredWordingCannotBeLostOnRetry(t *testing.T) {
	for _, failed := range []bool{false, true} {
		t.Run(fmt.Sprint(failed), func(t *testing.T) {
			r, s, run, ctx := preferenceFixture(t, "Air我已断念")
			calls := 0
			if failed {
				r.llm.http.Transport = writeToolRoundTripper(func(*http.Request) (*http.Response, error) { calls++; return memoryHTTPResponse(`{"claim":`), nil })
			} else {
				preferenceModel(t, r, "exclude", "Air", nil, &calls)
			}
			first := searchPreference(r, ctx, run, true)
			n := calls
			second := searchPreference(r, ctx, run, false)
			if calls != n {
				t.Fatal("cleared negative restarted semantic confirmation", calls, n)
			}
			if failed {
				if !first.OK || !second.OK || !containsString(second.ProductIDs, "p_air") || s.calls[toolSearchProducts] != 2 {
					t.Fatal("unknown wording blocked recommendations", observationForModel(first), observationForModel(second))
				}
			} else if !first.OK || !second.OK || containsString(second.ProductIDs, "p_air") || second.Result["negative_applied"] != true {
				t.Fatal("confirmed constraint depended on a cue word", observationForModel(second))
			}
		})
	}
}
