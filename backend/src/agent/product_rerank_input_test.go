package agent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/LYP-leo/xzxg-shop/backend/src/configcenter"
	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

type recordedProductRerank struct {
	Input struct {
		Query     string   `json:"query"`
		Documents []string `json:"documents"`
	} `json:"input"`
}

func rerankInputFixture(t *testing.T) (*Runtime, *readToolSpy, domain.AgentRun, *[]recordedProductRerank) {
	t.Helper()
	s := newReadToolSpy()
	s.products = []domain.ProductCard{{ProductID: "p_shoe", Name: "轻便透气运动鞋", Brand: "Example", CategoryID: "shoes", Price: "399.00", SellingPoints: []string{"网面", "外观简洁"}}}
	r := NewRuntime(s, configcenter.NewMemoryCenter(nil), slog.New(slog.NewTextHandler(io.Discard, nil)), RuntimeConfig{Models: ModelConfig{APIKey: "offline", BaseURL: "http://model.invalid"}})
	requests := &[]recordedProductRerank{}
	r.llm.http.Transport = writeToolRoundTripper(func(req *http.Request) (*http.Response, error) {
		if strings.HasSuffix(req.URL.Path, "/chat/completions") {
			var body struct {
				Messages []ChatMessage `json:"messages"`
			}
			_ = json.NewDecoder(req.Body).Decode(&body)
			if len(body.Messages) == 2 && body.Messages[0].Content == productRequirementsPrompt {
				var input struct {
					Current struct {
						ID   string `json:"message_id"`
						Text string `json:"content"`
					} `json:"current"`
				}
				_ = json.Unmarshal([]byte(body.Messages[1].Content), &input)
				projection, _ := json.Marshal(map[string]any{"status": "resolved", "task_anchor_message_id": input.Current.ID, "facts": []productRequirementFact{{MessageID: input.Current.ID, Field: "other", Quote: input.Current.Text}}})
				return productProjectionResponse(string(projection)), nil
			}
		}
		if !strings.HasSuffix(req.URL.Path, "/text-rerank") {
			t.Fatalf("unexpected extra model call: %s", req.URL.Path)
		}
		var body recordedProductRerank
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		*requests = append(*requests, body)
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"output":{"results":[{"index":0,"relevance_score":0.95}]}}`))}, nil
	})
	return r, s, domain.AgentRun{AccountID: "acct", SessionID: "session", RunID: "run", MessageID: "message"}, requests
}

func rerankSearch(r *Runtime, ctx context.Context, run domain.AgentRun, raw string) toolObservation {
	return r.executeTool(ctx, run, reactAction{Tool: toolSearchProducts, Arguments: json.RawMessage(raw)}, toolExecutionContext{})
}

func rerankDetails(t *testing.T, obs toolObservation) map[string]any {
	t.Helper()
	if !obs.OK {
		t.Fatalf("search failed: %s", observationForModel(obs))
	}
	raw, _ := json.Marshal(obs.Result["rerank"])
	var result map[string]any
	if err := json.Unmarshal(raw, &result); err != nil || result == nil {
		t.Fatalf("missing rerank diagnostics: %s", raw)
	}
	return result
}

func TestProductRerankActualRequestInputs(t *testing.T) {
	for _, text := range []string{
		"帮我找一双适合夏天通勤的运动鞋，不要太厚重。",
		"帮我推荐一双运动鞋，预算500元以内，夏天通勤穿，每天步行约一万步，希望轻便透气、外观简洁，品牌不限。",
		"厚底没关系，但不要太重。",
		"优先防水；如果更轻可以接受普通鞋面，预算600以内。",
	} {
		t.Run(text, func(t *testing.T) {
			r, s, run, requests := rerankInputFixture(t)
			ctx := withProductUserSources(t.Context(), run, domain.UserMessage{MessageID: run.MessageID, Content: text}, nil)
			obs := rerankSearch(r, ctx, run, `{"query":"运动鞋","constraints":{"terms":["轻便","透气"]},"llm_filter_enabled":false}`)
			if len(*requests) != 1 {
				t.Fatalf("rerank requests=%d; observation=%s", len(*requests), observationForModel(obs))
			}
			actual := (*requests)[0].Input
			raw, _ := json.Marshal(actual)
			t.Logf("recorded HTTP input: %s", raw)
			if s.searchQuery != "运动鞋" || strings.Count(actual.Query, text) != 1 {
				t.Fatalf("recall=%q, rerank=%q", s.searchQuery, actual.Query)
			}
			if len(actual.Documents) != 1 || !strings.Contains(actual.Documents[0], "price: 399.00") || !strings.Contains(actual.Documents[0], "外观简洁") {
				t.Fatal(actual.Documents)
			}
			details := rerankDetails(t, obs)
			if details["model_call_succeeded"] != true || details["provider"] != "dashscope" || details["fallback"] != false {
				t.Fatal(details)
			}
			// Transport does not prove that subjective requirements are satisfied.
			if len(obs.ProductIDs) != 1 || details["requirements_satisfied"] != "not_verified_by_transmission" {
				t.Fatal(observationForModel(obs))
			}
		})
	}
}

func TestProductRerankCorrectionsRetriesAndHistoryBoundary(t *testing.T) {
	r, s, run, requests := rerankInputFixture(t)
	history := []domain.ConversationRecord{
		{RunID: "other", MessageID: "m-other", UserQuery: "买手机，预算2000", FinalAnswer: "鞋子必须红色"},
		{RunID: "old", MessageID: "m-old", UserQuery: "找运动鞋，预算500以内"},
	}
	text := "预算改成800以内，厚底可以，只要轻"
	ctx := withProductUserSources(t.Context(), run, domain.UserMessage{MessageID: run.MessageID, Content: text}, history)
	for _, query := range []string{"运动鞋 轻便", "运动鞋"} {
		raw, _ := json.Marshal(map[string]any{"query": query, "llm_filter_enabled": false})
		obs := rerankSearch(r, ctx, run, string(raw))
		details := rerankDetails(t, obs)
		requirements := details["requirements"].(map[string]any)
		if requirements["history_status"] != "resolved_task_requirements" || requirements["source_status"] != "trusted_current_message" || s.searchQuery != query {
			t.Fatal(details, s.searchQuery)
		}
	}
	if len(*requests) != 2 {
		t.Fatal(len(*requests))
	}
	for _, request := range *requests {
		if !strings.Contains(request.Input.Query, text) || strings.Contains(request.Input.Query, "500") || strings.Contains(request.Input.Query, "2000") || strings.Contains(request.Input.Query, "红色") {
			t.Fatal(request.Input.Query)
		}
	}
}

func TestProductRerankReactKeepsOriginalAcrossKeywordChanges(t *testing.T) {
	r, s, run, requests := rerankInputFixture(t)
	originalTransport := r.llm.http.Transport
	steps := 0
	r.llm.http.Transport = writeToolRoundTripper(func(req *http.Request) (*http.Response, error) {
		if strings.HasSuffix(req.URL.Path, "/text-rerank") {
			return originalTransport.RoundTrip(req)
		}
		steps++
		switch steps {
		case 1:
			return readModelResponse(`{"type":"tool_call","tool":"search_products","arguments":{"query":"运动鞋 轻便","constraints":{"terms":["轻便","透气"]},"llm_filter_enabled":false}}`), nil
		case 2:
			return readModelResponse(`{"type":"tool_call","tool":"search_products","arguments":{"query":"运动鞋","llm_filter_enabled":false}}`), nil
		default:
			return readModelResponse("<final>已查询运动鞋候选，具体条件还需核对商品资料。</final>"), nil
		}
	})
	text := "帮我推荐一双运动鞋，预算500元以内，夏天通勤穿，每天步行约一万步，希望轻便透气、外观简洁，品牌不限。"
	ctx := withProductUserSources(t.Context(), run, domain.UserMessage{MessageID: run.MessageID, Content: text}, nil)
	result, err := r.runReactAgent(ctx, run, readToolPlan(toolSearchProducts), text, nil, func(domain.SSEEvent) error { return nil })
	if err != nil || len(result.Observations) != 2 || len(*requests) != 2 || s.searchQuery != "运动鞋" {
		t.Fatal(err, result, len(*requests), s.searchQuery)
	}
	for _, request := range *requests {
		if strings.Count(request.Input.Query, text) != 1 {
			t.Fatal(request.Input.Query)
		}
	}
}

func TestProductRerankExistingHistoricalNegativeCorrection(t *testing.T) {
	r, _, run, requests := rerankInputFixture(t)
	history := []domain.ConversationRecord{{RunID: "old", MessageID: "old-message", UserQuery: "不要Example"}}
	ctx := withProductUserSources(t.Context(), run, domain.UserMessage{MessageID: run.MessageID, Content: "这次可以考虑Example，找运动鞋"}, history)
	obs := rerankSearch(r, ctx, run, `{"query":"运动鞋","llm_filter_enabled":false}`)
	if !obs.OK || len(*requests) != 1 || len(obs.ProductIDs) != 1 || strings.Contains((*requests)[0].Input.Query, "负向约束") {
		t.Fatal(observationForModel(obs), len(*requests))
	}
}

type rerankSourceStore struct {
	*readToolSpy
	sources domain.ProductUserSources
}

func (s *rerankSourceStore) ProductUserSources(context.Context, string, string, time.Time, int) (domain.ProductUserSources, error) {
	return s.sources, nil
}

func TestProductRerankStoredSourceAndLegacyEval(t *testing.T) {
	for _, trusted := range []bool{false, true} {
		t.Run(map[bool]string{false: "legacy_eval", true: "stored_source"}[trusted], func(t *testing.T) {
			r, s, run, requests := rerankInputFixture(t)
			if trusted {
				r.replaceStoreForTest(&rerankSourceStore{readToolSpy: s, sources: domain.ProductUserSources{Current: domain.UserMessage{AccountID: run.AccountID, SessionID: run.SessionID, MessageID: run.MessageID, Content: "预算800，夏天通勤，步行一万步"}}})
			} else {
				run = domain.AgentRun{}
			}
			result := r.EvaluateProductSearchArguments(t.Context(), run, json.RawMessage(`{"query":"运动鞋","llm_filter_enabled":false}`))
			if !result.OK || len(*requests) != 1 || result.Query != "运动鞋" {
				t.Fatal(result, len(*requests))
			}
			details := result.Rerank.(map[string]any)
			input := details["requirements"].(productRerankInput)
			if trusted {
				if input.SourceStatus != "trusted_current_message" || !strings.Contains((*requests)[0].Input.Query, "一万步") {
					t.Fatal(input)
				}
			} else if input.SourceStatus != "unavailable" || strings.Contains((*requests)[0].Input.Query, "本轮用户原文") || !strings.Contains((*requests)[0].Input.Query, "兼容输入") {
				t.Fatal(input)
			}
		})
	}
}

func TestProductRerankFailureDisabledAndNegativeGuards(t *testing.T) {
	for _, mode := range []string{"disabled", "all_disabled", "failure", "failure_no_fallback", "empty_response", "invalid_source", "tool_negative"} {
		t.Run(mode, func(t *testing.T) {
			r, s, run, requests := rerankInputFixture(t)
			message := domain.UserMessage{MessageID: run.MessageID, Content: "找运动鞋，预算500以内"}
			raw := `{"query":"运动鞋","llm_filter_enabled":false}`
			switch mode {
			case "disabled":
				raw = `{"query":"运动鞋","llm_filter_enabled":false,"rerank_model_enabled":false}`
			case "all_disabled":
				r.configs = configcenter.NewMemoryCenter([]domain.AppConfig{{ConfigKey: "retrieval.product.rerank.enabled", ConfigValue: "false"}})
			case "failure", "failure_no_fallback", "empty_response":
				if mode == "failure_no_fallback" {
					r.configs = configcenter.NewMemoryCenter([]domain.AppConfig{{ConfigKey: "retrieval.product.rerank.fallback_rule_enabled", ConfigValue: "false"}})
				}
				r.llm.http.Transport = writeToolRoundTripper(func(req *http.Request) (*http.Response, error) {
					var body recordedProductRerank
					_ = json.NewDecoder(req.Body).Decode(&body)
					*requests = append(*requests, body)
					if mode == "empty_response" {
						return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"output":{"results":[]}}`))}, nil
					}
					return nil, errors.New("synthetic provider failure")
				})
			case "invalid_source":
				message.AccountID = "other_account"
			case "tool_negative":
				message.Content = "找运动鞋，预算500以内"
				raw = `{"query":"运动鞋","negative":{"brands":["Example"]},"llm_filter_enabled":false}`
			}
			ctx := withProductUserSources(t.Context(), run, message, nil)
			obs := rerankSearch(r, ctx, run, raw)
			if mode == "tool_negative" {
				if !obs.OK || obs.Result["negative_applied"] != true || obs.Result["result_kind"] != "user_excluded_all" ||
					!slices.Equal(obs.DroppedProductIDs, []string{"p_shoe"}) || s.calls[toolSearchProducts] != 1 || len(*requests) != 0 {
					t.Fatal(observationForModel(obs), s.calls, len(*requests))
				}
				return
			}
			if mode == "invalid_source" {
				if !obs.OK || obs.Result["negative_applied"] != false || s.calls[toolSearchProducts] != 1 || len(*requests) != 1 {
					t.Fatal(observationForModel(obs), s.calls, len(*requests))
				}
				return
			}
			details := rerankDetails(t, obs)
			if details["model_call_succeeded"] != false {
				t.Fatal(details)
			}
			if mode == "all_disabled" {
				if len(*requests) != 0 || details["enabled"] != false || details["model_call_attempted"] != false {
					t.Fatal(details)
				}
			} else if mode == "disabled" {
				if len(*requests) != 0 || details["provider"] != "rule" || details["model_call_attempted"] != false {
					t.Fatal(details)
				}
			} else if len(*requests) != 1 || details["error"] == "" || mode != "failure_no_fallback" && (details["provider"] != "rule" || details["fallback"] != true) {
				t.Fatal(details, len(*requests))
			}
		})
	}
}

func TestProductRerankLongOriginalAndTraceRedaction(t *testing.T) {
	for _, repetitions := range []int{100, 3000} {
		r, s, run, requests := rerankInputFixture(t)
		text := strings.Repeat("通勤需求；", repetitions) + "厚底可以，但不要太重，预算800以内。api_key=private-test-key"
		ctx := withProductUserSources(t.Context(), run, domain.UserMessage{MessageID: run.MessageID, Content: text}, nil)
		if repetitions == 3000 {
			setReadConfig(t, r, "retrieval.product.rerank.extraction.enabled", "false")
			obs := rerankSearch(r, ctx, run, `{"query":"运动鞋","llm_filter_enabled":false}`)
			if !obs.OK || obs.Result["clarification_required"] == true || len(obs.ProductIDs) != 1 {
				t.Fatal(observationForModel(obs))
			}
			continue
		}
		details := rerankDetails(t, rerankSearch(r, ctx, run, `{"query":"运动鞋","llm_filter_enabled":false}`))
		requirements := details["requirements"].(map[string]any)
		if !strings.Contains(requirements["requirements_text"].(string), "预算800以内") {
			t.Fatal("tail missing from diagnostics")
		}
		if repetitions == 100 {
			if len(*requests) != 1 || !strings.Contains((*requests)[0].Input.Query, text) {
				t.Fatal("full original not submitted")
			}
		} else if len(*requests) != 0 || details["input_budget_status"] != "estimated_limit_exceeded" || details["fallback"] != true || details["model_call_succeeded"] != false {
			t.Fatal(details, len(*requests))
		}
		if len(s.traces) == 0 {
			t.Fatal("no trace")
		}
		for _, trace := range s.traces {
			if strings.Contains(trace.MetadataJSON, "private-test-key") {
				t.Fatal("trace did not use secret redaction")
			}
		}
	}
}

func TestProductRerankRepeatedQueryRequestBudget(t *testing.T) {
	r, s, run, requests := rerankInputFixture(t)
	setReadConfig(t, r, "retrieval.product.rerank.extraction.enabled", "false")
	text := strings.Repeat("夏天通勤", 150) + "预算500以内，尾部不要太重"
	for len(s.products) < 80 {
		s.products = append(s.products, s.products[0])
	}
	ctx := withProductUserSources(t.Context(), run, domain.UserMessage{MessageID: run.MessageID, Content: text}, nil)
	details := rerankDetails(t, rerankSearch(r, ctx, run, `{"query":"运动鞋","llm_filter_enabled":false}`))
	if len(*requests) != 0 || details["input_budget_status"] != "estimated_limit_exceeded" || !strings.Contains(details["error"].(string), "request estimate") {
		t.Fatal(details, len(*requests))
	}
}
