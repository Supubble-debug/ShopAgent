package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/LYP-leo/xzxg-shop/backend/src/configcenter"
	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
	"github.com/LYP-leo/xzxg-shop/backend/src/rag"
	"github.com/LYP-leo/xzxg-shop/backend/src/store"
)

type knowledgeEvalStore struct {
	store.Store
	result domain.RetrievalResult
	err    error
}

func (s knowledgeEvalStore) SearchKnowledgeByPlan(context.Context, rag.RetrievalPlan) (domain.RetrievalResult, error) {
	return s.result, s.err
}
func TestRAGEvalReturnsHealthAndActualBudgetedEvidence(t *testing.T) {
	for _, status := range []string{"ok", "degraded", "error"} {
		t.Run(status, func(t *testing.T) {
			result := domain.RetrievalResult{ExecutionStatus: status, EvidenceStatus: "unknown", Channels: map[string]domain.RetrievalChannel{"keyword": {Status: "ok"}, "vector": {Status: "disabled"}}, Items: []domain.Citation{{ChunkID: "ck", Content: "整鞋保修两年，鞋带仅保修三个月", Snippet: "整鞋", Source: "doc", Score: 1}}}
			var failure error
			if status == "error" {
				failure = errors.New("internal secret")
				result.Items = nil
				result.Channels["keyword"] = domain.RetrievalChannel{Status: "error", Code: "sql_query_failed"}
			}
			s := &Server{store: knowledgeEvalStore{result: result, err: failure}, configs: configcenter.NewMemoryCenter([]domain.AppConfig{{ConfigKey: "retrieval.evidence.max_chars", ConfigValue: "10"}})}
			req := httptest.NewRequest(http.MethodPost, "/eval/rag", strings.NewReader(`{"query":"鞋带","top_k":3}`))
			req = req.WithContext(context.WithValue(req.Context(), accountKey, domain.Account{Role: domain.AccountRoleAdmin}))
			recorder := httptest.NewRecorder()
			s.handleEvalRAGRecall(recorder, req)
			if recorder.Code != 200 {
				t.Fatal(recorder.Code)
			}
			var response struct {
				Items     []domain.Citation  `json:"items"`
				Execution string             `json:"execution_status"`
				Evidence  string             `json:"evidence_status"`
				Budget    rag.EvidenceReport `json:"evidence_budget"`
			}
			if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
			if response.Execution != status || response.Evidence != "unknown" || strings.Contains(recorder.Body.String(), "secret") {
				t.Fatal(recorder.Body.String())
			}
			if status != "error" && (len(response.Items) != 1 || len([]rune(response.Items[0].Content)) != 10 || !response.Items[0].Truncated || !response.Budget.Limited || response.Items[0].ChunkID != "ck") {
				t.Fatal(recorder.Body.String())
			}
		})
	}
}
