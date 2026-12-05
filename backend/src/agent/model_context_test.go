package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LYP-leo/xzxg-shop/backend/internal/contexttest"
	"github.com/LYP-leo/xzxg-shop/backend/src/configcenter"
	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
	"github.com/LYP-leo/xzxg-shop/backend/src/modelbudget"
)

const syntheticInputError = `{"error":{"code":"InvalidParameter","type":"invalid_request_error","message":"Range of input length should be [1, 32768]"}}`

func contextTestPolicy(endpoint string) modelbudget.Policy {
	p := syntheticPolicy(endpoint, "observe")
	p.Capabilities[0].ErrorAdapter = "dashscope-v1"
	p.Capabilities[0].ErrorSource = dashscopeErrorSource
	return p
}
func withContextPolicy(ctx context.Context, raw string) context.Context {
	call := ctx.Value(budgetCallKey{}).(budgetCall)
	call.rawContextPolicy = raw
	call.contextSource = "synthetic:context_policy"
	return context.WithValue(ctx, budgetCallKey{}, call)
}
func contextSettings(reduce, recover bool, retries, steps int) string {
	p := modelbudget.ParseContext("")
	p.ReduceEnabled = reduce
	p.RecoverEnabled = recover
	p.MaxRetries = retries
	p.MaxReductionSteps = steps
	b, _ := json.Marshal(p)
	return string(b)
}
func emitContextSuccess(w http.ResponseWriter, stream bool) {
	if stream {
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"<final>恢复成功。</final>\"},\"finish_reason\":\"stop\"}]}\n\ndata: {\"choices\":[],\"usage\":{\"prompt_tokens\":12,\"completion_tokens\":3}}\n\ndata: [DONE]\n\n")
	} else {
		fmt.Fprint(w, `{"choices":[{"message":{"content":"恢复成功"}}],"usage":{"prompt_tokens":12,"completion_tokens":3}}`)
	}
}
func TestContextRecoveryFaultMatrix(t *testing.T) {
	cases := []struct {
		name, body                          string
		status, failures, retries, requests int
		inBand, partial                     bool
	}{
		{name: "first_input_error_then_success", body: syntheticInputError, status: 400, failures: 1, retries: 1, requests: 2},
		{name: "two_input_errors_then_success", body: syntheticInputError, status: 400, failures: 2, retries: 2, requests: 3},
		{name: "continuous_input_errors", body: syntheticInputError, status: 400, failures: 9, retries: 2, requests: 3},
		{name: "ordinary_400", body: `{"error":{"code":"InvalidParameter","message":"invalid format api_key=PRIVATE"}}`, status: 400, failures: 9, retries: 2, requests: 1},
		{name: "rate_429_even_with_input_message", body: syntheticInputError, status: 429, failures: 9, retries: 2, requests: 1},
		{name: "auth_401", body: syntheticInputError, status: 401, failures: 9, retries: 2, requests: 1},
		{name: "upstream_503", body: syntheticInputError, status: 503, failures: 9, retries: 2, requests: 1},
		{name: "output_parameter_limit", body: `{"error":{"code":"InvalidParameter","message":"Range of max_tokens should be [1, 1024]"}}`, status: 400, failures: 9, retries: 2, requests: 1},
		{name: "unconfirmed_context_code", body: `{"error":{"code":"context_length_exceeded","message":"private body"}}`, status: 400, failures: 9, retries: 2, requests: 1},
		{name: "sse_error_before_content", body: syntheticInputError, status: 200, failures: 1, retries: 1, requests: 2, inBand: true},
		{name: "sse_error_after_partial_protocol", body: syntheticInputError, status: 200, failures: 1, retries: 2, requests: 1, inBand: true, partial: true},
	}
	for _, stream := range []bool{false, true} {
		for _, tc := range cases {
			if !stream && (tc.inBand || tc.partial) {
				continue
			}
			t.Run(fmt.Sprintf("%s/stream=%v", tc.name, stream), func(t *testing.T) {
				var count atomic.Int32
				var mu sync.Mutex
				var payloads [][]byte
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					n := int(count.Add(1))
					b, _ := io.ReadAll(r.Body)
					mu.Lock()
					payloads = append(payloads, b)
					mu.Unlock()
					if n <= tc.failures {
						if tc.inBand {
							w.Header().Set("Content-Type", "text/event-stream")
							if tc.partial {
								fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"{partial-protocol\"}}]}\n\n")
							}
							fmt.Fprintf(w, "data: %s\n\n", tc.body)
						} else {
							w.WriteHeader(tc.status)
							fmt.Fprint(w, tc.body)
						}
						return
					}
					emitContextSuccess(w, stream)
				}))
				defer server.Close()
				reports := []modelbudget.Report{}
				ctx := withContextPolicy(collectingContext(policyJSON(contextTestPolicy(server.URL)), "test", &reports), contextSettings(false, true, tc.retries, 1))
				client := NewLLMClient(ModelConfig{BaseURL: server.URL, APIKey: "synthetic-only"})
				output := ""
				var err error
				if stream {
					err = client.Stream(ctx, "local-model", contextFixtureMessages(), 0, func(d string) error { output += d; return nil })
				} else {
					output, err = client.Complete(ctx, "local-model", contextFixtureMessages(), 0)
				}
				success := tc.failures < tc.requests
				if count.Load() != int32(tc.requests) || (err == nil) != success || len(reports) != tc.requests {
					t.Fatalf("count=%d expected=%d err=%v reports=%d", count.Load(), tc.requests, err, len(reports))
				}
				for i, r := range reports {
					if r.Attempt != i+1 || r.RetryCount != i || r.LogicalCallID == "" || r.LogicalCallID != reports[0].LogicalCallID || r.Context == nil {
						t.Fatal(r)
					}
					if i > 0 && (r.RequestBytes >= reports[i-1].RequestBytes || r.Count.Tokens >= reports[i-1].Count.Tokens || r.RequestHash == reports[i-1].RequestHash) {
						t.Fatal("not actually reduced", reports)
					}
					if i < tc.failures && r.Usage != nil {
						t.Fatal("missing usage invented", r)
					}
				}
				if tc.partial && (output != "{partial-protocol" || !reports[0].Context.ContentDelivered) {
					t.Fatal("attempts spliced or delivered flag lost", output)
				}
				if success && !strings.Contains(output, "恢复成功") {
					t.Fatal(output)
				}
				if err != nil && strings.Contains(err.Error(), "PRIVATE") {
					t.Fatal("sensitive response escaped")
				}
				contexttest.Write(t, map[string]any{"validation_kind": "local_synthetic_provider", "fault": tc.name, "stream": stream, "http_requests": count.Load(), "expected_requests": tc.requests, "success": err == nil, "reports": reports})
			})
		}
	}
}

type contextFixedCounter int

func (c contextFixedCounter) Count([]byte) (modelbudget.Count, error) {
	return modelbudget.Count{Tokens: int(c), Method: "synthetic_fixed_count", Version: "1", Source: "model_context_test.go"}, nil
}
func TestContextBudgetThresholdAndUnknown(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		tokens                 int
		known, enforce, reduce bool
		send, change           bool
	}{
		{"below_trigger", 799, true, false, true, true, false}, {"at_trigger", 800, true, false, true, true, true}, {"disabled", 1001, true, false, false, true, false}, {"unknown_observe", 1001, false, false, true, true, false}, {"unknown_enforce", 1001, false, true, true, false, false}, {"must_keep_exceeds", 1001, true, false, true, false, false},
		{"zero_available", 1, true, false, true, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			var received []ChatMessage
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				var input struct {
					Messages []ChatMessage `json:"messages"`
				}
				json.NewDecoder(r.Body).Decode(&input)
				received = input.Messages
				emitContextSuccess(w, false)
			}))
			defer s.Close()
			p := contextTestPolicy(s.URL)
			p.Default = modelbudget.Role{OutputReserve: 100, SafetyMargin: 20}
			p.Capabilities[0].Input.Tokens = 1020
			if tc.name == "zero_available" {
				p.Capabilities[0].Window.Tokens = 120
			}
			if !tc.known {
				p.Capabilities = nil
			}
			if tc.enforce {
				p.Mode = "enforce"
			}
			original := contextFixtureMessages()
			if tc.name == "must_keep_exceeds" || tc.name == "zero_available" {
				original = original[:2]
			}
			reports := []modelbudget.Report{}
			ctx := withContextPolicy(collectingContext(policyJSON(p), "test", &reports), contextSettings(tc.reduce, true, 1, 128))
			c := NewLLMClient(ModelConfig{BaseURL: s.URL, APIKey: "local", TokenCounter: func(string, string, bool) modelbudget.Counter { return contextFixedCounter(tc.tokens) }})
			_, err := c.Complete(ctx, "local-model", original, 0)
			if (requests.Load() == 1) != tc.send || (err == nil) != tc.send || len(reports) != 1 {
				t.Fatal(requests.Load(), err, reports)
			}
			changed := len(reports[0].Context.Changes) > 0
			if changed != tc.change {
				t.Fatal(reports[0])
			}
			if !tc.known && (reports[0].Status != "unvalidated" || reports[0].Utilization != nil) {
				t.Fatal("unknown passed", reports[0])
			}
			if tc.send && (received[0].Content != original[0].Content || received[1].Content != original[1].Content) {
				t.Fatal("mandatory input changed")
			}
			contexttest.Write(t, map[string]any{"validation_kind": "local_synthetic_budget", "report": reports[0]})
		})
	}
}
func TestContextRecoveryNoSafeSpaceAndDisabled(t *testing.T) {
	for _, tc := range []struct {
		name              string
		enabled, metadata bool
	}{{"no_safe_space", true, false}, {"recovery_disabled", false, true}} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.WriteHeader(400)
				fmt.Fprint(w, syntheticInputError)
			}))
			defer s.Close()
			rs := []modelbudget.Report{}
			ctx := withContextPolicy(collectingContext(policyJSON(contextTestPolicy(s.URL)), "test", &rs), contextSettings(false, tc.enabled, 2, 128))
			ms := contextFixtureMessages()
			if !tc.metadata {
				for i := range ms {
					ms[i].modelView = nil
				}
			}
			_, err := NewLLMClient(ModelConfig{BaseURL: s.URL, APIKey: "local"}).Complete(ctx, "local-model", ms, 0)
			if err == nil || calls.Load() != 1 || len(rs) != 1 {
				t.Fatal(err, calls.Load(), rs)
			}
			contexttest.Write(t, map[string]any{"validation_kind": "local_synthetic_provider", "reports": rs, "requests": calls.Load()})
		})
	}
}
func TestContextRecoveryOutputLengthAndTimeoutNotRetried(t *testing.T) {
	for _, timeout := range []bool{false, true} {
		t.Run(fmt.Sprint("timeout=", timeout), func(t *testing.T) {
			var requests atomic.Int32
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if timeout {
					io.Copy(io.Discard, r.Body)
					select {
					case <-r.Context().Done():
					case <-time.After(200 * time.Millisecond):
					}
					return
				}
				fmt.Fprint(w, "data: {\"choices\":[{\"finish_reason\":\"length\"}]}\n\ndata: [DONE]\n\n")
			}))
			defer s.Close()
			reports := []modelbudget.Report{}
			ctx := withContextPolicy(collectingContext(policyJSON(contextTestPolicy(s.URL)), "test", &reports), contextSettings(false, true, 2, 128))
			c := NewLLMClient(ModelConfig{BaseURL: s.URL, APIKey: "local", RequestTimeout: 30 * time.Millisecond})
			err := c.Stream(ctx, "local-model", contextFixtureMessages(), 0, func(string) error { return nil })
			var typed *LLMError
			if !errors.As(err, &typed) || requests.Load() != 1 {
				t.Fatal(err, requests.Load())
			}
			if timeout && typed.Code != "upstream_timeout" || !timeout && typed.Code != "upstream_length" {
				t.Fatal(typed)
			}
			contexttest.Write(t, map[string]any{"validation_kind": "local_synthetic_provider", "reports": reports, "requests": requests.Load()})
		})
	}
}
func TestContextRecoverySnapshotCancellationDeadlineAndConcurrency(t *testing.T) {
	t.Run("snapshot", func(t *testing.T) {
		var client *LLMClient
		var calls atomic.Int32
		var bad atomic.Bool
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer original-key" {
				bad.Store(true)
			}
			n := calls.Add(1)
			if n == 1 {
				client.UpdateConfig(ModelConfig{BaseURL: "http://127.0.0.1:1", APIKey: "changed-key", EnableThinking: true})
				w.WriteHeader(400)
				fmt.Fprint(w, syntheticInputError)
				return
			}
			emitContextSuccess(w, false)
		}))
		defer s.Close()
		rs := []modelbudget.Report{}
		ctx := withContextPolicy(collectingContext(policyJSON(contextTestPolicy(s.URL)), "test", &rs), contextSettings(false, true, 1, 1))
		client = NewLLMClient(ModelConfig{BaseURL: s.URL, APIKey: "original-key"})
		_, err := client.Complete(ctx, "local-model", contextFixtureMessages(), 0)
		if err != nil || bad.Load() || calls.Load() != 2 || rs[0].PolicyHash != rs[1].PolicyHash || rs[0].EndpointID != rs[1].EndpointID || rs[1].Thinking {
			t.Fatal(err, bad.Load(), rs)
		}
		contexttest.Write(t, map[string]any{"validation_kind": "local_synthetic_provider", "reports": rs, "requests": calls.Load()})
	})
	t.Run("cancel_before_retry", func(t *testing.T) {
		var calls atomic.Int32
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.WriteHeader(400)
			fmt.Fprint(w, syntheticInputError)
		}))
		defer s.Close()
		rs := []modelbudget.Report{}
		ctx := withContextPolicy(collectingContext(policyJSON(contextTestPolicy(s.URL)), "test", &rs), contextSettings(false, true, 2, 1))
		call := ctx.Value(budgetCallKey{}).(budgetCall)
		call.guard = func(context.Context) error {
			if calls.Load() > 0 {
				return context.Canceled
			}
			return nil
		}
		ctx = context.WithValue(ctx, budgetCallKey{}, call)
		_, err := NewLLMClient(ModelConfig{BaseURL: s.URL, APIKey: "local"}).Complete(ctx, "local-model", contextFixtureMessages(), 0)
		if !errors.Is(err, context.Canceled) || calls.Load() != 1 {
			t.Fatal(err, calls.Load())
		}
		contexttest.Write(t, map[string]any{"validation_kind": "local_synthetic_provider", "reports": rs, "requests": calls.Load()})
	})
	t.Run("original_call_timeout_is_total", func(t *testing.T) {
		var calls atomic.Int32
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := calls.Add(1)
			select {
			case <-r.Context().Done():
				return
			case <-time.After(80 * time.Millisecond):
			}
			if n == 1 {
				w.WriteHeader(400)
				fmt.Fprint(w, syntheticInputError)
				return
			}
			emitContextSuccess(w, false)
		}))
		defer s.Close()
		rs := []modelbudget.Report{}
		ctx := withContextPolicy(collectingContext(policyJSON(contextTestPolicy(s.URL)), "test", &rs), contextSettings(false, true, 2, 1))
		_, err := NewLLMClient(ModelConfig{BaseURL: s.URL, APIKey: "local", RequestTimeout: 120 * time.Millisecond}).Complete(ctx, "local-model", contextFixtureMessages(), 0)
		if err == nil || calls.Load() != 2 {
			t.Fatal(err, calls.Load())
		}
		contexttest.Write(t, map[string]any{"validation_kind": "local_synthetic_provider", "reports": rs, "requests": calls.Load()})
	})
	t.Run("concurrent_logical_calls", func(t *testing.T) {
		var mu sync.Mutex
		counts := map[string]int{}
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var input struct {
				Messages []ChatMessage `json:"messages"`
			}
			json.NewDecoder(r.Body).Decode(&input)
			id := input.Messages[1].Content
			mu.Lock()
			counts[id]++
			n := counts[id]
			mu.Unlock()
			if n == 1 {
				w.WriteHeader(400)
				fmt.Fprint(w, syntheticInputError)
				return
			}
			emitContextSuccess(w, false)
		}))
		defer s.Close()
		client := NewLLMClient(ModelConfig{BaseURL: s.URL, APIKey: "local"})
		var wg sync.WaitGroup
		ids := sync.Map{}
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				ms := contextFixtureMessages()
				ms[1].Content += fmt.Sprint(i)
				rs := []modelbudget.Report{}
				ctx := withContextPolicy(collectingContext(policyJSON(contextTestPolicy(s.URL)), "test", &rs), contextSettings(false, true, 1, 1))
				_, err := client.Complete(ctx, "local-model", ms, 0)
				if err != nil || len(rs) != 2 {
					t.Error(err, len(rs))
					return
				}
				if _, loaded := ids.LoadOrStore(rs[0].LogicalCallID, true); loaded {
					t.Error("logical ID collision")
				}
			}(i)
		}
		wg.Wait()
	})
}
func TestContextRecoveryCancellationDuringRetryAndRunDeadline(t *testing.T) {
	t.Run("cancel_inflight_retry", func(t *testing.T) {
		var calls atomic.Int32
		retryStarted := make(chan struct{})
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.Copy(io.Discard, r.Body)
			n := calls.Add(1)
			if n == 1 {
				w.WriteHeader(400)
				fmt.Fprint(w, syntheticInputError)
				return
			}
			close(retryStarted)
			select {
			case <-r.Context().Done():
			case <-time.After(300 * time.Millisecond):
			}
		}))
		defer server.Close()
		rs := []modelbudget.Report{}
		ctx := withContextPolicy(collectingContext(policyJSON(contextTestPolicy(server.URL)), "test", &rs), contextSettings(false, true, 2, 1))
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		done := make(chan error, 1)
		go func() {
			_, err := NewLLMClient(ModelConfig{BaseURL: server.URL, APIKey: "local"}).Complete(ctx, "local-model", contextFixtureMessages(), 0)
			done <- err
		}()
		select {
		case <-retryStarted:
		case <-time.After(2 * time.Second):
			t.Fatal("retry not started")
		}
		cancel()
		err := <-done
		if !errors.Is(err, context.Canceled) || calls.Load() != 2 {
			t.Fatal(err, calls.Load())
		}
		contexttest.Write(t, map[string]any{"validation_kind": "local_synthetic_provider", "reports": rs, "requests": calls.Load()})
	})
	t.Run("remaining_run_lease_deadline", func(t *testing.T) {
		var calls atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.Copy(io.Discard, r.Body)
			calls.Add(1)
			select {
			case <-r.Context().Done():
			case <-time.After(300 * time.Millisecond):
			}
		}))
		defer server.Close()
		rs := []modelbudget.Report{}
		ctx := withContextPolicy(collectingContext(policyJSON(contextTestPolicy(server.URL)), "test", &rs), contextSettings(false, true, 2, 1))
		call := ctx.Value(budgetCallKey{}).(budgetCall)
		call.runDeadline = func(context.Context) (time.Time, error) { return time.Now().Add(30 * time.Millisecond), nil }
		ctx = context.WithValue(ctx, budgetCallKey{}, call)
		_, err := NewLLMClient(ModelConfig{BaseURL: server.URL, APIKey: "local", RequestTimeout: time.Second}).Complete(ctx, "local-model", contextFixtureMessages(), 0)
		if !errors.Is(err, context.DeadlineExceeded) || calls.Load() != 1 {
			t.Fatal(err, calls.Load())
		}
		contexttest.Write(t, map[string]any{"validation_kind": "local_synthetic_run_lease", "reports": rs, "requests": calls.Load()})
	})
}
func TestContextBudgetActualReductionRecountsCompleteInput(t *testing.T) {
	var captured []ChatMessage
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			Messages []ChatMessage `json:"messages"`
		}
		json.NewDecoder(r.Body).Decode(&input)
		captured = input.Messages
		emitContextSuccess(w, false)
	}))
	defer server.Close()
	messages := contextFixtureMessages()
	p := contextTestPolicy(server.URL)
	reports := []modelbudget.Report{}
	base := collectingContext(policyJSON(p), "test", &reports)
	config := ModelConfig{BaseURL: server.URL, APIKey: "local"}.withDefaults()
	body := map[string]any{"model": "local-model", "messages": messages, "temperature": 0.0, "enable_thinking": false}
	_, before, _, err := prepareModelRequest(base, config, "local-model", messages, body)
	if err != nil {
		t.Fatal(err)
	}
	p.Capabilities[0].Input.Tokens = before.Count.Tokens + p.Default.SafetyMargin
	p.Mode = "enforce" // output-cap parameter must also be counted after reduction
	ctx := withContextPolicy(collectingContext(policyJSON(p), "test", &reports), contextSettings(true, false, 1, 128))
	_, err = NewLLMClient(config).Complete(ctx, "local-model", messages, 0)
	if err != nil || len(reports) != 1 || len(reports[0].Context.Changes) == 0 || reports[0].Count.Tokens >= before.Count.Tokens || reports[0].ValidationError() != nil {
		t.Fatal(err, reports)
	}
	for _, i := range []int{0, 1, len(messages) - 1} {
		if captured[i].Content != messages[i].Content {
			t.Fatal("mandatory content changed")
		}
	}
	if reports[0].OriginalPromptHash != promptHash(messages) || reports[0].PromptHash == reports[0].OriginalPromptHash {
		t.Fatal(reports[0])
	}
	contexttest.Write(t, map[string]any{"validation_kind": "local_synthetic_reduction", "before_estimated_tokens": before.Count.Tokens, "before_request_bytes": before.RequestBytes, "before_request_hash": before.RequestHash, "after": reports[0]})
}
func TestContextPartialFinalPreservesRuntimeTerminal(t *testing.T) {
	var streams atomic.Int32
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Stream bool `json:"stream"`
		}
		json.NewDecoder(r.Body).Decode(&request)
		if !request.Stream {
			fmt.Fprint(w, `{"choices":[{"message":{"content":"{\"route\":\"guide\",\"intent\":\"product_deep\",\"level\":\"P1\"}"}}]}`)
			return
		}
		streams.Add(1)
		content := "<final>" + strings.Repeat("这是已经交付的正文，必须完整保留。", 10)
		chunk, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]string{"content": content}}}})
		fmt.Fprintf(w, "data: %s\n\ndata: %s\n\n", chunk, syntheticInputError)
	}))
	defer mock.Close()
	spy := &generationBudgetStore{writeToolSpy: newWriteToolSpy()}
	center := configcenter.NewMemoryCenter([]domain.AppConfig{{ConfigKey: "memory.enabled", ConfigValue: "false"}, {ConfigKey: "agent.followups_enabled", ConfigValue: "false"}})
	rt := NewRuntime(spy, center, slog.New(slog.NewTextHandler(io.Discard, nil)), RuntimeConfig{Models: ModelConfig{BaseURL: mock.URL, APIKey: "local-only", SmallModel: "local-model", LargeModel: "local-model", BudgetPolicy: policyJSON(contextTestPolicy(mock.URL)), ContextPolicy: contextSettings(false, true, 2, 128)}})
	var events []domain.SSEEvent
	err := rt.Stream(context.Background(), domain.AgentRun{RunID: "synthetic-partial-context", AccountID: "synthetic-account"}, domain.UserMessage{Content: "查询资料参数"}, func(e domain.SSEEvent) error { events = append(events, e); return nil })
	if err == nil || streams.Load() != 1 || len(events) == 0 {
		t.Fatal(err, streams.Load())
	}
	end := events[len(events)-1]
	if end.Type != "message_end" || end.RunStatus != domain.RunStatusFailed || end.Generation == nil || end.Generation.GenerationStatus != "partial" || !end.Generation.HadPartialOutput || end.Generation.ProtocolComplete {
		t.Fatal(end)
	}
	ends := 0
	for _, e := range events {
		if e.Type == "message_end" {
			ends++
		}
	}
	if ends != 1 || !strings.HasPrefix(end.Text, "这是已经交付的正文") || strings.Contains(end.Text, "模型服务") {
		t.Fatal("partial output overwritten", end.Text, ends)
	}
	contexttest.Write(t, map[string]any{"validation_kind": "local_synthetic_runtime_stream", "stream_calls": streams.Load(), "terminal_events": ends, "run_status": end.RunStatus, "generation": end.Generation})
}

type canceledContextTraceStore struct {
	*writeToolSpy
	rejected int
}

func (s *canceledContextTraceStore) RecordAgentTrace(ctx context.Context, trace domain.AgentTraceInput) error {
	if ctx.Err() != nil {
		s.rejected++
		return ctx.Err()
	}
	return s.writeToolSpy.RecordAgentTrace(ctx, trace)
}
func TestContextCancellationAttemptTraceSurvives(t *testing.T) {
	st := &canceledContextTraceStore{writeToolSpy: newWriteToolSpy()}
	rt := NewRuntime(st, configcenter.NewMemoryCenter(nil), slog.New(slog.NewTextHandler(io.Discard, nil)), RuntimeConfig{})
	parent, cancel := context.WithCancel(context.Background())
	ctx := rt.budgetContext(parent, domain.AgentRun{RunID: "synthetic-canceled-call"}, "test", "local-model")
	cancel()
	ctx.Value(budgetCallKey{}).(budgetCall).observe(modelbudget.Report{Model: "local-model", LogicalCallID: "logical-original", Attempt: 2, RetryCount: 1, Context: &modelbudget.ContextTrace{ErrorCategory: "canceled"}, UsageStatus: "unavailable"})
	if st.rejected != 0 || len(st.traces) != 1 || !strings.Contains(st.traces[0].MetadataJSON, "logical-original") {
		t.Fatal(st.rejected, st.traces)
	}
}
func TestContextExistingPostRunSummaryKeepsInitialCallOnly(t *testing.T) {
	for _, overflow := range []bool{false, true} {
		t.Run(fmt.Sprint("overflow=", overflow), func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if overflow {
					w.WriteHeader(400)
					fmt.Fprint(w, syntheticInputError)
					return
				}
				emitContextSuccess(w, false)
			}))
			defer server.Close()
			rs := []modelbudget.Report{}
			ctx := withContextPolicy(collectingContext(policyJSON(contextTestPolicy(server.URL)), modelRoleMemorySummary, &rs), contextSettings(false, true, 2, 128))
			call := ctx.Value(budgetCallKey{}).(budgetCall)
			call.postRunInitial = true
			call.guard = func(context.Context) error { return errors.New("run_execution_stopped") }
			call.runDeadline = func(context.Context) (time.Time, error) { return time.Time{}, errors.New("run_execution_stopped") }
			ctx = context.WithValue(ctx, budgetCallKey{}, call)
			_, err := NewLLMClient(ModelConfig{BaseURL: server.URL, APIKey: "local"}).Complete(ctx, "local-model", contextFixtureMessages(), 0)
			if calls.Load() != 1 || (err != nil) != overflow {
				t.Fatal("changed existing post-run summary or retried after terminal", calls.Load(), err)
			}
			contexttest.Write(t, map[string]any{"validation_kind": "local_synthetic_existing_post_run_auxiliary", "requests": calls.Load(), "reports": rs})
		})
	}
}
func TestContextRecoveryCannotBypassKnownHardBudgetInObserve(t *testing.T) {
	var calls atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(400)
		fmt.Fprint(w, syntheticInputError)
	}))
	defer s.Close()
	p := contextTestPolicy(s.URL)
	p.Capabilities[0].Window.Tokens = p.Default.OutputReserve + p.Default.SafetyMargin
	reports := []modelbudget.Report{}
	ctx := withContextPolicy(collectingContext(policyJSON(p), "test", &reports), contextSettings(false, true, 2, 128))
	_, err := NewLLMClient(ModelConfig{BaseURL: s.URL, APIKey: "local"}).Complete(ctx, "local-model", contextFixtureMessages(), 0)
	if err == nil || calls.Load() != 1 || len(reports) != 1 || reports[0].AvailableInput == nil || *reports[0].AvailableInput != 0 || reports[0].Utilization != nil || reports[0].Context.Decision != "recovery_exceeds_known_budget" {
		t.Fatal(err, calls.Load(), reports)
	}
	contexttest.Write(t, map[string]any{"validation_kind": "local_synthetic_known_budget_boundary", "requests": calls.Load(), "reports": reports})
}
