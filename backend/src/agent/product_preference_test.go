package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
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
			if containsCatalogTerm(p.Name, target) {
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

func TestReActModelControlsProductExclusionsAcrossTurns(t *testing.T) {
	r, spy, run, _ := preferenceFixture(t, "")
	spy.products = []domain.ProductCard{
		{ProductID: "p_air", Name: "MacBook Air", Brand: "Apple", Price: "8999"},
		{ProductID: "p_other", Name: "ThinkBook 笔记本", Brand: "Lenovo", Price: "4999"},
	}
	spy.recallSet, spy.recall = true, spy.products
	s := &preferenceStreamStore{preferenceTestStore: spy}
	r.replaceStoreForTest(s)
	for role, model := range map[string]string{
		modelRoleMemoryRetrieval: "memory", modelRolePlannerRoute: "route", modelRolePlannerGuideIntent: "intent",
		modelRoleNeedSummary: "need", modelRoleReactGuide: "answer",
	} {
		_, _ = r.configs.Upsert(t.Context(), domain.AppConfigInput{ConfigKey: "ai.model." + role, ConfigValue: model})
	}
	_, _ = r.configs.Upsert(t.Context(), domain.AppConfigInput{ConfigKey: "agent.followups_enabled", ConfigValue: "false"})

	const oldQuery = "推荐笔记本，不要苹果"
	for _, tc := range []struct {
		id, text, answer, negative string
		history                    bool
		wantCards                  []string
	}{
		{"first", oldQuery, "这款 ThinkBook 更符合这次的选择。", `,"negative":{"brands":["苹果"]}`, false, []string{"p_other"}},
		{"restored", "苹果也可以了，再推荐一款", "也可以考虑这款 MacBook Air。", "", true, []string{"p_air", "p_other"}},
		{"exclude_only", "不要索尼了", "好，接着看时我会避开索尼。", "", true, nil},
		{"clear_only", "品牌不限了", "可以，接下来我们按用途来选。", "", true, nil},
	} {
		t.Run(tc.id, func(t *testing.T) {
			if tc.history {
				s.history = []domain.ConversationRecord{{RunID: "first", MessageID: "m-first", UserQuery: oldQuery, FinalAnswer: "历史助手产生的未核验说法"}}
			}
			run.RunID, run.MessageID = tc.id, "m-"+tc.id
			wantSearch := len(tc.wantCards) > 0
			modelCalls := 0
			r.llm.http.Transport = writeToolRoundTripper(func(req *http.Request) (*http.Response, error) {
				var in struct {
					Model    string        `json:"model"`
					Messages []ChatMessage `json:"messages"`
				}
				if err := json.NewDecoder(req.Body).Decode(&in); err != nil {
					return nil, err
				}
				switch in.Model {
				case "memory":
					return memoryHTTPResponse(`{"has_relevant_memory":false}`), nil
				case "route":
					return memoryHTTPResponse(`{"route":"guide"}`), nil
				case "intent":
					return memoryHTTPResponse(`{"intent":"category_shop_complex","level":"P4","secondary_level":"P4C"}`), nil
				case "need":
					return memoryHTTPResponse("理解本轮选购需求。"), nil
				case "answer":
					modelCalls++
					if modelCalls == 1 {
						first := in.Messages[len(in.Messages)-1].Content
						if !strings.Contains(first, tc.text) || strings.HasPrefix(first, observationPrefix) ||
							(tc.history && !strings.Contains(first, oldQuery)) || strings.Contains(first, "历史助手产生的未核验说法") {
							t.Error("first ReAct step did not receive original user messages", first)
						}
						if wantSearch {
							return readModelResponse(`{"type":"tool_call","tool":"search_products","arguments":{"query":"笔记本","rerank_model_enabled":false,"llm_filter_enabled":false` + tc.negative + `}}`), nil
						}
						return readModelResponse("<final>" + tc.answer + "</final>"), nil
					}
					obs := in.Messages[len(in.Messages)-1].Content
					if !strings.HasPrefix(obs, observationPrefix) || !strings.Contains(obs, fmt.Sprintf(`"negative_applied":%t`, tc.negative != "")) {
						t.Error("missing search evidence in second ReAct step", obs)
					}
					return readModelResponse("<final>" + tc.answer + "<item>p_air</item><item>p_other</item></final>"), nil
				default:
					return nil, fmt.Errorf("unexpected model %s", in.Model)
				}
			})
			priorSearches := spy.calls[toolSearchProducts]
			var events []domain.SSEEvent
			var shown []string
			if err := r.Stream(t.Context(), run, domain.UserMessage{
				MessageID: run.MessageID, SessionID: run.SessionID, AccountID: run.AccountID, Content: tc.text,
			}, func(e domain.SSEEvent) error {
				events = append(events, e)
				if e.Type == "content_delta" && e.Part != nil && e.Part.Product != nil {
					shown = append(shown, e.Part.Product.ProductID)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			text, content, _ := preferenceEventChannels(events)
			end := events[len(events)-1]
			if text != content || end.Type != "message_end" || end.Text != text || end.Generation.TerminationReason != "final_complete" ||
				!strings.HasPrefix(text, tc.answer) || !slices.Equal(shown, tc.wantCards) {
				t.Fatal(text, content, shown, end)
			}
			if tc.negative != "" {
				if !strings.Contains(text, "\n\n"+excludedProductsNoticeHeading) || strings.Count(text, "MacBook Air，标价 ¥8999（品牌“苹果”）") != 1 {
					t.Fatal(text)
				}
			} else if text != tc.answer {
				t.Fatal(text)
			}
			if wantSearch && (modelCalls != 2 || spy.calls[toolSearchProducts] != priorSearches+1) ||
				!wantSearch && (modelCalls != 1 || spy.calls[toolSearchProducts] != priorSearches) {
				t.Fatal(modelCalls, spy.calls)
			}
		})
	}
}

func TestProductToolNegativeMatchesCatalogFields(t *testing.T) {
	negative := productSearchArguments{Brands: []string{"苹果"}, Terms: []string{"Air"}, Categories: []string{"电脑"}, Features: []string{"降噪"}}
	categories := []domain.Category{{CategoryID: "computers", Name: "电脑", Children: []domain.Category{{CategoryID: "laptops", Name: "笔记本"}}}}
	filter := newProductNegativeFilter(negative, []string{"Apple 苹果", "Pineapple"}, categories)
	products := []domain.ProductCard{
		{ProductID: "brand", Brand: "Apple", Name: "平板"},
		{ProductID: "term", Name: "Nike Air Max"},
		{ProductID: "category", CategoryID: "laptops", Name: "便携设备"},
		{ProductID: "feature", Name: "耳机", SellingPoints: []string{"主动降噪"}},
		{ProductID: "keep", Brand: "Pineapple", Name: "Chair AirPods 支架"},
	}
	kept, dropped, excluded := filter.apply(products)
	if !slices.Equal(productCardIDs(kept), []string{"keep"}) || !slices.Equal(dropped, []string{"brand", "term", "category", "feature"}) {
		t.Fatal(kept, dropped)
	}
	for i, reason := range []string{"品牌“苹果”", "商品词“Air”", "类目“电脑”", "特征“降噪”"} {
		if !slices.Equal(excluded[i].Reasons, []string{reason}) {
			t.Fatal(excluded)
		}
	}
	args, err := decodeReadToolArguments(toolSearchProducts, json.RawMessage(`{"query":"耳机","negative":{"features":["降噪"]}}`))
	if err != nil || !slices.Equal(args.Negative.Features, []string{"降噪"}) {
		t.Fatal(args, err)
	}
	_, err = decodeReadToolArguments(toolSearchProducts, json.RawMessage(`{"query":"耳机","constraints":{"features":["降噪"]}}`))
	if err == nil || err.Field != "constraints.features" {
		t.Fatal(err)
	}
}

func TestProductNegativeRevokesCardFromEarlierSearch(t *testing.T) {
	const query = "推荐笔记本，苹果先不考虑"
	r, spy, run, ctx := preferenceFixture(t, query)
	spy.recallSet = true
	spy.recall = []domain.ProductCard{
		{ProductID: "p_air", Name: "MacBook Air", Brand: "Apple", Price: "8999"},
		{ProductID: "p_other", Name: "ThinkBook 笔记本", Brand: "Lenovo", Price: "4999"},
	}
	spy.products = spy.recall
	replies := []string{
		`{"type":"tool_call","tool":"search_products","arguments":{"query":"笔记本"}}`,
		`{"type":"tool_call","tool":"search_products","arguments":{"query":"笔记本电脑","negative":{"brands":["苹果"]}}}`,
		`<final>看看这款 ThinkBook。<item>p_air</item><item>p_other</item></final>`,
	}
	step := 0
	r.llm.http.Transport = writeToolRoundTripper(func(*http.Request) (*http.Response, error) {
		if step == len(replies) {
			return nil, fmt.Errorf("unexpected extra model call")
		}
		response := readModelResponse(replies[step])
		step++
		return response, nil
	})
	var shown []string
	result, err := r.runReactAgent(ctx, run, readToolPlan(toolSearchProducts), query, nil, func(e domain.SSEEvent) error {
		if e.Type == "content_delta" && e.Part != nil && e.Part.Product != nil {
			shown = append(shown, e.Part.Product.ProductID)
		}
		return nil
	})
	if err != nil || !slices.Equal(shown, []string{"p_other"}) || !slices.Equal(result.ProductIDs, shown) ||
		len(result.Observations) != 2 || !slices.Contains(result.Observations[0].ProductIDs, "p_air") ||
		!slices.Contains(result.Observations[1].DroppedProductIDs, "p_air") ||
		strings.Count(result.LastText, "MacBook Air，标价 ¥8999（品牌“苹果”）") != 1 {
		t.Fatal(err, result, shown)
	}
}
