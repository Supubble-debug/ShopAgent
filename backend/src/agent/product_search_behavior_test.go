package agent

import (
	"slices"
	"strings"
	"testing"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

func TestProductSearchPriceFiltersBeforeRerankAndCards(t *testing.T) {
	for _, tc := range []struct {
		name, prices, kind string
		want, dropped      []string
	}{
		{"inclusive_bounds", `,"min_price":999.5,"max_price":1000`, "recommendations",
			[]string{"p_min", "p_max"}, []string{"p_low", "p_high", "p_unknown"}},
		{"only_max", `,"max_price":999.5`, "recommendations",
			[]string{"p_low", "p_min"}, []string{"p_max", "p_high", "p_unknown"}},
		{"only_min", `,"min_price":1000`, "recommendations",
			[]string{"p_max", "p_high"}, []string{"p_low", "p_min", "p_unknown"}},
		{"all_filtered", `,"min_price":999.51,"max_price":999.99`, "hard_constraints_no_match",
			nil, []string{"p_low", "p_min", "p_max", "p_high", "p_unknown"}},
		{"no_bounds", "", "recommendations",
			[]string{"p_low", "p_min", "p_max", "p_high", "p_unknown"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, s, run, requests := rerankInputFixture(t)
			s.products = []domain.ProductCard{
				{ProductID: "p_low", Name: "运动鞋", Price: "999.49"},
				{ProductID: "p_min", Name: "运动鞋", Price: "999.50"},
				{ProductID: "p_max", Name: "运动鞋", Price: "1000.00"},
				{ProductID: "p_high", Name: "运动鞋", Price: "1000.01"},
				{ProductID: "p_unknown", Name: "运动鞋"},
			}
			ctx := withProductUserSources(t.Context(), run, domain.UserMessage{MessageID: run.MessageID, Content: "推荐运动鞋，预算500以内"}, nil)
			obs := rerankSearch(r, ctx, run, `{"query":"运动鞋","llm_filter_enabled":false`+tc.prices+`}`)
			if !obs.OK || obs.Result["result_kind"] != tc.kind || !slices.Equal(obs.DroppedProductIDs, tc.dropped) {
				t.Fatal(observationForModel(obs))
			}
			if (obs.Result["hard_constraints"] != nil) != (tc.prices != "") {
				t.Fatal(observationForModel(obs))
			}
			if len(tc.want) == 0 {
				if len(*requests) != 0 || len(obs.ProductIDs) != 0 || len(obs.recommendations) != 0 ||
					!strings.Contains(obs.Message, "本次召回") || !strings.Contains(obs.Message, "999.51") ||
					!strings.Contains(obs.Message, "不证明全库无货") {
					t.Fatal(len(*requests), observationForModel(obs))
				}
				return
			}
			// The outbound reranker only receives price-eligible documents.
			if len(*requests) != 1 || len((*requests)[0].Input.Documents) != len(tc.want) {
				t.Fatal(*requests, observationForModel(obs))
			}
			for i, document := range (*requests)[0].Input.Documents {
				if !strings.Contains(document, "product_id: "+tc.want[i]+"\n") {
					t.Fatal(document, tc.want[i])
				}
			}
			if !slices.Equal(obs.ProductIDs, tc.want) || !slices.Equal(productCardIDs(obs.recommendations), tc.want) {
				t.Fatal(observationForModel(obs))
			}
		})
	}
}

func TestProductSearchRechecksPricesAfterRelevance(t *testing.T) {
	minPrice, maxPrice := int64(99950), int64(100000)
	search := productSearchState{
		args:        readToolArguments{Limit: 5, MinPriceCents: &minPrice, MaxPriceCents: &maxPrice},
		diagnostics: map[string]any{},
		relevance: productRelevanceResult{
			Status: relevanceOK,
			AllowedProducts: []domain.ProductCard{
				{ProductID: "p_within", Price: "999.50"},
				{ProductID: "p_low", Price: "999.49"},
				{ProductID: "p_high", Price: "1000.01"},
			},
		},
	}
	obs := search.finishProductSearch()
	if !slices.Equal(obs.ProductIDs, []string{"p_within"}) ||
		!slices.Equal(obs.DroppedProductIDs, []string{"p_low", "p_high"}) {
		t.Fatal(observationForModel(obs))
	}
}
