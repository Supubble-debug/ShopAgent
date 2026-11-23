package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/LYP-leo/xzxg-shop/backend/src/agent"
	"github.com/LYP-leo/xzxg-shop/backend/src/configcenter"
	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
	"github.com/LYP-leo/xzxg-shop/backend/src/store"
)

type productSearchValidationStore struct {
	store.Store
	queries int
}

func (s *productSearchValidationStore) SearchProductsLimit(context.Context, string, int) []domain.ProductCard {
	s.queries++
	return []domain.ProductCard{}
}

func TestProductSearchEvaluationRetainsRawParameterErrors(t *testing.T) {
	for _, tc := range []struct{ raw, code, field string }{
		{`{"query":"mouse","limit":0}`, "invalid_value", "limit"}, {`{"query":"mouse","limit":11}`, "invalid_value", "limit"},
		{`{"query":"mouse","limit":null}`, "null_not_allowed", "limit"}, {`{"query":"mouse","limit":"5"}`, "invalid_type", "limit"},
		{`{"query":"mouse","query":"other"}`, "duplicate_field", "query"}, {`{"query":"mouse","constraints":{"brands":null}}`, "null_not_allowed", "constraints.brands"},
		{`{"query":"mouse"} {}`, "invalid_json", "$"}, {`{"query":"mouse","extra":1}`, "unknown_field", "extra"},
	} {
		t.Run(tc.code+tc.field, func(t *testing.T) {
			s := &productSearchValidationStore{}
			r := agent.NewRuntime(s, configcenter.NewMemoryCenter(nil), nil, agent.RuntimeConfig{})
			server := &Server{store: s, runtime: r}
			req := httptest.NewRequest(http.MethodPost, "/eval", strings.NewReader(tc.raw))
			req = req.WithContext(context.WithValue(req.Context(), accountKey, domain.Account{AccountID: "admin_test", Role: domain.AccountRoleAdmin}))
			w := httptest.NewRecorder()
			server.handleEvalProductSearch(w, req)
			var body struct {
				OK    bool                                  `json:"ok"`
				Error *struct{ Code, Field, Reason string } `json:"error"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if w.Code != 400 || body.OK || body.Error == nil || body.Error.Code != tc.code || body.Error.Field != tc.field || body.Error.Reason == "" || s.queries != 0 {
				t.Fatal(w.Code, w.Body.String(), s.queries)
			}
		})
	}
	for _, raw := range []string{`{"query":"mouse"}`, `{"query":"mouse","limit":10,"constraints":{},"negative":{"brands":[]},"rerank_model_enabled":false,"llm_filter_enabled":false}`} {
		s := &productSearchValidationStore{}
		r := agent.NewRuntime(s, configcenter.NewMemoryCenter(nil), nil, agent.RuntimeConfig{})
		server := &Server{store: s, runtime: r}
		req := httptest.NewRequest(http.MethodPost, "/eval", strings.NewReader(raw))
		req = req.WithContext(context.WithValue(req.Context(), accountKey, domain.Account{Role: domain.AccountRoleAdmin}))
		w := httptest.NewRecorder()
		server.handleEvalProductSearch(w, req)
		if w.Code != 200 || s.queries != 1 || !strings.Contains(w.Body.String(), `"ok":true`) {
			t.Fatal(w.Code, w.Body.String(), s.queries)
		}
	}
}
