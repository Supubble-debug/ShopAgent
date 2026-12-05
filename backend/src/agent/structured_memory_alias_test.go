package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

// Match ListRecentConversationRecords: capacity is the query limit, even when
// only a few records qualify. The last recent message corrects the old budget.
func structuredRecentWithCapacity(n int) []domain.ConversationRecord {
	records := make([]domain.ConversationRecord, n, 5)
	for i := range records {
		records[i] = domain.ConversationRecord{
			AccountID: "a", SessionID: "s", RunID: fmt.Sprintf("recent-%d", i), MessageID: fmt.Sprintf("recent-message-%d", i),
			UserQuery: fmt.Sprintf("近期问题%d", i), FinalAnswer: fmt.Sprintf("近期回答%d", i), CreatedAt: time.Now().Add(time.Duration(i-n) * time.Minute),
			ProductIDs: []string{fmt.Sprintf("recent-product-%d", i)}, ProductRefs: []domain.ProductCard{{ProductID: fmt.Sprintf("recent-product-%d", i), SkuID: fmt.Sprintf("recent-sku-%d", i)}},
			ToolEvidence: []domain.ConversationToolEvidence{{EventID: fmt.Sprintf("recent-tool-%d", i), RunID: fmt.Sprintf("recent-%d", i), Speaker: "tool", Historical: true}},
		}
	}
	records[n-1].UserQuery = "电脑预算改4000"
	return records
}

func aliasTestJSON(t *testing.T, value any) string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func aliasTestSources(s *structuredRetrievalStore, count int) []string {
	ids := []string{}
	for i := 1; i <= count; i++ {
		text := "电脑预算3000"
		if i > 1 {
			text = "电脑需要16GB内存"
		}
		rec, m := retrievalMemory(text, i)
		rec.ProductIDs = []string{fmt.Sprintf("old-product-%d", i)}
		rec.ProductRefs = []domain.ProductCard{{ProductID: rec.ProductIDs[0], SkuID: fmt.Sprintf("old-sku-%d", i)}}
		rec.ToolEvidence = []domain.ConversationToolEvidence{{EventID: fmt.Sprintf("old-tool-%d", i), RunID: rec.RunID, Speaker: "tool", Historical: true}}
		m.ProductIDs = rec.ProductIDs
		m.Products = rec.ProductRefs
		m.ToolEvidence = rec.ToolEvidence
		m.SourceHash = domain.StructuredSourceHash(rec)
		s.memories = append(s.memories, m)
		s.sources[rec.RunID] = rec
		ids = append(ids, m.ID)
	}
	return ids
}

func assertAliasTestInputsUnchanged(t *testing.T, recent []domain.ConversationRecord, before string, s *structuredRetrievalStore, memoriesBefore, sourcesBefore string) {
	t.Helper()
	// Include spare capacity: append must not even overwrite unused caller slots.
	if got := aliasTestJSON(t, recent[:cap(recent)]); got != before {
		t.Error("caller recent backing array changed: content, identity or order was overwritten")
	}
	if aliasTestJSON(t, s.memories) != memoriesBefore || aliasTestJSON(t, s.sources) != sourcesBefore {
		t.Error("older memory/source input was mutated")
	}
}

func assertAliasTestNoStructuredSuccess(t *testing.T, s *structuredRetrievalStore) {
	t.Helper()
	s.mu.Lock()
	traces := append([]domain.AgentTraceInput{}, s.traces...)
	s.mu.Unlock()
	for _, tr := range traces {
		if tr.EventType == "structured_selection_validated" {
			t.Error("failed structured combination was traced as a successful selection")
		}
	}
}

func TestStructuredMemoryRecentCapacitySuccess(t *testing.T) {
	for n := 1; n <= 5; n++ {
		for oldCount := 1; oldCount <= 2; oldCount++ {
			t.Run(fmt.Sprintf("recent_%d_cap_5_old_%d", n, oldCount), func(t *testing.T) {
				r, s := newStructuredRetrievalRuntime()
				recent := structuredRecentWithCapacity(n)
				ids := aliasTestSources(s, oldCount)
				before := aliasTestJSON(t, recent[:cap(recent)])
				memoriesBefore, sourcesBefore := aliasTestJSON(t, s.memories), aliasTestJSON(t, s.sources)
				wantIDs := []string{}
				for _, rec := range recent {
					wantIDs = append(wantIDs, rec.RunID)
				}
				r.llm.http.Transport = writeToolRoundTripper(func(*http.Request) (*http.Response, error) {
					return memoryHTTPResponse(aliasTestJSON(t, memoryRetrievalOutput{HasRelevantMemory: true, UsedMemoryIDs: ids, ReferencedProductIDs: []string{"old-product-1"}})), nil
				})
				query := "继续按现在预算找电脑"
				got, err := r.buildStructuredConversationMemory(context.Background(), domain.AgentRun{AccountID: "a", SessionID: "s"}, query, conversationMemory{Enabled: true, Records: recent})
				if err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(got.UsedRecordIDs, wantIDs) {
					t.Errorf("recent IDs = %v, want %v", got.UsedRecordIDs, wantIDs)
				}
				if !reflect.DeepEqual(got.UsedMemoryIDs, ids) {
					t.Errorf("memory IDs = %v, want %v", got.UsedMemoryIDs, ids)
				}
				prompt := r.formatQueryWithMemory(query, got)
				for _, want := range []string{"当前用户问题：\n" + query, "电脑预算改4000", "电脑预算3000", "sku_id=old-sku-1"} {
					if !strings.Contains(prompt, want) {
						t.Errorf("main-model input missing %q", want)
					}
				}
				if len(got.Records) != n+oldCount {
					t.Errorf("combined record count = %d", len(got.Records))
				}
				assertAliasTestInputsUnchanged(t, recent, before, s, memoriesBefore, sourcesBefore)
			})
		}
	}
}

func TestStructuredMemoryRecentCapacitySnapshotFallback(t *testing.T) {
	for n := 1; n <= 5; n++ {
		t.Run(fmt.Sprintf("recent_%d_cap_5", n), func(t *testing.T) {
			r, s := newStructuredRetrievalRuntime()
			recent := structuredRecentWithCapacity(n)
			ids := aliasTestSources(s, 1)
			s.fault = "version"
			before := aliasTestJSON(t, recent[:cap(recent)])
			recentBefore := aliasTestJSON(t, recent)
			memoriesBefore, sourcesBefore := aliasTestJSON(t, s.memories), aliasTestJSON(t, s.sources)
			r.llm.http.Transport = writeToolRoundTripper(func(*http.Request) (*http.Response, error) {
				return memoryHTTPResponse(aliasTestJSON(t, memoryRetrievalOutput{HasRelevantMemory: true, UsedMemoryIDs: ids})), nil
			})
			got, err := r.buildStructuredConversationMemory(context.Background(), domain.AgentRun{AccountID: "a", SessionID: "s"}, "继续按现在预算找电脑", conversationMemory{Enabled: true, Records: recent})
			if err == nil || err.Error() != "memory_snapshot_changed" {
				t.Fatalf("want post-combination version fallback, got %v", err)
			}
			if s.versions.Load() != 2 {
				t.Error("version changed before reaching final snapshot check")
			}
			if aliasTestJSON(t, got.Records) != recentBefore {
				t.Error("fallback returned polluted recent records")
			}
			if got.HasRelevantMemory || len(got.UsedRecordIDs)+len(got.UsedMemoryIDs) > 0 {
				t.Error("failed combination leaked a successful selection")
			}
			assertAliasTestInputsUnchanged(t, recent, before, s, memoriesBefore, sourcesBefore)
			assertAliasTestNoStructuredSuccess(t, s)
		})
	}
}

func TestStructuredMemoryRecentCapacityActualFallback(t *testing.T) {
	for n := 1; n <= 5; n++ {
		t.Run(fmt.Sprintf("recent_%d_cap_5", n), func(t *testing.T) {
			r, s := newStructuredRetrievalRuntime()
			recent := structuredRecentWithCapacity(n)
			ids := aliasTestSources(s, 1)
			s.fault = "version"
			s.records = recent
			before := aliasTestJSON(t, recent[:cap(recent)])
			recentBefore := aliasTestJSON(t, recent)
			memoriesBefore, sourcesBefore := aliasTestJSON(t, s.memories), aliasTestJSON(t, s.sources)
			correctionID := recent[n-1].RunID
			structuredCalls, legacyCalls := 0, 0
			r.llm.http.Transport = writeToolRoundTripper(func(req *http.Request) (*http.Response, error) {
				var body struct {
					Messages []ChatMessage `json:"messages"`
				}
				if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
					t.Fatal(err)
				}
				if strings.Contains(body.Messages[0].Content, "used_memory_ids") {
					structuredCalls++
					return memoryHTTPResponse(aliasTestJSON(t, memoryRetrievalOutput{HasRelevantMemory: true, UsedMemoryIDs: ids})), nil
				}
				legacyCalls++
				if !strings.Contains(body.Messages[1].Content, "电脑预算改4000") {
					t.Error("actual recent fallback selector lost latest correction")
				}
				return memoryHTTPResponse(aliasTestJSON(t, memoryRetrievalOutput{HasRelevantMemory: true, UsedRecordIDs: []string{correctionID}})), nil
			})
			query := "继续按现在预算找电脑"
			got := r.buildConversationMemory(context.Background(), domain.AgentRun{AccountID: "a", SessionID: "s"}, query)
			if structuredCalls != 1 || legacyCalls != 1 {
				t.Errorf("want structured then legacy selection, got %d/%d calls", structuredCalls, legacyCalls)
			}
			if !got.HasRelevantMemory || !reflect.DeepEqual(got.UsedRecordIDs, []string{correctionID}) || len(got.UsedMemoryIDs) > 0 {
				t.Errorf("recent fallback selection = records:%v memories:%v relevant:%v", got.UsedRecordIDs, got.UsedMemoryIDs, got.HasRelevantMemory)
			}
			if aliasTestJSON(t, got.Records) != recentBefore {
				t.Error("actual fallback returned polluted recent records")
			}
			prompt := r.formatQueryWithMemory(query, got)
			if !strings.Contains(prompt, "当前用户问题：\n"+query) || !strings.Contains(prompt, "电脑预算改4000") || strings.Contains(prompt, "电脑预算3000") {
				t.Error("actual fallback main-model input lost correction or included old budget")
			}
			assertAliasTestInputsUnchanged(t, recent, before, s, memoriesBefore, sourcesBefore)
			assertAliasTestNoStructuredSuccess(t, s)
			s.mu.Lock()
			traces := append([]domain.AgentTraceInput{}, s.traces...)
			s.mu.Unlock()
			fallbackFound := false
			for _, tr := range traces {
				if tr.EventType == "structured_fallback" && tr.Status == "failed" && strings.Contains(tr.Error, "memory_snapshot_changed") {
					fallbackFound = true
				}
			}
			if !fallbackFound {
				t.Error("missing structured failure/fallback trace")
			}
		})
	}
}
