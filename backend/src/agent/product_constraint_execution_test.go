package agent

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

func TestPriceOnlyBudgetExceptionsAndLaterStrictCap(t *testing.T) {
	for _, tc := range []struct {
		text, status string
		max          int64
	}{
		{"预算500元以内，超过一点我也接受", "flexible", 0},
		{"预算500元以内；可以稍微超出", "flexible", 0},
		{"预算500元左右、贵一点也可以", "flexible", 0},
		{"预算500元以内，超过一点我不接受", "strict", 50000},
		{"预算500元以内，不能接受超预算", "strict", 50000},
		{"预算500以内，贵一点也可以，但最多不能超过800元", "strict", 80000},
		{"预算500以内，预算不限", "revoked", 0},
		{"券后价格500元以内", "unverified", 0},
		{"整套总预算500元以内", "unverified", 0},
		{"预算500美元以内", "unverified", 0},
		{"预算500USD以内", "unverified", 0},
		{"必须单只不超过250克", "not_provided", 0},
	} {
		t.Run(tc.text, func(t *testing.T) {
			budget := productBudgetFromText(tc.text, "m")
			if got := productPriceStatus(tc.text, budget); got != tc.status {
				t.Fatal(got, budget)
			}
			if tc.max == 0 && budget != nil || tc.max != 0 && (budget == nil || budget.MaxCents == nil || *budget.MaxCents != tc.max) {
				t.Fatal(budget)
			}
		})
	}
}

func TestPriceOnlyActualRerankInputAndExecutionBoundary(t *testing.T) {
	for _, tc := range []struct {
		name, text string
		count      int
		status     string
	}{
		{"strict", "推荐运动鞋，预算500元以内，夏天通勤，每天一万步，希望轻便透气、外观简洁", 1, "strict"},
		{"flexible", "推荐运动鞋，预算500元左右，贵一点也可以，夏天通勤", 3, "flexible"},
		{"cross_clause_exception", "推荐运动鞋，预算500元以内，超过一点我也接受，夏天通勤", 3, "flexible"},
		{"mandatory_material", "推荐运动鞋，预算500元以内，必须真皮，夏天通勤", 1, "strict"},
		{"mandatory_weight", "推荐运动鞋，预算500元以内，必须单只不超过250克，夏天通勤", 1, "strict"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, s, run, requests := rerankInputFixture(t)
			s.products = []domain.ProductCard{
				{ProductID: "within", Name: "运动鞋", Price: "500.00", SellingPoints: []string{"真皮质感", "实际材质、重量未提供"}},
				{ProductID: "over", Name: "运动鞋", Price: "500.01"},
				{ProductID: "unknown", Name: "运动鞋", Price: "unknown"},
			}
			ctx := withProductUserSources(t.Context(), run, domain.UserMessage{MessageID: run.MessageID, Content: tc.text}, nil)
			obs := rerankSearch(r, ctx, run, `{"query":"运动鞋","constraints":{"terms":["轻便","透气","网面"]},"llm_filter_enabled":false}`)
			if !obs.OK || len(*requests) != 1 || len((*requests)[0].Input.Documents) != tc.count {
				t.Fatal(observationForModel(obs), len(*requests))
			}
			actual := (*requests)[0].Input
			if !strings.Contains(actual.Query, tc.text) || s.searchQuery != "运动鞋" || strings.Contains(actual.Query, `"网面"`) {
				t.Fatal(actual.Query, s.searchQuery)
			}
			execution := obs.Result["constraint_execution"].(map[string]any)
			if execution["price_status"] != tc.status || execution["all_requirements_verified"] != false {
				t.Fatal(execution)
			}
			if tc.status == "strict" && (execution["price_filter_status"] != "applied_to_recall" || execution["price_filtered_count"] != 2 || obs.Result["relevance_dropped_count"] != 0) {
				t.Fatal("price exclusions must not be reported as relevance exclusions", execution, obs.Result["relevance_dropped_count"])
			}
			facts := execution["unverified_mandatory_requirements"].([]productRequirementFact)
			if strings.HasPrefix(tc.name, "mandatory_") && (len(facts) != 1 || !strings.Contains(actual.Query, "尚未核验") || !strings.Contains(obs.Message, "尚未核验")) {
				t.Fatal(actual.Query, execution, obs.Message)
			}
			raw, _ := json.Marshal(map[string]any{"input": actual, "execution": execution, "filtered": obs.Result["hard_constraints"]})
			t.Logf("actual request and execution: %s", raw)
			if dir := os.Getenv("SHOPAGENT_PRICE_BOUNDARY_REPORT_DIR"); dir != "" {
				if err := os.MkdirAll(dir, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, tc.name+".json"), raw, 0600); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestPriceOnlyHistoricalExceptionCannotBeCutFromQuote(t *testing.T) {
	for _, separator := range []string{"，", "；", "。", "\n"} {
		r, s, run, requests := rerankInputFixture(t)
		s.products = []domain.ProductCard{{ProductID: "over", Name: "运动鞋", Price: "599.00"}}
		historyText := "找运动鞋，预算500元以内" + separator + "超过一点我也接受。"
		ctx := withProductUserSources(t.Context(), run, domain.UserMessage{MessageID: run.MessageID, Content: "换一款，其他要求不变。"}, []domain.ConversationRecord{{MessageID: "old", UserQuery: historyText}})
		original := r.llm.http.Transport
		r.llm.http.Transport = writeToolRoundTripper(func(req *http.Request) (*http.Response, error) {
			if strings.HasSuffix(req.URL.Path, "/text-rerank") {
				return original.RoundTrip(req)
			}
			return productProjectionResponse(`{"status":"resolved","task_anchor_message_id":"old","facts":[{"source_message_id":"old","field":"budget","quote":"预算500元以内"}]}`), nil
		})
		obs := rerankSearch(r, ctx, run, `{"query":"运动鞋","llm_filter_enabled":false}`)
		if !obs.OK || len(*requests) != 1 || len((*requests)[0].Input.Documents) != 1 || obs.Result["hard_constraints"] != nil || !strings.Contains((*requests)[0].Input.Query, "超过一点我也接受") {
			t.Fatal(observationForModel(obs), len(*requests))
		}
	}
}

func TestPriceOnlyHistoricalMandatoryValueRetainsModality(t *testing.T) {
	sources := domain.ProductUserSources{Current: domain.UserMessage{MessageID: "current", Content: "换一款"}, History: []domain.ConversationRecord{{MessageID: "old", UserQuery: "找运动鞋，必须真皮。"}}}
	resolved := productRequirementResolution{Status: "resolved", Facts: []productRequirementFact{{MessageID: "old", Field: "material", Quote: "真皮"}}}
	facts := unverifiedProductRequirements(sources, resolved)
	if len(facts) != 1 || facts[0].Quote != "必须真皮" {
		t.Fatal(facts)
	}
}

func TestPriceOnlyCancellationAndUnresolvedBudget(t *testing.T) {
	for _, mode := range []string{"revoked", "unresolved", "unresolved_other_task", "unsupported"} {
		r, _, run, requests := rerankInputFixture(t)
		text := "预算不限，其他要求不变。"
		if mode == "unresolved" {
			text = "换一款，其他要求不变。"
		}
		if mode == "unresolved_other_task" {
			text = "鞋继续找，另外手机预算2000元以内。"
		}
		if mode == "unsupported" {
			text = "推荐运动鞋，券后价格500元以内"
		}
		ctx := withProductUserSources(t.Context(), run, domain.UserMessage{MessageID: run.MessageID, Content: text}, []domain.ConversationRecord{{MessageID: "old", UserQuery: "找运动鞋，预算500以内"}})
		original := r.llm.http.Transport
		r.llm.http.Transport = writeToolRoundTripper(func(req *http.Request) (*http.Response, error) {
			if strings.HasSuffix(req.URL.Path, "/text-rerank") {
				return original.RoundTrip(req)
			}
			if strings.HasPrefix(mode, "unresolved") {
				return nil, io.ErrUnexpectedEOF
			}
			quote := "预算不限"
			if mode == "unsupported" {
				quote = "券后价格500元以内"
			}
			b, _ := json.Marshal(map[string]any{"status": "resolved", "task_anchor_message_id": run.MessageID, "facts": []productRequirementFact{{MessageID: run.MessageID, Field: "budget", Quote: quote}}})
			return productProjectionResponse(string(b)), nil
		})
		obs := rerankSearch(r, ctx, run, `{"query":"运动鞋","llm_filter_enabled":false}`)
		if mode == "revoked" {
			if !obs.OK || len(*requests) != 1 || strings.Contains((*requests)[0].Input.Query, "500") || obs.Result["hard_constraints"] != nil {
				t.Fatal(observationForModel(obs))
			}
		} else if !obs.OK || len(*requests) != 1 || obs.Result["clarification_required"] == true || obs.Result["hard_constraints"] != nil {
			t.Fatal(observationForModel(obs))
		}
	}
}

func TestPriceOnlyMandatoryEvidenceReachesAnswerModel(t *testing.T) {
	r, _, run, _ := rerankInputFixture(t)
	steps := 0
	original := r.llm.http.Transport
	r.llm.http.Transport = writeToolRoundTripper(func(req *http.Request) (*http.Response, error) {
		if strings.HasSuffix(req.URL.Path, "/text-rerank") {
			return original.RoundTrip(req)
		}
		steps++
		if steps == 1 {
			return readModelResponse(`{"type":"tool_call","tool":"search_products","arguments":{"query":"运动鞋","llm_filter_enabled":false}}`), nil
		}
		if evidence := readModelObservation(t, req); !strings.Contains(evidence, "尚未核验") || !strings.Contains(evidence, "250克") {
			t.Fatal(evidence)
		}
		return readModelResponse("<final>这款在预算内，真皮材质和单只重量仍需确认。</final>"), nil
	})
	ctx := withProductUserSources(t.Context(), run, domain.UserMessage{MessageID: run.MessageID, Content: "推荐运动鞋，预算500以内，必须真皮，必须单只不超过250克"}, nil)
	var text, content strings.Builder
	result, err := r.runReactAgent(ctx, run, readToolPlan(toolSearchProducts), "推荐运动鞋，必须真皮", nil, func(e domain.SSEEvent) error {
		if e.Type == "text_delta" {
			text.WriteString(e.Delta)
		}
		if e.Type == "content_delta" && e.Part != nil && e.Part.Type == "text" {
			content.WriteString(e.Part.Content)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{result.LastText, text.String(), content.String()} {
		if body != "这款在预算内，真皮材质和单只重量仍需确认。" {
			t.Fatal(body)
		}
	}
}

func TestPriceOnlyNoMatchAnswerCannotRelaxBudget(t *testing.T) {
	r, s, run, requests := rerankInputFixture(t)
	s.products = []domain.ProductCard{{ProductID: "over", Name: "运动鞋", Price: "999.00"}}
	steps := 0
	r.llm.http.Transport = writeToolRoundTripper(func(req *http.Request) (*http.Response, error) {
		if strings.HasSuffix(req.URL.Path, "/text-rerank") {
			t.Fatal("over-budget product reached rerank")
		}
		steps++
		if steps == 1 {
			return readModelResponse(`{"type":"tool_call","tool":"search_products","arguments":{"query":"运动鞋","llm_filter_enabled":false}}`), nil
		}
		return readModelResponse("<final>这次没有查到500元以内的运动鞋。<item>over</item></final>"), nil
	})
	ctx := withProductUserSources(t.Context(), run, domain.UserMessage{MessageID: run.MessageID, Content: "找运动鞋，预算500元以内"}, nil)
	var visible strings.Builder
	result, err := r.runReactAgent(ctx, run, readToolPlan(toolSearchProducts), "找运动鞋，预算500元以内", nil, func(e domain.SSEEvent) error {
		if e.Type == "text_delta" {
			visible.WriteString(e.Delta)
		}
		return nil
	})
	if err != nil || len(*requests) != 0 || len(result.ProductIDs) != 0 {
		t.Fatal(err, result)
	}
	for _, text := range []string{result.LastText, visible.String()} {
		if text != "这次没有查到500元以内的运动鞋。" {
			t.Fatal(text)
		}
	}
}

func TestPriceOnlyFallbackRetainsPriceAndBrandExclusion(t *testing.T) {
	for _, mode := range []string{"model", "disabled", "failure"} {
		r, s, run, requests := rerankInputFixture(t)
		s.products = []domain.ProductCard{{ProductID: "keep", Name: "运动鞋", Brand: "Other", Price: "500.00"}, {ProductID: "brand", Name: "运动鞋", Brand: "Example", Price: "399.00"}, {ProductID: "high", Name: "运动鞋", Brand: "Other", Price: "500.01"}, {ProductID: "unknown", Name: "运动鞋", Price: ""}}
		raw := `{"query":"运动鞋","negative":{"brands":["Example"]},"llm_filter_enabled":false}`
		if mode == "disabled" {
			raw = `{"query":"运动鞋","negative":{"brands":["Example"]},"llm_filter_enabled":false,"rerank_model_enabled":false}`
		}
		if mode == "failure" {
			r.llm.http.Transport = writeToolRoundTripper(func(req *http.Request) (*http.Response, error) {
				var b recordedProductRerank
				_ = json.NewDecoder(req.Body).Decode(&b)
				*requests = append(*requests, b)
				return nil, io.ErrUnexpectedEOF
			})
		}
		ctx := withProductUserSources(context.Background(), run, domain.UserMessage{MessageID: run.MessageID, Content: "找运动鞋，预算500元以内，不要Example"}, nil)
		obs := rerankSearch(r, ctx, run, raw)
		if !obs.OK || len(obs.ProductIDs) != 1 || obs.ProductIDs[0] != "keep" {
			t.Fatal(observationForModel(obs))
		}
		if mode != "disabled" && (len(*requests) != 1 || len((*requests)[0].Input.Documents) != 1 || !strings.Contains((*requests)[0].Input.Documents[0], "product_id: keep")) {
			t.Fatal(requests)
		}
		if mode == "disabled" && len(*requests) != 0 {
			t.Fatal(requests)
		}
	}
}

func TestPriceOnlyMandatoryDisclosuresDoNotCreateAttributeFilters(t *testing.T) {
	for _, text := range []string{"必须真皮", "必须单只不超过250克", "必须白色", "必须透气"} {
		sources := domain.ProductUserSources{Current: domain.UserMessage{MessageID: "m", Content: text}}
		if len(unverifiedProductRequirements(sources, productRequirementResolution{})) != 1 {
			t.Fatal(text)
		}
	}
	for _, text := range []string{"必须500元以内", "预算必须500以内", "厚底可以，只要轻", "不一定要真皮", "取消必须真皮的要求", "必须真皮吗？"} {
		if len(unverifiedProductRequirements(domain.ProductUserSources{Current: domain.UserMessage{Content: text}}, productRequirementResolution{})) != 0 {
			t.Fatal(text)
		}
	}
}
