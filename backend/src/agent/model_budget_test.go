package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/LYP-leo/xzxg-shop/backend/internal/generationmock"
	"github.com/LYP-leo/xzxg-shop/backend/src/configcenter"
	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
	"github.com/LYP-leo/xzxg-shop/backend/src/modelbudget"
)

// Everything in this file is SYNTHETIC and served only from httptest loopback.
func syntheticPolicy(endpoint, mode string) modelbudget.Policy {
	return modelbudget.Policy{Mode: mode, Default: modelbudget.Role{OutputReserve: 512, SafetyMargin: 64}, Roles: map[string]modelbudget.Role{"short": {OutputReserve: 64, SafetyMargin: 32}}, Capabilities: []modelbudget.Capability{{Endpoint: endpoint + "/chat/completions", Model: "local-model", Window: modelbudget.Limit{Tokens: 1000000, Source: "synthetic:test/window"}, Input: modelbudget.Limit{Tokens: 900000, Source: "synthetic:test/input"}, Output: modelbudget.Limit{Tokens: 4096, Source: "synthetic:test/output"}, OutputParameter: "max_tokens", ParameterSource: "synthetic:test/output_parameter", VerifiedAt: "2026-11-03", StreamUsageSource: "synthetic:test/SSE_usage"}}}
}
func policyJSON(p modelbudget.Policy) string { b, _ := json.Marshal(p); return string(b) }
func collectingContext(policy, role string, reports *[]modelbudget.Report) context.Context {
	return context.WithValue(context.Background(), budgetCallKey{}, budgetCall{role: role, rawPolicy: policy, modelSource: "synthetic:model", policySource: "synthetic:policy", observe: func(r modelbudget.Report) { *reports = append(*reports, r) }})
}
func TestModelBudgetFinalPayloadCompleteStreamUsage(t *testing.T) {
	var bodies [][]byte
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		bodies = append(bodies, b)
		var req map[string]json.RawMessage
		json.Unmarshal(b, &req)
		if string(req["stream"]) == "true" {
			fmt.Fprint(w, "data: {\"model\":\"local-resolved\",\"choices\":[{\"delta\":{\"content\":\"正文\"}}]}\n\ndata: {\"choices\":[{\"finish_reason\":\"stop\"}]}\n\ndata: {\"choices\":[],\"usage\":{\"prompt_tokens\":100,\"completion_tokens\":2,\"total_tokens\":102}}\n\ndata: [DONE]\n\n")
		} else {
			fmt.Fprint(w, `{"model":"local-resolved","choices":[{"message":{"content":"answer"}}],"usage":{"prompt_tokens":100,"completion_tokens":2,"total_tokens":102}}`)
		}
	}))
	defer s.Close()
	c := NewLLMClient(ModelConfig{BaseURL: s.URL, APIKey: "local-only"})
	for _, mode := range []string{"observe", "enforce"} {
		p := syntheticPolicy(s.URL, mode)
		p.RequestStreamUsage = true
		reports := []modelbudget.Report{}
		ctx := collectingContext(policyJSON(p), "short", &reports)
		messages := []ChatMessage{{Role: "system", Content: strings.Repeat("规则，不能重复写入。", 200)}, {Role: "user", Content: "英文 English SKU-A_001，预算300"}}
		if _, e := c.Complete(ctx, "local-model", messages, .1); e != nil {
			t.Fatal(e)
		}
		content := ""
		if e := c.Stream(ctx, "local-model", messages, .3, func(d string) error { content += d; return nil }); e != nil {
			t.Fatal(e)
		}
		if content != "正文" || len(reports) != 2 {
			t.Fatal(content, reports)
		}
		for i, r := range reports {
			payload := bodies[len(bodies)-2+i]
			expected, _ := (modelbudget.ByteCounter{Messages: len(messages)}).Count(payload)
			if r.Count.Tokens != expected.Tokens || r.RequestBytes != len(payload) || r.RequestHash != modelbudget.Hash(string(payload)) || r.PromptHash != promptHash(messages) || r.PromptChars != promptChars(messages) || r.OutputReserve != 64 || !r.Sent || r.CallID == "" {
				t.Fatalf("payload mismatch %+v", r)
			}
			if r.UsageStatus != "available" || *r.Usage.PromptTokens != 100 || *r.EstimateError != r.Count.Tokens-100 || r.ResponseModel == nil || *r.ResponseModel != "local-resolved" {
				t.Fatal(r)
			}
			var body map[string]any
			json.Unmarshal(payload, &body)
			if mode == "enforce" && body["max_tokens"] != float64(64) {
				t.Fatal(body)
			}
			if mode == "observe" && body["max_tokens"] != nil {
				t.Fatal("observe changed output params")
			}
			if i == 1 && body["stream_options"] == nil {
				t.Fatal("explicit stream usage option missing")
			}
		}
	}
}
func TestModelBudgetObserveOverageAndEnforceUnknown(t *testing.T) {
	calls := 0
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		fmt.Fprint(w, `{"choices":[{"message":{"content":"ok"}}]}`)
	}))
	defer s.Close()
	c := NewLLMClient(ModelConfig{BaseURL: s.URL, APIKey: "local"})
	p := syntheticPolicy(s.URL, "observe")
	p.Capabilities[0].Window.Tokens = 600
	reports := []modelbudget.Report{}
	messages := []ChatMessage{{Role: "system", Content: strings.Repeat("长系统提示词", 100)}, {Role: "user", Content: "不能删当前任务"}}
	if _, e := c.Complete(collectingContext(policyJSON(p), "test", &reports), "local-model", messages, 0); e != nil {
		t.Fatal(e)
	}
	if calls != 1 || reports[0].Status != "over_budget" || reports[0].Usage != nil || reports[0].UsageStatus != "unavailable" {
		t.Fatal(reports)
	}
	for _, stream := range []bool{false, true} {
		for _, unknown := range []bool{false, true} {
			p.Mode = "enforce"
			if unknown {
				p.Capabilities = nil
			}
			ctx := collectingContext(policyJSON(p), "test", &reports)
			var err error
			if stream {
				err = c.Stream(ctx, "local-model", messages, 0, func(string) error { t.Fatal("blocked call produced delta"); return nil })
			} else {
				_, err = c.Complete(ctx, "local-model", messages, 0)
			}
			if err == nil || calls != 1 || reports[len(reports)-1].Sent {
				t.Fatal(err, calls, reports)
			}
			if unknown && reports[len(reports)-1].Status != "unvalidated" {
				t.Fatal(reports)
			}
		}
	}
}
func TestModelBudgetMissingStreamUsageAndRoleModelSwitch(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hello\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer s.Close()
	c := NewLLMClient(ModelConfig{BaseURL: s.URL, APIKey: "local"})
	p := syntheticPolicy(s.URL, "observe")
	q := p.Capabilities[0]
	q.Model = "other-model"
	q.Window.Tokens = 2000
	p.Capabilities = append(p.Capabilities, q)
	reports := []modelbudget.Report{}
	for _, v := range []struct{ role, model string }{{"short", "local-model"}, {"long", "other-model"}, {"unknown", "unknown-model"}} {
		if e := c.Stream(collectingContext(policyJSON(p), v.role, &reports), v.model, []ChatMessage{{Role: "user", Content: "query"}}, 0, func(string) error { return nil }); e != nil {
			t.Fatal(e)
		}
	}
	for _, r := range reports {
		if r.Usage != nil || r.UsageStatus != "unavailable" || r.EstimateError != nil {
			t.Fatal(r)
		}
	}
	if reports[0].OutputReserve != 64 || reports[1].OutputReserve != 512 || reports[1].Model != "other-model" || reports[2].Status != "unvalidated" {
		t.Fatal(reports)
	}
}
func TestModelBudgetReactObservationGrowthAndWriteReplay(t *testing.T) {
	spy := newWriteToolSpy()
	calls := 0
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		var request struct {
			Messages []ChatMessage `json:"messages"`
		}
		json.NewDecoder(r.Body).Decode(&request)
		if calls > 1 && !strings.Contains(request.Messages[len(request.Messages)-1].Content, "Observation:") {
			t.Error("no tool observation in next invocation")
		}
		output := `{"type":"tool_call","tool":"add_cart_item","arguments":{"product_id":"p_test","quantity":2}}`
		if calls == 3 {
			output = "<final>已加购。</final>"
		}
		b, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]string{"content": output}}}})
		fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", b)
	}))
	defer s.Close()
	r := testWriteRuntime(spy)
	r.llm.UpdateConfig(ModelConfig{BaseURL: s.URL, APIKey: "local-only", SmallModel: "local-model", LargeModel: "local-model", BudgetPolicy: policyJSON(syntheticPolicy(s.URL, "observe"))})
	result, err := r.runReactAgent(context.Background(), domain.AgentRun{RunID: "synthetic-run", AccountID: "test-account"}, runPlan{Route: "non_guide", Intent: "cart_service", AnswerModel: "local-model"}, "将 p_test 两件加入购物车", nil, func(domain.SSEEvent) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	if calls != 3 || spy.calls[toolAddCartItem] != 1 || result.LastText == "" {
		t.Fatalf("calls=%d store=%v result=%+v", calls, spy.calls, result)
	}
	var previous int
	budgets := 0
	for _, trace := range spy.traces {
		if trace.EventType != "llm_budget" {
			continue
		}
		budgets++
		var d struct {
			Budget modelbudget.Report `json:"budget"`
		}
		json.Unmarshal([]byte(trace.MetadataJSON), &d)
		if d.Budget.Count.Tokens <= previous || d.Budget.Role != modelRoleReactNonGuide {
			t.Fatalf("growth/role missing: %+v", d.Budget)
		}
		previous = d.Budget.Count.Tokens
	}
	if budgets != 3 {
		t.Fatalf("budgets=%d", budgets)
	}
}
func TestModelBudgetTraceRedactionAndNoRunLogger(t *testing.T) {
	spy := newWriteToolSpy()
	r := testWriteRuntime(spy)
	ctx := r.budgetContext(context.Background(), domain.AgentRun{RunID: "test"}, "short", "local")
	config := r.llm.Config()
	body := map[string]any{"model": "local", "messages": []ChatMessage{{Role: "user", Content: "api_key=secret-private password=hidden"}}}
	_, _, done, err := prepareModelRequest(ctx, config, "local", body["messages"].([]ChatMessage), body)
	if err != nil {
		t.Fatal(err)
	}
	done()
	b := spy.traces[len(spy.traces)-1].MetadataJSON
	if strings.Contains(b, "secret-private") || strings.Contains(b, "hidden") || !strings.Contains(b, "prompt_chars") {
		t.Fatal(b)
	}
	var logs strings.Builder
	r.logger = slog.New(slog.NewJSONHandler(&logs, nil))
	ctx = r.budgetContext(context.Background(), domain.AgentRun{}, "guide_suggestions", "local")
	call := ctx.Value(budgetCallKey{}).(budgetCall)
	call.observe(modelbudget.Report{Model: "local", Role: "guide_suggestions"})
	if !strings.Contains(logs.String(), "guide_suggestions") || len(spy.traces) != 1 {
		t.Fatal(logs.String(), len(spy.traces))
	}
}
func TestModelBudgetConcurrentPoliciesRemainIsolated(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"choices":[{"message":{"content":"ok"}}]}`)
	}))
	defer s.Close()
	c := NewLLMClient(ModelConfig{BaseURL: s.URL, APIKey: "local"})
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			p := syntheticPolicy(s.URL, "enforce")
			p.Default.OutputReserve = 100 + i
			rs := []modelbudget.Report{}
			_, e := c.Complete(collectingContext(policyJSON(p), "concurrent", &rs), "local-model", nil, 0)
			if e != nil || len(rs) != 1 || rs[0].OutputReserve != 100+i {
				t.Error(e, rs)
			}
		}(i)
	}
	wg.Wait()
}
func TestModelBudgetRuntimeEntryPointsUseRoles(t *testing.T) {
	// Ensure runtime configuration overrides are passed to the actual sending boundary.
	spy := newWriteToolSpy()
	r := testWriteRuntime(spy)
	_, err := r.configs.Upsert(context.Background(), domain.AppConfigInput{ConfigKey: "ai.model.memory_retrieval", ConfigValue: "changed-model"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.configs.Upsert(context.Background(), domain.AppConfigInput{ConfigKey: "ai.budget.policy", ConfigValue: `{"mode":"enforce"}`})
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.completeForRole(context.Background(), domain.AgentRun{RunID: "synthetic"}, modelRoleMemoryRetrieval, "changed-model", nil, 0)
	if err == nil {
		t.Fatal("unknown capability sent")
	}
	var got struct {
		Budget modelbudget.Report `json:"budget"`
	}
	json.Unmarshal([]byte(spy.traces[0].MetadataJSON), &got)
	if got.Budget.ModelConfigSource != "ai.model.memory_retrieval" || got.Budget.PolicySource != "ai.budget.policy" || got.Budget.Status != "unvalidated" {
		t.Fatal(got)
	}
}

// SYNTHETIC provider-template adapter: makes the next observation cross the
// synthetic cap, so the test can verify execution state survives budget refusal.
type observationBoundaryCounter struct{}

func (observationBoundaryCounter) Count(payload []byte) (modelbudget.Count, error) {
	var req struct {
		Messages []ChatMessage `json:"messages"`
	}
	json.Unmarshal(payload, &req)
	tokens := 100
	if len(req.Messages) > 2 {
		tokens = 1000
	}
	return modelbudget.Count{Tokens: tokens, Method: "synthetic_observation_boundary", Version: "1", Source: "model_budget_test.go (NOT provider tokenizer)"}, nil
}
func TestModelBudgetBlocksAfterWriteWithoutReexecution(t *testing.T) {
	spy := newWriteToolSpy()
	calls := 0
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		b, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]string{"content": `{"type":"tool_call","tool":"add_cart_item","arguments":{"product_id":"p_test","quantity":2}}`}}}})
		fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", b)
	}))
	defer s.Close()
	p := syntheticPolicy(s.URL, "enforce")
	p.Default = modelbudget.Role{OutputReserve: 64, SafetyMargin: 32}
	p.Capabilities[0].Window.Tokens = 500
	r := testWriteRuntime(spy)
	r.llm.UpdateConfig(ModelConfig{BaseURL: s.URL, APIKey: "local-only", BudgetPolicy: policyJSON(p), TokenCounter: func(endpoint, model string, thinking bool) modelbudget.Counter {
		if endpoint != s.URL+"/chat/completions" || model != "local-model" {
			t.Error("wrong adapter selection")
		}
		return observationBoundaryCounter{}
	}})
	result, err := r.runReactAgent(context.Background(), domain.AgentRun{RunID: "synthetic-budget-after-write", AccountID: "test"}, runPlan{Route: "non_guide", Intent: "cart_service", AnswerModel: "local-model"}, "将 p_test 两件加入购物车", nil, func(domain.SSEEvent) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 || spy.calls[toolAddCartItem] != 1 || len(result.Observations) != 1 || !result.Observations[0].OK {
		t.Fatalf("requests=%d writes=%v result=%+v", calls, spy.calls, result)
	}
	var last modelbudget.Report
	for _, trace := range spy.traces {
		if trace.EventType == "llm_budget" {
			var d struct {
				Budget modelbudget.Report `json:"budget"`
			}
			json.Unmarshal([]byte(trace.MetadataJSON), &d)
			last = d.Budget
		}
	}
	if last.Sent || last.Status != "over_budget" || last.Count.Method != "synthetic_observation_boundary" {
		t.Fatal(last)
	}
}

type generationBudgetStore struct {
	*writeToolSpy
	mu sync.Mutex
}

func (s *generationBudgetStore) GetAccount(context.Context, string) (domain.Account, bool) {
	return domain.Account{}, false
}
func (s *generationBudgetStore) RecordAgentTrace(_ context.Context, trace domain.AgentTraceInput) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.traces = append(s.traces, trace)
	return nil
}
func TestModelBudgetRuntimeStreamCompletionStates(t *testing.T) {
	for _, tc := range []struct {
		scenario, status string
		complete         bool
	}{
		{"normal", "success", true}, {"finish_only", "success", true}, {"premature_eof", "partial", false}, {"unclosed_final", "partial", false}, {"empty", "fallback", false},
	} {
		t.Run(tc.scenario, func(t *testing.T) {
			mock := httptest.NewServer(generationmock.Handler(tc.scenario))
			defer mock.Close()
			spy := &generationBudgetStore{writeToolSpy: newWriteToolSpy()}
			policy := syntheticPolicy(mock.URL, "observe")
			policy.Capabilities[0].Window.Tokens = 600 // force every request over budget, but observe must preserve streaming
			configs := []domain.AppConfig{{ConfigKey: "memory.enabled", ConfigValue: "false"}, {ConfigKey: "agent.followups_enabled", ConfigValue: "false"}}
			rt := NewRuntime(spy, configcenter.NewMemoryCenter(configs), slog.New(slog.NewTextHandler(io.Discard, nil)), RuntimeConfig{Models: ModelConfig{APIKey: "synthetic-only", BaseURL: mock.URL, SmallModel: "local-model", LargeModel: "local-model", BudgetPolicy: policyJSON(policy)}})
			events := []domain.SSEEvent{}
			err := rt.Stream(context.Background(), domain.AgentRun{RunID: "synthetic-stream", AccountID: "test", SessionID: "test"}, domain.UserMessage{Content: "查询资料参数"}, func(e domain.SSEEvent) error { events = append(events, e); return nil })
			_ = err // partial streams intentionally return an error alongside terminal metadata
			if len(events) == 0 || events[len(events)-1].Type != "message_end" {
				t.Fatal(events)
			}
			end := events[len(events)-1]
			if end.Generation == nil || end.Generation.GenerationStatus != tc.status || end.Generation.ProtocolComplete != tc.complete {
				t.Fatalf("scenario=%s end=%+v generation=%+v error=%v", tc.scenario, end, end.Generation, err)
			}
			if (end.RunStatus == domain.RunStatusFailed) != (tc.status == "partial") {
				t.Fatal(end.RunStatus)
			}
			spy.mu.Lock()
			defer spy.mu.Unlock()
			budgets := 0
			for _, trace := range spy.traces {
				if trace.EventType == "llm_budget" {
					budgets++
					var d struct {
						Budget modelbudget.Report `json:"budget"`
					}
					json.Unmarshal([]byte(trace.MetadataJSON), &d)
					if d.Budget.Status != "over_budget" || !d.Budget.Sent {
						t.Fatal(d)
					}
				}
			}
			if budgets == 0 {
				t.Fatal("missing budget observations")
			}
		})
	}
}
func TestModelBudgetFallbackProvenanceWhenAliasesEqual(t *testing.T) {
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"choices":[{"message":{"content":"ok"}}]}`)
	}))
	defer mock.Close()
	spy := newWriteToolSpy()
	center := configcenter.NewMemoryCenter([]domain.AppConfig{{ConfigKey: "ai.active_provider", ConfigValue: "qwen"}, {ConfigKey: "ai.small_model", ConfigValue: "legacy"}, {ConfigKey: "ai.large_model", ConfigValue: "legacy"}, {ConfigKey: "ai.qwen.small_model", ConfigValue: "same-alias"}, {ConfigKey: "ai.qwen.large_model", ConfigValue: "same-alias"}, {ConfigKey: "ai.qwen.base_url", ConfigValue: mock.URL}})
	rt := NewRuntime(spy, center, slog.New(slog.NewTextHandler(io.Discard, nil)), RuntimeConfig{Models: ModelConfig{APIKey: "local-only"}})
	rt.refreshDynamicConfig(context.Background())
	for _, tc := range []struct{ role, source string }{{modelRoleMemoryRetrieval, "ai.qwen.small_model"}, {modelRoleReactGuide, "ai.qwen.large_model"}} {
		_, err := rt.completeForRole(context.Background(), domain.AgentRun{RunID: "synthetic"}, tc.role, "same-alias", nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		var got struct {
			Budget modelbudget.Report `json:"budget"`
		}
		json.Unmarshal([]byte(spy.traces[len(spy.traces)-1].MetadataJSON), &got)
		if got.Budget.ModelConfigSource != tc.source || got.Budget.EndpointConfigSource != "ai.qwen.base_url" {
			t.Fatal(got)
		}
	}
}
func TestModelBudgetInvalidTelemetryDoesNotChangeProtocol(t *testing.T) {
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Stream bool `json:"stream"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		if req.Stream {
			fmt.Fprint(w, "data: {\"model\":123,\"usage\":\"invalid\",\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\n")
		} else {
			fmt.Fprint(w, `{"model":123,"usage":"invalid","choices":[{"message":{"content":"ok"}}]}`)
		}
	}))
	defer mock.Close()
	client := NewLLMClient(ModelConfig{BaseURL: mock.URL, APIKey: "synthetic-only"})
	reports := []modelbudget.Report{}
	ctx := collectingContext("", "test", &reports)
	if text, e := client.Complete(ctx, "model", nil, 0); e != nil || text != "ok" {
		t.Fatal(text, e)
	}
	text := ""
	if e := client.Stream(ctx, "model", nil, 0, func(d string) error { text += d; return nil }); e != nil || text != "ok" {
		t.Fatal(text, e)
	}
	for _, r := range reports {
		if r.UsageStatus != "unavailable" || r.Usage != nil || r.ResponseModel != nil {
			t.Fatal(r)
		}
	}
}
