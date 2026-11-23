package agent

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/LYP-leo/xzxg-shop/backend/internal/ragtest"
	"github.com/LYP-leo/xzxg-shop/backend/src/configcenter"
	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
	"github.com/LYP-leo/xzxg-shop/backend/src/rag"
	"github.com/LYP-leo/xzxg-shop/backend/src/store"
)

type scopedRecoveryStore struct {
	store.Store
	plans               []rag.RetrievalPlan
	first, second       domain.RetrievalResult
	firstErr, secondErr error
}

func (s *scopedRecoveryStore) SearchKnowledgeByPlan(_ context.Context, plan rag.RetrievalPlan) (domain.RetrievalResult, error) {
	s.plans = append(s.plans, plan)
	if len(s.plans) == 1 {
		return s.first, s.firstErr
	}
	return s.second, s.secondErr
}

func TestScopedKnowledgeRecovery(t *testing.T) {
	empty := func() domain.RetrievalResult {
		return domain.RetrievalResult{ExecutionStatus: "ok", EvidenceStatus: "no_match", Channels: map[string]domain.RetrievalChannel{
			"keyword": {Status: "ok"}, "vector": {Status: "disabled"}, "scope": {Status: "ok", Count: 1},
		}}
	}
	for _, name := range []string{"product", "document", "intersection", "unscoped", "error", "degraded", "ambiguous", "not_found", "no_chunks", "conflict", "no_associated", "recovery_error"} {
		t.Run(name, func(t *testing.T) {
			first := empty()
			args := map[string]any{"query": "a paraphrase without literal overlap", "product_id": "p_reliable", "limit": 3}
			expectRecovery := true
			s := &scopedRecoveryStore{first: first, second: domain.RetrievalResult{ExecutionStatus: "ok", EvidenceStatus: "unknown", Items: []domain.Citation{{ChunkID: "c", Content: "原文事实", DocumentID: "d"}}}}
			switch name {
			case "document", "intersection":
				args["document_title"] = "资料"
				s.first.DocumentScope = &domain.DocumentScope{Status: "resolved", DocumentID: "d", ReadableChunks: 1}
				if name == "document" {
					delete(args, "product_id")
				}
			case "unscoped":
				delete(args, "product_id")
				expectRecovery = false
			case "error":
				s.first.ExecutionStatus = "error"
				s.firstErr = errors.New("private SQL failure")
				expectRecovery = false
			case "degraded":
				s.first.ExecutionStatus = "degraded"
				expectRecovery = false
			case "ambiguous", "not_found", "no_chunks", "conflict":
				args["document_title"] = "资料"
				s.first.DocumentScope = &domain.DocumentScope{Status: name}
				expectRecovery = false
			case "no_associated":
				s.first.Channels["scope"] = domain.RetrievalChannel{Status: "ok", Code: "no_associated_documents"}
				expectRecovery = false
			case "recovery_error":
				s.second = domain.RetrievalResult{ExecutionStatus: "error", EvidenceStatus: "unknown", Channels: map[string]domain.RetrievalChannel{"keyword": {Status: "error", Code: "keyword_query_failed"}}}
				s.secondErr = errors.New("private SQL failure")
			}
			r := &Runtime{store: s, configs: configcenter.NewMemoryCenter(nil)}
			raw, _ := json.Marshal(args)
			obs := r.toolSearchKnowledge(context.Background(), raw)
			want := 1
			if expectRecovery {
				want = 2
			}
			if len(s.plans) != want {
				t.Fatalf("calls=%d want=%d", len(s.plans), want)
			}
			if expectRecovery {
				a, b := s.plans[0], s.plans[1]
				if b.Query != "" || a.ProductID != b.ProductID || a.DocumentTitle != b.DocumentTitle || a.DocumentID != b.DocumentID || a.Rerank.TopK != b.Rerank.TopK || a.EvidenceMaxChars != b.EvidenceMaxChars {
					t.Fatal("scope/limits changed")
				}
				attempts := obs.Result["retrieval_attempts"].([]map[string]any)
				if len(attempts) != 2 || attempts[0]["query"] != args["query"] || attempts[1]["mode"] != "bounded_scope_read" {
					t.Fatal("attempt trace lost", attempts)
				}
			}
			if name == "recovery_error" && (obs.OK || obs.Result["execution_status"] != "error") {
				t.Fatal("recovery error swallowed")
			}
			if strings.Contains(observationForModel(obs), "private SQL") {
				t.Fatal("SQL detail leaked")
			}
		})
	}
}

func TestScopedKnowledgeRecoveryMySQL(t *testing.T) {
	db := ragtest.Open(t)
	ctx := context.Background()
	s := store.NewMySQLStore(db)
	for _, id := range []string{"recovery_a", "recovery_b"} {
		if _, err := s.CreateProduct(ctx, domain.ProductUpsertInput{ProductID: id, MerchantID: "m_001", Name: id}); err != nil {
			t.Fatal(err)
		}
	}
	doc, err := s.CreateMerchantDocument(ctx, domain.KnowledgeDocumentInput{MerchantID: "m_001", ProductID: "recovery_a", Title: "独立范围甲", Content: "鞋面只允许冷水手洗，不可机洗。"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.CreateMerchantDocument(ctx, domain.KnowledgeDocumentInput{MerchantID: "m_001", ProductID: "recovery_b", Title: "独立范围乙", Content: "乙商品专属事实不能串用。"})
	if err != nil {
		t.Fatal(err)
	}
	r := &Runtime{store: s, configs: configcenter.NewMemoryCenter(nil)}
	for _, raw := range []string{`{"query":"清洗方式 滚筒洗衣机","product_id":"recovery_a"}`, `{"query":"清洗方式 滚筒洗衣机","document_title":"独立范围甲"}`, `{"query":"","product_id":"recovery_a"}`} {
		obs := r.toolSearchKnowledge(ctx, json.RawMessage(raw))
		text := observationForModel(obs)
		if !obs.OK || !strings.Contains(text, "鞋面只允许冷水手洗，不可机洗。") || strings.Contains(text, "乙商品专属事实") {
			t.Fatal(text)
		}
		items := obs.Result["items"].([]map[string]any)
		if len(items) != 1 || items[0]["document_id"] != doc.DocumentID {
			t.Fatal("foreign evidence", items)
		}
	}
	// Product coverage now performs a bounded same-source read inside the store,
	// even when a paraphrase has no literal overlap. This is related evidence,
	// not a declaration that the question's facts are fully covered.
	plan := rag.DefaultRetrievalPlan("清洗方式 滚筒洗衣机")
	plan.ProductID = "recovery_a"
	result, err := s.SearchKnowledgeByPlan(ctx, plan)
	if err != nil || len(result.Items) != 1 || result.Coverage == nil || result.Coverage.Sufficiency != "unverified" {
		t.Fatal(result, err)
	}
	conflict := r.toolSearchKnowledge(ctx, json.RawMessage(`{"query":"清洗方式","document_title":"独立范围甲","product_id":"recovery_b"}`))
	if len(conflict.ChunkIDs) != 0 || len(conflict.Result["retrieval_attempts"].([]map[string]any)) != 1 {
		t.Fatal("scope widened", conflict)
	}
}
