package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/LYP-leo/xzxg-shop/backend/src/agent"
	"github.com/LYP-leo/xzxg-shop/backend/src/configcenter"
	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

type productRerankEvalStore struct{ productSearchValidationStore }

func (s *productRerankEvalStore) SearchProductsLimit(context.Context, string, int) []domain.ProductCard {
	s.queries++
	return []domain.ProductCard{{ProductID: "p_shoe", Name: "运动鞋", Price: "499.00"}}
}

func TestProductRerankEvalHTTPCompatibility(t *testing.T) {
	var calls atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		calls.Add(1)
		var body struct {
			Input struct {
				Query     string   `json:"query"`
				Documents []string `json:"documents"`
			} `json:"input"`
		}
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if strings.Contains(body.Input.Query, "本轮用户原文") || !strings.Contains(body.Input.Query, "兼容输入") || len(body.Input.Documents) != 1 || !strings.Contains(body.Input.Documents[0], "price: 499.00") {
			t.Errorf("unexpected rerank input: %+v", body.Input)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"output":{"results":[{"index":0,"relevance_score":0.95}]}}`))
	}))
	defer provider.Close()
	s := &productRerankEvalStore{}
	runtime := agent.NewRuntime(s, configcenter.NewMemoryCenter([]domain.AppConfig{
		{ConfigKey: "retrieval.product.rerank.base_url", ConfigValue: provider.URL},
		{ConfigKey: "retrieval.product.rerank.api_key", ConfigValue: "offline"},
	}), nil, agent.RuntimeConfig{})
	server := &Server{store: s, runtime: runtime}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/eval/products", strings.NewReader(`{"query":"运动鞋","llm_filter_enabled":false}`))
	req = req.WithContext(context.WithValue(req.Context(), accountKey, domain.Account{AccountID: "admin_test", Role: domain.AccountRoleAdmin}))
	w := httptest.NewRecorder()
	server.handleEvalProductSearch(w, req)
	var response struct {
		OK     bool `json:"ok"`
		Rerank struct {
			Succeeded    bool `json:"model_call_succeeded"`
			Requirements struct {
				SourceStatus string `json:"source_status"`
			} `json:"requirements"`
		} `json:"rerank"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if w.Code != 200 || !response.OK || !response.Rerank.Succeeded || response.Rerank.Requirements.SourceStatus != "unavailable" || calls.Load() != 1 || s.queries != 1 {
		t.Fatal(w.Code, w.Body.String(), calls.Load(), s.queries)
	}
}
