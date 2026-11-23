package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LYP-leo/xzxg-shop/backend/src/configcenter"
	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

type structuredRetrievalStore struct {
	*memoryRepairStore
	memories []domain.StructuredMemory
	sources  map[string]domain.ConversationRecord
	fault    string
	versions atomic.Int64
	updates  atomic.Int64
}

func (s *structuredRetrievalStore) AcquireStructuredMemory(context.Context, string, string, string) (int64, error) {
	s.updates.Add(1)
	return 0, errors.New("no_background_test_work")
}
func (s *structuredRetrievalStore) ReleaseStructuredMemory(context.Context, string, string, string) {}
func (s *structuredRetrievalStore) NextStructuredMemorySource(context.Context, string, string, time.Time, int) (domain.StructuredMemorySource, bool, error) {
	return domain.StructuredMemorySource{}, false, nil
}
func (s *structuredRetrievalStore) StructuredMemoryUpdateContext(context.Context, string, string, string) ([]domain.StructuredMemory, error) {
	return nil, nil
}
func (s *structuredRetrievalStore) SaveStructuredMemory(context.Context, string, string, string, int64, domain.StructuredMemory) error {
	return errors.New("not_called")
}
func (s *structuredRetrievalStore) StructuredMemoryVersion(context.Context, string, string) (int64, error) {
	if s.fault == "version" {
		return s.versions.Add(1), nil
	}
	return 1, nil
}
func (s *structuredRetrievalStore) ListStructuredMemories(_ context.Context, account, session string, after int64, limit int) ([]domain.StructuredMemory, error) {
	if s.fault == "read" {
		return nil, errors.New("read_failed")
	}
	if account != "a" || session != "s" {
		return nil, errors.New("scope_mismatch")
	}
	out := []domain.StructuredMemory{}
	for _, m := range s.memories {
		if m.Sequence > after {
			out = append(out, m)
			if len(out) == limit {
				break
			}
		}
	}
	return out, nil
}
func (s *structuredRetrievalStore) StructuredMemorySource(_ context.Context, account, session, run string) (domain.ConversationRecord, error) {
	if s.fault == "source" {
		return domain.ConversationRecord{}, errors.New("source_failed")
	}
	r, ok := s.sources[run]
	if !ok || r.AccountID != account || r.SessionID != session {
		return r, errors.New("source_scope")
	}
	return r, nil
}
func retrievalMemory(text string, n int) (domain.ConversationRecord, domain.StructuredMemory) {
	r := domain.ConversationRecord{AccountID: "a", SessionID: "s", RunID: fmt.Sprintf("old%d", n), MessageID: fmt.Sprintf("msg%d", n), UserQuery: text, FinalAnswer: "助手说用户不要苹果，历史库存10件", CreatedAt: time.Now().Add(time.Duration(n-100) * time.Hour)}
	m := domain.StructuredMemory{ID: domain.StructuredMemoryID(r, 0), Sequence: int64(n), SchemaVersion: 1, Version: int64(n), SourceRunID: r.RunID, SourceMessageID: r.MessageID, OccurredAt: r.CreatedAt, UpdatedAt: time.Now(), Start: 0, End: len([]rune(text)), SourceHash: domain.StructuredSourceHash(r)}
	m.Items = []domain.StructuredMemoryItem{{ID: m.ID + "_0", Kind: "constraint", Speaker: "user", Quote: text, Scope: "msg1", Target: "电脑", Key: "预算", Operation: "assert", Relation: "new", Status: "active"}}
	return r, m
}
func newStructuredRetrievalRuntime() (*Runtime, *structuredRetrievalStore) {
	r, old := newMemoryRepairRuntime()
	s := &structuredRetrievalStore{memoryRepairStore: old, sources: map[string]domain.ConversationRecord{}}
	r.replaceStoreForTest(s)
	r.configs = configcenter.NewMemoryCenter([]domain.AppConfig{{ConfigKey: "memory.structured_enabled", ConfigValue: "true"}, {ConfigKey: "ai.model.memory_retrieval", ConfigValue: "selected-memory-role"}})
	return r, s
}
func TestStructuredMemorySelectorIncludesChangeContextWhenModelOnlySelectsOldRequirement(t *testing.T) {
	r, s := newStructuredRetrievalRuntime()
	s.records = nil
	a, ma := retrievalMemory("电脑预算3000", 1)
	b, mb := retrievalMemory("电脑预算改4000", 2)
	c, mc := retrievalMemory("取消电脑预算限制", 3)
	d, md := retrievalMemory("电脑预算重新定为3000", 4)
	mb.Items[0].Operation = "correct"
	mb.Items[0].Relation = "correct"
	mb.Items[0].Supersedes = []string{ma.Items[0].ID}
	mc.Items[0].Operation = "revoke"
	mc.Items[0].Relation = "revoke"
	mc.Items[0].Supersedes = []string{mb.Items[0].ID}
	md.Items[0].Operation = "assert"
	md.Items[0].Relation = "new"
	md.Items[0].RelatedItemIDs = []string{ma.Items[0].ID, mc.Items[0].ID}
	// Summary creation order deliberately contradicts evidence order.
	ma.UpdatedAt = md.UpdatedAt.Add(time.Hour)
	s.memories = []domain.StructuredMemory{ma, mb, mc, md}
	for _, v := range []domain.ConversationRecord{a, b, c, d} {
		s.sources[v.RunID] = v
	}
	r.llm.http.Transport = writeToolRoundTripper(func(req *http.Request) (*http.Response, error) {
		var body struct {
			Model string `json:"model"`
		}
		json.NewDecoder(req.Body).Decode(&body)
		if body.Model != "selected-memory-role" {
			t.Error(body.Model)
		}
		return memoryHTTPResponse(fmt.Sprintf(`{"has_relevant_memory":true,"used_memory_ids":[%q],"used_record_ids":[],"referenced_product_ids":[]}`, ma.ID)), nil
	})
	m, err := r.buildStructuredConversationMemory(context.Background(), domain.AgentRun{AccountID: "a", SessionID: "s"}, "继续，预算按目前有效要求", conversationMemory{Enabled: true})
	if err != nil || len(m.UsedMemoryIDs) != 4 || len(m.UsedRecordIDs) != 0 || !m.HasRelevantMemory {
		t.Fatal(m, err)
	}
	prompt := r.formatQueryWithMemory("继续", m)
	for _, want := range []string{"取消电脑预算限制", "电脑预算重新定为3000", "related_item_ids", "superseded_by", "revoked", "source_message_id=msg4", "speaker", "库存价格必须当前重新查询"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("missing %q", want)
		}
	}
	if strings.Contains(prompt, "session.Summary") {
		t.Fatal("legacy summary injected")
	}
}
func TestStructuredMemoryProductRoundsAndRecentCorrection(t *testing.T) {
	r, s := newStructuredRetrievalRuntime()
	a, ma := retrievalMemory("给我推荐电脑，预算3000", 1)
	b, mb := retrievalMemory("再推荐一轮电脑", 2)
	a.ProductIDs = []string{"p1", "p2"}
	a.ProductRefs = []domain.ProductCard{{ProductID: "p2", SkuID: "sku2"}}
	b.ProductIDs = []string{"p2", "p3"}
	b.ProductRefs = []domain.ProductCard{{ProductID: "p3", SkuID: "sku3"}}
	ma.ProductIDs = a.ProductIDs
	ma.Products = a.ProductRefs
	ma.SourceHash = domain.StructuredSourceHash(a)
	mb.ProductIDs = b.ProductIDs
	mb.Products = b.ProductRefs
	mb.SourceHash = domain.StructuredSourceHash(b)
	s.memories = []domain.StructuredMemory{ma, mb}
	s.sources[a.RunID] = a
	s.sources[b.RunID] = b
	recent := domain.ConversationRecord{RunID: "recent", MessageID: "m-recent", AccountID: "a", SessionID: "s", UserQuery: "电脑预算改4000", CreatedAt: time.Now()}
	r.llm.http.Transport = writeToolRoundTripper(func(*http.Request) (*http.Response, error) {
		return memoryHTTPResponse(fmt.Sprintf(`{"has_relevant_memory":true,"used_memory_ids":[%q,%q],"referenced_product_ids":["p3"],"used_record_ids":[]}`, ma.ID, mb.ID)), nil
	})
	m, e := r.buildStructuredConversationMemory(context.Background(), domain.AgentRun{AccountID: "a", SessionID: "s"}, "第二个电脑", conversationMemory{Enabled: true, Records: []domain.ConversationRecord{recent}})
	if e != nil {
		t.Fatal(e)
	}
	prompt := r.formatQueryWithMemory("第二个电脑", m)
	for _, want := range []string{"source_run_id=old1", "第2个商品 item_id=p2 sku_id=sku2", "source_run_id=old2", "第2个商品 item_id=p3 sku_id=sku3", "电脑预算改4000"} {
		if !strings.Contains(prompt, want) {
			t.Fatal(want, prompt)
		}
	}
}
func TestStructuredMemoryFailuresFallBackToOriginalRecentPath(t *testing.T) {
	for _, fault := range []string{"read", "source", "version", "json", "unknown_memory", "unknown_record", "unknown_product", "wrong_account", "wrong_session", "source_mismatch", "relation_missing"} {
		t.Run(fault, func(t *testing.T) {
			r, s := newStructuredRetrievalRuntime()
			s.fault = fault
			a, ma := retrievalMemory("电脑预算3000", 1)
			s.memories = []domain.StructuredMemory{ma}
			s.sources[a.RunID] = a
			if fault == "wrong_account" {
				a.AccountID = "foreign"
				s.sources[a.RunID] = a
			}
			if fault == "wrong_session" {
				a.SessionID = "foreign"
				s.sources[a.RunID] = a
			}
			if fault == "source_mismatch" {
				a.UserQuery = "原文修改"
				s.sources[a.RunID] = a
			}
			if fault == "relation_missing" {
				s.memories[0].Items[0].Supersedes = []string{"forged"}
			}
			r.llm.http.Transport = writeToolRoundTripper(func(req *http.Request) (*http.Response, error) {
				var body struct {
					Messages []ChatMessage `json:"messages"`
				}
				json.NewDecoder(req.Body).Decode(&body)
				if !strings.Contains(body.Messages[0].Content, "used_memory_ids") {
					return memoryHTTPResponse(`{"has_relevant_memory":true,"used_record_ids":["first"],"referenced_product_ids":["p_tent"]}`), nil
				}
				output := fmt.Sprintf(`{"has_relevant_memory":true,"used_memory_ids":[%q],"used_record_ids":[],"referenced_product_ids":[]}`, ma.ID)
				switch fault {
				case "json":
					output = "broken"
				case "unknown_memory":
					output = strings.ReplaceAll(output, ma.ID, "forged")
				case "unknown_record":
					output = strings.ReplaceAll(output, `"used_record_ids":[]`, `"used_record_ids":["old1"]`)
				case "unknown_product":
					output = strings.ReplaceAll(output, `"referenced_product_ids":[]`, `"referenced_product_ids":["forged"]`)
				}
				return memoryHTTPResponse(output), nil
			})
			m := r.buildConversationMemory(context.Background(), domain.AgentRun{AccountID: "a", SessionID: "s"}, "继续")
			if !m.HasRelevantMemory || len(m.UsedMemoryIDs) != 0 || len(m.UsedRecordIDs) != 1 || m.UsedRecordIDs[0] != "first" {
				t.Fatal(m)
			}
		})
	}
}
func TestStructuredMemoryDisabledHasNoNewReadsOrCalls(t *testing.T) {
	r, s := newStructuredRetrievalRuntime()
	r.configs = configcenter.NewMemoryCenter(nil)
	s.fault = "read"
	calls := 0
	r.llm.http.Transport = writeToolRoundTripper(func(req *http.Request) (*http.Response, error) {
		calls++
		var body struct {
			Messages []ChatMessage `json:"messages"`
		}
		json.NewDecoder(req.Body).Decode(&body)
		if strings.Contains(body.Messages[0].Content, "used_memory_ids") {
			t.Error("new prompt on disabled path")
		}
		return memoryHTTPResponse(`{"has_relevant_memory":true,"used_record_ids":["first"],"referenced_product_ids":[]}`), nil
	})
	m := r.buildConversationMemory(context.Background(), domain.AgentRun{AccountID: "a", SessionID: "s"}, "继续")
	if !m.HasRelevantMemory || calls != 1 || s.updates.Load() != 0 {
		t.Fatal(m, calls, s.updates.Load())
	}
	r.UpdateStructuredMemoryAfterRun(context.Background(), domain.AgentRun{AccountID: "a", SessionID: "s"})
	if s.updates.Load() != 0 {
		t.Fatal("disabled generated new summary")
	}
}

func TestStructuredMemorySelectionUsesSharedBudgetAndTimeout(t *testing.T) {
	for _, mode := range []string{"enforce_unknown_capability", "timeout"} {
		t.Run(mode, func(t *testing.T) {
			r, s := newStructuredRetrievalRuntime()
			source, m := retrievalMemory("电脑预算3000", 1)
			s.memories = []domain.StructuredMemory{m}
			s.sources[source.RunID] = source
			cfg := r.llm.Config()
			cfg.RequestTimeout = 20 * time.Millisecond
			if mode == "enforce_unknown_capability" {
				cfg.BudgetPolicy = policyJSON(syntheticPolicy(cfg.BaseURL, "enforce"))
			}
			r.baseConfig.Models = cfg
			r.llm.UpdateConfig(cfg)
			calls := 0
			r.llm.http.Transport = writeToolRoundTripper(func(req *http.Request) (*http.Response, error) {
				calls++
				<-req.Context().Done()
				return nil, req.Context().Err()
			})
			_, e := r.buildStructuredConversationMemory(context.Background(), domain.AgentRun{AccountID: "a", SessionID: "s"}, "继续", conversationMemory{Enabled: true})
			if e == nil {
				t.Fatal("budget/timeout boundary bypassed")
			}
			if mode == "enforce_unknown_capability" && calls != 0 {
				t.Fatal("unknown model capability sent request", calls)
			}
		})
	}
}
